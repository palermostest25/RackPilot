import { useEffect, useState } from "react";
import { Activity, BatteryCharging, Cable, Plus, PlugZap } from "lucide-react";
import { api, notify, type Props } from "./shared";
import {
  Action,
  Badge,
  Choices,
  fields,
  Form,
  list,
  options,
  Remove,
  save,
  when,
} from "./ui";

const key = (r: any) => r.source_id + "/" + r.ups;
const format = (v: any, u: string) =>
  v?.valid ? Number(v.v.toFixed(1)) + " " + u : "—";
const empty = { name: "", host: "", port: 3493, ups: [], poll_sec: 0 };
function History({ id }: { id: string }) {
  const [metric, choose] = useState("charge"),
    [hours, range] = useState(24),
    [points, show] = useState<any[]>([]),
    [error, fail] = useState("");
  useEffect(() => {
    let active = true;
    const load = () =>
      api(
        "power/history?" +
          new URLSearchParams({ source: id, metric, hours: String(hours) }),
      )
        .then((v) => {
          if (active) {
            show(v.reverse());
            fail("");
          }
        })
        .catch((e) => {
          if (active) fail(e.message);
        });
    show([]);
    load();
    const timer = setInterval(load, 60000);
    return () => {
      active = false;
      clearInterval(timer);
    };
  }, [id, metric, hours]);
  const lo = Math.min(...points.map((p) => p.min)),
    hi = Math.max(...points.map((p) => p.max)),
    end = Date.now() / 1000;
  const x = (t: number) => 600 * (1 - (end - t) / (hours * 3600)),
    y = (v: number) => (hi === lo ? 50 : 96 - (92 * (v - lo)) / (hi - lo));
  const path = points
    .map(
      (p, i) =>
        (i && p.ts - points[i - 1].ts <= (hours > 24 ? 3600 : 60) ? "L" : "M") +
        x(p.ts) +
        " " +
        y(p.avg) +
        "h0.6",
    )
    .join("");
  return (
    <div className="stack">
      <div className="between">
        <span className="row">
          <Activity size={17} />
          History
        </span>
        <div className="row">
          <select
            aria-label="History metric"
            value={metric}
            onChange={(e) => choose(e.target.value)}
          >
            {Object.entries({
              charge: "Charge · %",
              runtime: "Runtime · s",
              load: "Load · %",
              watts: "Reported · W",
              estimated_watts: "Estimated · W",
              va: "Power · VA",
              input_voltage: "Input · V",
              output_voltage: "Output · V",
              temperature: "Temperature · °C",
            }).map(([k, v]) => (
              <option key={k} value={k}>
                {v}
              </option>
            ))}
          </select>
          <select
            aria-label="History range"
            value={hours}
            onChange={(e) => range(Number(e.target.value))}
          >
            {[1, 6, 24, 168, 720].map((h) => (
              <option key={h} value={h}>
                Last {h > 24 ? h / 24 + " days" : h + " h"}
              </option>
            ))}
          </select>
        </div>
      </div>
      {error ? (
        <p role="alert">{error}</p>
      ) : !points.length ? (
        <p className="muted">
          No stored samples in this interval. History is saved in batches.
        </p>
      ) : (
        <div>
          <svg
            viewBox="0 0 600 100"
            role="img"
            aria-label={metric + " history ranging from " + lo + " to " + hi}
            width="100%"
            height="110"
            preserveAspectRatio="none"
          >
            {[4, 50, 96].map((v) => (
              <path key={v} d={"M0 " + v + "H600"} stroke="var(--line)" />
            ))}
            <path
              d={path}
              fill="none"
              stroke="var(--accent)"
              strokeWidth={2}
              strokeLinecap="round"
              vectorEffect="non-scaling-stroke"
            />
          </svg>
          <div className="between muted">
            <small>{hours} h ago</small>
            <small>
              Min {lo.toFixed(1)} · Max {hi.toFixed(1)} · gaps indicate missing
              data
            </small>
            <small>Now</small>
          </div>
        </div>
      )}
    </div>
  );
}
function Live({ r, data, refresh }: { r: any } & Props) {
  const src = data.power.sources.find((n: any) => n.id === r.source_id),
    stale = r.stale || !r.connected;
  const [confirm, setConfirm] = useState("");
  return (
    <section className="card stack">
      <div className="between">
        <div>
          <span className="eyebrow">{src?.name}</span>
          <h2>
            {r.ups} · {r.model || "UPS"}
          </h2>
        </div>
        <span
          className={
            "badge " +
            (stale || r.status?.low_battery || r.status?.fsd
              ? "bad"
              : r.status?.online && !r.status?.on_battery
                ? "good"
                : "warn")
          }
        >
          {stale ? "Stale" : r.status?.raw || "Unknown"}
        </span>
      </div>
      {stale && (
        <div className="notice bad">
          {r.error} Last good readings only · {when(r.last_good)}
        </div>
      )}
      {r.alarm && <div className="notice warn">{r.alarm}</div>}
      <div className="metrics">
        {[
          ["Charge", format(r.charge, "%")],
          [
            "Runtime",
            r.runtime?.valid
              ? Math.floor(r.runtime.v / 60) +
                "m " +
                Math.floor(r.runtime.v % 60) +
                "s"
              : "—",
          ],
          [
            r.real_power_source === "estimate_nominal_load"
              ? "Estimated power"
              : "Real power",
            format(r.real_power, "W"),
          ],
          ["Load", format(r.load, "%")],
        ].map(([title, v]) => (
          <div key={title}>
            <span className="eyebrow">{title}</span>
            <div className="stat">{v}</div>
          </div>
        ))}
      </div>
      <div className="row muted">
        {[
          ["Input", r.input_voltage, "V"],
          ["Output", r.output_voltage, "V"],
          ["Frequency", r.input_frequency, "Hz"],
          ["Apparent", r.apparent_power, "VA"],
          ["Battery", r.battery_voltage, "V"],
          ["Temperature", r.temperature, "°C"],
        ].map(([k, v, u]) => (
          <span key={k}>
            {k} {format(v, u)}
          </span>
        ))}
      </div>
      <small>
        {[
          r.manufacturer,
          [r.driver || "Driver unavailable", r.driver_version]
            .filter(Boolean)
            .join(" "),
          "Firmware " + (r.firmware || "—"),
          "Updated " + when(r.last_good),
          "Missing values shown as —",
        ]
          .filter(Boolean)
          .join(" · ")}
      </small>
      <History id={key(r)} />
      <details>
        <summary>Capabilities &amp; diagnostics</summary>
        <h3>Outlet discovery</h3>
        {r.outlets?.length ? (
          r.outlets.map((o: any) => (
            <p key={o.index}>
              Bank {o.index} {o.desc} · {o.status || "Unknown"} ·{" "}
              {o.switchable && o.has_on_cmd && o.has_off_cmd
                ? "Candidate for commissioning"
                : "Monitor only"}
            </p>
          ))
        ) : (
          <p>No independent banks reported.</p>
        )}
        <h3>Instant commands</h3>
        <p className="notice warn">
          A weak battery may drop all loads during a test. Only test in a
          maintenance window. Whole-UPS shutdown and cycling are unavailable.
        </p>
        <label>
          Confirm by typing the UPS name, a space and the exact command
          <input value={confirm} onChange={(e) => setConfirm(e.target.value)} />
        </label>
        {(r.commands || []).map((c: any) => (
          <p key={c.name}>
            <strong>{c.name}</strong> · {c.effect}{" "}
            {[
              "beeper.enable",
              "beeper.disable",
              "test.battery.start.quick",
              "test.battery.stop",
            ].includes(c.name) &&
              !data.demo &&
              src?.has_secret && (
                <Action
                  disabled={stale || confirm !== r.ups + " " + c.name}
                  run={async () => {
                    setConfirm("");
                    await api("power/command", {
                      id: src.id,
                      ups: r.ups,
                      command: c.name,
                      confirm,
                    });
                    notify("Command acknowledged. Verify the UPS response.");
                    refresh();
                  }}
                >
                  Request
                </Action>
              )}
          </p>
        ))}
        {!r.commands?.length && <p>No commands advertised.</p>}
        <h3>Variables</h3>
        <div className="scroll">
          <table>
            <thead>
              <tr>
                <th>Name</th>
                <th>Value</th>
                <th>Access reported</th>
              </tr>
            </thead>
            <tbody>
              {Object.entries(r.vars || {}).map(([k, v]) => (
                <tr key={k}>
                  <td>{k}</td>
                  <td>{String(v)}</td>
                  <td>
                    {k in (r.writable || {}) ? "Writable · view only" : "Read"}
                  </td>
                </tr>
              ))}
            </tbody>
          </table>
        </div>
      </details>
    </section>
  );
}
function Source({
  value,
  done,
  data,
}: {
  value: any;
  done: () => void;
  data: any;
}) {
  const [src, set] = useState<any>(value),
    [password, secret] = useState(""),
    [devices, found] = useState<any[]>([]),
    [bundle, paste] = useState(""),
    [preview, review] = useState<any>();
  const f = fields(src, (v) => {
    set(v);
    found([]);
  });
  const [names, setNames] = useState((value.ups || []).join(", "));
  const importBundle = () => {
    const v = JSON.parse(bundle),
      s = v?.source;
    if (
      v.schema !== 1 ||
      !s ||
      typeof s.name !== "string" ||
      typeof s.host !== "string" ||
      !Number.isInteger(s.port) ||
      !Array.isArray(s.ups) ||
      s.ups.some((u: any) => typeof u !== "string")
    )
      throw Error("Expected a sanitized schema 1 NUT source.");
    review({
      ...empty,
      name: s.name,
      host: s.host,
      port: s.port,
      ups: s.ups,
      poll_sec: Number(s.poll_sec) || 0,
      always_on_confirmed: false,
      tls: s.tls === true,
    });
  };
  return (
    <section className="card stack">
      <h2>{value.id ? "Edit NUT source" : "Connect to NUT"}</h2>
      {!value.id && (
        <details>
          <summary>Import discovery bundle</summary>
          <label>
            Sanitized JSON only
            <textarea
              rows={4}
              value={bundle}
              onChange={(e) => {
                paste(e.target.value);
                review(null);
              }}
            />
          </label>
          <Action run={async () => importBundle()}>Preview import</Action>
          {preview && (
            <div className="notice">
              <p>
                Add one read-only connection. No credentials, policies or
                outlets will be imported. Verify the source stays awake
                overnight.
              </p>
              {Object.entries(preview).map(([k, v]) => (
                <div key={k}>
                  {k} · {String(src[k] || "—")} → {String(v)}
                </div>
              ))}
              <button
                onClick={() => {
                  set(preview);
                  setNames(preview.ups.join(", "));
                  secret("");
                  found([]);
                  paste("");
                  review(null);
                }}
              >
                Use these settings
              </button>
            </div>
          )}
        </details>
      )}
      <Form
        submit={async () => {
          await api("power/source", {
            source: { ...src, ups: list(names) },
            password,
          });
          secret("");
          notify("NUT source saved");
          done();
        }}
      >
        <div className="fields">
          {f("name", "Source name", "text", { required: true })}
          {f("host", "Private host or IP", "text", { required: true })}
          {f("port", "NUT port", "number", {
            min: 1,
            max: 65535,
            required: true,
          })}
        </div>
        <div>
          <Action
            run={async () => {
              const a = await api("power/discover", { source: src });
              found(a);
              notify(a.length + " UPS devices found");
            }}
          >
            List UPS devices
          </Action>
        </div>
        {!!devices.length && (
          <Choices
            label="Select UPS devices"
            items={devices.map((d) => ({
              id: d.name,
              name: d.name + " · " + d.desc,
            }))}
            values={list(names)}
            onChange={(v) => setNames(v.join(", "))}
          />
        )}
        <label>
          UPS names, comma separated
          <input
            required
            value={names}
            onChange={(e) => setNames(e.target.value)}
          />
        </label>
        {f(
          "always_on_confirmed",
          "I verified this NUT source stays online through scheduled shutdowns",
          "check",
        )}
        {!src.always_on_confirmed && (
          <p className="notice warn">
            A sleeping NUT host cannot report power loss or recovery. Keep the
            primary online, migrate the driver during maintenance or use
            independent network management.
          </p>
        )}
        <details className="advanced">
          <summary>Advanced</summary>
          <div className="stack">
            <div className="fields">
              {f("site_id", "Site", options(data.sites))}
              {f("poll_sec", "Poll seconds · 0 uses global setting", "number", {
                min: 0,
                max: 120,
              })}
              {f("tls", "Require STARTTLS", "check")}
              {src.tls && f("pin_sha256", "Optional verified SHA-256 leaf pin")}
            </div>
            <p>
              Optional command account. Monitoring is anonymous. Use a separate
              account restricted to commissioned commands. Remote writes require
              TLS.
            </p>
            <div className="fields">
              {f("username", "Command username · clear to remove")}
              <label>
                Password {src.has_secret ? "· blank keeps saved value" : ""}
                <input
                  type="password"
                  autoComplete="new-password"
                  value={password}
                  onChange={(e) => secret(e.target.value)}
                />
              </label>
            </div>
          </div>
        </details>
        <div className="row">
          <button className="primary">Save source</button>
          <button type="button" onClick={done}>
            Cancel
          </button>
          {value.id && (
            <Action
              className="danger"
              question="Remove this NUT source and its command credential?"
              run={async () => {
                await api("power/source", { source: value, remove: true });
                done();
              }}
            >
              Remove
            </Action>
          )}
        </div>
      </Form>
    </section>
  );
}
const knobs: [string, string, number, number][] = [
  ["debounce_sec", "Battery debounce · s", 0, 600],
  ["grace_sec", "Grace after debounce · s", 0, 7200],
  ["min_charge_pct", "Minimum charge · %", 0, 100],
  ["critical_charge_pct", "Critical charge · %", 0, 100],
  ["min_runtime_sec", "Minimum runtime · s", 0, 86400],
  ["expected_shutdown_sec", "Worst shutdown · s", 30, 7200],
  ["runtime_reserve_sec", "Runtime reserve · s", 0, 7200],
  ["max_outage_sec", "Max outage · s (0 disables)", 0, 86400],
  ["stale_after_sec", "Stale after · s", 10, 3600],
  ["recovery_stable_sec", "Stable mains · s", 0, 7200],
  ["min_recharge_pct", "Recharge target · %", 0, 100],
  ["stagger_sec", "Boot stagger · s", 0, 3600],
  ["max_parallel_boots", "Simultaneous boots", 1, 50],
];
function Domain({
  value,
  done,
  data,
}: {
  value: any;
  done: () => void;
  data: any;
}) {
  const [d, set] = useState(value),
    [sim, show] = useState<any[]>();
  const f = fields(d, (v) => {
      set(v);
      show(undefined);
    }),
    p = fields(d.policy, (v) => {
      set({ ...d, policy: v });
      show(undefined);
    });
  const systems = data.systems.filter((a: any) => a.domain_id === d.id);
  return (
    <section className="card stack">
      <h2>Power domain</h2>
      <Form
        submit={async () => {
          if (
            d.outage_armed &&
            (!sim ||
              d.always_on ||
              d.policy_owner === "native" ||
              !d.ups?.length ||
              !systems.length ||
              d.ups.some(
                (u: any) =>
                  !data.power.sources.find((n: any) => n.id === u.source_id)
                    ?.always_on_confirmed,
              ))
          )
            throw Error(
              "Simulate this policy, map systems and confirm always-on telemetry before arming a controllable domain.",
            );
          await save("domain", d);
          done();
        }}
      >
        <div className="fields">
          {f("name", "Domain name", "text", { required: true })}
          {p("recovery_mode", "Recovery", [
            { id: "previous", name: "Previously running" },
            { id: "list", name: "Explicit list" },
            { id: "remain_off", name: "Remain off" },
          ])}
        </div>
        <Choices
          label="UPS feeds · any outage triggers, all must recover"
          items={data.power.ups.map((r: any) => ({
            id: key(r),
            name:
              data.power.sources.find((n: any) => n.id === r.source_id)?.name +
              " / " +
              r.ups,
          }))}
          values={(d.ups || []).map(key)}
          onChange={(v) => {
            set({
              ...d,
              ups: v.map((i) => ({
                source_id: i.split("/")[0],
                ups: i.split("/")[1],
              })),
            });
            show(undefined);
          }}
        />
        <p>
          Mapped systems ·{" "}
          {systems.map((a: any) => a.name).join(", ") || "None yet"}. Assign in{" "}
          <a href="#systems">Systems</a> after saving.
        </p>
        {d.policy.recovery_mode === "list" && (
          <Choices
            label="Start these systems"
            items={systems}
            values={d.policy.recovery_list}
            onChange={(v) => {
              set({ ...d, policy: { ...d.policy, recovery_list: v } });
              show(undefined);
            }}
          />
        )}
        <p>
          Shutdown window ·{" "}
          {Math.max(
            d.policy.min_runtime_sec,
            d.policy.expected_shutdown_sec + d.policy.runtime_reserve_sec,
          )}{" "}
          seconds of remaining runtime. Low battery or FSD expedites graceful
          shutdown.
        </p>
        {f("outage_armed", "Arm outage actions for this domain", "check")}
        <details className="advanced">
          <summary>Advanced</summary>
          <div className="stack">
            <div className="fields">
              {f("site_id", "Site", options(data.sites))}
              {f("policy_owner", "Outage responsibility", [
                { id: "coexist", name: "Coexist with native NUT" },
                { id: "native", name: "Native NUT only" },
                { id: "rackpilot", name: "Controller orchestrates" },
              ])}
              {f("always_on", "Always on · protect from shutdown", "check")}
            </div>
            <div className="notice warn">
              Existing upsmon rules remain independent. Verify native policy
              locally. A powered-down telemetry source cannot restart itself.
              Allow for the slowest guest and battery aging. Native shutdown or
              battery exhaustion can still remove power.
            </div>
            <div className="fields">
              {knobs.map(([k, l, min, max]) =>
                p(k, l, "number", { min, max, required: true }),
              )}
            </div>
            {p(
              "outlet_cut",
              "After the outage shutdown, cut this domain's cut-enabled outlets and switch them back on first when mains returns",
              "check",
            )}
            {p(
              "suppress_schedules",
              "Suppress schedules during outages and stale data",
              "check",
            )}
            {p(
              "cancel_if_mains_returns",
              "Cancel before the first request if mains returns",
              "check",
            )}
            {p(
              "stale_is_outage",
              "Continue countdown after telemetry loss on sustained battery",
              "check",
            )}
            {p(
              "shed_low_priority",
              "Shed lower priorities after debounce",
              "check",
            )}
            {d.policy.shed_low_priority &&
              p("shed_priority_below", "Shed priorities below", "number", {
                min: 1,
                required: true,
              })}
          </div>
        </details>
        <div>
          <Action
            run={async () =>
              show(await api("power/simulate", { policy: d.policy }))
            }
          >
            Simulate outage
          </Action>
        </div>
        {sim && (
          <div className="notice">
            <strong>
              Simulation only · full charge, sustained battery, successful
              shutdown and restoration
            </strong>
            {sim.map((a, i) => (
              <div key={i}>
                +{a.seconds}s · {a.state.replaceAll("_", " ")}{" "}
                {(a.effects || [])
                  .map((e: any) =>
                    e.kind !== "notify" ? e.kind.replaceAll("_", " ") : "",
                  )
                  .join(" ")}
              </div>
            ))}
          </div>
        )}
        <div className="row">
          <button className="primary">Save domain</button>
          <button type="button" onClick={done}>
            Cancel
          </button>
          <Remove kind="domain" value={d} done={done} />
        </div>
      </Form>
    </section>
  );
}
export function Outlet({
  value,
  done,
  data,
}: {
  value: any;
  done: () => void;
  data: any;
}) {
  const [o, set] = useState({
    unverified_grace_min: 0,
    standby_max_w: 0,
    ...value,
  });
  const [cred, setCred] = useState({ username: "", password: "" });
  const f = fields(o, set);
  const plug = o.source === "tapo" || o.source === "shelly";
  const banks = data.power.ups.flatMap((r: any) =>
    (r.outlets || []).map((b: any) => ({
      ...b,
      id: key(r) + "/" + b.index,
      name:
        data.power.sources.find((n: any) => n.id === r.source_id)?.name +
        " / " +
        r.ups +
        " · " +
        b.index +
        " " +
        b.desc +
        " · " +
        (b.status || "unknown"),
      live: r.connected && !r.stale,
    })),
  );
  const selected = plug
      ? "plug:" + o.source
      : o.source === "nut"
        ? o.nut_source_id + "/" + o.ups + "/" + o.index
        : "",
    b = banks.find((x: any) => x.id === selected);
  const reading = data.power.plugs?.[o.id];
  const saved = data.outlets.find((x: any) => x.id === o.id);
  const bound =
    plug &&
    !!saved?.device_id &&
    saved.source === o.source &&
    saved.host === o.host &&
    (saved.index || "") === (o.index || "");
  const verified = plug
    ? bound && !!reading && !reading.error
    : b?.live &&
      b.switchable &&
      b.has_on_cmd &&
      b.has_off_cmd &&
      ["on", "off"].includes(b.status?.toLowerCase());
  const systems = data.systems.filter((a: any) => a.outlet_ids?.includes(o.id));
  const types = data.power.plug_types || [];
  const issue = !verified
    ? "Connect this plug or switchable bank and wait for a live reading."
    : !systems.length
      ? "Choose the hosts connected to this plug in Simple view or Systems."
      : systems.some((a: any) => a.control_plane || a.always_on)
        ? "Move protected devices off this plug before enabling switching."
        : systems.some((a: any) => a.domain_id !== o.domain_id)
          ? "Assign the plug and its hosts to the same UPS."
          : !o.commissioned
            ? "Confirm you tested the wiring and switch first."
            : "";
  return (
    <section className="card stack">
      <h2>Map outlet, bank or smart plug</h2>
      <Form
        submit={async () => {
          if (o.cut_enabled && (issue || o.always_on))
            throw Error(issue || "Disable always on first.");
          const out = await save("outlet", {
            ...o,
            reported_switchable: !!verified || !!o.reported_switchable,
          });
          if (plug && (cred.password || cred.username || !bound)) {
            const r = await api("power/plug", {
              plug: {
                id: out?.id || o.id,
                source: o.source,
                host: o.host,
                index: o.index || "",
                username: cred.username,
                password: cred.password,
              },
            });
            notify(
              "Connected " +
                (r.reading?.model || "plug") +
                " · " +
                (r.reading?.on ? "on" : "off"),
            );
          }
          done();
        }}
      >
        <div className="fields">
          {f("name", "Outlet name", "text", { required: true })}
          {f("domain_id", "Power domain", options(data.domains), {
            required: true,
          })}
          <label>
            Physical feed
            <select
              value={selected}
              onChange={(e) => {
                const v = e.target.value;
                if (v.startsWith("plug:"))
                  set({
                    ...o,
                    source: v.slice(5),
                    nut_source_id: "",
                    ups: "",
                    index: v === "plug:shelly" ? "0" : "",
                    commissioned: false,
                    cut_enabled: false,
                    unverified_grace_min: o.unverified_grace_min || 10,
                  });
                else {
                  const [nut_source_id, ups, index] = v.split("/");
                  set({
                    ...o,
                    nut_source_id,
                    ups,
                    index,
                    host: "",
                    source: index ? "nut" : "manual",
                    commissioned: false,
                    cut_enabled: false,
                  });
                }
              }}
            >
              <option value="">Manual · monitor only</option>
              {banks.map((a: any) => (
                <option value={a.id} key={a.id}>
                  {a.name}
                </option>
              ))}
              {types.map((t: any) => (
                <option value={"plug:" + t.source} key={t.source}>
                  Smart plug · {t.label}
                </option>
              ))}
            </select>
          </label>
          {plug &&
            f("host", "Plug IP address", "text", {
              required: true,
              placeholder: "192.0.2.50",
            })}
          {o.source === "shelly" &&
            f("index", "Switch channel", "number", { min: 0, max: 15 })}
          {o.source === "tapo" && (
            <label>
              Tapo account email
              <input
                type="email"
                autoComplete="off"
                value={cred.username}
                placeholder={bound ? "Saved · leave blank to keep" : ""}
                onChange={(e) => setCred({ ...cred, username: e.target.value })}
              />
            </label>
          )}
          {plug && (
            <label>
              {o.source === "tapo"
                ? "Tapo account password"
                : "Device password (if set)"}
              <input
                type="password"
                autoComplete="new-password"
                value={cred.password}
                placeholder={bound ? "Saved · leave blank to keep" : ""}
                onChange={(e) => setCred({ ...cred, password: e.target.value })}
              />
            </label>
          )}
        </div>
        {plug && (
          <p className={"notice " + (verified ? "good" : "warn")}>
            {bound
              ? `Bound to ${saved.model || "plug"} ${String(saved.device_id).slice(0, 8)}… · ` +
                (reading
                  ? reading.error
                    ? "unreachable: " + reading.error
                    : (reading.on ? "on" : "off") +
                      (reading.metered
                        ? ` · ${reading.power_w.toFixed(1)} W · today ${(reading.today_wh / 1000).toFixed(2)} kWh`
                        : "")
                  : "waiting for first reading")
              : "Save to connect. RackPilot reads the plug, binds this outlet to its device ID and refuses a different plug at the same address."}
          </p>
        )}
        <p>
          Connected hosts ·{" "}
          {systems.map((a: any) => a.name).join(", ") || "None"}.{" "}
          {plug && <a href="#simple">Set up in Simple view → </a>} Map every
          load on this feed (and every power supply of dual-PSU servers) in{" "}
          <a href="#systems">Systems</a>.
        </p>
        <p className="notice warn">
          {verified
            ? plug
              ? "Cutting switches off every load on this plug at once. Set servers' BIOS to power on after AC loss so restoring the plug boots them."
              : "Candidate commands · outlet." +
                o.index +
                ".load.off / outlet." +
                o.index +
                ".load.on. Immediate loss of power for every load. Automatic return is hardware dependent."
            : "No live switchable feed with status feedback yet. Monitor only."}{" "}
          Never put the controller, the network switch, the NUT host or the UPS
          itself on a switched feed.
        </p>
        {plug && (
          <div className="fields">
            {f(
              "unverified_grace_min",
              "Cut this many minutes after a load without BMC/hypervisor evidence stops answering (0 = never)",
              "number",
              { min: 0, max: 120 },
            )}
          </div>
        )}
        <label>
          Switching mode
          <select
            value={o.always_on ? "always" : "managed"}
            onChange={(e) =>
              set({
                ...o,
                always_on: e.target.value === "always",
                cut_enabled: false,
              })
            }
          >
            <option value="always">Always on · never switch</option>
            <option value="managed">Allow switching after safety checks</option>
          </select>
        </label>
        {!o.always_on && (
          <>
            {f(
              "commissioned",
              plug
                ? "I checked which loads are plugged in and that switching the plug works"
                : "I verified the unloaded bank, every cable, and on/off feedback",
              "check",
              { disabled: !verified && !o.commissioned },
            )}
            {f(
              "cut_enabled",
              "Allow scheduled and outage cuts after the loads are off",
              "check",
              { disabled: !!issue && !o.cut_enabled },
            )}
            {issue && <div className="notice warn">{issue}</div>}
          </>
        )}
        <details className="advanced">
          <summary>Advanced</summary>
          <div className="fields">
            {plug &&
              f(
                "standby_max_w",
                "Also require the plug to draw at most this many watts (0 = off)",
                "number",
                { min: 0, max: 5000, step: 0.5 },
              )}
            {f("notes", "Wiring and AC return notes")}
          </div>
        </details>
        <div className="row">
          <button className="primary">
            {plug && !bound ? "Save and connect" : "Save outlet"}
          </button>
          <button type="button" onClick={done}>
            Cancel
          </button>
          <Remove kind="outlet" value={o} done={done} />
        </div>
      </Form>
    </section>
  );
}
function Managed({ data, done }: { data: any; done: () => void }) {
  const [m, set] = useState<any>({
      device: { name: "rack", driver: "usbhid-ups", port: "auto" },
      lan: "",
      poll: 5,
      alert: 5,
      dead: 15,
      sync: 15,
      final: 5,
    }),
    [result, show] = useState<any>(),
    [confirm, type] = useState("");
  const change = (v: any) => {
      set(v);
      show(null);
      type("");
    },
    f = fields(m, change),
    d = fields(m.device, (v) => change({ ...m, device: v }));
  return (
    <section className="card stack">
      <h2>Local NUT primary</h2>
      <p>
        Use a dedicated Linux host with NUT 2.8, systemd and one unclaimed UPS.
        For an existing primary, keep external management and connect read-only.
        Confirm the driver against the{" "}
        <a
          href="https://networkupstools.org/stable-hcl.html"
          target="_blank"
          rel="noreferrer"
        >
          NUT hardware list
        </a>
        .
      </p>
      <div className="notice warn">
        This configures native emergency shutdown of this host, independent of
        the automation master switch. Check local access, backups, device
        permissions and hardware ownership first. Start the helper on the
        controller for the maintenance window only.
        <pre>sudo /opt/rackpilot/current/rackpilot-nut-helper</pre>
      </div>
      <Form
        submit={async () => show(await api("power/managed", { managed: m }))}
      >
        <div className="fields">
          {d("name", "UPS name", "text", { required: true })}
          {d(
            "driver",
            "Driver",
            Object.keys(data.power.drivers).filter((i) => i !== "dummy-ups"),
          )}
          {d("port", "Port · auto, serial tty path or private SNMP IP")}
          {d("vendorid", "USB vendor ID · 4 hex")}
          {d("productid", "USB product ID · 4 hex")}
          {d("ondelay", "Driver ondelay · verify model units", "number", {
            min: 0,
            max: 9999,
          })}
          {d("offdelay", "Driver offdelay · verify model units", "number", {
            min: 0,
            max: 9999,
          })}
          {f("lan", "Optional private LISTEN IP · restrict firewall")}
          {["poll", "alert", "dead", "sync", "final"].map((k, i) =>
            f(
              k,
              ["Poll", "Alert poll", "Dead time", "Host sync", "Final delay"][
                i
              ] + " · s",
              "number",
              { min: 0, max: 3600, required: true },
            ),
          )}
        </div>
        <p>
          {data.power.drivers[m.device.driver]} · Confirm shutdown delays with
          the vendor. The helper generates a private primary monitor credential.
          Use a separate externally provisioned account for command access.
        </p>
        <div className="row">
          <button className="primary">Preview configuration</button>
          <button type="button" onClick={done}>
            Close
          </button>
        </div>
      </Form>
      {result && (
        <>
          <div className={"notice " + (result.error ? "bad" : "")}>
            {result.error || result.message}
          </div>
          {Object.entries(result.files || {}).map(([k, v]) => (
            <details key={k}>
              <summary>
                {k} ·{" "}
                {result.previous?.[k] === v
                  ? "unchanged"
                  : result.previous
                    ? "changed"
                    : "proposed"}
              </summary>
              {result.previous && (
                <>
                  <strong>Before</strong>
                  <pre>{result.previous[k]}</pre>
                </>
              )}
              <strong>After</strong>
              <pre>{String(v)}</pre>
            </details>
          ))}
          {result.available && (
            <>
              <label>
                Type APPLY {m.device.name} to replace managed files and restart
                NUT
                <input value={confirm} onChange={(e) => type(e.target.value)} />
              </label>
              <Action
                className="danger"
                disabled={confirm !== "APPLY " + m.device.name}
                run={async () => {
                  type("");
                  show(
                    await api("power/managed", {
                      managed: { ...m, revision: result.revision, confirm },
                    }),
                  );
                }}
              >
                Apply and verify
              </Action>
            </>
          )}
        </>
      )}
    </section>
  );
}
export default function Power({ data, refresh }: Props) {
  const [edit, open] = useState<any>(),
    done = () => {
      open(null);
      refresh();
    },
    power = data.power;
  if (!power) return <p>Waiting for power telemetry…</p>;
  const props = { data, done, value: edit?.value };
  if (edit)
    return (
      <div className="stack">
        {edit.type === "source" ? (
          <Source {...props} />
        ) : edit.type === "domain" ? (
          <Domain {...props} />
        ) : edit.type === "outlet" ? (
          <Outlet {...props} />
        ) : (
          <Managed {...props} />
        )}
      </div>
    );
  return (
    <div className="stack">
      <div className="between">
        <span className="row">
          <BatteryCharging size={19} />
          {power.ups.length} UPS · {data.domains.length} domains
        </span>
        <div className="row">
          <button onClick={() => open({ type: "managed" })}>
            Local driver setup
          </button>
          <button
            className="primary"
            onClick={() => open({ type: "source", value: empty })}
          >
            <Plus size={16} />
            Connect NUT
          </button>
        </div>
      </div>
      {!power.ups.length && (
        <section className="card">
          <h2>Monitor your first UPS</h2>
          <p>
            Connect an existing NUT server or import a sanitized discovery
            bundle. Read-only telemetry does not require command credentials.
          </p>
        </section>
      )}
      {power.ups.map((r: any) => (
        <Live key={key(r)} r={r} data={data} refresh={refresh} />
      ))}
      <div className="grid">
        <section className="card stack">
          <h2 className="row">
            <Cable size={18} />
            NUT sources
          </h2>
          {power.sources.map((n: any) => (
            <div className="between" key={n.id}>
              <div>
                <strong>{n.name}</strong>
                <p className="muted">
                  {n.host}:{n.port} · {n.tls ? "STARTTLS" : "Private network"} ·{" "}
                  {n.has_secret ? "Command account" : "Read only"}
                </p>
                {!n.always_on_confirmed && (
                  <span className="badge warn">
                    Overnight availability unverified
                  </span>
                )}
              </div>
              <button onClick={() => open({ type: "source", value: n })}>
                Edit source
              </button>
            </div>
          ))}
        </section>
        <section className="card stack">
          <div className="between">
            <h2>Power domains</h2>
            <button
              onClick={() =>
                open({
                  type: "domain",
                  value: {
                    name: "",
                    ups: [],
                    policy_owner: "coexist",
                    policy: power.defaults,
                  },
                })
              }
            >
              Add domain
            </button>
          </div>
          {data.domains.map((d: any) => (
            <div className="between" key={d.id}>
              <div>
                <strong>{d.name}</strong>{" "}
                <Badge value={power.states[d.id]?.state?.toLowerCase()} />
                <p className="muted">
                  {d.always_on
                    ? "Always on"
                    : d.outage_armed && data.settings["automation.armed"]
                      ? "Armed"
                      : "Monitor only"}{" "}
                  · {d.policy_owner} · {d.ups?.length || 0} feeds
                </p>
                <small>{power.states[d.id]?.last_reason}</small>
              </div>
              <button onClick={() => open({ type: "domain", value: d })}>
                Edit policy
              </button>
            </div>
          ))}
        </section>
      </div>
      <section className="card stack">
        <div className="between">
          <h2 className="row">
            <PlugZap size={18} />
            Outlets &amp; feeds
          </h2>
          <button
            onClick={() =>
              open({
                type: "outlet",
                value: { name: "", source: "manual", always_on: true },
              })
            }
          >
            Add outlet
          </button>
        </div>
        {data.outlets.map((o: any) => (
          <div key={o.id} className="between">
            <div>
              <strong>{o.name}</strong> ·{" "}
              {o.source === "nut"
                ? o.ups + " / " + o.index
                : o.source === "tapo" || o.source === "shelly"
                  ? (o.model || o.source) +
                    " · " +
                    (data.power.plugs?.[o.id]
                      ? data.power.plugs[o.id].error
                        ? "unreachable"
                        : (data.power.plugs[o.id].on ? "on" : "off") +
                          (data.power.plugs[o.id].metered
                            ? " · " +
                              data.power.plugs[o.id].power_w.toFixed(0) +
                              " W"
                            : "")
                      : o.device_id
                        ? "waiting"
                        : "not connected")
                  : "Manual"}{" "}
              ·{" "}
              {o.always_on
                ? "Always on"
                : o.cut_enabled
                  ? "Cut permitted"
                  : "Monitor only"}
              <p>
                {data.systems
                  .filter((a: any) => a.outlet_ids?.includes(o.id))
                  .map((a: any) => a.name)
                  .join(", ") || "No mapped loads"}
              </p>
            </div>
            <button onClick={() => open({ type: "outlet", value: o })}>
              Edit outlet
            </button>
          </div>
        ))}
        <p className="muted">
          Configure the physical feed first, then assign systems and redundant
          supplies. A graceful shutdown does not remove AC power. Verify BMC or
          Wake-on-LAN, BIOS return settings and startup stagger separately.
        </p>
      </section>
      <section className="card">
        <h2>Recent UPS events</h2>
        {data.events
          .filter((a: any) => a.category.startsWith("ups."))
          .slice(0, 8)
          .map((a: any) => (
            <p key={a.seq}>
              <small>{when(a.ts)} · </small>
              {a.message}
            </p>
          ))}
        <a href="#activity">View activity</a>
      </section>
    </div>
  );
}
