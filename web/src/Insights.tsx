import { remainingDelay } from "./routine";
import { useEffect, useState } from "react";
import { admin, api, notify, operator, type Props } from "./shared";
import { Action, Badge, Form, fields, options, when } from "./ui";
import { Plan } from "./Activity";

const num = (n: number) =>
  n.toLocaleString("en-AU", {
    minimumFractionDigits: 2,
    maximumFractionDigits: 2,
  });
const numberOpts = { min: 0, step: "any", required: true };
const allDays = ["Sun", "Mon", "Tue", "Wed", "Thu", "Fri", "Sat"];
function PriceEditor({ data, refresh }: Props) {
  const blank = {
    name: "",
    currency: data.settings["general.currency"],
    flat_per_kwh: 0.3326,
    fixed_daily: 0,
    tou: [],
  };
  const [t, set] = useState<any>(blank),
    [makeDefault, choose] = useState(!data.settings["energy.default_tariff"]);
  const f = fields(t, set);
  const periods: any[] = t.tou || [];
  const change = (tou: any[]) => set({ ...t, tou });
  return (
    <details className="card">
      <summary>Tariffs & time of use</summary>
      <Form
        submit={async () => {
          const { id } = await api("insights/tariff", t);
          set({ ...t, id });
          refresh();
          if (makeDefault) {
            await api("settings", { values: { "energy.default_tariff": id } });
            refresh();
          }
          notify("Tariff saved");
        }}
      >
        <label>
          Choose tariff
          <select
            value={t.id || ""}
            onChange={(e) => {
              set(
                data.insights.tariffs?.find(
                  (v: any) => v.id === e.target.value,
                ) || blank,
              );
              choose(false);
            }}
          >
            <option value="">New tariff</option>
            {data.insights.tariffs?.map((v: any) => (
              <option key={v.id} value={v.id}>
                {v.name}
              </option>
            ))}
          </select>
        </label>
        <div className="fields">
          {f("name", "Tariff name", "text", { required: true })}
          {f("currency", "Currency", "text", {
            required: true,
            pattern: "[A-Z]{3}",
          })}
          {f("flat_per_kwh", t.currency + " per kWh", "number", numberOpts)}
          {f("fixed_daily", "Daily supply charge", "number", numberOpts)}
          {f("free", "Power included at this site", "check")}
          {f("tax_inclusive", "Rates include tax", "check")}
          {f("notes", "Billing notes")}
        </div>
        <small>
          The first matching window wins. Overnight rates use the day the window
          begins. Tax is recorded as entered.
        </small>
        {periods.map((p: any, i: number) => {
          const edit = (next: any) =>
              change(periods.map((v, k) => (k === i ? next : v))),
            g = fields(p, edit);
          return (
            <fieldset key={i} className="stack">
              <legend>Window {i + 1}</legend>
              <div className="fields">
                {g("name", "Label")}
                {g("from", "From", "time", { required: true })}
                {g("to", "Until", "time", { required: true })}
                {g("rate", t.currency + " per kWh", "number", numberOpts)}
              </div>
              <div className="row">
                {allDays.map((day, j) => (
                  <label className="check" key={day}>
                    <input
                      type="checkbox"
                      checked={p.days[j]}
                      onChange={() =>
                        edit({
                          ...p,
                          days: p.days.map((on: boolean, k: number) =>
                            j === k ? !on : on,
                          ),
                        })
                      }
                    />
                    {day}
                  </label>
                ))}
                <button
                  type="button"
                  onClick={() => change(periods.filter((_, k) => k !== i))}
                >
                  Remove window
                </button>
              </div>
            </fieldset>
          );
        })}
        <div className="row">
          <button
            type="button"
            onClick={() =>
              change([
                ...periods,
                {
                  name: "",
                  days: allDays.map(() => true),
                  from: "16:00",
                  to: "21:00",
                  rate: t.flat_per_kwh,
                },
              ])
            }
          >
            Add rate window
          </button>
          <label className="check">
            <input
              type="checkbox"
              checked={makeDefault}
              onChange={(e) => choose(e.target.checked)}
            />
            Make default for sites without a tariff
          </label>
          <button className="primary">Save tariff</button>
        </div>
        <small>
          Assign individual tariffs in the site editor. Future samples use the
          new price.
        </small>
      </Form>
    </details>
  );
}

