// A service and the owner's Tailscale network: an address there that only
// their own devices open, and the devices there it may connect to.
import { Link } from "react-router";
import { useQuery } from "@tanstack/react-query";
import { api, type PrivateDomainState, type Service, type Spec, type Tailscale } from "../../api";
import { Help, Icon, useToast } from "../../ui";
import { copyText } from "../../clipboard";
import { DNSPill, managedZone, TakeOver, useDNS } from "../../dns";
import { openOnTailscale, type Edit, type PrivateRow } from "./draft";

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

// PrivateDomains are the owner's own domains that point at this server's
// address on the Tailscale network.
function PrivateDomains({ s, e, net }: { s: Service; e: Edit; net: Tailscale }) {
  const dns = useDNS().data;
  const rows = e.draft.privateDomains;
  const change = (f: (r: PrivateRow[]) => PrivateRow[]) => e.set((d) => ({ ...d, privateDomains: f(d.privateDomains) }));
  const set = (i: number, x: Partial<PrivateRow>) => change((r) => r.map((y, j) => (j === i ? { ...y, ...x } : y)));
  const first = e.draft.domains.find((d) => !d.redirect);
  const add = () => change((r) => [...r, { host: "", pathsText: "", port: r[0]?.port ?? defaultPort(s), ...(s.kind === "compose" ? { target: r[0]?.target ?? first?.target } : {}) }]);
  const saved = new Set((s.spec?.tailscale?.domains ?? []).map((d) => d.host));
  return (
    <>
      <div>
        <div style={{ fontSize: 14 }}>Domains only your devices open</div>
        <div className="muted" style={{ fontSize: 12 }}>Any domain of yours, with HTTPS. It leads to this server's address on your network, so there's no new device to sign in.</div>
      </div>
      {rows.map((d, i) => {
        const host = d.host.trim().toLowerCase();
        const zone = host ? managedZone(dns, host) : null;
        return (
          <div key={i} style={{ display: "flex", flexDirection: "column", gap: 8 }}>
            <div className="row" style={{ alignItems: "flex-end", flexWrap: "wrap" }}>
              <label className="field" style={{ flex: "3 1 220px" }}><span>Domain</span>
                <input className="input" value={d.host} placeholder="app.example.com" autoFocus={!d.host} onChange={(ev) => set(i, { host: ev.target.value })} /></label>
              <label className="field" style={{ flex: "2 1 140px" }}><span>Paths</span>
                <input className="input mono" value={d.pathsText} placeholder="/ (everything)" onChange={(ev) => set(i, { pathsText: ev.target.value })} /></label>
              {s.kind === "compose" && <label className="field" style={{ flex: "1 1 110px" }}><span>Compose service</span>
                <input className="input mono" value={d.target ?? ""} onChange={(ev) => set(i, { target: ev.target.value || undefined })} /></label>}
              {s.kind === "bucket" ? <label className="field" style={{ flex: "1 1 140px" }}><span>Serves</span>
                <select className="select" value={d.port === 3902 ? 3902 : 3900} onChange={(ev) => set(i, { port: Number(ev.target.value) })}>
                  <option value={3900}>S3 API</option><option value={3902}>Public files (read-only)</option>
                </select></label>
                : s.kind !== "static" && <label className="field" style={{ flex: "1 1 80px" }}><span>Port</span>
                  <input className="input mono" value={d.port || ""} inputMode="numeric" onChange={(ev) => set(i, { port: Number(ev.target.value.replace(/\D/g, "")) || undefined })} /></label>}
              <button type="button" className="icon-btn" style={{ marginBottom: 5 }} aria-label={`Remove ${host || "domain"}`} title="Remove"
                onClick={() => change((r) => r.filter((_, j) => j !== i))}><Icon name="x" size={15} /></button>
            </div>
            {host && <div style={{ fontSize: 13 }}>
              {saved.has(host) ? <PrivateDomainStatus state={s.privateDomains?.find((x) => x.host === host)} ip={net.device.ips?.[0]} />
                : <span className="muted">{zone ? `Boatyard makes the DNS record and the certificate through ${zone.connection} once you save and deploy.` : <NoZone host={host} ip={net.device.ips?.[0]} />}</span>}
            </div>}
          </div>
        );
      })}
      <div><button type="button" className="btn sm" onClick={add}><Icon name="plus" size={13} /> Add domain</button></div>
    </>
  );
}

function NoZone({ host, ip }: { host: string; ip?: string }) {
  return <>No connected Cloudflare zone covers {host}. <Link to="/settings/network">Connect it</Link> for the DNS record and HTTPS; or point it at {ip ? <span className="mono">{ip}</span> : "this server's Tailscale address"} yourself and it opens over http://, which Tailscale encrypts on the way.</>;
}

