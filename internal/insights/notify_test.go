// SPDX-License-Identifier: Apache-2.0

package insights

import (
	"bufio"
	"context"
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"crypto/tls"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/palermostest25/RackPilot/internal/events"
	"github.com/palermostest25/RackPilot/internal/model"
	"github.com/palermostest25/RackPilot/internal/netx"
	"github.com/palermostest25/RackPilot/internal/secrets"
	"github.com/palermostest25/RackPilot/internal/settings"
	"github.com/palermostest25/RackPilot/internal/store"
)

func newService(t *testing.T) *Service {
	t.Helper()
	ctx := context.Background()
	dir := t.TempDir()
	if _, err := store.InitDataDir(dir); err != nil {
		t.Fatal(err)
	}
	st, err := store.Open(ctx, dir, store.Options{})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { st.Close() })
	key, err := secrets.LoadOrCreateKey(dir, true)
	if err != nil {
		t.Fatal(err)
	}
	v, err := secrets.New(st, key)
	if err != nil {
		t.Fatal(err)
	}
	cfg, err := settings.New(ctx, st)
	if err != nil {
		t.Fatal(err)
	}
	netx.BlockLoopback.Store(false)
	t.Cleanup(func() { netx.BlockLoopback.Store(true) })
	return New(st, v, events.New(st), cfg, nil, false)
}

// saveChannel stores a notifier and its secret like the API does.
func saveChannel(t *testing.T, s *Service, n model.Notifier, secret string) model.Notifier {
	t.Helper()
	ctx := context.Background()
	if secret != "" {
		n.HasSecret = true
		if err := s.vault.Put(ctx, n.SecretID(), n.Name, secret); err != nil {
			t.Fatal(err)
		}
	}
	if err := validate(n); err != nil {
		t.Fatalf("valid channel refused: %v", err)
	}
	if err := s.st.Put(ctx, store.KindNotifier, n.ID, n); err != nil {
		t.Fatal(err)
	}
	return n
}

func TestValidateRejectsUnsafeChannels(t *testing.T) {
	base := model.Notifier{ID: "n", Name: "phone", Type: "ntfy", URL: "https://ntfy.example.invalid", Topic: "rack", MinSeverity: "warning"}
	if err := validate(base); err != nil {
		t.Fatalf("baseline refused: %v", err)
	}
	cases := map[string]func(n *model.Notifier){
		"plain http":            func(n *model.Notifier) { n.URL = "http://ntfy.example.invalid" },
		"credentials in URL":    func(n *model.Notifier) { n.URL = "https://u:p@ntfy.example.invalid" },
		"query string":          func(n *model.Notifier) { n.URL = "https://ntfy.example.invalid/?auth=x" },
		"topic in path":         func(n *model.Notifier) { n.URL = "https://ntfy.example.invalid/rack" },
		"bad topic":             func(n *model.Notifier) { n.Topic = "rack/../admin" },
		"header injection":      func(n *model.Notifier) { n.Username = "a\r\nX-Evil: 1" },
		"unknown severity":      func(n *model.Notifier) { n.MinSeverity = "loud" },
		"equal quiet times":     func(n *model.Notifier) { n.QuietStart, n.QuietEnd = "22:00", "22:00" },
		"unknown parameter":     func(n *model.Notifier) { n.Params = map[string]string{"cmd": "x"} },
		"webhook without HMAC":  func(n *model.Notifier) { n.Type, n.Topic = "webhook", "" },
		"smtp without TLS port": func(n *model.Notifier) { n.Type, n.URL, n.Topic = "smtp", "mail.example.invalid:25", "" },
		"unsupported provider":  func(n *model.Notifier) { n.Type = "telegram" },
	}
	for name, mutate := range cases {
		n := base
		mutate(&n)
		if validate(n) == nil {
			t.Errorf("%s accepted", name)
		}
	}
	mail := model.Notifier{ID: "m", Name: "mail", Type: "smtp", URL: "mail.example.invalid:465", MinSeverity: "info", Params: map[string]string{"from": "rack@example.invalid", "to": "Owner <owner@example.invalid>"}}
	if validate(mail) == nil {
		t.Fatal("display-name recipient accepted")
	}
}

