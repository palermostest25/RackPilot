# Requirements traceability

Each mandatory feature from the product specification is mapped to its code, the UI path, the tests that cover it, and a status:

- **tested**: automated tests cover the behaviour (unit, integration against protocol-faithful fakes, browser or VM).
- **simulated**: exercised only through the demo or simulation world.
- **hw**: hardware verification required. The code and its fakes are tested, but it has not run against a real device of that type.
- **unsupported**: deliberately not built. The reason is given.

Hardware status refers to end-to-end power operations. A read-only connection check does not verify shutdown or restoration.

## Guided setup

| Requirement | Code | Tests | Status |
|---|---|---|---|
| Simple and Expert navigation with top-level Power outage, Cooler and Phone app screens, collapsible Advanced section and form dropdowns, shared menu persistence, paired test results and guided host setup | `web/src/main.tsx`, `web/src/Simple.tsx`, `web/src/Outage.tsx`, `web/src/Climate.tsx`, `web/src/Phones.tsx`, `web/src/Fleet.tsx`, `web/src/Systems.tsx`, `web/src/Schedules.tsx`, `web/src/Power.tsx`, `web/src/Preferences.tsx` | desktop and mobile Playwright | tested |
| Review before atomic schedule, plug, optional outage and master activation | `internal/server/routine.go` | `TestSimpleRoutine`, Playwright | simulated |
| Agent installer using direct HTTPS with a self-signed controller | `internal/fleet/install.go`, `cmd/agent` | `TestSelfSignedInstaller` | tested on Linux with a TLS fixture, **hw** |
| Ordered physical server and storage shutdown on a shared plug | `internal/engine/executor.go`, `guards.go` | `TestStorageShutdownOnSharedStrip`, `TestGraceRequiresAcknowledgedPhysicalShutdown` | simulated, **hw** |
| Local Relay Console, one short start pulse with device and shutdown checks | `internal/adapters/relay`, `internal/engine/trial.go` | `TestLocalPulse`, `TestTrialRestore` | simulated, **hw** |
| Live shutdown test, cancellation, recovery and prevention of duplicate requests | `web/src/TestRun.tsx`, `internal/engine/trial.go` | `TestTrialRestore`, `TestTestRunRequiresExplicitConfirmation`, Playwright | simulated, **hw** |
| IPMI controller identity and single-member Proxmox quorum | `internal/adapters/ipmi`, `internal/adapters/proxmox` | `TestIdentityMismatch`, `TestSingleNodeInventoryAndConsole` | tested with fakes, **hw** |

## Architecture and resource budget (§6)

| Requirement | Code | UI | Tests | Status |
|---|---|---|---|---|
| Single Go binary, embedded UI, no runtime deps | `cmd/controller`, `web/embed.go` | — | CI build, `packaging/test.sh` | tested |
| SQLite WAL `synchronous=FULL`, migrations, durable journal | `internal/store` | — | `TestMigrationRollback`, `TestFullDisk`, `TestOpenFailsClosed` | tested |
| One port, versioned API `/api/v1`, SSE events | `internal/server/http.go`, `internal/events` | all screens | `TestOwnerBoundaries`, Playwright | tested |
| Typed capabilities per method (observe/shutdown/start…, safe vs unsafe) | `internal/adapters/adapter.go`, each adapter's `Test` | Systems → Test connection | adapter tests | tested |
| Unprivileged main process, narrow root helper | `cmd/nut-helper`, `internal/nutmanage` | UPS & outlets → Local NUT | `cmd/nut-helper/main_test.go` | tested |
| Bounded polling, backoff, deadlines, retention | `internal/power/service.go`, `internal/power/history.go`, `internal/nut/client.go` | Settings → Retention | `TestClientReconnectsAfterDrop`, `TestFleetPerformance` | tested |
| RSS < 100 MiB, CPU < 2 % idle, no continuous writes | — | — | `TestFleetPerformance` (amd64 and arm64 in CI); measured in [TESTING.md](TESTING.md) | tested on amd64; **hw** on PiKVM |
| `/readyz` and CLI self-test | `internal/server/http.go`, `cmd/controller -self-test` | — | installer, Docker test | tested |
| Redacted diagnostics export | `internal/server/http.go` (`diagnostics`) | Settings → Diagnostics | `TestRedaction` | tested |
| Prometheus `/metrics`, OpenAPI spec | — | — | — | unsupported: optional in the spec. `/readyz` and diagnostics cover operations without another exposed surface |
| Webhook event output | `internal/insights/notify.go` | Notifications | `TestWebhookIsSignedAndCarriesNoSecret` | tested |

