import { defineConfig, type Plugin } from "vite";
import react from "@vitejs/plugin-react";
import { cpSync } from "node:fs";

// A stylesheet in the head holds back everything, so on a slow connection the
// page stays blank until it is there. At the end of the body it only holds
// back what follows: the loading screen shows at once, and main.tsx waits for
// the styles before it draws the panel.
const stylesLast: Plugin = {
  name: "styles-last",
  apply: "build",
  transformIndexHtml: {
    order: "post",
    handler(html) {
      const links = html.match(/\s*<link rel="stylesheet"[^>]*>/g) ?? [];
      if (!links.length) throw new Error("index.html has no stylesheet to move");
      return links.reduce((h, l) => h.replace(l, ""), html).replace("</body>", links.map((l) => l.trim()).join("") + "\n  </body>");
    },
  },
};

// Boatyard Bridge's panel (--mode bridge) is the same page with another script
// and, from public-bridge, another icon.
const bridgePage: Plugin = {
  name: "bridge-page",
  transformIndexHtml: { order: "pre", handler: (html) => html.replace("/src/main.tsx", "/src/bridge/main.tsx").replace("/favicon.svg?v=131", "/favicon.svg?v=b1") },
  writeBundle: () => cpSync("public-bridge", "dist-bridge", { recursive: true }),
};

// In development the panel talks to a local boatyard-server and signs in like it
// will in production: with the API token.
export default defineConfig(({ mode }) => ({
  plugins: [react(), stylesLast, ...(mode === "bridge" ? [bridgePage] : [])],
  build: { outDir: mode === "bridge" ? "dist-bridge" : "dist" },
  server: {
    port: mode === "bridge" ? 5174 : 5173,
    proxy: {
      "/api": {
        target: process.env.BOATYARD_API ?? (mode === "bridge" ? "http://127.0.0.1:7272" : "http://127.0.0.1:7171"),
        // Keep the browser's Host so the daemon's same-origin check passes.
        changeOrigin: false,
        ws: true, // container terminals
      },
    },
  },
}));
