# Home Assistant integration

RackPilot ships a HACS-compatible Home Assistant custom integration (`domain: rackpilot`, minimum Home Assistant `2026.3.0`) inside this repository under [`custom_components/rackpilot/`](../custom_components/rackpilot/).

It exposes:

- **Full cooler control and metering** (mode, timed run, automatic rule thresholds, temperature, power, energy, status text, and fault reporting).
- **Read-only rack status** (next scheduled shutdown and start, running guest count, current activity, controller version, armed flags, and per-host power states where `unreachable` is kept distinct from `off`).

## Safety boundaries

- **No disruptive power controls in Home Assistant.** The `home-assistant` service token cannot shut down or start hosts, skip or delay schedules, press relays, change controller settings, or read secrets/backups.
- **Commands are sent once, never retried.** If a request times out or fails, the integration refreshes state from RackPilot and reports the error rather than replaying an ambiguous command.
- **Certificate pinning for self-signed controllers.** When RackPilot uses its own self-signed HTTPS certificate, Home Assistant displays the SHA-256 fingerprint for confirmation and pins that exact certificate. If the certificate changes or the token is revoked, Home Assistant prompts for re-authentication rather than silently trusting a new certificate.

## 1. Create a Home Assistant token in RackPilot

1. Sign in to RackPilot as an administrator and open **Cooler**.
2. Under **Service tokens**, choose **Home Assistant** (`home-assistant` scope) and enter a label (for example `Home Assistant`).
3. Click **Create token** and copy the token immediately — it is shown once and stored only as a SHA-256 hash.

A `climate`-scoped token (used by RackLume) also works if you only want cooler entities without rack status sensors.

## 2. Install via HACS

1. In Home Assistant, open **HACS → Custom repositories**.
2. Add `https://github.com/palermostest25/RackPilot` with category **Integration**.
3. Install **RackPilot** and restart Home Assistant.

## 3. Configure in Home Assistant

1. Go to **Settings → Devices & services → Add integration → RackPilot**.
2. Enter your RackPilot address (for example `https://rackpilot.example.invalid:8787`) and the `home-assistant` service token.
3. If RackPilot presents a self-signed certificate, verify the displayed SHA-256 fingerprint against your controller and submit to pin it.

To rotate a revoked token or update a changed address/certificate later, use **Re-authenticate** or **Reconfigure** on the RackPilot integration entry.

## Entities

RackPilot polls every 30 seconds (`GET /api/v1/climate` and `GET /api/v1/status`).

### Cooler device (one device per configured cooler)

| Platform | Translation key | Description |
|---|---|---|
| `select` | `mode` | Cooler mode: `auto` (Automatic), `on` (On), `off` (Off) |
| `button` | `run_2h` | Start a 2-hour timed run (handing back to `auto` afterwards) |
| `switch` | `automatic_rule` | Enable or disable automatic temperature control (config) |
| `number` | `on_above` | Turn on above (°C, 10–60 °C, step 0.5, config) |
| `number` | `off_at` | Turn off at or below (°C, 5–55 °C, step 0.5, config) |
| `number` | `minimum_run` | Minimum run time (hours, 0–24 h, step 0.5, config) |
| `binary_sensor` | `running` | Whether the smart plug is currently on (unavailable if plug unreachable) |
| `binary_sensor` | `problem` | Fault or unreachable plug; `detail` attribute carries RackPilot's reason |
| `sensor` | `temperature` | Rack air temperature (°C; unknown while sensor reading is stale) |
| `sensor` | `power` | Current cooler draw (W; unavailable if plug unreachable) |
| `sensor` | `energy_today` | Cooler energy today (Wh, displayed in kWh) |
| `sensor` | `energy_month` | Cooler energy this month (Wh, displayed in kWh) |
| `sensor` | `reason` | Plain-English reason for the current cooler state |
| `sensor` | `runs_until` | Timestamp when the active timed run or minimum run ends |

### RackPilot hub device (requires `home-assistant` scope)

| Platform | Translation key | Description |
|---|---|---|
| `sensor` | `next_shutdown` | Next scheduled rack shutdown timestamp |
| `sensor` | `next_start` | Next scheduled or override wake timestamp |
| `sensor` | `guests_running` | Currently running VM/container count |
| `sensor` | `activity` | `idle`, `shutdown`, `startup`, `asleep`, or `other` |
| `sensor` | `version` | Running RackPilot controller version (diagnostic) |
| `sensor` | `host` (one per host) | Verified host power state: `on`, `ready`, `booting`, `stopping`, `off`, `unreachable`, `unknown` |
| `binary_sensor` | `armed` | Master automation switch state |
| `binary_sensor` | `schedule_armed` | Night routine schedule armed state |
| `binary_sensor` | `outage_armed` | UPS power-outage shutdown armed state |

## Actions

### `rackpilot.run_cooler`

Targets a cooler `select` entity (its Mode entity) and starts a timed run for `hours` (`0.5` to `24` hours, step `0.5`). When the timer expires, RackPilot turns the cooler off unless rack air is still above the `on_above` threshold with automatic control armed, in which case automatic control keeps it running.

```yaml
action: rackpilot.run_cooler
target:
  entity_id: select.coolzy_mode
data:
  hours: 4
```

## API endpoints used

| Endpoint | Scope | Purpose |
|---|---|---|
| `GET /api/v1/climate` | `climate`, `home-assistant` | Poll cooler telemetry, rule settings, and plug health (`schema: rackpilot.climate/v1`) |
| `POST /api/v1/climate/{id}/command` | `climate`, `home-assistant` | Send `on` (optional `run_sec`), `off`, or `auto` |
| `PUT /api/v1/climate/{id}/rule` | `climate`, `home-assistant` | Update `on_above_c`, `off_at_or_below_c`, `min_on_sec`, `auto_armed` |
| `GET /api/v1/status` | `home-assistant` | Read-only rack status snapshot (`schema: rackpilot.status/v1`) |