## PiKVM deployment (§7)

| Requirement | Code | Tests | Status |
|---|---|---|---|
| Preflight (arch, OS, mounts, RAM, ports, kvmd) without changes | `packaging/install.sh preflight` | VM test | tested |
| `rw` → install → `ro`, restore original state, report failure | `install.sh` (`root_ro`, maintenance trap) | VM test (read-only root at boot) | tested in VM; **hw** on PiKVM |
| Data on a UUID-mounted dedicated drive; fail closed when missing | `install.sh write_unit`, `store.Open` marker check | `TestOpenFailsClosed`, VM `missing-mount` | tested |
| Hardened systemd unit, restart with backoff, start at boot | `install.sh write_unit` | VM `after-reboot`, `crash` | tested |
| Self-update: Update now and daily automatic install while idle, via a root path unit; checksum-verified; same upgrade with snapshot and rollback; failed release not retried | `internal/server/update.go`, `packaging/update.sh`, `install.sh install_updater` | `update_test.go`; updater smoke-tested against a real release | partly tested, **hw** |
| Upgrade with backup, rollback, reconfigure listener and origin, uninstall that keeps data | `install.sh`, `uninstall.sh` | VM `upgrade`, `uninstall`; `packaging/test.sh` | tested |
| Docker (non-root, read-only root, volume, no socket, no healthcheck) | `Dockerfile`, `packaging/compose.sh` | `packaging/test-docker.sh` in CI | tested |
| Docker on PiKVM | — | — | unsupported: the native binary is recommended. Documented as not recommended |
| armv7 controller (32-bit PiKVM OS images) | `packaging/release.sh` | CI `test-armv7` (QEMU user emulation) | tested under emulation; **hw** |

## Web UI (§8)

| Screen / feature | Code | Tests | Status |
|---|---|---|---|
| Overview: UPS state, fleet, next action, exceptions, events, savings, emergency stop | `web/src/Overview.tsx`, `main.tsx` | Playwright: all screens, arming/emergency stop | tested |
| Systems: search, filter, add/edit, observed state, dependencies, actions, maintenance/pause/exclude | `web/src/Systems.tsx` | Playwright: dry-run plan | tested |
| Startup guidance (WoL persistence per OS, BIOS AC-loss per vendor, safe test) | `web/src/Guidance.tsx` | Playwright: guidance commands and input validation | tested |
| Proxmox: nodes, guests, QGA, locks, HA/quorum, diagnostics with remediation | `web/src/Fleet.tsx` (Proxmox), `internal/adapters/proxmox/inventory.go` | `TestInventoryAndDiagnostics` | tested (fake PVE) |
| UPS & outlets: live telemetry, history, NUT connect/import, capability lists, domains, outlets, simulate | `web/src/Power.tsx`, `internal/power` | `internal/power/outage_test.go`, `internal/nut` tests | tested |
| Schedules: paired times, timeline, days, exceptions, preview, savings | `web/src/Schedules.tsx`, `internal/engine/schedule.go` | `schedule_test.go` | tested |
| Activity: live jobs, per-step evidence, retry/recheck/abort, filters, export | `web/src/Activity.tsx` | Playwright: dry-run, `executor_test.go` | tested |
| Notifications: channels, routing, quiet hours, test, history | `web/src/Insights.tsx`, `internal/insights/notify.go` | `notify_test.go` | tested |
| Energy: watts by source, kWh and cost by day/month/year, TOU tariffs, per-system | `web/src/Insights.tsx`, `internal/insights/energy.go` | `energy_test.go` | tested |
| Settings: schema-driven with search, users, backups, diagnostics, theme | `web/src/Preferences.tsx`, `internal/settings` | `settings_test.go`, Playwright | tested |
| First-run setup token and guided setup page | `internal/server/auth.go`, `web/src/Preferences.tsx` (Setup) | `TestOwnerBoundaries`, Playwright | tested |
| Desktop and phone layouts, dark/light/system theme, reduced motion | `web/src/style.css` | Playwright desktop + phone, no horizontal overflow | tested |
| Config export/import with preview (no secrets; imports arrive disabled) | `internal/server/http.go`, `config.go` | `TestConfigExportImportRoundTrip`, `TestOwnerBoundaries` | tested |
| Passkeys, TOTP, recovery codes, OIDC | — | — | unsupported: the spec makes them optional "if implemented fully". Password + private network + re-authentication instead |

