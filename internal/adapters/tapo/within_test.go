// SPDX-License-Identifier: Apache-2.0
package tapo

import (
	"context"
	"errors"
	"testing"
)

func TestCancelledRequestNeverStarts(t *testing.T) {
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	_, err := within(ctx, func() (bool, error) { t.Error("started cancelled operation"); return true, nil })
	if !errors.Is(err, context.Canceled) {
		t.Fatal(err)
	}
}

func TestTPAPHostStripsDefaultPort(t *testing.T) {
	if got := (&Client{addr: "192.0.2.10:80"}).tpapHost(); got != "192.0.2.10" {
		t.Fatalf("got %q, want 192.0.2.10", got)
	}
	if got := (&Client{addr: "192.0.2.10:8080"}).tpapHost(); got != "192.0.2.10:8080" {
		t.Fatalf("got %q, want 192.0.2.10:8080", got)
	}
}
