import assert from "node:assert/strict";
import { test } from "node:test";
import { domainsOf } from "../src/serviceDomains.ts";

const service = (domains: object[], more: object = {}) => ({ spec: { kind: "app", domains }, deployedRevision: 1, ...more }) as unknown as Parameters<typeof domainsOf>[0];
const brief = (s: ReturnType<typeof service>) => domainsOf(s).map((d) => [d.text, d.href, d.note]);

test("a service's own domains come first, in their order, then generated ones", () => {
  assert.deepEqual(brief(service([{ host: "Shop.acme.com" }, { host: "acme.com", paths: ["/api/*"] }, { host: "" }],
    { urls: ["https://acme.com/api", "https://shop-acme.apps.example.com", "https://shop.acme.com"] })), [
    ["shop.acme.com", "https://shop.acme.com", undefined],
    ["acme.com/api", "https://acme.com/api", undefined],
    ["shop-acme.apps.example.com", "https://shop-acme.apps.example.com", undefined],
  ]);
});

test("redirects say where they lead", () => {
  assert.deepEqual(brief(service([{ host: "www.acme.com", redirect: { to: "acme.com" } }, { host: "acme.com" }], { urls: ["https://acme.com"] })), [
    ["acme.com", "https://acme.com", undefined],
    ["www.acme.com", "https://www.acme.com", "→ acme.com"],
  ]);
});

test("a domain nothing answers on yet has no link", () => {
  assert.deepEqual(brief(service([{ host: "new.acme.com" }])), [["new.acme.com", undefined, "not deployed"]]);
  assert.deepEqual(brief(service([{ host: "www.acme.com", redirect: { to: "acme.com" } }], { deployedRevision: 0 })), [["www.acme.com", undefined, "not deployed"]]);
});

test("a private web address counts, a database's doesn't", () => {
  assert.deepEqual(brief(service([], { privateUrl: "https://web.tail.ts.net" })), [["web.tail.ts.net", "https://web.tail.ts.net", "private"]]);
  const own = { ...service([]), spec: { tailscale: { domains: [{ host: "app.example.com" }, { host: "new.example.com" }] } }, privateDomains: [{ host: "app.example.com", url: "https://app.example.com", https: true }] } as unknown as Parameters<typeof brief>[0];
  assert.deepEqual(brief(own), [["app.example.com", "https://app.example.com", "private"], ["new.example.com", undefined, "not deployed"]]);
  assert.deepEqual(brief(service([], { privateUrl: "db.tail.ts.net:5432" })), []);
});
