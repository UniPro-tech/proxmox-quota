import assert from "node:assert/strict";
import { spawn } from "node:child_process";
import { randomBytes } from "node:crypto";
import { once } from "node:events";
import { test } from "node:test";
import type { TestContext } from "node:test";
import { setTimeout as delay } from "node:timers/promises";
import { Pool } from "pg";
import { chromium } from "playwright";
import { fixtures, unusedPort } from "./fixtures.ts";

const database = process.env.TEST_DATABASE_URL;
const binary = process.env.QUOTA_TEST_BINARY;
const skip =
  !database || !binary
    ? "set TEST_DATABASE_URL and QUOTA_TEST_BINARY for the browser integration test"
    : false;

function start(
  t: TestContext,
  command: string,
  args: string[],
  env: Record<string, string>,
) {
  const child = spawn(command, args, {
    env: { ...process.env, ...env },
    stdio: ["ignore", "pipe", "pipe"],
  });
  let logs = "";
  child.stdout.on("data", (chunk) => {
    logs += chunk;
  });
  child.stderr.on("data", (chunk) => {
    logs += chunk;
  });
  child.on("error", (error) => {
    logs += error.message;
  });
  return {
    logs: () => t.diagnostic(logs),
    close: async () => {
      if (
        child.exitCode !== null ||
        child.signalCode !== null ||
        child.pid === undefined
      )
        return;
      const exited = once(child, "exit");
      child.kill("SIGTERM");
      await exited;
    },
  };
}

async function waitFor(
  check: () => Promise<boolean>,
  reason: string,
  timeout = 16000,
) {
  const deadline = Date.now() + timeout;
  while (Date.now() < deadline) {
    if (await check().catch(() => false)) return;
    await delay(250);
  }
  assert.fail(reason);
}

