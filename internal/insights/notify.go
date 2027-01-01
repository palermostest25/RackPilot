// SPDX-License-Identifier: Apache-2.0

package insights

import (
	"bytes"
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"crypto/tls"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"net/http"
	"net/mail"
	"net/smtp"
	"net/url"
	"reflect"
	"regexp"
	"slices"
	"strings"
	"time"

	"github.com/palermostest25/RackPilot/internal/engine"
	"github.com/palermostest25/RackPilot/internal/events"
	"github.com/palermostest25/RackPilot/internal/model"
	"github.com/palermostest25/RackPilot/internal/netx"
	"github.com/palermostest25/RackPilot/internal/store"
)

var (
	currency = regexp.MustCompile("^[A-Z]{3}$")
	topic    = regexp.MustCompile("^[A-Za-z0-9_-]{1,64}$")
)

type task struct {
	channel model.Notifier
	event   events.Event
	test    bool
}

func endpoint(raw string) (*url.URL, error) {
	u, err := url.Parse(raw)
	if err != nil || u.Scheme != "https" || u.Hostname() == "" || u.User != nil || u.RawQuery != "" || u.Fragment != "" || u.ForceQuery {
		return nil, errors.New("use HTTPS without credentials, query or fragment")
	}
	return u, nil
}
func validate(n model.Notifier) error {
	if n.Name == "" || len(n.Name) > 90 || n.CooldownSec < 0 || n.CooldownSec > 86400 || strings.ContainsAny(n.Username, "\r\n") {
		return errors.New("check channel name, username and cooldown")
	}
	sev := []model.Severity{"info", "notice", "warning", "critical"}
	if !slices.Contains(sev, n.MinSeverity) || n.QuietBypass != "" && !slices.Contains(sev, n.QuietBypass) {
		return errors.New("unknown severity")
	}
	if n.QuietStart != "" || n.QuietEnd != "" {
		_, a := model.ParseHHMM(n.QuietStart)
		_, b := model.ParseHHMM(n.QuietEnd)
		if a != nil || b != nil || n.QuietStart == n.QuietEnd {
			return errors.New("set distinct quiet start and end times")
		}
	}
	if n.TLS.ServerName != "" {
		return errors.New("use the server hostname for TLS")
	}
	if p := netx.NormalisePin(n.TLS.PinSHA256); p != "" {
		if _, err := hex.DecodeString(p); len(p) != 64 || err != nil {
			return errors.New("invalid SHA-256 pin")
		}
	}
	for k := range n.Params {
		if !slices.Contains([]string{"group", "fallback", "from", "to"}, k) {
			return errors.New("unknown channel parameter")
		}
	}
	switch n.Type {
	case "ntfy", "webhook":
		u, err := endpoint(n.URL)
		if err != nil {
			return err
		}
		if n.Type == "ntfy" && (!topic.MatchString(n.Topic) || u.Path != "" && u.Path != "/") {
			return errors.New("use a server origin and a topic of letters, numbers, hyphens or underscores")
		}
		if n.Type == "webhook" && !n.HasSecret {
			return errors.New("set a webhook HMAC key")
		}
	case "smtp":
		host, port, err := net.SplitHostPort(n.URL)
		if err != nil || !model.ValidHost(host) || port != "465" {
			return errors.New("use an implicit TLS SMTP server at host:465")
		}
		for _, k := range []string{"from", "to"} {
			a, err := mail.ParseAddress(n.Params[k])
			if err != nil || a.Address != n.Params[k] || strings.ContainsAny(a.Address, "\r\n") {
				return errors.New("enter one plain email address for sender and recipient")
			}
		}
		if (n.Username != "") != n.HasSecret {
			return errors.New("provide both SMTP login and password, or neither")
		}
	default:
		return errors.New("unsupported provider")
	}
	return nil
}
func matches(n model.Notifier, e events.Event, now time.Time) bool {
	rank := model.SeverityRank(e.Severity)
	if !n.Enabled || rank < model.SeverityRank(n.MinSeverity) {
		return false
	}
	if len(n.Events) > 0 {
		found := false
		for _, prefix := range n.Events {
			if prefix == e.Category || strings.HasPrefix(e.Category, prefix+".") {
				found = true
				break
			}
		}
		if !found {
			return false
		}
	}
	if n.QuietStart == "" || n.QuietBypass != "" && rank >= model.SeverityRank(n.QuietBypass) {
		return true
	}
	at := now.Format("15:04")
	if n.QuietStart < n.QuietEnd {
		return at < n.QuietStart || at >= n.QuietEnd
	}
	return at < n.QuietStart && at >= n.QuietEnd
}
func (s *Service) inGroup(ctx context.Context, g string, e events.Event) bool {
	if g == "" {
		return true
	}
	ids := []string{e.Target}
	if e.JobID != "" {
		if j, err := engine.LoadJob(ctx, s.st, e.JobID); err == nil {
			for _, step := range j.Steps {
				ids = append(ids, step.SystemID)
			}
		}
	}
	inv, err := engine.LoadInventory(ctx, s.st)
	if err != nil {
		return false
	}
	for _, sys := range inv.Systems {
		if slices.Contains(sys.GroupIDs, g) && (slices.Contains(ids, sys.ID) || sys.DomainID != "" && sys.DomainID == e.Target) {
			return true
		}
	}
	return false
}
func key(e events.Event) string {
	if e.Category == "schedule.warning" {
		return e.JobID
	}
	switch e.Category {
	case "schedule.blocker", "schedule.unresolved", "schedule.error", "schedule.missed":
		// The engine sends each of these once. Different problems must not
		// share one cooldown.
		return hash(e.Category + "/" + e.Target + "/" + e.Message)
	}
	return hash(e.Category + "/" + string(e.Severity) + "/" + e.JobID + "/" + e.Target)
}
func (s *Service) route(ctx context.Context, e events.Event, out chan<- task) {
	channels, err := store.List[model.Notifier](ctx, s.st, store.KindNotifier)
	if err != nil {
		return
	}
	now := time.Now().In(s.cfg.Location())
	var checked, allow bool
	for _, n := range channels {
		if !matches(n, e, now) {
			continue
		}
		if n.Type == "ntfy" && !checked {
			allow = s.routeNtfy(ctx, e)
			checked = true
		}
		if (n.Type == "ntfy" && !allow) || !s.inGroup(ctx, n.Params["group"], e) {
			continue
		}
		var recent bool
		if s.st.DB.QueryRowContext(ctx, "SELECT EXISTS(SELECT 1 FROM deliveries WHERE notifier_id=? AND dedupe_key=? AND ts>=?)", n.ID, key(e), now.Add(-time.Duration(max(1, n.CooldownSec))*time.Second).UnixMilli()).Scan(&recent) != nil || recent {
			continue
		}
		select {
		case out <- task{n, e, false}:
		case <-ctx.Done():
			return
		}
	}
}
func (s *Service) send(ctx context.Context, t task) string {
	n, e := t.channel, t.event
	attempts := 0
	state := "failed"
	reason := "Check TLS, credentials, permissions and reachability"
	retries := s.cfg.Int("notify.retry_max")
	if t.test {
		retries = 0
	}
	if s.demo {
		state = "simulated"
		reason = ""
	} else {
		for attempts <= retries {
			if attempts > 0 {
				select {
				case <-ctx.Done():
					return "failed"
				case <-time.After(time.Second << min(attempts-1, 5)):
				}
			}
			attempts++
			timeout, cancel := context.WithTimeout(ctx, 10*time.Second)
			err := s.publish(timeout, n, e)
			cancel()
			if err == nil {
				state = "sent"
				reason = ""
				break
			}
			if errors.Is(err, errChanged) {
				return "cancelled"
			}
		}
	}
	_, _ = s.st.DB.ExecContext(ctx, `INSERT INTO deliveries(ts,notifier_id,event,severity,title,state,attempts,error,dedupe_key) VALUES(?,?,?,?,?,?,?,?,?)`, time.Now().UnixMilli(), n.ID, e.Category, e.Severity, e.Category, state, attempts, reason, key(e))
	if state == "failed" {
		s.bus.Emit(ctx, events.Event{Category: "notification.failed", Target: n.ID, Severity: model.SevWarning, Message: "Notification delivery failed. Check channel history."})
		if id := n.Params["fallback"]; !t.test && id != "" && id != n.ID {
			other, err := store.Get[model.Notifier](ctx, s.st, store.KindNotifier, id)
			if err == nil && other.Enabled {
				s.send(ctx, task{other, events.Event{TS: time.Now(), Category: "notification.failed", Target: n.ID, Severity: model.SevWarning}, true})
			}
		}
	}
	return state
}

