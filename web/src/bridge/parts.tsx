// Pieces that several of Bridge's pages show.
import { type ReactNode } from "react";
import { Link } from "react-router";
import { useQuery } from "@tanstack/react-query";
import { ago, Icon, stateOf, toneColor, type Tone } from "../ui";
import { bytes } from "../metrics";
import { bridge, type Alert, type Instance, type Item, type Service } from "./api";

// Instances report every 30 seconds.
export const useOverview = () => useQuery({ queryKey: ["overview"], queryFn: bridge.overview, refetchInterval: 10_000 });

export const instanceState: Record<Instance["state"], { label: string; tone: Tone }> = {
  ok: { label: "All good", tone: "ok" },
  attention: { label: "Needs attention", tone: "bad" },
  quiet: { label: "Quiet", tone: "bad" },
  waiting: { label: "Waiting for its first report", tone: "idle" },
};

export function Pill({ tone, children }: { tone: Tone; children: ReactNode }) {
  return <span className={"pill " + tone}><span className="dot" style={{ background: "currentColor", width: 6, height: 6 }} />{children}</span>;
}

// Out opens a page of an instance's own panel; without a known address it is
// only text.
export function Out({ panel, to, children, className }: { panel?: string; to: string; children: ReactNode; className?: string }) {
  if (!panel) return <span className={className} title="This instance has no panel address, so there is nothing to open.">{children}</span>;
  return <a className={className} href={panel + to} target="_blank" rel="noreferrer">{children}</a>;
}

export const servicePath = (s: Pick<Service, "project" | "environment" | "name">) => "/p/" + [s.project, s.environment, s.name].map(encodeURIComponent).join("/");

const kinds: Record<string, string> = {
  down: "Down", failed: "Failed", unhealthy: "Unhealthy", site: "Site down", undeployed: "Changes not deployed",
  input: "Needs a value", server: "Out of reach", backups: "Backups",
};

function itemPath(x: Item): string {
  const what = (x.what ?? "").split(".").map(encodeURIComponent);
  if (x.server) return "/servers/" + encodeURIComponent(x.server);
  if (x.kind === "input") return "/p/" + what[0];
  if (x.kind === "backups") return "/settings/backups";
  if (what.length === 3) return "/p/" + what.join("/") + (x.kind === "site" ? "/observe" : "");
  return "/";
}

// The message without the name in front, which the title has already.
function message(x: Item) {
  const t = x.what && x.message.startsWith(x.what + ": ") ? x.message.slice(x.what.length + 2) : x.message;
  return x.what && t.startsWith(x.what) ? t : t.charAt(0).toUpperCase() + t.slice(1);
}

// Worth showing, the worst first.
export const pressing = (xs: Item[]) => xs.filter((i) => i.level !== "hint").sort((a, b) => Number(b.level === "bad") - Number(a.level === "bad"));

// Attention is one thing to look at. "at" names the instance where that
// isn't clear from the page.
export function Attention({ x, at }: { x: Item; at: Instance | { panel?: string; name?: undefined; id?: undefined } }) {
  const what = x.what || kinds[x.kind] || "Boatyard";
  return (
    <Line tone={x.level === "bad" ? "bad" : "warn"} label={x.what ? kinds[x.kind] ?? "" : ""}
      title={<>{at.name && <><Link to={`/instances/${at.id}`} className="muted">{at.name}</Link><span className="faint"> / </span></>}
        <Out panel={at.panel} to={itemPath(x)} className="attention-what">{what}</Out></>}>
      {message(x)}
    </Line>
  );
}

export function Line({ tone, title, label, children }: { tone: Tone; title: ReactNode; label?: string; children?: ReactNode }) {
  return (
    <div className="attention">
      <span className="dot" style={{ background: toneColor[tone] }} />
      <div className="attention-body">
        <div className="attention-head"><span>{title}</span>{label && <span style={{ color: toneColor[tone], fontWeight: 500 }}>{label}</span>}</div>
        {children && <div style={{ color: "var(--text-2)" }}>{children}</div>}
      </div>
    </div>
  );
}

export function ServiceState({ s, quiet }: { s: Service; quiet?: boolean }) {
  const st = stateOf(s);
  return (
    <span className="status" title={quiet ? "When its instance was last heard" : undefined} style={quiet ? { opacity: .6 } : undefined}>
      <span className="dot" style={{ background: toneColor[st.tone] }} />{st.label}
      {s.undeployed && <span className="faint" title="It has saved changes that aren't deployed"> · changed</span>}
    </span>
  );
}

// Web addresses are shown without the https:// every one of them has.
export function Addresses({ urls }: { urls?: string[] }) {
  if (!urls?.length) return <span className="faint">–</span>;
  return (
    <span title={urls.length > 1 ? urls.join("\n") : undefined}>
      <a href={urls[0]} target="_blank" rel="noreferrer">{urls[0].replace(/^https?:\/\//, "").replace(/\/$/, "")}</a>
      {urls.length > 1 && <span className="faint"> +{urls.length - 1}</span>}
    </span>
  );
}

export function Share({ label, used, total, detail }: { label: string; used: number; total: number; detail?: string }) {
  const p = total ? Math.min(100, (used / total) * 100) : 0;
  return (
    <div className="share">
      <span className="muted">{label}</span>
      <span className="meter"><span style={{ width: `${p}%`, background: p >= 90 ? "var(--bad)" : p >= 80 ? "var(--warn)" : undefined }} /></span>
      <span title={detail}>{Math.round(p)}%</span>
    </div>
  );
}

export const ofBytes = (used: number, total: number) => `${bytes(used)} of ${bytes(total)}`;

const tones: Record<string, Tone> = { critical: "bad", warning: "warn", info: "ok" };
const channels: Record<string, string> = { push: "devices", email: "email", webhook: "webhook", discord: "Discord", telegram: "Telegram" };

export function AlertLine({ a, name }: { a: Alert; name?: string }) {
  const via = a.via === "bridge" ? "Bridge" : "The instance";
  const to = a.channels.map((c) => channels[c] ?? c).join(", ");
  const how = a.state === "pending" ? "Bridge is sending it" : a.state === "failed" ? `${via} could not send it` : `${via} sent it${to ? " to " + to : ""}`;
  return (
    <Line tone={tones[a.severity] ?? "idle"}
      title={<>{name && <span className="muted">{name}<span className="faint"> / </span></span>}<b>{a.title}</b></>}>
      <div style={{ whiteSpace: "pre-line" }}>{a.message}</div>
      <div className="faint alert-how">
        <span title={new Date(a.at).toLocaleString()}>{ago(a.at)}</span>
        <span className={a.state === "failed" ? "bad-text" : undefined} title={a.error}>{how}</span>
        {a.link && <a href={a.link} target="_blank" rel="noreferrer">Open <Icon name="external" size={11} /></a>}
      </div>
    </Line>
  );
}

export const plural = (n: number, one: string, many = one + "s") => `${n} ${n === 1 ? one : many}`;
