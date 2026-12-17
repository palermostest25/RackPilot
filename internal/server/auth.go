// SPDX-License-Identifier: Apache-2.0
package server

import (
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"database/sql"
	"encoding/base64"
	"encoding/hex"
	"errors"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/palermostest25/RackPilot/internal/store"
	"golang.org/x/crypto/bcrypt"
)

type object = map[string]any
type user struct {
	Username       string `json:"username"`
	Role           string `json:"role"`
	id, hash, csrf string
	reauth         int64
}

func (u user) admin() bool { return u.Role == "admin" || u.Role == "owner" }
func token() string {
	var b [32]byte
	rand.Read(b[:])
	return base64.RawURLEncoding.EncodeToString(b[:])
}
func hash(s string) string   { h := sha256.Sum256([]byte(s)); return hex.EncodeToString(h[:]) }
func equal(a, b string) bool { return a != "" && subtle.ConstantTimeCompare([]byte(a), []byte(b)) == 1 }
func Bootstrap(dir string) error {
	return store.WriteFileAtomic(filepath.Join(dir, "setup-token"), []byte(token()+"\n"), 0600)
}
func (a *App) session(r *http.Request) user {
	if a.demo {
		return user{Username: "Demo", Role: "owner", csrf: a.demoCSRF}
	}
	c, e := r.Cookie("rackpilot")
	if e != nil {
		return user{}
	}
	now := time.Now().Unix()
	u := user{hash: hash(c.Value)}
	var last int64
	e = a.st.DB.QueryRowContext(r.Context(), `SELECT u.id,u.username,u.role,s.csrf,s.reauth_at,s.last_seen FROM sessions s JOIN users u ON s.user_id=u.id WHERE s.id_hash=? AND u.disabled=0 AND s.expires_at>? AND s.last_seen>?`, u.hash, now, now-int64(a.cfg.Int("auth.session_idle_min"))*60).Scan(&u.id, &u.Username, &u.Role, &u.csrf, &u.reauth, &last)
	if e != nil {
		return user{}
	}
	if now-last > 60 && !strings.HasSuffix(r.URL.Path, "/state") {
		a.st.DB.ExecContext(r.Context(), "UPDATE sessions SET last_seen=? WHERE id_hash=?", now, u.hash)
	}
	return u
}
func (a *App) sessionInfo(u user) object {
	var count int
	e := a.st.DB.QueryRow("SELECT count(*) FROM users").Scan(&count)
	o := object{"setup": !a.demo && e == nil && count == 0, "demo": a.demo, "version": a.version}
	if u.Role != "" {
		o["user"] = u
		o["csrf"] = u.csrf
	}
	return o
}

type limit struct {
	mu     sync.Mutex
	start  time.Time
	counts map[string]int
}

func (l *limit) allow(ip, name string, max int) bool {
	l.mu.Lock()
	defer l.mu.Unlock()
	if time.Since(l.start) >= 15*time.Minute {
		l.start = time.Now()
		l.counts = map[string]int{}
	}
	if len(l.counts) > 10000 || l.counts[ip] >= max || l.counts["u:"+name] >= max {
		return false
	}
	l.counts[ip]++
	l.counts["u:"+name]++
	return true
}
func (a *App) peer(r *http.Request) (string, bool) {
	host, _, _ := net.SplitHostPort(r.RemoteAddr)
	secure := r.TLS != nil || strings.HasPrefix(a.origin, "https://")
	for _, d := range a.cfg.Strings("net.trusted_proxies") {
		_, block, _ := net.ParseCIDR(d)
		if host == d || block != nil && block.Contains(net.ParseIP(host)) {
			if ip := net.ParseIP(strings.TrimSpace(lastPart(r.Header.Get("X-Forwarded-For")))); ip != nil {
				host = ip.String()
			}
			secure = secure || r.Header.Get("X-Forwarded-Proto") == "https"
			break
		}
	}
	return host, secure
}
func lastPart(s string) string { return s[strings.LastIndex(s, ",")+1:] }
func (a *App) originOK(r *http.Request) bool {
	_, secure := a.peer(r)
	want := a.origin
	if want == "" {
		scheme := "http"
		if secure {
			scheme = "https"
		}
		want = scheme + "://" + r.Host
	}
	got := r.Header.Get("Origin")
	return got != "" && got != "null" && (got == want || slices.Contains(a.cfg.Strings("net.allowed_origins"), got))
}

type credentials struct {
	Username, Password, Role, Token string
	Remove                          bool
}

var username = regexp.MustCompile(`^[A-Za-z0-9_.@-]{1,64}$`)