// PrivateDomainStatus says how one deployed domain on the network is doing.
export function PrivateDomainStatus({ state: x, ip }: { state?: PrivateDomainState; ip?: string }) {
  const h = useDNS().data?.hosts.find((y) => y.host === x?.host);
  if (!x) return <span className="muted">Works after the next deploy.</span>;
  return (
    <span style={{ display: "inline-flex", gap: 8, alignItems: "center", flexWrap: "wrap" }}>
      <PrivateLink url={x.url} />
      {x.certState === "no_zone" ? <span className="muted"><NoZone host={x.host} ip={ip} /></span> : <>
        {h && <DNSPill h={h} />}
        {h && !["ok", "created", "updated"].includes(h.state) && <span className="muted">{h.message}</span>}
        {h && <TakeOver h={h} />}
        {x.certState === "issuing" ? <span className="muted"><span className="spinner" /> Getting the certificate, about a minute</span>
          : x.certState === "error" ? <span style={{ color: "var(--warn)" }}>No certificate yet, so it opens over http://: {x.certError}</span>
            : x.notAfter && <span className="muted">Certificate until {new Date(x.notAfter).toLocaleDateString()}, renewed by itself</span>}
      </>}
    </span>
  );
}

export function TailscaleCard({ s, e, locked }: { s: Service; e: Edit; locked: boolean }) {
  const net = useQuery({ queryKey: ["tailscale"], queryFn: api.tailscale, staleTime: 10_000, refetchInterval: 15_000, retry: false }).data;
  const t = e.draft.tailscale;
  if (!net || (!net.enabled && !t && !e.draft.privateDomains.length && !s.spec?.tailscale)) return null;
  const p = t?.private;
  const reach = t?.reach ?? [];
  const patch = (x: Partial<NonNullable<Spec["tailscale"]>>) => e.set((d) => ({ ...d, tailscale: { ...d.tailscale, ...x } }));
  const setPrivate = (x: Partial<NonNullable<typeof p>>) => patch({ private: { ...p, ...x } });
  const node = net.services.find((n) => n.serviceId === s.id);
  const saved = !!s.spec?.tailscale?.private;
  const name = p?.name || `${s.name}-${s.environment}-${s.project}`;
  const mine = e.draft.privateDomains, open = e.draft.domains, ports = (e.draft.ports ?? []).length;
  const connects = s.kind === "app" || s.kind === "compose";
  const web = s.kind !== "database";
  return (
    <fieldset className="lock-set" disabled={locked}>
      <div className="card card-pad" id="tailscale">
        <div className="card-title" style={{ display: "flex", alignItems: "center", gap: 6 }}>
          Tailscale
          <Help>Your own devices, on your <Link to="/settings/tailscale">Tailscale network</Link>. Nothing here opens on the internet.</Help>
        </div>
        {!net.enabled && <div className="notice"><div className="muted" style={{ fontSize: 13 }}>This server isn't on a Tailscale network, so these settings do nothing. Join one in <Link to="/settings/tailscale">Settings → Tailscale</Link>.</div></div>}

        {web && <PrivateDomains s={s} e={e} net={net} />}

        <label className="check" style={{ alignItems: "flex-start" }}>
          <input type="checkbox" checked={!!p} style={{ marginTop: 3 }}
            onChange={(ev) => patch({ private: ev.target.checked ? { ...(web && s.kind !== "static" ? { port: defaultPort(s) } : {}), ...(s.kind === "compose" ? { target: s.spec?.domains?.[0]?.target } : {}) } : undefined })} />
          <span>{web ? "A device of its own" : "Private address"}
            <span className="muted" style={{ display: "block", fontSize: 12 }}>{web ? "Its own name on the network, for a service that needs Tailscale rules of its own. It signs in once, like any device." : "Use it from your own devices, without a public port."}</span></span>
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
          </>
        )}
        {(p || mine.length > 0) && (open.length > 0 || ports > 0) && (
          <div className="notice quiet" style={{ fontSize: 13 }}>
            <div>It also stays open on the internet, through its {[open.length > 0 && (open.length === 1 ? "domain" : "domains"), ports > 0 && (ports === 1 ? "TCP port" : "TCP ports")].filter(Boolean).join(" and ")}.</div>
            {!e.locked && <div><button type="button" className="btn sm" onClick={() => e.set((d) => ({ ...(web ? openOnTailscale(d, d.domains) : d), ports: undefined }))}>Make it private only</button></div>}
          </div>
        )}

        {connects && (
          <>
            <div style={{ borderTop: "1px solid var(--line)", paddingTop: 14 }}>
              <div style={{ fontSize: 14 }}>Devices it may connect to</div>
              <div className="muted" style={{ fontSize: 12 }}>{s.name} uses the device's name, such as <span className="mono">http://{net.devices[0]?.name ?? "nas"}:9000</span>. Boatyard opens nothing else there for it.</div>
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
