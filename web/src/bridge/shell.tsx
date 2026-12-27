import { useEffect, useRef, useState } from "react";
import { NavLink, Outlet, useLocation } from "react-router";
import { useQueryClient } from "@tanstack/react-query";
import { api } from "../api";
import { Icon, toneColor, useReadOnly, useTableLabels } from "../ui";
import { AppearanceSync, InstanceMark, useAppearance } from "../appearance";
import { HealthBar } from "../loading";
import { instanceState, useOverview } from "./parts";

const views = [
  { to: "/", label: "Overview", icon: "overview", end: true },
  { to: "/services", label: "Services", icon: "projects" },
  { to: "/alerts", label: "Alerts", icon: "bell" },
  { to: "/settings", label: "Settings", icon: "settings" },
];

export function Shell() {
  const loc = useLocation();
  const qc = useQueryClient();
  const over = useOverview();
  const look = useAppearance();
  const readOnly = useReadOnly();
  const [drawer, setDrawer] = useState(false);
  useEffect(() => setDrawer(false), [loc.pathname]);
  useEffect(() => {
    if (!drawer) return;
    const onKey = (e: KeyboardEvent) => e.key === "Escape" && setDrawer(false);
    window.addEventListener("keydown", onKey);
    return () => window.removeEventListener("keydown", onKey);
  }, [drawer]);
  useEffect(() => {
    document.body.classList.toggle("read-only", readOnly);
    return () => document.body.classList.remove("read-only");
  }, [readOnly]);
  const main = useRef<HTMLElement>(null);
  useTableLabels(main);
  const current = views.find((v) => (v.end ? loc.pathname === v.to : loc.pathname.startsWith(v.to)));
  const all = over.data?.instances ?? [];
  const at = all.find((x) => loc.pathname === `/instances/${x.id}`);
  const title = current?.label ?? at?.name;
  const link = (v: (typeof views)[number]) => (
    <NavLink key={v.to} to={v.to} end={v.end} className={({ isActive }) => "nav-item" + (isActive ? " active" : "")}><Icon name={v.icon} /><span>{v.label}</span></NavLink>
  );
  return (
    <div className={"shell" + (drawer ? " drawer-open" : "")}>
      <header className="mobile-bar">
        <NavLink to="/" className="brand" aria-label={look.name}><InstanceMark size={26} /></NavLink>
        <span className="mobile-title">{title ?? look.name}</span>
        <button type="button" className="icon-btn ro-keep" aria-label="Menu" aria-expanded={drawer} onClick={() => setDrawer((d) => !d)}><Icon name={drawer ? "close" : "menu"} size={20} /></button>
      </header>
      <div className="drawer-scrim" onClick={() => setDrawer(false)} aria-hidden="true" />
      <aside className="sidebar">
        <AppearanceSync title={title} />
        <NavLink to="/" className="brand" title={look.name}><InstanceMark /><span className="brand-name">{look.name}</span></NavLink>
        <nav className="nav" aria-label="Views">{views.slice(0, 3).map(link)}</nav>
        {all.length > 0 && (
          <nav className="nav" aria-label="Instances">
            <div className="nav-label">Instances</div>
            {all.map((x) => (
              <NavLink key={x.id} to={`/instances/${x.id}`} className={({ isActive }) => "nav-item" + (isActive ? " active" : "")}>
                <span className="dot" style={{ background: toneColor[instanceState[x.state].tone] }} role="img" aria-label={instanceState[x.state].label} />
                <span style={{ overflow: "hidden", textOverflow: "ellipsis", whiteSpace: "nowrap" }}>{x.name}</span>
              </NavLink>
            ))}
          </nav>
        )}
        <nav className="nav" style={{ marginTop: "auto" }} aria-label="Settings">
          {link(views[3])}
          <button type="button" className="nav-item ro-keep" style={{ background: "none", border: 0, width: "100%", cursor: "pointer", font: "inherit" }}
            onClick={async () => {
              await api.logout().catch(() => {});
              qc.removeQueries({ predicate: (q) => q.queryKey[0] !== "session" });
              void qc.invalidateQueries({ queryKey: ["session"] });
            }}><Icon name="logout" /><span>Sign out</span></button>
        </nav>
        {over.data && <div style={{ padding: "0 10px", fontSize: 12 }} className="faint">Bridge {over.data.version}{over.data.newer && <Link to={over.data.newer} />}</div>}
      </aside>
      <main className="main" ref={main}>
        {readOnly && <div className="ro-banner" role="status"><Icon name="lock" size={14} /> Read-only access: you can look around, but changes are turned off.</div>}
        <HealthBar conn="live" />
        <Outlet />
      </main>
      <nav className="tabbar" aria-label="Views">
        {views.map((v) => (
          <NavLink key={v.to} to={v.to} end={v.end} className={({ isActive }) => "tab" + (isActive ? " active" : "")}><Icon name={v.icon} size={20} /><span>{v.label}</span></NavLink>
        ))}
      </nav>
    </div>
  );
}

function Link({ to }: { to: string }) {
  return <NavLink to="/settings/instances" style={{ color: "var(--ok)" }}> · {to} is out</NavLink>;
}
