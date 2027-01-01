import { useState } from "react";
import { Timer, Server } from "lucide-react";
import { api, notify, operator, type Props } from "./shared";
import { Action, Badge, when } from "./ui";
import { currentState, failureReason, remainingDelay } from "./routine";
import { Form, save } from "./ui";
import { CoolerSummary } from "./Climate";

function GuestStatus({ data, guests }: { data: any; guests: any[] }) {
  const readings = guests.map((g) => ({
    ...g,
    state: currentState(data, g.id),
  }));
  const stopped = readings.filter((g) => g.state === "off");
  const running = readings.filter((g) =>
    ["on", "ready"].includes(g.state),
  ).length;
  const unknown = guests.length - running - stopped.length;
  return (
    <details>
      <summary>
        {running} running · {stopped.length} stopped
        {unknown > 0 && " · " + unknown + " unconfirmed"}
      </summary>
      {readings.map((g) => (
        <div className="between item" key={g.id}>
          <span>
            {g.vmid} · {g.name}
          </span>
          <Badge value={g.state} />
        </div>
      ))}
    </details>
  );
}

// What the next shutdown would do, and what would hold it up.
function NextCheck({ data, rule, refresh }: Props & { rule: any }) {
  const zone = rule.timezone || data.settings["general.timezone"];
  const check = data.checks?.[rule.id];
  const problems = check?.blockers ?? [];
  return (
    <div
      className={"notice stack" + (problems.length ? " warn" : "")}
      aria-label="Next shutdown check"
    >
      <div className="between">
        <strong>
          {!check
            ? "Not checked yet"
            : problems.length
              ? problems.length +
                (problems.length === 1 ? " problem" : " problems") +
                " before the next shutdown"
              : "Ready for the next shutdown"}
        </strong>
        {operator(data) && (
          <Action
            run={async () => {
              await api("check", { schedule: rule.id });
              refresh();
            }}
          >
            Check now
          </Action>
        )}
      </div>
      {problems.map((b: any, i: number) => (
        <p key={i}>
          <strong>
            {b.name}
            {b.vmid ? " (ID " + b.vmid + ")" : ""}
          </strong>{" "}
          {b.reason}.
          {b.hosts?.length > 0 && " Would stay on: " + b.hosts.join(", ") + "."}
          {b.action && " To fix: " + b.action + "."}
        </p>
      ))}
      {check && (
        <small>
          {check.systems.length} systems turn off
          {check.excluded.length > 0 &&
            " · " + check.excluded.length + " left out"}{" "}
          · checked {when(check.checked_at, zone)}
        </small>
      )}
      {check?.changes?.length > 0 && <small>{check.changes.join(" · ")}</small>}
    </div>
  );
}

