// This test writes only to the disposable Go acceptance instance.
const { chromium } = require("playwright-core");
const { randomBytes } = require("node:crypto");
const { mkdirSync } = require("node:fs");
const { resolve } = require("node:path");
const assert = require("node:assert/strict");
const { origin: url, signIn, redact } = require("./session.cjs");
const dir = resolve(__dirname, "../.qa");
const ns = "ui-" + randomBytes(4).toString("hex");

async function run() {
  mkdirSync(dir, { recursive: true });
  const browser = await chromium.launch({ channel: "chrome" });
  const errors = [];
  try {
    const context = await browser.newContext({ reducedMotion: "reduce" });
    const p = await context.newPage();
    p.setDefaultTimeout(9000);
    p.on("pageerror", (e) => errors.push(e.message));
    p.on("response", (r) => {
      if (r.status() >= 400) errors.push(String(r.status()));
    });
    const shot = async (name) => {
      assert.equal(await p.locator("#tokenSecret").count(), 0);
      if (await p.locator("#loginPassword").count()) assert.equal(await p.inputValue("#loginPassword"), "");
      await p.mouse.move(0, 0);
      await p.screenshot({ path: resolve(dir, `ui-${name}.png`), animations: "disabled" });
    };
    const fits = async () =>
      assert.ok(
        await p.evaluate(() => document.documentElement.scrollWidth <= innerWidth),
        "Horizontal overflow at " + p.viewportSize().width,
      );
    const login = async () => {
      await signIn(p);
      await p.locator("main .workbench h1").waitFor();
    };
    const page = async (view, label, scope = "") => {
      await p.waitForFunction(
        ([v, label, scope]) =>
          location.hash === `#/${v}${scope}` &&
          document.title === `Vela 星帆 - ${label}` &&
          document.querySelector(`[data-page="${v}"] h1`)?.textContent === label,
        [view, label, scope],
      );
      await p.locator("[role=dialog],[role=alertdialog]").first().waitFor({ state: "detached" });
      assert.equal(await p.locator("#status,#rail [data-ns],#rail #namespacePicker").count(), 0);
      await fits();
    };
    const nav = async (view) => {
      if (await p.locator("#menu").isVisible()) await p.click("#menu");
      if (view === "account") {
        const rail = p.locator("#rail");
        const security = rail.getByRole("group", { name: "管理与安全", exact: true });
        await security.waitFor();
        assert.equal(await rail.locator("img,.sea").count(), 0);
        assert.deepEqual(await security.locator("[data-view]").allTextContents(), [
          "空间管理", "用户管理", "权限管理", "系统与审计", "账号安全", "个人设置",
        ]);
        assert.deepEqual(await rail.locator('[data-sidebar="footer"] [data-view]').allTextContents(), ["接入指南"]);
        if (p.viewportSize().width === 390) await shot("mobile-navigation");
      }
      await p.click(`#rail [data-view="${view}"]`);
    };
    await p.goto(url + "/#/approvals/public");
    await p.locator("#loginPassword").waitFor();
    assert.equal(await p.title(), "Vela 星帆 - 登录");
    assert.equal(await p.getAttribute("#loginPassword", "type"), "password");
    await p.getByText("会话有效期内可刷新或新开标签页", { exact: false }).waitFor();
    for (const [width, height] of [
      [320, 680],
      [390, 844],
      [768, 1024],
      [880, 700],
      [1024, 768],
      [1920, 1080],
      [1440, 900],
    ]) {
      await p.setViewportSize({ width, height });
      await fits();
      const [left, right] = await p.evaluate(() =>
        ["presentation", "authentication"].map((id) =>
          document.getElementById(id).getBoundingClientRect().toJSON(),
        ),
      );
      if (width >= 880) {
        assert.ok(
          Math.abs(left.width / width - 0.65) < 0.001 &&
            Math.abs(right.width / width - 0.35) < 0.001 &&
            left.x === 0 &&
            right.x === left.width,
        );
        assert.ok(left.height >= height && right.height >= height);
      } else assert.ok(right.y >= left.height && right.width === width);
      if ([390, 1440, 880, 768].includes(width)) await shot(`login-${width}`);
    }
    console.log("PASS full-screen 65/35 at 880, 1024, 1440, 1920 and stacked login at 320, 390, 768");
    await login();
    await page("approvals", "变更审批", "/public");
    await nav("spaces");
    await page("spaces", "空间管理");
    await p.locator("[data-space-open=public]").waitFor();
    await shot("spaces");
    await nav("tokens");
    await page("tokens", "权限管理");
    await nav("ops");
    await page("ops", "系统与审计");
    await p.goBack();
    await page("tokens", "权限管理");
    await p.goForward();
    await page("ops", "系统与审计");
    await nav("configs");
    await page("configs", "配置列表", "/public");
    await p.locator("#count").waitFor();
    await shot("empty");
    await p.click("#collapse");
    await p.locator("#rail[inert]").waitFor({ state: "attached" });
    await p.click("#collapse");
    console.log("PASS direct link after authentication, management pages, title, collapse, Back and Forward");
    await p.click("#namespacePicker");
    await p.click("#newSpace");
    await p.fill("#spaceNameInput", "默认空间");
    await p.fill("#spaceIdInput", ns);
    await p.click("#modal button[type=submit]");
    await page("configs", "配置列表", "/" + ns);
    await p.locator("[data-sonner-toast]").first().waitFor({ state: "hidden" });
    await p.click("#namespacePicker");
    await p.locator("#spaces [data-ns=public]").waitFor();
    const matches = p.locator("#spaces [data-ns]").filter({ hasText: "默认空间" });
    assert.ok((await matches.count()) >= 2);
    await shot("picker");
    await p.locator("#spaces input").fill("public");
    await p.locator("#spaces input").press("Enter");
    await page("configs", "配置列表", "/public");
    await p.fill("#q", "hidden-filter");
    await p.click("#namespacePicker");
    await p.click(`[data-ns="${ns}"]`);
    await page("configs", "配置列表", "/" + ns);
    assert.equal(await p.inputValue("#q"), "");
    await p.click("#namespacePicker");
    await p.getByRole("button", { name: "空间管理", exact: true }).last().click();
    await page("spaces", "空间管理");
    const scoped = { audit: "发布记录", trash: "回收站", approvals: "变更审批", guide: "接入指南" };
    for (const [view, label] of Object.entries(scoped)) {
      await nav(view);
      await page(view, label, "/" + ns);
      for (const id of ["public", ns]) {
        await p.click("#namespacePicker");
        await p.click(`[data-ns="${id}"]`);
        await page(view, label, "/" + id);
        if (view === "guide") {
          await p.locator('[data-nacos-guide]').filter({hasText: `spring.cloud.nacos.config.namespace=${id}`}).waitFor();
          await p
            .locator(".sample")
            .filter({ hasText: `/configs/${id}/` })
            .first()
            .waitFor();
        }
      }
    }
    console.log(
      "PASS quick create, duplicate names with IDs, keyboard search, context switch, filters and scope retention",
    );
    for (const width of [320, 390, 768, 1024]) {
      await p.setViewportSize({ width, height: 820 });
      await p.locator(width <= 900 ? "#menu" : "#rail").waitFor();
      for (const [v, label] of Object.entries({
        spaces: "空间管理",
        users: "用户管理",
        tokens: "权限管理",
        ops: "系统与审计",
        account: "个人设置",
        approvals: "变更审批",
        configs: "配置列表",
      })) {
        await nav(v);
        await page(v, label, ["approvals", "configs"].includes(v) ? "/" + ns : "");
        await p
          .locator(".workbench [role=status]")
          .filter({ hasText: "正在加载" })
          .first()
          .waitFor({ state: "hidden" });
        await fits();
        if (width <= 768)
          assert.ok(
            await p.evaluate(() =>
              Array.from(document.querySelectorAll(".management-table [data-slot=table-container]")).every(
                (node) => node.scrollWidth <= node.clientWidth + 1,
              ),
            ),
            "Action column outside mobile view",
          );
        if (width === 390) await shot("mobile-" + v);
      }
    }
    const background = await p.locator(".workbench").evaluate((el) => getComputedStyle(el).backgroundImage);
    assert.match(background, /sea[^/]*\.svg/);
    const [refresh] = await Promise.all([
      p.waitForResponse((r) => r.url() === url + "/v1/spaces" && r.request().method() === "GET"),
      p.getByRole("button", { name: "刷新数据", exact: true }).click(),
    ]);
    assert.equal(refresh.status(), 200);
    await page("configs", "配置列表", "/" + ns);
    const anotherTab = await p.context().newPage();
    await anotherTab.goto(p.url());
    await anotherTab.locator('[data-page="configs"] h1').waitFor();
    assert.equal(new URL(anotherTab.url()).hash, `#/configs/${ns}`);
    const [resumed] = await Promise.all([
      p.waitForResponse((r) => r.url() === url + "/v1/session"),
      p.reload(),
    ]);
    assert.equal(resumed.status(), 200);
    const grant = await resumed.json();
    assert.ok(grant.sessionId && !grant.token && !grant.mustChange);
    await page("configs", "配置列表", "/" + ns);
    console.log("PASS data refresh, new tab and F5 retain the active session and namespace");
    assert.deepEqual(await p.evaluate(() => [localStorage.length, sessionStorage.length, document.cookie]), [
      0,
      0,
      "",
    ]);
    await p.click("#logout");
    await p.locator("#loginPassword").waitFor();
    assert.equal(new URL(p.url()).hash, "");
    await anotherTab.locator("#loginPassword").waitFor();
    await anotherTab.reload();
    await anotherTab.locator("#loginPassword").waitFor();
    await anotherTab.close();
    assert.deepEqual(errors, []);
    console.log("PASS logout updates both tabs, survives reload and leaves no script-readable credential");

    const recovery = await context.newPage();
    await recovery.goto(url + `/#/configs/${ns}`);
    await signIn(recovery);
    await recovery.locator("#refresh").waitFor();
    for (const endpoint of ["session", "spaces"]) {
      await recovery.route(`**/v1/${endpoint}`, (r) => r.fulfill({ status: 503 }), { times: 1 });
      await recovery.reload();
      await recovery.getByRole("button", { name: "重试", exact: true }).waitFor();
      assert.equal(await recovery.locator("#loginPassword,.workbench").count(), 0);
      await recovery.getByRole("button", { name: "重试", exact: true }).click();
      await recovery.locator("#refresh").waitFor();
      assert.equal(new URL(recovery.url()).hash, `#/configs/${ns}`);
    }
    async function interruptedLogout(tab, disableOnReload) {
      await tab.route("**/v1/logout", (route) => route.abort(), { times: 1 });
      await tab.click("#logout");
      await tab.getByText("未能确认服务端已退出", { exact: false }).waitFor();
      if (disableOnReload) await tab.addInitScript(disableOnReload);
      const requests = [];
      function record(request) {
        const path = new URL(request.url()).pathname;
        if (path.startsWith("/v1/")) requests.push(path);
      }
      tab.on("request", record);
      await tab.reload();
      await tab.locator("#loginPassword").waitFor();
      tab.off("request", record);
      assert.deepEqual(requests, ["/v1/session", "/v1/logout"]);
      assert.equal(await tab.locator(".workbench").count(), 0);
      assert.ok(await tab.evaluate(() => !document.cookie.includes("vela-logout-")));
      await tab.reload();
      await tab.locator("#loginPassword").waitFor();
    }
    const readBlocked = await context.newPage();
    await readBlocked.goto(recovery.url());
    await readBlocked.locator("#refresh").waitFor();
    await interruptedLogout(readBlocked, () => {
      Storage.prototype.getItem = () => { throw new DOMException("Blocked", "SecurityError"); };
    });
    await readBlocked.close();
    await signIn(recovery);
    await recovery.locator("#refresh").waitFor();
    await interruptedLogout(recovery, () => {
      Object.defineProperty(window, "localStorage", { get() { throw new DOMException("Disabled", "SecurityError"); } });
    });
    await signIn(recovery);
    await recovery.locator("#refresh").waitFor();
    await recovery.reload();
    await recovery.locator("#refresh").waitFor();
    await interruptedLogout(recovery);
    console.log("PASS retry failed restores and interrupted logout with storage blocked before or after reload");

    // Hold a successful logout response until another tab has installed a new cookie.
    await signIn(recovery);
    await recovery.locator("#refresh").waitFor();
    let release, revoked;
    const delayed = new Promise((resolve) => { release = resolve; });
    const processed = new Promise((resolve) => { revoked = resolve; });
    await recovery.route("**/v1/logout", async (route) => {
      const response = await route.fetch();
      revoked(response.status());
      await delayed;
      await route.fulfill({ response });
    }, { times: 1 });
    await recovery.click("#logout");
    assert.equal(await processed, 204);
    await login();
    release();
    await recovery.locator("#loginPassword").waitFor();
    await p.reload();
    await p.locator("#refresh").waitFor();
    await p.click("#logout");
    await p.locator("#loginPassword").waitFor();
    console.log("PASS delayed logout cannot clear a newer browser session");
  } finally {
    await browser.close();
  }
}
run().catch((e) => {
  console.error(redact(e));
  process.exitCode = 1;
});
