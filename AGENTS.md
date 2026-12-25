# AGENTS.md: working on RackPilot

This file is for coding agents and contributors. RackPilot controls real power. Every change must keep the safety model intact.

## Hard rules

- **Graceful only.** Do not add force-stop, IPMI `off`/`cycle`/`reset`, Redfish `ForceOff`/`ForceRestart`, ATX long-press, `qm stop`/`pct stop` or automatic outlet power-cycling as a fallback. Tests assert these are never sent.
- **Unreachable is not off.** Only trusted, identity-bound evidence (hypervisor, BMC, commissioned outlet) may justify cutting power. Agent-only systems finish as `done_unverified`. The single exception is the owner-set per-outlet `unverified_grace_min`: a load that acknowledged its shutdown, went silent and stayed silent for that many minutes may be cut. It defaults to 0, a load that answers again blocks the cut, and `standby_max_w` can additionally require low metered draw.
- **Never replay ambiguous commands.** A step that was `issuing` when the process died becomes `unknown` and waits for an operator.
- **Fresh installs stay disarmed.** `automation.armed` defaults to false. Arming needs the typed confirmation `ARM`, and each schedule and power domain is armed separately.
- **Fail closed on storage.** Never create a new database when the data marker or mount is missing.
- **No secrets in logs, URLs, process arguments, exports, test fixtures or git.** Use the vault (`internal/secrets`) and `secrets.RedactString`.
- **No real infrastructure in development or CI.** Use the fakes: `nut.FakeServer`, `adapters/sim`, `httptest` BMC/Proxmox/TrueNAS/PiKVM servers and the fake `ipmitool` script. Never commit private IPs, serial numbers, MAC addresses or real topology. Example hosts use `example.invalid`, `192.0.2.0/24` or `02:00:5e:…` MACs.
- **No arbitrary command execution.** Adapters use typed operations and validated arguments without a shell.

## Layout

| Path | Purpose |
|---|---|
| `cmd/controller` | Server binary (`-init`, `-demo`, `-self-test`, `-restore`) |
| `cmd/agent` | Host agent for Linux (systemd), Windows (SCM) and macOS (launchd) |
| `cmd/nut-helper` | Root helper for a dedicated local NUT install (Unix socket, typed requests) |
| `internal/engine` | Inventory, DAG, plans, durable executor, outage state machine, scheduler |
| `internal/adapters/*` | Power method adapters. `sim` is the demo/test world |
| `internal/power` | NUT polling, power domains, outlets, outage orchestration |
| `internal/fleet` | Agent enrollment and the agent adapter |
| `internal/insights` | Energy reports, tariffs, notifications, phone actions |
| `internal/thermal` | Temperatures and fans from Rack Fan Control. Display only: the engine must never import it |
| `internal/server` | HTTP API, auth, sessions, config, backups |
| `internal/store`, `internal/secrets`, `internal/settings` | SQLite, vault and schema-driven settings |
| `web/` | React + Vite UI (embedded at build time), Playwright tests in `web/e2e` |
| `packaging/` | Installer, uninstaller, Compose generator, release and package tests |

## Commands

```bash
make web                     # build the UI into web/dist (needed before go build)
make build                   # bin/rackpilot, bin/rackpilot-agent, bin/rackpilot-nut-helper
make demo                    # disposable simulation on 127.0.0.1:8787
make test                    # vet, unit/integration tests, shellcheck, packaging tests
go test -race ./...
(cd web && npx playwright test)            # browser tests; starts its own demo
RACKPILOT_PERF=60 go test -run FleetPerformance -v ./internal/server/
```

## Change checklist

1. Add or update tests for both the failure path and the happy path.
2. Update `docs/REQUIREMENTS.md` when a requirement's status changes.
3. Keep user-facing settings in `internal/settings` so the UI can render them. Do not add config-file-only options.
4. Run `go vet ./...`, `go test -race ./...`, `make test` and the Playwright suite before you push.
