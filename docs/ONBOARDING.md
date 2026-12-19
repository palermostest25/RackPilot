# Onboarding

This walks through a new controller from first sign-in to a first armed schedule. Every step happens in the web UI. The **Setup guide** page in the sidebar has the same checklist. Ticking items there never enables power actions.

RackPilot separates two kinds of configuration:

- **Install-time options**: data path, bind address/port and browser origin. These are installer or `compose.sh` flags (`install.sh reconfigure` changes them later).
- **Everything else** (accounts, credentials, UPS, systems, schedules, notifications, tariffs, backups, policies): web UI only. You never edit YAML, JSON, `.conf` or database files.

## Add a host

After signing in as an owner or admin, choose **Simple → Add host**. Select a platform, name the host and choose its UPS group. Keep each physical host in the inventory once. Use **Get installer** for an existing computer.

| Host | What to provide |
|---|---|
| Linux with systemd, Windows, macOS | Choose the processor and **Generate installer**. Copy the command into a terminal on that host (Administrator PowerShell on Windows). Paste the separate one-time code at the hidden prompt within ten minutes. No SSH password is needed. |
| Proxmox VE | Enter the HTTPS address, API token ID and secret. Preview the cluster and import the inventory once. Review guests and shutdown roles in **Expert → Systems**. |
| TrueNAS SCALE | Enter the HTTPS address and API key. Test the connection. The REST shutdown adapter requires a compatible 24 or 25 release. |

For self-signed appliance APIs, compare the SHA-256 fingerprint from a trusted console before entering it. For an agent, match the host's printed fingerprint to its pending identity in RackPilot, then approve. These steps enable monitoring only. An approved online agent or a new compatible TrueNAS host offers **Check connection and allow graceful shutdown** while automation is disarmed. This makes the host eligible for automation. Select it separately in **Night routine**. Use **Expert → Systems** for additional methods such as iLO Redfish or Wake-on-LAN.

**Simple** covers one smart plug and one routine. **Expert** has all menus described below. The switch remembers your preference in this browser. Direct links still open their requested page.

## Power button and IPMI without a smart plug

Keep the controller, its network and UPS monitor on independent power. In **Expert → Systems**, use the Proxmox API for guest and node shutdown and the TrueNAS API for storage shutdown. A storage dependency makes Proxmox stop before the NAS. Leave outlet switching off in both the schedule and the UPS policy.

- Add an IPMI integration for the server. Use **observe** and **start** for this method. To bind a specific controller, enter the SHA-256 of the exact output from **ipmitool mc guid** on the verified server, including the trailing newline. Verify the pin with the read-only connection test. Add a readiness check for the hypervisor API port so guests wait for boot.
- For a TrueNAS power button wired to an Arduino Uno, choose **arduino_relay** as the first start method. Enter the pin number and exact label from the local Relay Console. Verify the wiring and commission the channel. The service must run on controller loopback port 8788, report RELAYCTL_V2, and have an enabled channel set to 500 ms. Keep access to Relay Console restricted to trusted administrators.
- Test reads channel status without sending a pulse. Only a paired startup after a RackPilot shutdown can press the button. The executor checks for a matching shutdown, unchanged device mapping and a fresh off reading or an acknowledged TrueNAS shutdown followed by silence. A second TCP observation of SSH helps detect a NAS that is still running. A live response suppresses the pulse. Network failure can mimic silence. A power button cannot independently confirm that the NAS is off. An uncertain pulse is never repeated automatically.
- Set **Schedules** to the desired shutdown and startup times and explicitly arm that schedule and the master switch. Arm the UPS policy separately if required.

## Run a live test

An admin can open **Test run → Check before test** for an armed schedule without outlet switching. Save work first. The preview checks mains, connected devices and startup methods. Typing **TEST** and selecting **Start live test** gives a one-minute cancellation window. Follow the jobs in **Activity** from a device that stays online.

RackPilot waits ten minutes from completion of shutdown, then starts the systems the test stopped. Boot time is additional. Already stopped guests receive no start request. The hypervisor may have its own boot policy. If a shutdown fails, the test attempts early recovery of successfully stopped systems and reports the failure. Check all remaining blocked or uncertain actions manually. The controller journals both jobs for restart recovery. Emergency stop, configuration changes, an outage or loss of UPS telemetry can block automatic return. Keep the controller online and avoid editing configuration during the test.

## 1. Owner account

Read the one-time setup token from the data directory (`setup-token`). Open the UI over a trusted connection, enter the token, and choose a username and a 12–72 byte password. The token stops working once the account exists. Add more users later under **Settings → Users** with roles:

| Role | Can |
|---|---|
| Owner | Everything, including users, backups, restore and import |
| Admin | Configure systems, UPS, schedules, integrations and settings |
| Operator | Preview plans, run dry tests and approved actions, skip/delay jobs, emergency stop |
| Viewer | Read-only |

Dangerous changes (arming, outlets, credentials, settings, backups, users) ask for your password again after the re-authentication window (default 5 minutes).

## 2. Controller identity

**Settings → Preferences → General**: display name, timezone (default `Australia/Perth`), currency (default AUD) and **Controller URL**, the private HTTPS address your phone and agents use. Set this URL for notification links and reverse proxies. When it is blank, installers can use a direct HTTPS listener with an explicitly configured origin covered by its certificate. For a self-signed listener the installer carries the public certificate, verifies both downloads and stores the certificate with the agent identity. This does not change system trust. After replacing that certificate, revoke and re-enroll affected agents through a trusted connection.

## 3. Energy and tariff

**Energy → Tariffs & time of use**: a suggested flat rate of 0.3326 AUD/kWh is shown as *suggested only*. Enter your actual tariff, flat or time-of-use, with daily supply charge and tax setting. Assign tariffs to sites under **Systems → Sites**. Colocation sites can use a free tariff.