for (const roleSource of ["id_token", "userinfo"]) {
  await test(
    `browser, UniQUE ${roleSource}, internal API, PostgreSQL, and Discord fixture`,
    { skip, timeout: 65000 },
    async (t) => {
      assert(database && binary);
      const schema = "quota_e2e_" + randomBytes(6).toString("hex");
      const root = new Pool({ connectionString: database });
      await root.query(`CREATE SCHEMA ${schema}`);
      t.after(async () => {
        await root.query(`DROP SCHEMA IF EXISTS ${schema} CASCADE`);
        await root.end();
      });
      const dbURL = new URL(database);
      dbURL.searchParams.set("options", "-csearch_path=" + schema);
      const db = new Pool({ connectionString: dbURL.href });
      t.after(() => db.end());

      const fake = await fixtures();
      t.after(fake.close);
      const useUniQUEDefaults = roleSource === "userinfo";
      if (useUniQUEDefaults) {
        fake.state.tokenAuth = "basic";
        fake.state.misleadingIDTokenRole = true;
      }
      const webPort = await unusedPort();
      const apiPort = await unusedPort();
      const publicOrigin = "http://127.0.0.1:" + webPort;
      const apiOrigin = "http://127.0.0.1:" + apiPort;
      const shared = {
        QUOTA_DEV_HTTP: "1",
        UNIQUE_OIDC_ISSUER: fake.origin,
        INTERNAL_API_KEY: randomBytes(32).toString("hex"),
      };
      const api = start(t, binary, [], {
        ...shared,
        DATABASE_URL: dbURL.href,
        LISTEN_ADDR: "127.0.0.1:" + apiPort,
        PROXMOX_URL: fake.origin,
        PROXMOX_TOKEN: "fixture-token",
        PROXMOX_CA_FILE: "",
        COLLECT_INTERVAL: "10m",
        COLLECT_TIMEOUT: "3s",
        STALE_AFTER: "20m",
        DISCORD_WEBHOOK_URL: fake.origin + "/api/webhooks/999/fixture",
        DISCORD_ENABLED: "true",
        DISCORD_REMINDER_HOURS: "72",
      });
      t.after(api.close);
      const web = start(t, process.execPath, [".output/server/index.mjs"], {
        ...shared,
        HOST: "127.0.0.1",
        PORT: String(webPort),
        WEB_PUBLIC_ORIGIN: publicOrigin,
        AUTH_DATABASE_URL: dbURL.href,
        INTERNAL_API_URL: apiOrigin,
        BETTER_AUTH_SECRET: randomBytes(32).toString("hex"),
        UNIQUE_OIDC_DISCOVERY_URL: "",
        UNIQUE_OIDC_CLIENT_ID: "fixture-client",
        UNIQUE_OIDC_CLIENT_SECRET: "fixture-client-secret",
        UNIQUE_OIDC_TOKEN_AUTH: useUniQUEDefaults ? "" : "client_secret_post",
        UNIQUE_OIDC_ROLE_SOURCE: useUniQUEDefaults ? "" : roleSource,
        UNIQUE_OIDC_ROLE_POINTER: "",
        UNIQUE_OIDC_REQUIRED_ROLE: "fixture-admin",
        UNIQUE_OIDC_USERINFO_URL: "",
        UNIQUE_OIDC_EXTRA_SCOPES: "",
      });
      t.after(web.close);
      try {
        await waitFor(
          async () => (await fetch(publicOrigin + "/readyz")).status === 204,
          "Web /readyz never became ready",
        );
        await waitFor(
          async () =>
            (await db.query("SELECT status FROM quota_collection")).rows[0]
              ?.status === "ok",
          "Proxmox fixture collection did not complete",
        );
        const forged = await fetch(apiOrigin + "/v1/dashboard", {
          headers: { "X-Admin-ID": "forged", "X-Role": "administrator" },
        });
        assert.equal(forged.status, 401);
        assert.equal(
          (
            await fetch(apiOrigin + "/v1/collection", {
              method: "POST",
              headers: { "X-Admin-ID": "forged" },
            })
          ).status,
          401,
        );

        const browser = await chromium.launch();
        t.after(() => browser.close());
        const page = await browser.newPage({
          viewport: useUniQUEDefaults
            ? { width: 390, height: 844 }
            : { width: 1280, height: 800 },
        });
        page.setDefaultTimeout(12000);
        await page.clock.install();
        const pageErrors: string[] = [];
        page.on("pageerror", (error) => pageErrors.push(error.message));

        const login = page.getByRole("button", { name: "UniQUE でログイン" });
        const refused = page
          .getByRole("alert")
          .filter({ hasText: "管理者ロールの確認に失敗" });
        await page.goto(publicOrigin);
        await login.click();
        await refused.waitFor();
        assert.equal(
          (
            await browser
              .contexts()[0]
              ?.request.get(publicOrigin + "/api/admin/dashboard")
          )?.status(),
          401,
        );
        assert.equal(
          (await db.query('SELECT count(*)::int AS n FROM "session"')).rows[0]
            ?.n,
          0,
        );

        fake.state.role = true;
        if (useUniQUEDefaults) {
          assert.equal(fake.state.userInfoRequests, 1);
          fake.state.userInfoMismatch = true;
          await page.goto(publicOrigin);
          await login.click();
          await refused.waitFor();
          assert.equal(
            (await db.query('SELECT count(*)::int AS n FROM "session"')).rows[0]
              ?.n,
            0,
          );
          fake.state.userInfoMismatch = false;

          fake.state.invalidUserInfoRoles = true;
          await page.goto(publicOrigin);
          await login.click();
          await refused.waitFor();
          assert.equal(
            (await db.query('SELECT count(*)::int AS n FROM "session"')).rows[0]
              ?.n,
            0,
          );
          fake.state.invalidUserInfoRoles = false;
        }
        await page.goto(publicOrigin);
        await login.click();
        await page.getByText("検証用 管理者", { exact: true }).waitFor();
        const session = await db.query(
          'SELECT "id", "expiresAt", "createdAt", "oidcIssuer" FROM "session"',
        );
        assert.equal(session.rowCount, 1);
        const live = session.rows[0];
        assert(
          live.expiresAt.getTime() - live.createdAt.getTime() <=
            8 * 3600000 + 10,
        );
        assert.equal(live.oidcIssuer, fake.origin);
        for (const issuer of ["https://previous-issuer.invalid", null]) {
          await db.query('UPDATE "session" SET "oidcIssuer"=$1 WHERE "id"=$2', [
            issuer,
            live.id,
          ]);
          assert.equal(
            (
              await page.request.get(publicOrigin + "/api/admin/dashboard")
            ).status(),
            401,
          );
        }
        await db.query('UPDATE "session" SET "oidcIssuer"=$1 WHERE "id"=$2', [
          fake.origin,
          live.id,
        ]);

        const register = page.getByRole("button", { name: "個人 Pool を登録" });
        await register.waitFor();
        const dashboardRefresh = page.waitForResponse(
          (response) =>
            response.url().endsWith("/api/admin/dashboard") &&
            response.request().method() === "GET",
        );
        await page.clock.fastForward(15001);
        assert.equal((await dashboardRefresh).status(), 200);
        assert.equal(
          (
            await db.query(
              "SELECT count(*)::int AS n FROM quota_collection_requests",
            )
          ).rows[0]?.n,
          0,
        );

        await register.click();
        await page
          .getByLabel("Pool", { exact: true })
          .selectOption("personal/alice");
        await page.getByLabel("Proxmox ユーザー").fill("alice@fixture");
        await page.getByLabel("CPU 上限 (vCPU)").fill("5");
        await page.getByLabel("メモリ 上限 (MiB)").fill("3072");
        await page.getByLabel("VM 上限 (台)").fill("2");
        let releaseSave = () => {};
        const savePaused = new Promise<void>((resolve) => {
          releaseSave = resolve;
        });
        await page.route(
          "**/api/admin/pools",
          async (route) => {
            await savePaused;
            await route.continue();
          },
          { times: 1 },
        );
        const saveRequest = page.waitForRequest(
          (request) =>
            request.url().endsWith("/api/admin/pools") &&
            request.method() === "POST",
        );
        try {
          await page.getByRole("button", { name: "保存", exact: true }).click();
          await saveRequest;
          await register.click();
        } finally {
          releaseSave();
        }
        await page.getByText("個人 Pool を登録しました。").waitFor();
        await page.getByRole("heading", { name: "個人 Pool を登録" }).waitFor();
        await page.getByRole("button", { name: "キャンセル" }).click();
        await page.getByText("超過", { exact: true }).waitFor();
        await page.getByRole("columnheader", { name: "メモリ (MiB)" }).waitFor();
        assert.equal(
          await page.evaluate(() => document.documentElement.scrollWidth),
          page.viewportSize()?.width,
        );
        const audit = await db.query(
          "SELECT caller,oidc_subject,session_id FROM quota_admin_audit WHERE action='register_pool'",
        );
        assert.deepEqual(audit.rows, [
          {
            caller: "quota-web",
            oidc_subject: "fixture-oidc-subject",
            session_id: live.id,
          },
        ]);

        assert.equal(
          await page.getByRole("button", { name: "VM 一覧", exact: true }).count(),
          0,
        );
        assert.equal(
          (await page.request.get(publicOrigin + "/api/admin/vms")).status(),
          404,
        );

        fake.state.vmMemory = 1536;
        const refresh = page.getByRole("button", { name: "表示を更新" });
        await refresh.click();
        await page
          .getByText("Proxmox の VM と Pool を更新しました。", { exact: true })
          .waitFor();
        await page.getByText("3,584", { exact: true }).waitFor();
        const refreshAudit = await db.query(
          "SELECT oidc_subject,session_id FROM quota_admin_audit WHERE action='request_collection'",
        );
        assert.deepEqual(refreshAudit.rows, [
          { oidc_subject: "fixture-oidc-subject", session_id: live.id },
        ]);

        fake.state.vmConfigUnavailable = true;
        await refresh.click();
        await page
          .getByRole("alert")
          .filter({ hasText: "再収集に失敗しました。" })
          .waitFor();
        await page.getByText("3,584", { exact: true }).waitFor();
        fake.state.vmConfigUnavailable = false;
        await refresh.click();
        await page
          .getByText("Proxmox の VM と Pool を更新しました。", { exact: true })
          .waitFor();

        assert.equal(await page.getByRole("button", { name: "通知設定", exact: true }).count(), 0);
        await waitFor(
          async () =>
            fake.state.messages.length === 1 &&
            (await db.query("SELECT status FROM quota_delivery_attempts"))
              .rows[0]?.status === "sent",
          "Discord fixture acknowledgment did not reach the attempt history",
          21000,
        );
        assert.deepEqual(fake.state.messages[0]?.allowed_mentions, {
          parse: [],
        });
        assert.match(
          String(fake.state.messages[0]?.content),
          /所有者 alice@fixture/,
        );
        assert.doesNotMatch(String(fake.state.messages[0]?.content), /<@/);
        assert.match(
          String(fake.state.messages[0]?.content),
          /割当 6 \/ 上限 5/,
        );
        await page.getByRole("button", { name: "送信履歴" }).click();
        const initial = page.getByRole("row").filter({ hasText: "初回通知" });
        await initial.getByText("送信成功", { exact: true }).waitFor();
        const sentCPU = initial.getByText("CPU 6 / 5 vCPU", { exact: true });
        assert.equal(await sentCPU.isVisible(), false);
        await initial.getByText("詳細", { exact: true }).click();
        await sentCPU.waitFor();
        assert.equal(
          await page.evaluate(() => document.documentElement.scrollWidth),
          page.viewportSize()?.width,
        );

        fake.state.vmCores = 1;
        fake.state.vmMemory = 1024;
        await refresh.click();
        await waitFor(
          async () =>
            fake.state.messages.length === 2 &&
            (await db.query("SELECT status FROM quota_deliveries WHERE kind='resolution'"))
              .rows[0]?.status === "sent",
          "resolution notification did not reach Discord",
          12000,
        );
        assert.match(String(fake.state.messages[1]?.content), /割当量が上限内に戻りました/);
        assert.match(String(fake.state.messages[1]?.content), /所有者 alice@fixture/);
        await page.getByRole("button", { name: "個人 Pool", exact: true }).click();
        await page.getByRole("button", { name: "送信履歴" }).click();
        await page.getByRole("row").filter({ hasText: "解消通知" })
          .getByText("送信成功", { exact: true }).waitFor();

        fake.state.role = false;
        await page.reload();
        await page.getByText("検証用 管理者", { exact: true }).waitFor();
        const sameSession = (
          await db.query('SELECT "expiresAt" FROM "session" WHERE id=$1', [
            live.id,
          ])
        ).rows[0];
        assert.equal(sameSession.expiresAt.getTime(), live.expiresAt.getTime());
        await db.query(
          `UPDATE "session" SET "createdAt"=now()-interval '8 hours', "expiresAt"=now()+interval '1 hour' WHERE id=$1`,
          [live.id],
        );
        assert.equal(
          (
            await browser
              .contexts()[0]
              ?.request.get(publicOrigin + "/api/admin/dashboard")
          )?.status(),
          401,
        );
        await page.reload();
        await login.click();
        await refused.waitFor();
        assert.deepEqual(fake.state.failures, []);
        assert.deepEqual(pageErrors, []);
      } catch (error) {
        api.logs();
        web.logs();
        throw error;
      }
    },
  );
}
