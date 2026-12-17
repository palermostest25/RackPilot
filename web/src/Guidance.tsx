import { useState } from "react";
import { Command } from "./Fleet";

// Startup guidance: how a system comes back after RackPilot shuts it down.
// Everything here is read-only advice. RackPilot never changes NIC, BIOS or
// BMC settings; the owner runs these steps during commissioning.

const nicPattern = /^[A-Za-z0-9_.:@-]{1,15}$/;
const macPattern = /^([0-9A-Fa-f]{2}[:-]){5}[0-9A-Fa-f]{2}$/;

type Platform = "linux" | "proxmox" | "truenas" | "windows" | "macos" | "guest" | "other";

function platformOf(kind: string): Platform {
  switch (kind) {
    case "linux":
    case "server":
      return "linux";
    case "proxmox_node":
      return "proxmox";
    case "truenas":
      return "truenas";
    case "windows":
      return "windows";
    case "macos":
      return "macos";
    case "guest":
      return "guest";
    default:
      return "other";
  }
}

const firmware: Record<string, { label: string; steps: string[] }> = {
  hpe: {
    label: "HPE ProLiant Gen9/Gen10 (RBSU, iLO 4/5)",
    steps: [
      "System Utilities (F9) → System Configuration → BIOS/Platform Configuration (RBSU) → Server Availability → Automatic Power-On: choose Restore Last Power State or Always Power On.",
      "Same menu → Power-On Delay: stagger hosts that share a UPS (for example 15, 30, 45 s) to limit inrush.",
      "Same menu → Wake-On LAN: enable only if you plan to wake the server by magic packet. iLO power-on through Redfish or IPMI is the more reliable start method on ProLiant.",
      "In iLO, create a dedicated account with only the Virtual Power and Reset privilege for RackPilot.",
    ],
  },
  supermicro: {
    label: "Supermicro X10/X11 (BIOS + IPMI)",
    steps: [
      "BIOS Setup (Del) → Advanced → Boot Feature → Restore on AC Power Loss: Power On or Last State.",
      "Start the server through IPMI chassis power on (or Redfish where the firmware offers it) rather than WoL. The BMC keeps standby power as long as AC is present.",
      "IPMI web UI → Configuration → Users: create an Operator-level account for RackPilot and use LAN+ with a modern cipher suite (cipher 17 where supported).",
    ],
  },
  dell: {
    label: "Dell PowerEdge (iDRAC)",
    steps: [
      "System Setup (F2) → System BIOS → System Security → AC Power Recovery: Last or On.",
      "Same page → AC Power Recovery Delay: Random or User Defined, to stagger hosts.",
      "Use iDRAC Redfish On / GracefulShutdown as the start and stop methods. Create an iDRAC user with the Operator role.",
    ],
  },
  generic: {
    label: "Desktop or consumer motherboard (generic, labelled as such)",
    steps: [
      "Find the AC-loss setting. Common names are Restore on AC Power Loss, After Power Loss, AC Back or State After G3, usually under Advanced → APM, Power Management or Chipset. Choose Power On or Last State.",
      "Disable ErP / EuP Ready or Deep Sleep. These cut standby power to the network card, so WoL from shutdown stops working.",
      "Enable Wake on LAN, Power On By PCI-E or Resume by PME. Onboard NICs and add-in cards may have separate settings.",
      "Menu names vary by vendor and firmware version. Check your board manual.",
    ],
  },
  mac: {
    label: "Apple Mac",
    steps: [
      "Run pmset -g. If it lists autorestart, sudo pmset -a autorestart 1 restarts the Mac when AC returns after a power failure.",
      "Wake for network access (pmset womp) wakes a sleeping Mac. It does not power on a Mac that has shut down. Apple silicon Macs cannot be powered on remotely by RackPilot, so mark their start method as manual.",
    ],
  },
};

function wolCommands(p: Platform, nic: string, mac: string): { label: string; text: string }[] {
  const n = nicPattern.test(nic) ? nic : "";
  const m = macPattern.test(mac) ? mac.replaceAll("-", ":").toLowerCase() : "";
  if (!n) return [];
  switch (p) {
    case "linux":
    case "proxmox":
      return [
        { label: "1. Check what the NIC supports (look for g in Supports Wake-on)", text: `sudo ethtool ${n} | grep -i wake-on` },
        { label: "2. Enable magic packet until the next reboot", text: `sudo ethtool -s ${n} wol g` },
        ...(p === "proxmox"
          ? [
              {
                label: "3. Persist on Proxmox (ifupdown2): add this line under the physical NIC's iface stanza in /etc/network/interfaces, then run ifreload -a from the local console",
                text: `iface ${n} inet manual\n\tpost-up /usr/sbin/ethtool -s ${n} wol g`,
              },
            ]
          : [
              {
                label: "3a. Persist with NetworkManager",
                text: `conn=$(nmcli -g GENERAL.CONNECTION device show ${n})\nsudo nmcli connection modify "$conn" 802-3-ethernet.wake-on-lan magic\nsudo nmcli connection up "$conn"`,
              },
              ...(m
                ? [
                    {
                      label: "3b. Or persist with systemd-networkd/udev: save as /etc/systemd/network/50-rackpilot-wol.link (keeps the default naming policy)",
                      text: `[Match]\nMACAddress=${m}\n\n[Link]\nNamePolicy=keep kernel database onboard slot path\nMACAddressPolicy=persistent\nWakeOnLan=magic`,
                    },
                  ]
                : []),
              { label: "3c. Or persist with ifupdown: add under the iface stanza in /etc/network/interfaces", text: `\tpost-up /usr/sbin/ethtool -s ${n} wol g` },
            ]),
        { label: "4. After a reboot, confirm Wake-on shows g", text: `sudo ethtool ${n} | grep -E '^\\s*Wake-on'` },
      ];
    case "truenas":
      return [
        {
          label: "Add as a Post Init command (System → Advanced → Init/Shutdown Scripts). TrueNAS upgrades keep it. Do not install packages on the appliance.",
          text: `ethtool -s ${n} wol g`,
        },
      ];
    case "windows":
      return [
        { label: "1. List physical adapters", text: "Get-NetAdapter -Physical | Format-Table Name, InterfaceDescription, MacAddress, Status" },
        {
          label: "2. Show the driver's wake settings (names vary by vendor)",
          text: `Get-NetAdapterAdvancedProperty -Name "${n}" | Where-Object DisplayName -Match 'Wake|WOL|Magic|Shutdown' | Format-Table DisplayName, DisplayValue`,
        },
        {
          label: "3. Arm magic-packet wake (elevated PowerShell)",
          text: `Enable-NetAdapterPowerManagement -Name "${n}" -WakeOnMagicPacket\nSet-NetAdapterAdvancedProperty -Name "${n}" -DisplayName "Wake on Magic Packet" -DisplayValue "Enabled"`,
        },
        { label: "4. Confirm the adapter is armed", text: "powercfg /devicequery wake_armed" },
      ];
    case "macos":
      return [{ label: "Wake from sleep only (not from shutdown)", text: "pmset -g | grep -E 'womp|autorestart'\nsudo pmset -a womp 1" }];
    default:
      return [];
  }
}