func password(c credentials) (string, error) {
	if !username.MatchString(c.Username) || len(c.Password) < 12 || len(c.Password) > 72 {
		return "", errors.New("use a valid username and a 12–72 byte password")
	}
	b, e := bcrypt.GenerateFromPassword([]byte(c.Password), 12)
	return string(b), e
}
func (a *App) auth(w http.ResponseWriter, r *http.Request, path string, u user) (any, error) {
	var c credentials
	if e := decode(r, &c); e != nil {
		return nil, e
	}
	if a.demo {
		return a.sessionInfo(u), nil
	}
	ip, secure := a.peer(r)
	if path == "reauth" {
		c.Username = u.Username
	}
	if !a.limit.allow(ip, strings.ToLower(c.Username), a.cfg.Int("auth.login_attempts")) {
		return nil, errors.New("too many attempts, try again in 15 minutes")
	}
	ctx := r.Context()
	now := time.Now().Unix()
	bad := errors.New("invalid credentials or setup token")
	if path == "setup" {
		p := filepath.Join(a.st.Dir, "setup-token")
		raw, e := os.ReadFile(p)
		if e != nil || !equal(c.Token, strings.TrimSpace(string(raw))) {
			return nil, bad
		}
		pw, e := password(c)
		if e != nil {
			return nil, e
		}
		res, e := a.st.DB.ExecContext(ctx, `INSERT INTO users(id,username,role,pw_hash,created_at,pw_changed_at) SELECT ?,?,'owner',?,?,? WHERE NOT EXISTS (SELECT 1 FROM users)`, store.NewID("usr"), c.Username, pw, now, now)
		if e != nil {
			return nil, bad
		}
		if n, _ := res.RowsAffected(); n != 1 {
			return nil, bad
		}
		os.Remove(p)
	}
	var pw string
	e := a.st.DB.QueryRowContext(ctx, "SELECT id,username,role,pw_hash FROM users WHERE username=? AND disabled=0", c.Username).Scan(&u.id, &u.Username, &u.Role, &pw)
	if e != nil || bcrypt.CompareHashAndPassword([]byte(pw), []byte(c.Password)) != nil {
		a.audit("auth.failed", "anonymous", "Invalid login or reauthentication")
		return nil, bad
	}
	if path == "reauth" {
		_, e = a.st.DB.ExecContext(ctx, "UPDATE sessions SET reauth_at=? WHERE id_hash=?", now, u.hash)
		return object{"ok": true}, e
	}
	raw := token()
	u.csrf = token()
	age := 3600 * a.cfg.Int("auth.session_max_hours")
	_, e = a.st.DB.ExecContext(ctx, "INSERT INTO sessions(id_hash,user_id,csrf,created_at,last_seen,expires_at,reauth_at) VALUES(?,?,?,?,?,?,?)", hash(raw), u.id, u.csrf, now, now, now+int64(age), now)
	if e != nil {
		return nil, e
	}
	http.SetCookie(w, &http.Cookie{Name: "rackpilot", Value: raw, Path: "/", HttpOnly: true, Secure: secure, SameSite: http.SameSiteStrictMode, MaxAge: age})
	a.audit("auth.login", u.Username, "Signed in")
	return a.sessionInfo(u), nil
}
func (a *App) account(r *http.Request, u user) error {
	var c credentials
	if e := decode(r, &c); e != nil {
		return e
	}
	if a.demo {
		return errors.New("accounts disabled in demo")
	}
	ctx := r.Context()
	if strings.EqualFold(c.Username, u.Username) {
		if c.Remove {
			return errors.New("cannot remove owner")
		}
		c.Role = "owner"
	} else if !c.Remove && !slices.Contains([]string{"admin", "operator", "viewer"}, c.Role) {
		return errors.New("choose admin, operator or viewer")
	}
	if c.Remove {
		_, e := a.st.DB.ExecContext(ctx, "DELETE FROM users WHERE username=? AND role<>'owner'", c.Username)
		return e
	}
	pw, e := password(c)
	if e != nil {
		return e
	}
	return a.st.Tx(ctx, func(tx *sql.Tx) error {
		_, e := tx.ExecContext(ctx, `INSERT INTO users(id,username,role,pw_hash,created_at,pw_changed_at) VALUES(?,?,?,?,unixepoch(),unixepoch()) ON CONFLICT(username) DO UPDATE SET role=excluded.role,pw_hash=excluded.pw_hash,pw_changed_at=unixepoch()`, store.NewID("usr"), c.Username, c.Role, pw)
		if e != nil {
			return e
		}
		_, e = tx.ExecContext(ctx, "DELETE FROM sessions WHERE user_id=(SELECT id FROM users WHERE username=?)", c.Username)
		return e
	})
}