## 4. UPS and power domains

**UPS & outlets → Connect NUT**: host, port (3493), optional STARTTLS and certificate pin. Read-only telemetry needs no credentials. Press **List UPS devices**, select the UPS names and save. If you have a private discovery bundle, paste it under **Import discovery bundle** to preview the values before saving. Credentials are always entered separately.

Check that mains state, charge, runtime and load match `upsc` on the NUT host.

Then **Add domain**: a power domain is the set of systems fed by one or more UPSs. Choose the **policy owner**:

- `native`: NUT `upsmon` alone handles power loss. RackPilot only observes.
- `coexist` (default): RackPilot runs an earlier, orderly graceful sequence, and native NUT stays the last line of defence.
- `rackpilot`: RackPilot orchestrates. Keep NUT's own shutdown configured anyway.

Read [NUT.md](NUT.md) for where the NUT primary should live.

## 5. Sites, groups and systems

**Systems → Sites / Groups** first, then **Add system**. One physical machine is one system with several methods (for example Redfish to start, the agent to shut down, Proxmox for guests). For each system set:

- kind, site, power domain, group, tags
- **Depends on**: systems that must be up first and go down last
- **Always on / control plane**: never included in schedules or outlet cuts (controller, network, NUT source)
- watts on/standby (manual or measured), shutdown/startup timeouts, priority
- methods and roles (`observe`, `shutdown`, `start`) and their parameters

Use **Test** on each method. Tests are read-only and never send power commands. Shortcuts:

- **Proxmox**: add a Proxmox integration in Systems, then **Proxmox → Preview inventory** to import nodes and guests ([PROXMOX.md](PROXMOX.md)).
- **Agents**: **Agents → Enroll a host** generates a one-time command per OS. Approve the agent only when the fingerprint printed on the host matches the one shown in the UI.
- **Redfish / IPMI / PiKVM / TrueNAS / Kemp / Wake-on-LAN / probes**: add an integration (endpoint, TLS pin, credential), then attach a method to the system.
- **Getting machines back on**: open the system in **Systems** and expand **Startup guidance**. It gives Wake-on-LAN commands for the platform (ethtool with NetworkManager, systemd-networkd, ifupdown or Proxmox persistence; PowerShell for Windows; `pmset` for macOS), BIOS AC-loss and Wake-on-LAN settings for HPE, Supermicro, Dell and generic boards, and a way to test start-up without touching the schedule.

The **Startup dependencies** card shows the order. Validation warnings appear for cycles, unassigned outlets, cross-site dependencies and anything that would cut the controller's own power or network.

## 6. First schedule

**Schedules → New schedule**: the suggested times are 23:00 shutdown and 07:00 start, a 30-minute warning, every day. Pick targets (systems, groups or domains), exceptions and the catch-up window. The timeline and the next 7 days preview show exactly what will happen. New schedules start in **dry run**.

## 7. Notifications

**Notifications → Add channel**: ntfy (server URL, topic, optional token), webhook (HMAC-signed JSON) or SMTP. Send a test. Set **Controller URL** so links and ntfy action buttons (Skip tonight, Delay 2 hours) work from your phone over LAN/VPN. Action links are single-use, short-lived and tied to one job.

## 8. Rehearse, then arm

1. **Systems → select → Preview plan → Run dry test**. Check **Activity** for each step and any `blocked` reasons.
2. **UPS & outlets → Simulate outage** with your policy values to see the timeline.
3. Let one scheduled occurrence run as a dry run and check the warning notification arrived.
4. Download and validate an encrypted backup (**Settings → Backups**).
5. Arm deliberately: each schedule (**Edit schedule → Armed**), each power domain (**Edit policy → Outage armed**) and finally **Settings → Automation master switch**. Each step needs the typed confirmation `ARM`.

**Emergency stop** (top right) disarms automation immediately and stops new actions. It cannot undo commands that were already sent.

Before arming outage policies or outlet cuts on real equipment, complete [COMMISSIONING.md](COMMISSIONING.md).

### Let Proxmox handle guest startup

In Settings → Automation, set **Let Proxmox start its own guests** to **0 seconds**. RackPilot still shuts guests down gracefully before their node. It omits guests from startup jobs, including schedules, tests and outage recovery. Enable **Start at boot** on each guest you want Proxmox to bring back. An open Proxmox web shell does not block shutdown. Backups, migrations and other active tasks still do. RackPilot checks for these before a scheduled shutdown stops any guests, then checks again before the node stops.

**Night routine** shows current guest counts. **Edit times** changes shutdown, wake and warning times without changing the selected machines. **Advanced** opens schedule exceptions, host settings and notifications. Expand them to see individual guests. Stale readings count as unconfirmed. During the scheduled warning window, **Skip tonight** cancels that shutdown and its wake. **Delay 2 hours** keeps the original wake time.

**Recover guests when host shutdown is blocked** is an optional exception to host-only startup. It applies only when RackPilot stopped the guest and the node shutdown was blocked before dispatch. A failed test restores those guests immediately. A nightly schedule restores them at the scheduled wake time. An ambiguous node command never qualifies. With this option off, guests on a node that never reboots need operator recovery. An empty paired startup reports failure.

Enable **Start hosts independently** to let each physical host begin booting without waiting for the others. Keep this off for hosts that require storage or networking to be ready before they boot. UPS recovery stagger and concurrency limits still apply. The shutdown order stays unchanged.

Use **Test run → Check before test** to see both plans without sending a power command. A host can take several minutes to answer after its power button is pressed. Activity shows its readiness deadline. A backup start method only becomes eligible early with fresh, trusted evidence that the machine is still off.
