import { test, expect, dialog, onServer, saveAndDeploy, sql, visit } from "./boatyard";

test("a domain redirects, asks for a password and has an uptime check", async ({ signedIn: page, another, api, request, allowed }) => {
  allowed.push(/status of 401/, /favicon/); // the closed page itself
  await api.project("doors");
  await api.service("doors", "web", { kind: "app", image: "nginx:alpine", domains: [{ host: "doors.test", port: 80, https: false }] });
  await page.goto("/p/doors/production/web/domains");
  await page.getByText("Options", { exact: true }).click();
  await page.getByLabel("Access").selectOption("password");
  await page.getByLabel("Paths Open to Everyone").fill("/open");
  await page.getByLabel("Check Uptime Every Minute").check();
  await page.getByLabel("Password", { exact: true }).fill("let me in please");
  await page.getByRole("button", { name: "Set Password" }).click();
  await expect(page.getByText("Password saved")).toBeVisible();
  await page.getByRole("button", { name: "Add redirect" }).click();
  await page.getByLabel("Domain", { exact: true }).last().fill("www.doors.test");
  await page.getByLabel("Redirect to").fill("http://doors.test");
  await page.getByLabel("HTTPS", { exact: true }).last().uncheck(); // no certificates for test names
  await saveAndDeploy(page);

  await expect.poll(async () => (await visit(request, "doors.test")).status, { timeout: 30_000 }).toBe(302); // to the password form
  expect((await visit(request, "doors.test", "/open")).status).toBe(404); // nginx itself
  const moved = await visit(request, "www.doors.test", "/a?b=c");
  expect([moved.status, moved.headers.location]).toEqual([307, "http://doors.test/a?b=c"]);

  const visitor = await (await another()).newPage();
  await visitor.goto("http://doors.test/");
  await visitor.getByPlaceholder("Password").fill("wrong");
  await visitor.getByRole("button", { name: "Continue" }).click();
  await expect(visitor.getByPlaceholder("Password")).toBeVisible();
  await visitor.getByPlaceholder("Password").fill("let me in please");
  await visitor.getByRole("button", { name: "Continue" }).click();
  await expect(visitor.getByRole("heading", { name: "Welcome to nginx!" })).toBeVisible();

  // Checks begin three minutes after Boatyard starts, too long to wait for here;
  // internal/uptime has tests of their results.
  await page.goto("/p/doors/production/web/observe");
  await expect(page.locator(".uptime-head")).toContainText("doors.test/");
});

test("a database is upgraded, and taken back", async ({ signedIn: page, api }) => {
  await api.project("newer");
  await api.service("newer", "db", { kind: "database", database: { engine: "postgres", version: "17-alpine" } });
  sql("newer", "db", "create table notes (body text); insert into notes values ('from 17')");
  await page.goto("/p/newer/production/db/databases");
  await page.getByRole("button", { name: "Upgrade…" }).click();
  await dialog(page).getByLabel("New version").fill("18-alpine");
  await dialog(page).getByRole("button", { name: "Upgrade", exact: true }).click();
  await expect(dialog(page)).toBeHidden();
  const version = () => { try { return sql("newer", "db", "select split_part(current_setting('server_version'), '.', 1) || ' ' || string_agg(body, ',') from notes"); } catch { return ""; } };
  await expect.poll(version, { timeout: 80_000 }).toBe("18 from 17");
  sql("newer", "db", "insert into notes values ('from 18')");

  await page.goto("/p/newer/production/db/databases");
  await page.getByRole("button", { name: "Go back" }).click();
  await dialog(page).getByRole("button", { name: "Go back" }).click();
  await expect.poll(version, { timeout: 80_000 }).toBe("17 from 17");
});

