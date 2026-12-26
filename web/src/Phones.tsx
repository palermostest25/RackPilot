import { useEffect, useState } from "react";
import { Bell, Smartphone } from "lucide-react";
import { api, notify, type Props } from "./shared";
import { Action, when } from "./ui";

const releases = "https://github.com/palermostest25/RackPilot/releases/latest";

function ago(ms: number) {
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

/** Pair the iPhone/Android app and manage paired phones. */
export function Phones({ data, refresh }: Props) {
  const [pairing, setPairing] = useState<any>(),
    [left, setLeft] = useState(0);
  const phones: any[] = data.phones || [];
  useEffect(() => {
    if (!pairing) return;
    const tick = () => {
      const s = Math.max(
        0,
        Math.round((Date.parse(pairing.expires) - Date.now()) / 1000),
      );
      setLeft(s);
      if (!s) setPairing(undefined);
    };
    tick();
    const t = setInterval(tick, 1000);
    return () => clearInterval(t);
  }, [pairing]);
  // Close the code as soon as the phone shows up.
  useEffect(() => {
    if (pairing && phones.length > pairing.count) {
      setPairing(undefined);
      notify("Phone paired");
    }
  }, [phones.length]);
  if (data.demo)
    return (
      <section className="card stack">
        <h2>Pair a phone</h2>
        <p>
          Pairing requires a live controller. You can explore notification
          settings in this demo.
        </p>
        <NotificationRoutes {...{ data, refresh }} />
      </section>
    );
  return (
    <>
      <section className="card stack phones">
        <div className="between">
          <h2>
            <Smartphone size={18} /> Paired devices
          </h2>
          {!pairing && (
            <Action
              className="primary"
              run={async () => {
                const r = await api("phones", { action: "pair" });
                setPairing({ ...r, count: phones.length });
              }}
            >
              Pair a phone
            </Action>
          )}
        </div>
        <p>
          Change tonight’s shutdown or wake-up time, wake early, skip a night,
          or edit the permanent schedule.
        </p>
        <div className="row">
          <a
            className="button"
            href={releases + "/download/RackPilot-ios-unsigned.ipa"}
          >
            iPhone · IPA
          </a>
          <a
            className="button"
            href={releases + "/download/RackPilot-android.apk"}
          >
            Android · APK
          </a>
        </div>
        <small>
          Use AltStore or Sideloadly for iPhone. Connect over your home network
          or VPN.
        </small>
        {pairing && (
          <div className="pair">
            <img
              src={pairing.qr}
              alt="Pairing QR code"
              width={220}
              height={220}
            />
            <div className="stack">
              <a className="button primary openApp" href={pairing.link}>
                <Smartphone size={16} /> Open in the RackPilot app
              </a>
              <small className="muted">
                On this phone? Install the app, then tap the button. On a
                computer, scan the code with the app.
              </small>
              <strong>Scan with the RackPilot app</strong>
              <span>Or enter this code in the app:</span>
              <code className="pairCode">{pairing.code}</code>
              <small>Server {pairing.url}</small>
              {pairing.pin && (
                <small>
                  Certificate{" "}
                  <code>
                    {pairing.pin.slice(0, 16).match(/.{4}/g).join(" ")}
                  </code>{" "}
                  (compare if you type the code by hand)
                </small>
              )}
              <small>
                Expires in {Math.floor(left / 60)}:
                {String(left % 60).padStart(2, "0")} · works once
              </small>
              <div>
                <Action
                  run={async () => {
                    await api("phones", {
                      action: "cancel",
                      code: pairing.code,
                    });
                    setPairing(undefined);
                    refresh();
                  }}
                >
                  Cancel pairing
                </Action>
              </div>
            </div>
          </div>
        )}
        {phones.map((x) => (
          <div className="between item" key={x.id}>
            <div>
              <strong>{x.name}</strong>
              <br />
              <small>
                {x.platform === "ios" ? "iPhone" : "Android"} · paired{" "}
                {when(new Date(x.created_at).toISOString())} by {x.created_by} ·
                seen {ago(x.last_seen)}
              </small>
            </div>
            <Action
              className="danger"
              question={
                "Unpair " + x.name + "? It can no longer change the routine."
              }
              run={async () => {
                await api("phones", { action: "revoke", id: x.id });
                refresh();
                notify("Phone unpaired");
              }}
            >
              Unpair
            </Action>
          </div>
        ))}
        {!phones.length && !pairing && <small>No phones paired.</small>}
      </section>
      <NotificationRoutes {...{ data, refresh }} />
    </>
  );
}

const routes = [
  ["warning", "Before shutdown", true],
  ["shutdown", "Shutdown complete", true],
  ["startup", "Startup complete", true],
  ["failure", "Night routine blocked or failed", true],
  ["ups", "UPS and outlet events", false],
  ["climate", "Cooler and climate events", false],
  ["changes", "Schedule changes", false],
  ["progress", "Job progress and step details", false],
  ["activity", "Sign-ins and controller activity", false],
] as const;

function NotificationRoutes({ data, refresh }: Props) {
  const [draft, edit] = useState<Record<string, string>>({});
  const [channels, setChannels] = useState<number>();
  useEffect(() => {
    let live = true;
    api("insights/channels", {})
      .then((r) => {
        if (live)
          setChannels(
            (r.channels || []).filter(
              (c: any) => c.type === "ntfy" && c.enabled,
            ).length,
          );
      })
      .catch(() => {
        if (live) setChannels(-1);
      });
    return () => {
      live = false;
    };
  }, []);
  const receipt = data.schedules.some(
    (s: any) => s.armed && s.enabled && s.block_if_warning_undelivered,
  );
  const dirty = Object.keys(draft).length > 0;
  return (
    <section className="card stack phones" aria-label="Notifications">
      <h2>
        <Bell size={18} /> Notifications
      </h2>
      <p>
        Choose one destination for each alert. App applies to all paired phones.
      </p>
      {!data.phones?.length && (
        <small>Until you pair a phone, alerts set to App go to ntfy.</small>
      )}
      {channels === 0 && (
        <div className="notice warn">
          No active ntfy channel. <a href="#notifications">Set up ntfy</a>
        </div>
      )}
      {channels !== undefined && channels > 1 && (
        <div className="notice warn">
          {channels} active ntfy channels.{" "}
          <a href="#notifications">Check for overlapping topics</a>
        </div>
      )}
      {channels === -1 && <small>Could not check ntfy channels.</small>}
      {receipt && (
        <div className="notice warn">
          Routines requiring a delivery receipt always use the controller
          warning, even if set to App or Off.
        </div>
      )}
      <div>
        {routes.map(([kind, label, app]) => {
          const key = "notify.route_" + kind;
          return (
            <div className="between item routeRow" key={key}>
              <label htmlFor={key}>{label}</label>
              <select
                id={key}
                value={draft[key] ?? data.settings[key]}
                onChange={(e) => edit({ ...draft, [key]: e.target.value })}
              >
                {app && <option value="app">App</option>}
                <option value="ntfy">ntfy</option>
                <option value="off">Off</option>
              </select>
            </div>
          );
        })}
      </div>
      <small>
        Reopen the app after saving to refresh reminders. Set the lead time on
        each phone. Keep alerts enabled in your phone settings.
      </small>
      <div className="row">
        <Action
          className="primary"
          disabled={!dirty}
          run={async () => {
            await api("settings", { values: draft });
            refresh();
            edit({});
            notify("Notification settings saved");
          }}
        >
          Save notifications
        </Action>
        {dirty && <button onClick={() => edit({})}>Discard changes</button>}
        <a href="#notifications">ntfy channels and history</a>
      </div>
      <small>
        ntfy quiet hours, severity and event filters still apply. Email,
        webhooks and manual tests are separate. Other safety warnings remain on
        the controller channels.
      </small>
    </section>
  );
}
