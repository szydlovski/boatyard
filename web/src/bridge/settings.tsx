import { useState, type ReactNode } from "react";
import { Link, Navigate, useParams } from "react-router";
import { ago, Crumbs, Icon, SectionLayout, useReadOnly, useTick } from "../ui";
import { Waiting } from "../loading";
import { NotificationsSection } from "../notifications";
import { AppearanceSection } from "../appearanceSettings";
import { SessionsCard, SignInCard } from "../pages/settings/access";
import { AddInstance } from "./join";
import { instanceState, Pill, useOverview } from "./parts";

const sections = [
  { id: "instances", label: "Instances", icon: "server" },
  { id: "alerts", label: "Notifications", icon: "bell" },
  { id: "access", label: "Sign-in", icon: "lock" },
  { id: "look", label: "Name and look", icon: "palette" },
] as const;

export function SettingsPage() {
  const { section = "instances" } = useParams();
  const readOnly = useReadOnly();
  const active = sections.find((x) => x.id === section);
  if (!active) return <Navigate to="/settings" replace />;
  const body: Record<(typeof sections)[number]["id"], ReactNode> = {
    instances: <Instances />,
    alerts: <NotificationsSection />,
    access: <><SignInCard /><SessionsCard /></>,
    look: <AppearanceSection />,
  };
  return (
    <>
      <div className="topbar"><Crumbs items={[{ label: "Settings", to: "/settings" }, { label: active.label }]} /></div>
      <div className="page-head"><h1>Settings</h1></div>
      <SectionLayout active={active.id} sections={sections.map((x) => ({ ...x, to: `/settings/${x.id}` }))}>
        <fieldset className="lock-set" disabled={readOnly}><div className="settings-body">{body[active.id]}</div></fieldset>
      </SectionLayout>
    </>
  );
}

function Instances() {
  useTick();
  const q = useOverview();
  const [adding, setAdding] = useState(false);
  if (!q.data) return <Waiting q={q} what="the instances" />;
  const { instances: all, version, newer } = q.data;
  return (
    <>
      <div className="card card-pad">
        <div className="card-head">
          <div>
            <div className="card-title">Instances</div>
            <div className="muted" style={{ fontSize: 13 }}>Each reports to Bridge every 30 seconds. Bridge holds no keys to them and can't change anything there.</div>
          </div>
          <button type="button" className="btn primary" onClick={() => setAdding(true)}><Icon name="plus" size={14} /> Add instance</button>
        </div>
        {all.length > 0 && (
          <div className="table-wrap">
            <table className="t">
              <thead><tr><th>Name</th><th>State</th><th>Last report</th><th>Notifications</th><th>Joined</th></tr></thead>
              <tbody>{all.map((x) => (
                <tr key={x.id}>
                  <td><Link to={`/instances/${x.id}`} className="attention-what">{x.name}</Link></td>
                  <td><Pill tone={instanceState[x.state].tone}>{instanceState[x.state].label}</Pill></td>
                  <td className="muted">{x.version ? ago(x.lastSeen) : "–"}</td>
                  <td className="muted">{!x.version ? "–" : x.throughBridge ? "through Bridge" : "sends its own"}</td>
                  <td className="muted">{ago(x.joined)}</td>
                </tr>
              ))}</tbody>
            </table>
          </div>
        )}
        <div className="faint" style={{ fontSize: 12 }}>Whether an instance's notifications go through Bridge is set in that instance, under Settings → Passify Bridge.</div>
      </div>
      <div className="card card-pad">
        <div className="card-title">Version</div>
        <div className="muted" style={{ fontSize: 13 }}>Passify Bridge {version}.{newer ? <> <b style={{ color: "var(--ok)" }}>{newer} is out.</b> To update, run the install steps again on Bridge's server; everything here stays.</> : null}</div>
      </div>
      {adding && <AddInstance onClose={() => setAdding(false)} />}
    </>
  );
}