## Device integrations (§9)

| Requirement | Code | Tests | Status |
|---|---|---|---|
| unknown / unreachable / off-confirmed / on-confirmed are distinct | `internal/model`, `internal/engine/observe.go` | `TestUnreachableIsNotOff` (engine, redfish), `TestObservationAgeAndConflict` | tested |
| Linux agent: outbound, signed heartbeat, typed shutdown, inhibitors | `cmd/agent`, `internal/fleet` | `fleet_test.go` | tested (in-process); **hw** |
| Enrollment: short-lived single-use token, generated command for the real controller URL, checksum, owner approval | `internal/fleet/install.go`, `web/src/Fleet.tsx` (Agents) | `TestEnrollmentApprovalAndShutdownDelivery`, `TestInstallScriptsParse`, `TestIssueValidation` | tested |
| Windows agent: SCM service, `shutdown /s /t 0` without `/f`, Event Log guidance | `cmd/agent/service_windows.go`, `internal/fleet/install.go` | cross-compile, script parse | **hw** |
| macOS agent: launchd, `shutdown -h now`, WoL limits stated | `cmd/agent/unix.go`, `install.go` | cross-compile | **hw** |
| Restricted SSH and WinRM methods | — | — | unsupported: the agent covers the same operations without remote shell credentials |
| Wake-on-LAN: per-device MAC, private broadcast only, repeats, agent relay | `internal/adapters/wol`, `fleet/adapter.go Relay` | `wol_test.go`, `TestWakeRelayDeliveredOnlyToApprovedAgent` | tested; **hw** |
| Proxmox: token auth, CA/pin, inventory, QGA, locks, HA, quorum, tasks, replication/backup | `internal/adapters/proxmox` | `adapter_test.go` (`TestGuestBlockers`, `TestNodeVetoes`) | tested (fake); **hw** |
| Proxmox: `shutdown` with `forceStop=0`, UPID polling, never `stop` | `proxmox/adapter.go` | `TestGuestLifecycle`, `TestStuckGuestBlocksHostAndNeverForces` | tested |
| Proxmox: least-privilege role/token commands | `proxmox/inventory.go`, Proxmox screen | `TestInventoryAndDiagnostics` | tested |
| Proxmox: snapshot running guests, restore only those, onboot conflicts | `engine/plan.go`, `executor.go` | `TestSchedulerStartupRestoresOnlyWhatItStopped`, `TestRestartReconcilesWithoutResending` | tested |
| Independent host startup, Proxmox-owned guest boot and full readiness timeout | `engine/plan.go`, `engine/executor.go`, `web/src/Activity.tsx` | `TestIndependentHostBoot`, `TestBootWindowSurvivesFallbackTimer`, `TestTrialRestore`, Playwright | simulated, **hw** |
| Blocked node recovery is opt-in, limited to previously running guests stopped by the paired job. Console sessions do not veto node shutdown | `engine/recovery.go`, `adapters/proxmox/preflight.go` | `TestHostRoutineOvernight`, `TestTrialRestore`, `TestSingleNodeInventoryAndConsole` | simulated |
| Startup is best effort: later systems never wait on a blocked, failed or skipped earlier one; Proxmox gets a grace period (`automation.guest_boot_grace_sec`) to start its own guests; operator **Start now** per step; relay refusals name their reason | `engine/executor.go`, `engine/relay.go authorizeRelay` | `TestStartupBlockedNASDoesNotBlockTheRest`, `TestStartNowPressesTheRelayForAnUnpairedStartup`, `TestGuestsGetTimeToStartThemselves` | simulated, **hw** |
| Stuck guest: block host and shared outlet, alert, retry/recheck, no force | `engine/executor.go` | `TestStuckGuestBlocksHostAndNeverForces`, `TestExcludedGuestBlocksHost` | tested |
| Kemp: read-only API test, guided manual shutdown default, opt-in REST API `/access/shutdown` verified by guest state | `internal/adapters/kemp` | `TestShutdownIsManualAndTestIsReadOnly`, `TestAPIShutdownAndAuthFailure` | tested |
| TrueNAS SCALE: version-gated shutdown, job inhibitors | `internal/adapters/truenas` | `truenas_test.go` | tested (fake); **hw** |
| Redfish: discover, `GracefulShutdown`/`On` only if advertised, pinning | `internal/adapters/redfish` | `redfish_test.go` (incl. iLO 4 without graceful) | tested (fake); **hw** |
| IPMI LANPlus: status/on/soft, password via env, no off/cycle | `internal/adapters/ipmi` | `ipmi_test.go` | tested (fake ipmitool); **hw** |
| PiKVM ATX: capability detection, short press opt-in, never long press | `internal/adapters/pikvm` | `pikvm_test.go` | tested (fake); **hw** |
| Thermal status from Rack Fan Control on each host: read-only token, pinned certificate or CA, stale and planned-off shown as such, never a power command | `internal/thermal` | `TestThermalPanel`, `TestThermalRemovalAndDemo` | tested (fake); **hw** |
| Standalone rack cooler control (`rackpilot.climate/v1`): Tapo P110M smart plug with KLAP/TPAP, local Elitech sensor freshness by `observedAt`, 4 h minimum run + hysteresis + compressor cooldown persisted across restarts, manual `on`/`off`/`auto`, timed runs (`run_sec` / `run_until`), rule settings (`PUT /api/v1/climate/{id}/rule` & mobile), low-draw warning, scoped revocable service tokens for RackLume and Home Assistant, isolated from rack power plans | `internal/climate`, `internal/server/climate.go`, `internal/server/tokens.go`, `web/src/Climate.tsx`, `mobile/` | `internal/climate/climate_test.go`, `TestClimateContractTokensAndMobile`, Playwright, `LogicTest`, `LogicTests` | tested against fakes; **hw** |
| Home Assistant integration (`rackpilot`, HACS-installable): `home-assistant` service token scope (`GET /api/v1/status` read-only + cooler control), TLS certificate pinning and reauth, cooler mode/timer/rule/telemetry entities, read-only rack status & host states (unreachable ≠ off), no shutdown/start/schedule controls from HA | `hacs.json`, `custom_components/rackpilot/`, `internal/server/tokens.go`, `internal/server/climate.go`, `docs/HOME-ASSISTANT.md` | `TestClimateContractTokensAndMobile`, `tests/ha_test.py`, Playwright | tested |
| Switched outlets via NUT, trusted evidence for every load, self-cut refusal | `internal/power/outlet.go`, `engine/outlets.go` | `TestOutletRequiresTrustedEvidence`, `TestOutletCutWithBMCEvidenceAndSelfCutRefused`, `TestValidateWarnsSelfCutAndDualFeed` | tested; **hw** |
| Smart plugs: TP-Link Tapo (KLAP, TPAP fallback) and Shelly Gen2+, bound to the device ID, credentials in the vault | `internal/adapters/tapo`, `internal/adapters/shelly`, `internal/power/plugs.go` | `TestKLAPInfoSwitchEnergy`, `TestShellyDigestInfoSwitch`, `TestTapoPlugConnectBindSwitch`, `TestPlugIdentityMismatchRefused`, `TestSmartPlugOutletValidation` | tested against fakes; **hw** |
| Owner grace cut: cut an outlet N minutes after a load without BMC/hypervisor evidence acknowledged shutdown and went silent; optional metered standby limit | `engine/outlets.go` | `TestGraceCutsAfterLoadsGoSilent`, `TestGraceZeroKeepsStrictRule`, `TestGraceRefusesWhileLoadAnswersOrDrawsPower` | tested |
| Outage outlet cut and restore on recovery (AC-return boot) | `internal/power/outage.go` | `TestOutagePolicyCutsAndRestoresOutlets` | tested |
| Vendor HTTP/SNMPv3 PDU adapters | — | — | unsupported: no verified device. Use NUT PDU drivers |
| BIOS guidance (AC-loss restore, WoL, ErP, stagger) | `web/src/Guidance.tsx` | Playwright | tested |