func TestQuietHoursAndSeverityRouting(t *testing.T) {
	n := model.Notifier{Enabled: true, MinSeverity: "warning", QuietStart: "22:00", QuietEnd: "07:00", QuietBypass: "critical", Events: []string{"ups"}}
	at := func(hhmm string) time.Time {
		v, _ := time.Parse("15:04", hhmm)
		return v
	}
	warn := events.Event{Category: "ups.on_battery", Severity: model.SevWarning}
	crit := events.Event{Category: "ups.critical", Severity: model.SevCritical}
	if !matches(n, warn, at("12:00")) {
		t.Fatal("daytime warning dropped")
	}
	if matches(n, warn, at("23:30")) || matches(n, warn, at("06:59")) {
		t.Fatal("warning delivered during quiet hours across midnight")
	}
	if !matches(n, warn, at("07:00")) {
		t.Fatal("quiet hours did not end at 07:00")
	}
	if !matches(n, crit, at("02:00")) {
		t.Fatal("critical did not bypass quiet hours")
	}
	if matches(n, events.Event{Category: "ups.blip", Severity: model.SevInfo}, at("12:00")) {
		t.Fatal("below minimum severity delivered")
	}
	if matches(n, events.Event{Category: "upsilon.x", Severity: model.SevCritical}, at("12:00")) {
		t.Fatal("event prefix matched a different category")
	}
	n.Enabled = false
	if matches(n, crit, at("12:00")) {
		t.Fatal("disabled channel delivered")
	}
}

type capture struct {
	mu     sync.Mutex
	header http.Header
	body   []byte
	status int
}

func (c *capture) server(t *testing.T) *httptest.Server {
	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		b, _ := io.ReadAll(r.Body)
		c.mu.Lock()
		c.header, c.body = r.Header.Clone(), b
		status := c.status
		c.mu.Unlock()
		if status == 0 {
			status = 200
		}
		w.WriteHeader(status)
	}))
	t.Cleanup(srv.Close)
	return srv
}

func TestWebhookIsSignedAndCarriesNoSecret(t *testing.T) {
	s := newService(t)
	var c capture
	srv := c.server(t)
	const key = "webhook-shared-key-for-tests"
	n := saveChannel(t, s, model.Notifier{ID: "w", Name: "hook", Type: "webhook", Enabled: true, URL: srv.URL, MinSeverity: "info", TLS: model.TLSConfig{PinSHA256: netx.Fingerprint(srv.Certificate().Raw)}}, key)
	ev := events.Event{TS: time.Now(), Category: "ups.on_battery", Severity: model.SevWarning, Message: "internal detail must not leak"}
	if err := s.publish(context.Background(), n, ev); err != nil {
		t.Fatal(err)
	}
	mac := hmac.New(sha256.New, []byte(key))
	mac.Write(c.body)
	if got, want := c.header.Get("X-Signature-256"), "sha256="+hex.EncodeToString(mac.Sum(nil)); got != want {
		t.Fatalf("signature %q, want %q", got, want)
	}
	var body map[string]any
	if err := json.Unmarshal(c.body, &body); err != nil || body["event"] != "ups.on_battery" {
		t.Fatalf("payload %s", c.body)
	}
	if strings.Contains(string(c.body), key) || strings.Contains(string(c.body), "internal detail") || c.header.Get("Authorization") != "" {
		t.Fatalf("secret or raw detail forwarded: %s", c.body)
	}
}

func TestNtfyBearerTokenAndPinMismatch(t *testing.T) {
	s := newService(t)
	var c capture
	srv := c.server(t)
	n := saveChannel(t, s, model.Notifier{ID: "p", Name: "phone", Type: "ntfy", Enabled: true, URL: srv.URL, Topic: "rack", MinSeverity: "info", TLS: model.TLSConfig{PinSHA256: netx.Fingerprint(srv.Certificate().Raw)}}, "tk_example")
	ev := events.Event{TS: time.Now(), Category: "ups.critical", Severity: model.SevCritical}
	if err := s.publish(context.Background(), n, ev); err != nil {
		t.Fatal(err)
	}
	if c.header.Get("Authorization") != "Bearer tk_example" {
		t.Fatalf("auth header %q", c.header.Get("Authorization"))
	}
	var body map[string]any
	_ = json.Unmarshal(c.body, &body)
	if body["topic"] != "rack" || body["priority"].(float64) != 5 {
		t.Fatalf("ntfy payload %v", body)
	}
	if _, ok := body["actions"]; ok {
		t.Fatal("action buttons sent without a configured HTTPS base URL")
	}
	// A different certificate must be refused, not trusted.
	n.TLS.PinSHA256 = strings.Repeat("ab", 32)
	if err := s.st.Put(context.Background(), store.KindNotifier, n.ID, n); err != nil {
		t.Fatal(err)
	}
	if err := s.publish(context.Background(), n, ev); err == nil {
		t.Fatal("pin mismatch accepted")
	}
}

