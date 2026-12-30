// Settings → Tailscale: put this server on the owner's private network, so
// backups reach a NAS at home and the panel and private services open only
// from their own devices.
import { useState } from "react";
import { Link } from "react-router";
import { useQuery, useQueryClient } from "@tanstack/react-query";
import { api, type DeviceDomain, type Tailscale, type TailscaleInput, type TailscaleNode } from "../../api";
import { describeError, Icon, useConfirm, useToast } from "../../ui";
import { copyText } from "../../clipboard";
import { Waiting } from "../../loading";
import { PrivateDomainStatus } from "../service/tailscale";

const ADMIN = "https://console.tailscale.com/admin";
const Out = ({ to, children }: { to: string; children: React.ReactNode }) => <a href={to} target="_blank" rel="noreferrer">{children}</a>;

const STATE: Record<TailscaleNode["state"], [string, string]> = {
  off: ["idle", "off"], starting: ["info", "connecting"], login: ["warn", "needs signing in"], approval: ["warn", "needs approval"], running: ["ok", "connected"], error: ["bad", "error"],
};
const StatePill = ({ n }: { n: TailscaleNode }) => <span className={"pill " + STATE[n.state][0]}>{STATE[n.state][1]}</span>;

// useSave changes the settings, saying what went wrong if they didn't take.
function useSave() {
  const qc = useQueryClient();
  const toast = useToast();
  const [busy, setBusy] = useState(false);
  const save = async (body: TailscaleInput, done?: string) => {
    setBusy(true);
    try {
      qc.setQueryData(["tailscale"], await api.setTailscale(body));
      if (done) toast({ title: done });
      return true;
    } catch (e) {
      toast({ ...describeError(e), bad: true });
      return false;
    } finally {
      setBusy(false);
    }
  };
  return { busy, save };
}

export function TailscaleSection() {
  const q = useQuery({ queryKey: ["tailscale"], queryFn: api.tailscale,
    refetchInterval: (x) => x.state.data?.enabled && [x.state.data.device, ...x.state.data.services].some((n) => n.state !== "running") ? 2000 : 15_000 });
  if (!q.data) return <Waiting q={q} what="Tailscale" />;
  const v = q.data;
  if (!v.enabled) return <Join v={v} />;
  return <>
    <ThisServer v={v} />
    {(v.device.state === "running" || v.domains.length > 0) && <Domains v={v} />}
    {v.device.state === "running" && v.services.length > 0 && <PrivateServices v={v} />}
    {v.device.state === "running" && <Rules v={v} />}
    <KeyCard key={v.keyKind + (v.tags ?? []).join()} v={v} />
    {v.device.state === "running" && <Devices v={v} />}
  </>;
}

function Join({ v }: { v: Tailscale }) {
  const { busy, save } = useSave();
  const [name, setName] = useState(v.hostname);
  const [how, setHow] = useState<"link" | "key">(v.keyKind ? "key" : "link");
  const [key, setKey] = useState("");
  const connect = () => save({ enabled: true, hostname: name.trim(), ...(how === "link" ? { key: "" } : key ? { key } : {}) });
  return (
    <form className="card card-pad" onSubmit={(e) => { e.preventDefault(); void connect(); }}>
      <div className="card-head">
        <div>
          <div className="card-title">Tailscale</div>
          <div className="muted" style={{ fontSize: 13 }}>
            A private network of your own devices, from <Out to="https://tailscale.com">tailscale.com</Out>. Put this server on it and nothing has to be open on the internet for the two to meet:
          </div>
        </div>
        <span className="pill idle">off</span>
      </div>
      <ul className="muted" style={{ margin: 0, paddingLeft: 18, fontSize: 13, display: "flex", flexDirection: "column", gap: 4 }}>
        <li>backups go straight to a NAS at home</li>
        <li>this panel, or any domain of yours, opens only from your own devices</li>
        <li>an app can use a device there, such as files on the NAS, but only the ones you name</li>
      </ul>
      <label className="field"><span>Name of this server there</span>
        <input className="input mono" value={name} onChange={(e) => setName(e.target.value.toLowerCase())} style={{ maxWidth: 360 }} /></label>
      <div className="seg sm" role="radiogroup" aria-label="Sign in with">
        <button type="button" role="radio" aria-checked={how === "link"} className={how === "link" ? "on" : ""} onClick={() => setHow("link")}>Sign in with a link</button>
        <button type="button" role="radio" aria-checked={how === "key"} className={how === "key" ? "on" : ""} onClick={() => setHow("key")}>Use a key</button>
      </div>
      {how === "link"
        ? <div className="muted" style={{ fontSize: 13 }}>You get a link to open and sign in with your Tailscale account. Tailscale asks again after about six months unless you turn key expiry off there.</div>
        : <KeyField v={v} value={key} onChange={setKey} />}
      <div><button type="submit" className="btn primary" disabled={busy || !name.trim() || (how === "key" && !key && !v.keyKind)}>{busy ? <><span className="spinner" /> Connecting…</> : "Connect"}</button></div>
    </form>
  );
}

