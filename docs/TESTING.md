# Testing

RackPilot is developed and tested **without any real infrastructure**. Every destructive operation is exercised against fakes: `nut.FakeServer`, `adapters/sim`, `httptest` BMC/Proxmox/TrueNAS/PiKVM/ntfy/webhook servers, a fake TLS SMTP server, and a fake `ipmitool` script. No test or CI job can reach a real UPS, BMC or hypervisor.

## Running the tests

```bash
make web                          # build the UI (needed once before go test)
go vet ./...
go test -race ./...               # unit and integration tests
make test                         # the above plus shellcheck and packaging tests
(cd web && npx playwright test)   # browser tests; starts its own demo on 127.0.0.1:18799
RACKPILOT_PERF=60 go test -run FleetPerformance -v ./internal/server/   # idle resource benchmark
```

The Playwright config uses `CHROMIUM_PATH` if set, otherwise Playwright's bundled Chromium.

## What CI runs

| Job | Runner | What |
|---|---|---|
| `test` | ubuntu-24.04 (amd64) | `make test`, `go test -race`, `go mod verify`, `npm audit`, `govulncheck`, Playwright (desktop + phone), release build + checksum verification, licence report, SBOM, Docker image test (non-root, read-only root, persistent volume) |
| `test-arm64` | ubuntu-24.04-arm (native arm64) | `go test -race ./...` and the 60 s idle fleet benchmark |
| `test-armv7` | ubuntu-24.04 + QEMU user emulation | `GOARCH=arm GOARM=7 go test ./...` (32-bit ARM, emulated, not real hardware) |
| `publish` | tags `vX.Y.Z` only | multi-arch GHCR image (amd64, arm64) with SBOM and provenance, GitHub release with all artifacts and `SHA256SUMS` |

## Coverage by area

The full requirement-to-test mapping is in [REQUIREMENTS.md](REQUIREMENTS.md). In summary:

| Area | Tests |
|---|---|
| Scheduler | cross-midnight, DST transitions (one occurrence per local date, skipped midnight), timezone change, exceptions, warning countdown, skip/delay with limits, missed occurrences, activation time, restart, duplicates (`internal/engine/schedule_test.go`, `safety_test.go`) |
| UPS state machine | blip, sustained outage, LB/FSD priority, runtime reserve, missing runtime, stale ≠ outage, opt-in stale failsafe, mains return before/after shutdown, flapping, blocked job, unknown charge, remain-off, clock sanity (`internal/engine/outage_test.go`); startup grace, monitor-only, armed end-to-end (`internal/power/outage_test.go`) |
| Executor | guests before nodes, stuck guest blocks host and never forces, dry run, outlet evidence, self-cut refusal, unreachable ≠ off, crash reconciliation without resending, startup fallback and stagger, opposing jobs (`internal/engine/executor_test.go`) |
| Adapters | Proxmox lifecycle, blockers, node vetoes, diagnostics; Redfish graceful only when advertised, iLO 4 without graceful, pin mismatch; IPMI soft/on, unsafe ops unreachable, ambiguous status; PiKVM opt-in short press; TrueNAS job inhibitors and version gate; Kemp manual; WoL packet layout and public-target refusal |
| NUT | quoting round-trip, injection, status combinations, unknown commands treated as destructive, missing values, credentials for instant commands, reconnect, STARTTLS pinning and required TLS, managed config rendering and conflicts; root helper preview/apply/rollback, symlink and permission refusal |
| Fleet | enrollment with approval, signed heartbeat, inhibitors, token validation, install script syntax, WoL relay only to approved agents |
| Notifications | channel validation, quiet hours and routing, signed webhook, ntfy auth and pin mismatch, implicit-TLS SMTP with auth, failure history and alert, single-use expiring phone tokens |
| Security | setup token, roles, CSRF, origin, re-authentication (428), rate limiting, secret redaction in state/export/diagnostics, config import preview and round trip (`internal/server/server_test.go`), SSRF guard and pinned transport (`internal/netx`), vault and key file (`internal/secrets`) |
| Persistence | fail closed on missing marker/mount, schema validation, migration rollback, full disk (`internal/store`); backup/restore, wrong key, interrupted restore, rollback (`internal/backup`) |
| UI (Playwright, desktop 1280×800 and phone 390×844) | every screen renders with no console errors, failed requests or horizontal overflow; demo labelled and in monitor mode; dry-run plan from the inventory; arming needs `ARM`, emergency stop disarms; startup guidance validates input |
| Packaging | `packaging/test.sh` (self-test, init, fail-closed marker), shellcheck, Docker test in CI, and the disposable VM test below |

## Disposable VM test (Linux packaging)

`install.sh` was exercised end to end in a throwaway **Debian 13 (amd64) QEMU VM** with no network, a separate virtual data disk mounted by UUID, and a **read-only root filesystem set in fstab** to mimic PiKVM. The VM is discarded after the run (`snapshot=on`). The harness is in [`packaging/vmtest`](../packaging/vmtest/README.md).

**Latest result (v0.1.0 release candidate, 2026-12-17): 38 passed, 0 failed.**

