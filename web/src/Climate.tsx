import { useState } from "react";
import {
  Snowflake,
  Thermometer,
  Zap,
  Clock3,
  KeyRound,
  Plus,
  Check,
  Copy,
  SlidersHorizontal,
} from "lucide-react";
import { api, admin, operator, notify, type Props } from "./shared";
import { Action, Form, when } from "./ui";

function fmtEnergy(wh: number | null | undefined) {
  if (wh == null) return "—";
  if (wh >= 1000) return (wh / 1000).toFixed(2) + " kWh";
  return Math.round(wh) + " Wh";
}

function fmtRemaining(iso: string | null | undefined) {
  if (!iso) return "";
  const ms = Date.parse(iso) - Date.now();
  if (ms <= 0) return "";
  const mins = Math.ceil(ms / 60000);
  if (mins < 60) return mins + " min";
  const h = Math.floor(mins / 60);
  const m = mins % 60;
  return m ? `${h}h ${m}m` : `${h}h`;
}

function ago(iso: string | null | undefined) {
  if (!iso) return "never";
  const mins = Math.max(0, Math.round((Date.now() - Date.parse(iso)) / 60000));
  if (mins < 1) return "just now";
  if (mins < 60) return mins + " min ago";
  const h = Math.round(mins / 60);
  return h < 48 ? h + " h ago" : Math.round(h / 24) + " d ago";
}

function agoMs(ms: number) {
  if (!ms) return "never";
  const m = Math.round((Date.now() - ms) / 60000);
  return m < 2
    ? "just now"
    : m < 60
      ? m + " min ago"
      : m < 1440
        ? Math.round(m / 60) + " h ago"
        : Math.round(m / 1440) + " d ago";
}

function fmtClock(ms: number, timezone?: string) {
  return new Date(ms).toLocaleTimeString("en-GB", {
    timeZone: timezone,
    hour: "2-digit",
    minute: "2-digit",
    hour12: false,
  });
}

const timerHours = [1, 2, 4, 8, 12, 24] as const;

const emptyDevice = {
  id: "",
  name: "Coolzy",
  host: "",
  temp_url: "http://127.0.0.1:7659/",
  on_above_c: 32,
  off_at_or_below_c: 30,
  min_on_sec: 14400,
  min_off_sec: 600,
  manual_pause_sec: 14400,
  temp_stale_sec: 2400,
  low_draw_w: 10,
  low_draw_min: 3,
  auto_armed: false,
};

