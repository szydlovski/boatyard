// One instance: its servers and how busy they were, services, backups, sites
// and what it alerted about lately.
import { useState } from "react";
import { Link, useNavigate, useParams } from "react-router";
import { useQuery, useQueryClient } from "@tanstack/react-query";
import { ago, Crumbs, Empty, Icon, Menu, useConfirm, useReadOnly, useTick, useToast } from "../ui";
import { bytes, Metric, rate, type Point } from "../metrics";
import { isGone, SkelCards, Waiting } from "../loading";
import { bridge, type InstancePage as Page, type Server, type Stat } from "./api";
import { AlertLine, Attention, instanceState, ofBytes, Out, Pill, plural, pressing, Share } from "./parts";
import { ServiceTable } from "./services";

export function InstancePage() {
  useTick();
  const { id = "" } = useParams();
  const q = useQuery({ queryKey: ["instance", id], queryFn: () => bridge.instance(id), refetchInterval: 10_000 });
  const x = q.data;
  if (isGone(q.error)) {
    return <><div className="topbar"><Crumbs items={[{ label: "Overview", to: "/" }, { label: "Not found" }]} /></div>
      <Empty title="This instance isn't here" action={<Link to="/">Go to the overview</Link>}>It was removed, or it never joined.</Empty></>;
  }
  return (
    <>
      <div className="topbar"><Crumbs items={[{ label: "Overview", to: "/" }, { label: x?.name ?? "…" }]} /></div>
      {x ? <Loaded x={x} /> : <Waiting q={q} what="this instance" skel={<SkelCards n={2} />} />}
    </>
  );
}

