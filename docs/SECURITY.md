# Security

RackPilot can turn machines off, so treat the controller like a BMC: keep it on a trusted LAN or VPN, never expose it to the internet, and keep the master key and backups safe.

Report vulnerabilities privately through GitHub's **Report a vulnerability** (Security tab) on this repository. Do not open public issues for them.

## Threat model in brief

| Asset | Main threats | Controls |
|---|---|---|
| Power actions | Unauthorised shutdown, replayed or forged commands, a bug that forces power off | Roles, re-authentication, CSRF, single-use tokens, graceful-only adapters, durable "unknown, never replay" executor, arming with typed `ARM` |
| Credentials (BMC, Proxmox, NUT, TrueNAS, notifier) | Disclosure via logs, exports, URLs, UI | AES-256-GCM vault, write-only fields in the UI, redaction, secrets never in URLs or process arguments |
| Controller host | Data loss after power loss, SD-card wear, a missing mount creating an empty database | Data marker + UUID mount, fail-closed open, SQLite WAL with `synchronous=FULL`, atomic writes, backups |
| Agents | Rogue agent, replay, a stolen enrollment link | ed25519 identity, nonce challenge, short-lived single-use enrollment tokens, owner approval of each fingerprint |
| The network around it | SSRF into the controller or cloud metadata, a public BMC or NUT | Destination guard, management IPs restricted to private ranges, documented private-only exposure |

**Out of scope**: an attacker with root on the controller host, physical access, or control of your hypervisor. They can read the master key and act as RackPilot.

## Authentication and sessions

- **No default account.** On first start the controller writes a one-time `setup-token` (mode 0600) into the data directory. Creating the owner account requires it. Remote enrollment and agent endpoints stay closed until an owner exists.
- Passwords are hashed with bcrypt (cost 12).
- Sessions use a random cookie (`HttpOnly`, `SameSite=Strict`, `Secure` behind HTTPS). Only a hash is stored server-side. Defaults: 720 min idle timeout and 168 h maximum age (**Settings → Security**).
- Every state-changing request needs the `X-CSRF-Token` header for the session and a matching `Origin`, which must equal the configured controller origin.
- Logins are rate-limited per IP and per user name (default 10 attempts per 15 min).
- **Re-authentication**: arming, outlet control, backups, restore, user management, settings and fleet changes need a password confirmation within the last 5 minutes (configurable). The API answers `428` until you confirm.
- **Roles**: `owner` (users, backups, restore, import), `admin` (configuration, power and fleet), `operator` (run, retry, cancel and skip jobs, run tests, emergency stop), `viewer` (read-only).
- TOTP, passkeys and OIDC are **not implemented**. Use a strong password and keep the controller on a private network or VPN.

## Secrets

- Integration credentials, NUT passwords, notifier tokens and webhook secrets are encrypted with AES-256-GCM. The 256-bit master key lives in `master.key` (mode 0600) in the data directory, or in a systemd credential when the installer sets one up.
- The browser never receives a saved secret back. Fields show "saved" and accept only a replacement.
- Logs, events, diagnostics and the configuration export go through `secrets.RedactString`. The export contains no secrets.
- **Encrypted full backups** contain the database and secrets. They are encrypted with a passphrase you choose (Argon2id key derivation, then AES-256-GCM). The passphrase is never stored. See [BACKUPS.md](BACKUPS.md).
- **If you lose `master.key` and have no encrypted backup**, saved credentials cannot be recovered. Re-enter them. Configuration and history remain readable.

## Power-action safety

- Adapters only implement graceful operations. There is no code path that sends Proxmox `stop`, Redfish `ForceOff`/`ForceRestart`, IPMI `off`/`cycle`/`reset`, or a PiKVM ATX long press. Tests assert this.
- A step that was being issued when the process stopped becomes `unknown` and is never replayed.
- Outlet cuts need trusted, identity-bound evidence that every load on the outlet is off, a commissioned outlet, and an outlet that does not feed a control-plane system.
- **Emergency stop** stops new actions only. It cannot undo commands that were already sent.

## Phone actions and notifications

- ntfy action buttons carry a random, **single-use, short-lived** token (default 120 min, **Settings → Notifications**). The token is tied to one job, one action and one recipient, and only its hash is stored. Tokens are invalidated when the job changes state. Dangerous actions (anything that issues power commands) are never available as one-tap tokens. They open the authenticated web page instead.
- Webhooks can be signed: `X-Signature-256: sha256=<hex HMAC-SHA256 of the body>` with your shared secret. Verify it on the receiver.
- Never put secrets in ntfy topic names. Use ntfy access tokens.

## Network

- **Listen address.** The native installer binds `127.0.0.1:8787` by default. Expose it through Tailscale Serve or a private reverse proxy, and set the matching origin with `install.sh reconfigure --origin https://…`.
- **HTTPS.** RackPilot does not terminate TLS itself. Use Tailscale Serve, Caddy or nginx on a private network. Cookies are marked `Secure` when the configured origin is HTTPS.
- **SSRF guard.** Outbound requests to link-local addresses, cloud metadata addresses and the controller's own loopback are refused. Device control is restricted to private address ranges. HTTP redirects are never followed.
- **TLS to devices.** Proxmox, Redfish, PiKVM, TrueNAS and NUT STARTTLS support CA bundles or SHA-256 certificate pinning. A pin mismatch fails closed, and there is no "ignore TLS errors" switch.
- **Response headers**: strict CSP (`default-src 'self'`), `frame-ancestors 'none'`, `nosniff`, `no-referrer`. The UI is embedded in the binary and loads nothing from a CDN.
- **Not provided**: a Prometheus `/metrics` endpoint and an OpenAPI document. Use `/readyz` for readiness and **Settings → Diagnostics** for a redacted diagnostic export.

## Processes and privileges

- The controller runs as the unprivileged `rackpilot` user with a hardened systemd unit: `NoNewPrivileges`, `ProtectSystem=strict`, a read-only root except the data directory, `PrivateTmp`, and `MemoryMax=256M`.
- The optional `rackpilot-nut-helper` runs as root only to write NUT's five config files. It listens on a Unix socket (mode 0660, owned by root, group `rackpilot`). It accepts a fixed set of typed requests: preview, apply with a matching confirmation hash, and status. It refuses to touch files it did not create, symlinks or world-writable directories. It rolls back if the NUT restart fails.
- Adapters never run a shell. `ipmitool` is run with a fixed argument list, and the password is passed through an environment variable, not the command line.
- Agents run as root/SYSTEM (shutdown needs it). They accept only typed, signed instructions (shutdown with an operation ID, and a Wake-on-LAN relay to a validated private broadcast address), not arbitrary commands.

## Supply chain

- Go modules are pinned in `go.sum` and verified (`go mod verify`). npm dependencies are pinned in `package-lock.json` and installed with `npm ci`.
- CI runs `govulncheck`, `npm audit`, `go-licenses` and `shellcheck`, and generates an SBOM.
- Releases publish `SHA256SUMS`. The installer verifies every file against it before installing. Check the sums yourself before running anything as root.
- The container image is built from a digest-pinned Debian base, runs as UID 8787, and uses a read-only root filesystem.