function Overhead({ data, refresh }: Props) {
  const [p, set] = useState<any>(data.insights.profile || {}),
    [watts, update] = useState(data.settings["general.controller_watts"]);
  const sites = [{ id: "", name: "Unassigned" }, ...data.sites];
  return (
    <details className="card">
      <summary>Controller draw & UPS overhead</summary>
      <Form
        submit={async () => {
          await api("insights/profile", p);
          await api("settings", {
            values: { "general.controller_watts": watts },
          });
          refresh();
          notify("Power assumptions saved");
        }}
      >
        <p>
          Enter extra draw only. Leave this at zero if the same equipment is
          already counted in Systems.
        </p>
        <div className="fields">
          {fields(p, set)("controller_site", "Controller site", sites)}
          <label>
            Incremental controller W
            <input
              type="number"
              {...numberOpts}
              max={500}
              value={watts}
              onChange={(e) => update(+e.target.value)}
            />
          </label>
          {sites.map((site) => (
            <label key={site.id}>
              {site.name} · UPS overhead W
              <input
                type="number"
                {...numberOpts}
                max={20000}
                value={p.overhead?.[site.id] ?? 0}
                onChange={(e) =>
                  set({
                    ...p,
                    overhead: { ...p.overhead, [site.id]: +e.target.value },
                  })
                }
              />
            </label>
          ))}
        </div>
        <button>Save assumptions</button>
      </Form>
    </details>
  );
}

function History({ report: r }: { report: any }) {
  const history: any[] = r.history || [],
    meters: any[] = r.meters || [];
  const sum = (k: string) => num(history.reduce((n, d) => n + d[k], 0));
  const days = new Map<string, number>();
  for (const row of history)
    days.set(row.day, (days.get(row.day) || 0) + row.kwh);
  const points: number[] = Array.from(
    { length: r.days },
    (_, i) =>
      days.get(
        new Date(Date.parse(r.start) + 86400000 * i).toISOString().slice(0, 10),
      ) ?? -1,
  );
  const height = Math.max(...points, 0.01);
  return (
    <section className="card stack">
      <div>
        <h2>Observed power states</h2>
        <p className="muted">
          Estimated from fresh state samples and system watts at the price in
          effect when collected. Unknown states and offline intervals leave
          gaps.
        </p>
      </div>
      {history.length ? (
        <>
          <div className="row">
            <strong>{sum("kwh")} kWh</strong> · {sum("cost")}{" "}
            {r.tariff.currency} · estimated savings {sum("saved_cost")}{" "}
            {r.tariff.currency} over {sum("hours")} device-hours
          </div>
          <svg
            role="img"
            aria-label="Daily estimated consumption in kWh. Red marks indicate missing days."
            width="100%"
            height="88"
            viewBox={"0 0 " + points.length + " 100"}
            preserveAspectRatio="none"
          >
            {points.map((v, i) => (
              <rect
                key={i}
                x={i}
                y={v < 0 ? 96 : 99 - (98 * v) / height}
                width={0.9}
                height={v < 0 ? 4 : 1 + (98 * v) / height}
                fill={v < 0 ? "var(--bad)" : "var(--accent)"}
              />
            ))}
          </svg>
          <details>
            <summary>Daily coverage by device</summary>
            <div className="scroll">
              <table>
                <thead>
                  <tr>
                    <th>Day</th>
                    <th>Device</th>
                    <th>Hours</th>
                    <th>kWh</th>
                    <th>Cost</th>
                    <th>Saved</th>
                  </tr>
                </thead>
                <tbody>
                  {history.map((v, i) => (
                    <tr key={i}>
                      <td>{v.day}</td>
                      <td>
                        {r.devices?.find((d: any) => d.id === v.id)?.name ||
                          v.id}
                      </td>
                      <td>{num(v.hours)}</td>
                      <td>{num(v.kwh)}</td>
                      <td>{num(v.cost)}</td>
                      <td>{num(v.saved_cost)}</td>
                    </tr>
                  ))}
                </tbody>
              </table>
            </div>
          </details>
        </>
      ) : (
        <p>No priced state samples for this selection yet.</p>
      )}
      <details>
        <summary>Independent UPS meters · {meters.length} daily rows</summary>
        <p>
          Each sampled hourly mean represents one hour. Partial hours are
          approximate. Totals stay separate from device estimates and other
          meters.
        </p>
        <div className="scroll">
          <table>
            <thead>
              <tr>
                <th>Day</th>
                <th>Meter</th>
                <th>Source</th>
                <th>Hours</th>
                <th>Samples</th>
                <th>Approx. kWh</th>
              </tr>
            </thead>
            <tbody>
              {meters.map((v, i) => (
                <tr key={i}>
                  <td>{v.day}</td>
                  <td>{v.id}</td>
                  <td>
                    {v.source === "watts"
                      ? "UPS real W"
                      : "Load-derived estimate"}
                  </td>
                  <td>{v.hours}</td>
                  <td>{v.samples}</td>
                  <td>{num(v.kwh)}</td>
                </tr>
              ))}
            </tbody>
          </table>
        </div>
      </details>
    </section>
  );
}