export function StartupGuidance({ system }: { system: any }) {
  const p = platformOf(system.kind);
  const integrations = (system.methods || []).map((m: any) => m.type);
  const [vendor, setVendor] = useState(
    p === "macos" ? "mac" : integrations.includes("ipmi") ? "supermicro" : integrations.includes("redfish") ? "hpe" : "generic",
  );
  const [nic, setNic] = useState("");
  const mac = (system.macs || [])[0] || "";
  const commands = wolCommands(p, nic, mac);
  const nicHint: Record<string, string> = {
    linux: "ip -br link",
    proxmox: "ip -br link   # use the physical port, not vmbr0",
    truenas: "ip -br link",
    windows: "Get-NetAdapter -Physical",
  };
  return (
    <details>
      <summary>Startup guidance · Wake-on-LAN and BIOS power return</summary>
      <div className="stack">
        <p className="notice">
          BIOS AC-loss restore runs only when AC power is actually removed and then returns. After a graceful
          shutdown with the UPS still supplying power, the machine sits in soft-off. To start it you need BMC
          power-on, Wake-on-LAN, or a separately commissioned outlet off/on cycle. RackPilot does not change NIC,
          BIOS or BMC settings. These steps are for you to run.
        </p>
        {p === "guest" ? (
          <p className="muted">
            Guests use a virtual NIC: Wake-on-LAN does not apply. RackPilot starts guests through the Proxmox API
            after the node is ready. Wake the physical node instead.
          </p>
        ) : (
          <>
            <h3>Wake-on-LAN</h3>
            {p === "other" ? (
              <p className="muted">
                No generic WoL steps for this platform. Check the vendor documentation, and prefer a BMC or a
                commissioned outlet for startup.
              </p>
            ) : (
              <>
                <small>
                  WoL needs standby power, a NIC and driver that support wake from S5, and the right firmware
                  settings. Not every NIC supports wake from shutdown. Find the interface with{" "}
                  <code>{nicHint[p] || "the OS network settings"}</code>, then enter its name.
                  {mac ? ` The first MAC recorded for this system is ${mac}.` : " Add the MAC address to the system so RackPilot can send the packet."}
                </small>
                <label>
                  Interface name
                  <input
                    value={nic}
                    maxLength={15}
                    placeholder={p === "windows" ? "Ethernet" : "eno1"}
                    aria-invalid={nic !== "" && !nicPattern.test(nic)}
                    onChange={(e) => setNic(e.target.value.trim())}
                  />
                </label>
                {nic !== "" && !nicPattern.test(nic) && <small className="bad">Use letters, digits, dot, dash, colon or underscore (max 15).</small>}
                {commands.map((c) => (
                  <Command key={c.label} label={c.label} text={c.text} />
                ))}
              </>
            )}
          </>
        )}
        <h3>Firmware power return</h3>
        <label>
          Platform
          <select value={vendor} onChange={(e) => setVendor(e.target.value)}>
            {Object.entries(firmware).map(([id, f]) => (
              <option key={id} value={id}>
                {f.label}
              </option>
            ))}
          </select>
        </label>
        <ol>
          {firmware[vendor].steps.map((s) => (
            <li key={s}>{s}</li>
          ))}
        </ol>
        <h3>Test without touching the schedule</h3>
        <ol>
          <li>Pick a maintenance window. Make sure you have local or out-of-band access to this machine.</li>
          <li>Shut it down from its own OS, or run a manual graceful shutdown from Systems.</li>
          <li>Wait until RackPilot shows it off with trusted evidence (BMC or hypervisor). A failed ping alone is not proof.</li>
          <li>Select it in Systems and run a manual Start. The nightly schedule stays as it is.</li>
          <li>Confirm it came back (readiness checks pass), then mark the start method as commissioned.</li>
        </ol>
      </div>
    </details>
  );
}
