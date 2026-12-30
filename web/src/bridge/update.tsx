import { useState } from "react";
import { useQuery, useQueryClient } from "@tanstack/react-query";
import { ago, describeError, useConfirm, useToast } from "../ui";
import { ApiError } from "../api";
import { Waiting } from "../loading";
import { VersionNotes } from "../notes";
import { startUpdating } from "../updating";
import { bridge, type UpdateInfo } from "./api";

const sleep = (ms: number) => new Promise((r) => setTimeout(r, ms));

// downloaded waits until Bridge has the new version and starts it. It throws
// why, when that didn't work.
async function downloaded(since: string) {
  for (;;) {
    await sleep(1000);
    try {
      const u = await bridge.update("no");
      if (u.installing) continue;
      if ((await bridge.system()).startedAt !== since) return;
      if (u.failed) throw new Error(`The update failed: ${u.failed.error}. Nothing was changed.`);
      return;
    } catch (e) {
      if (e instanceof ApiError && (e.status === 0 || e.status >= 500)) return; // it restarts
      throw e;
    }
  }
}

// UpdateCard: is there a newer Bridge, what changed, install it.
export function UpdateCard() {
  const qc = useQueryClient();
  const ask = useConfirm();
  const toast = useToast();
  const [checking, setChecking] = useState(false);
  const q = useQuery({ queryKey: ["update"], queryFn: () => bridge.update(), staleTime: 10 * 60_000, refetchInterval: (x) => (x.state.data?.installing ? 2000 : false) });
  const u = q.data;
  if (!u) return <Waiting q={q} what="the newest version" />;
  const check = async () => {
    setChecking(true);
    try { qc.setQueryData(["update"], await bridge.update("now")); }
    catch (e) { toast({ ...describeError(e), bad: true }); }
    finally { setChecking(false); }
  };
  const install = async () => {
    let since = "";
    const ok = await ask({
      title: `Update Bridge to ${u.latest}?`, confirmLabel: "Update and restart", busyLabel: "Downloading",
      body: <>Bridge checks the download and restarts, which takes a few seconds. Your instances keep running and report again by themselves. If the new version doesn't start, {u.current} comes back with its data.</>,
      run: async () => {
        since = (await bridge.system()).startedAt;
        await bridge.install(u.latest!);
        await downloaded(since);
      },
    });
    if (ok) startUpdating(since, u.versions);
    else void qc.invalidateQueries({ queryKey: ["update"] });
  };
  return (
    <>
      {u.failed && (
        <div className="notice">
          <div className="notice-title">The update to {u.failed.version} didn't work</div>
          <div style={{ fontSize: 13 }}>Bridge {u.current} runs on with its data. What went wrong, {ago(u.failed.at)}: {u.failed.error}.</div>
        </div>
      )}
      <div className={"card card-pad update-hero" + (u.latest ? " available" : "")}>
        <div className="update-hero-title">{title(u)}</div>
        {u.latest && (
          <>
            <div style={{ fontSize: 13, color: "var(--text-2)" }}>
              You're on {u.current}.{u.publishedAt && <> Released {ago(u.publishedAt)}.</>}
              {" "}{u.cannot ? <>Bridge can't update itself: {u.cannot}. Run the install command on its server instead; your settings and data stay.</> : "Updating takes a few seconds, and if the new version doesn't start, this one comes back by itself."}
            </div>
            <div style={{ display: "flex", gap: 8, flexWrap: "wrap" }}>
              {!u.cannot && <button type="button" className="btn primary" disabled={!!u.installing} onClick={install}>{u.installing ? <><span className="spinner" /> Installing {u.installing}…</> : <>Update to {u.latest}</>}</button>}
              {u.url && <a className="btn" href={u.url} target="_blank" rel="noreferrer">Release on GitHub</a>}
            </div>
            <div className="update-notes">
              <div className="card-title" style={{ fontSize: 13 }}>What's new</div>
              <VersionNotes versions={u.versions ?? []} />
            </div>
          </>
        )}
        {!u.latest && u.devBuild && <div className="muted" style={{ fontSize: 13 }}>A development or custom build, not a release. Only a release that is newer is offered.</div>}
        {u.error && <div className="muted" style={{ fontSize: 13 }}>Couldn't look for updates: {u.error}.</div>}
        <div className="muted" style={{ fontSize: 12, display: "flex", gap: 6, alignItems: "center", flexWrap: "wrap" }}>
          {u.checkedAt && <>Checked {ago(u.checkedAt)} ·</>}
          <button type="button" className="linkish" disabled={checking} onClick={check}>{checking ? "checking…" : "check now"}</button>
        </div>
      </div>
    </>
  );
}

function title(u: UpdateInfo) {
  if (u.latest) return <><span className="pill info">New</span> Boatyard Bridge {u.latest} is available</>;
  if (u.devBuild) return <><span className="pill info">Unreleased build</span> Boatyard Bridge {u.current}</>;
  if (u.error || !u.checkedAt) return <>Boatyard Bridge {u.current}</>;
  return <><span className="pill ok">Up to date</span> Boatyard Bridge {u.current}</>;
}
