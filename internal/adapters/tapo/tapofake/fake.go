// SPDX-License-Identifier: Apache-2.0

// Package tapofake is an in-process KLAP plug for tests. Its crypto is
// written independently of package tapo so the two check each other.
package tapofake

import (
	"bytes"
	"crypto/aes"
	"crypto/cipher"
	"crypto/rand"
	"crypto/sha1"
	"crypto/sha256"
	"encoding/base64"
	"encoding/binary"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"sync"
)

// Device implements the plug side of the KLAP handshake and the four
// methods the client uses.
type Device struct {
	Server   *httptest.Server
	DeviceID string
	Model    string
	mu       sync.Mutex
	on       bool
	powerMW  float64
	user     string
	pass     string
	sessions map[string]*fakeSession
	// Calls records every method name received, in order.
	Calls []string
	// Unsupported makes handshake1 answer 404 (newer TPAP-only firmware).
	Unsupported bool
	// HandshakeStatus overrides handshake1's HTTP status when non-zero (e.g. 403).
	HandshakeStatus int
	// IgnoreSwitch acknowledges set_device_info without changing state.
	IgnoreSwitch bool
	// ExpireNext makes the next request answer 403 once.
	ExpireNext bool
	// OmitField simulates firmware returning incomplete device or energy data.
	OmitField string
}

type fakeSession struct {
	local, remote []byte
	ready         bool
	key, iv, sig  []byte
}

// New starts a fake plug that accepts the given account.
func New(user, pass string, on bool) *Device {
	id := make([]byte, 20)
	_, _ = rand.Read(id)
	f := &Device{DeviceID: strings.ToUpper(hex.EncodeToString(id)), Model: "P110M", on: on, powerMW: 42500, user: user, pass: pass, sessions: map[string]*fakeSession{}}
	f.Server = httptest.NewServer(http.HandlerFunc(f.serve))
	return f
}

// Addr returns host:port for the client.
func (f *Device) Addr() string { return strings.TrimPrefix(f.Server.URL, "http://") }

// Close stops the server.
func (f *Device) Close() { f.Server.Close() }

// On reports the relay state.
func (f *Device) On() bool { f.mu.Lock(); defer f.mu.Unlock(); return f.on }

// SetOn changes the relay state as if pressed by hand.
func (f *Device) SetOn(v bool) { f.mu.Lock(); f.on = v; f.mu.Unlock() }

// SetPowerMW changes the metered draw reported by get_energy_usage when on.
func (f *Device) SetPowerMW(v float64) { f.mu.Lock(); f.powerMW = v; f.mu.Unlock() }

// Methods returns a copy of the recorded calls.
func (f *Device) Methods() []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]string{}, f.Calls...)
}