test("the shared Postgres server is upgraded, and taken back", async ({ signedIn: page, api }) => {
  // As an older Boatyard made it.
  onServer("docker", "network", "create", "boatyard-postgres");
  onServer("docker", "run", "-d", "--name", "boatyard-postgres", "--network", "boatyard-postgres", "--restart", "unless-stopped",
    "-v", "boatyard_postgres_data:/var/lib/postgresql/data", "-e", "POSTGRES_PASSWORD=of-the-server",
    "--health-cmd", "pg_isready -h 127.0.0.1 -U postgres", "--health-interval", "1s", "--health-retries", "60",
    "postgres:17-alpine", "postgres", "-c", "max_connections=400");
  await expect.poll(() => onServer("docker", "inspect", "-f", "{{.State.Health.Status}}", "boatyard-postgres"), { timeout: 30_000 }).toBe("healthy");
  await api.project("shared-pg");
  const made = await api.service("shared-pg", "db", { kind: "database", database: { engine: "postgres", shared: true } });
  const { spec } = await api.call<{ spec: { database: { database: string } } }>("GET", `/services/${made.id}`);
  const ask = (q: string) => onServer("docker", "exec", "boatyard-postgres", "psql", "-qtAX", "-v", "ON_ERROR_STOP=1", "-U", "postgres", "-d", spec.database.database, "-c", q);
  ask("create table notes (body text); insert into notes values ('from 17')");

  await page.goto("/settings/servers");
  await page.getByRole("button", { name: "Upgrade to 18…" }).click();
  await expect(dialog(page)).toContainText("away for up to a minute");
  await dialog(page).getByRole("button", { name: "Upgrade", exact: true }).click();
  await expect(dialog(page)).toBeHidden();
  const version = () => { try { return ask("select split_part(current_setting('server_version'), '.', 1) || ' ' || string_agg(body, ',') from notes"); } catch { return ""; } };
  await expect.poll(version, { timeout: 80_000 }).toBe("18 from 17");
  await expect(page.getByText("Old data: Postgres 17")).toBeVisible();
  await expect(page.getByRole("button", { name: "Upgrade to 18…" })).toBeHidden();

  await expect(page.getByRole("button", { name: "Go back" })).toBeEnabled({ timeout: 30_000 });
  await page.getByRole("button", { name: "Go back" }).click();
  await dialog(page).getByRole("button", { name: "Go back" }).click();
  await expect.poll(version, { timeout: 80_000 }).toBe("17 from 17");
  await expect(page.getByText("Old data: Postgres 18")).toBeVisible();
});

test("a database moves out of a compose stack with its data", async ({ signedIn: page, api }) => {
  await api.project("leaving");
  await api.service("leaving", "shop", { kind: "compose", compose: { inline: [
    "services:", "  app:", "    image: nginx:alpine", "    environment:", "      DATABASE_URL: postgres://shop:pw-of-shop@db:5432/shop",
    "  db:", "    image: postgres:17-alpine", "    environment:", "      POSTGRES_USER: shop", "      POSTGRES_PASSWORD: pw-of-shop", "      POSTGRES_DB: shop",
    "    volumes:", "      - data:/var/lib/postgresql/data", "volumes:", "  data:", ""].join("\n") } });
  await expect.poll(() => { try { return sql("leaving", "shop", "create table if not exists notes (body text); select 1", "shop", "db"); } catch { return ""; } }, { timeout: 30_000 }).toBe("1");
  sql("leaving", "shop", "insert into notes values ('from the stack')", "shop", "db");
  await page.goto("/p/leaving/production/shop/compose");
  await page.getByRole("button", { name: "Move out…" }).click();
  await dialog(page).getByLabel("New service").fill("store");
  await dialog(page).getByRole("button", { name: "Move", exact: true }).click();
  await expect(dialog(page)).toBeHidden();
  await expect.poll(() => { try { return sql("leaving", "store", "select body from notes", "shop"); } catch { return ""; } }, { timeout: 80_000 }).toBe("from the stack");
  await page.goto("/p/leaving/production");
  await expect(page.getByRole("row", { name: /store.*Running/ })).toBeVisible({ timeout: 30_000 });
  await expect(page.getByRole("row", { name: /^\S+ shop .*Running/ })).toBeVisible({ timeout: 30_000 });
});

test("backups also go to a folder, and a shared bucket is made", async ({ signedIn: page, api }) => {
  await api.project("copies");
  onServer("mkdir", "-p", "/mnt/second");
  await page.goto("/settings/backups");
  await page.getByRole("button", { name: "Add location" }).click();
  await dialog(page).getByRole("radio", { name: /folder/i }).click();
  await dialog(page).getByLabel("Name").fill("Second disk");
  await dialog(page).getByRole("textbox", { name: "Folder on this server" }).fill("/mnt/second");
  await dialog(page).getByLabel("Allow a folder on this server's own disk").check();
  await dialog(page).getByRole("button", { name: "Check and save" }).click();
  await expect(page.getByText("Location added")).toBeVisible();

  await page.goto("/p/copies/production");
  await page.getByRole("button", { name: "New service" }).first().click();
  await dialog(page).getByRole("radio", { name: /^Bucket/ }).click();
  await dialog(page).getByRole("button", { name: "Create and deploy" }).click();
  await expect(dialog(page)).toBeHidden();
  await page.goto("/p/copies/production");
  await expect(page.getByRole("row", { name: /files.*Running/ })).toBeVisible({ timeout: 60_000 });
});