| Step | Checks passed |
|---|---|
| prep | data disk formatted and mounted by UUID; journald volatile; root set read-only in fstab |
| install (`--pikvm`, root read-only at boot) | root read-only before; preflight; install; root restored to read-only; service enabled and active; `/readyz`; UI served; setup token mode 0600; database owned by `rackpilot`; process runs as `rackpilot` |
| after reboot | root still read-only; started at boot without login; `/readyz` |
| crash | `kill -9` → systemd restarted it with a new PID |
| missing mount | drive absent (mount unit masked) → service refused to start; no database created on the root filesystem; the binary's own `-require-mount` guard also refused; recovered after the drive returned |
| upgrade | upgrade to v2; new version active; root read-only afterwards; rollback to v1; old version active; `/readyz`; `reconfigure --listen` rewrote the unit and moved the port, and moved back; a plain-HTTP non-loopback origin was rejected |
| uninstall | unit removed; data and metadata retained; root read-only |

The VM runs found and fixed two real installer bugs before release:

- the unit's UUID mount check ran inside `PrivateDevices=true` and could never resolve `UUID=`, so the service never started on a UUID data mount;
- upgrade/rollback/reconfigure failed when the data filesystem was mounted twice (stacked mounts).

They also showed that a short `x-systemd.device-timeout` can lose a slow USB drive at boot, so the PiKVM guide no longer recommends one.

## First real-hardware install (PiKVM, owner-authorised)

v0.1.1 was installed on a real **Raspberry Pi 4 PiKVM** (PiKVM OS, kvmd 4.246, aarch64 userland) with `install.sh install --pst --tls`. No spare drive was available, so it uses PST mode. Results:

- Install, readiness check and enable at boot all succeeded. The root filesystem was back to read-only afterwards. PST is held writable only while the service runs.
- The first attempt failed closed: the service's private mount namespace kept a read-only copy of PST (`open .rackpilot.lock: read-only file system`), and the installer left the incomplete install disabled for diagnosis. PST mode now skips mount-namespace sandboxing.
- `kvmd-pst` accepts sessions only from its group, so the PST unit adds `SupplementaryGroups=kvmd-pst`.
- NUT 2.8.5 `nutdrv_qx` on the same PiKVM reads a 2 kVA Voltronic-protocol UPS (`0665:5161`). RackPilot polls it through `127.0.0.1:3493`. `localhost` resolved to `::1` first while upsd listened on IPv4 only, so the endpoint resolver now prefers IPv4.
- Proxmox VE 9.3.1 (a least-privilege `RackPilotPower` token, pinned certificate): connection test, capabilities and a 46-system inventory import passed. TrueNAS 25.10.8 (a dedicated API key, pinned certificate): connection test passed and graceful shutdown is advertised. A **dry-run** shutdown of all 47 systems simulated every step with the right method. No live power command was issued.

Measured on the Pi 4 with 46 Proxmox systems, TrueNAS and the UPS being polled (120 s window):

| Process | CPU | RSS | Disk writes |
|---|---|---|---|
| `rackpilot` | 0.78 % of one core | 22.6 MiB | 24 KiB |
| `kvmd-pstrun` wrapper (PST mode only, Python) | idle | 48 MiB | none |

## Performance

Measured on an x86-64 development container (Xeon, shared). These are **not** PiKVM numbers. ARM figures come from the CI `test-arm64` job. On a Raspberry Pi 4 class PiKVM, expect higher CPU per operation. Verify on your device (`systemctl status rackpilot` shows memory; `pidstat -p $(pidof rackpilot) 60 1` shows CPU).

| Scenario | Result |
|---|---|
| Fleet simulation: 10 hosts, 50 guests, 2 UPSs, 120 s idle (`TestFleetPerformance`) | 0.14 % of one core, Go heap 2.0 MiB, test-process RSS ≈ 22 MiB |
| Shutdown plan for 60 systems | 0.69 ms to build |
| Fleet simulation on **native arm64** (GitHub `ubuntu-24.04-arm`, Neoverse class, 60 s idle) | 0.067 % of one core, Go heap 2.7 MiB, test-process RSS ≈ 21 MiB, plan for 60 systems in 0.21 ms |
| Real binary, non-demo, ext4 data dir, idle 120 s | 0.06 % of one core, RSS ≈ 17.5 MiB, **0 bytes written** (telemetry is batched every 5 min) |
| Demo mode (simulated fleet) | RSS ≈ 18 MiB |
| Binary sizes (linux/amd64, stripped) | controller 14.3 MiB (UI embedded), agent 6.8 MiB, NUT helper 5.8 MiB; release bundle ≈ 28 MiB including all agent binaries |

Budget from the specification: < 100 MiB RSS (stretch < 60 MiB), < 2 % of one Pi-class core at idle, no continuous storage writes for heartbeats.

## Not tested

- Live shutdown and startup against any real machine (only the connection tests, inventory and dry runs above have run on real hardware). Any real BMC, Windows or macOS machine. See [COMPATIBILITY.md](COMPATIBILITY.md) and [COMMISSIONING.md](COMMISSIONING.md).
- Windows and macOS agents are cross-compiled. The service install scripts are syntax-checked, but no service lifecycle has been run on those OSes.
- armv7 runs only under QEMU user emulation in CI.
- Long-running stability beyond the benchmark windows. Reconnect storms are covered only at the unit level (NUT reconnect with backoff).