## UPS and NUT (§10)

| Requirement | Code | Tests | Status |
|---|---|---|---|
| Read-only NUT client: list UPSs, vars, commands, quoting, bounded reads, STARTTLS + pin | `internal/nut/client.go` | `nut_test.go` | tested |
| Status flags OL/OB/LB/FSD/CHRG/DISCHRG/RB/BYPASS/OVER, combinations | `internal/nut/caps.go` | `TestParseStatusCombinations` | tested |
| Missing values are unavailable, never zero; last-good kept with age | `internal/nut`, `internal/power` | `TestDecodeMissingValuesAreNotZero`, `TestMissingRuntimeIsNotZero` | tested |
| Multiple servers and UPSs, stale alerts | `internal/power/service.go` | `TestStartupGraceAvoidsSpuriousStaleAlarm`, `TestStaleTelemetryIsNotOutage` | tested |
| Discovery bundle import with preview | `web/src/Power.tsx` | Playwright (screen render) | tested |
| Managed local NUT: typed render of 5 files, diff preview, confirm hash, rollback, refuse unmanaged | `internal/nut/config.go`, `cmd/nut-helper` | `TestManagedConfigRenderAndConflicts`, `nut-helper` tests | tested; **hw** |
| Command classification, destructive commands need explicit confirmation, no raw commands | `internal/nut/caps.go`, `internal/power/api.go` | `TestClassifyTreatsUnknownAsDestructive`, `TestInstCmdRequiresCredentials` | tested |
| NUT source placement warnings | `internal/engine/dag.go` | `TestValidateWarnsNUTSourceOnShutdownHost` | tested |
| Outage state machine with debounce, grace, LB/FSD priority, flapping, clock sanity | `internal/engine/outage.go`, `internal/power/outage.go` | `engine/outage_test.go` (14 cases), `power/outage_test.go` | tested |
| Stale ≠ outage; separate opt-in failsafe | same | `TestStaleWhileOnBatteryFailsafeOnlyWhenOptedIn`, `TestOptInStaleOutageCountdown` | tested |
| Mains return before / after shutdown starts | same | `TestMainsReturnBeforeAnyRequestCancels`, `TestMainsReturnAfterShutdownStartedFinishesFirst` | tested |
| Recovery: stable mains, recharge, unknown charge stays off, remain-off policy | same | `TestRecoveryRequiresContinuousPositiveMains`, `TestRecoveryUnknownChargeStaysOff`, `TestRemainOffPolicy` | tested |
| Monitor-only domains never issue commands | `internal/power/outage.go` | `TestOutageMonitorOnlyNeverIssuesCommands` | tested |

