// Settings → Boatyard Bridge: connect this Boatyard to the app that watches
// several of them, say what it gets to know, and let it send the alerts.
import { useState } from "react";
import { useQuery, useQueryClient } from "@tanstack/react-query";
import { api, type BridgeLink } from "../../api";
import { ago, describeError, useConfirm, useTick, useToast } from "../../ui";
import { Waiting } from "../../loading";

const host = (url?: string) => { try { return new URL(url ?? "").host; } catch { return url ?? ""; } };

// What a report holds; internal/report/report.go is the full list.
function WhatIsSent() {
  return (
    <div style={{ fontSize: 13, display: "flex", flexDirection: "column", gap: 8 }}>
      <div><b>What it gets to know,</b> every 30 seconds:</div>
      <ul className="muted" style={{ margin: 0, paddingLeft: 18, display: "flex", flexDirection: "column", gap: 4 }}>
        <li>this Boatyard's name, version and panel address</li>
        <li>servers: name, whether they are online, OS, Docker version, size, and how busy they are (CPU, memory, disk, network)</li>
        <li>services: project, environment, name, kind, server, state, addresses, last deploy, CPU and memory</li>
        <li>what needs attention, how backups and storage locations are doing, which sites are down and when certificates expire</li>
        <li>the alerts of this Boatyard</li>
      </ul>
      <div><b>What never leaves:</b> <span className="muted">variables, service settings, compose files, logs, tokens, passwords and backup keys. Bridge can't change or ask for anything here.</span></div>
    </div>
  );
}

export function BridgeSection() {
  const q = useQuery({ queryKey: ["bridge"], queryFn: api.bridge, refetchInterval: 10_000 });
  if (!q.data) return <Waiting q={q} what="Boatyard Bridge" />;
  return q.data.connected ? <Connected v={q.data} /> : <Join v={q.data} />;
}

function Join({ v }: { v: BridgeLink }) {
  const qc = useQueryClient();
  const toast = useToast();
  const ask = useConfirm();
  const [code, setCode] = useState("");
  const [busy, setBusy] = useState(false);
  const [err, setErr] = useState<{ title: string; body?: string } | null>(null);
  const join = async () => {
    setErr(null);
    setBusy(true);
    try {
      const { url } = await api.checkBridgeCode(code);
      const ok = await ask({
        title: `Report to ${host(url)}?`, confirmLabel: "Connect", busyLabel: "Connecting",
        body: <WhatIsSent />,
        run: async () => { qc.setQueryData(["bridge"], await api.joinBridge(code)); },
      });
      if (ok) toast({ title: `Connected to ${host(url)}` });
    } catch (e) {
      setErr(describeError(e));
    } finally {
      setBusy(false);
    }
  };
  const forget = async () => qc.setQueryData(["bridge"], await api.leaveBridge());
  return (
    <div className="card card-pad">
      <div className="card-head">
        <div>
          <div className="card-title">Boatyard Bridge</div>
          <div className="muted" style={{ fontSize: 13 }}>
            A separate app that shows several Boatyard instances in one place and notices when one of them goes quiet. It runs somewhere else, so it keeps working when this server doesn't.
          </div>
        </div>
        <span className="pill">not connected</span>
      </div>
      {v.removed && (
        <div className="notice">
          <div className="notice-title">{host(v.url)} has disconnected this Boatyard</div>
          <div className="muted" style={{ fontSize: 13 }}>It was removed there, so reports stopped, and alerts go out through this Boatyard's own channels. Paste a new code to connect again.</div>
          <div><button type="button" className="btn sm" onClick={forget}>OK</button></div>
        </div>
      )}
      <form className="row" style={{ alignItems: "flex-end" }} onSubmit={(e) => { e.preventDefault(); void join(); }}>
        <label className="field" style={{ flex: 1 }}><span>Join code</span>
          <input className="input mono" value={code} onChange={(e) => setCode(e.target.value.trim())} placeholder="pfb_…" autoComplete="off" spellCheck={false} />
        </label>
        <button type="submit" className="btn primary" disabled={!code || busy}>Connect…</button>
      </form>
      <div className="faint" style={{ fontSize: 12 }}>Make one in Bridge with “Add instance”. You see what is sent before anything is.</div>
      {err && <div className="error-box"><b>{err.title}</b>{err.body && <div>{err.body}</div>}</div>}
    </div>
  );
}

function Connected({ v }: { v: BridgeLink }) {
  const qc = useQueryClient();
  const toast = useToast();
  const ask = useConfirm();
  const [busy, setBusy] = useState(false);
  useTick();
  const name = host(v.url);
  const setAlerts = async (on: boolean) => {
    setBusy(true);
    try {
      qc.setQueryData(["bridge"], await api.setBridge({ alerts: on }));
      toast({ title: on ? "Notifications go through Bridge" : "This Boatyard sends its notifications itself" });
    } catch (e) {
      toast({ ...describeError(e), bad: true });
    }
    setBusy(false);
  };
  const leave = () => ask({
    title: `Disconnect from ${name}?`, confirmLabel: "Disconnect", busyLabel: "Disconnecting", danger: true,
    body: <>Reports stop, and Bridge forgets this Boatyard and its history.{v.alerts && " Notifications go out through this Boatyard's own channels again."} To connect again, you need a new join code.</>,
    run: async () => { qc.setQueryData(["bridge"], await api.leaveBridge()); },
  });
  return (
    <>
      <div className="card card-pad">
        <div className="card-head">
          <div>
            <div className="card-title">Boatyard Bridge</div>
            <div className="muted" style={{ fontSize: 13 }}>
              This Boatyard reports to <a href={v.url} target="_blank" rel="noreferrer">{name}</a>{v.lastAccepted ? <>. Last report: {ago(v.lastAccepted)}.</> : ". The first report is on its way."}
            </div>
          </div>
          <span className={"pill " + (v.failingSince ? "bad" : v.lastAccepted ? "ok" : "")}>{v.failingSince ? "not reachable" : v.lastAccepted ? "connected" : "connecting"}</span>
        </div>
        {v.failingSince && (
          <div className="notice">
            <div className="notice-title">No report has arrived since {new Date(v.failingSince).toLocaleString()}</div>
            <div className="muted" style={{ fontSize: 13 }}>{v.error}. Boatyard keeps trying, and sends the last 24 hours once it works again.</div>
          </div>
        )}
        <label className="check" style={{ alignItems: "flex-start" }}>
          <input type="checkbox" checked={v.alerts} disabled={busy} onChange={(e) => void setAlerts(e.target.checked)} style={{ marginTop: 3 }} />
          <span>
            Send notifications through Bridge
            <span className="muted" style={{ display: "block", fontSize: 12 }}>
              Bridge tells you about this Boatyard's alerts, wherever you set it up to. An alert it hasn't taken within 2 minutes goes out through the channels under Alerts, so keep one there.
            </span>
          </span>
        </label>
        {v.noChannels && v.alerts && (
          <div className="notice">
            <div className="notice-title">Bridge has nowhere to send alerts yet</div>
            <div className="muted" style={{ fontSize: 13 }}>Until a device or another channel is set up in Bridge, this Boatyard sends its alerts itself.</div>
          </div>
        )}
        <div><button type="button" className="btn" onClick={() => void leave()}>Disconnect…</button></div>
      </div>
      <div className="card card-pad"><WhatIsSent /></div>
    </>
  );
}
