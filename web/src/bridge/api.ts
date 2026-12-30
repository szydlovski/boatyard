// What Bridge itself answers. Sign-in, notifications and the look have the
// same paths and shapes as in Boatyard, so those come from ../api.
import { call } from "../api/client";
import type { VersionNote } from "../api";

export interface Item { kind: string; level: "bad" | "warn" | "hint"; what?: string; message: string; service?: string; server?: string }
export interface Instance {
  id: string; name: string; joined: string; lastSeen: string;
  state: "ok" | "attention" | "quiet" | "waiting";
  twice?: boolean; version?: string; newer?: string; panel?: string; throughBridge: boolean;
  counts: { servers: number; serversOnline: number; services: number; running: number };
  attention: Item[];
  disk?: { server: string; used: number; total: number };
  lastBackup?: string; backupJobs: number;
}
export interface Overview { version: string; newer?: string; instances: Instance[]; allQuiet?: boolean; destinations: number }
export interface Stat { server: string; t: number; cpu: number; load: number; memUsed: number; memTotal: number; diskUsed: number; diskTotal: number; netRx: number; netTx: number }
export interface Server { id: string; name: string; status: string; lastSeen?: string; os?: string; docker?: string; cpus?: number; memory?: number; containers: number; now?: Stat }
export interface Service {
  id: string; project: string; environment: string; name: string; kind: string; server: string;
  desired: string; state: string; health?: string; busy?: boolean; urls?: string[]; lastDeploy?: string; undeployed?: boolean; cpu: number; memory: number;
}
export interface ServiceRow extends Service { instance: string; instanceName: string; serverName: string; panel?: string; quiet?: boolean }
export interface BackupJob { what: string; service?: string; lastSuccess?: string; lastFailure?: string; error?: string }
export interface Backups { jobs: BackupJob[]; storage: { name: string; failingSince?: string; error?: string }[]; warnings?: string[] }
export interface Site { host: string; service?: string; checked: boolean; down?: boolean; certUntil?: string; certError?: string }
export interface Alert {
  instance: string; id: string; at: string; kind: string; severity: string; title: string; message: string; link?: string;
  via: "bridge" | "instance"; state: "pending" | "sent" | "failed"; channels: string[]; error?: string;
}
export interface InstancePage extends Instance { servers: Server[]; services: Service[]; backups: Backups; sites: Site[]; alerts: Alert[] }

export interface UpdateInfo {
  current: string; latest?: string; url?: string; publishedAt?: string; versions?: VersionNote[]; devBuild?: boolean; checkedAt?: string; error?: string;
  cannot?: string; installing?: string; failed?: { version: string; at: string; error: string };
}

const q = (o: Record<string, string | number | undefined>) => {
  const p = new URLSearchParams();
  for (const [k, v] of Object.entries(o)) if (v !== undefined && v !== "") p.set(k, String(v));
  return p.size ? "?" + p : "";
};

export const bridge = {
  overview: () => call<Overview>("GET", "/overview"),
  services: () => call<ServiceRow[]>("GET", "/services"),
  instance: (id: string) => call<InstancePage>("GET", `/instances/${encodeURIComponent(id)}`),
  stats: (id: string, server: string, hours: number) => call<{ step: number; points: Stat[] }>("GET", `/instances/${encodeURIComponent(id)}/stats${q({ server, hours })}`),
  remove: (id: string) => call<void>("DELETE", `/instances/${encodeURIComponent(id)}`),
  joinCode: () => call<{ code: string; expires: string }>("POST", "/join-codes", { url: window.location.origin }),
  system: () => call<{ version: string; startedAt: string }>("GET", "/system"),
  // check: "now" asks GitHub again, "no" doesn't ask at all.
  update: (check?: "now" | "no") => call<UpdateInfo>("GET", "/system/update" + q({ check }), undefined, false, 45_000),
  install: (version: string) => call<UpdateInfo>("POST", "/system/update", { version }),
  alerts: (o: { instance?: string; before?: number }) => call<{ alerts: Alert[]; more: boolean }>("GET", `/alerts${q(o)}`),
};