var errChanged = errors.New("channel changed")

func (s *Service) publish(ctx context.Context, n model.Notifier, e events.Event) error {
	if s.demo {
		return errors.New("demo cannot publish")
	}
	if err := validate(n); err != nil {
		return err
	}
	// Compare against current config before resolving credentials for queued work.
	s.edit.Lock()
	current, err := store.Get[model.Notifier](ctx, s.st, store.KindNotifier, n.ID)
	if err != nil || !reflect.DeepEqual(n, current) {
		s.edit.Unlock()
		return errChanged
	}
	secret := ""
	if n.HasSecret {
		secret, err = s.vault.Get(ctx, n.SecretID())
		if err != nil {
			s.edit.Unlock()
			return err
		}
	}
	base := strings.TrimRight(s.cfg.String("general.base_url"), "/")
	if u, err := endpoint(base); err != nil || u.Path != "" {
		base = ""
	}
	var buttons []action
	if n.Type == "ntfy" {
		buttons = s.actions(ctx, n, e, base)
	}
	s.edit.Unlock()
	// Never forward raw audit details, provider errors or credentials.
	title := s.cfg.String("general.display_name") + " · " + string(e.Severity)
	msg := strings.ReplaceAll(e.Category, ".", " · ") + " at " + e.TS.In(s.cfg.Location()).Format("Mon 15:04 MST")
	switch e.Category {
	case "schedule.warning":
		j, err := engine.LoadJob(ctx, s.st, e.JobID)
		if err == nil && j.Meta.TestRun && j.Kind == "shutdown" && j.State == engine.JobPending && time.Now().Before(j.NotBefore) && !j.DryRun {
			msg = "Live shutdown test at " + j.NotBefore.In(s.cfg.Location()).Format("15:04 MST") + " · automatic startup ten minutes after shutdown"
			break
		}
		if err != nil || !eligible(j, time.Now()) {
			return errChanged
		}
		msg = fmt.Sprintf("Shutdown in %.0f min at %s · %d plan steps", time.Until(j.NotBefore).Minutes(), j.NotBefore.In(s.cfg.Location()).Format("15:04 MST"), len(j.Steps))
		if j.DryRun {
			msg = "Dry run · " + msg
		}
	case "job.completed":
		if j, err := engine.LoadJob(ctx, s.st, e.JobID); err == nil && !j.DryRun && (j.Kind == "shutdown" || j.Kind == "startup") {
			msg = map[string]string{"startup": "Startup", "shutdown": "Shutdown"}[j.Kind] + " plan completed at " + e.TS.In(s.cfg.Location()).Format("15:04 MST")
			if j.Kind == "startup" && s.afterFailure(ctx, j.ID) {
				msg += " · recovered after last night's incomplete shutdown"
			}
			for _, step := range j.Steps {
				if step.State == "done_unverified" {
					msg += " · some power states unverified"
					break
				}
			}
		}
	case "job.blocked", "job.failed":
		if j, err := engine.LoadJob(ctx, s.st, e.JobID); err == nil {
			if headline, reasons := j.Problem(); headline != "" {
				msg = public(strings.Join(append([]string{headline}, reasons[:min(len(reasons), 3)]...), " "))
				if e.Category == "job.blocked" && j.Kind == "shutdown" && j.Meta.ScheduleID != "" {
					msg += " Nothing was forced off. If you shut the named guest down tonight, RackPilot finishes the rest."
				}
			}
		}
	case "job.aborted", "job.missed", "job.waiting", "schedule.blocker", "schedule.unresolved", "schedule.error", "schedule.missed", "schedule.recovery":
		if e.Message != "" {
			msg = public(e.Message)
		}
	case "summary.daily":
		msg = e.Message
	case "climate.auto_on", "climate.auto_off", "climate.fault":
		msg = e.Message
	case "notification.test":
		msg = "Test notification. Open the controller over your trusted network."
	}
	link := ""
	if base != "" {
		link = base + "/#notifications"
	}
	if n.Type == "smtp" {
		return sendMail(ctx, n, secret, msg+"\r\n"+link)
	}
	u, _ := endpoint(n.URL)
	client, err := netx.Client(n.TLS, u.Hostname(), 8*time.Second)
	if err != nil {
		return err
	}
	defer client.CloseIdleConnections()
	body := map[string]any{"event": e.Category, "severity": e.Severity, "time": e.TS, "message": msg, "job_id": e.JobID, "link": link}
	if n.Type == "ntfy" {
		body = map[string]any{"topic": n.Topic, "title": title, "message": msg, "priority": 2 + model.SeverityRank(e.Severity)}
		if len(buttons) > 0 {
			body["actions"] = buttons
			body["click"] = link
		}
	}
	payload, err := json.Marshal(body)
	if err != nil {
		return err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, n.URL, bytes.NewReader(payload))
	if err != nil {
		return err
	}
	req.Header.Set("Content-Type", "application/json")
	if n.Type == "webhook" {
		mac := hmac.New(sha256.New, []byte(secret))
		mac.Write(payload)
		req.Header.Set("X-Signature-256", "sha256="+hex.EncodeToString(mac.Sum(nil)))
	} else if secret != "" {
		if n.Username != "" {
			req.SetBasicAuth(n.Username, secret)
		} else {
			req.Header.Set("Authorization", "Bearer "+secret)
		}
	}
	resp, err := client.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return errors.New("provider rejected delivery")
	}
	return nil
}
func sendMail(ctx context.Context, n model.Notifier, password, msg string) error {
	host, _, _ := net.SplitHostPort(n.URL)
	cfg, err := netx.TLSConfig(n.TLS, host)
	if err != nil {
		return err
	}
	d := tls.Dialer{NetDialer: netx.Dialer(8 * time.Second), Config: cfg}
	conn, err := d.DialContext(ctx, "tcp", n.URL)
	if err != nil {
		return err
	}
	defer conn.Close()
	deadline, _ := ctx.Deadline()
	if err := conn.SetDeadline(deadline); err != nil {
		return err
	}
	c, err := smtp.NewClient(conn, host)
	if err != nil {
		return err
	}
	defer c.Close()
	if password != "" {
		if err = c.Auth(smtp.PlainAuth("", n.Username, password, host)); err != nil {
			return err
		}
	}
	from, to := n.Params["from"], n.Params["to"]
	if err = c.Mail(from); err != nil {
		return err
	}
	if err = c.Rcpt(to); err != nil {
		return err
	}
	w, err := c.Data()
	if err != nil {
		return err
	}
	if _, err = fmt.Fprintf(w, "From: %s\r\nTo: %s\r\nSubject: Power management alert\r\nContent-Type: text/plain; charset=UTF-8\r\n\r\n%s\r\n", from, to, msg); err != nil {
		return err
	}
	if err = w.Close(); err != nil {
		return err
	}
	// The server accepted the message; a lost QUIT reply must not cause a
	// duplicate delivery on retry.
	_ = c.Quit()
	return nil
}
