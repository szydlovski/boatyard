import { call } from "./client";
import type { Service, Operation } from "./services";
import type { PrivateDomainState } from "./spec";

export interface ReleaseInfo {
  repo: string; current: string; latest?: string; name?: string; url?: string; publishedAt?: string; notes?: string;
  // Every version after the running one, newest first.
  versions?: VersionNote[];
  available: boolean; devBuild?: boolean; asset?: string; checkedAt: string; error?: string;
}

export interface VersionNote { version: string; date?: string; publishedAt?: string; url?: string; notes: string }
export interface VersionNotesList { version: string; versions: VersionNote[] }

export interface UpdateRecord { from: string; to: string; actor: string; source: string; sha256: string; state: string; at: string; doneAt?: string; message?: string }

export interface SystemInfo {
  version: string; os: string; arch: string; startedAt: string; binary: string; systemd: boolean; canUpdate: boolean; why?: string; lastUpdate?: UpdateRecord;
  panelDomain?: string; panelDomainBlocked?: string;
}

// AttentionItem is one entry of the server's "needs attention" list, worst first.
export interface AttentionItem {
  kind: "down" | "unhealthy" | "site" | "failed" | "undeployed" | "input" | "server" | "backups" | "unprotected" | "tailscale";
  level: "bad" | "warn" | "hint";
  what?: string; message: string; serviceId?: string; serverId?: string; operation?: Operation; tries?: number;
}
export type Role = "admin" | "viewer";
export interface Session { signedIn: boolean; methods: string[]; user?: string; role?: Role; provider?: { name: string; issuer: string } }

export interface OIDCInfo {
  configured: boolean; name?: string; issuer?: string; clientId?: string; hasSecret: boolean; groups: string[]; readOnlyGroups: string[];
  allowAnyone: boolean; redirectUri: string; signedInAs?: string; warning?: string;
}

export interface ConnectedApp {
  id: string; name: string; who: string; audience: "mcp" | "api"; role?: Role; createdAt: string; lastUsed: string; expiresAt: string; current: boolean;
}

export interface AuthorizeInfo { name: string; redirectHost: string; redirectScheme: string; who: string; audience: "mcp" | "api"; readOnly?: boolean }

export interface AuthorizeRequest {
  clientId: string; redirectUri: string; state: string; codeChallenge: string; codeChallengeMethod: string; resource: string; approve: boolean; readOnly?: boolean;
}

export interface PreviewKey { id: string; name: string; file: string; projects: string[]; createdAt: string; lastUsed?: string }
export interface DeployToken { id: string; name: string; services: string[]; names: string[]; createdAt: string; createdBy?: string; lastUsed?: string }
export interface ViewerToken { exists: boolean; createdAt?: string }

export interface PanelSession {
  id: string; who: string; method: "token" | "oidc" | "viewer-token"; role?: Role; ip: string; userAgent: string;
  createdAt: string; lastSeen: string; expiresAt: string; current: boolean;
}

export interface LogsIntegration { configured: boolean; store?: "victorialogs" | "loki"; url?: string; retention?: string; user?: string; hasPassword?: boolean; project: string; services: Service[] }
export interface HistoryLine { time: string; stream?: string; container?: string; part?: string; message: string }
export type ThemeId = "graphite" | "paper" | "neon" | "ivory" | "lagoon";

export type Appearance = {
  name: string;
  theme: ThemeId;
  accent?: string;
  density: number; // percent of the theme's spacing
  radius: number; // percent of the theme's corner rounding
  icon?: { kind: "letter" | "image"; letter?: string; color?: string; updated: string };
  iconUrl?: string;
  themes: string[];
};

export type AppearanceInput = Pick<Appearance, "name" | "theme" | "accent" | "density" | "radius">;

export type AutoUpdate = {
  enabled: boolean; hour: number;
  status: { day?: string; at?: string; version?: string; state?: "current" | "installing" | "waiting" | "failed"; message?: string };
  gate: { ok: boolean; why?: string };
};

// The connection to Boatyard Bridge, the app that watches several instances.
export interface BridgeLink {
  connected: boolean; url?: string; joinedAt?: string; alerts: boolean; removed?: boolean;
  lastAccepted?: string; failingSince?: string; error?: string; noChannels?: boolean;
}

// The owner's Tailscale network, which Boatyard can join as a device.
export interface TailscaleNode {
  hostname: string; state: "off" | "starting" | "login" | "approval" | "running" | "error"; loginUrl?: string; name?: string; ips?: string[];
  https: boolean; httpsOff?: boolean; certError?: string; tags?: string[]; keyExpiry?: string; error?: string; unsaved?: boolean;
}
export interface TailscaleDevice { name: string; fullName: string; os?: string; ips?: string[]; online: boolean; tags?: string[] }
export interface Tailscale {
  enabled: boolean; hostname: string; keyKind: "" | "auth" | "oauth"; tags: string[] | null; panel: boolean; panelUrl?: string; network?: string;
  device: TailscaleNode; devices: TailscaleDevice[];
  services: (TailscaleNode & { serviceId: string; service: string; url?: string })[];
  // The owner's domains that only open there: a service's, or a device's.
  domains: (PrivateDomainState & { service?: string; device?: string; port?: number; deviceHttps?: boolean })[];
  reach: { from: string; device: string; port: number; known: boolean }[]; policy: string;
}
export interface DeviceDomain { host: string; device: string; port: number; https?: boolean }
export type TailscaleInput = Partial<{ enabled: boolean; hostname: string; key: string; tags: string[]; panel: boolean; domains: DeviceDomain[] }>;

