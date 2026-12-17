# Power outages and recovery

This page explains what RackPilot does when the UPS goes on battery, how it brings systems back, and the limits of what software can do. Read it before arming outage automation.

> **NUT's own `upsmon` stays your last line of defence.** RackPilot orchestrates an earlier, orderly, graceful shutdown. It never disables, delays or replaces native NUT protection, and its blockers cannot stop a UPS from running out of battery.

## The state machine

Each power domain has its own durable state machine (`internal/engine/outage.go`). Transitions are saved to SQLite before any effect runs, so a controller restart resumes from the last saved state.

```
ONLINE ─OB─▶ ON_BATTERY_DEBOUNCE ─debounce─▶ ON_BATTERY ─trigger─▶ PREPARE_SHUTDOWN ─▶ SHUTTING_DOWN
   ▲              │ OL (blip)                    │ OL                                      │
   └──────────────┴──────────────────────────────┘                          SAFE_OFF / BLOCKED
                                                                                      │ OB
   ONLINE ◀── STARTING ◀── RECOVERY_DELAY ◀─OL stable── WAITING_FOR_MAINS ◀───────────┘
```

Two more states sit outside the main path:

- **STALE**: the last telemetry is older than `stale_after_sec`. **Stale is not an outage.** RackPilot alerts and does nothing else, unless you separately opt in to `stale_is_outage` (see below).
- **UNKNOWN**: there is no telemetry yet, for example just after startup. A short startup grace avoids a false stale alarm before the first poll completes.

### What triggers a shutdown

These are checked in priority order (`ShutdownTrigger`):

| Trigger | Critical (skips debounce and grace) |
|---|---|
| UPS status `FSD` | yes |
| UPS status `LB` (low battery) | yes |
| Charge ≤ critical charge % | yes |
| Runtime ≤ max(min runtime, expected shutdown + reserve) | only if runtime ≤ expected shutdown |
| Charge ≤ minimum charge % | no |
| On battery longer than max outage | no |
| On battery longer than debounce + grace | no |
| On battery with no charge or runtime data, after debounce | no (conservative) |

Missing values are never read as zero. If a UPS reports no runtime, the runtime rule is skipped. It is not taken as "0 s left".

### Policy knobs (per domain)

All of these are edited under **UPS & outlets → power domain → Outage policy**. The defaults are editable starting points, not recommendations for your hardware.

| Setting | Default | Meaning |
|---|---|---|
| Debounce | 30 s | Ignore blips shorter than this |
| Grace | 120 s | Extra time on battery before a normal shutdown starts |
| Minimum charge | 50 % | Start the shutdown at or below this charge |
| Critical charge | 30 % | Expedite: no debounce or grace |
| Minimum runtime | 600 s | Start the shutdown at or below this runtime |
| Expected shutdown | 420 s | Your **measured** worst-case shutdown time plus a margin. Measure it with a dry run and a real maintenance-window test |
| Runtime reserve | 300 s | Kept on top of the expected shutdown time |
| Max outage | 900 s | Shut down after this long on battery, whatever the charge |
| Cancel if mains returns | on | Cancel only if **no** shutdown request has been sent yet |
| Stale after | 60 s | Telemetry age before STALE |
| Treat stale as outage | **off** | A separate failsafe opt-in. See "Stale telemetry" below |
| Shed low priority | off | Shut down systems below a priority number first |
| Recovery stable | 300 s | Mains must stay on this long before restart |
| Minimum recharge | 50 % | Battery charge needed before restart |
| Stagger / parallel boots | 30 s / 2 | Limits inrush on restart |
| Recovery mode | previous | `previous` (only what was running), `list`, or `remain_off` |
| Suppress schedules | on | Nightly schedules do not run while the domain is on battery |

**Outage automation is off until you arm the domain.** Even then, global automation must also be armed with the typed confirmation `ARM`. In monitor mode the state machine still runs, alerts are sent and plans are drafted, but no command is issued.

## Mains returns

- **Before any shutdown request was sent**: the job is cancelled (if `cancel_if_mains_returns`) and the domain returns to ONLINE.
- **After a request was sent**: the shutdown finishes in order. RackPilot never sends opposing commands, such as a start to a host that is halfway through stopping. Once the job is complete or blocked, the domain enters RECOVERY_DELAY.
- **Flapping**: three or more transitions in 10 minutes raises a warning. A drop during RECOVERY_DELAY resets the stable-mains timer.

