import { useEffect, useState } from "react";
import { BatteryCharging, Play, ShieldAlert } from "lucide-react";
import { admin, api, notify, type Props } from "./shared";
import { Action, Badge, Choices, Form, fields, save } from "./ui";

const fmtMin = (sec: number) => Math.round((sec || 0) / 60);

function fmtTimeline(sec: number) {
  if (sec < 60) return `+${sec}s`;
  const m = Math.floor(sec / 60),
    s = sec % 60;
  return s ? `+${m}m ${s}s` : `+${m}m`;
}

export default function Outage({ data, refresh }: Props) {
  const domains: any[] = data.domains || [];
  const [which, select] = useState("");
  const current =
    domains.find((d) => d.id === which) ||
    domains.find((d) => d.outage_armed) ||
    domains.find((d) => !d.always_on) ||
    domains[0];

  if (!current) {
    return (
      <div className="simpleWidth stack">
        <section className="card stack">
          <h2>
            <BatteryCharging size={18} /> Power outage
          </h2>
          <p>
            Connect a UPS and create a power group first so RackPilot knows what
            to shut down when power fails.
          </p>
          <div>
            <a className="button primary" href="#ups">
              Set up UPS &amp; outlets
            </a>
          </div>
        </section>
      </div>
    );
  }

  return (
    <div className="simpleWidth stack">
      {domains.length > 1 && (
        <div className="row">
          <select
            aria-label="Power group"
            value={current.id}
            onChange={(e) => select(e.target.value)}
          >
            {domains.map((d) => (
              <option key={d.id} value={d.id}>
                {d.name}
              </option>
            ))}
          </select>
        </div>
      )}
      <OutageDomain
        key={current.id + ":" + JSON.stringify(current)}
        data={data}
        domain={current}
        refresh={refresh}
      />
    </div>
  );
}

