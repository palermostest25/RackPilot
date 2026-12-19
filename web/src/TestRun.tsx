import { useState } from "react";
import { api, type Props } from "./shared";
import { Action, Badge, when } from "./ui";
import { Plan } from "./Activity";
import { emptyWake, failureReason } from "./routine";
export default function TestRun({ data, refresh }: Props) {
  const eligible = data.schedules.filter(
    (s: any) =>
      s.enabled &&
      s.armed &&
      s.start_enabled &&
      !s.outlet_cut &&
      !s.block_if_warning_undelivered,
  );
  const [selected, pick] = useState(
      () =>
        new URLSearchParams(location.hash.split("?")[1]).get("schedule") || "",
    ),
    [review, setReview] = useState<any>(),
    [confirm, type] = useState(""),
    [submitted, mark] = useState<any>();
  const schedule = selected
    ? eligible.find((s: any) => s.id === selected)
    : eligible[0];
  const jobs = data.jobs.filter((j: any) => j.meta?.test_run);
  const latest =
    submitted && !jobs.some((j: any) => j.id === submitted.id)
      ? submitted
      : jobs[0];
  const down =
    latest?.kind === "startup"
      ? jobs.find((j: any) => j.id === latest.meta.parent_job_id)
      : latest;
  const failed = down?.state === "failed";
  const blockers =
    down?.steps
      ?.filter(
        (s: any) =>
          ["blocked", "failed", "unknown"].includes(s.state) && !s.blocked_by,
      )
      .map((s: any) => s.name) ?? [];
  const active =
    latest && ["pending", "running", "blocked"].includes(latest.state);
  const live = data.settings["automation.armed"] && schedule;
  const submit = async (mode: string) => {
    if (mode === "preview") {
      setReview(undefined);
      type("");
    }
    const r = await api("test-run", { mode, schedule: schedule.id, confirm });
    type("");
    if (mode === "preview")
      setReview({ ...r, schedule: JSON.stringify(schedule) });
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
            <h2>
              {failed
                ? "Shutdown failed"
                : latest.kind === "startup"
                  ? "Automatic startup"
                  : "Test shutdown"}
            </h2>
            <Badge value={failed ? "failed" : latest.state} />
          </div>
          <small>
            {when(
              down?.created_at ?? latest.created_at,
              data.settings["general.timezone"],
            )}
          </small>
          {failed && (
            <div className="notice warn">
              {blockers.length > 0 && (
                <p>Could not stop {blockers.join(", ")}.</p>
              )}
              {failureReason(down) && <p>{failureReason(down)}</p>}
              {latest.kind === "startup" ? (
                emptyWake(latest) ? (
                  <p>
                    No recovery commands were issued. Check the guest states.
                  </p>
                ) : (
                  <div className="row">
                    Early recovery <Badge value={latest.state} />
                  </div>
                )
              ) : (
                "Check Activity for the recovery status."
              )}
            </div>
          )}
          {latest?.state === "aborted" && <p>{latest.summary}</p>}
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
            Save your work. You have one minute to cancel. Services go offline
            during shutdown and boot.
          </p>
          <p>
            After ten minutes off, RackPilot starts the hosts.{" "}
            {data.settings["automation.guest_boot_grace_sec"] === 0 &&
              "Proxmox handles guest startup."}
          </p>
          {data.settings["automation.recover_blocked_guests"] && (
            <small>
              If host shutdown is blocked before dispatch, the test restores
              guests it stopped.
            </small>
          )}
          {!live ? (
            <div className="notice warn">
              {selected && !schedule && (
                <p>
                  This schedule is unavailable for testing.{" "}
                  <a href="#simple">Return to Night routine</a>.
                </p>
              )}
              Arm the master switch and a <a href="#schedules">schedule</a> with
              startup enabled, no outlet switching and no mandatory warning
              delivery.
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
              {review?.schedule === JSON.stringify(schedule) && (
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
                    <strong>
                      Will start{" "}
                      {review.startup.steps
                        .map((step: any) => step.name)
                        .join(", ")}
                    </strong>
                  )}
                  {review.startup && (
                    <details>
                      <summary>
                        Startup · {review.startup.steps.length} systems
                      </summary>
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