function Energy(p: Props) {
  const { data } = p;
  const [q, set] = useState<any>({
    site: data.sites[0]?.id || "",
    span: "month",
    days: 30,
    scenario: "",
    group: "",
    date: "",
  });
  const [r, show] = useState<any>(),
    [error, fail] = useState(""),
    [revision, reload] = useState(0);
  const f = fields(q, set);
  const version = JSON.stringify([
    data.insights,
    data.settings["energy.default_tariff"],
    data.settings["general.controller_watts"],
    data.settings["energy.month_mode"],
    data.sites,
    data.schedules,
  ]);
  useEffect(() => {
    let active = true;
    show(null);
    fail("");
    const timer = setTimeout(
      () =>
        api(
          "insights/report?" +
            new URLSearchParams({
              ...q,
              span: q.span === "custom" ? q.days : q.span,
            }),
        )
          .then((v) => {
            if (active) show(v);
          })
          .catch((e) => {
            if (active) fail(e.message);
          }),
      150,
    );
    return () => {
      active = false;
      clearTimeout(timer);
    };
  }, [q, version, revision]);
  const cost = (v: number) => num(v) + " " + r.tariff.currency;
  return (
    <div className="stack">
      <section className="card stack">
        <div className="between">
          <h2>Schedule forecast</h2>
          <button className="small" onClick={() => reload(revision + 1)}>
            Refresh report
          </button>
        </div>
        <div className="fields">
          {f("site", "Site", [{ id: "", name: "Unassigned" }, ...data.sites])}
          {f("group", "Group", [
            { id: "", name: "All systems" },
            ...data.groups,
          ])}
          {f("span", "Period", [
            { id: "day", name: "Day" },
            {
              id: "month",
              name:
                data.settings["energy.month_mode"] === "30d"
                  ? "30 days"
                  : "Calendar month",
            },
            { id: "year", name: "Calendar year" },
            { id: "custom", name: "Billing period" },
          ])}
          {q.span === "custom" &&
            f("days", "Days", "number", { min: 1, max: 366 })}
          {f("date", "Reference date · blank for today", "date")}
          {f("scenario", "Compare against always on", [
            { id: "", name: "All enabled schedules" },
            ...data.schedules.filter((v: any) => v.enabled),
          ])}
        </div>
        <small>
          Includes enabled dry runs as projections. Standby periods overlap only
          once. Guests are counted through their host. Edit watts in{" "}
          <a href="#systems">Systems</a>.
        </small>
      </section>
      {error && <div className="notice bad">{error}</div>}
      {r && (
        <>
          {!r.tariff.id && (
            <div className="notice warn">
              Using a suggested rate of {r.tariff.flat_per_kwh}{" "}
              {r.tariff.currency}/kWh. Confirm your tariff below.
            </div>
          )}
          <div className="metrics">
            {[
              ["Always on", num(r.baseline) + " kWh"],
              ["Scheduled", num(r.scheduled) + " kWh"],
              ["Energy saved", num(r.saved) + " kWh"],
              ["Estimated savings", cost(r.saved_cost)],
            ].map(([title, value]) => (
              <div className="card" key={title}>
                <div className="eyebrow">{title}</div>
                <div className="stat">{value}</div>
              </div>
            ))}
          </div>
          <section className="card stack">
            <div className="between">
              <h2>
                {r.days} days · {r.tariff.name}
              </h2>
              <span className="badge">
                {r.percent == null
                  ? "No baseline"
                  : num(r.percent) + "% energy saved"}
              </span>
            </div>
            <small>
              {r.start} to {r.end} exclusive · {r.zone} ·{" "}
              {r.tariff.tax_inclusive ? "Tax included" : "Tax not included"} ·{" "}
              {r.tariff.free
                ? "Power included"
                : r.tariff.flat_per_kwh + " " + r.tariff.currency + "/kWh base"}
            </small>
            <div className="scroll">
              <table>
                <thead>
                  <tr>
                    <th>System / source</th>
                    <th>On / standby W</th>
                    <th>Off hours</th>
                    <th>Scheduled kWh</th>
                    <th>Cost</th>
                    <th>Saved</th>
                  </tr>
                </thead>
                <tbody>
                  {r.devices?.map((v: any) => (
                    <tr key={v.id || v.name}>
                      <td>
                        <strong>{v.name}</strong>
                        <br />
                        <small>
                          {v.source} · {when(v.updated)}
                        </small>
                      </td>
                      <td>
                        {v.watts} / {v.standby}
                      </td>
                      <td>{num(v.off)}</td>
                      <td>{num(v.scheduled)}</td>
                      <td>{num(v.cost)}</td>
                      <td>{num(v.saved_cost)}</td>
                    </tr>
                  ))}
                </tbody>
              </table>
            </div>
            {!r.devices?.length && (
              <p>
                Add a physical system with on and standby watts to calculate
                consumption.
              </p>
            )}
            <div className="between">
              <strong>Usage {cost(r.cost)}</strong>
              {!q.group && (
                <span>
                  Fixed supply {cost(r.fixed)} · unchanged by shutdown
                </span>
              )}
            </div>
            {r.missing?.map((m: string, i: number) => (
              <div key={i} className="notice warn">
                {m}
              </div>
            ))}
          </section>
          <History report={r} />
        </>
      )}
      {admin(data) && (
        <>
          <PriceEditor {...p} />
          <Overhead {...p} />
        </>
      )}
    </div>
  );
}

