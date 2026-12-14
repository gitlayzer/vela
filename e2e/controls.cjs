// Browser interactions against the disposable Go test server only.
const { chromium } = require("playwright-core");
const assert = require("node:assert/strict");
const { randomBytes } = require("node:crypto");
const { mkdirSync } = require("node:fs");
const { resolve } = require("node:path");
const { origin, session, signIn, fillLogin, sensitive, redact } = require("./session.cjs");
let secret;
const ns = "control-" + randomBytes(4).toString("hex"),
  other = ns + "-b";
const dir = resolve(__dirname, "../.qa");
const issued = new Set();
async function api(route, method = "GET", body) {
  const r = await fetch(origin + route, {
    method,
    headers: { Authorization: `Bearer ${secret}`, "Content-Type": "application/json" },
    body: JSON.stringify(body),
    redirect: "error",
    signal: AbortSignal.timeout(12000),
  });
  assert.ok(r.ok, `${method} ${route} HTTP ${r.status}`);
  return r.text();
}
async function run() {
  secret = await session();
  mkdirSync(dir, { recursive: true });
  for (const id of [ns, other]) await api("/v1/spaces", "POST", { id, name: "应用联调" });
  const longGroup = "B".repeat(128);
  for (const group of ["all", longGroup])
    await api(`/v1/configs/${ns}/${group}/values.yaml`, "PUT", {
      format: "yaml",
      content: "enabled: true",
      expectedVersion: 0,
    });
  const browser = await chromium.launch({ channel: "chrome" });
  const errors = [];
  try {
    const p = await browser.newPage({
      viewport: { width: 1366, height: 850 },
      timezoneId: "America/New_York",
      locale: "zh-CN",
    });
    p.setDefaultTimeout(8000);
    p.on("pageerror", (e) => errors.push(e.message));
    p.on("console", (m) => {
      if (m.type() === "error" && !m.text().startsWith("Failed to load resource:")) errors.push(m.text());
    });
    const requests = [];
    p.on("request", (r) => {
      if (r.url().startsWith(origin + "/v1/")) requests.push(r.method() + " " + new URL(r.url()).pathname);
    });
    const count = (key) => requests.filter((entry) => entry === key).length;
    const click = (s) => p.locator(s).click();
    const nav = async (view) => {
      if (await p.isVisible("#menu")) await click("#menu");
      await click(`#rail [data-view=${view}]`);
      await p.locator(`[data-page=${view}] h1`).waitFor();
    };
    const fit = async () =>
      assert.deepEqual(
        await p.evaluate(() =>
          Array.from(
            document.querySelectorAll(
              "html,.dialogBody,.filters,[data-slot=field],[data-slot=select-content],[data-radix-select-viewport],[data-slot=popover-content],[data-slot=calendar]",
            ),
          )
            .filter((el) => {
              const b = el.getBoundingClientRect();
              return (
                el.clientWidth &&
                (el.scrollWidth > el.clientWidth + 2 || b.left < -1 || b.right > innerWidth + 1)
              );
            })
            .map((el) => el.id || el.getAttribute("data-slot") || el.tagName),
        ),
        [],
      );
    const shot = async (name) => {
      assert.equal(await p.locator("#loginPassword,#tokenSecret").count(), 0);
      await fit();
      await p.screenshot({ path: resolve(dir, "controls-" + name + ".png"), animations: "disabled" });
    };
    const burst = (selector) =>
      p.locator(selector).evaluate((el) => {
        for (let i = 0; i < 6; i++) el.requestSubmit();
      });
    const menu = p.locator("[data-slot=select-content][data-state=open]");
    const open = async (id) => {
      const el = p.locator("#" + id);
      assert.equal(await el.getAttribute("data-slot"), "select-trigger");
      await el.click();
      await menu.waitFor();
      await fit();
    };
    const pick = async (id, value) => {
      await open(id);
      const item = menu.locator(`[role=option][data-value="${value}"]`);
      const label = await item.textContent();
      await item.click();
      await menu.waitFor({ state: "detached" });
      await p
        .locator("#" + id)
        .filter({ hasText: label })
        .waitFor();
    };
    const close = async () => {
      await click("#modal [data-close]");
      await p.locator("#modal").waitFor({ state: "detached" });
    };
    const login = async () => {
      await fillLogin(p);
      await burst("form");
      await p.locator(".workbench h1").waitFor();
    };
    const toast = p.locator("[data-sonner-toast]");
    const copied = toast.filter({ hasText: "已复制内容" });
    const clear = async () => {
      await p.mouse.move(0, 0);
      await toast.first().waitFor({ state: "detached" });
    };
    // Stub just the OS clipboard. No configuration or secret is copied to the host.
    await p.addInitScript(() => {
      window.copyCalls = 0;
      Object.defineProperty(navigator, "clipboard", {
        value: {
          writeText: async () => {
            window.copyCalls++;
            if (window.denyCopy) throw new DOMException("denied", "NotAllowedError");
            if (window.deferCopy) await new Promise((r) => (window.resolveCopy = r));
          },
        },
      });
      document.addEventListener("securitypolicyviolation", (e) => console.error(e.effectiveDirective));
    });
    await p.goto(origin + "/#/configs/" + ns);
    await click("form button[type=submit]");
    await p.locator("#loginError[data-slot=alert]").waitFor();
    assert.equal(count("GET /v1/spaces"), 0);
    assert.equal(count("POST /v1/login"), 0);
    await signIn(p, { name: "admin", password: "invalid-test-only" });
    await p.locator("#loginError").waitFor();
    assert.ok(!(await p.inputValue("#loginPassword")));
    assert.equal(new URL(p.url()).hash, `#/configs/${ns}`);
    await login();
    await p.locator('#count:text-is("2")').waitFor();
    assert.equal(count("POST /v1/login"), 2);
    assert.equal(count("GET /v1/spaces"), 1);
    console.log(
      "PASS inline login validation, bad credential cleared, six simultaneous login submissions sent once",
    );
    await p.setViewportSize({ width: 320, height: 700 });
    await open("group");
    await p.keyboard.press("/");
    assert.ok(!(await p.locator("#q").evaluate((el) => el === document.activeElement)));
    await p.keyboard.press("Escape");
    await p.waitForFunction(() => document.activeElement.id === "group");
    await pick("group", "all");
    await p.locator('#count:text-is("1")').waitFor();
    await pick("group", longGroup);
    await fit();
    await pick("group", "");
    await p.locator('#count:text-is("2")').waitFor();
    await p.locator("#pageSize").press("Enter");
    await menu.waitFor();
    await menu.locator('[role=option][data-value="10"]:focus').waitFor();
    await p.keyboard.press("ArrowDown");
    await menu.locator('[role=option][data-value="20"]:focus').waitFor();
    await p.keyboard.press("Enter");
    await p.locator("#pageSize").filter({ hasText: "20 条" }).waitFor();
    await p.waitForFunction(() => document.activeElement.id === "pageSize");
    await p.setViewportSize({ width: 1366, height: 850 });
    await p.locator("#q").focus();
    await p.keyboard.press("Control+b");
    assert.equal(await p.locator("#rail[inert]").count(), 0);
    const reads = count("GET /v1/configs");
    await p
      .locator("#q")
      .evaluate((el) => el.dispatchEvent(new CompositionEvent("compositionstart", { bubbles: true })));
    await p.fill("#q", "未完成");
    await p.waitForTimeout(325);
    assert.equal(count("GET /v1/configs"), reads);
    await p
      .locator("#q")
      .evaluate((el) => el.dispatchEvent(new CompositionEvent("compositionend", { bubbles: true })));
    await p.fill("#q", "v");
    await p.fill("#q", "values");
    await p.locator('#count:text-is("2")').waitFor();
    assert.equal(count("GET /v1/configs"), reads + 1);
    await p.fill("#q", "");
    await p.locator('#count:text-is("2")').waitFor();
    console.log(
      "PASS 320px long group, literal all and clear filter, keyboard selection, focus and IME search debounce",
    );
    await click("#create");
    await click("#modal button[type=submit]");
    await p.locator("#dataId[aria-invalid=true]").waitFor();
    assert.ok(
      await p
        .locator("#dataId")
        .evaluate(
          (el) =>
            el === document.activeElement &&
            document.getElementById(el.getAttribute("aria-describedby"))?.role === "alert",
        ),
    );
    await p.fill("#dataId", "service.yml");
    await p.fill("#content", "enabled: true");
    await open("format");
    await shot("select");
    await p.keyboard.press("Escape");
    await p.waitForFunction(() => document.activeElement.id === "format");
    await p.keyboard.press("Tab");
    assert.equal(await p.evaluate(() => document.activeElement.id), "toggleDiff");
    await p.fill("#dataId", "service.json");
    await p.locator("#format").filter({ hasText: "JSON" }).waitFor();
    await pick("format", "yaml");
    await p.locator("#content").press("End");
    await p.keyboard.press("Control+]");
    assert.equal(await p.inputValue("#content"), "enabled: true  ");
    const route = `/v1/configs/${ns}/DEFAULT_GROUP/service.json`;
    await burst("#modal");
    await p.locator("#detail .code").waitFor();
    assert.equal(count("PUT " + route), 1);
    assert.equal(await api(route), "enabled: true  ");
    await toast.filter({ hasText: "service.json" }).waitFor();
    const copy = "[data-do=copy]";
    await p.locator(copy).evaluate((el) => {
      for (let i = 0; i < 8; i++) el.click();
    });
    await copied.waitFor();
    assert.equal(await p.evaluate(() => window.copyCalls), 1);
    await p.mouse.move(0, 0);
    await shot("notices");
    assert.equal(await toast.count(), 2);
    for (let i = 0; i < 5; i++) {
      await p.waitForTimeout(475);
      await click(copy);
    }
    assert.equal(await copied.count(), 1);
    assert.equal(await p.evaluate(() => window.copyCalls), 6);
    await copied.waitFor({ state: "detached", timeout: 2200 });
    await p.evaluate(() => (window.denyCopy = true));
    await click(copy);
    await toast.filter({ hasText: "剪贴板不可用" }).waitFor();
    await click(copy);
    assert.equal(await toast.count(), 1);
    await p.evaluate(() => (window.denyCopy = false));
    await click(copy);
    await copied.waitFor();
    await toast.filter({ hasText: "剪贴板不可用" }).waitFor({ state: "detached" });
    await p.keyboard.press("Alt+t");
    await p.waitForFunction(() => !!document.activeElement.closest("[data-sonner-toaster]"));
    await copied.getByRole("button", { name: "关闭消息" }).click();
    await clear();
    console.log(
      "PASS field error link, nested Escape/Tab, extension detection, format override, one PUT, distinct notifications, leading debounce, fixed lifetime, denied clipboard and retry",
    );
    await click("[data-do=clone]");
    await pick("cloneTarget", other);
    await click("#modal button[type=submit]");
    await p.locator(`#spaceId:text-is("${other}")`).waitFor();
    assert.equal(await api(route.replace(ns, other)), "enabled: true  ");
    await click("[data-tab=gray]");
    await click("#setGray");
    await p.fill("#changeNote", "测试");
    for (const bad of ["", "-1", "101", "1.5", "1e1"]) {
      await p.fill("#grayPercent", bad);
      await click("#modal button[type=submit]");
      await p.locator("#grayPercent[aria-invalid=true]").waitFor();
    }
    for (const good of ["0", "100"]) {
      await p.fill("#grayPercent", good);
      assert.ok(await p.locator("#grayPercent").evaluate((el) => el.checkValidity()));
    }
    assert.equal(count("PUT " + route.replace(ns, other) + "/gray"), 0);
    await close();
    await nav("approvals");
    await pick("approvalStatus", "approved");
    await pick("approvalStatus", "");
    await p.waitForFunction(() => document.querySelector("#approvalStatus").innerText === "全部申请");
    console.log("PASS clone across equal display names, gray integer bounds, approval status and all reset");
    await nav("tokens");
    await clear();
    for (const permanent of [false, true]) {
      await click("#tokenNew");
      await p.fill("#tokenName", "ui-" + ns + (permanent ? "-long" : "-fixed"));
      await click("#tokenMint");
      await p.locator("#tokenScopesError[data-slot=field-error]").waitFor();
      await click("#tokenSpace-" + ns);
      assert.equal(await p.locator("#tokenScopesError").count(), 0);
      if (!permanent) {
        await p.setViewportSize({ width: 320, height: 690 });
        await click("#tokenExpires");
        await p.locator("[data-slot=calendar]").waitFor();
        await fit();
        await shot("calendar-mobile");
        await p.keyboard.press("Escape");
        await p.locator("[data-slot=calendar]").waitFor({ state: "detached" });
        await p.setViewportSize({ width: 1366, height: 850 });
        await click("#tokenExpires");
        await p.locator("[data-slot=calendar]").waitFor();
        await shot("calendar");
        const before = await p.locator("#tokenExpires").innerText();
        await p.locator("[data-selected-single=true]:focus").waitFor();
        await p.keyboard.press("ArrowRight");
        await p.locator("button[data-day]:focus:not([data-selected-single=true])").waitFor();
        await p.keyboard.press("Enter");
        await p.locator("[data-slot=calendar]").waitFor({ state: "detached" });
        assert.notEqual(await p.locator("#tokenExpires").innerText(), before);
        await pick("tokenHour", "14");
        await pick("tokenMinute", "05");
      } else {
        await click("#tokenPermanent");
        assert.ok(await p.isDisabled("#tokenExpires"));
      }
      const expiry = permanent
        ? undefined
        : await p
            .locator("#tokenExpires")
            .evaluate((el) => new Date(el.innerText.trim() + "T14:05").toISOString());
      const [response] = await Promise.all([
        p.waitForResponse((r) => r.url() === origin + "/v1/tokens" && r.request().method() === "POST"),
        click("#tokenMint"),
      ]);
      const created = await response.json();
      sensitive(created.token);
      assert.equal(created.role, "app");
      assert.equal(response.status(), 201);
      issued.add(created.id);
      assert.equal(response.request().postDataJSON().expiresAt, expiry);
      await p.locator("#tokenSecret").waitFor();
      await click("#tokenCopy");
      await toast.filter({ hasText: "已复制令牌" }).waitFor();
      assert.ok(
        !(await toast.allTextContents()).some((text) => text.includes(created.token)),
        "Sensitive clipboard content in toast",
      );
      await close();
      await api("/v1/tokens/" + created.id, "DELETE");
      issued.delete(created.id);
    }
    console.log(
      "PASS 320px calendar, date keyboard navigation, America/New_York to UTC, explicit no expiry, one-time token excluded from notifications",
    );
    await nav("ops");
    await clear();
    await p.route("**/v1/backup", (r) => r.fulfill({ status: 429, json: { error: "busy" } }), { times: 1 });
    await p.locator("#backupDb").evaluate((el) => {
      el.click();
      el.click();
    });
    await toast.filter({ hasText: "已有备份" }).waitFor();
    assert.equal(count("GET /v1/backup"), 1);
    const [download] = await Promise.all([p.waitForEvent("download"), click("#backupDb")]);
    assert.match(download.suggestedFilename(), /\.vela$/);
    await toast.filter({ hasText: "已开始下载加密备份" }).waitFor();
    await toast.filter({ hasText: "已有备份" }).waitFor({ state: "detached" });
    await nav("configs");
    await p.locator("#list .row").first().click();
    await p.evaluate(() => (window.deferCopy = true));
    await click(copy);
    await p.route("**/v1/spaces", (r) => r.fulfill({ status: 401, json: { error: "expired" } }), {
      times: 1,
    });
    await click("#refresh");
    await p.locator("#loginError").waitFor();
    assert.equal(new URL(p.url()).hash, "");
    await login();
    await p.evaluate(() => window.resolveCopy());
    await p.waitForTimeout(180);
    assert.equal(await toast.count(), 0);
    assert.deepEqual(errors, []);
    console.log(
      "PASS backup 429 and retry, 401 logout, old clipboard completion ignored on next login, no CSP or JS errors",
    );
    const phone = await browser.newPage({
      viewport: { width: 375, height: 740 },
      isMobile: true,
      hasTouch: true,
    });
    phone.setDefaultTimeout(8000);
    phone.on("pageerror", (e) => errors.push(e.message));
    await phone.goto(origin + "/#/approvals/public");
    await signIn(phone, { name: "admin", password: "wrong-qa-only" });
    await phone.locator("#loginError").waitFor();
    assert.equal(new URL(phone.url()).hash, "#/approvals/public");
    await signIn(phone);
    await phone.tap("#approvalStatus");
    await phone.tap("[role=option][data-value=rejected]");
    await phone
      .locator("#approvalStatus [data-slot=select-value]")
      .filter({ hasText: /^已驳回$/ })
      .waitFor();
    await phone.tap("#menu");
    await phone.tap("#rail [data-view=configs]");
    await phone.tap("#create");
    await phone.tap("#format");
    await phone.tap("[role=option][data-value=toml]");
    await phone
      .locator("#format [data-slot=select-value]")
      .filter({ hasText: /^TOML$/ })
      .waitFor();
    await phone.tap("#modal [data-close]");
    await phone.tap("#group");
    await phone.locator("[role=option]").first().waitFor();
    assert.ok(
      await phone.evaluate(
        () =>
          !!document.querySelector("#refresh").closest("[inert]") &&
          document.querySelector("[role=listbox]").getBoundingClientRect().right <= innerWidth,
      ),
    );
    await phone.tap('[role=option][data-value=""]');
    await phone.locator("[role=listbox]").waitFor({ state: "detached" });
    await phone.tap("#logout");
    await phone.locator("#loginPassword").waitFor();
    assert.deepEqual(errors, []);
    console.log(
      "PASS 375px touch emulation, sign-in retry retains approval route, touch selects status, format, group and logout",
    );
  } finally {
    await browser.close();
    for (const id of issued) await api("/v1/tokens/" + id, "DELETE");
  }
}
run().catch((e) => {
  console.error(redact(e));
  process.exitCode = 1;
});
