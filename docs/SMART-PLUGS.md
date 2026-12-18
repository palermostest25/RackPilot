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

## Simple view

1. Open **Simple → Night routine**. Connect your plug and select every physical host on the strip. Use **Add host** for missing machines. Existing assignments stay selected to prevent accidentally ignoring a load.
2. Choose shutdown and restore times. For example, 23:00 starts graceful shutdown and 06:00 restores power after a successful cut. Time spent shutting down reduces the actual hours without power. Check the displayed days, timezone and exceptions.
3. Leave the wait at zero for independent confirmation. A positive wait accepts a risk. An acknowledged shutdown followed by silence can also mean network failure. For a physical server that depends on a NAS on the same commissioned smart plug, the server must complete its wait before NAS shutdown. If both rely on silence, a ten-minute wait can take twenty minutes plus shutdown time. Guest shutdown still requires independent evidence. An answering load blocks the cut.
4. Optional **Also protect this rack during a power outage** applies to the whole UPS group. Check the thresholds and allow enough battery runtime for the entire sequence. Leave native NUT protection running. Choose whether to restart previously running systems after mains and charge recover.
5. **Review routine** previews the plan. Practice saves the schedule and feed assignments with switching disabled. Check connections, confirm the meter sees the running loads, verify the unloaded plug, check peak and inrush ratings, and test AC return boot before enabling. Verify each power cord. Keep the UPS monitor, controller and network on a separate always-powered feed.
6. Once checks pass, confirm the wiring and boot tests and type **ARM**. This enables the master switch, schedule, plug and any selected outage policy together. Use **Expert** for separate controls, other armed policies, multi-feed systems or changes to existing wiring.

## Expert view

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
4. Set **Switching mode** to **Allow switching after safety checks**, confirm your wiring and unloaded tests and enable scheduled and outage cuts. Type `ARM` when prompted.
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