## Schedules and orchestration (§11)

| Requirement | Code | Tests | Status |
|---|---|---|---|
| Local-timezone occurrences, cross-midnight, DST, timezone change | `internal/engine/schedule.go` | `TestCrossMidnightPairing`, `TestDSTTransitionsOneOccurrencePerDate`, `TestTimezoneChangeAndExceptions`, `TestDSTOffsetsAndSkippedMidnight` | tested |
| Warning, skip, delay (bounded), no duplicates | same | `TestSchedulerWarningSkipAndNoDuplicates`, `TestSchedulerDelayAndMaxDelay` | tested |
| Missed occurrences skipped outside catch-up; none before activation | same | `TestSchedulerMissedOutsideCatchUp`, `TestMissedScheduledJobIsSkipped`, `TestSchedulerIgnoresOccurrencesBeforeActiveSince` | tested |
| Guests follow Proxmox: new, deleted, reused, renamed and moved guests, before the warning and at execution; owner exclusions kept; fails closed on a partial view | `internal/fleet/sync.go`, `engine/reconcile.go replan` | `TestNewGuestsJoinTheShutdown`, `TestDeletedAndReusedIDs`, `TestExistingEntriesAreAdopted`, `TestSyncFailsClosed`, `TestNightIncludesNewGuests`, `TestInventoryOnlyChangesWhileIdle` | tested |
| An unfinished night never blocks a later one; jobs with a command in flight still do; history kept | `engine/settle.go` | `TestStaleJobDoesNotBlockLaterNights`, `TestActiveJobStillConflictsAndAlertsOnce` | tested |
| A late guest or a finished backup lets the night complete; nothing is forced | `engine/reconcile.go followUp`, `engine/executor.go` | `TestLateGuestFinishesTheNight`, `TestRefusedHostRetriedOnlyWhenReady`, `TestShutdownWaitsForHostTask` | tested |
| NAS shuts down without its host only when proven unused (`automation.idle_nas_shutdown`) | `engine/reconcile.go nasIdle`, `adapters/truenas InUse`, `adapters/proxmox StorageUse` | `TestNASAloneOnlyWhenProvenIdle`, `TestInUse`, `TestStorageUse` | simulated, **hw** |
| Checks before the shutdown: locks, HA, ACPI, tasks, exclusions, open jobs, host connections; read-only | `engine/check.go`, `web/src/NightRoutine.tsx` | `TestChecksAlertEarlyOnceAndEscalate`, `TestCheckReportsUnreadableInventory`, `TestGuestProblemsAreExplained`, Playwright | tested |
| Precedence: UPS safety > schedule; opposing jobs refused | `engine/guards.go` | `TestOpposingJobRefused`, `TestAdmissionCoversImplicitGuestsAndUnrelatedJobs`, `TestScheduleSafetyAtDispatch` | tested |
| DAG ordering, cycles, control plane never planned | `engine/dag.go`, `plan.go` | `TestCycleDetection`, `TestPlanOrderProperty`, `TestControlPlaneNeverPlanned` | tested |
| Durable steps; `issuing` at crash → `unknown`, never replayed | `engine/executor.go`, `jobs.go` | `TestRestartReconcilesWithoutResending`, `TestFailedIntentNeverSends`, `TestInterlockDuringObservation` | tested |
| Dry run has no side effects | same | `TestDryRunHasNoSideEffects`, Playwright | tested |
| Startup fallback order, stagger, readiness gates | same | `TestStartupFallsBackAndStaggers` | tested |
| Emergency stop (stops new actions only) | `internal/server/actions.go` | Playwright | tested |
| Arming: typed `ARM`, per schedule and per domain, defaults off | `internal/server/config.go`, `internal/settings` | `TestSafeDefaults`, Playwright | tested |

