import { useEffect, useState } from "react";
import { Link } from "react-router";
import { useQuery, useQueryClient } from "@tanstack/react-query";
import { api } from "../../api";
import { bytes } from "../../metrics";
import { Steps, useConfirm, useOperation, useReadOnly, useToast } from "../../ui";

// SharedPostgresCard: the Postgres server shared databases live on.
export function SharedPostgresCard() {
  const q = useQuery({ queryKey: ["shared-postgres"], queryFn: api.sharedPostgres });
  const qc = useQueryClient();
  const ask = useConfirm();
  const toast = useToast();
  const readOnly = useReadOnly();
  const [started, setStarted] = useState<string>();
  const d = q.data;
  const op = useOperation(d?.activeOperationId ?? started).data;
  const over = op?.state === "succeeded" || op?.state === "failed";
  useEffect(() => { if (over) void qc.invalidateQueries({ queryKey: ["shared-postgres"] }); }, [over, qc]);
  if (!d || (!d.running && d.services.length === 0 && d.kept.length === 0 && !d.activeOperationId)) return null;
  const busy = !!d.activeOperationId || (!!op && !over);
  const plain = (v: string) => v.replace(/-alpine$/, "");
  const about = (s: number) => {
    const m = Math.ceil(s / 60);
    return m <= 1 ? "up to a minute" : m < 90 ? `about ${m} minutes` : `about ${Math.ceil(m / 60)} hours`;
  };
  const day = (t: string) => new Date(t).toLocaleDateString(undefined, { day: "numeric", month: "long" });
  const all = d.services.length === 1 ? "The shared database is" : `All ${d.services.length} shared databases are`;
  const start = (run: () => Promise<{ id: string }>) => async () => {
    setStarted((await run()).id);
    await qc.invalidateQueries({ queryKey: ["shared-postgres"] });
  };
  const upgrade = (to: string) => ask({
    title: `Upgrade shared Postgres to ${plain(to)}?`, confirmLabel: "Upgrade", busyLabel: "Starting",
    body: <>{d.services.length > 0 && <><b>{all} away for {about(d.upgradeSeconds ?? 0)}</b>, and the apps that use {d.services.length === 1 ? "it" : "them"} report errors until then. That is an estimate from the size of the data; it depends on the disk. </>}Boatyard compares both copies before it switches, and goes back to Postgres {plain(d.version)} if anything fails. The old data stays for 7 days.</>,
    run: start(api.upgradeSharedPostgres),
  });
  const back = (id: string, label: string, since: string) => ask({
    title: `Go back to ${label}?`, confirmLabel: "Go back", busyLabel: "Starting", danger: true,
    body: <>Every shared database runs on this copy again. Everything written to any of them since {day(since)} is missing from it; that newer data is kept for 7 days in turn.</>,
    run: start(() => api.restoreSharedPostgres(id)),
  });
  const drop = async (id: string, label: string) => {
    const ok = await ask({
      title: `Delete the ${label} copy?`, confirmLabel: "Delete", busyLabel: "Deleting", danger: true,
      body: <>The old data is deleted for good. The databases themselves are not touched.</>,
      run: async () => { await api.deleteSharedPostgresCopy(id); await qc.invalidateQueries({ queryKey: ["shared-postgres"] }); },
    });
    if (ok) toast({ title: `${label} copy deleted` });
  };
  return (
    <div className="card card-pad">
      <div className="card-head">
        <div className="card-title">Shared Postgres</div>
        {d.upgradeTo && !readOnly && <button type="button" className="btn sm" disabled={busy} onClick={() => upgrade(d.upgradeTo!)}>Upgrade to {plain(d.upgradeTo)}…</button>}
      </div>
      <div className="muted" style={{ fontSize: 13 }}>
        One Postgres {plain(d.version)} server on the main server for every shared database, each with its own login.{" "}
        {d.running ? <>Running, {d.databases} database{d.databases === 1 ? "" : "s"}, {bytes(d.sizeBytes)}.</> : <>Not running: it starts with the next deploy of a shared database.</>}
      </div>
      {d.restartHour !== undefined && (
        <div style={{ fontSize: 13, marginTop: 6 }}>
          It restarts once after {String(d.restartHour).padStart(2, "0")}:00 server time, when nothing else is running, to finish an update. Its databases are away for a few seconds. The hour is the one under <Link to="/update">Automatic updates</Link>.
        </div>
      )}
      {op && (!over || op.id === started) && op.steps.length > 0 && <div style={{ marginTop: 10 }}><Steps op={op} /></div>}
      {op?.state === "failed" && op.id === started && <div className="error-box" style={{ marginTop: 10 }}>{op.error}</div>}
      {d.kept.map((k) => (
        <div key={k.id} className="op-row" style={{ marginTop: 10, flexDirection: "row", alignItems: "center", justifyContent: "space-between", gap: 8, flexWrap: "wrap" }}>
          <div>
            <div style={{ fontWeight: 500, fontSize: 13 }}>Old data: {k.label}</div>
            <div className="meta">Deleted on {day(k.until)}</div>
          </div>
          {!readOnly && <div style={{ display: "flex", gap: 8 }}>
            <button type="button" className="btn sm" disabled={busy} onClick={() => back(k.id, k.label, k.since)}>Go back</button>
            <button type="button" className="btn sm" disabled={busy} onClick={() => drop(k.id, k.label)}>Delete…</button>
          </div>}
        </div>
      ))}
      {d.services.length > 0 && (
        <div className="table-wrap" style={{ marginTop: 10 }}><table className="t">
          <thead><tr><th>Service</th><th>Database</th><th>Connections</th></tr></thead>
          <tbody>
            {d.services.map((x) => (
              <tr key={x.id}>
                <td><Link to={`/p/${x.service.split(".").join("/")}`}>{x.service}</Link>{!x.deployed && <span className="muted"> · not deployed</span>}</td>
                <td className="mono">{x.database}</td>
                <td className="mono">{x.connections}</td>
              </tr>
            ))}
          </tbody>
        </table></div>
      )}
    </div>
  );
}

