import { useEffect, useRef, useState } from "react";
import { useMutation } from "@tanstack/react-query";
import { describeError, Dialog, useTick } from "../ui";
import { CopyField } from "../pages/settings/copyField";
import { bridge } from "./api";
import { useOverview } from "./parts";

// AddInstance shows a join code and waits for whoever uses it.
export function AddInstance({ onClose }: { onClose: () => void }) {
  useTick(1000);
  const code = useMutation({ mutationFn: bridge.joinCode });
  const make = code.mutate;
  const asked = useRef(false);
  useEffect(() => { if (!asked.current) { asked.current = true; make(); } }, [make]);
  const q = useOverview();
  const [before, setBefore] = useState<string[] | null>(null);
  if (!before && q.data) setBefore(q.data.instances.map((x) => x.id));
  const joined = before && q.data?.instances.find((x) => !before.includes(x.id));
  const left = code.data ? Math.max(0, Math.ceil((Date.parse(code.data.expires) - Date.now()) / 60_000)) : 0;
  return (
    <Dialog title="Add an instance" onClose={onClose} footer={<button type="button" className={"btn" + (joined ? " primary" : "")} onClick={onClose}>{joined ? "Done" : "Close"}</button>}>
      {joined ? <div><span style={{ color: "var(--ok)" }}>●</span> <b>{joined.name}</b> has joined.</div> : <>
        {code.error ? <div className="error-box"><b>{describeError(code.error).title}</b></div>
          : !code.data ? <div className="muted"><span className="spinner" /> Making a code…</div>
          : left === 0 ? <div className="error-box">This code has expired. <button type="button" className="link-btn" onClick={() => make()}>Make a new one</button></div>
          : <CopyField label="Join code" value={code.data.code} hint={`Works once, for another ${left} min.`} />}
        <ol className="muted" style={{ margin: 0, paddingLeft: 18, fontSize: 13, display: "flex", flexDirection: "column", gap: 6 }}>
          <li>Open the Passify you want to add, and go to <b>Settings → Passify Bridge</b>. It needs Passify 2.2 or newer.</li>
          <li>Paste the code there. Passify shows what it is going to tell Bridge before it connects.</li>
          <li>Decide there whether Bridge sends that instance's notifications.</li>
        </ol>
        {code.data && left > 0 && <div className="muted" style={{ fontSize: 13 }}><span className="spinner" /> Waiting for it to join…</div>}
      </>}
    </Dialog>
  );
}
