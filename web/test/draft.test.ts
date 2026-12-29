import assert from "node:assert/strict";
import { test } from "node:test";
import type { Spec } from "../src/api";
import { fromDraft, openOnTailscale, toDraft } from "../src/pages/service/draft.ts";

const spec = (x: object) => ({ kind: "app", ...x }) as unknown as Spec;

test("private domains survive an edit elsewhere", () => {
  const sp = spec({ tailscale: { domains: [{ host: "app.example.com", port: 3000, paths: ["/a"] }], reach: ["nas:9000"] } });
  assert.deepEqual(fromDraft(toDraft(sp)), sp);
});

test("a service made private keeps its own domains, on Tailscale only", () => {
  const d = toDraft(spec({ domains: [
    { host: "app.example.com", port: 3000, proxied: true, access: "public" }, { host: "", port: 3000 },
    { host: "www.example.com", port: 0, redirect: { to: "app.example.com" } },
  ] }));
  const out = fromDraft(openOnTailscale(d, d.domains));
  assert.equal(out.domains, undefined);
  assert.deepEqual(out.tailscale, { domains: [{ host: "app.example.com", port: 3000 }] });
});

test("removing the last private domain leaves nothing behind", () => {
  const d = toDraft(spec({ tailscale: { domains: [{ host: "app.example.com", port: 3000 }] } }));
  assert.equal(fromDraft({ ...d, privateDomains: [] }).tailscale, undefined);
});
