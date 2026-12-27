// Alerts: what is wrong now, and what was sent, by whom and where.
import { Link, useSearchParams } from "react-router";
import { useInfiniteQuery } from "@tanstack/react-query";
import { ago, Crumbs, useTick } from "../ui";
import { SkelRows, Waiting } from "../loading";
import { bridge } from "./api";
import { AlertLine, Attention, Line, useOverview } from "./parts";

export function AlertsPage() {
  useTick();
  const [params, setParams] = useSearchParams();
  const instance = params.get("instance") ?? "";
  const over = useOverview();
  const q = useInfiniteQuery({
    queryKey: ["bridge-alerts", instance], initialPageParam: 0, refetchInterval: 15_000,
    queryFn: ({ pageParam }) => bridge.alerts({ instance, before: pageParam || undefined }),
    getNextPageParam: (p) => (p.more ? Date.parse(p.alerts[p.alerts.length - 1].at) : undefined),
  });
  const all = over.data?.instances ?? [];
  const names = new Map(all.map((x) => [x.id, x.name]));
  const here = all.filter((x) => !instance || x.id === instance);
  const quiet = here.filter((x) => x.state === "quiet");
  const open = here.filter((x) => x.state !== "quiet").flatMap((x) => x.attention.filter((i) => i.level === "bad").map((i) => ({ x, i })));
  const list = q.data?.pages.flatMap((p) => p.alerts) ?? [];
  return (
    <>
      <div className="topbar"><Crumbs items={[{ label: "Alerts" }]} /></div>
      <div className="page-head">
        <h1>Alerts</h1>
        {(all.length > 1 || instance) && (
          <select className="input ro-keep" style={{ width: 220 }} aria-label="Instance" value={instance} onChange={(e) => setParams(e.target.value ? { instance: e.target.value } : {}, { replace: true })}>
            <option value="">Every instance</option>
            {all.map((x) => <option key={x.id} value={x.id}>{x.name}</option>)}
            {instance && over.data && !names.has(instance) && <option value={instance}>A removed instance</option>}
          </select>
        )}
      </div>
      {quiet.length + open.length > 0 && (
        <section className="block">
          <h2>Still open</h2>
          <div className="card card-pad lines">
            {quiet.map((x) => <Line key={x.id} tone="bad" label="Quiet" title={<Link to={`/instances/${x.id}`} className="attention-what">{x.name}</Link>}>Last heard {ago(x.lastSeen)}.</Line>)}
            {open.map(({ x, i }, n) => <Attention key={n + i.message} x={i} at={x} />)}
          </div>
        </section>
      )}
      <section className="block">
        <h2>Sent</h2>
        {!q.data ? <Waiting q={q} what="the alerts" skel={<SkelRows rows={5} />} /> : list.length === 0 ? <div className="muted">None in the last 90 days.</div> : (
          <div className="card card-pad lines">
            {list.map((a) => <AlertLine key={a.instance + a.id} a={a} name={names.get(a.instance) ?? (a.instance ? "A removed instance" : "Bridge")} />)}
          </div>
        )}
        {q.hasNextPage && <div><button type="button" className="btn ro-keep" disabled={q.isFetchingNextPage} onClick={() => void q.fetchNextPage()}>{q.isFetchingNextPage ? "Loading…" : "Show older"}</button></div>}
      </section>
    </>
  );
}