export const systemApi = {
  tailscale: () => call<Tailscale>("GET", "/system/tailscale"),
  setTailscale: (body: TailscaleInput) => call<Tailscale>("PUT", "/system/tailscale", body),
  leaveTailscale: () => call<Tailscale>("DELETE", "/system/tailscale"),
  bridge: () => call<BridgeLink>("GET", "/system/bridge"),
  checkBridgeCode: (code: string) => call<{ url: string }>("POST", "/system/bridge", { code, check: true }),
  joinBridge: (code: string) => call<BridgeLink>("POST", "/system/bridge", { code }),
  setBridge: (body: { alerts: boolean }) => call<BridgeLink>("PUT", "/system/bridge", body),
  leaveBridge: () => call<BridgeLink>("DELETE", "/system/bridge"),
  attention: () => call<AttentionItem[]>("GET", "/attention"),
  session: () => call<Session>("GET", "/auth/session"),
  appearance: () => call<Appearance>("GET", "/appearance"),
  setAppearance: (body: AppearanceInput) => call<Appearance>("PUT", "/appearance", body),
  setIcon: (body: { png: string; kind: "letter" | "image"; letter?: string; color?: string }) => call<Appearance>("PUT", "/appearance/icon", body),
  clearIcon: () => call<Appearance>("DELETE", "/appearance/icon"),
  oidc: () => call<OIDCInfo>("GET", "/auth/oidc"),
  setOIDC: (body: { name: string; issuer: string; clientId: string; clientSecret: string; groups: string[]; readOnlyGroups: string[]; allowAnyone: boolean }) => call<OIDCInfo>("PUT", "/auth/oidc", body),
  sessions: () => call<PanelSession[]>("GET", "/auth/sessions"),
  viewerToken: () => call<ViewerToken>("GET", "/auth/viewer-token"),
  createViewerToken: () => call<ViewerToken & { token: string }>("POST", "/auth/viewer-token"),
  removeViewerToken: () => call<ViewerToken>("DELETE", "/auth/viewer-token"),
  deployTokens: () => call<DeployToken[]>("GET", "/deploy-tokens"),
  createDeployToken: (body: { name: string; services: string[] }) => call<DeployToken & { token: string }>("POST", "/deploy-tokens", body),
  previewKeys: () => call<PreviewKey[]>("GET", "/preview-keys"),
  removePreviewKey: (id: string) => call<void>("DELETE", `/preview-keys/${id}`),
  removeDeployToken: (id: string) => call<void>("DELETE", `/deploy-tokens/${id}`),
  revokeSession: (id: string) => call<void>("DELETE", `/auth/sessions/${id}`),
  revokeSessions: (keepCurrent: boolean) => call<{ revoked: number; appsDisconnected?: number }>("POST", "/auth/sessions/revoke", { keepCurrent }),
  apps: () => call<{ apps: ConnectedApp[]; mcpUrl: string }>("GET", "/auth/apps"),
  disconnectApp: (id: string) => call<void>("DELETE", `/auth/apps/${id}`),
  authorizeInfo: (q: URLSearchParams) => call<AuthorizeInfo>("GET", "/oauth/authorize?" + q.toString()),
  authorize: (body: AuthorizeRequest) => call<{ redirect: string }>("POST", "/oauth/authorize", body),
  logsIntegration: () => call<LogsIntegration>("GET", "/logs"),
  setupLogs: (body: { store: string; url?: string; retention?: string; user?: string; password?: string }) => call<{ operations: Operation[] }>("POST", "/logs", body),
  removeLogs: () => call<void>("DELETE", "/logs"),
  removeOIDC: () => call<OIDCInfo>("DELETE", "/auth/oidc"),
  login: (secret: string) => call<{ signedIn: boolean }>("POST", "/auth/login", { secret }),
  logout: () => call<void>("POST", "/auth/logout"),
  system: () => call<SystemInfo>("GET", "/system"),
  release: (fresh = false) => call<ReleaseInfo>("GET", `/system/release${fresh ? "?fresh=1" : ""}`),
  setReleaseRepo: (repo: string) => call<ReleaseInfo>("PUT", "/system/release-repo", { repo }),
  installRelease: (release: string) => call<UpdateRecord>("POST", "/system/update", { release }),
  changelog: () => call<VersionNotesList>("GET", "/system/changelog"),
  whatsNew: () => call<VersionNotesList>("GET", "/system/whats-new"),
  whatsNewSeen: () => call<void>("POST", "/system/whats-new/seen"),
  autoUpdate: () => call<AutoUpdate>("GET", "/system/auto-update"),
  setAutoUpdate: (v: { enabled: boolean; hour: number }) => call<AutoUpdate>("PUT", "/system/auto-update", v),
};
