import { useState } from "react";
import { Timer, Server } from "lucide-react";
import { api, type Props } from "./shared";
import { Action, Badge, when } from "./ui";
import { Plan } from "./Activity";

export function DirectRoutine({ data, rule }: { data: any; rule: any }) {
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
        <p>
          {rule.days.every(Boolean) ? "Every day" : "Selected days"} ·{" "}
          {rule.timezone || data.settings["general.timezone"]}
          {upcoming &&
            " · Next " +
              upcoming.kind +
              " " +
              when(
                upcoming.at,
                rule.timezone || data.settings["general.timezone"],
              )}
        </p>
        <small>Graceful shutdown only. No plug switching.</small>
        {data.settings["automation.independent_host_start"] && (
          <p>Hosts start independently. Each has its own boot timer.</p>
        )}
        {hosts.map((s: any) => {
          const start = s.methods?.find((m: any) => m.roles.includes("start"));
          const n = data.systems.filter(
            (g: any) => g.parent_id === s.id,
          ).length;
          return (
            <div className="between item" key={s.id}>
              <div>
                <strong className="row">
                  <Server size={16} />
                  {s.name}
                  {n > 0 && data.settings["automation.guest_boot_grace_sec"] !== 0 ? " + " + n + " guests" : ""}
                </strong>
                <small>
                  Start via{" "}
                  {start?.type === "arduino_relay"
                    ? "Arduino D" + start.params?.pin
                    : start?.type === "ipmi"
                      ? "iLO / IPMI"
                      : start?.type || "unconfigured"}
                  {" · "}{Math.ceil(s.start_timeout_sec / 60)} min to boot
                </small>
                {n > 0 && data.settings["automation.guest_boot_grace_sec"] === 0 &&
                  <p className="muted">Proxmox starts guests marked Start at boot.</p>}
              </div>
              <Badge value={data.observations[s.id]?.state} />
            </div>
          );
        })}
        {domains.map((d: any) => (
          <div className="between" key={d.id}>
            <span>{d.name} · outage protection</span>
            <span className="badge">
              {data.settings["automation.armed"] && d.outage_armed
                ? "Armed"
                : "Off"}
            </span>
          </div>
        ))}
        <div className="row">
          <a className="button primary" href="#test-run">
            <Timer size={16} />
            10-minute test
          </a>
          <a href="#schedules">Edit schedule</a>
          <a href="#activity">Activity</a>
        </div>
      </section>
    </>
  );
}

