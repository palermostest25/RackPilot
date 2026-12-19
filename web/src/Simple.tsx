import { DirectRoutine } from "./TestRun";
import { useState } from "react";
import {
  Moon,
  Sunrise,
  Plus,
  PlugZap,
  BatteryCharging,
  Server,
  ArrowRight,
  ShieldCheck,
  CircleAlert,
  CheckCircle2,
} from "lucide-react";
import { api, notify, type Props } from "./shared";
import { Action, Badge, Form, when } from "./ui";
import { Plan } from "./Activity";
import { Outlet } from "./Power";
import { Agents, HostPermission, Proxmox, Setup } from "./Fleet";

const physical = (s: any) =>
  !s.parent_id && s.kind !== "guest" && !s.always_on && !s.control_plane;
const platform: Record<string, string> = {
  linux: "Linux",
  windows: "Windows",
  macos: "macOS",
  proxmox_node: "Proxmox VE",
  truenas: "TrueNAS SCALE",
};
export function AddHost({ data, refresh }: Props) {
  const [kind, choose] = useState("linux"),
    [name, setName] = useState(""),
    [target, setTarget] = useState<any>(),
    [endpoint, address] = useState(""),
    [username, user] = useState(""),
    [secret, password] = useState(""),
    [pin, pinCert] = useState(""),
    [domain, setDomain] = useState(
      data.domains.length === 1 ? data.domains[0].id : "",
    );
  const pve = kind === "proxmox_node",
    nas = kind === "truenas",
    agent = !pve && !nas;
  const site = data.domains.find((d: any) => d.id === domain)?.site_id || "";
  const system = {
    name: name.trim(),
    kind,
    site_id: site,
    domain_id: domain,
    schedule_excluded: true,
    methods: [],
  };
  if (target)
    return (
      <div className="stack">
        <div className="between">
          <h2>{target.name}</h2>
          <button
            onClick={() => {
              setTarget(undefined);
              setName("");
              address("");
              user("");
              pinCert("");
            }}
          >
            Add another host
          </button>
        </div>
        {agent ? (
          <Agents data={data} refresh={refresh} initial={target} />
        ) : pve ? (
          <Proxmox
            key={target.id}
            data={data}
            refresh={refresh}
            initial={target.id}
            domain={domain}
          />
        ) : (
          <section className="card stack">
            <p>
              TrueNAS added for monitoring. Check its connection before allowing
              shutdown.
            </p>
            <Action
              run={async () => {
                const [r] = await api("test", { id: target.id });
                notify(r.message, !r.ok);
                refresh();
              }}
            >
              Test connection
            </Action>
            <HostPermission data={data} refresh={refresh} id={target.id} />
            <a href="#systems">Manage systems</a>
          </section>
        )}
      </div>
    );
  return (
    <div className="stack simpleWidth">
      <section className="card stack">
        <h2>What are you adding?</h2>
        <div className="row">
          {Object.entries(platform).map(([id, title]) => (
            <button
              key={id}
              aria-pressed={id === kind}
              className={id === kind ? "primary" : ""}
              onClick={() => {
                choose(id);
                password("");
                user("");
                address("");
                pinCert("");
              }}
            >
              {title}
            </button>
          ))}
        </div>
        {!agent && (
          <p className="muted">
            {pve
              ? "Connect once using a Proxmox API token, then preview the nodes and guests before importing."
              : "Use a dedicated TrueNAS API key. RackPilot will start with read-only monitoring."}
          </p>
        )}
        {agent && (
          <p className="muted">
            Give this host a name to get the one-line install command and code. No SSH password needed.
          </p>
        )}
        <Form
          submit={async () => {
            if (!name.trim()) throw Error("Enter a host name.");
            if (
              data.systems.some(
                (s: any) => s.name.toLowerCase() === name.trim().toLowerCase(),
              )
            )
              throw Error(
                "That name is already in Systems. Choose the existing host below or use another name.",
              );
            let host;
            if (agent)
              host = await api("save", { kind: "system", value: system });
            else {
              const integration = await api("save", {
                kind: "integration",
                value: {
                  type: kind,
                  name: system.name,
                  endpoint,
                  username,
                  site_id: site,
                  tls: { pin_sha256: pin },
                },
                secret,
              });
              password("");
              if (pve) host = integration;
              else
                host = await api("save", {
                  kind: "system",
                  value: {
                    ...system,
                    methods: [
                      {
                        type: kind,
                        integration_id: integration.id,
                        roles: ["observe"],
                      },
                    ],
                  },
                });
            }
            refresh();
            setTarget(host);
          }}
        >
          <div className="fields">
            <label>
              Host name
              <input
                required
                maxLength={80}
                value={name}
                onChange={(e) => setName(e.target.value)}
                placeholder="Office server"
              />
            </label>
          </div>
          {!agent && (
            <>
              <label>
                HTTPS address
                <input
                  type="url"
                  placeholder={
                    pve
                      ? "https://server.example.invalid:8006"
                      : "https://nas.example.invalid"
                  }
                  required
                  value={endpoint}
                  onChange={(e) => address(e.target.value)}
                />
              </label>
              {pve && (
                <label>
                  Token ID
                  <input
                    required
                    placeholder="user@realm!token"
                    value={username}
                    onChange={(e) => user(e.target.value)}
                  />
                </label>
              )}
              <label>
                {pve ? "Token secret" : "API key"}
                <input
                  required
                  type="password"
                  autoComplete="new-password"
                  value={secret}
                  onChange={(e) => password(e.target.value)}
                />
              </label>
            </>
          )}
          {(!!data.domains.length || !agent) && (
            <details className="advanced">
              <summary>Advanced</summary>
              <div className="stack">
                {!!data.domains.length && (
                  <label>
                    Powered by
                    <select
                      value={domain}
                      onChange={(e) => setDomain(e.target.value)}
                    >
                      <option value="">Assign later</option>
                      {data.domains.map((d: any) => (
                        <option key={d.id} value={d.id}>
                          {d.name}
                        </option>
                      ))}
                    </select>
                  </label>
                )}
                {!agent && (
                  <label>
                    Certificate fingerprint for self-signed HTTPS
                    <input
                      value={pin}
                      onChange={(e) => pinCert(e.target.value)}
                      placeholder="SHA-256 · leave blank for a trusted certificate"
                    />
                  </label>
                )}
                {pve && <Setup />}
              </div>
            </details>
          )}
          <div className="row">
            <button className="primary">
              {agent
                ? "Save host and get installer"
                : pve
                  ? "Save and import inventory"
                  : "Save monitoring host"}
              <ArrowRight size={16} />
            </button>
          </div>
        </Form>
      </section>
      {agent && (
        <section className="card stack">
          <h2>Already in Systems?</h2>
          {data.systems
            .filter((s: any) => s.kind === kind)
            .map((s: any) => (
              <div key={s.id} className="between">
                <b>{s.name}</b>
                <button onClick={() => setTarget(s)}>Get installer</button>
              </div>
            ))}
          <a href="#agents">View pending approvals and existing agents →</a>
        </section>
      )}
      <a href="#systems">Other devices, iLO and Wake-on-LAN →</a>
    </div>
  );
}