func TestFailedDeliveryIsRecordedAndAlerted(t *testing.T) {
	s := newService(t)
	c := capture{status: 500}
	srv := c.server(t)
	if _, err := s.cfg.Update(context.Background(), map[string]any{"notify.retry_max": 0.0}); err != nil {
		t.Fatal(err)
	}
	n := saveChannel(t, s, model.Notifier{ID: "p", Name: "phone", Type: "ntfy", Enabled: true, URL: srv.URL, Topic: "rack", MinSeverity: "info", TLS: model.TLSConfig{PinSHA256: netx.Fingerprint(srv.Certificate().Raw)}}, "")
	sub, cancel := s.bus.Subscribe(8)
	defer cancel()
	if got := s.send(context.Background(), task{channel: n, event: events.Event{TS: time.Now(), Category: "ups.on_battery", Severity: model.SevWarning}}); got != "failed" {
		t.Fatalf("state %s", got)
	}
	var state, reason string
	if err := s.st.DB.QueryRow("SELECT state, error FROM deliveries WHERE notifier_id='p'").Scan(&state, &reason); err != nil || state != "failed" || reason == "" {
		t.Fatalf("delivery history %q %q %v", state, reason, err)
	}
	select {
	case e := <-sub:
		if e.Category != "notification.failed" {
			t.Fatalf("event %s", e.Category)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("no notification.failed event")
	}
}

// fakeSMTP is a minimal implicit-TLS SMTP server that records one message.
func fakeSMTP(t *testing.T) (addr, pin string, got chan string) {
	t.Helper()
	srv := httptest.NewTLSServer(nil)
	cert := srv.TLS
	srv.Close()
	ln, err := tls.Listen("tcp", "127.0.0.1:0", &tls.Config{Certificates: cert.Certificates})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { ln.Close() })
	got = make(chan string, 1)
	handle := func(conn net.Conn) {
		defer conn.Close()
		r := bufio.NewReader(conn)
		say := func(s string) { _, _ = conn.Write([]byte(s + "\r\n")) }
		say("220 fake ESMTP")
		var log strings.Builder
		for {
			line, err := r.ReadString('\n')
			if err != nil {
				return
			}
			cmd := strings.ToUpper(strings.TrimSpace(line))
			log.WriteString(strings.TrimSpace(line) + "\n")
			switch {
			case strings.HasPrefix(cmd, "EHLO"):
				say("250-fake\r\n250 AUTH PLAIN")
			case strings.HasPrefix(cmd, "AUTH PLAIN"):
				raw, _ := base64.StdEncoding.DecodeString(strings.Fields(strings.TrimSpace(line))[2])
				if string(raw) != "\x00alerts\x00smtp-pass" {
					say("535 bad credentials")
					continue
				}
				say("235 ok")
			case strings.HasPrefix(cmd, "MAIL"), strings.HasPrefix(cmd, "RCPT"):
				say("250 ok")
			case cmd == "DATA":
				say("354 go")
				for {
					l, err := r.ReadString('\n')
					if err != nil {
						return
					}
					if l == ".\r\n" {
						break
					}
					log.WriteString(l)
				}
				say("250 queued")
				select {
				case got <- log.String():
				default:
				}
			case cmd == "QUIT":
				say("221 bye")
				return
			default:
				say("250 ok")
			}
		}
	}
	go func() {
		for {
			conn, err := ln.Accept()
			if err != nil {
				return
			}
			go handle(conn)
		}
	}()
	return ln.Addr().String(), netx.Fingerprint(cert.Certificates[0].Certificate[0]), got
}

func TestSMTPImplicitTLSWithAuth(t *testing.T) {
	s := newService(t)
	addr, pin, got := fakeSMTP(t)
	n := model.Notifier{ID: "m", Name: "mail", Type: "smtp", Enabled: true, URL: "mail.example.invalid:465", Username: "alerts", MinSeverity: "info", Params: map[string]string{"from": "rack@example.invalid", "to": "owner@example.invalid"}, TLS: model.TLSConfig{PinSHA256: pin}}
	n = saveChannel(t, s, n, "smtp-pass")
	// validate() insists on port 465; dial the fake listener directly.
	n.URL = addr
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	if err := sendMail(ctx, n, "smtp-pass", "UPS on battery"); err != nil {
		t.Fatal(err)
	}
	select {
	case log := <-got:
		for _, want := range []string{"MAIL FROM:<rack@example.invalid>", "RCPT TO:<owner@example.invalid>", "Subject: Power management alert", "UPS on battery"} {
			if !strings.Contains(log, want) {
				t.Fatalf("missing %q in\n%s", want, log)
			}
		}
		if strings.Contains(log, "smtp-pass") {
			t.Fatal("password appeared in clear text")
		}
	case <-time.After(5 * time.Second):
		t.Fatal("no message")
	}
	if err := sendMail(ctx, n, "wrong", "x"); err == nil {
		t.Fatal("bad credentials accepted")
	}
}