func (f *Device) serve(w http.ResponseWriter, r *http.Request) {
	f.mu.Lock()
	defer f.mu.Unlock()
	body, _ := io.ReadAll(io.LimitReader(r.Body, 1<<16))
	sid := ""
	if c, err := r.Cookie("TP_SESSIONID"); err == nil {
		sid = c.Value
	}
	switch r.URL.Path {
	case "/app/handshake1":
		if f.HandshakeStatus != 0 {
			w.WriteHeader(f.HandshakeStatus)
			return
		}
		if f.Unsupported || len(body) != 16 {
			http.NotFound(w, r)
			return
		}
		s := &fakeSession{local: body, remote: make([]byte, 16)}
		_, _ = rand.Read(s.remote)
		idb := make([]byte, 16)
		_, _ = rand.Read(idb)
		id := hex.EncodeToString(idb)
		f.sessions[id] = s
		w.Header().Add("Set-Cookie", "TP_SESSIONID="+id+";TIMEOUT=86400")
		_, _ = w.Write(append(append([]byte{}, s.remote...), sum(s.local, s.remote, authHash([]byte(f.user), []byte(f.pass)))...))
	case "/app/handshake2":
		s := f.sessions[sid]
		auth := authHash([]byte(f.user), []byte(f.pass))
		if s == nil || !bytes.Equal(body, sum(s.remote, s.local, auth)) {
			w.WriteHeader(http.StatusForbidden)
			return
		}
		secret := append(append(append([]byte{}, s.local...), s.remote...), auth...)
		s.key = sum([]byte("lsk"), secret)[:16]
		s.sig = sum([]byte("ldk"), secret)[:28]
		ivh := sum([]byte("iv"), secret)
		s.iv = append(append([]byte{}, ivh[:12]...), ivh[28:]...)
		s.ready = true
	case "/app/request":
		s := f.sessions[sid]
		if s == nil || !s.ready || f.ExpireNext {
			f.ExpireNext = false
			w.WriteHeader(http.StatusForbidden)
			return
		}
		seq, err := strconv.ParseInt(r.URL.Query().Get("seq"), 10, 64)
		if err != nil || len(body) < 48 {
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		var sb [4]byte
		binary.BigEndian.PutUint32(sb[:], uint32(int32(seq)))
		iv := append(append([]byte{}, s.iv[:12]...), sb[:]...)
		if !bytes.Equal(body[:32], sum(s.sig, sb[:], body[32:])) {
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		pt, err := decrypt(s.key, iv, body[32:])
		if err != nil {
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		var req struct {
			Method string          `json:"method"`
			Params json.RawMessage `json:"params"`
		}
		_ = json.Unmarshal(pt, &req)
		f.Calls = append(f.Calls, req.Method)
		resp := map[string]any{"error_code": 0}
		switch req.Method {
		case "get_device_info":
			resp["result"] = map[string]any{"device_id": f.DeviceID, "model": f.Model, "nickname": base64.StdEncoding.EncodeToString([]byte("Rack plug")), "mac": "02-00-5E-00-53-01", "fw_ver": "1.0.0 Build 000000 Rel.00000", "hw_ver": "1.0", "device_on": f.on, "on_time": 120, "rssi": -50}
		case "get_energy_usage":
			p := f.powerMW
			if !f.on {
				p = 0
			}
			resp["result"] = map[string]any{"current_power": p, "today_energy": 512, "month_energy": 9100, "today_runtime": 600}
		case "set_device_info":
			var p struct {
				DeviceOn *bool `json:"device_on"`
			}
			if json.Unmarshal(req.Params, &p) != nil || p.DeviceOn == nil {
				resp["error_code"] = -1008
				break
			}
			if !f.IgnoreSwitch {
				f.on = *p.DeviceOn
			}
		default:
			resp["error_code"] = -1002
		}
		if fields, ok := resp["result"].(map[string]any); ok {
			delete(fields, f.OmitField)
		}
		out, _ := json.Marshal(resp)
		ct := encrypt(s.key, iv, out)
		_, _ = w.Write(append(sum(s.sig, sb[:], ct), ct...))
	default:
		http.NotFound(w, r)
	}
}

func sum(parts ...[]byte) []byte {
	h := sha256.New()
	for _, p := range parts {
		h.Write(p)
	}
	return h.Sum(nil)
}

func authHash(user, pass []byte) []byte {
	u, p := sha1.Sum(user), sha1.Sum(pass)
	return sum(u[:], p[:])
}

func encrypt(key, iv, plain []byte) []byte {
	block, _ := aes.NewCipher(key)
	pad := aes.BlockSize - len(plain)%aes.BlockSize
	buf := append(append([]byte{}, plain...), bytes.Repeat([]byte{byte(pad)}, pad)...)
	cipher.NewCBCEncrypter(block, iv).CryptBlocks(buf, buf)
	return buf
}

func decrypt(key, iv, ct []byte) ([]byte, error) {
	if len(ct) == 0 || len(ct)%aes.BlockSize != 0 {
		return nil, errors.New("bad length")
	}
	block, _ := aes.NewCipher(key)
	buf := append([]byte{}, ct...)
	cipher.NewCBCDecrypter(block, iv).CryptBlocks(buf, buf)
	pad := int(buf[len(buf)-1])
	if pad < 1 || pad > aes.BlockSize {
		return nil, errors.New("bad padding")
	}
	return buf[:len(buf)-pad], nil
}