export default function Simple(p: Props) {
  const { data, refresh } = p;
  const plugs = data.outlets.filter((o: any) =>
    ["tapo", "shelly"].includes(o.source),
  );
  const [switchPlug, usePlug] = useState(false);
  const [which, select] = useState(""),
    [adding, add] = useState(false);
  const plug = plugs.find((o: any) => o.id === which) || plugs[0];
  const [schedule, pick] = useState("");
  const rules = data.schedules.filter(
    (s: any) =>
      !s.targets?.groups?.length &&
      !s.targets?.sites?.length &&
      !s.targets?.domains?.length,
  );
  const rule =
    rules.find((s: any) => s.id === schedule) ||
    rules.find((s: any) => s.name.toLowerCase() === "night") ||
    rules[0];
  if (adding)
    return (
      <Outlet
        data={data}
        value={
          !plug
            ? {
                name: "Night plug",
                source: "tapo",
                domain_id: data.domains[0]?.id,
                always_on: true,
                unverified_grace_min: 10,
              }
            : plug
        }
        done={() => {
          add(false);
          refresh();
        }}
      />
    );
  return (
    <div className="simpleWidth stack">
      <div className="between">
        <div className="row">
          {plugs.length > 1 && (
            <select
              aria-label="Smart plug"
              value={plug.id}
              onChange={(e) => select(e.target.value)}
            >
              {plugs.map((o: any) => (
                <option key={o.id} value={o.id}>
                  {o.name}
                </option>
              ))}
            </select>
          )}
          {rules.length > 1 && (
            <select
              aria-label="Night schedule"
              value={rule.id}
              onChange={(e) => pick(e.target.value)}
            >
              {rules.map((s: any) => (
                <option key={s.id} value={s.id}>
                  {s.name}
                </option>
              ))}
            </select>
          )}
          <span className="muted">
            {rule?.timezone || data.settings["general.timezone"]}
          </span>
        </div>
        <a className="button" href="#add">
          <Plus size={16} />
          Add host
        </a>
      </div>
      {rule &&
      !rule.outlet_cut &&
      !switchPlug &&
      (rule.armed ||
        !plug ||
        data.systems.some((s: any) =>
          s.methods?.some((m: any) => m.type === "arduino_relay"),
        )) ? (
        <>
          <DirectRoutine data={data} rule={rule} />
          {!data.settings["automation.armed"] && (
            <button onClick={() => usePlug(true)}>
              Set up a smart plug instead
            </button>
          )}
        </>
      ) : plug && !plug.device_id ? (
        <section className="card stack">
          <h2>{plug.name} needs a connection</h2>
          <button onClick={() => add(true)}>Connect saved plug</button>
        </section>
      ) : plug ? (
        <Routine
          key={JSON.stringify([
            plug,
            rule,
            data.domains.find((d: any) => d.id === plug.domain_id),
            data.settings["automation.armed"],
          ])}
          {...p}
          plug={plug}
          rule={rule}
        />
      ) : (
        <section className="card stack">
          <h2>Set up your nightly routine</h2>
          <p>
            Connect a smart plug to shut down your hosts at night and restore
            power in the morning.
          </p>
          {data.domains.length ? (
            <div className="row">
              <button className="primary" onClick={() => add(true)}>
                Connect a smart plug
              </button>
              <a href="#schedules">Schedule without a plug</a>
            </div>
          ) : (
            <a href="#ups">Add your UPS and its power group first →</a>
          )}
        </section>
      )}
    </div>
  );
}

