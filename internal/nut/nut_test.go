package nut

import (
	"bufio"
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/sha256"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/hex"
	"io"
	"math/big"
	"net"
	"strings"
	"testing"
	"time"
)

func fake(t *testing.T) *FakeServer {
	t.Helper()
	s, err := NewFakeServer("127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { s.Close() })
	s.Add("rack", DemoUPS("rack", 2))
	return s
}

func TestQuoteSplitRoundTrip(t *testing.T) {
	for _, v := range []string{"plain", "two words", `quote " inside`, `back\slash`, "", "trailing "} {
		f, err := Split("VAR ups key " + Quote(v))
		if err != nil {
			t.Fatalf("%q: %v", v, err)
		}
		if len(f) != 4 || f[3] != v {
			t.Fatalf("%q round-tripped to %q", v, f)
		}
	}
	if _, err := Split(`VAR ups key "unterminated`); err == nil {
		t.Fatal("unterminated quote accepted")
	}
}

func TestValidNameRejectsInjection(t *testing.T) {
	for _, n := range []string{"", "a b", "ups\nLOGOUT", `x"y`, strings.Repeat("a", 200)} {
		if ValidName(n) {
			t.Fatalf("accepted %q", n)
		}
	}
	if !ValidName("rack-1.main_ups") {
		t.Fatal("rejected valid name")
	}
}

func TestParseStatusCombinations(t *testing.T) {
	s := ParseStatus("OB LB DISCHRG")
	if !s.OnBattery || !s.LowBattery || !s.Discharging || s.Online || !s.Known {
		t.Fatalf("%+v", s)
	}
	if ParseStatus("").Known {
		t.Fatal("empty status must be unknown, not online")
	}
	if s := ParseStatus("OL CHRG FSD"); !s.FSD || !s.Online {
		t.Fatalf("%+v", s)
	}
}

func TestClassifyTreatsUnknownAsDestructive(t *testing.T) {
	cases := map[string]CommandClass{
		"beeper.disable":           ClassHarmless,
		"test.battery.start.quick": ClassTest,
		"load.off":                 ClassDestructive,
		"outlet.2.load.off":        ClassDestructive,
		"shutdown.stayoff":         ClassDestructive,
		"vendor.magic":             ClassUnknown,
	}
	for cmd, want := range cases {
		if got, _ := Classify(cmd); got != want {
			t.Errorf("%s: %s want %s", cmd, got, want)
		}
	}
}

func TestClientReadsFakeUPS(t *testing.T) {
	s := fake(t)
	c := NewClient(Config{Addr: s.Addr(), Timeout: 2 * time.Second})
	defer c.Close()
	ctx := context.Background()
	list, err := c.ListUPS(ctx)
	if err != nil || len(list) != 1 || list[0].Name != "rack" {
		t.Fatalf("%v %+v", err, list)
	}
	vars, err := c.Vars(ctx, "rack")
	if err != nil || vars["ups.status"] != "OL CHRG" {
		t.Fatalf("%v %v", err, vars["ups.status"])
	}
	cmds, err := c.Commands(ctx, "rack")
	if err != nil || len(cmds) == 0 {
		t.Fatalf("%v %v", err, cmds)
	}
	snap := Decode("src", "rack", vars, cmds, nil, time.Now())
	if !snap.Status.Online || !snap.Charge.Valid || snap.Charge.V != 100 || snap.RealPowerSource != "reported" {
		t.Fatalf("%+v", snap)
	}
	if _, err := c.Vars(ctx, "missing"); !IsErr(err, "UNKNOWN-UPS") {
		t.Fatalf("want UNKNOWN-UPS, got %v", err)
	}
	if v, err := c.Version(ctx); err != nil || !strings.Contains(v, "upsd") {
		t.Fatalf("%v %q", err, v)
	}
}

func TestDecodeMissingValuesAreNotZero(t *testing.T) {
	snap := Decode("s", "u", map[string]string{"ups.status": "OL"}, nil, nil, time.Now())
	if snap.Charge.Valid || snap.Runtime.Valid || snap.RealPower.Valid {
		t.Fatalf("missing values reported as valid: %+v", snap)
	}
}

func TestInstCmdRequiresCredentials(t *testing.T) {
	s := fake(t)
	ctx := context.Background()
	anon := NewClient(Config{Addr: s.Addr()})
	defer anon.Close()
	if err := anon.InstCmd(ctx, "rack", "beeper.toggle", ""); err == nil {
		t.Fatal("anonymous instcmd allowed")
	}
	s.Users["ops"] = "correct horse"
	bad := NewClient(Config{Addr: s.Addr(), Username: "ops", Password: "wrong"})
	defer bad.Close()
	if err := bad.InstCmd(ctx, "rack", "beeper.toggle", ""); !IsErr(err, "ACCESS-DENIED") {
		t.Fatalf("want ACCESS-DENIED, got %v", err)
	}
	good := NewClient(Config{Addr: s.Addr(), Username: "ops", Password: "correct horse"})
	defer good.Close()
	if err := good.InstCmd(ctx, "rack", "beeper.toggle", ""); err != nil {
		t.Fatal(err)
	}
	if err := good.InstCmd(ctx, "rack", "not.advertised", ""); !IsErr(err, "CMD-NOT-SUPPORTED") {
		t.Fatalf("want CMD-NOT-SUPPORTED, got %v", err)
	}
	if err := good.InstCmd(ctx, "rack", "x y", ""); err == nil {
		t.Fatal("invalid command name sent")
	}
	if got := s.CommandsReceived(); len(got) != 1 || got[0] != "rack beeper.toggle" {
		t.Fatalf("received %v", got)
	}
}

func TestClientReconnectsAfterDrop(t *testing.T) {
	s := fake(t)
	c := NewClient(Config{Addr: s.Addr(), Timeout: time.Second})
	defer c.Close()
	ctx := context.Background()
	if _, err := c.Vars(ctx, "rack"); err != nil {
		t.Fatal(err)
	}
	s.SetDrop(true)
	_ = c.Close()
	if _, err := c.Vars(ctx, "rack"); err == nil {
		t.Fatal("read succeeded while upsd drops connections")
	}
	s.SetDrop(false)
	if _, err := c.Vars(ctx, "rack"); err != nil {
		t.Fatalf("no reconnect: %v", err)
	}
}

func selfSigned(t *testing.T) (tls.Certificate, string) {
	t.Helper()
	key, _ := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	tpl := &x509.Certificate{SerialNumber: big.NewInt(1), Subject: pkix.Name{CommonName: "upsd.test"}, DNSNames: []string{"upsd.test"}, NotBefore: time.Now().Add(-time.Hour), NotAfter: time.Now().Add(time.Hour)}
	der, err := x509.CreateCertificate(rand.Reader, tpl, tpl, &key.PublicKey, key)
	if err != nil {
		t.Fatal(err)
	}
	sum := sha256.Sum256(der)
	return tls.Certificate{Certificate: [][]byte{der}, PrivateKey: key}, hex.EncodeToString(sum[:])
}

func TestStartTLSPinning(t *testing.T) {
	s := fake(t)
	cert, pin := selfSigned(t)
	s.mu.Lock()
	s.TLS = &tls.Config{Certificates: []tls.Certificate{cert}, MinVersion: tls.VersionTLS12}
	s.mu.Unlock()
	ctx := context.Background()
	ok := NewClient(Config{Addr: s.Addr(), TLS: true, PinSHA256: pin, Timeout: 2 * time.Second})
	defer ok.Close()
	if _, err := ok.ListUPS(ctx); err != nil {
		t.Fatalf("pinned TLS failed: %v", err)
	}
	wrong := NewClient(Config{Addr: s.Addr(), TLS: true, PinSHA256: strings.Repeat("0", 64), Timeout: 2 * time.Second})
	defer wrong.Close()
	if _, err := wrong.ListUPS(ctx); err == nil {
		t.Fatal("pin mismatch accepted")
	}
	unverified := NewClient(Config{Addr: s.Addr(), TLS: true, Timeout: 2 * time.Second})
	defer unverified.Close()
	if _, err := unverified.ListUPS(ctx); err == nil {
		t.Fatal("self-signed certificate accepted without pin")
	}
}

func TestStartTLSRequiredButUnavailable(t *testing.T) {
	s := fake(t)
	c := NewClient(Config{Addr: s.Addr(), TLS: true, Timeout: time.Second})
	defer c.Close()
	if _, err := c.ListUPS(context.Background()); err == nil {
		t.Fatal("silently fell back to plaintext")
	}
}

func TestManagedConfigRenderAndConflicts(t *testing.T) {
	cfg := ManagedConfig{
		Mode:        "netserver",
		Devices:     []ManagedDevice{{Name: "rack", Driver: "nutdrv_qx", Port: "auto", VendorID: "0665", ProductID: "5161"}},
		Listen:      []ListenAddr{{Addr: "192.0.2.10", Port: 3493}},
		Users:       []ManagedUser{{Name: "monitor", SecretID: "nut-monitor", Upsmon: "secondary"}},
		Monitor:     []MonitorLine{{UPS: "rack@localhost", PowerValue: 1, User: "monitor", SecretID: "nut-monitor", Role: "primary"}},
		ShutdownCmd: AllowedShutdownCmds[0],
	}
	if err := cfg.Validate(); err != nil {
		t.Fatal(err)
	}
	files, err := cfg.Render(RedactedResolver)
	if err != nil {
		t.Fatal(err)
	}
	for name, body := range files {
		if !IsManaged(body) {
			t.Errorf("%s lacks managed header", name)
		}
		if strings.Contains(body, "nut-monitor") {
			t.Errorf("%s leaks secret id instead of resolved value", name)
		}
	}
	existing := ParseUpsConf("[old]\n driver = blazer_usb\n port = auto\n vendorid = 0665\n productid = 5161\n serial = SHOULD-NOT-APPEAR\n")
	if len(existing) != 1 || existing[0].Driver != "blazer_usb" {
		t.Fatalf("%+v", existing)
	}
	if c := ConflictsWith(existing, cfg.Devices); len(c) != 1 {
		t.Fatalf("expected one conflict, got %v", c)
	}
	bad := cfg
	bad.Listen = []ListenAddr{{Addr: "0.0.0.0", Port: 3493}}
	if bad.Validate() == nil {
		t.Fatal("wildcard LISTEN accepted")
	}
	bad = cfg
	bad.ShutdownCmd = "rm -rf /"
	if bad.Validate() == nil {
		t.Fatal("arbitrary SHUTDOWNCMD accepted")
	}
	bad = cfg
	bad.Devices = []ManagedDevice{{Name: "x\ny", Driver: "usbhid-ups", Port: "auto"}}
	if bad.Validate() == nil {
		t.Fatal("newline in section name accepted")
	}
}

func TestRejectsMismatchedUPSAndMalformedError(t *testing.T) {
	for _, tc := range []struct {
		reply string
		query func(*Client) error
	}{
		{"BEGIN LIST VAR rack\nVAR other ups.status OL\nEND LIST VAR rack\n", func(c *Client) error { _, e := c.Vars(t.Context(), "rack"); return e }},
		{"BEGIN LIST CMD rack\nCMD other outlet.1.load.on\nEND LIST CMD rack\n", func(c *Client) error { _, e := c.Commands(t.Context(), "rack"); return e }},
		{"BEGIN LIST RW rack\nRW other ups.delay 5\nEND LIST RW rack\n", func(c *Client) error { _, e := c.RWVars(t.Context(), "rack"); return e }},
		{"ERR   \n", func(c *Client) error { _, e := c.cmdLocked(t.Context(), "VER"); return e }},
	} {
		client, server := net.Pipe()
		c := NewClient(Config{Timeout: time.Second})
		c.conn, c.rd = client, bufio.NewReader(client)
		go func() {
			defer server.Close()
			_, _ = bufio.NewReader(server).ReadString('\n')
			_, _ = io.WriteString(server, tc.reply)
		}()
		if err := tc.query(c); err == nil {
			t.Errorf("accepted %q", tc.reply)
		}
		client.Close()
	}
}

func TestOutletRequiresExactLoadCommands(t *testing.T) {
	s := Decode("src", "rack", nil, []string{"outlet.1.test.on", "outlet.1.load.off"}, nil, time.Now())
	if len(s.Outlets) != 1 || s.Outlets[0].HasOn || !s.Outlets[0].HasOff {
		t.Fatalf("wrong switch capabilities: %+v", s.Outlets)
	}
}