function Loaded({ x }: { x: Page }) {
  const st = instanceState[x.state];
  const items = pressing(x.attention);
  const names = new Map(x.servers.map((s) => [s.id, s.name]));
  return (
    <>
      <div className="page-head">
        <div>
          <h1>{x.name}</h1>
          <div className="muted" style={{ fontSize: 13, marginTop: 6, display: "flex", gap: 8, flexWrap: "wrap", alignItems: "center" }}>
            <Pill tone={st.tone}>{st.label}</Pill>
            <span>{x.version && <>Boatyard {x.version}{!/^\d+\.\d+\.\d+$/.test(x.version) && ", an unreleased build"}{x.newer && ` (${x.newer} is out)`} · </>}{x.version ? "reported" : "joined"} {ago(x.version ? x.lastSeen : x.joined)}
              {x.version && <> · notifications go out {x.throughBridge ? "through Bridge" : "by itself"}</>}</span>
          </div>
        </div>
        <div style={{ display: "flex", gap: 8 }}>
          {x.panel && <Out panel={x.panel} to="/" className="btn">Open panel <Icon name="external" size={13} /></Out>}
          <Remove x={x} />
        </div>
      </div>
      {x.state === "quiet" && x.version && <div className="notice"><div className="notice-title">Bridge hasn't heard from it for a while</div>
        <div className="muted" style={{ fontSize: 13 }}>Everything below is from its last report, {ago(x.lastSeen)}.</div></div>}
      {x.twice && <div className="notice"><div className="notice-title">Two machines report as this instance</div>
        <div className="muted" style={{ fontSize: 13 }}>Perhaps a restored copy of it runs somewhere. What you see here jumps between the two. Disconnect Bridge in the copy's settings, then join it with a code of its own.</div></div>}
      {items.length > 0 && (
        <div className="card card-pad" style={{ gap: 0, paddingBottom: 6 }}>
          <div className="card-head" style={{ paddingBottom: 12 }}><span className="card-title">Needs attention</span></div>
          {items.map((i, n) => <Attention key={n + i.message} x={i} at={{ panel: x.panel }} />)}
        </div>
      )}
      {x.version && <>
        <Servers x={x} />
        <section className="block">
          <h2>Services</h2>
          {x.services.length ? <ServiceTable rows={x.services.map((s) => ({ ...s, instance: x.id, instanceName: x.name, serverName: names.get(s.server) ?? "", panel: x.panel, quiet: x.state === "quiet" }))} one />
            : <div className="muted">It has none.</div>}
        </section>
        <BackupsBlock x={x} />
        <Sites x={x} />
      </>}
      <section className="block">
        <div className="list-head"><h2>Recent alerts</h2><Link to={`/alerts?instance=${x.id}`}>View all →</Link></div>
        {x.alerts.length ? <div className="card card-pad lines">{x.alerts.map((a) => <AlertLine key={a.id} a={a} />)}</div> : <div className="muted" style={{ fontSize: 13 }}>None in the last 90 days.</div>}
      </section>
    </>
  );
}

function Remove({ x }: { x: Page }) {
  const ask = useConfirm();
  const go = useNavigate();
  const qc = useQueryClient();
  const toast = useToast();
  if (useReadOnly()) return null;
  const remove = async () => {
    const ok = await ask({
      title: `Remove ${x.name}?`, confirmLabel: "Remove", busyLabel: "Removing", danger: true,
      body: <>Bridge forgets this instance and its 30 days of history; its alerts stay listed for 90 days. The instance itself keeps running, stops reporting, and sends its notifications by itself again. To bring it back you need a new join code.</>,
      run: () => bridge.remove(x.id),
    });
    if (!ok) return;
    go("/");
    void qc.invalidateQueries({ queryKey: ["overview"] });
    toast({ title: `${x.name} removed` });
  };
  return <Menu items={[{ label: "Remove this instance…", danger: true, onSelect: () => void remove() }]} />;
}

function Servers({ x }: { x: Page }) {
  const [open, setOpen] = useState<string | null>(null);
  const shown = open ?? (x.servers.length === 1 ? x.servers[0].id : null);
  return (
    <section className="block">
      <h2>Servers</h2>
      <div className="grid-cards">
        {x.servers.map((s) => <ServerCard key={s.id} s={s} on={s.id === shown} toggle={x.servers.length > 1 ? () => setOpen(s.id === shown ? "" : s.id) : undefined} panel={x.panel} />)}
      </div>
      {shown && <History key={shown} instance={x.id} server={x.servers.find((s) => s.id === shown)!} />}
    </section>
  );
}

function ServerCard({ s, on, toggle, panel }: { s: Server; on: boolean; toggle?: () => void; panel?: string }) {
  const n = s.now;
  return (
    <div className={"card card-pad" + (on && toggle ? " chosen" : "")}>
      <div className="card-head">
        <Out panel={panel} to={`/servers/${encodeURIComponent(s.id)}`} className="card-title">{s.name}</Out>
        <Pill tone={s.status === "online" ? "ok" : s.status === "waiting" ? "idle" : "bad"}>{s.status}</Pill>
      </div>
      {n ? <>
        <Share label="CPU" used={n.cpu} total={100} detail={`load ${n.load.toFixed(2)}`} />
        <Share label="Memory" used={n.memUsed} total={n.memTotal} detail={ofBytes(n.memUsed, n.memTotal)} />
        <Share label="Disk" used={n.diskUsed} total={n.diskTotal} detail={ofBytes(n.diskUsed, n.diskTotal)} />
      </> : <div className="muted" style={{ fontSize: 13 }}>{s.lastSeen ? `Last seen ${ago(s.lastSeen)}.` : "No measurements yet."}</div>}
      <div className="faint" style={{ fontSize: 12, display: "flex", justifyContent: "space-between", gap: 8, alignItems: "baseline" }}>
        <span>{[s.cpus && plural(s.cpus, "core"), s.memory && bytes(s.memory, 0), plural(s.containers, "container"), s.docker && "Docker " + s.docker].filter(Boolean).join(" · ")}</span>
        {toggle && <button type="button" className="link-btn ro-keep" style={{ whiteSpace: "nowrap" }} onClick={toggle} aria-expanded={on}>{on ? "Hide history" : "History"}</button>}
      </div>
    </div>
  );
}

const ranges = [{ label: "24h", hours: 24 }, { label: "7d", hours: 168 }, { label: "30d", hours: 720 }] as const;
const pct = (v: number) => `${v.toFixed(0)}%`;
const share = (a: number, b: number) => (b ? (a / b) * 100 : 0);

function History({ instance, server }: { instance: string; server: Server }) {
  const [hours, setHours] = useState<number>(24);
  const q = useQuery({ queryKey: ["stats", instance, server.id, hours], queryFn: () => bridge.stats(instance, server.id, hours), refetchInterval: 60_000 });
  const when = (t: number) => new Date(t).toLocaleString([], hours > 24 ? { month: "short", day: "numeric", hour: "2-digit", minute: "2-digit" } : { hour: "2-digit", minute: "2-digit" });
  const pts = q.data?.points ?? [];
  const now = server.now;
  const series = (f: (s: Stat) => number): Point[] => pts.map((p) => ({ t: p.t * 1000, v: f(p) }));
  return (
    <>
      <div style={{ display: "flex", alignItems: "center", gap: 8 }}>
        <b style={{ fontSize: 14 }}>{server.name}</b>
        <div className="seg sm" role="tablist" style={{ marginLeft: "auto" }}>
          {ranges.map((r) => <button key={r.hours} type="button" role="tab" aria-selected={hours === r.hours} className={"ro-keep" + (hours === r.hours ? " on" : "")} onClick={() => setHours(r.hours)}>{r.label}</button>)}
        </div>
      </div>
      {!q.data ? <Waiting q={q} what="its history" /> : pts.length < 2 ? <div className="card card-pad muted">Its history starts here: a point is added every 5 minutes.</div> : (
        <div className="metric-grid">
          <Metric title="CPU" value={now ? pct(now.cpu) : "–"} sub={now ? `load ${now.load.toFixed(2)}` : ""} points={series((p) => p.cpu)} fmt={pct} when={when} />
          <Metric title="Memory" value={now ? pct(share(now.memUsed, now.memTotal)) : "–"} sub={now ? ofBytes(now.memUsed, now.memTotal) : ""} points={series((p) => share(p.memUsed, p.memTotal))} fmt={pct} when={when} />
          <Metric title="Disk" value={now ? pct(share(now.diskUsed, now.diskTotal)) : "–"} sub={now ? ofBytes(now.diskUsed, now.diskTotal) : ""} points={series((p) => share(p.diskUsed, p.diskTotal))} fmt={pct} when={when} />
          <Metric title="Network" value={now ? rate(now.netRx + now.netTx) : "–"} sub={now ? `in ${rate(now.netRx)} · out ${rate(now.netTx)}` : ""} points={series((p) => p.netRx + p.netTx)} fmt={rate} when={when} />
        </div>
      )}
    </>
  );
}

function BackupsBlock({ x }: { x: Page }) {
  const { jobs, storage, warnings = [] } = x.backups;
  const failing = storage.filter((s) => s.failingSince);
  return (
    <section className="block">
      <div className="list-head"><h2>Backups</h2>{x.panel && <Out panel={x.panel} to="/backups">Open in the panel →</Out>}</div>
      {failing.map((s) => <div key={s.name} className="error-box"><b>{s.name} can't be reached since {new Date(s.failingSince!).toLocaleString()}.</b> {s.error}</div>)}
      {warnings.map((w) => <div key={w} className="muted" style={{ fontSize: 13 }}>{w}</div>)}
      {jobs.length ? (
        <div className="card table-wrap">
          <table className="t stackable">
            <thead><tr><th>What</th><th>Last good backup</th><th>Last failure</th></tr></thead>
            <tbody>{jobs.map((j) => {
              const failed = j.lastFailure && (!j.lastSuccess || j.lastFailure > j.lastSuccess);
              return (
                <tr key={j.what}>
                  <td>{j.what}</td>
                  <td className={j.lastSuccess ? "muted" : "warn-text"} title={j.lastSuccess}>{j.lastSuccess ? ago(j.lastSuccess) : "none yet"}</td>
                  <td className={failed ? "bad-text wrap" : "muted wrap"} title={j.lastFailure}>{j.lastFailure ? <>{ago(j.lastFailure)}{failed && j.error && ": " + j.error}</> : "–"}</td>
                </tr>
              );
            })}</tbody>
          </table>
        </div>
      ) : <div className="muted" style={{ fontSize: 13 }}>Nothing is backed up.</div>}
    </section>
  );
}

// Sites lists only those that need something: a check that fails, or a
// certificate that is missing or runs out within two weeks.
function Sites({ x }: { x: Page }) {
  const soon = Date.now() + 14 * 86400_000;
  const bad = x.sites.filter((s) => s.down || s.certError || (s.certUntil && Date.parse(s.certUntil) < soon));
  const checked = x.sites.filter((s) => s.checked).length;
  return (
    <section className="block">
      <h2>Domains</h2>
      {bad.length > 0 && (
        <div className="card card-pad lines">{bad.map((s) => (
          <div key={s.host} className="attention"><span className="dot" style={{ background: s.down ? "var(--bad)" : "var(--warn)" }} />
            <div className="attention-body"><b>{s.host}</b>
              <span className="muted">{s.down ? "Doesn't answer its uptime check." : s.certError ? `Certificate: ${s.certError}` : `Its certificate runs out on ${new Date(s.certUntil!).toLocaleDateString()}.`}</span></div></div>
        ))}</div>
      )}
      <div className="muted" style={{ fontSize: 13 }}>{x.sites.length === 0 ? "It has none." : `${plural(x.sites.length, "domain")}, ${checked} with an uptime check${bad.length ? "" : "; all of them answer, and no certificate is about to run out"}.`}</div>
    </section>
  );
}
