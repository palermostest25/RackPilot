# Smart plugs

RackPilot can switch a smart plug (or a power strip fed by one) as an outlet.
The usual setup is:

```
UPS ──► smart plug ──► power strip ──► NAS, servers (BIOS: power on after AC loss)
UPS ──► controller, network switch, NUT host   (never on the switched plug)
```

At night RackPilot shuts the loads down gracefully, cuts the plug once they
are off, and switches it back on in the morning. Servers set to power on after
AC loss then boot on their own; RackPilot also sends Wake-on-LAN or BMC
power-on where configured. During a mains outage the domain can do the same:
cut after the outage shutdown, and switch the plug on first when mains has
been stable long enough, so everything restarts without anyone pressing a
button.

## Supported plugs

| Family | Models | Credentials | Metering |
|---|---|---|---|
| TP-Link Tapo | P100, P105, P110, P110M, P115 (KLAP; newer TPAP firmware via `insomniacslk/tapo`) | Tapo app account email and password | P110, P110M, P115 |
| Shelly Gen2 and later | Plus Plug S, Plug S Gen3, Plus 1PM, Pro 1PM/2PM/4PM (choose the channel) | Device password, if authentication is enabled | yes |

Give the plug a DHCP reservation so its address does not change. RackPilot
talks to it on the LAN only. No cloud account access is used.

## Set it up

1. **UPS & outlets → Add outlet.** Name it, choose the power domain, and pick
   **Smart plug · TP-Link Tapo** or **Smart plug · Shelly** as the physical
   feed. Enter the plug's IP address and credentials, then **Save and
   connect**. RackPilot reads the plug and binds the outlet to its device ID.
   A different plug answering at that address later is refused.
2. **Systems.** Open every system plugged into the strip and tick the outlet
   under *Physical feeds*. A dual-PSU server needs both supplies on switched
   feeds, or cutting one does nothing.
3. **Grace for systems without a BMC.** RackPilot normally cuts only when a
   BMC or hypervisor confirms each load is off. For a NAS or server without
   one, set *Cut this many minutes after a load … stops answering* (for
   example 10). After a load acknowledges its shutdown and goes silent,
   RackPilot waits that long, then cuts. If the load answers again, nothing
   is cut. On a metering plug you can also require the draw to fall below a
   standby limit (for example 15 W).
4. Tick **commissioned** and **Allow scheduled and outage cuts** (type `ARM`).
5. **Schedules.** Create a schedule (for example 23:00 shutdown, 06:00 start),
   tick *Request commissioned outlet cutoff after verified shutdown*, run it
   as a dry run, then arm it. For outages, tick the outlet option in the power
   domain policy.
6. Set every server on the strip to power on after AC loss in its BIOS
   ("Restore on AC power loss: Power on" or HPE "Automatic Power-On: Always
   Power On"), or give it Wake-on-LAN or a BMC start method.

## Safety

- The plug is switched on only when the domain UPS reports mains, never on
  battery.
- A switch command that may have reached the plug is never resent. The step
  becomes `unknown` and waits for an operator.
- Credentials are stored in the vault and are never logged or exported.
- Never put the controller, the network switch, the NUT host or the UPS input
  on a switched plug. RackPilot refuses outlets that feed control-plane or
  always-on systems.