## Recovery

Recovery starts only when all of these hold:

1. Mains has been continuously on for `recovery_stable_sec`.
2. The battery is at or above `min_recharge_pct`. **If the UPS reports no charge, RackPilot stays off and asks you to start systems manually.** It does not guess.
3. No shutdown job is still running.

The recovery job starts systems in reverse dependency order: network and storage first, then hosts, then guests. Staging and parallel limits apply, and each system must pass its readiness checks (TCP, HTTPS or agent heartbeat) before its dependants start. In `previous` mode only the systems that were running before the outage are started. Systems that were already off, in maintenance, or excluded stay off.

### How machines physically come back

Software can only start a machine that still has some path to power on:

| Situation | What can start it |
|---|---|
| UPS kept supplying power and the OS shut down (soft-off) | BMC power-on (Redfish/IPMI), Wake-on-LAN, or PiKVM ATX short press |
| The UPS ran out, or a commissioned outlet was cut | BIOS "restore on AC loss" when power returns, or a commissioned outlet switched back on |
| Guest VM/CT | Proxmox API start after the node is ready |
| Apple silicon Mac | Manual. No remote power-on |

**BIOS AC-loss restore runs only when AC is actually removed and restored.** A graceful shutdown with continuous UPS output leaves the machine in soft-off, and the BIOS setting does nothing. The Systems page has **Startup guidance** for each system, with Wake-on-LAN and BIOS steps.

Startup methods are tried in the order configured (for example BMC on → WoL), with the power state checked between attempts. RackPilot never power-cycles an outlet to fix a failed start.

### If the controller and the NUT source both went down

RackPilot cannot power on an unpowered controller. Plan one of these:

- Put the controller, its switch/router and the NUT primary on an always-on supply (recommended), or
- Set their BIOS to restore power on AC return, and make sure the UPS returns power after an FSD (check your UPS's `ups.delay.start` and driver behaviour).

When the controller starts, it:

1. Refuses to start on a missing or unmarked data directory. It never creates a fresh empty database.
2. Checks the wall clock against the last saved timestamp (`ClockSane`). A Raspberry Pi without an RTC can boot in 1970 until NTP syncs.
3. Reloads every domain's saved state and every job.
4. Marks any step that was `issuing` when the process died as **`unknown`**. It does not replay it. Unknown steps wait until fresh evidence shows the target's real state, or until an operator decides.
5. Waits for fresh telemetry before taking any new outage decision.

## Stale telemetry

When telemetry goes stale:

- **Not on battery before**: the domain enters STALE, you get one warning, and nothing else happens.
- **A shutdown or recovery job is running**: the job carries on with its own evidence (hypervisor, BMC, agent), and you get one alert.
- **On battery, and you opted in to `stale_is_outage`**: the countdown continues from the time the outage started. Old charge and runtime values are not reused.

## Stuck systems

A guest that ignores ACPI, a Windows update that holds shutdown, or a host with a running backup **blocks** its step. RackPilot then:

- keeps the parent host and any shared outlet powered,
- continues independent branches if your plan allows it,
- sends a critical alert, saying clearly that power may be lost physically if the battery runs out,
- **never force-stops**. There is no `qm stop`, `ForceOff`, IPMI `off`, or ATX long press.

You can fix the guest and then use **Activity → job → Recheck state** or **Retry step**, or **Abort remaining steps**. Completed steps are not run again.

## Testing outages safely

- **Policy simulation**: **UPS & outlets → power domain → Simulate outage** runs the domain's policy against a synthetic timeline (full charge, sustained battery, successful shutdown and restoration). It issues no commands. The domain form will not save an armed domain until you have run the simulation in the same session, mapped systems to it and confirmed always-on telemetry.
- **Demo**: `rackpilot -demo` runs the whole product against fake UPS data and fake systems.
- **Dry run**: on a real controller in monitor mode, outage handling drafts plans and sends alerts but issues nothing.
- **A real outage test** needs a planned maintenance window, backups, local access and a recovery plan. Do not pull the UPS plug casually. See [COMMISSIONING.md](COMMISSIONING.md).
