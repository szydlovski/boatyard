// A service and the owner's Tailscale network: an address there that only
// their own devices open, and the devices there it may connect to.
import { Link } from "react-router";
import { useQuery } from "@tanstack/react-query";
import { api, type Service, type Spec } from "../../api";
import { Help, Icon, useToast } from "../../ui";
import { copyText } from "../../clipboard";
import type { Edit } from "./draft";

export function PrivateLink({ url }: { url: string }) {
  const toast = useToast();
  const text = url.replace(/^https?:\/\//, "");
  const inner = <><Icon name="lock" size={12} /> {text}</>;
  const style = { display: "inline-flex", gap: 6, alignItems: "center", overflowWrap: "anywhere" as const };
  const title = "Private: only devices on your Tailscale network open it";
  if (text !== url) return <a href={url} target="_blank" rel="noreferrer" title={title} style={style}>{inner}</a>;
  return <button type="button" className="btn sm" title={title + ". Copy"} onClick={() => copyText(url).then(() => toast({ title: "Copied" }))}>{inner}</button>;
}

const defaultPort = (s: Service) => s.spec?.domains?.find((d) => !d.redirect)?.port || (s.kind === "bucket" ? 3900 : s.kind === "compose" || s.kind === "static" ? 80 : 3000);

export function TailscaleCard({ s, e, locked }: { s: Service; e: Edit; locked: boolean }) {
  const net = useQuery({ queryKey: ["tailscale"], queryFn: api.tailscale, staleTime: 10_000, refetchInterval: 15_000, retry: false }).data;
  const t = e.draft.tailscale;
  if (!net || (!net.enabled && !t && !s.spec?.tailscale)) return null;
  const p = t?.private;
  const reach = t?.reach ?? [];
  const patch = (x: Partial<NonNullable<Spec["tailscale"]>>) => e.set((d) => ({ ...d, tailscale: { ...d.tailscale, ...x } }));
  const setPrivate = (x: Partial<NonNullable<typeof p>>) => patch({ private: { ...p, ...x } });
  const node = net.services.find((n) => n.serviceId === s.id);
  const saved = !!s.spec?.tailscale?.private;
  const name = p?.name || `${s.name}-${s.environment}-${s.project}`;
  const domains = e.draft.domains.length, ports = (e.draft.ports ?? []).length;
  const connects = s.kind === "app" || s.kind === "compose";
  const web = s.kind !== "database";
  return (
    <fieldset className="lock-set" disabled={locked}>
      <div className="card card-pad" id="tailscale">
        <div className="card-title" style={{ display: "flex", alignItems: "center", gap: 6 }}>
          Tailscale
          <Help>Your own devices, on your <Link to="/settings/tailscale">Tailscale network</Link>. The private address is a device of its own there, so you can also give it access rules of its own.</Help>
        </div>
        {!net.enabled && <div className="notice"><div className="muted" style={{ fontSize: 13 }}>This server isn't on a Tailscale network, so these settings do nothing. Join one in <Link to="/settings/tailscale">Settings → Tailscale</Link>.</div></div>}

        <label className="check" style={{ alignItems: "flex-start" }}>
          <input type="checkbox" checked={!!p} style={{ marginTop: 3 }}
            onChange={(ev) => patch({ private: ev.target.checked ? { ...(web && s.kind !== "static" ? { port: defaultPort(s) } : {}), ...(s.kind === "compose" ? { target: s.spec?.domains?.[0]?.target } : {}) } : undefined })} />
          <span>Private address
            <span className="muted" style={{ display: "block", fontSize: 12 }}>{web ? "Open it from your own devices, without a public domain." : "Use it from your own devices, without a public port."}</span></span>
        </label>
        {p && (
          <>
            <div className="row" style={{ alignItems: "flex-end", flexWrap: "wrap" }}>
              <label className="field" style={{ flex: "3 1 220px" }}><span>Name on the network</span>
                <input className="input mono" value={p.name ?? ""} placeholder={`${s.name}-${s.environment}-${s.project}`}
                  onChange={(ev) => setPrivate({ name: ev.target.value.toLowerCase().replace(/[^a-z0-9-]/g, "-") || undefined })} /></label>
              {s.kind === "compose" && <label className="field" style={{ flex: "1 1 110px" }}><span>Compose service</span>
                <input className="input mono" value={p.target ?? ""} onChange={(ev) => setPrivate({ target: ev.target.value || undefined })} /></label>}
              {s.kind === "bucket" ? <label className="field" style={{ flex: "1 1 140px" }}><span>Serves</span>
                <select className="select" value={p.port === 3902 ? 3902 : 3900} onChange={(ev) => setPrivate({ port: Number(ev.target.value) })}>
                  <option value={3900}>S3 API</option><option value={3902}>Public files (read-only)</option>
                </select></label>
                : web && s.kind !== "static" && <label className="field" style={{ flex: "1 1 80px" }}><span>Port</span>
                  <input className="input mono" value={p.port || ""} inputMode="numeric" onChange={(ev) => setPrivate({ port: Number(ev.target.value.replace(/\D/g, "")) || undefined })} /></label>}
            </div>
            <div style={{ fontSize: 13 }}>
              {!saved ? <span className="muted">{name}{net.network ? "." + net.network : ""}, once you save and deploy.</span>
                : node?.state === "login" ? <>This address needs signing in once: {node.loginUrl ? <a href={node.loginUrl} target="_blank" rel="noreferrer">sign in to Tailscale</a> : "the link is on its way"}. <span className="muted">With an OAuth client in <Link to="/settings/tailscale">Settings</Link>, new addresses join by themselves.</span></>
                  : node?.state === "approval" ? <>Waits for your approval in <a href="https://console.tailscale.com/admin/machines" target="_blank" rel="noreferrer">Tailscale's admin console</a>.</>
                    : node?.state === "error" ? <span style={{ color: "var(--bad-text)" }}>{node.error}</span>
                      : s.privateUrl ? <PrivateLink url={s.privateUrl} /> : <span className="muted">Connecting…</span>}
            </div>
            {(domains > 0 || ports > 0) && (
              <div className="notice quiet" style={{ fontSize: 13 }}>
                <div>It also stays open on the internet, through its {[domains > 0 && (domains === 1 ? "domain" : "domains"), ports > 0 && (ports === 1 ? "TCP port" : "TCP ports")].filter(Boolean).join(" and ")}.</div>
                {!e.locked && <div><button type="button" className="btn sm" onClick={() => e.set((d) => ({ ...d, domains: [], ports: undefined }))}>Make it private only</button></div>}
              </div>
            )}
          </>
        )}

        {connects && (
          <>
            <div style={{ borderTop: "1px solid var(--line)", paddingTop: 14 }}>
              <div style={{ fontSize: 14 }}>Devices it may connect to</div>
              <div className="muted" style={{ fontSize: 12 }}>{s.name} uses the device's name, such as <span className="mono">http://{net.devices[0]?.name ?? "nas"}:9000</span>. Everything not listed here stays closed to it.</div>
            </div>
            {reach.map((r, i) => {
              const at = r.lastIndexOf(":"), host = at < 0 ? r : r.slice(0, at), port = at < 0 ? "" : r.slice(at + 1);
              const set = (h: string, q: string) => patch({ reach: reach.map((x, j) => (j === i ? `${h}:${q}` : x)) });
              const dev = net.devices.find((d) => d.name === host || d.fullName === host);
              return (
                <div key={i}>
                  <div className="row" style={{ alignItems: "flex-end", flexWrap: "wrap" }}>
                    <label className="field" style={{ flex: "3 1 200px" }}><span>Device</span>
                      <input className="input mono" value={host} list="tailscale-devices" placeholder="nas" autoFocus={!host} onChange={(ev) => set(ev.target.value.trim().toLowerCase().replace(/:/g, ""), port)} /></label>
                    <label className="field" style={{ flex: "1 1 80px" }}><span>Port</span>
                      <input className="input mono" value={port} inputMode="numeric" placeholder="9000" onChange={(ev) => set(host, ev.target.value.replace(/\D/g, ""))} /></label>
                    <button type="button" className="icon-btn" style={{ marginBottom: 5 }} aria-label={`Remove ${host || "device"}`} title="Remove"
                      onClick={() => patch({ reach: reach.filter((_, j) => j !== i) })}><Icon name="x" size={15} /></button>
                  </div>
                  {host && net.device.state === "running" && !dev && <small className="faint" style={{ fontSize: 12 }}>This server sees no device with that name.</small>}
                  {dev && !dev.online && <small className="faint" style={{ fontSize: 12 }}>{dev.name} is offline now.</small>}
                </div>
              );
            })}
            <datalist id="tailscale-devices">{net.devices.map((d) => <option key={d.fullName} value={d.name} />)}</datalist>
            <div><button type="button" className="btn sm" onClick={() => patch({ reach: [...reach, ":"] })}><Icon name="plus" size={13} /> Add device</button></div>
          </>
        )}
      </div>
    </fieldset>
  );
}
