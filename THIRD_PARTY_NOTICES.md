# Third-party notices

RackPilot is licensed under Apache-2.0. The release binaries and the embedded web UI include the components below. No source code was copied from the reference projects listed in [docs/RESEARCH.md](docs/RESEARCH.md). RackPilot talks to them only through their documented protocols and APIs.

## Go modules compiled into the binaries

| Module | Version | License |
|---|---|---|
| modernc.org/sqlite (includes the public-domain SQLite amalgamation, transpiled) | v1.63.0 | BSD-3-Clause |
| modernc.org/libc (includes portions of musl libc, MIT) | v1.80.1 | BSD-3-Clause |
| modernc.org/mathutil | v1.7.1 | BSD-3-Clause |
| modernc.org/memory | v1.12.1 | BSD-3-Clause |
| github.com/remyoudompheng/bigfft | v0.0.0-20230129092748-24d4a6f8daec | BSD-3-Clause |
| github.com/dustin/go-humanize | v1.1.0 | MIT |
| github.com/google/uuid | v1.6.0 | BSD-3-Clause |
| golang.org/x/crypto (argon2) | v0.62.0 | BSD-3-Clause |
| golang.org/x/sys | v0.51.0 | BSD-3-Clause |
| Go standard library and runtime | 1.27 | BSD-3-Clause |

CI generates the full license report (`go-licenses.csv`) and a CycloneDX SBOM for the web UI (`web.cdx.json`) and attaches both to each release.

## Web UI (bundled into `web/dist`)

| Package | Version | License |
|---|---|---|
| react, react-dom | 19.3.1 | MIT |
| scheduler | 0.28.0 | MIT |
| lucide-react (icons) | 1.94.0 | ISC |
| @fontsource-variable/inter (Inter font files) | 5.3.2 | SIL Open Font License 1.1 (font), MIT (packaging) |

## Tools used at runtime but not distributed

| Tool | License | Use |
|---|---|---|
| Network UPS Tools (`upsd`, drivers, `upsmon`) | GPL-2.0-or-later | Separate program. RackPilot speaks the network protocol (RFC 9271). The helper writes NUT configuration files for a dedicated local install. |
| ipmitool | BSD-3-Clause (Sun Microsystems) | Run as a separate process for the IPMI method. It is included in the container image from Debian packages. |
| Debian base image packages (container only) | Various, see `/usr/share/doc/*/copyright` in the image | Runtime base for the OCI image |

Full license texts are available in each module's source distribution and in the release SBOM.