// SharedStorageCard: the storage server shared buckets live on.
export function SharedStorageCard() {
  const q = useQuery({ queryKey: ["shared-storage"], queryFn: api.sharedStorage });
  const qc = useQueryClient();
  const ask = useConfirm();
  const toast = useToast();
  const readOnly = useReadOnly();
  const drop = async (name: string, files: number) => {
    const ok = await ask({
      title: `Delete the files of ${name}?`, confirmLabel: "Delete", busyLabel: "Deleting", danger: true,
      body: <>Its service is gone already. {files === 1 ? "Its one file is" : `All ${files} files are`} deleted for good.</>,
      run: async () => { await api.deleteKeptBucket(name); await qc.invalidateQueries({ queryKey: ["shared-storage"] }); },
    });
    if (ok) toast({ title: `Files of ${name} deleted` });
  };
  const d = q.data;
  if (!d || (!d.running && d.services.length === 0)) return null;
  return (
    <div className="card card-pad">
      <div className="card-title">Shared storage</div>
      <div className="muted" style={{ fontSize: 13 }}>
        One storage server on the main server for every shared bucket, each with its own key.{" "}
        {d.running ? <>Running, {bytes(d.sizeBytes)}.</> : <>Not running: it starts with the next deploy of a shared bucket.</>}
      </div>
      {d.services.length > 0 && (
        <div className="table-wrap" style={{ marginTop: 10 }}><table className="t">
          <thead><tr><th>Service</th><th>Files</th><th>Size</th><th>Limit</th></tr></thead>
          <tbody>
            {d.services.map((x) => (
              <tr key={x.id}>
                <td><Link to={`/p/${x.service.split(".").join("/")}`}>{x.service}</Link>{!x.deployed && <span className="muted"> · not deployed</span>}</td>
                <td className="mono">{x.objects}</td>
                <td className="mono">{bytes(x.bytes)}</td>
                <td className="mono">{x.quota ? `${x.quota} GiB` : <span className="faint">none</span>}</td>
              </tr>
            ))}
          </tbody>
        </table></div>
      )}
      {d.kept.length > 0 && (
        <details style={{ marginTop: 10 }}>
          <summary className="muted" style={{ fontSize: 13 }}>Files of deleted services ({bytes(d.kept.reduce((n, x) => n + x.bytes, 0))})</summary>
          <div className="table-wrap" style={{ marginTop: 6 }}><table className="t">
            <thead><tr><th>Bucket</th><th>Files</th><th>Size</th><th /></tr></thead>
            <tbody>
              {d.kept.map((x) => (
                <tr key={x.bucket}>
                  <td className="mono">{x.bucket}</td>
                  <td className="mono">{x.objects}</td>
                  <td className="mono">{bytes(x.bytes)}</td>
                  <td style={{ textAlign: "right" }}>{!readOnly && <button className="btn sm danger" onClick={() => drop(x.bucket, x.objects)}>Delete</button>}</td>
                </tr>
              ))}
            </tbody>
          </table></div>
        </details>
      )}
    </div>
  );
}
