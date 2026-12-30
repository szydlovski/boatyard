// What the panels of Boatyard and Boatyard Bridge do to start.
import { StrictMode, type ReactNode } from "react";
import { createRoot } from "react-dom/client";
import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import "./styles.css";
import { ConfirmProvider, ToastProvider } from "./ui";
import { AuthGate } from "./login";
import { registerServiceWorker } from "./serviceWorker";
import { ApiError, setUnauthorizedHandler, type Session } from "./api";
import { reloadOnMissingPart } from "./part";
import { trackVisibleArea } from "./viewport";

const qc = new QueryClient({
  defaultOptions: { queries: {
    staleTime: 5_000, refetchOnWindowFocus: true,
    // One more try when the server broke or didn't answer in time to matter;
    // a refusal (not found, not allowed) won't change by asking again.
    retry: (n: number, e: Error) => n < 1 && !(e instanceof ApiError && ((e.status >= 400 && e.status < 500) || e.code === "timeout")),
    // The server may be on this machine or network, so ask it even when the
    // browser thinks it is offline.
    networkMode: "always",
  }, mutations: { networkMode: "always" } },
});

setUnauthorizedHandler(() => qc.setQueryData(["session"], (old: Session | undefined) => ({
  ...old, signedIn: false, user: undefined, methods: old?.methods ?? ["token"],
})));

// Not every browser holds the script back until the styles are there. If they
// don't come at all, a plain panel is better than none.
async function styles() {
  const late = [...document.querySelectorAll<HTMLLinkElement>("link[rel=stylesheet]")].filter((l) => !l.sheet);
  if (!late.length) return;
  const loaded = late.map((l) => new Promise((done) => { l.onload = l.onerror = done; }));
  await Promise.race([Promise.all(loaded), new Promise((done) => setTimeout(done, 10_000))]);
}

// start draws the panel once someone is signed in; over covers all of it.
export function start(panel: ReactNode, over?: ReactNode) {
  registerServiceWorker();
  reloadOnMissingPart();
  trackVisibleArea();
  void styles().then(() => createRoot(document.getElementById("root")!).render(
    <StrictMode>
      <QueryClientProvider client={qc}>
        <ToastProvider>
          <ConfirmProvider>
            <AuthGate>{panel}</AuthGate>
            {over}
          </ConfirmProvider>
        </ToastProvider>
      </QueryClientProvider>
    </StrictMode>,
  ));
}