export function DirectRoutine({ data, rule, refresh }: Props & { rule: any }) {
  const [editing, edit] = useState(false);
  const zone = rule.timezone || data.settings["general.timezone"];
  const jobs = data.jobs.filter(
    (j: any) => j.meta?.schedule_id === rule.id && !j.dry_run,
  );
  const pending = jobs.find(
    (j: any) =>
      !j.meta.test_run && j.kind === "shutdown" && j.state === "pending",
  );
  const last = jobs.find(
    (j: any) => j.kind === "shutdown" && j.state !== "pending",
  );
  const busy = jobs.some((j: any) =>
    ["pending", "running", "blocked"].includes(j.state),
  );
  const problem = last && ["failed", "blocked", "aborted"].includes(last.state);
  function decision(action: string, label: string) {
    return (
      <Action
        question={label + " for this shutdown?"}
        run={async () => {
          await api("job", {
            id: pending.id,
            action,
            minutes: action === "delay" ? 120 : undefined,
          });
          refresh();
          notify(
            action === "delay"
              ? "Shutdown delayed by two hours"
              : "Shutdown skipped",
          );
        }}
      >
        {label}
      </Action>
    );
  }
  const hosts = data.systems.filter((s: any) =>
    rule.targets.systems?.includes(s.id),
  );
  const live = data.settings["automation.armed"] && rule.armed && rule.enabled;
  const upcoming = data.upcoming.find(
    (o: any) => o.schedule_id === rule.id && !o.skipped,
  );
  const domains = data.domains.filter((d: any) =>
    hosts.some((s: any) => s.domain_id === d.id),
  );
  return (
    <>
      <section className="card stack">
        <div className="between">
          <h2>{rule.name}</h2>
          <span className={"badge " + (live ? "good" : "warn")}>
            {live ? "Live" : "Practice only"}
          </span>
        </div>
        {editing && !busy ? (
          <RoutineTimes
            key={rule.id}
            rule={rule}
            done={() => {
              edit(false);
              refresh();
            }}
          />
        ) : (
          <div className="grid">
            <div>
              Shut down<div className="stat">{rule.shutdown_at}</div>
            </div>
            <div>
              Start again
              <div className="stat">
                {rule.start_enabled ? rule.start_at : "Disabled"}
              </div>
            </div>
          </div>
        )}
        {pending ? (
          <div className="notice warn stack">
            <strong>Shutdown at {when(pending.not_before, zone)}</strong>
            <span>
              {live ? "Runs automatically." : "Automation is off."}
              {rule.start_enabled &&
                " Skipping also cancels the paired startup."}
            </span>
            {operator(data) && (
              <div className="row">
                {decision("skip", "Skip tonight")}
                {remainingDelay(data, pending) >= 120 &&
                  decision("delay", "Delay 2 hours")}
              </div>
            )}
          </div>
        ) : (
          <div>
            <p>
              {rule.days.every(Boolean) ? "Every day" : "Selected days"} ·{" "}
              {zone}
            </p>
            {upcoming && (
              <p>
                Next {upcoming.kind} · {when(upcoming.at, zone)}
                {upcoming.planned &&
                  (upcoming.early ? " · early" : " · delayed")}
              </p>
            )}
            {live && upcoming?.kind === "shutdown" && rule.warning_min > 0 && (
              <small>
                Skip or delay from {when(upcoming.warn_at, zone)}. No
                confirmation needed to run.
              </small>
            )}
          </div>
        )}
        {live && <NextCheck data={data} rule={rule} refresh={refresh} />}
        {problem && (
          <div className="notice warn">
            <strong>
              {last.meta.test_run ? "Last test" : "Last shutdown"} ·{" "}
              {last.state} · {when(last.created_at, zone)}
            </strong>
            <p>{failureReason(last)}</p>
            <a href="#activity">View details</a>
          </div>
        )}
        <h3>Current status</h3>
        {hosts.map((s: any) => {
          const start = s.methods?.find((m: any) => m.roles.includes("start"));
          const guests = data.systems.filter((g: any) => g.parent_id === s.id);
          return (
            <div className="item stack" key={s.id}>
              <div className="between">
                <div>
                  <strong className="row">
                    <Server size={16} />
                    {s.name}
                  </strong>
                  <small>
                    Start via{" "}
                    {start?.type === "arduino_relay"
                      ? "Arduino D" + start.params?.pin
                      : start?.type === "ipmi"
                        ? "iLO / IPMI"
                        : start?.type || "unconfigured"}
                    {" · "}
                    {Math.ceil(s.start_timeout_sec / 60)} min to boot
                  </small>
                </div>
                <Badge value={currentState(data, s.id)} />
              </div>
              {guests.length > 0 && <GuestStatus data={data} guests={guests} />}
            </div>
          );
        })}
        {data.settings["automation.independent_host_start"] && (
          <small>
            Hosts start independently.
            {data.settings["automation.guest_boot_grace_sec"] === 0 &&
              " Proxmox starts guests marked Start at boot."}
          </small>
        )}
        {domains.map((d: any) => (
          <div className="between" key={d.id}>
            <a href="#outage">{d.name} · outage protection</a>
            <span className="badge">
              {data.settings["automation.armed"] && d.outage_armed
                ? "Armed"
                : "Off"}
            </span>
          </div>
        ))}
        <CoolerSummary data={data} />
        <div className="row">
          {live &&
            rule.start_enabled &&
            !rule.block_if_warning_undelivered &&
            !busy && (
              <a
                className="button primary"
                href={`#test-run?schedule=${encodeURIComponent(rule.id)}`}
              >
                <Timer size={16} />
                10-minute test
              </a>
            )}
          {!busy && !editing && rule.start_enabled && (
            <button onClick={() => edit(true)}>Edit times</button>
          )}
          <a href="#activity">Activity</a>
        </div>
        <details>
          <summary>Advanced</summary>
          <div className="row">
            <a href="#schedules">Schedules and exceptions</a>
            <a href="#systems">Host settings</a>
            <a href="#notifications">Notifications</a>
          </div>
        </details>
      </section>
    </>
  );
}

function RoutineTimes({ rule, done }: { rule: any; done: () => void }) {
  const [down, setDown] = useState(rule.shutdown_at);
  const [up, setUp] = useState(rule.start_at);
  const [warning, setWarning] = useState<number | "">(rule.warning_min);
  return (
    <Form
      submit={async () => {
        if (down === up)
          throw Error("Choose different shutdown and startup times.");
        await save("schedule", {
          ...rule,
          shutdown_at: down,
          start_at: up,
          warning_min: warning,
        });
        done();
      }}
    >
      <div className="grid">
        <label>
          Shut down at
          <input
            type="time"
            required
            value={down}
            onChange={(e) => setDown(e.target.value)}
          />
        </label>
        <label>
          Start again at
          <input
            type="time"
            required
            value={up}
            onChange={(e) => setUp(e.target.value)}
          />
        </label>
        <label>
          Warn me before shutdown (minutes)
          <input
            type="number"
            min={0}
            max={240}
            required
            value={warning}
            onChange={(e) =>
              setWarning(e.target.value === "" ? "" : e.target.valueAsNumber)
            }
          />
        </label>
      </div>
      <div className="row">
        <button className="primary">Save times</button>
        <button type="button" onClick={done}>
          Cancel
        </button>
      </div>
    </Form>
  );
}
