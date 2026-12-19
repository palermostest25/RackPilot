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
