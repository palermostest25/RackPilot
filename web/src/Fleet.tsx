import { useEffect, useState } from "react";
import { Copy, ShieldCheck, Monitor, RefreshCw } from "lucide-react";
import { Action } from "./ui";
import { api, notify, type Props } from "./shared";

export function Command({ text, label }: { text: string; label: string }) {
  return (
    <div>
      <div className="between">
        <b>{label}</b>
        <button
          type="button"
          className="small"
          onClick={async () => {
            try {
              await navigator.clipboard.writeText(text);
              notify("Copied");
            } catch {
              notify("Select and copy the text manually", true);
            }
          }}
        >
          <Copy size={14} /> Copy
        </button>
      </div>
      <pre>{text}</pre>
    </div>
  );
}
const platforms: Record<string, string> = {
  linux: "Linux · systemd",
  windows: "Windows / Server",
  darwin: "macOS",
};
// Only offer this shortcut on an unmodified, monitoring-only host.
export function HostPermission({
  data,
  refresh,
  id,
  agent,
}: Props & { id: string; agent?: string }) {
  const s = data.systems.find((x: any) => x.id === id);
  const method = s?.methods?.[0];
  if (
    !s ||
    s.always_on ||
    s.control_plane ||
    s.parent_id ||
    s.methods?.length !== 1 ||
    (agent
      ? method.type !== "agent" || method.params?.agent_id !== agent
      : method.type !== "truenas")
  )
    return null;
  if (!s.schedule_excluded && method.roles?.includes("shutdown"))
    return <a href="#simple">Choose this host in Night routine →</a>;
  if (
    data.settings["automation.armed"] ||
    !s.schedule_excluded ||
    method.roles?.join() !== "observe"
  )
    return <a href="#systems">Review shutdown permission in Systems →</a>;
  return (
    <div className="stack">
      <small>
        Monitoring only. Allowing shutdown makes this host eligible for
        schedules and outage protection. You still choose the hosts on the
        strip.
      </small>
      <Action
        question={
          "Allow graceful shutdown of " +
          s.name +
          " and include it in schedules? No command will be sent now."
        }
        run={async () => {
          const [result] = await api("test", { id });
          if (!result?.ok)
            throw Error(result?.message || "Check the connection first.");
          if (
            !result.capabilities?.some(
              (c: any) =>
                ["shutdown", "graceful_shutdown"].includes(c.name) &&
                c.safe &&
                c.supported,
            )
          )
            throw Error(
              "Shutdown support could not be verified. Check the host in Systems.",
            );
          await api("save", {
            kind: "system",
            value: {
              ...s,
              schedule_excluded: false,
              methods: [{ ...method, roles: ["observe", "shutdown"] }],
            },
          });
          refresh();
          notify("Permission saved. Select the host in Night routine.");
        }}
      >
        Check connection and allow graceful shutdown
      </Action>
    </div>
  );
}
export function Agents({ data, refresh, initial }: Props & { initial?: any }) {
  const [agents, setAgents] = useState<any[]>([]),
    [system, setSystem] = useState(initial?.id || ""),
    [os, setOS] = useState(
      initial?.kind === "macos" ? "darwin" : initial?.kind || "linux",
    ),
    [arch, setArch] = useState(initial?.kind === "macos" ? "arm64" : "amd64"),
    [issued, issue] = useState<any>(),
    [busy, setBusy] = useState(false),
    [error, setError] = useState("");
  const systems: any[] = data.systems ?? [];
  const name = (id: string) => systems.find((s) => s.id === id)?.name || id;
  async function load() {
    try {
      setAgents(await api("fleet/agents"));
    } catch (e: any) {
      setError(e.message);
    }
  }
  useEffect(() => {
    load();
    const id = setInterval(load, 12000);
    return () => clearInterval(id);
  }, []);
  useEffect(() => {
    if (!issued) return;
    const t = setTimeout(
      () => issue(undefined),
      Math.max(0, Date.parse(issued.Expires) - Date.now()),
    );
    return () => clearTimeout(t);
  }, [issued]);
  async function generate() {
    setBusy(true);
    setError("");
    issue(undefined);
    try {
      issue(await api("fleet/token", { SystemID: system, OS: os, Arch: arch }));
    } catch (e: any) {
      setError(e.message);
    } finally {
      setBusy(false);
    }
  }
  async function decide(a: any, Action: string) {
    const msg =
      Action === "approve"
        ? "Approve this fingerprint for " +
          name(a.SystemID) +
          "? This replaces previous agent methods with observation only."
        : "Revoke this key permanently? Requests already delivered cannot be recalled.";
    if (!confirm(msg)) return;
    setBusy(true);
    try {
      await api("fleet/identity", {
        Action,
        ID: a.ID,
        Fingerprint: a.Fingerprint,
      });
      issue(undefined);
      await load();
      refresh();
      notify(Action === "approve" ? "Identity approved" : "Key revoked");
    } catch (e: any) {
      notify(e.message, true);
    } finally {
      setBusy(false);
    }
  }
  return (
    <div className="stack">
      <section className="card stack">
        <div className="between">
          <h2>{initial ? "Install on " + initial.name : "Enroll a host"}</h2>
          <span className="badge">
            <ShieldCheck size={14} /> Outbound HTTPS
          </span>
        </div>
        {initial ? (
          <p>
            Generate the command below, run it on {initial.name}, and paste the
            one-time code when prompted. No SSH credentials needed.
          </p>
        ) : (
          <p>
            Choose a <a href="#systems">system</a> and run the verified
            installer on that host. Compare fingerprints before approving. For
            appliances, use a supported API in Systems.
          </p>
        )}
        {data.demo ? (
          <div className="notice">
            Demo mode blocks downloads, enrollment and power requests to real
            hosts.
          </div>
        ) : !data.settings["auth.enrollment_enabled"] ? (
          <div className="notice warn">
            Enable agent enrollment in <a href="#settings">Settings</a> first.
          </div>
        ) : (
          !data.enrollment_url?.startsWith("https://") && (
            <div className="notice warn">
              Set a trusted HTTPS Controller URL in{" "}
              <a href="#settings">Settings</a> first.
            </div>
          )
        )}
        {!initial && (
          <fieldset
            className="fields"
            disabled={busy}
            style={{ border: 0, padding: 0, margin: 0, minWidth: 0 }}
          >
            <label>
              Target system
              <select
                value={system}
                onChange={(e) => {
                  issue(undefined);
                  setSystem(e.target.value);
                }}
              >
                <option value="">Select a system</option>
                {systems.map((s) => (
                  <option value={s.id} key={s.id}>
                    {s.name} · {s.kind}
                  </option>
                ))}
              </select>
            </label>
            <label>
              Platform
              <select
                value={os}
                onChange={(e) => {
                  issue(undefined);
                  setOS(e.target.value);
                  setArch("amd64");
                }}
              >
                {Object.entries(platforms).map(([k, v]) => (
                  <option key={k} value={k}>
                    {v}
                  </option>
                ))}
              </select>
            </label>
          </fieldset>
        )}
        <div className="between">
          <small>
            {os === "windows"
              ? "Elevated 64-bit PowerShell · SCM service"
              : os === "linux"
                ? "sudo · curl · systemd 247+ · polkit"
                : "sudo · curl · launchd"}{" "}
            · {arch === "arm64" ? (os === "darwin" ? "Apple silicon" : "ARM64") : arch === "armv7" ? "ARMv7" : "Intel / AMD (64-bit)"} · HTTPS certificate checked
          </small>
          <button
            className="primary"
            disabled={
              !system ||
              busy ||
              data.demo ||
              !data.settings["auth.enrollment_enabled"] ||
              !data.enrollment_url?.startsWith("https://")
            }
            onClick={generate}
          >
            Generate installer
          </button>
        </div>
        {error && (
          <div className="notice bad" role="alert">
            {error}
          </div>
        )}
        {issued && (
          <div className="stack">
            <div className="notice warn">
              Single use for {name(system)} until{" "}
              {new Date(issued.Expires).toLocaleTimeString()}. Paste the code
              only at the hidden prompt. Clear the clipboard after use.
            </div>
            <Command
              label="Download, verify and install"
              text={issued.Command}
            />
            <Command label="One-time code" text={issued.Token} />
            <button onClick={() => issue(undefined)}>
              Hide installer and code
            </button>
          </div>
        )}
        <details className="advanced">
          <summary>Advanced</summary>
          <div className="stack">
            <fieldset
              className="fields"
              disabled={busy}
              style={{ border: 0, padding: 0, margin: 0, minWidth: 0 }}
            >
              <label>
                Architecture
                <select
                  value={arch}
                  onChange={(e) => {
                    issue(undefined);
                    setArch(e.target.value);
                  }}
                >
                  <option value="amd64">Intel / AMD (64-bit)</option>
                  <option value="arm64">
                    {os === "darwin" ? "Apple silicon" : "ARM64"}
                  </option>
                  {os === "linux" && <option value="armv7">ARMv7</option>}
                </select>
              </label>
            </fieldset>
            {issued && (
              <>
                <p>
                  Controller {data.version} · {issued.Artifact}. Check the
                  binary hash against the release checksums independently.
                </p>
                <pre>
                  Agent SHA-256 {issued.Checksum}
                  {"\n"}Script SHA-256 {issued.ScriptHash}
                </pre>
                <Command
                  label="Download, verify and print only"
                  text={issued.Inspect}
                />
                <pre>{issued.Source}</pre>
                <p>{issued.Logs}</p>
                <Command
                  label="Uninstall locally after revocation"
                  text={issued.Uninstall}
                />
              </>
            )}
          </div>
        </details>
      </section>
      <section className="card stack">
        <div className="between">
          <h2>Host identities</h2>
          <button onClick={load}>
            <RefreshCw size={15} /> Refresh
          </button>
        </div>
        <p className="muted">
          {initial
            ? "Compare the fingerprint below with the one printed on the host. Approval starts monitoring only."
            : "Approval enables observation. Add the shutdown role in Systems after testing. An offline agent never proves power is off. To rotate keys, revoke, uninstall locally and enroll again."}
        </p>
        {!agents.some((a) => !initial || a.SystemID === system) && (
          <p>
            No identities yet. Pending agents appear here after installation.
          </p>
        )}
        {agents
          .filter((a) => !initial || a.SystemID === system)
          .map((a) => (
            <div className="notice" key={a.ID}>
              <div className="between">
                <strong>
                  <Monitor size={16} /> {a.Info.Hostname} → {name(a.SystemID)}
                </strong>
                <span className={"badge " + (a.Online ? "good" : "warn")}>
                  {a.Status} · {a.Online ? "signed heartbeat" : "offline"}
                </span>
              </div>
              <p>
                {a.Info.OS} {a.Info.Release} · {a.Info.Arch} · agent{" "}
                {a.Info.Version} · uptime {Math.floor(a.Info.Uptime / 60)} min
              </p>
              <p>
                {a.Seen
                  ? "Seen " + new Date(a.Seen * 1000).toLocaleString()
                  : "Awaiting heartbeat"}{" "}
                · {a.Info.MACs?.join(", ")}
              </p>
              <pre>SHA-256 {a.Fingerprint}</pre>
              {a.Info.Warning && <p>{a.Info.Warning}</p>}
              {a.Info.LastResult && <p>{a.Info.LastResult}</p>}
              {initial && a.Status === "approved" && a.Online && (
                <HostPermission
                  data={data}
                  refresh={refresh}
                  id={system}
                  agent={a.ID}
                />
              )}
              <details>
                <summary>Service diagnostics and removal</summary>
                <p>{a.Logs}</p>
                <Command
                  label="Uninstall locally after revocation"
                  text={a.Uninstall}
                />
              </details>
              <div className="row">
                {a.Status === "pending" && (
                  <button
                    className="primary"
                    disabled={busy || !a.Online}
                    onClick={() => decide(a, "approve")}
                  >
                    Approve matching fingerprint
                  </button>
                )}
                {a.Status !== "revoked" && (
                  <button
                    disabled={busy}
                    className="danger"
                    onClick={() => decide(a, "revoke")}
                  >
                    Revoke
                  </button>
                )}
              </div>
            </div>
          ))}
      </section>
    </div>
  );
}
export function Setup() {
  const [major, setMajor] = useState(9),
    [commands, setCommands] = useState<any>();
  useEffect(() => {
    let active = true;
    setCommands(undefined);
    api("fleet/proxmox", { Action: "setup", Major: major }).then(
      (v) => {
        if (active) setCommands(v);
      },
      (e) => notify(e.message, true),
    );
    return () => {
      active = false;
    };
  }, [major]);
  return (
    <details className="card">
      <summary>API token setup and removal</summary>
      <div className="stack">
        <label>
          Installed version
          <select
            value={major}
            onChange={(e) => setMajor(Number(e.target.value))}
          >
            <option value="9">Proxmox VE 9</option>
            <option value="8">Proxmox VE 8</option>
          </select>
        </label>
        <div className="notice warn">
          Run as an administrator on a Proxmox node after reviewing scope. These
          commands grant cluster-wide access. Use dedicated accounts only. The
          power role also permits destructive operations outside RackPilot.
          Confirm token privileges and certificate identity independently.
        </div>
        {major === 8 && (
          <p>
            QGA ping may be unavailable. The broader VM.Monitor privilege is
            omitted.
          </p>
        )}
        {commands && (
          <>
            <Command
              label="Inventory account"
              text={commands.read_only.join("\n")}
            />
            <details>
              <summary>Optional power account</summary>
              <Command
                label="Allow guest and node power management"
                text={commands.setup.join("\n")}
              />
            </details>
            <p>
              Save the one-time secret separately from the token ID in Systems.
              To revoke access, remove the corresponding token. Delete only
              dedicated accounts and roles after confirming no other clients use
              them.
            </p>
            <Command
              label="Revoke inventory token"
              text={commands.revoke_read_only[0]}
            />
            <Command label="Revoke power token" text={commands.revoke[0]} />
            <details>
              <summary>
                Remove dedicated accounts after token revocation
              </summary>
              <Command
                label="Inventory account and role"
                text={commands.revoke_read_only.slice(1).join("\n")}
              />
              <Command
                label="Power account and role"
                text={commands.revoke.slice(1).join("\n")}
              />
            </details>
          </>
        )}
      </div>
    </details>
  );
}
function Diagnostics({ report }: { report: any }) {
  const d = report.diagnostics,
    g = d.guest;
  return (
    <section className="card stack">
      <div className="between">
        <h2>
          {g.name} · {g.vmid}
        </h2>
        <span className="badge">
          {g.node} · {g.status}
        </span>
      </div>
      <div className="metrics">
        <div>
          QGA configured<h3>{g.agent_enabled ? "Yes" : "No"}</h3>
        </div>
        <div>
          QGA ping<h3>{d.agent_ping}</h3>
        </div>
        <div>
          ACPI<h3>{report.acpi}</h3>
        </div>
        <div>
          Lock<h3>{g.lock || "None reported"}</h3>
        </div>
      </div>
      <p>
        Storage references ·{" "}
        {report.storage.join(", ") || "No storage reported"}. Verify shared
        storage and passthrough dependencies manually.
      </p>
      {d.findings.map((x: string, i: number) => (
        <div key={i} className="notice warn">
          {x}
        </div>
      ))}
      <details>
        <summary>Host resources and recent tasks</summary>
        <pre>{JSON.stringify(report.host, null, 2)}</pre>
        {d.recent_tasks.map((t: any) => (
          <p key={t.upid}>
            {new Date(t.starttime * 1000).toLocaleString()} · {t.type} ·{" "}
            {t.status} {t.exitstatus}
          </p>
        ))}
      </details>
      <details open>
        <summary>Last shutdown log</summary>
        <pre>
          {d.last_shutdown_log?.join("\n") || "No shutdown log available"}
        </pre>
      </details>
      <h3>Operator checks</h3>
      <p>
        Review commands before use. Some change guest configuration and require
        an administrator. Nothing runs from this panel.
      </p>
      {d.remediation.map((r: any) => (
        <div key={r.title}>
          <b>{r.title}</b>
          <p>
            {r.where} · {r.detail}
          </p>
          {r.command && <pre>{r.command}</pre>}
        </div>
      ))}
      <p>
        Review fallback method order in <a href="#systems">Systems</a>. Confirm
        guest state before retrying in <a href="#activity">Activity</a>. Keep
        the host and outlets powered until every guest is verified stopped.
      </p>
    </section>
  );
}
export function Proxmox({
  data,
  refresh,
  initial,
  domain,
}: Props & { initial?: string; domain?: string }) {
  const connections = (data.integrations ?? []).filter((i: any) =>
    ["proxmox_node", "proxmox_guest"].includes(i.type),
  );
  const [id, select] = useState(initial || ""),
    [preview, setPreview] = useState<any>(),
    [report, setReport] = useState<any>(),
    [busy, setBusy] = useState(false),
    [error, setError] = useState("");
  const inv = preview?.Inventory;
  async function request(Action: string, VMID = 0, Appliance = "") {
    setBusy(true);
    setError("");
    setReport(undefined);
    try {
      const v = await api("fleet/proxmox", {
        Action,
        ID: id,
        DomainID: id === initial ? domain : undefined,
        Revision: preview?.Revision,
        VMID,
        Appliance,
      });
      if (Action === "diagnose") {
        setReport(v);
        requestAnimationFrame(() =>
          document
            .getElementById("guest-report")
            ?.scrollIntoView({ block: "start" }),
        );
      } else if (Action === "preview") setPreview(v);
      else {
        setPreview(undefined);
        refresh();
        notify("Imported " + v.New.length + " observe-only systems");
      }
    } catch (e: any) {
      setError(e.message);
      if (Action !== "diagnose") setPreview(undefined);
    } finally {
      setBusy(false);
    }
  }
  return (
    <div className="stack">
      <section className="card stack">
        <h2>Cluster inventory</h2>
        <p>
          {initial ? (
            <>
              Preview the nodes and guests, then import them for monitoring. Use{" "}
              <a href="#systems">Systems</a> to enable individual shutdown
              methods.
            </>
          ) : (
            <>
              Add a Proxmox API connection in <a href="#systems">Systems</a>{" "}
              with an HTTPS endpoint, verified certificate or SHA-256 pin, token
              ID and secret. Keep one connection per cluster to preserve guest
              mapping.
            </>
          )}
        </p>
        {data.demo && (
          <div className="notice">
            Demo mode blocks connections to real clusters. Sample guests are
            available in Systems.
          </div>
        )}
        <div className="row">
          <label style={{ flex: 1 }}>
            Connection
            <select
              value={id}
              disabled={busy}
              onChange={(e) => {
                select(e.target.value);
                setPreview(undefined);
                setError("");
                setReport(undefined);
              }}
            >
              <option value="">Select a connection</option>
              {connections.map((i: any) => (
                <option key={i.id} value={i.id}>
                  {i.name} · {i.endpoint}
                </option>
              ))}
            </select>
          </label>
          <button
            className="primary"
            disabled={!id || busy || data.demo}
            onClick={() => request("preview")}
          >
            {busy ? "Checking…" : "Preview inventory"}
          </button>
        </div>
        {error && (
          <div className="notice bad" role="alert">
            {error}
          </div>
        )}
      </section>
      {inv && (
        <section className="card stack">
          <div className="between">
            <h2>
              {inv.cluster_name || "Standalone"} · PVE {inv.version}
            </h2>
            <span className={"badge " + (inv.quorate ? "good" : "bad")}>
              {inv.quorate ? "Quorum OK" : "No quorum"}
            </span>
          </div>
          <div className="row">
            {inv.nodes.map((n: any) => (
              <span
                key={n.name}
                className={"badge " + (n.online ? "good" : "warn")}
              >
                {n.name} · {n.online ? "online" : "offline"}
              </span>
            ))}
          </div>
          {inv.warnings.map((w: string) => (
            <p className="notice warn" key={w}>
              {w}
            </p>
          ))}
          <div className="scroll">
            <table>
              <thead>
                <tr>
                  <th>Guest</th>
                  <th>Node</th>
                  <th>Startup</th>
                  <th>Safety</th>
                  <th>Diagnostics</th>
                </tr>
              </thead>
              <tbody>
                {inv.guests.map((g: any) => (
                  <tr key={g.vmid}>
                    <td>
                      <strong>
                        {g.vmid} · {g.name}
                      </strong>
                      <br />
                      {g.type} · {g.ostype} ·{" "}
                      {g.template ? "template" : g.status}
                    </td>
                    <td>{g.node}</td>
                    <td>
                      {g.onboot ? "On boot" : "Manual"}
                      <br />
                      {g.startup}
                    </td>
                    <td>
                      {g.config_error ||
                        [g.lock, g.ha_state, ...(g.active_tasks ?? [])]
                          .filter(Boolean)
                          .join(", ") ||
                        "No flags reported"}
                      <br />
                      {g.type === "qemu" &&
                        (g.agent_enabled
                          ? "QGA configured"
                          : "QGA not configured")}
                    </td>
                    <td>
                      <div className="row">
                        <button
                          className="small"
                          disabled={busy}
                          onClick={() => request("diagnose", g.vmid)}
                        >
                          Diagnose
                        </button>
                        {g.type === "qemu" && (
                          <button
                            className="small"
                            disabled={busy}
                            onClick={() => request("diagnose", g.vmid, "kemp")}
                          >
                            Kemp guide
                          </button>
                        )}
                      </div>
                    </td>
                  </tr>
                ))}
              </tbody>
            </table>
          </div>
          <p>
            New entries are observe-only and excluded from schedules. Existing
            entries and templates stay unchanged. Verify parent mappings after
            migration, HA, storage, quorum and boot order before enabling
            control.
          </p>
          <details>
            <summary>
              {preview.New.length} new · {preview.Existing.length} already
              mapped
            </summary>
            <pre>
              {preview.New.map((s: any) => "+ " + s.name + " · " + s.kind)
                .concat(preview.Existing.map((s: string) => "Unchanged · " + s))
                .join("\n")}
            </pre>
          </details>
          <button
            disabled={busy || !preview.New.length}
            onClick={() => request("import")}
          >
            Import {preview.New.length} new systems
          </button>
        </section>
      )}
      {report && (
        <div id="guest-report">
          <Diagnostics report={report} />
        </div>
      )}
      <Setup />
    </div>
  );
}
export default function Fleet({ page, ...props }: Props & { page: string }) {
  return page === "agents" ? <Agents {...props} /> : <Proxmox {...props} />;
}
