import { PlugRoutine } from "./PlugRoutine";
import { DirectRoutine } from "./NightRoutine";
import { useState } from "react";
import { Plus, Smartphone } from "lucide-react";
import { type Props } from "./shared";
import { Outlet } from "./Power";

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
    rules.find((s: any) => s.enabled && s.armed) ||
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
        <div className="row">
          <a className="button" href="#phones">
            <Smartphone size={16} />
            Phone app
          </a>
          <a className="button" href="#add">
            <Plus size={16} />
            Add host
          </a>
        </div>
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
          <DirectRoutine data={data} refresh={refresh} rule={rule} />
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
        <PlugRoutine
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
