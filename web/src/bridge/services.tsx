// Services: every service of every instance in one list.
import { useMemo, useState } from "react";
import { Link, useSearchParams } from "react-router";
import { useQuery } from "@tanstack/react-query";
import { ago, Crumbs, Empty, stateOf, useTick } from "../ui";
import { bytes } from "../metrics";
import { SkelRows, Waiting } from "../loading";
import { bridge, type ServiceRow } from "./api";
import { Addresses, Out, plural, servicePath, ServiceState } from "./parts";

type Sort = "name" | "deploy" | "cpu" | "memory";
const by: Record<Sort, (a: ServiceRow, b: ServiceRow) => number> = {
  name: () => 0, // as Bridge sends them
  deploy: (a, b) => (b.lastDeploy ?? "").localeCompare(a.lastDeploy ?? ""),
  cpu: (a, b) => b.cpu - a.cpu,
  memory: (a, b) => b.memory - a.memory,
};
const PAGE = 200;

export function ServicesPage() {
  useTick();
  const q = useQuery({ queryKey: ["services"], queryFn: bridge.services, refetchInterval: 15_000 });
  const [params, setParams] = useSearchParams();
  const find = params.get("q") ?? "", only = params.get("show") ?? "all";
  const set = (k: string, v: string) => setParams((p) => { if (v) p.set(k, v); else p.delete(k); return p; }, { replace: true });
  const wrong = (s: ServiceRow) => ["bad", "warn"].includes(stateOf(s).tone);
  const rows = useMemo(() => {
    const words = find.toLowerCase().split(/\s+/).filter(Boolean);
    return (q.data ?? []).filter((s) => {
      if (only === "wrong" && !wrong(s)) return false;
      const text = [s.instanceName, s.project, s.environment, s.name, s.kind, s.serverName, ...(s.urls ?? [])].join(" ").toLowerCase();
      return words.every((w) => text.includes(w));
    });
  }, [q.data, find, only]);
  const bad = (q.data ?? []).filter(wrong).length;
  return (
    <>
      <div className="topbar"><Crumbs items={[{ label: "Services" }]} /></div>
      <div className="page-head"><h1>Services</h1></div>
      {!q.data ? <Waiting q={q} what="the services" skel={<SkelRows rows={8} />} /> : q.data.length === 0 ? (
        <Empty title="No services">None of the instances has reported any.</Empty>
      ) : <>
        <div className="filters">
          <input className="input" type="search" placeholder="Search by name, project, instance, server or address" aria-label="Search services" value={find} onChange={(e) => set("q", e.target.value)} />
          <div className="seg">
            <button type="button" className={"ro-keep" + (only === "all" ? " on" : "")} onClick={() => set("show", "")}>All {q.data.length}</button>
            <button type="button" className={"ro-keep" + (only === "wrong" ? " on" : "")} onClick={() => set("show", "wrong")}>Need a look {bad}</button>
          </div>
        </div>
        {rows.length ? <ServiceTable rows={rows} /> : <div className="muted">{find ? "Nothing matches." : "Every service is as it should be."}</div>}
      </>}
    </>
  );
}

// ServiceTable; one: all of the same instance, so it isn't named.
export function ServiceTable({ rows, one }: { rows: ServiceRow[]; one?: boolean }) {
  const [sort, setSort] = useState<Sort>("name");
  const [most, setMost] = useState(PAGE);
  const sorted = useMemo(() => [...rows].sort(by[sort]), [rows, sort]);
  const head = (k: Sort, label: string, num?: boolean) => (
    <th className={num ? "num" : undefined} aria-sort={sort === k ? (k === "name" ? "ascending" : "descending") : undefined}>
      <button type="button" className={"th-btn ro-keep" + (sort === k ? " on" : "")} onClick={() => setSort(k)}>{label}</button>
    </th>
  );
  return (
    <div className="card table-wrap">
      <table className="t stackable">
        <thead><tr>{head("name", "Service")}<th>State</th><th>Server</th><th>Address</th>{head("deploy", "Last deploy")}{head("cpu", "CPU", true)}{head("memory", "Memory", true)}</tr></thead>
        <tbody>
          {sorted.slice(0, most).map((s) => (
            <tr key={s.instance + s.id}>
              <td>
                <Out panel={s.panel} to={servicePath(s)} className="attention-what">{s.name}</Out>
                <div className="faint" style={{ fontSize: 12 }}>{!one && <><Link to={`/instances/${s.instance}`} className="faint">{s.instanceName}</Link> / </>}{s.project} / {s.environment}</div>
              </td>
              <td><ServiceState s={s} quiet={s.quiet} /></td>
              <td className="muted">{s.serverName || "–"}</td>
              <td className="cut"><Addresses urls={s.urls} /></td>
              <td className="muted" title={s.lastDeploy && new Date(s.lastDeploy).toLocaleString()}>{s.lastDeploy ? ago(s.lastDeploy) : "–"}</td>
              <td className="num mono">{s.cpu.toFixed(1)}%</td>
              <td className="num mono">{bytes(s.memory)}</td>
            </tr>
          ))}
        </tbody>
      </table>
      {sorted.length > most && <div className="card-pad"><button type="button" className="link-btn ro-keep" onClick={() => setMost((n) => n + 5 * PAGE)}>Show more of {plural(sorted.length, "service")}</button></div>}
    </div>
  );
}
