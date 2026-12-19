import { useState } from "react";
import { ArrowRight } from "lucide-react";
import { api, notify, type Props } from "./shared";
import { Action, Form } from "./ui";
import { Agents, HostPermission, Proxmox, Setup } from "./Fleet";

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
            Give this host a name to get the one-line install command and code.
            No SSH password needed.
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