function CoolerCard({
  snap,
  cfg,
  data,
  refresh,
  onEdit,
}: {
  snap: any;
  cfg?: any;
  data: any;
  refresh: () => void;
  onEdit?: () => void;
}) {
  const [showRule, setShowRule] = useState(false);
  const [showTimer, setShowTimer] = useState(false);
  const [ruleDraft, setRuleDraft] = useState({
    on_above_c: snap.on_above_c,
    off_at_or_below_c: snap.off_at_or_below_c,
    min_on_h: Math.round((snap.min_on_sec ?? 14400) / 3600),
    auto_armed: !!snap.auto_armed,
  });
  const tz = data.settings["general.timezone"];
  const runLeft = fmtRemaining(snap.run_until);
  const minLeft = fmtRemaining(snap.min_on_until);
  const pauseLeft = fmtRemaining(snap.auto_paused_until);
  const coolLeft = fmtRemaining(snap.min_off_until);
  const statusLabel = !snap.reachable
    ? "Unreachable"
    : snap.on
      ? "On"
      : "Off";
  const statusClass = !snap.reachable ? "bad" : snap.on ? "good" : "";
  const autoLive = snap.auto_armed && snap.automation_armed;
  const modeLabel =
    snap.mode === "off" && pauseLeft
      ? "Paused"
      : snap.mode === "on" && runLeft
        ? "Timed run"
        : snap.mode === "on" && minLeft
          ? "Manual on"
          : "Auto";
  const autoBanner = autoLive
    ? `Automatic: turns on above ${snap.on_above_c} °C`
    : snap.auto_armed
      ? `Automatic: turns on above ${snap.on_above_c} °C (master switch off)`
      : "Automatic: off";

  async function send(command: "on" | "off" | "auto", runSec?: number) {
    const body: any = { command };
    if (runSec) body.run_sec = runSec;
    await api(`climate/${encodeURIComponent(snap.id)}/command`, body);
    setShowTimer(false);
    refresh();
    notify(
      runSec
        ? `${snap.name} running for ${Math.round(runSec / 3600)} h`
        : command === "on"
          ? `${snap.name} turned on`
          : command === "off"
            ? `${snap.name} turned off (auto paused)`
            : `${snap.name} set to automatic`,
    );
  }

  return (
    <section className="card stack" aria-label={snap.name}>
      <div className="between">
        <div>
          <h2 className="row">
            <Snowflake size={19} /> {snap.name}
          </h2>
          <small>
            {snap.model || "Smart plug"}
            {cfg?.nickname && cfg.nickname !== snap.name
              ? ` · ${cfg.nickname}`
              : ""}
            {snap.sampled_at ? ` · read ${ago(snap.sampled_at)}` : ""}
          </small>
        </div>
        <div className="row">
          <span className={"badge " + statusClass}>{statusLabel}</span>
          <span className="badge">{modeLabel}</span>
        </div>
      </div>

      <div className="row">
        <span className={"badge " + (autoLive ? "good" : snap.auto_armed ? "warn" : "")}>
          {autoBanner}
        </span>
      </div>

      {snap.health === "critical" && (
        <div role="alert" className="notice bad">
          <strong>Cooler attention needed:</strong>{" "}
          {snap.health_reason || "Plug unreachable"}
        </div>
      )}
      {snap.health === "warning" && (
        <div role="alert" className="notice warn">
          <strong>Warning:</strong> {snap.health_reason}
        </div>
      )}

      <div className="metrics">
        <div className="card meter">
          <div className="between">
            <span className="muted">Rack air</span>
            <Thermometer size={18} />
          </div>
          <div className="stat">
            {snap.temperature_c != null
              ? `${Number(snap.temperature_c).toFixed(1)} °C`
              : "—"}
          </div>
          <small>
            {snap.temperature_at
              ? (snap.temperature_stale ? "Stale · " : "Observed ") +
                ago(snap.temperature_at)
              : "No reading yet"}
          </small>
        </div>

        <div className="card meter">
          <div className="between">
            <span className="muted">Power draw</span>
            <Zap size={18} />
          </div>
          <div className="stat">
            {snap.power_w != null ? `${Number(snap.power_w).toFixed(1)} W` : "—"}
          </div>
          <small>
            Today {fmtEnergy(snap.today_wh)} · Month {fmtEnergy(snap.month_wh)}
          </small>
        </div>

        <div className="card meter">
          <div className="between">
            <span className="muted">Timer</span>
            <Clock3 size={18} />
          </div>
          <div className="stat">
            {runLeft
              ? runLeft
              : minLeft
                ? minLeft
                : pauseLeft
                  ? pauseLeft
                  : coolLeft
                    ? coolLeft
                    : "Ready"}
          </div>
          <small>
            {runLeft
              ? `Turns off at ${when(snap.run_until, tz)}`
              : minLeft
                ? `Minimum run until ${when(snap.min_on_until, tz)}`
                : pauseLeft
                  ? `Auto resumes ${when(snap.auto_paused_until, tz)}`
                  : coolLeft
                    ? `Compressor cooldown`
                    : `Min run ${Math.round(snap.min_on_sec / 3600)}h`}
          </small>
        </div>

        <div className="card meter">
          <div className="between">
            <span className="muted">Rule</span>
            <SlidersHorizontal size={18} />
          </div>
          <div className="stat">
            &gt;{snap.on_above_c}° / ≤{snap.off_at_or_below_c}°
          </div>
          <small>
            On above {snap.on_above_c} °C · Off at ≤ {snap.off_at_or_below_c} °C
          </small>
        </div>
      </div>

      <p>{snap.reason}</p>

      <div className="row">
        {operator(data) && snap.can_control && (
          <>
            <Action
              className={snap.on ? "" : "primary"}
              run={() => send("on")}
            >
              Turn on
            </Action>
            {snap.can_run_timer && (
              <button
                type="button"
                className={showTimer ? "primary" : ""}
                onClick={() => setShowTimer((v) => !v)}
              >
                Turn on for…
              </button>
            )}
            <Action
              className={snap.on ? "danger" : ""}
              run={() => send("off")}
            >
              Turn off
            </Action>
            <Action
              className={
                snap.mode === "auto" && !pauseLeft ? "primary" : ""
              }
              run={() => send("auto")}
            >
              Auto
            </Action>
          </>
        )}
        {admin(data) && snap.can_configure && (
          <button
            type="button"
            onClick={() => {
              setRuleDraft({
                on_above_c: snap.on_above_c,
                off_at_or_below_c: snap.off_at_or_below_c,
                min_on_h: Math.round((snap.min_on_sec ?? 14400) / 3600),
                auto_armed: !!snap.auto_armed,
              });
              setShowRule((v) => !v);
            }}
          >
            Rule settings
          </button>
        )}
        {admin(data) && onEdit && (
          <button type="button" onClick={onEdit}>
            Configure
          </button>
        )}
      </div>

      {showTimer && operator(data) && snap.can_run_timer && (
        <div className="item stack" aria-label="Timed run">
          <strong>Turn on for…</strong>
          <div className="row">
            {timerHours.map((h) => {
              const endClock = fmtClock(Date.now() + h * 3600_000, tz);
              return (
                <Action
                  key={h}
                  run={() => send("on", h * 3600)}
                >
                  {h}h · off {endClock}
                </Action>
              );
            })}
          </div>
          <small>
            Ends at the chosen time (wins over the{" "}
            {Math.round(snap.min_on_sec / 3600)} h minimum). Stays on if rack
            air is still above {snap.on_above_c} °C with automatic on.
          </small>
        </div>
      )}

      {showRule && admin(data) && snap.can_configure && (
        <Form
          className="item stack"
          submit={async () => {
            if (
              ruleDraft.auto_armed &&
              !snap.auto_armed &&
              !confirm(
                `Enable automatic cooling for ${snap.name}? It will turn on above ${ruleDraft.on_above_c} °C.`,
              )
            ) {
              return;
            }
            await api(
              `climate/${encodeURIComponent(snap.id)}/rule`,
              {
                on_above_c: ruleDraft.on_above_c,
                off_at_or_below_c: ruleDraft.off_at_or_below_c,
                min_on_sec: Math.round(ruleDraft.min_on_h * 3600),
                auto_armed: ruleDraft.auto_armed,
              },
              false,
              "PUT",
            );
            setShowRule(false);
            refresh();
            notify("Cooler rule saved");
          }}
        >
          <strong>Rule settings</strong>
          <label className="check">
            <input
              type="checkbox"
              checked={ruleDraft.auto_armed}
              onChange={(e) =>
                setRuleDraft({ ...ruleDraft, auto_armed: e.target.checked })
              }
            />
            Automatic cooling (turns on above {ruleDraft.on_above_c} °C)
          </label>
          <div className="grid">
            <label>
              Turn on above (°C)
              <input
                type="number"
                step="0.5"
                min={10}
                max={60}
                required
                value={ruleDraft.on_above_c}
                onChange={(e) =>
                  setRuleDraft({
                    ...ruleDraft,
                    on_above_c: e.target.valueAsNumber,
                  })
                }
              />
            </label>
            <label>
              Turn off at or below (°C)
              <input
                type="number"
                step="0.5"
                min={5}
                max={55}
                required
                value={ruleDraft.off_at_or_below_c}
                onChange={(e) =>
                  setRuleDraft({
                    ...ruleDraft,
                    off_at_or_below_c: e.target.valueAsNumber,
                  })
                }
              />
            </label>
            <label>
              Minimum run time (hours)
              <input
                type="number"
                min={0}
                max={24}
                required
                value={ruleDraft.min_on_h}
                onChange={(e) =>
                  setRuleDraft({
                    ...ruleDraft,
                    min_on_h: e.target.valueAsNumber,
                  })
                }
              />
            </label>
          </div>
          <div className="row">
            <button className="primary">Save rule</button>
            <button type="button" onClick={() => setShowRule(false)}>
              Cancel
            </button>
          </div>
        </Form>
      )}

      <small>
        Manual On starts a {Math.round(snap.min_on_sec / 3600)} h minimum run,
        then hands back to automatic control. Manual Off turns off immediately
        and pauses automatic control for{" "}
        {Math.round((snap.manual_pause_sec || 14400) / 3600)} h. Coolers are
        never switched by rack shutdown or outage plans.
      </small>
    </section>
  );
}