func TestPhoneActionTokensAreSingleUseAndExpire(t *testing.T) {
	s := newService(t)
	ctx := context.Background()
	mint := func(expires time.Time) string {
		raw := make([]byte, 32)
		if _, err := rand.Read(raw); err != nil {
			t.Fatal(err)
		}
		token := base64.RawURLEncoding.EncodeToString(raw)
		if _, err := s.st.DB.ExecContext(ctx, `INSERT INTO action_tokens(hash,action,scope,recipient,state_tag,created_at,expires_at) VALUES(?,?,?,?,?,?,?)`, hash(token), "skip", "job-missing", "p", "t", time.Now().Add(-time.Second).UnixMilli(), expires.UnixMilli()); err != nil {
			t.Fatal(err)
		}
		return token
	}
	post := func(token string, mutate func(*http.Request)) int {
		r := httptest.NewRequest(http.MethodPost, "/api/v1/mobile/action", nil)
		r.Header.Set("X-Plan-Action", token)
		if mutate != nil {
			mutate(r)
		}
		w := httptest.NewRecorder()
		s.mobile(w, r)
		return w.Code
	}
	live := mint(time.Now().Add(time.Hour))
	if code := post(live, func(r *http.Request) { r.Header.Set("Origin", "https://evil.example.invalid") }); code != 403 {
		t.Fatalf("cross-origin browser request: %d", code)
	}
	if code := post(live, func(r *http.Request) { r.Header.Set("Cookie", "rackpilot=x") }); code != 403 {
		t.Fatalf("cookie-bearing request: %d", code)
	}
	if code := post("short", nil); code != 403 {
		t.Fatalf("malformed token: %d", code)
	}
	// The job no longer exists, so the claim is consumed but nothing applies.
	if code := post(live, nil); code != 409 {
		t.Fatalf("first use: %d", code)
	}
	if code := post(live, nil); code != 403 {
		t.Fatalf("replay accepted: %d", code)
	}
	if code := post(mint(time.Now().Add(-time.Minute)), nil); code != 403 {
		t.Fatalf("expired token accepted: %d", code)
	}
	var outcome string
	if err := s.st.DB.QueryRow("SELECT outcome FROM action_tokens WHERE hash=?", hash(live)).Scan(&outcome); err != nil || outcome != "rejected" {
		t.Fatalf("outcome %q %v", outcome, err)
	}
}