function KeyField({ v, value, onChange }: { v: Tailscale; value: string; onChange: (k: string) => void }) {
  const tag = v.tags?.[0] ?? "tag:boatyard";
  return (
    <>
      <ol className="muted" style={{ margin: 0, paddingLeft: 18, fontSize: 13, display: "flex", flexDirection: "column", gap: 4 }}>
        <li>In Tailscale's <Out to={ADMIN + "/acls/file"}>access controls</Out>, add the tag: <span className="mono">"tagOwners": {"{"}"{tag}": ["autogroup:admin"]{"}"}</span></li>
        <li>Under <Out to={ADMIN + "/settings/trust-credentials"}>Trust credentials</Out>, make an OAuth client with only <b>Auth Keys: write</b> and that tag.</li>
        <li>Paste its secret here. This server and every private service then join by themselves, and never have to sign in again.</li>
      </ol>
      <label className="field"><span>Client secret or auth key</span>
        <input className="input mono" type="password" autoComplete="off" value={value} onChange={(e) => onChange(e.target.value.trim())} placeholder={v.keyKind ? "Unchanged" : "tskey-client-…"} />
        <small>Kept encrypted on this server. A plain auth key works too, but expires within 90 days, and new private services can't join after that.</small></label>
    </>
  );
}

function ThisServer({ v }: { v: Tailscale }) {
  const { busy, save } = useSave();
  const ask = useConfirm();
  const qc = useQueryClient();
  const n = v.device;
  const leave = () => ask({
    title: "Disconnect from Tailscale?", confirmLabel: "Disconnect", busyLabel: "Disconnecting", danger: true,
    body: <>
      This server and its private services sign out, and Boatyard forgets the key. They stay listed as expired under Machines in Tailscale until you remove them there.
      {v.reach.length > 0 && <> These stop working: {[...new Set(v.reach.map((r) => r.from))].join(", ")}.</>}
      {v.services.length > 0 && <> Private addresses of {v.services.map((s) => s.service).join(", ")} stop answering.</>}
      {v.domains.length > 0 && <> These domains stop answering: {v.domains.map((d) => d.host).join(", ")}.</>}
      {v.panelUrl && location.hostname === n.name && <b> You are using the panel through Tailscale now, so you'd lose this page.</b>}
    </>,
    run: async () => { qc.setQueryData(["tailscale"], await api.leaveTailscale()); },
  });
  return (
    <div className="card card-pad">
      <div className="card-head">
        <div>
          <div className="card-title">Tailscale</div>
          <div className="muted" style={{ fontSize: 13 }}>
            {n.state === "running" ? <>This server is <span className="mono">{n.name}</span>{n.ips?.[0] && <> (<span className="mono">{n.ips[0]}</span>)</>}.</> : <>This server joins as <span className="mono">{v.hostname}</span>.</>}
          </div>
        </div>
        <StatePill n={n} />
      </div>
      {n.state === "login" && (
        <div className="notice">
          <div className="notice-title">Sign this server in</div>
          <div className="muted" style={{ fontSize: 13 }}>Open the link, sign in with your Tailscale account and connect the device. This page notices by itself.</div>
          <div>{n.loginUrl ? <a className="btn primary" href={n.loginUrl} target="_blank" rel="noreferrer">Sign in to Tailscale <Icon name="external" size={13} /></a> : <span className="muted"><span className="spinner" /> Getting the link…</span>}</div>
        </div>
      )}
      {n.state === "approval" && <div className="notice"><div className="notice-title">Waiting for approval</div><div className="muted" style={{ fontSize: 13 }}>Your network asks an admin to approve new devices. Approve {v.hostname} under <Out to={ADMIN + "/machines"}>Machines</Out>.</div></div>}
      {n.error && <div className="error-box">{n.error}</div>}
      {n.state === "running" && n.unsaved && <div className="error-box">The sign-in isn't saved, so it ends with the next restart or update. Turn Tailscale off and on again here and sign in once more.</div>}
      {n.state === "running" && n.keyExpiry && <div className="muted" style={{ fontSize: 13 }}>The sign-in ends on {new Date(n.keyExpiry).toLocaleDateString()}. Turn off key expiry for it under <Out to={ADMIN + "/machines"}>Machines</Out>, or use an OAuth client below.</div>}
      <label className="check" style={{ alignItems: "flex-start" }}>
        <input type="checkbox" checked={v.panel} disabled={busy} style={{ marginTop: 3 }} onChange={(e) => void save({ panel: e.target.checked })} />
        <span>Open this panel there too
          <span className="muted" style={{ display: "block", fontSize: 12 }}>
            {v.panelUrl ? <>At <a href={v.panelUrl} target="_blank" rel="noreferrer">{v.panelUrl.replace(/^https?:\/\//, "")}</a>, from your own devices. You still sign in.</> : "At this server's name, from your own devices. You still sign in."}
            {" "}Its public address keeps working until you remove it under <Link to="/settings/domains">Domains</Link>.
          </span></span>
      </label>
      {n.state === "running" && n.httpsOff && (v.panel || v.services.length > 0) && (
        <div className="muted" style={{ fontSize: 13 }}>Addresses open over http://, which Tailscale encrypts on the way. For https://, turn on HTTPS certificates under <Out to={ADMIN + "/dns"}>DNS</Out>; the names then appear in public certificate logs.</div>
      )}
      {n.certError && <div className="muted" style={{ fontSize: 13 }}>No certificate yet, so it opens over http://: {n.certError}</div>}
      <div style={{ display: "flex", gap: 8, flexWrap: "wrap" }}>
        <button type="button" className="btn" disabled={busy} onClick={() => void save({ enabled: false }, "Tailscale is off")} title="Keeps the sign-in, so you can turn it on again">Turn off</button>
        <button type="button" className="btn" onClick={() => void leave()}>Disconnect…</button>
      </div>
    </div>
  );
}

const none: DeviceDomain = { host: "", device: "", port: 0 };

// Domains lists the owner's domains that only open on the network, and keeps
// the ones that lead to another device there.
function Domains({ v }: { v: Tailscale }) {
  const { busy, save } = useSave();
  const ask = useConfirm();
  const [add, setAdd] = useState<DeviceDomain | null>(null);
  const devices: DeviceDomain[] = v.domains.filter((d) => d.device).map((d) => ({ host: d.host, device: d.device!, port: d.port!, ...(d.deviceHttps ? { https: true } : {}) }));
  const remove = (host: string) => void ask({
    title: `Remove ${host}?`, confirmLabel: "Remove", busyLabel: "Removing", danger: true,
    body: <>It stops answering, and Boatyard removes the DNS record it made for it.</>,
    run: async () => { if (!await save({ domains: devices.filter((d) => d.host !== host) })) throw new Error("It wasn't removed"); },
  });
  const change = (x: Partial<DeviceDomain>) => setAdd((d) => ({ ...(d ?? none), ...x }));
  return (
    <div className="card card-pad">
      <div className="card-head">
        <div>
          <div className="card-title">Domains only your devices open</div>
          <div className="muted" style={{ fontSize: 13 }}>They point at this server's address here, and Boatyard passes visits on. For a service, add the domain on its Domains page; for another device, such as a NAS, add it here.</div>
        </div>
        {!add && <button type="button" className="btn sm" onClick={() => setAdd(none)}><Icon name="plus" size={13} /> Domain for a device</button>}
      </div>
      {v.domains.map((d) => (
        <div key={d.host} style={{ display: "flex", gap: 12, alignItems: "flex-start", fontSize: 13 }}>
          <div style={{ flex: 1, minWidth: 0, display: "flex", flexDirection: "column", gap: 4 }}>
            <PrivateDomainStatus state={d} ip={v.device.ips?.[0]} />
            <span className="muted">Leads to {d.service ? <Link to={`/p/${d.service.split(".").join("/")}/domains`}>{d.service}</Link> : <span className="mono">{d.deviceHttps ? "https://" : ""}{d.device}:{d.port}</span>}</span>
          </div>
          {d.device && <button type="button" className="icon-btn" disabled={busy} aria-label={`Remove ${d.host}`} title="Remove" onClick={() => remove(d.host)}><Icon name="x" size={15} /></button>}
        </div>
      ))}
      {add && (
        <form style={{ display: "flex", flexDirection: "column", gap: 12 }} onSubmit={(e) => { e.preventDefault(); void save({ domains: [...devices, add] }, "Added").then((ok) => { if (ok) setAdd(null); }); }}>
          <div className="row" style={{ alignItems: "flex-end", flexWrap: "wrap" }}>
            <label className="field" style={{ flex: "3 1 200px" }}><span>Domain</span>
              <input className="input" value={add.host} autoFocus placeholder="nas.example.com" onChange={(e) => change({ host: e.target.value.trim().toLowerCase() })} /></label>
            <label className="field" style={{ flex: "2 1 160px" }}><span>Device or its 100.x address</span>
              <input className="input mono" value={add.device} list="domain-devices" placeholder="nas" onChange={(e) => change({ device: e.target.value.trim().toLowerCase() })} /></label>
            <label className="field" style={{ flex: "1 1 80px" }}><span>Port</span>
              <input className="input mono" value={add.port || ""} inputMode="numeric" placeholder="5000" onChange={(e) => change({ port: Number(e.target.value.replace(/\D/g, "")) })} /></label>
          </div>
          <datalist id="domain-devices">{v.devices.map((d) => <option key={d.fullName} value={d.name} />)}</datalist>
          <label className="check"><input type="checkbox" checked={!!add.https} onChange={(e) => change({ https: e.target.checked || undefined })} /> The device itself answers over https:// on that port</label>
          <div style={{ display: "flex", gap: 8 }}>
            <button type="submit" className="btn primary" disabled={busy || !add.host || !add.device || !add.port}>{busy ? <><span className="spinner" /> Adding…</> : "Add"}</button>
            <button type="button" className="btn" onClick={() => setAdd(null)}>Cancel</button>
          </div>
          <div className="faint" style={{ fontSize: 12 }}>Everyone on your network who reaches this server can open it, even if your Tailscale rules keep them from the device itself.</div>
        </form>
      )}
    </div>
  );
}

function PrivateServices({ v }: { v: Tailscale }) {
  return (
    <div className="card card-pad">
      <div>
        <div className="card-title">Services that are devices of their own</div>
        <div className="muted" style={{ fontSize: 13 }}>Only needed for Tailscale rules of their own, or a database. Set on the service's Domains page, under Tailscale.</div>
      </div>
      {v.services.map((s) => (
        <div key={s.serviceId} style={{ display: "flex", gap: 12, alignItems: "center", flexWrap: "wrap", fontSize: 13 }}>
          <Link to={`/p/${s.service.split(".").join("/")}/domains`} style={{ flex: "1 1 180px" }}>{s.service}</Link>
          <span style={{ flex: "2 1 220px", overflowWrap: "anywhere" }}>
            {s.state === "login" && s.loginUrl ? <Out to={s.loginUrl}>Sign in to Tailscale</Out> : s.error ? <span style={{ color: "var(--bad-text)" }}>{s.error}</span> :
              s.url ? <Out to={s.url}>{s.url.replace(/^https?:\/\//, "")}</Out> : <span className="mono">{s.name || s.hostname}</span>}
          </span>
          <StatePill n={s} />
        </div>
      ))}
    </div>
  );
}

function Rules({ v }: { v: Tailscale }) {
  const toast = useToast();
  const tagged = (v.device.tags ?? []).length > 0;
  return (
    <div className="card card-pad">
      <div>
        <div className="card-title">Keep a hacked server out of your home</div>
        <div className="muted" style={{ fontSize: 13 }}>Tailscale lets every device reach every other one until you say otherwise. With these rules, whoever breaks into this server still only reaches what Boatyard needs.</div>
      </div>
      {v.reach.length > 0 && (
        <ul style={{ margin: 0, paddingLeft: 18, fontSize: 13, display: "flex", flexDirection: "column", gap: 4 }}>
          {v.reach.map((r, i) => <li key={i}>{r.from} → <span className="mono">{r.device}:{r.port}</span>{!r.known && <span style={{ color: "var(--warn)" }}> · not on the network</span>}</li>)}
        </ul>
      )}
      {!tagged && <div className="notice"><div className="notice-title">These rules need the tag</div><div className="muted" style={{ fontSize: 13 }}>This server signed in as you, so Tailscale treats it like your own laptop. Add the tag <span className="mono">{v.tags?.[0] ?? "tag:boatyard"}</span> to it under <Out to={ADMIN + "/machines"}>Machines</Out> (Edit ACL tags), or disconnect and join with an OAuth client.</div></div>}
      <div className="diff code" style={{ whiteSpace: "pre", maxHeight: 320, overflow: "auto" }}>{v.policy}</div>
      <div style={{ display: "flex", gap: 8, flexWrap: "wrap", alignItems: "center" }}>
        <button type="button" className="btn sm" onClick={() => copyText(v.policy).then(() => toast({ title: "Copied" }))}><Icon name="copy" size={13} /> Copy</button>
        <Out to={ADMIN + "/acls/file"}>Open Tailscale's access controls</Out>
      </div>
      <div className="faint" style={{ fontSize: 12 }}>Rules only add up: a rule there that allows everything (Tailscale's default) must go for these to mean anything. If you have rules of your own, merge them by hand. Come back when you add a location or a device.</div>
    </div>
  );
}

function KeyCard({ v }: { v: Tailscale }) {
  const { busy, save } = useSave();
  const [open, setOpen] = useState(false);
  const [key, setKey] = useState("");
  const [tags, setTags] = useState((v.tags ?? []).join(", "));
  const list = tags.split(",").map((t) => t.trim()).filter(Boolean);
  return (
    <div className="card card-pad">
      <div className="card-head">
        <div>
          <div className="card-title">Joining by itself</div>
          <div className="muted" style={{ fontSize: 13 }}>
            {v.keyKind === "oauth" ? "An OAuth client is saved: new private services join without you." : v.keyKind === "auth" ? "An auth key is saved. It expires within 90 days; an OAuth client doesn't." : "No key is saved: a service that becomes a device of its own shows a link to sign in with. Domains need none."}
          </div>
        </div>
        <div style={{ display: "flex", gap: 8 }}>
          {v.keyKind && <button type="button" className="btn sm" disabled={busy} onClick={() => void save({ key: "" }, "Key forgotten")}>Forget it</button>}
          {!open && <button type="button" className="btn sm" onClick={() => setOpen(true)}>{v.keyKind ? "Change" : "Add a key"}</button>}
        </div>
      </div>
      {open && (
        <form style={{ display: "flex", flexDirection: "column", gap: 14 }} onSubmit={(e) => { e.preventDefault(); void save({ ...(key ? { key } : {}), tags: list }, "Saved").then((ok) => { if (ok) setOpen(false); }); }}>
          <KeyField v={v} value={key} onChange={setKey} />
          <label className="field"><span>Tags</span><input className="input mono" value={tags} onChange={(e) => setTags(e.target.value)} placeholder="tag:boatyard" style={{ maxWidth: 360 }} />
            <small>The OAuth client's own. What has joined already keeps its tags until you disconnect.</small></label>
          <div style={{ display: "flex", gap: 8 }}>
            <button type="submit" className="btn primary" disabled={busy || (!key && list.join() === (v.tags ?? []).join())}>Save</button>
            <button type="button" className="btn" onClick={() => { setOpen(false); setKey(""); }}>Cancel</button>
          </div>
        </form>
      )}
    </div>
  );
}

function Devices({ v }: { v: Tailscale }) {
  return (
    <div className="card card-pad">
      <div>
        <div className="card-title">Devices this server sees</div>
        <div className="muted" style={{ fontSize: 13 }}>Use the names anywhere in Boatyard, for example as the host of a <Link to="/settings/backups">backup location</Link>.</div>
      </div>
      {v.devices.length === 0 && <div className="muted" style={{ fontSize: 13 }}>None. If you wrote access rules, one has to let this server reach the device.</div>}
      {v.devices.map((d) => (
        <div key={d.fullName} style={{ display: "flex", gap: 10, alignItems: "center", fontSize: 13 }}>
          <span className="dot" style={{ background: d.online ? "var(--ok)" : "var(--faint)" }} />
          <span className="mono" style={{ flex: 1, overflowWrap: "anywhere" }}>{d.name}</span>
          <span className="muted">{d.online ? "" : "offline"}{d.os ? `${d.online ? "" : " · "}${d.os}` : ""}</span>
        </div>
      ))}
    </div>
  );
}