function CoolerForm({
  initial,
  isNew,
  done,
}: {
  initial: any;
  isNew: boolean;
  done: () => void;
}) {
  const [dev, setDev] = useState({ ...emptyDevice, ...initial });
  const [username, setUser] = useState("");
  const [password, setPass] = useState("");
  const [probe, setProbe] = useState<any>();
  const [tempTest, setTempTest] = useState<any>();

  const minOnH = Math.round((dev.min_on_sec ?? 14400) / 3600);
  const minOffM = Math.round((dev.min_off_sec ?? 600) / 60);
  const pauseH = Math.round((dev.manual_pause_sec ?? 14400) / 3600);
  const staleM = Math.round((dev.temp_stale_sec ?? 2400) / 60);

  return (
    <section className="card stack">
      <h2>{isNew ? "Add cooler" : `Configure ${initial.name}`}</h2>
      <Form
        submit={async () => {
          let confirm = "";
          if (dev.auto_armed && !initial.auto_armed) {
            if (
              prompt(
                "This lets RackPilot switch this cooler automatically when the master switch is armed. Type ARM to confirm.",
              ) !== "ARM"
            ) {
              throw Error("Arming cancelled.");
            }
            confirm = "ARM";
          }
          await api("climate/save", {
            device: dev,
            username,
            password,
            confirm,
          });
          notify("Saved " + dev.name);
          done();
        }}
      >
        <div className="grid">
          <label>
            Cooler name
            <input
              required
              value={dev.name}
              onChange={(e) => setDev({ ...dev, name: e.target.value })}
            />
          </label>
          <label>
            Tapo plug IP address
            <input
              required
              placeholder="e.g. 192.0.2.50"
              value={dev.host}
              onChange={(e) => setDev({ ...dev, host: e.target.value })}
            />
          </label>
          <label>
            Tapo account email
            <input
              type="email"
              placeholder={isNew ? "you@example.invalid" : "Leave blank to keep saved"}
              value={username}
              onChange={(e) => setUser(e.target.value)}
            />
          </label>
          <label>
            Tapo account password
            <input
              type="password"
              placeholder={isNew ? "Tapo app password" : "Leave blank to keep saved"}
              value={password}
              onChange={(e) => setPass(e.target.value)}
            />
          </label>
        </div>

        <div className="row">
          <Action
            run={async () => {
              const r = await api("climate/connect", {
                id: dev.id,
                host: dev.host,
                username,
                password,
              });
              setProbe(r);
              notify(`Connected ${r.model} (${r.nickname || "unnamed"})`);
            }}
          >
            Check plug (read-only)
          </Action>
          {probe && (
            <span className="badge good">
              {probe.model} · “{probe.nickname || "unnamed"}” ·{" "}
              {probe.on ? "on" : "off"}
              {probe.power_w != null ? ` · ${probe.power_w} W` : ""}
            </span>
          )}
        </div>

        <div className="grid">
          <label>
            Turn on above (°C)
            <input
              type="number"
              step="0.5"
              min={10}
              max={60}
              required
              value={dev.on_above_c}
              onChange={(e) =>
                setDev({ ...dev, on_above_c: e.target.valueAsNumber })
              }
            />
          </label>
          <label>
            Turn off at or below (°C)
            <input
              type="number"
              step="0.5"
              min={5}
              max={55}
              required
              value={dev.off_at_or_below_c}
              onChange={(e) =>
                setDev({ ...dev, off_at_or_below_c: e.target.valueAsNumber })
              }
            />
          </label>
          <label>
            Minimum run time (hours)
            <input
              type="number"
              min={0}
              max={24}
              required
              value={minOnH}
              onChange={(e) =>
                setDev({ ...dev, min_on_sec: e.target.valueAsNumber * 3600 })
              }
            />
          </label>
        </div>

        <label className="check">
          <input
            type="checkbox"
            checked={!!dev.auto_armed}
            onChange={(e) => setDev({ ...dev, auto_armed: e.target.checked })}
          />
          Arm automatic temperature control (requires typing ARM and the master
          switch)
        </label>

        <details className="advanced">
          <summary>Advanced</summary>
          <div className="stack">
            <div className="grid">
              <label>
                Local temperature sensor URL
                <input
                  value={dev.temp_url}
                  onChange={(e) => setDev({ ...dev, temp_url: e.target.value })}
                />
              </label>
              <label>
                Device ID (API slug)
                <input
                  disabled={!isNew}
                  placeholder="coolzy"
                  value={dev.id}
                  onChange={(e) => setDev({ ...dev, id: e.target.value })}
                />
              </label>
            </div>
            <div className="row">
              <Action
                run={async () => {
                  const r = await api("climate/test-temp", {
                    temp_url: dev.temp_url,
                  });
                  setTempTest(r);
                  notify(`Sensor read ${r.temperature_c} °C`);
                }}
              >
                Test temperature sensor
              </Action>
              {tempTest && (
                <span className="badge good">
                  {tempTest.temperature_c} °C · observed{" "}
                  {ago(tempTest.observed_at)}
                </span>
              )}
            </div>
            <div className="grid">
              <label>
                Compressor cooldown after off (min)
                <input
                  type="number"
                  min={0}
                  max={120}
                  value={minOffM}
                  onChange={(e) =>
                    setDev({ ...dev, min_off_sec: e.target.valueAsNumber * 60 })
                  }
                />
              </label>
              <label>
                Manual-off pause (hours)
                <input
                  type="number"
                  min={0}
                  max={24}
                  value={pauseH}
                  onChange={(e) =>
                    setDev({
                      ...dev,
                      manual_pause_sec: e.target.valueAsNumber * 3600,
                    })
                  }
                />
              </label>
              <label>
                Stale reading timeout (min)
                <input
                  type="number"
                  min={1}
                  max={240}
                  value={staleM}
                  onChange={(e) =>
                    setDev({
                      ...dev,
                      temp_stale_sec: e.target.valueAsNumber * 60,
                    })
                  }
                />
              </label>
              <label>
                Low-draw warning below (W)
                <input
                  type="number"
                  step="1"
                  min={0}
                  max={500}
                  value={dev.low_draw_w}
                  onChange={(e) =>
                    setDev({ ...dev, low_draw_w: e.target.valueAsNumber })
                  }
                />
              </label>
              <label>
                Low-draw warning delay (min)
                <input
                  type="number"
                  min={1}
                  max={60}
                  value={dev.low_draw_min}
                  onChange={(e) =>
                    setDev({ ...dev, low_draw_min: e.target.valueAsNumber })
                  }
                />
              </label>
            </div>
          </div>
        </details>

        <div className="row">
          <button className="primary">Save cooler</button>
          <button type="button" onClick={done}>
            Cancel
          </button>
          {!isNew && (
            <Action
              className="danger"
              question={`Remove cooler ${initial.name}?`}
              run={async () => {
                await api("climate/delete", { id: initial.id });
                notify("Removed " + initial.name);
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

function ServiceTokens({ data, refresh }: Props) {
  const [scope, setScope] = useState("climate");
  const [name, setName] = useState("");
  const app = scope === "climate" ? "RackLume" : "Home Assistant";
  const [created, setCreated] = useState<string>("");
  const [copied, setCopied] = useState(false);
  const tokens: any[] = data.tokens || [];

  if (!admin(data)) return null;
  if (data.demo) {
    return (
      <section className="card stack">
        <h2>
          <KeyRound size={18} /> Service tokens
        </h2>
        <p>
          Scoped API tokens (for RackLume climate status and on/off/auto
          control) require a live controller.
        </p>
      </section>
    );
  }

  return (
    <section className="card stack" aria-label="Service tokens">
      <h2>
        <KeyRound size={18} /> Service tokens (RackLume, Home Assistant)
      </h2>
      <p>
        A revocable token for another app. Both kinds read the cooler, turn it on
        or off, set it to automatic and change its rule. A Home Assistant token
        also reads the rack status: servers, UPS, the next shutdown and the
        next start. Neither can shut down, start or schedule anything, or
        read settings.
      </p>
      <div className="row">
        <select
          aria-label="Service token for"
          value={scope}
          onChange={(e) => setScope(e.target.value)}
        >
          <option value="climate">RackLume</option>
          <option value="home-assistant">Home Assistant</option>
        </select>
        <input
          aria-label="Service token name"
          placeholder={app}
          value={name}
          onChange={(e) => setName(e.target.value)}
        />
        <Action
          className="primary"
          run={async () => {
            const r = await api("tokens", {
              action: "create",
              name: name.trim() || app,
              scope,
            });
            setCreated(r.token);
            setCopied(false);
            refresh();
            notify("Service token created");
          }}
        >
          Create token
        </Action>
      </div>
      {created && (
        <div className="notice good stack">
          <strong>Copy this token now — it will not be shown again:</strong>
          <div className="row">
            <code>{created}</code>
            <button
              type="button"
              className="small"
              onClick={async () => {
                await navigator.clipboard?.writeText(created);
                setCopied(true);
              }}
            >
              {copied ? <Check size={14} /> : <Copy size={14} />}
              {copied ? "Copied" : "Copy"}
            </button>
          </div>
        </div>
      )}
      {tokens.map((t) => (
        <div className="between item" key={t.id}>
          <div>
            <strong>{t.name}</strong>{" "}
            <span className="badge">{t.scope}</span>
            <br />
            <small>
              Created {when(new Date(t.created_at).toISOString())} by{" "}
              {t.created_by} · last used {agoMs(t.last_seen)}
            </small>
          </div>
          <Action
            className="danger"
            question={`Revoke service token ${t.name}?`}
            run={async () => {
              await api("tokens", { action: "revoke", id: t.id });
              refresh();
              notify("Token revoked");
            }}
          >
            Revoke
          </Action>
        </div>
      ))}
      {!tokens.length && <small>No service tokens created.</small>}
    </section>
  );
}

export function CoolerSummary({ data }: { data: any }) {
  const list: any[] = data.climate || [];
  if (!list.length) return null;
  return (
    <>
      {list.map((c) => (
        <div className="between item" key={c.id}>
          <a href="#climate" className="row">
            <Snowflake size={16} />
            <strong>{c.name}</strong>
            <small>
              {c.temperature_c != null
                ? `${Number(c.temperature_c).toFixed(1)} °C`
                : "no temp"}
              {c.power_w != null ? ` · ${Number(c.power_w).toFixed(0)} W` : ""}
            </small>
          </a>
          <span
            className={
              "badge " +
              (!c.reachable
                ? "bad"
                : c.health === "warning"
                  ? "warn"
                  : c.on
                    ? "good"
                    : "")
            }
          >
            {!c.reachable ? "Unreachable" : c.on ? "On" : "Off"}
          </span>
        </div>
      ))}
    </>
  );
}

export default function Climate({ data, refresh }: Props) {
  const [editing, setEditing] = useState<any | null>(null);
  const [isNew, setIsNew] = useState(false);
  const snaps: any[] = data.climate || [];
  const configs: any[] = data.climate_configs || [];

  return (
    <div className="simpleWidth stack">
      {!snaps.length && !editing && (
        <section className="card stack">
          <h2>
            <Snowflake size={19} /> Rack cooling
          </h2>
          <p>
            Control a standalone cooler on a Tapo smart plug using the local
            rack air temperature sensor. Coolers stay completely separate from
            rack shutdown and outage plans.
          </p>
          {admin(data) && (
            <div className="row">
              <button
                className="primary"
                onClick={() => {
                  setIsNew(true);
                  setEditing(emptyDevice);
                }}
              >
                <Plus size={16} /> Add cooler
              </button>
            </div>
          )}
        </section>
      )}

      {snaps.map((snap) => {
        const cfg = configs.find((c) => c.id === snap.id);
        return (
          <CoolerCard
            key={snap.id}
            snap={snap}
            cfg={cfg}
            data={data}
            refresh={refresh}
            onEdit={
              admin(data)
                ? () => {
                    setIsNew(false);
                    setEditing(cfg || { ...emptyDevice, ...snap });
                  }
                : undefined
            }
          />
        );
      })}

      {admin(data) && snaps.length > 0 && !editing && (
        <div className="row">
          <button
            type="button"
            onClick={() => {
              setIsNew(true);
              setEditing(emptyDevice);
            }}
          >
            <Plus size={16} /> Add another cooler
          </button>
        </div>
      )}

      {editing && (
        <CoolerForm
          initial={editing}
          isNew={isNew}
          done={() => {
            setEditing(null);
            refresh();
          }}
        />
      )}

      <ServiceTokens data={data} refresh={refresh} />
    </div>
  );
}
