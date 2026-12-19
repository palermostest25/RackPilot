// SPDX-License-Identifier: Apache-2.0
package main

import (
	"bufio"
	"context"
	"crypto/tls"
	"errors"
	"flag"
	"fmt"
	"io"
	"log"
	"net"
	"net/http"
	"net/url"
	"os"
	"os/signal"
	"path/filepath"
	"strings"
	"syscall"
	"time"
	_ "time/tzdata"

	"github.com/palermostest25/RackPilot/internal/backup"
	"github.com/palermostest25/RackPilot/internal/secrets"
	"github.com/palermostest25/RackPilot/internal/server"
	"github.com/palermostest25/RackPilot/internal/store"
	"github.com/palermostest25/RackPilot/web"
	"golang.org/x/sys/unix"
)

var version = "dev"

func main() {
	if err := run(); err != nil {
		log.Fatal(err)
	}
}
func run() error {
	dir := flag.String("data", "/var/lib/rackpilot", "persistent data directory")
	initDB := flag.Bool("init", false, "initialize a new data directory and exit")
	mount := flag.Bool("require-mount", false, "require data directory to be a mount point")
	listen := flag.String("listen", "127.0.0.1:8787", "HTTP bind address")
	origin := flag.String("origin", "", "exact browser origin behind a private reverse proxy")
	art := flag.String("artifacts", "agents", "agent download directory")
	cert := flag.String("tls-cert", "", "TLS certificate chain")
	keyFile := flag.String("tls-key", "", "TLS key")
	restore := flag.String("restore", "", "offline encrypted archive to restore (passphrase on stdin)")
	demo := flag.Bool("demo", false, "isolated disposable simulation, loopback only")
	test := flag.Bool("self-test", false, "run isolated startup checks and exit")
	show := flag.Bool("version", false, "print version and exit")
	flag.Parse()
	if *show {
		fmt.Println(version)
		return nil
	}
	unix.Umask(0077)
	ctx, cancel := signal.NotifyContext(context.Background(), syscall.SIGTERM, os.Interrupt)
	defer cancel()
	if *origin != "" {
		*origin = strings.TrimSuffix(*origin, "/")
		u, e := url.Parse(*origin)
		if e != nil || u.Host == "" || u.User != nil || u.Path != "" || u.RawQuery != "" || u.Fragment != "" || (u.Scheme != "https" && u.Scheme != "http") {
			return errors.New("invalid browser origin")
		}
	}
	if (*keyFile == "") != (*cert == "") {
		return errors.New("supply both TLS certificate and key")
	}
	if *demo || *test {
		if *restore != "" || *initDB {
			return errors.New("demo and self-test use disposable state only")
		}
		host, _, e := net.SplitHostPort(*listen)
		if e != nil || !net.ParseIP(host).IsLoopback() {
			return errors.New("demo requires a numeric loopback address")
		}
		tmp, e := os.MkdirTemp("", "rackpilot-demo-")
		if e != nil {
			return e
		}
		defer os.RemoveAll(tmp)
		*dir = tmp
		*demo = true
		*art = ""
	}
	if *mount {
		ok, e := store.IsMountpoint(*dir)
		if e != nil || !ok {
			return errors.New("required data mount missing")
		}
	}
	if *initDB || *restore != "" {
		if e := os.MkdirAll(*dir, 0700); e != nil {
			return e
		}
	}
	lock, e := os.OpenFile(filepath.Join(*dir, ".rackpilot.lock"), os.O_RDWR|os.O_CREATE, 0600)
	if e != nil {
		return e
	}
	defer lock.Close()
	if e = unix.Flock(int(lock.Fd()), unix.LOCK_EX|unix.LOCK_NB); e != nil {
		return errors.New("data directory already locked")
	}
	if *restore != "" {
		if *initDB {
			return errors.New("choose either restore or init")
		}
		b, e := readArchive(*restore)
		if e != nil {
			return e
		}
		sc := bufio.NewScanner(os.Stdin)
		if !sc.Scan() {
			return errors.New("expected backup passphrase on stdin")
		}
		return backup.Restore(ctx, *dir, b, sc.Text())
	}
	if *initDB || *demo {
		if _, e = store.InitDataDir(*dir); e != nil {
			return e
		}
		if _, e = secrets.LoadOrCreateKey(*dir, true); e != nil {
			return e
		}
		if *initDB {
			if e = server.Bootstrap(*dir); e != nil {
				return e
			}
			fmt.Println("Owner setup token file", filepath.Join(*dir, "setup-token"))
			return nil
		}
	}
	if _, e = web.Assets.ReadFile("dist/index.html"); e != nil {
		return errors.New("missing web assets, run make build")
	}
	st, e := store.Open(ctx, *dir, store.Options{RequireMountpoint: *mount})
	if e != nil {
		return e
	}
	defer st.Close()
	key, e := secrets.LoadOrCreateKey(*dir, false)
	if e != nil {
		return e
	}
	defer clear(key)
	v, e := secrets.New(st, key)
	if e != nil {
		return e
	}
	if _, e = v.Verify(ctx); e != nil {
		return e
	}
	var directCert []byte
	var ln net.Listener
	if !*test {
		ln, e = net.Listen("tcp", *listen)
		if e != nil {
			return e
		}
		defer ln.Close()
		if *cert != "" {
			certpair, err := tls.LoadX509KeyPair(*cert, *keyFile)
			if err != nil {
				return err
			}
			directCert = certpair.Certificate[0]
			ln = tls.NewListener(ln, &tls.Config{MinVersion: tls.VersionTLS12, Certificates: []tls.Certificate{certpair}})
		}
	}
	app, e := server.New(ctx, st, v, server.Options{Demo: *demo, Version: version, Origin: *origin, Artifacts: *art, DirectCert: directCert})
	if e != nil {
		return e
	}
	defer app.Close()
	if *test {
		fmt.Println("RackPilot", version, "self-test passed")
		return nil
	}
	srv := http.Server{Handler: app, ReadHeaderTimeout: 5 * time.Second, ReadTimeout: 90 * time.Second, WriteTimeout: 120 * time.Second, IdleTimeout: 60 * time.Second, MaxHeaderBytes: 32768, BaseContext: func(net.Listener) context.Context { return ctx }}
	log.Printf("RackPilot %s listening on %s (simulation=%t)", version, ln.Addr(), *demo)
	done := make(chan error, 1)
	go func() { done <- srv.Serve(ln) }()
	select {
	case e = <-done:
		return e
	case <-ctx.Done():
	}
	shutdown, stop := context.WithTimeout(context.Background(), 12*time.Second)
	defer stop()
	return srv.Shutdown(shutdown)
}

// Reject oversized archives before allocating their contents on small hosts.
func readArchive(path string) ([]byte, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	info, err := f.Stat()
	if err != nil {
		return nil, err
	}
	if info.Size() > backup.MaxFileSize {
		return nil, errors.New("backup exceeds 128 MiB limit")
	}
	// Preserve support for pipes while bounding streams without a known size.
	if !info.Mode().IsRegular() {
		b, err := io.ReadAll(io.LimitReader(f, backup.MaxFileSize+1))
		if len(b) > backup.MaxFileSize {
			return nil, errors.New("backup exceeds 128 MiB limit")
		}
		return b, err
	}
	b := make([]byte, info.Size())
	if _, err = io.ReadFull(f, b); err != nil {
		return nil, err
	}
	return b, nil
}
