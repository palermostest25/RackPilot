// SPDX-License-Identifier: Apache-2.0

// Package wire is shared by the controller and standalone agent.
package wire

import (
	"crypto/ed25519"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
)

type Info struct {
	Hostname, OS, Arch, Release, Version string
	MACs                                 []string
	Uptime                               int64
	Warning, LastResult, LastOperation   string
	// LastWake and WakeResult report the most recent Wake-on-LAN relay request.
	LastWake, WakeResult string `json:",omitempty"`
}
type Claim struct {
	Token string
	Key   []byte
	Info  Info
}
type Identity struct{ ID string }
type Challenge struct{ Nonce string }
type Report struct {
	ID, Nonce, Accept string
	Info              Info
}

func (r Report) Bytes() []byte {
	b, _ := json.Marshal(r)
	return append([]byte("RackPilot heartbeat v1\n"), b...)
}

type Heartbeat struct {
	Report
	Signature []byte
}
type Reply struct {
	Nonce, Status, Action, Operation string
	// Wake asks an approved agent to send a magic packet on its LAN. It is
	// harmless to repeat and never carries credentials.
	Wake *Wake `json:",omitempty"`
}

// Wake is a Wake-on-LAN relay request.
type Wake struct {
	ID, MAC, Broadcast string
	Port, Repeats      int
}

func Fingerprint(key ed25519.PublicKey) string {
	sum := sha256.Sum256(key)
	return hex.EncodeToString(sum[:])
}