## Notifications and phone (§12)

| Requirement | Code | Tests | Status |
|---|---|---|---|
| ntfy with token auth and pinning | `internal/insights/notify.go` | `TestNtfyBearerTokenAndPinMismatch` | tested |
| Webhook with HMAC signature | same | `TestWebhookIsSignedAndCarriesNoSecret` | tested |
| SMTP (implicit TLS) | same | `TestSMTPImplicitTLSWithAuth` | tested |
| Routing by severity, event, group; quiet hours with bypass; cooldown | same | `TestQuietHoursAndSeverityRouting` | tested |
| One alert per problem and night with name, reason, affected hosts and action; escalation; recovery result; addresses and secrets removed | `internal/insights/notify.go`, `routing.go public` | `TestBlockerAlertsNameTheProblem`, `TestBlockedAndRecoveredNightMessages` | tested |
| Delivery history, failure alert, fallback channel | same | `TestFailedDeliveryIsRecordedAndAlerted` | tested |
| Phone actions: single-use, hashed, expiring, scoped, no cookies or CORS, nothing dangerous | `internal/insights/actions.go` | `TestPhoneActionTokensAreSingleUseAndExpire` | tested |
| Gotify, Telegram, Discord | — | — | unsupported: optional in the spec. Use the signed webhook |
| Phone app pairing: top-level menu, tap-to-pair link, one-time 10-minute QR code, hashed bearer token, certificate pin, revocation, no cookies | `internal/server/mobile.go`, `web/src/Phones.tsx`, `web/src/main.tsx` | `TestPhonePairingAndRevocation`, Playwright | tested |
| Unified notification routing (`App` / `ntfy` / `Off`) preventing duplicate alerts and suppressing progress/activity chatter | `internal/settings/alerts.go`, `internal/insights/routing.go`, `web/src/Phones.tsx`, `mobile/` | `TestNtfyRoutingDeduplicatesAndSuppressesChatter`, `TestPhoneMovesTonightsShutdown`, `LogicTest`, `LogicTests`, Playwright | tested |
| Phone app: shut down early/now, wake early/now, move wake time, skip/undo, edit permanent schedule times/days, and adjust power outage shutdown/recovery timings (honouring UPS outage & arming checks) | `internal/engine/schedule.go` (`Early`, `ResetEarly`, `Unskip`, `SetWake`, `ResetWake`, `WakeNow`), `internal/server/mobile.go` | `TestEarly*`, `TestWake*`, `TestUnskipOnlyBeforeWarning`, `TestPhoneMovesTonightsShutdown`, `TestPhoneWakeOverridesAndPermanentSchedule` | tested |
| iPhone app (SwiftUI) and Android app (Compose): status, controls, local alert before shutdown with Delay and Skip, background refresh, results | `mobile/ios`, `mobile/android` | XCTest on the simulator, JVM unit, TLS pin and screenshot tests in CI | tested, **hw** |
| Blocked runs say what stayed on and why, alert exactly once and can be dismissed from the phone after the paired start | `internal/engine/problem.go`, `internal/engine/executor.go`, `internal/server/mobile.go`, `mobile/ios`, `mobile/android` | `TestStuckGuestBlocksHostAndNeverForces`, `TestProblemText`, `TestPhoneExplainsAndDismissesBlockedShutdown` | tested |