function MobileActions({ data, refresh }: Props) {
  const pending = data.jobs.filter(
    (j: any) =>
      j.priority < 100 &&
      j.kind === "shutdown" &&
      (j.state === "blocked" ||
        (j.state === "pending" && !j.meta.test_run && j.meta.schedule_id)),
  );
  return (
    <section className="card stack">
      <div className="between">
        <h2>Action centre</h2>
        <a href="#activity">All jobs & alerts</a>
      </div>
      {!pending.length && (
        <p className="muted">
          No scheduled shutdowns awaiting a decision or blocked graceful jobs.
        </p>
      )}
      {pending.map((j: any) => {
        const schedule = data.schedules.find(
          (s: any) => s.id === j.meta.schedule_id,
        );
        const zone = schedule?.timezone || data.settings["general.timezone"];
        function button(action: string, label: string, idx?: number) {
          return (
            <Action
              question={
                action === "retry"
                  ? "Verify actual power state first. Retry may send a graceful shutdown and allow the remaining plan to proceed."
                  : label + " for this occurrence?"
              }
              run={async () => {
                await api("job", {
                  id: j.id,
                  action,
                  minutes: action === "delay" ? 120 : undefined,
                  idx,
                });
                notify("Action accepted");
                refresh();
              }}
            >
              {label}
            </Action>
          );
        }
        return (
          <section key={j.id} className="stack">
            <div className="row">
              <Badge value={j.state} />
              <strong>{j.reason}</strong>
              {j.dry_run && <span className="badge">Dry run</span>}
            </div>
            {j.state === "pending" && (
              <>
                <div>
                  Due {when(j.not_before, data.settings["general.timezone"])} ·{" "}
                  {Math.max(
                    0,
                    Math.ceil((Date.parse(j.not_before) - Date.now()) / 60000),
                  )}{" "}
                  min remaining
                </div>
                <p>
                  Skipping keeps this plan’s dependent devices on and cancels
                  the paired wake. Delay keeps the original wake time{" "}
                  {j.meta.wake_at
                    ? when(j.meta.wake_at, zone) + " " + zone
                    : schedule?.start_enabled
                      ? schedule.start_at + " " + zone
                      : "(no automatic wake)"}
                  . Other schedules and outage protection still apply.
                </p>
                {operator(data) && (
                  <div className="row">
                    {button("skip", "Skip tonight")}
                    {remainingDelay(data, j) >= 120 &&
                      button("delay", "Delay 2 hours")}
                  </div>
                )}
              </>
            )}
            {j.steps
              ?.filter(
                (s: any) =>
                  s.action === "shutdown" &&
                  ["blocked", "failed"].includes(s.state),
              )
              .map((s: any) => (
                <div className="notice warn" key={s.idx}>
                  <strong>{s.name}</strong>
                  <p>{s.last_error || s.blocked_by}</p>
                  {operator(data) && button("retry", "Retry graceful", s.idx)}
                </div>
              ))}
            <details>
              <summary>Open plan</summary>
              <Plan plan={j.plan} />
            </details>
          </section>
        );
      })}
    </section>
  );
}

