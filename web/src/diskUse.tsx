import { useState, type ReactNode } from "react";
import { useQuery, useQueryClient } from "@tanstack/react-query";
import { api, type DiskImage, type DiskUse } from "./api";
import { bytes } from "./metrics";
import { SkelCard, Waiting } from "./loading";
import { ago, useConfirm, useToast } from "./ui";

type Row = { key: string; name: string; what?: ReactNode; bytes: number };

const SHOWN = 10;

const IMAGE_STATE: Record<DiskImage["state"], string> = {
  used: "in use", kept: "not running, but needed by a service, a rollback or Boatyard", removable: "goes with the next cleanup", other: "unused, but it stays: Boatyard didn't bring it, or no registry has it",
};

const count = (n: number, one: string) => `${n} ${one}${n === 1 ? "" : "s"}`;

function groups(u: DiskUse): { key: string; title: string; bytes: number; note?: string; rows: Row[] }[] {
  const idle = u.volumes.items.filter((v) => !v.usedBy?.length && !v.kept).length;
  const free = u.images.items.filter((i) => i.state === "removable").length;
  return [
    { key: "volumes", title: "Volumes", bytes: u.volumes.bytes, note: count(u.volumes.items.length, "volume") + (idle ? `, ${idle} that no container has` : ""),
      rows: u.volumes.items.map((v) => ({ key: v.name, name: v.name, bytes: v.bytes,
        what: v.usedBy?.join(", ") || (v.kept ? `old copy of ${v.kept}, deleted ${new Date(v.keptUntil ?? "").toLocaleDateString()}` : "no container has it") })) },
    { key: "images", title: "Images", bytes: u.images.bytes, note: count(u.images.items.length, "image") + (free ? `, ${free} to clean up` : ""),
      rows: u.images.items.map((i, n) => ({ key: `${n}`, name: i.names.join(", ") || "no name", bytes: i.bytes, what: i.usedBy?.join(", ") || IMAGE_STATE[i.state] })) },
    { key: "cache", title: "Build cache", bytes: u.buildCache.bytes, note: `the daily cleanup leaves at most ${bytes(u.buildCache.limit, 0)}`, rows: [] },
    { key: "containers", title: "Containers and logs", bytes: u.containers.bytes, note: count(u.containers.items.length, "container"),
      rows: u.containers.items.map((c) => ({ key: c.name, name: c.service || c.name, bytes: c.bytes + Math.max(c.logs, 0),
        what: c.logs >= 0 ? `logs ${bytes(c.logs)}, files ${bytes(c.bytes)}` : "without its logs" })) },
    ...(u.boatyard ? [{ key: "boatyard", title: "Boatyard's own files", bytes: u.boatyard.bytes, note: u.boatyard.path,
      rows: u.boatyard.items.map((p) => ({ key: p.name, name: p.name, bytes: p.bytes })) }] : []),
    ...(u.total ? [{ key: "other", title: "Everything else", bytes: u.other, note: "the system and other programs", rows: [] }] : []),
  ];
}

// DiskCard shows what fills a server's disk. Cleaning up covers every server.
export function DiskCard({ id }: { id: string }) {
  // The server walks every volume for this, so it isn't asked again and again.
  const q = useQuery({ queryKey: ["server-disk", id], queryFn: () => api.serverDisk(id), staleTime: 5 * 60_000, refetchOnWindowFocus: false });
  const [open, setOpen] = useState<string | null>(null);
  const u = q.data;
  if (!u) return <Waiting q={q} what="what fills the disk" skel={<SkelCard lines={5} />} />;
  const whole = u.total || u.volumes.bytes + u.images.bytes + u.buildCache.bytes + u.containers.bytes + (u.boatyard?.bytes ?? 0) || 1;
  const pct = u.total ? (u.used / u.total) * 100 : 0;
  return (
    <div className="card card-pad disk-use">
      <div className="card-head">
        <div>
          <div className="card-title">What fills the disk</div>
          <div className="muted" style={{ fontSize: 13 }}>
            {u.total > 0 && <>{bytes(u.used)} of {bytes(u.total)} used ({pct.toFixed(0)}%). </>}
            {u.removable >= 1 << 20 ? <>A cleanup would free about {bytes(u.removable)}. </> : <>Nothing to clean up. </>}
            Measured {ago(u.measuredAt)}.
          </div>
        </div>
        <div style={{ display: "flex", gap: 8, flexWrap: "wrap", justifyContent: "flex-end" }}>
          <button type="button" className="btn sm ro-keep" disabled={q.isFetching} onClick={() => void q.refetch()}>{q.isFetching ? <><span className="spinner" /> Measuring…</> : "Measure again"}</button>
          <CleanupButton />
        </div>
      </div>
      {groups(u).map((g) => (
        <div key={g.key}>
          <button type="button" className="disk-row ro-keep" disabled={!g.rows.length} aria-expanded={g.rows.length ? open === g.key : undefined} onClick={() => setOpen(open === g.key ? null : g.key)}>
            <span className="disk-name">{g.title} <span className="muted">{g.note}</span></span>
            <span className="meter"><span style={{ width: `${Math.min(100, (g.bytes / whole) * 100)}%` }} /></span>
            <span className="mono disk-size">{bytes(g.bytes)}</span>
            <span className="disk-chevron muted" aria-hidden="true">{g.rows.length ? (open === g.key ? "▾" : "▸") : ""}</span>
          </button>
          {open === g.key && <Biggest rows={g.rows} />}
        </div>
      ))}
    </div>
  );
}

function Biggest({ rows }: { rows: Row[] }) {
  const [all, setAll] = useState(false);
  const sorted = [...rows].sort((a, b) => b.bytes - a.bytes);
  const shown = all ? sorted : sorted.slice(0, SHOWN);
  return (
    <div className="disk-list">
      {shown.map((r) => (
        <div key={r.key} className="disk-item">
          <div><span className="mono">{r.name}</span>{r.what && <div className="muted">{r.what}</div>}</div>
          <span className="mono">{bytes(r.bytes)}</span>
        </div>
      ))}
      {shown.length < sorted.length && <button type="button" className="link-btn ro-keep" onClick={() => setAll(true)}>Show {sorted.length - shown.length} more</button>}
    </div>
  );
}

// CleanupButton removes old images and build cache now; it also runs by
// itself once a day.
function CleanupButton() {
  const ask = useConfirm();
  const toast = useToast();
  const qc = useQueryClient();
  const run = () => ask({
    title: "Clean up images and build cache?", confirmLabel: "Clean up", busyLabel: "Cleaning up",
    body: <>On every server, this removes images that nothing uses, except the two before the running one of each service, and build cache that is old or over its limit. Volumes stay, and so do images that Boatyard didn't build or download. It also runs by itself every day.</>,
    run: async () => {
      const r = await api.pruneImages();
      const n = r.imagesRemoved.length;
      const shipped = r.registryRemoved ? `, ${r.registryRemoved} from the registry for other servers` : "";
      toast({ title: `Freed ${bytes(r.spaceReclaimed + r.registryReclaimed)}`, body: `${count(n, "image")} removed${shipped}${r.errors?.length ? `. Not everything worked: ${r.errors[0]}` : ""}.` });
      void qc.invalidateQueries({ queryKey: ["servers"] });
      void qc.invalidateQueries({ queryKey: ["server-disk"] });
    },
  });
  return <button type="button" className="btn sm ro-hide" onClick={run}>Clean up…</button>;
}
