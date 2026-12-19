export function failureReason(job: any) {
  const step = job?.steps?.find(
    (s: any) =>
      ["failed", "blocked", "unknown"].includes(s.state) && !s.blocked_by,
  );
  if (step?.last_error === "active node task: vncshell")
    return "An open Proxmox console blocked shutdown. Console sessions are now allowed.";
  return step?.last_error ? step.name + " · " + step.last_error : job?.summary;
}

// Older controllers recorded an empty paired wake as completed.
export function emptyWake(job: any) {
  return (
    job?.kind === "startup" &&
    job.state === "completed" &&
    job.meta?.parent_job_id &&
    !job.steps?.length
  );
}

export function jobResult(job: any) {
  if (emptyWake(job)) return "No recovery commands were issued";
  if (["failed", "aborted", "blocked"].includes(job.state))
    return failureReason(job);
  const commands = (job.steps || []).filter(
    (step: any) => step.attempts > 0 && !step.op?.noop,
  );
  const guests = commands.filter(
    (step: any) => step.method === "proxmox_guest",
  );
  const hosts = commands.filter((step: any) => step.method !== "proxmox_guest");
  const parts = hosts
    .slice(0, 3)
    .map(
      (step: any) =>
        step.name + (step.state === "done_unverified" ? " (unverified)" : ""),
    );
  if (hosts.length > 3) parts.push("+" + (hosts.length - 3) + " more");
  if (guests.length)
    parts.push(guests.length + (guests.length === 1 ? " guest" : " guests"));
  return parts.join(" · ") || job.summary;
}

export function currentState(data: any, id: string) {
  const obs = data.observations[id];
  const age = Date.now() - Date.parse(obs?.at);
  const limit = Math.max(
    60,
    2 * (data.settings["telemetry.inventory_poll_sec"] || 30),
  );
  if (obs?.state === "off" && obs.trusted === false) return "unknown";
  return age >= -5000 && age <= limit * 1000 ? obs.state : "unknown";
}

export function remainingDelay(data: any, job: any) {
  const limit =
    data.settings["scheduler.max_delay_min"] - (job.meta?.delayed_min ?? 0);
  if (!job.meta?.wake_at) return limit;
  const window = Date.parse(job.meta.wake_at) - Date.parse(job.not_before);
  return Math.min(limit, Math.ceil(window / 60000) - 1);
}
