import type { Service } from "./api";

export interface ServedDomain {
  text: string; // host and path, as people write it
  href?: string; // missing while nothing answers there
  note?: string; // what sets it apart: a redirect, private, not deployed yet
  title?: string;
}

// domainsOf lists where a service answers: its own domains in the order they
// were added, then generated addresses, then what doesn't serve pages itself.
export function domainsOf(s: Pick<Service, "spec" | "urls" | "privateUrl" | "privateDomains" | "deployedRevision">): ServedDomain[] {
  const own = (s.spec?.domains ?? []).filter((d) => d.host).map((d) => ({ ...d, host: d.host.toLowerCase() }));
  const rank = (host: string) => { const i = own.findIndex((d) => d.host === host); return i < 0 ? own.length : i; };
  const live = (s.urls ?? []).map((href) => ({ href, host: new URL(href).hostname }))
    .sort((a, b) => rank(a.host) - rank(b.host));
  const out: ServedDomain[] = live.map(({ href }) => ({ text: href.replace(/^https?:\/\//, ""), href }));
  const closed = [...new Set([...(s.privateDomains ?? []).map((d) => d.url), ...(s.privateUrl && /^https?:/.test(s.privateUrl) ? [s.privateUrl] : [])])];
  for (const href of closed) {
    out.push({ text: href.replace(/^https?:\/\//, ""), href, note: "private", title: "Only your own devices on Tailscale reach it" });
  }
  for (const d of s.spec?.tailscale?.domains ?? []) {
    if (!s.privateDomains?.some((x) => x.host === d.host)) out.push({ text: d.host, note: "not deployed", title: "Works after the next deploy" });
  }
  const seen = new Set(live.map((l) => l.host));
  for (const d of own) {
    if (seen.has(d.host)) continue;
    seen.add(d.host);
    if (d.redirect && s.deployedRevision > 0) {
      const to = d.redirect.to.replace(/^https?:\/\//, "");
      out.push({ text: d.host, href: `${d.https === false ? "http" : "https"}://${d.host}`, note: `→ ${to}`, title: `Sends visitors to ${to}` });
    } else out.push({ text: d.host, note: "not deployed", title: "Works after the next deploy" });
  }
  return out;
}