const severities = ["info", "notice", "warning", "critical"];
function ChannelEditor({
  data,
  initial,
  channels,
  done,
}: {
  data: any;
  initial: any;
  channels: any[];
  done: () => void;
}) {
  const [n, set] = useState<any>(initial),
    [secret, enter] = useState(""),
    [clear, forget] = useState(false);
  const f = fields(n, set),
    param = fields(n.params || {}, (v) => set({ ...n, params: v })),
    tls = fields(n.tls || {}, (v) => set({ ...n, tls: v }));
  const smtp = n.type === "smtp",
    ntfy = n.type === "ntfy";
  return (
    <Form
      className="card stack"
      submit={async () => {
        await api("insights/channel", {
          action: "save",
          channel: n,
          secret,
          clear,
        });
        enter("");
        notify("Channel saved");
        done();
      }}
    >
      <div className="between">
        <h2>{n.id ? "Edit channel" : "Add a recipient"}</h2>
        <button type="button" onClick={done}>
          Cancel
        </button>
      </div>
      <div className="fields">
        {f("name", "Recipient label", "text", { required: true })}
        {f(
          "type",
          "Provider",
          [
            { id: "ntfy", name: "ntfy" },
            { id: "webhook", name: "Signed webhook" },
            { id: "smtp", name: "SMTP over TLS" },
          ],
          { disabled: !!n.id },
        )}
        {f("enabled", "Enable delivery", "check")}
      </div>
      <fieldset className="stack">
        <legend>1 · Destination</legend>
        <div className="fields">
          {f(
            "url",
            smtp
              ? "Mail host:465"
              : ntfy
                ? "HTTPS server origin"
                : "HTTPS webhook URL",
            smtp ? "text" : "url",
            {
              required: true,
              placeholder: smtp
                ? "mail.example.org:465"
                : "https://push.example.org",
            },
          )}
          {ntfy &&
            f("topic", "Private topic", "text", {
              required: true,
              pattern: "[a-zA-Z0-9_\\-]{1,64}",
            })}
          {smtp && (
            <>
              {param("from", "From", "email", { required: true })}
              {param("to", "To", "email", { required: true })}
            </>
          )}
          {(smtp || ntfy) &&
            f(
              "username",
              ntfy ? "Username · blank for bearer" : "SMTP username",
            )}
          <label>
            {smtp
              ? "Password"
              : ntfy
                ? "Token or password"
                : "HMAC signing key"}
            <input
              type="password"
              autoComplete="new-password"
              placeholder={n.has_secret ? "Stored · leave blank to keep" : ""}
              value={secret}
              onChange={(e) => enter(e.target.value)}
            />
          </label>
          {n.has_secret && (
            <label className="check">
              <input
                type="checkbox"
                checked={clear}
                onChange={(e) => forget(e.target.checked)}
              />
              Clear stored credential
            </label>
          )}
          {tls("pin_sha256", "SHA-256 certificate pin · optional")}
        </div>
        <small>
          TLS verification is required. Use a trusted pin only after checking it
          independently. Keep credentials out of URLs and topic names.
        </small>
      </fieldset>
      <fieldset className="stack">
        <legend>2 · Routing</legend>
        <div className="fields">
          {f("min_severity", "Minimum severity", severities)}
          {param("group", "Limit to system group", [
            { id: "", name: "All events" },
            ...data.groups,
          ])}
          {f("events", "Event families · blank for all", "list")}
          {f("cooldown_sec", "Repeat cooldown (seconds)", "number", {
            min: 0,
            max: 86400,
            required: true,
          })}
          {f("quiet_start", "Quiet from", "time")}
          {f("quiet_end", "Quiet until", "time")}
          {f("quiet_bypass", "Bypass quiet hours from", [
            { id: "", name: "Never" },
            ...severities,
          ])}
          {param(
            "fallback",
            "Escalate delivery failures to",
            options(channels.filter((c) => c.id !== n.id && c.enabled)),
          )}
        </div>
        <small>
          Use comma-separated categories such as schedule, job, step.blocked,
          ups or auth. Quiet times follow {data.settings["general.timezone"]}.
          Escalation sends a failure alert directly, even during quiet hours.
        </small>
      </fieldset>
      {ntfy && (
        <fieldset className="stack">
          <legend>3 · Phone access</legend>
          {f(
            "actions",
            "Allow one-use Skip tonight and Delay 2 hours buttons",
            "check",
          )}
          <small>
            Anyone with access to this private topic or provider can use these
            short-lived controls. Keep them off for shared or untrusted
            providers. Requires a private HTTPS controller URL. Retry and power
            commands require sign-in.
          </small>
        </fieldset>
      )}
      <div className="row">
        <button className="primary">Save channel</button>
        {n.id && (
          <Action
            className="danger"
            question="Delete this channel and revoke outstanding actions?"
            run={async () => {
              await api("insights/channel", { action: "delete", channel: n });
              done();
            }}
          >
            Delete
          </Action>
        )}
      </div>
    </Form>
  );
}
function Channels({ data, refresh }: Props) {
  const [config, set] = useState<any>(),
    [editing, edit] = useState<any>(),
    [error, fail] = useState(""),
    [base, change] = useState(data.settings["general.base_url"] || "");
  function load() {
    api("insights/channels", {})
      .then((v) => {
        set(v);
        fail("");
      })
      .catch((e) => fail(e.message));
  }
  useEffect(load, []);
  const channels: any[] = config?.channels || [];
  return (
    <>
      <section className="card stack">
        <h2>Phone connection</h2>
        <Form
          className="row"
          submit={async () => {
            if (base) {
              const u = new URL(base);
              if (
                u.protocol !== "https:" ||
                u.pathname !== "/" ||
                u.username ||
                u.password ||
                u.search ||
                u.hash
              )
                throw Error(
                  "Use an HTTPS origin without a path or credentials",
                );
            }
            await api("settings", { values: { "general.base_url": base } });
            refresh();
            notify("Controller URL saved");
          }}
        >
          <label>
            Controller URL
            <input
              type="url"
              placeholder="https://controller.example.org"
              value={base}
              onChange={(e) => change(e.target.value)}
            />
          </label>
          <button>Save shared URL</button>
        </Form>
        <small>
          This also sets the address for agent enrollment. Connect over LAN or
          VPN and open the private HTTPS address on your phone. Subscribe to the
          private topic, then send a test. Clients without HTTP buttons can open
          this page after sign-in.
        </small>
        {data.demo && (
          <div className="notice">
            Demo deliveries are simulated. No network requests leave the
            controller.
          </div>
        )}
      </section>
      {error && <div className="notice bad">{error}</div>}
      {editing ? (
        <ChannelEditor
          data={data}
          channels={channels}
          initial={editing}
          done={() => {
            edit(null);
            load();
            refresh();
          }}
        />
      ) : (
        <section className="card stack">
          <div className="between">
            <h2>Delivery channels</h2>
            <button
              className="primary"
              onClick={() =>
                edit({
                  type: "ntfy",
                  name: "",
                  enabled: false,
                  min_severity: "notice",
                  quiet_bypass: "critical",
                  cooldown_sec: 120,
                  events: [],
                  params: {},
                })
              }
            >
              Add channel
            </button>
          </div>
          {!channels.length && (
            <small>
              No recipients configured. Add a channel and test it before
              enabling delivery.
            </small>
          )}
          {channels.map((c) => (
            <div className="between" key={c.id}>
              <div>
                <strong>{c.name}</strong> · {c.type}{" "}
                <span className={"badge " + (c.enabled ? "good" : "")}>
                  {c.enabled ? c.min_severity + " and above" : "Disabled"}
                </span>
              </div>
              <div className="row">
                <button onClick={() => edit(c)}>Edit</button>
                <Action
                  run={async () => {
                    try {
                      const v = await api("insights/channel", {
                        action: "test",
                        channel: c,
                      });
                      notify("Test " + v.state);
                    } finally {
                      load();
                    }
                  }}
                >
                  Send test
                </Action>
              </div>
            </div>
          ))}
        </section>
      )}
      <section className="card stack">
        <div className="between">
          <h2>Delivery history</h2>
          <button onClick={load}>Refresh</button>
        </div>
        {config?.history?.map((d: any, i: number) => (
          <div key={i} className="item">
            <div className="between">
              <div className="row">
                <Badge value={d.state} />
                <strong>
                  {channels.find((c) => c.id === d.id)?.name ||
                    "Removed channel"}
                </strong>{" "}
                {d.event}
              </div>
              <small>
                {new Date(d.ts).toLocaleString()} · {d.attempts} attempts
              </small>
            </div>
            {d.error && <small>{d.error}</small>}
          </div>
        ))}
        {!config?.history?.length && <small>No deliveries recorded.</small>}
      </section>
    </>
  );
}
export default function Insights(p: Props & { page: string }) {
  return p.page === "energy" ? (
    <Energy {...p} />
  ) : (
    <div className="stack">
      <MobileActions {...p} />
      {admin(p.data) && <Channels {...p} />}
    </div>
  );
}