export default function TestRun({ data, refresh }: Props) {
  const eligible = data.schedules.filter(
    (s: any) => s.enabled && s.armed && s.start_enabled && !s.outlet_cut,
  );
  const [selected, pick] = useState(""),
    [review, setReview] = useState<any>(),
    [confirm, type] = useState(""),
    [submitted, mark] = useState<any>();
  const schedule = eligible.find((s: any) => s.id === selected) || eligible[0];
  const jobs = data.jobs.filter((j: any) => j.meta?.test_run);
  const latest = submitted && !jobs.some((j: any) => j.id === submitted.id)
    ? submitted
    : jobs[0];
  const down = latest?.kind === "startup"
    ? jobs.find((j: any) => j.id === latest.meta.parent_job_id)
    : latest;
  const failed = down?.state === "failed";
  const blockers = down?.steps?.filter((s: any) =>
    ["blocked", "failed", "unknown"].includes(s.state) && !s.blocked_by,
  ).map((s: any) => s.name) ?? [];
  const active =
    latest && ["pending", "running", "blocked"].includes(latest.state);
  const live = data.settings["automation.armed"] && schedule;
  const submit = async (mode: string) => {
    const r = await api("test-run", { mode, schedule: schedule.id, confirm });
    type("");
    if (mode === "preview") setReview({ ...r, id: schedule.id });
    else {
      mark(r);
      setReview(undefined);
      refresh();
    }
  };
  return (
    <div className="simpleWidth stack">
      {latest && (
        <section className="card stack" aria-label="Test status">
          <div className="between">
            <h2>{failed ? "Shutdown failed" : latest.kind === "startup" ? "Automatic startup" : "Test shutdown"}</h2>
            <Badge value={failed ? "failed" : latest.state} />
          </div>
          <small>{when(down?.created_at ?? latest.created_at, data.settings["general.timezone"])}</small>
          {failed && (
            <div className="notice warn">
              {blockers.length > 0 && <p>Could not stop {blockers.join(", ")}.</p>}
              {latest.kind === "startup" ? (
                <div className="row">Early recovery <Badge value={latest.state} /></div>
              ) : "Check Activity for the recovery status."}
            </div>
          )}
          {latest?.state === "pending" && (
            <p>
              {latest.kind === "startup" ? "Automatic startup" : "Shutdown"} at{" "}
              {when(latest.not_before, data.settings["general.timezone"])}
            </p>
          )}
          {latest?.kind === "shutdown" && latest.state === "completed" && (
            <p>
              Startup is due ten minutes after shutdown. The controller will
              check mains power first.
            </p>
          )}
          <div className="row">
            <a href="#activity">{active ? "View progress" : "View details"}</a>
            {latest?.state === "pending" && latest.kind === "shutdown" && (
              <Action
                run={async () => {
                  await api("job", { id: latest.id, action: "cancel" });
                  mark(undefined);
                  refresh();
                }}
              >
                Cancel test
              </Action>
            )}
          </div>
        </section>
      )}
      {!active && (
        <section className="card stack">
          <h2>10-minute shutdown test</h2>
          <p>
            This is a live shutdown. Network services and this session may
            disconnect. Keep RackPilot, the UPS monitor and network on separate
            power.
          </p>
          <ol>
            <li>One minute to cancel before shutdown begins.</li>
            <li>
              Stop running guests and hosts gracefully. Leave the outlets alone.
            </li>
            <li>
              Wait ten minutes after shutdown finishes, then start the {data.settings["automation.guest_boot_grace_sec"] === 0 ? "hosts" : "systems"} the test stopped. Boot time is additional.
            </li>
          </ol>
          {data.settings["automation.guest_boot_grace_sec"] === 0 && (
            <p>Proxmox handles guest startup. If the host stays on after a failed shutdown, stopped guests stay off.</p>
          )}
          <small>
            If shutdown fails, RackPilot tries to restore successfully stopped
            systems early. Disarming or changing the schedule or devices can
            prevent automatic startup.
          </small>
          {!live ? (
            <div className="notice warn">
              Arm the master switch and a <a href="#schedules">schedule</a> with
              startup enabled and outlet switching disabled first.
            </div>
          ) : (
            <>
              {eligible.length > 1 ? (
                <label>
                  Schedule
                  <select
                    value={schedule.id}
                    onChange={(e) => {
                      pick(e.target.value);
                      setReview(undefined);
                      type("");
                    }}
                  >
                    {eligible.map((s: any) => (
                      <option key={s.id} value={s.id}>
                        {s.name}
                      </option>
                    ))}
                  </select>
                </label>
              ) : (
                <strong>{schedule.name}</strong>
              )}
              <Action run={() => submit("preview")}>Check before test</Action>
              {review?.id === schedule.id && (
                <>
                  <div className="notice warn">
                    {review.running.length} running systems including guests.
                    Save open work first.
                  </div>
                  <details>
                    <summary>Review shutdown order</summary>
                    <Plan plan={review.plan} />
                  </details>
                  {review.startup && (
                    <details open>
                      <summary>Startup · {review.startup.steps.length} systems</summary>
                      <Plan plan={review.startup} />
                    </details>
                  )}
                  <label>
                    Type TEST to confirm a real shutdown
                    <input
                      autoComplete="off"
                      value={confirm}
                      onChange={(e) => type(e.target.value)}
                    />
                  </label>
                  <Action
                    className="danger"
                    disabled={confirm !== "TEST"}
                    run={() => submit("start")}
                  >
                    Start live test
                  </Action>
                </>
              )}
            </>
          )}
        </section>
      )}
    </div>
  );
}
