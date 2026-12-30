// Overview: is anything wrong anywhere, and how is each instance doing.
import { useState } from "react";
import { Link } from "react-router";
import { ago, Crumbs, Empty, Icon, useReadOnly, useTick } from "../ui";
import { SkelCards, Waiting } from "../loading";
import { type Instance, type Overview } from "./api";
import { AddInstance } from "./join";
import { Attention, instanceState, Line, ofBytes, Pill, plural, Share, useOverview } from "./parts";

const sum = (xs: Instance[], f: (c: Instance["counts"]) => number) => xs.reduce((n, x) => n + f(x.counts), 0);

export function OverviewPage() {
  useTick();
  const q = useOverview();
  const [adding, setAdding] = useState(false);
  const readOnly = useReadOnly();
  const all = q.data?.instances ?? [];
  const add = !readOnly && <button type="button" className="btn primary" onClick={() => setAdding(true)}><Icon name="plus" size={14} /> Add instance</button>;
  return (
    <>
      <div className="topbar"><Crumbs items={[{ label: "Overview" }]} /></div>
      <div className="page-head">
        <div>
          <h1>Overview</h1>
          {all.length > 0 && (
            <div className="muted" style={{ fontSize: 13, marginTop: 6 }}>
              {plural(all.length, "instance")} · {sum(all, (c) => c.serversOnline)}/{sum(all, (c) => c.servers)} servers online ·{" "}
              <Link to="/services" className="muted">{sum(all, (c) => c.running)}/{sum(all, (c) => c.services)} services running</Link>
            </div>
          )}
        </div>
        {all.length > 0 && add}
      </div>
      {!q.data ? <Waiting q={q} what="the instances" skel={<SkelCards n={3} />} /> : all.length === 0 ? (
        <Empty title="No instances yet" action={add}>
          Bridge shows what each Boatyard instance reports to it. Make a join code here and paste it in that Boatyard under Settings → Boatyard Bridge.
        </Empty>
      ) : <>
        <Needs d={q.data} />
        <div className="grid-cards">{all.map((x) => <Card key={x.id} x={x} />)}</div>
      </>}
      {adding && <AddInstance onClose={() => setAdding(false)} />}
    </>
  );
}

function Needs({ d }: { d: Overview }) {
  const quiet = d.instances.filter((x) => x.state === "quiet");
  // What a quiet instance said last may be long over: it has its own line.
  const items = d.instances.filter((x) => x.state !== "quiet").flatMap((x) => x.attention.filter((i) => i.level !== "hint").map((i) => ({ x, i })))
    .sort((a, b) => Number(b.i.level === "bad") - Number(a.i.level === "bad"));
  const twice = d.instances.filter((x) => x.twice);
  const [all, setAll] = useState(false);
  const nowhere = d.destinations === 0;
  if (!quiet.length && !items.length && !twice.length && !nowhere) {
    return (
      <div className="card card-pad" style={{ flexDirection: "row", alignItems: "center", gap: 10, paddingTop: 14, paddingBottom: 14 }}>
        <span style={{ color: "var(--ok)" }}>●</span> <span>All good: every instance reports, and none has anything to look at.</span>
      </div>
    );
  }
  const shown = all ? items : items.slice(0, 8);
  return (
    <div className="card card-pad" style={{ gap: 0, paddingBottom: 6 }}>
      <div className="card-head" style={{ paddingBottom: 12 }}><span className="card-title">Needs attention</span></div>
      {d.allQuiet ? (
        <Line tone="bad" title={<b>Every instance is quiet</b>}>They all stopped reporting at once, so most likely it is Bridge's own connection.</Line>
      ) : quiet.map((x) => (
        <Line key={x.id} tone="bad" title={<Link to={`/instances/${x.id}`} className="attention-what">{x.name}</Link>} label="Quiet">
          Last heard {ago(x.lastSeen)}. Its server or Boatyard may be down, or its connection.
        </Line>
      ))}
      {twice.map((x) => (
        <Line key={"2" + x.id} tone="warn" title={<Link to={`/instances/${x.id}`} className="attention-what">{x.name}</Link>} label="Two machines report as one">
          Perhaps a restored copy of it runs somewhere. Disconnect Bridge in the copy's settings, then join it with a code of its own.
        </Line>
      ))}
      {shown.map(({ x, i }, n) => <Attention key={n + i.message} x={i} at={x} />)}
      {items.length > shown.length && <div className="attention"><button type="button" className="link-btn ro-keep" onClick={() => setAll(true)}>Show {items.length - shown.length} more</button></div>}
      {nowhere && (
        <Line tone="warn" title={<Link to="/settings/alerts" className="attention-what">Notifications</Link>} label="Not set up">
          Bridge has nowhere to send them, so nobody hears when an instance goes quiet.
        </Line>
      )}
    </div>
  );
}

function Card({ x }: { x: Instance }) {
  const st = instanceState[x.state];
  const c = x.counts;
  return (
    <Link to={`/instances/${x.id}`} className="card card-pad instance-card">
      <div className="card-head">
        <span className="card-title">{x.name}</span>
        <Pill tone={st.tone}>{st.label}</Pill>
      </div>
      {x.version ? <>
        <dl className="facts">
          <div><dt>Services</dt><dd>{c.running}/{c.services} running</dd></div>
          <div><dt>Servers</dt><dd className={c.serversOnline < c.servers ? "bad-text" : undefined}>{c.serversOnline}/{c.servers} online</dd></div>
          <div><dt>Last backup</dt><dd className={x.lastBackup ? undefined : "warn-text"}>{x.lastBackup ? ago(x.lastBackup) : "none"}</dd></div>
        </dl>
        {x.disk && <Share label={c.servers > 1 ? `Fullest disk (${x.disk.server})` : "Disk"} used={x.disk.used} total={x.disk.total} detail={ofBytes(x.disk.used, x.disk.total)} />}
        <div className="faint" style={{ fontSize: 12, display: "flex", justifyContent: "space-between", gap: 8 }}>
          <span>Boatyard {x.version}{x.newer && <span style={{ color: "var(--ok)" }}> · {x.newer} is out</span>}</span>
          <span>reported {ago(x.lastSeen)}</span>
        </div>
      </> : <div className="muted" style={{ fontSize: 13 }}>It joined {ago(x.joined)}.</div>}
    </Link>
  );
}