function Routine({
  data,
  refresh,
  plug,
  rule,
}: Props & { plug: any; rule: any }) {
  const d = data.domains.find((x: any) => x.id === plug.domain_id);
  const hosts = data.systems.filter(
    (s: any) => physical(s) && s.domain_id === plug.domain_id,
  );
  const wired = (s: any) => s.outlet_ids?.includes(plug.id);
  const [ids, select] = useState<string[]>(
    hosts.filter(wired).map((s: any) => s.id),
  );
  const [down, shutdown] = useState(rule?.shutdown_at || "23:00"),
    [up, start] = useState(rule?.start_at || "06:00");
  const [grace, wait] = useState(String(plug.unverified_grace_min ?? 0)),
    [outage, protect] = useState(!!d?.outage_armed),
    [restore, recover] = useState(d?.policy.recovery_mode !== "remain_off");
  const [review, show] = useState<any>(),
    [confirm, type] = useState(""),
    [wiring, verify] = useState(false),
    [boot, check] = useState(false);
  const live = data.settings["automation.armed"];
  const r = data.power.plugs?.[plug.id],
    online = r && !r.error && Date.now() - Date.parse(r.at) < 120000;
  const ups = data.power.ups.find((u: any) =>
    d?.ups?.some((x: any) => x.source_id === u.source_id && x.ups === u.ups),
  );
  const proposal = {
    schedule: rule?.id || "",
    outlet: plug.id,
    down,
    up,
    grace: Number(grace),
    hosts: ids,
    outage,
    restore,
  };
  const days = rule?.days || Array(7).fill(true);
  const active = live && rule?.enabled && rule.armed;
  const next = data.upcoming.find(
    (x: any) =>
      x.schedule_id === rule?.id && x.kind === "shutdown" && !x.skipped,
  );
  const edit = () => {
    show(undefined);
    type("");
    verify(false);
    check(false);
  };
  const submit = async (mode: string) => {
    const result = await api("routine", {
      ...proposal,
      mode,
      revision: review?.revision,
      confirm,
      wiring,
      boot,
    });
    if (mode === "preview") {
      show(result);
      return;
    }
    notify(
      result.armed
        ? "Routine enabled. Check Activity for upcoming runs."
        : "Practice schedule saved. No power commands will be sent.",
    );
    edit();
    refresh();
  };
  if (!d) return <a href="#ups">Assign this plug to a UPS in Expert view →</a>;
  const policy = d.policy;
  const orderedStorage = hosts.some(
    (s: any) =>
      ids.includes(s.id) &&
      s.depends_on?.some(
        (id: string) =>
          ids.includes(id) &&
          hosts.some(
            (h: any) => h.id === id && ["truenas", "nas"].includes(h.kind),
          ),
      ),
  );
  return (
    <>
      <div className="grid">
        <section className="card">
          <div className="between">
            <h2 className="row">
              <PlugZap size={19} />
              {plug.name}
            </h2>
            <span className={"badge " + (online ? "good" : "warn")}>
              {online ? (r.on ? "On" : "Off") : "No reading"}
            </span>
          </div>
          <div className="stat">
            {online && r.metered ? r.power_w.toFixed(1) + " W" : "—"}
          </div>
          <small>
            {plug.model} ·{" "}
            {plug.cut_enabled && !plug.always_on && plug.commissioned
              ? "Switching permitted"
              : "Switching disabled"}
          </small>
        </section>
        <section className="card">
          <div className="between">
            <h2 className="row">
              <BatteryCharging size={19} />
              {d.name}
            </h2>
            <span
              className={
                "badge " + (ups?.status.online && !ups.stale ? "good" : "warn")
              }
            >
              {!ups || ups.stale
                ? "No reading"
                : ups.status.online
                  ? "On mains"
                  : "Check UPS"}
            </span>
          </div>
          <div className="stat">
            {ups?.charge.valid && !ups.stale ? ups.charge.v + "%" : "—"}
          </div>
          <small>
            Battery · outage protection{" "}
            {live && d.outage_armed ? "armed" : "off"}
          </small>
        </section>
      </div>
      <section className="card stack">
        <div className="between">
          <h2>{rule?.name || "Night"} schedule</h2>
          <span className={"badge " + (active ? "warn" : "")}>
            {active ? "Live" : rule?.enabled ? "Practice only" : "Not enabled"}
          </span>
        </div>
        <div className="row muted">
          {days.every(Boolean)
            ? "Every day"
            : days
                .map((v: boolean, i: number) =>
                  v ? ["Sun", "Mon", "Tue", "Wed", "Thu", "Fri", "Sat"][i] : "",
                )
                .filter(Boolean)
                .join(", ")}
          {rule?.exceptions?.length > 0
            ? " · " + rule.exceptions.length + " exceptions"
            : ""}
          {next
            ? " · Next scheduled shutdown " +
              when(next.at, rule.timezone || data.settings["general.timezone"])
            : ""}
        </div>
        <fieldset className="grid timePair" disabled={live || !!review}>
          <label>
            <span className="row">
              <Moon size={17} />
              Start shutdown
            </span>
            <input
              required
              type="time"
              value={down}
              onChange={(e) => shutdown(e.target.value)}
            />
          </label>
          <label>
            <span className="row">
              <Sunrise size={17} />
              Restore power
            </span>
            <input
              required
              type="time"
              value={up}
              onChange={(e) => start(e.target.value)}
            />
          </label>
        </fieldset>
        <div className="between">
          <h3>What's plugged in?</h3>
          <small>Select physical hosts only. Guests follow their host.</small>
        </div>
        {!hosts.length && <a href="#add">Add your first host to {d.name} →</a>}
        <div>
          {hosts.map((s: any) => {
            const obs = data.observations[s.id],
              n = data.systems.filter((x: any) => x.parent_id === s.id).length;
            return (
              <div className="between item" key={s.id}>
                <label className="check">
                  <input
                    type="checkbox"
                    checked={ids.includes(s.id)}
                    disabled={live || !!review || !!wired(s)}
                    onChange={(e) =>
                      select(
                        e.target.checked
                          ? [...ids, s.id]
                          : ids.filter((id) => id !== s.id),
                      )
                    }
                  />
                  <Server size={16} />
                  {s.name}
                  {n > 0 && <small>+ {n} guests</small>}
                </label>
                <div className="row">
                  <Badge value={obs?.state} />
                  <Action
                    className="small"
                    run={async () => {
                      const results = await api("test", { id: s.id });
                      refresh();
                      if (!results.length)
                        throw Error(
                          "No connection yet. Finish setting up this host in Add host.",
                        );
                      const failed = results.find((x: any) => !x.ok);
                      notify(failed?.message || "Connection checked", !!failed);
                    }}
                  >
                    Check connection
                  </Action>
                </div>
              </div>
            );
          })}
        </div>
        <small>
          Already connected hosts stay selected. Change cabling in{" "}
          <a href="#systems">Systems</a>. Keep your controller, UPS and network
          off this strip.
        </small>
        {online && r.metered && r.power_w === 0 && (
          <div className="notice warn">
            The plug reads 0 W. Check the power strip and both power cords on
            any dual-supply server.
          </div>
        )}
        <label>
          Wait after a host stops responding (minutes)
          <input
            type="number"
            min={0}
            max={120}
            step={1}
            value={grace}
            disabled={live || !!review}
            onChange={(e) => wait(e.target.value)}
          />
        </label>
        <small>
          {Number(grace) > 0
            ? "Only after an acknowledged shutdown. A host that answers again blocks the cut. Silence alone cannot prove a clean shutdown."
            : "Require independent confirmation that every host is off."}{" "}
          {plug.standby_max_w > 0
            ? "The plug must also read at most " + plug.standby_max_w + " W."
            : ""}
        </small>
        {orderedStorage && Number(grace) > 0 && (
          <div className="notice">
            The server shuts down before storage. If both need the wait, allow{" "}
            {2 * Number(grace)} minutes plus shutdown time before the strip
            switches off. Check that your UPS can cover this.
          </div>
        )}
        <fieldset disabled={live || !!review} className="stack">
          <label className="check">
            <input
              type="checkbox"
              checked={outage}
              onChange={(e) => protect(e.target.checked)}
            />
            Also protect this rack during a power outage
          </label>
          {outage && (
            <>
              <small>
                On battery, start shutdown after{" "}
                {(policy.debounce_sec + policy.grace_sec) / 60} minutes, or
                earlier at low battery or the configured limits. Applies to{" "}
                {d.name}. Charge threshold {policy.min_charge_pct}% · runtime
                threshold {policy.min_runtime_sec / 60} min.{" "}
                <a href="#ups">Review UPS policy</a>
              </small>
              <label className="check">
                <input
                  type="checkbox"
                  checked={restore}
                  onChange={(e) => recover(e.target.checked)}
                />
                Restart after stable mains and battery recovery
              </label>
              {restore && (
                <small>
                  Wait for {policy.recovery_stable_sec / 60} minutes of stable
                  power and {policy.min_recharge_pct}% charge. Restore
                  previously running systems.
                </small>
              )}
            </>
          )}
        </fieldset>
        {live ? (
          <div className="notice">
            Automation is armed. <a href="#settings">Disarm in Settings</a>{" "}
            before editing this routine. <a href="#activity">View activity</a>
          </div>
        ) : (
          !review && (
            <div className="row">
              <Action
                className="primary"
                disabled={!ids.length || !down || !up || grace === ""}
                run={() => submit("preview")}
              >
                Review routine <ArrowRight size={16} />
              </Action>
              <small>No power commands will be sent.</small>
            </div>
          )
        )}
        {review && !live && (
          <div className="stack">
            <div className="between">
              <h2>Before you enable</h2>
              <button onClick={edit}>Edit routine</button>
            </div>
            <p>
              At {down}, shut down{" "}
              {ids
                .map((id) => hosts.find((s: any) => s.id === id)?.name)
                .join(" and ")}{" "}
              and dependent guests. Switch off {plug.name} only after safety
              checks. At {up}, restore power if the plug was cut. Booting takes
              additional time.
            </p>
            <details>
              <summary>See all {review.plan.steps?.length || 0} steps</summary>
              <Plan plan={review.plan} />
            </details>
            {review.issues?.length ? (
              <>
                <div className="notice warn stack">
                  {[...new Set<string>(review.issues)].map((msg) => (
                    <div key={msg} className="row">
                      <CircleAlert size={16} />
                      {msg}
                    </div>
                  ))}
                </div>
                <Action run={() => submit("preview")}>Recheck</Action>
              </>
            ) : (
              <>
                <div className="notice good row">
                  <CheckCircle2 size={18} />
                  Connection and plan checks passed.
                </div>
                <label className="check">
                  <input
                    type="checkbox"
                    checked={wiring}
                    onChange={(e) => verify(e.target.checked)}
                  />
                  I verified every cable, plug rating and switching with the
                  strip unloaded.
                </label>
                <label className="check">
                  <input
                    type="checkbox"
                    checked={boot}
                    onChange={(e) => check(e.target.checked)}
                  />
                  I tested that each host boots when AC power returns.
                </label>
                <label>
                  Type ARM to enable the master switch, plug, schedule
                  {outage ? " and UPS outage protection" : ""}
                  <input
                    autoComplete="off"
                    value={confirm}
                    onChange={(e) => type(e.target.value)}
                  />
                </label>
                <Action
                  className="primary"
                  disabled={!wiring || !boot || confirm !== "ARM"}
                  run={() => submit("enable")}
                >
                  <ShieldCheck size={17} />
                  Enable routine
                </Action>
              </>
            )}
            <Action run={() => submit("practice")}>
              Save nightly schedule for practice only
            </Action>
            <small>
              Practice keeps plug switching and live automation off. Outage
              protection requires live activation.
            </small>
          </div>
        )}
      </section>
    </>
  );
}
