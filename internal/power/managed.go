// SPDX-License-Identifier: Apache-2.0

package power

import (
	"context"
	"encoding/json"
	"errors"
	"github.com/palermostest25/RackPilot/internal/model"
	"github.com/palermostest25/RackPilot/internal/nut"
	"github.com/palermostest25/RackPilot/internal/nutmanage"
	"io"
	"net"
	"time"
)

type ManagedRequest = nutmanage.Request

func (s *Service) managed(ctx context.Context, r ManagedRequest) (any, error) {
	cfg, e := r.Config()
	if e != nil {
		return nil, e
	}
	preview, e := cfg.Render(nut.RedactedResolver)
	if e != nil {
		return nil, e
	}
	offline := nutmanage.Reply{Files: preview, Message: "Preview only. Local helper unavailable. Existing NUT remains externally managed."}
	if s.demo {
		if r.Confirm != "" {
			return nil, errors.New("demo cannot change NUT")
		}
		return offline, nil
	}
	dial := net.Dialer{Timeout: time.Second}
	conn, e := dial.DialContext(ctx, "unix", nutmanage.Socket)
	if e != nil {
		if r.Confirm != "" {
			return nil, errors.New("local helper unavailable")
		}
		return offline, nil
	}
	defer conn.Close()
	_ = conn.SetDeadline(time.Now().Add(52 * time.Second))
	if r.Confirm != "" {
		s.event(ctx, r.Device.Name, model.SevWarning, "ups.helper", "Requested managed NUT apply and service restart")
	}
	if e = json.NewEncoder(conn).Encode(r); e != nil {
		return nil, e
	}
	var reply nutmanage.Reply
	if e = json.NewDecoder(io.LimitReader(conn, 128<<10)).Decode(&reply); e != nil {
		return nil, errors.New("helper did not report completion. Check local NUT before retrying")
	}
	if r.Confirm != "" {
		sev := model.SevNotice
		if reply.Error != "" {
			sev = model.SevCritical
		}
		s.event(ctx, r.Device.Name, sev, "ups.helper", reply.Message+reply.Error)
	}
	return reply, nil
}