function OutageDomain({
  data,
  domain,
  refresh,
}: Props & { domain: any }) {
  const [d, set] = useState<any>(() => structuredClone(domain));
  const [sim, showSim] = useState<any[]>();
  useEffect(() => {
    set(structuredClone(domain));
  }, [domain]);

  const dirty = JSON.stringify(d) !== JSON.stringify(domain);
  const canEdit = admin(data);
  const masterArmed = !!data.settings["automation.armed"];
  const live = masterArmed && !!d.outage_armed && !d.always_on;

  const upsList = (d.ups || []).map((u: any) =>
    data.power.ups.find(
      (r: any) => r.source_id === u.source_id && r.ups === u.ups,
    ),
  );
  const systems = data.systems.filter(
    (s: any) => s.domain_id === d.id && !s.parent_id,
  );
  const guests = data.systems.filter(
    (s: any) =>
      s.parent_id && systems.some((h: any) => h.id === s.parent_id),
  );
  const state = data.power.states?.[d.id]?.state || "ONLINE";

  const setPolicy = (patch: Record<string, any>) => {
    set({ ...d, policy: { ...d.policy, ...patch } });
    showSim(undefined);
  };
  const p = fields(d.policy, (v) => {
    set({ ...d, policy: v });
    showSim(undefined);
  });

  const minInput = (
    key: string,
    label: string,
    help: string,
    min: number,
    max: number,
  ) => (
    <label key={key}>
      {label}
      <input
        type="number"
        min={min}
        max={max}
        required
        disabled={!canEdit}
        value={d.policy[key] === "" ? "" : fmtMin(d.policy[key])}
        onChange={(e) => {
          const val =
            e.target.value === ""
              ? ""
              : Math.max(0, Math.round(e.target.valueAsNumber * 60));
          const patch: Record<string, any> = { [key]: val };
          if (
            key === "grace_sec" &&
            typeof val === "number" &&
            d.policy.max_outage_sec > 0 &&
            d.policy.max_outage_sec < val + (d.policy.debounce_sec || 0)
          ) {
            patch.max_outage_sec = 0;
          }
          setPolicy(patch);
        }}
      />
      <small>{help}</small>
    </label>
  );

  const pctInput = (key: string, label: string, help: string) => (
    <label key={key}>
      {label}
      <input
        type="number"
        min={0}
        max={100}
        required
        disabled={!canEdit}
        value={d.policy[key] === "" ? "" : (d.policy[key] ?? 0)}
        onChange={(e) => {
          const val =
            e.target.value === ""
              ? ""
              : Math.min(100, Math.max(0, Math.round(e.target.valueAsNumber)));
          const patch: Record<string, any> = { [key]: val };
          if (
            key === "min_charge_pct" &&
            typeof val === "number" &&
            d.policy.critical_charge_pct > val
          ) {
            patch.critical_charge_pct = val;
          }
          setPolicy(patch);
        }}
      />
      <small>{help}</small>
    </label>
  );

  const graceMin = fmtMin(d.policy.grace_sec);
  const runtimeMin = fmtMin(d.policy.min_runtime_sec);
  const stableMin = fmtMin(d.policy.recovery_stable_sec);
  const shutdownSummary =
    `Shuts down ${graceMin > 0 ? `after ${graceMin} min on battery` : "as soon as power drops"}` +
    (d.policy.min_charge_pct > 0 || runtimeMin > 0
      ? ", or sooner if the UPS hits " +
        [
          d.policy.min_charge_pct > 0 ? `${d.policy.min_charge_pct}% battery` : "",
          runtimeMin > 0 ? `${runtimeMin} min left` : "",
        ]
          .filter(Boolean)
          .join(" or ")
      : "") +
    ".";
  const recoverySummary =
    d.policy.recovery_mode === "remain_off"
      ? "Stays off until you turn it back on manually."
      : `Waits for ${[
          stableMin > 0 ? `${stableMin} min of steady power` : "",
          d.policy.min_recharge_pct > 0 ? `${d.policy.min_recharge_pct}% battery` : "",
        ]
          .filter(Boolean)
          .join(" and ") || "power to return"}, then turns everything back on.`;

  return (
    <>
      <section className="card stack">
        <div className="between">
          <h2>
            <BatteryCharging size={18} /> {d.name}
          </h2>
          <span className={"badge " + (live ? "good" : "warn")}>
            {live
              ? "Armed"
              : d.outage_armed && !masterArmed
                ? "Master switch off"
                : "Monitor only"}
          </span>
        </div>
        {upsList.filter(Boolean).length > 0 ? (
          <div className="grid">
            {upsList.filter(Boolean).map((u: any) => {
              const label = u.stale
                ? "Stale"
                : u.status?.on_battery
                  ? u.status?.low_battery
                    ? "On battery · low"
                    : "On battery"
                  : u.status?.online
                    ? "On mains"
                    : state;
              return (
                <div className="item stack" key={u.source_id + "/" + u.ups}>
                  <div className="between">
                    <strong>{u.ups}</strong>
                    <Badge
                      value={
                        u.stale
                          ? "unknown"
                          : u.status?.on_battery
                            ? "warning"
                            : "on"
                      }
                    />
                  </div>
                  <small>
                    {label}
                    {u.charge?.valid ? ` · ${Math.round(u.charge.v)}% battery` : ""}
                    {u.runtime?.valid
                      ? ` · ${Math.round(u.runtime.v / 60)} min runtime`
                      : ""}
                    {u.real_power?.valid
                      ? ` · ${Math.round(u.real_power.v)} W`
                      : u.load?.valid
                        ? ` · ${Math.round(u.load.v)}% load`
                        : ""}
                  </small>
                </div>
              );
            })}
          </div>
        ) : (
          <small>
            No UPS assigned yet.{" "}
            <a href="#ups">Link a UPS in UPS &amp; outlets</a>.
          </small>
        )}
        <small>
          Protected hosts:{" "}
          {systems.length
            ? systems.map((s: any) => s.name).join(", ") +
              (guests.length ? ` (+${guests.length} guests)` : "")
            : "None assigned yet"}
          .
        </small>
        {d.outage_armed && !masterArmed && (
          <div className="notice warn">
            The automation master switch is off, so outage protection is only
            watching. Arm it in <a href="#settings">Settings</a> when ready.
          </div>
        )}
      </section>

      <section className="card stack">
        <Form
          submit={async () => {
            if (d.outage_armed && !domain.outage_armed) {
              const allMapped = data.systems.filter(
                (a: any) => a.domain_id === d.id,
              );
              if (
                !sim ||
                d.always_on ||
                d.policy_owner === "native" ||
                !d.ups?.length ||
                !allMapped.length ||
                d.ups.some(
                  (u: any) =>
                    !data.power.sources.find((n: any) => n.id === u.source_id)
                      ?.always_on_confirmed,
                )
              ) {
                throw Error(
                  "Click Simulate outage first, and make sure a UPS, mapped systems and always-on telemetry are configured before arming.",
                );
              }
            }
            await save("domain", d);
            refresh();
            notify("Power outage settings saved");
          }}
        >
          <div className="notice stack">
            <strong>How it works</strong>
            <span>{shutdownSummary}</span>
            <span>{recoverySummary}</span>
          </div>
          <h3>
            <ShieldAlert size={16} /> When power goes out
          </h3>
          <small>Whichever limit is reached first starts a clean shutdown.</small>
          <label className="check">
            <input
              type="checkbox"
              disabled={!canEdit}
              checked={!!d.outage_armed}
              onChange={(e) => {
                set({ ...d, outage_armed: e.target.checked });
                showSim(undefined);
              }}
            />
            <span>Automatically shut down during a power outage</span>
          </label>
          <div className="fields">
            {minInput(
              "grace_sec",
              "Wait before shutting down (min)",
              "Ignores brief power blips. Shuts down if power stays out this long.",
              0,
              120,
            )}
            {pctInput(
              "min_charge_pct",
              "Or if battery drops to (%)",
              "Don't wait for the timer if the UPS charge reaches this level.",
            )}
            {minInput(
              "min_runtime_sec",
              "Or if runtime drops to (min)",
              "Shut down early if the UPS estimates less than this much time left.",
              0,
              1440,
            )}
          </div>
          <label className="check">
            <input
              type="checkbox"
              disabled={!canEdit}
              checked={!!d.policy.cancel_if_mains_returns}
              onChange={(e) =>
                setPolicy({ cancel_if_mains_returns: e.target.checked })
              }
            />
            <span>Cancel shutdown if power returns before it starts</span>
          </label>

          <h3>When power comes back</h3>
          <div className="fields">
            <label>
              When mains power returns
              <select
                disabled={!canEdit}
                value={d.policy.recovery_mode}
                onChange={(e) => setPolicy({ recovery_mode: e.target.value })}
              >
                <option value="previous">Turn back on what was running</option>
                <option value="remain_off">Stay off (manual start)</option>
                <option value="list">Start selected systems</option>
              </select>
            </label>
            {d.policy.recovery_mode !== "remain_off" &&
              minInput(
                "recovery_stable_sec",
                "Wait for steady power (min)",
                "Makes sure mains power stays stable before starting the servers.",
                0,
                120,
              )}
            {d.policy.recovery_mode !== "remain_off" &&
              pctInput(
                "min_recharge_pct",
                "Wait for battery charge (%)",
                "Ensures enough battery is left in case power drops again.",
              )}
          </div>
          {d.policy.recovery_mode === "list" && (
            <Choices
              label="Systems to turn back on"
              items={data.systems.filter((a: any) => a.domain_id === d.id)}
              values={d.policy.recovery_list || []}
              onChange={(v) => setPolicy({ recovery_list: v })}
            />
          )}

          <div className="row">
            {canEdit && (
              <button className="primary" disabled={!dirty}>
                Save outage settings
              </button>
            )}
            {canEdit && dirty && (
              <button
                type="button"
                onClick={() => {
                  set(structuredClone(domain));
                  showSim(undefined);
                }}
              >
                Discard changes
              </button>
            )}
            <Action
              run={async () =>
                showSim(await api("power/simulate", { policy: d.policy }))
              }
            >
              <Play size={15} />
              Simulate outage
            </Action>
          </div>

          {sim && (
            <div className="notice stack" aria-label="Outage simulation">
              <strong>
                Simulation only · full charge, sustained battery, clean shutdown
                and recovery
              </strong>
              {sim.map((a, i) => (
                <div key={i}>
                  {fmtTimeline(a.seconds)} · {a.state.replaceAll("_", " ")}{" "}
                  {(a.effects || [])
                    .map((e: any) =>
                      e.kind !== "notify" ? e.kind.replaceAll("_", " ") : "",
                    )
                    .join(" ")}
                </div>
              ))}
            </div>
          )}

          <details className="advanced">
            <summary>Advanced</summary>
            <div className="stack">
              <div className="fields">
                {p("max_outage_sec", "Hard max time on battery · s (0 disables)", "number", {
                  min: 0,
                  max: 86400,
                  required: true,
                  disabled: !canEdit,
                })}
                {p("debounce_sec", "Battery debounce · s", "number", {
                  min: 0,
                  max: 600,
                  required: true,
                  disabled: !canEdit,
                })}
                {p("critical_charge_pct", "Critical charge · %", "number", {
                  min: 0,
                  max: 100,
                  required: true,
                  disabled: !canEdit,
                })}
                {p("expected_shutdown_sec", "Worst shutdown · s", "number", {
                  min: 30,
                  max: 7200,
                  required: true,
                  disabled: !canEdit,
                })}
                {p("runtime_reserve_sec", "Runtime reserve · s", "number", {
                  min: 0,
                  max: 7200,
                  required: true,
                  disabled: !canEdit,
                })}
                {p("stale_after_sec", "Stale telemetry · s", "number", {
                  min: 10,
                  max: 3600,
                  required: true,
                  disabled: !canEdit,
                })}
                {p("stagger_sec", "Boot stagger · s", "number", {
                  min: 0,
                  max: 3600,
                  required: true,
                  disabled: !canEdit,
                })}
                {p("max_parallel_boots", "Simultaneous boots", "number", {
                  min: 1,
                  max: 50,
                  required: true,
                  disabled: !canEdit,
                })}
              </div>
              {p(
                "suppress_schedules",
                "Suppress nightly schedules during power outages",
                "check",
                { disabled: !canEdit },
              )}
              {p(
                "stale_is_outage",
                "Continue countdown if UPS telemetry goes stale on battery",
                "check",
                { disabled: !canEdit },
              )}
              {p(
                "outlet_cut",
                "Cut switched outlets after shutdown and restore them first",
                "check",
                { disabled: !canEdit },
              )}
              <div className="row">
                <a href="#ups">UPS servers, outlets &amp; domain wiring</a>
              </div>
            </div>
          </details>
        </Form>
      </section>
    </>
  );
}