## Energy (§13)

| Requirement | Code | Tests | Status |
|---|---|---|---|
| Baseline vs scheduled vs observed, flat and TOU tariffs, per device/group/site | `internal/insights/energy.go` | `TestForecast`, `TestIntervals` | tested |
| Worked example (130 W / 5 W, 8 h × 30 d → 30 kWh, AU$9.98) | same | `TestForecast` | tested |
| DST and midnight interval maths, input validation | same | `TestDSTAndMidnight` | tested |
| No double counting of UPS totals and per-device meters | same | `TestMetersSeparate` | tested |

## Security, backups, reliability (§14)

| Requirement | Code | Tests | Status |
|---|---|---|---|
| No default credentials, setup token, bcrypt, sessions, CSRF, origin, roles, rate limits | `internal/server/auth.go`, `http.go` | `TestOwnerBoundaries`, `TestRateLimit` | tested |
| Re-authentication for dangerous actions (HTTP 428) | `http.go` | `TestOwnerBoundaries` | tested |
| Secrets AES-256-GCM, master key 0600, redaction | `internal/secrets` | `TestKeyFile`, `TestVault`, `TestRedaction` | tested |
| SSRF guard, private management networks, TLS pinning | `internal/netx` | `TestGuard`, `TestPinnedTransport`, `TestPinMismatchRefused`, `TestValidateRefusesPublicTargets` | tested |
| Encrypted backup (Argon2id), validated restore, rollback, wrong key | `internal/backup` | `backup_test.go` (6 cases) | tested |
| Fail closed on missing/read-only/full storage; no silent new DB | `internal/store` | `TestOpenFailsClosed`, `TestFullDisk`, VM `missing-mount` | tested |
| Checksummed releases, pinned deps, vuln and licence scans, SBOM | `.github/workflows/build.yml`, `packaging/release.sh` | CI | tested |
| No arbitrary command execution | adapters, `cmd/nut-helper` | `TestInputValidation` (ipmi), `TestRequestValidation` (helper), `TestValidNameRejectsInjection` | tested |
| Update availability check in UI | — | — | unsupported: no network calls home. Upgrades are manual and verified ([INSTALL-PIKVM.md](INSTALL-PIKVM.md)) |

## Owner commissioning (§15)

The manual checklist is [COMMISSIONING.md](COMMISSIONING.md). None of it has been performed.