func TestNtfyRoutingDeduplicatesAndSuppressesChatter(t *testing.T) {
	s := newService(t)
	ctx := context.Background()
	sc := model.Schedule{ID: "night", Name: "Night", Enabled: true}
	if err := s.st.Put(ctx, store.KindSchedule, sc.ID, sc); err != nil {
		t.Fatal(err)
	}
	now := time.Now().UnixMilli()
	addJob := func(id, kind, occ string, dry int) {
		t.Helper()
		_, err := s.st.DB.ExecContext(ctx, `INSERT INTO jobs(id,kind,occurrence_key,state,dry_run,reason,priority,requested_by,policy_version,created_at,updated_at,not_before,snapshot,plan,summary) VALUES(?,?,?,?,?,?,?,?,?,?,?,?,?,?,?)`,
			id, kind, occ, "pending", dry, "test", 50, "scheduler", 1, now, now, now, "{}", "{}", "")
		if err != nil {
			t.Fatal(err)
		}
	}
	addJob("j_down", "shutdown", "sched:night:2026-12-20:shutdown", 0)
	addJob("j_up", "startup", "sched:night:2026-12-20:startup", 0)
	addJob("j_test", "shutdown", "test-down:1", 0)

	// Noisy activity/progress/changes are off by default; UPS and critical still pass.
	for _, ev := range []events.Event{
		{Category: "auth.login", Severity: model.SevNotice},
		{Category: "api.plan", Severity: model.SevNotice},
		{Category: "controller.started", Severity: model.SevNotice},
		{Category: "update.requested", Severity: model.SevNotice},
		{Category: "job.created", Severity: model.SevNotice, JobID: "j_down"},
		{Category: "job.started", Severity: model.SevNotice, JobID: "j_down"},
		{Category: "step.blocked", Severity: model.SevWarning, JobID: "j_down"},
		{Category: "schedule.delayed", Severity: model.SevNotice},
		{Category: "job.delayed", Severity: model.SevNotice, JobID: "j_down"},
		{Category: "mobile.paired", Severity: model.SevNotice},
	} {
		if s.routeNtfy(ctx, ev) {
			t.Errorf("noisy event %s allowed by default", ev.Category)
		}
	}
	for _, ev := range []events.Event{
		{Category: "ups.on_battery", Severity: model.SevWarning},
		{Category: "job.failed", Severity: model.SevWarning, JobID: "j_down"},
		{Category: "job.failed", Severity: model.SevWarning, JobID: "j_test"},
		{Category: "step.critical", Severity: model.SevCritical, JobID: "j_down"},
		{Category: "backup.failed", Severity: model.SevNotice},
	} {
		if !s.routeNtfy(ctx, ev) {
			t.Errorf("important event %s suppressed by default", ev.Category)
		}
	}

	// Unpaired: routes set to "app" fall back to ntfy.
	if !s.routeNtfy(ctx, events.Event{Category: "schedule.warning", Severity: model.SevWarning, JobID: "j_down"}) {
		t.Fatal("unpaired warning did not fall back to ntfy")
	}
	if !s.routeNtfy(ctx, events.Event{Category: "job.completed", Severity: model.SevNotice, JobID: "j_down"}) {
		t.Fatal("unpaired shutdown completion did not fall back to ntfy")
	}

	// Once a phone is paired, "app" routes suppress ntfy to prevent duplicate alerts.
	if _, err := s.st.DB.ExecContext(ctx, `INSERT INTO devices(id,name,platform,token_hash,created_at,created_by,last_seen) VALUES('d1','Phone','ios','h',?, 'owner', ?)`, now, now); err != nil {
		t.Fatal(err)
	}
	if s.routeNtfy(ctx, events.Event{Category: "schedule.warning", Severity: model.SevWarning, JobID: "j_down"}) {
		t.Fatal("paired warning still sent to ntfy")
	}
	if s.routeNtfy(ctx, events.Event{Category: "job.completed", Severity: model.SevNotice, JobID: "j_down"}) {
		t.Fatal("paired shutdown completion still sent to ntfy")
	}
	if s.routeNtfy(ctx, events.Event{Category: "job.completed", Severity: model.SevNotice, JobID: "j_up"}) {
		t.Fatal("paired startup completion still sent to ntfy")
	}
	// Routine failures default to ntfy even when paired, and test runs never suppress ntfy.
	if !s.routeNtfy(ctx, events.Event{Category: "job.failed", Severity: model.SevWarning, JobID: "j_down"}) {
		t.Fatal("paired failure suppressed from ntfy")
	}
	if !s.routeNtfy(ctx, events.Event{Category: "schedule.warning", Severity: model.SevWarning, JobID: "j_test"}) {
		t.Fatal("test run warning suppressed from ntfy")
	}

	// A schedule requiring a warning delivery receipt forces ntfy even when routed to app or off.
	sc.BlockIfWarningUndelivered = true
	if err := s.st.Put(ctx, store.KindSchedule, sc.ID, sc); err != nil {
		t.Fatal(err)
	}
	if _, err := s.cfg.Update(ctx, map[string]any{"notify.route_warning": "off"}); err != nil {
		t.Fatal(err)
	}
	if !s.routeNtfy(ctx, events.Event{Category: "schedule.warning", Severity: model.SevWarning, JobID: "j_down"}) {
		t.Fatal("receipt-required warning suppressed from ntfy")
	}

	// Explicit opt-in re-enables activity or progress on ntfy.
	if _, err := s.cfg.Update(ctx, map[string]any{"notify.route_activity": "ntfy", "notify.route_progress": "ntfy"}); err != nil {
		t.Fatal(err)
	}
	if !s.routeNtfy(ctx, events.Event{Category: "auth.login", Severity: model.SevNotice}) {
		t.Fatal("opted-in auth.login suppressed")
	}
	if !s.routeNtfy(ctx, events.Event{Category: "job.started", Severity: model.SevNotice, JobID: "j_down"}) {
		t.Fatal("opted-in job.started suppressed")
	}
}
