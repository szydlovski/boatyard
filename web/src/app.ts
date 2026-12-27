// This panel's code serves two apps: Passify, and Passify Bridge with its own
// pages in src/bridge. What the shared ones call things is decided when they
// are built (vite build --mode bridge).
export const inBridge = import.meta.env.MODE === "bridge";
export const appName = inBridge ? "Passify Bridge" : "Passify";
export const tokenName = inBridge ? "access token" : "API token";
