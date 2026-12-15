// Check both modal/portal controls and regular pages. Use the disposable QA server only.
const { chromium } = require("playwright-core");
const assert = require("node:assert/strict");
const { randomBytes } = require("node:crypto");
const { origin, session, signIn, send, disable, redact } = require("./session.cjs");
let secret;
const ns = "a11y-" + randomBytes(5).toString("hex");
async function seed(path, method, body) {
  const r = await fetch(origin + path, {
    redirect: "error",
    method,
    headers: { Authorization: `Bearer ${secret}`, "Content-Type": "application/json" },
    body: JSON.stringify(body),
    signal: AbortSignal.timeout(12000),
  });
  assert.ok(r.ok, `fixture HTTP ${r.status}`);
}
async function run() {
  secret = await session();
  await seed("/v1/spaces", "POST", { id: ns, name: "可访问性检查" });
  await seed(`/v1/configs/${ns}/WEB/service.yaml`, "PUT", {
    format: "yaml",
    content: "timeout: 2000\n",
    expectedVersion: 0,
  });
  const browser = await chromium.launch({ channel: "chrome" });
  let checks = 0,
    problems = 0;
  const incomplete = new Set();
  try {
    const p = await browser.newPage({
      viewport: { width: 1440, height: 900 },
      reducedMotion: "reduce",
      locale: "zh-CN",
    });
    p.setDefaultTimeout(12000);
    await p.addInitScript({ path: require.resolve("axe-core/axe.min.js") });
    const scan = async (view, selector) => {
      await p.locator(selector).first().waitFor();
      await p
        .locator("[data-state=closed][role=dialog],[data-state=closed][role=listbox]")
        .first()
        .waitFor({ state: "detached" });
      const result = await p.evaluate(async () => {
        const { violations, incomplete } = await axe.run(document, {
          runOnly: { type: "tag", values: ["wcag2a", "wcag2aa", "wcag21a", "wcag21aa", "wcag22aa"] },
        });
        return {
          issues: violations.map((v) => ({
            id: v.id,
            nodes: v.nodes.slice(0, 2).map((n) => [n.target, n.failureSummary.slice(0, 230)]),
          })),
          review: incomplete.map((v) => v.id),
        };
      });
      checks++;
      for (const rule of result.review) incomplete.add(rule);
      for (const issue of result.issues) {
        problems++;
        console.log(view, JSON.stringify(issue));
      }
    };
    const nav = async (name) => {
      if (await p.isVisible("#menu")) await p.click("#menu");
      await p.click(`#rail [data-view=${name}]`);
      await p.waitForSelector(`[data-page=${name}] h1`);
    };
    const escape = async () => {
      await p.keyboard.press("Escape");
      await p.locator("[role=dialog],[role=listbox]").first().waitFor({ state: "detached" });
    };
    await p.goto(origin + "/#/configs/" + ns);
    await scan("login", "#loginPassword");
    await signIn(p);
    await scan("config list", "#list .row");
    await p.click("#namespacePicker");
    await scan("picker", "#spaces input");
    await escape();
    await p.click("#group");
    await scan("group options", "[role=listbox]");
    assert.ok(await p.locator("#refresh").evaluate((el) => !!el.closest("[inert]")));
    await escape();
    assert.ok(await p.locator("#refresh").evaluate((el) => !el.closest("[inert]")));
    await p.click("#list [aria-haspopup=menu]");
    await scan("row menu", "[role=menu]");
    await p.keyboard.press("Escape");
    await p.locator("[role=menu]").waitFor({ state: "detached" });
    await p.click("#create");
    await scan("editor", "#content");
    await p.click("#format");
    await scan("format options", "[role=listbox]");
    await p.keyboard.press("Escape");
    await p.locator("[role=listbox]").waitFor({ state: "detached" });
    await p.click("#modal button[type=submit]");
    await scan("field errors", "[data-slot=field-error]");
    await escape();
    await p.click("#list .row");
    await scan("detail", "#detail .code");
    await nav("approvals");
    await scan("approvals", "#pendingList [data-slot=empty]");
    await nav("spaces");
    await scan("spaces", "#spaceList [data-space-open]");
    await nav("tokens");
    await scan("tokens", "#tokenSearch");
    await p.click("#tokenNew");
    await scan("token form", "#tokenName");
    await p.click("#tokenExpires");
    await scan("calendar", "[data-slot=calendar]");
    await p.keyboard.press("Escape");
    await p.locator("[data-slot=calendar]").waitFor({ state: "detached" });
    await escape();
    await nav("users");
    await scan("users", "[data-user=admin]");
    await p.click("#userNew");
    await scan("user form", "#userName");
    await p.click("#userRole");
    await scan("user role", "[role=listbox]");
    await p.keyboard.press("Escape");
    await p.locator("[role=listbox]").waitFor({ state: "detached" });
    await escape();
    await p.locator("[data-view=account]:visible").first().click();
    await p.waitForSelector("[data-page=account] h1");
    await scan("account", "#channelNew");
    await p.click("#changePassword");
    await scan("change password", "#currentPassword");
    await escape();
    await p.click("#channelNew");
    await scan("channel form", "#channelUrl");
    await escape();
    await nav("ops");
    await scan("ops", "#opsTable");
    await p.setViewportSize({ width: 375, height: 812 });
    await scan("mobile ops", "#opsTable");
    await nav("configs");
    await scan("mobile list", "#list .row");
    await p.click("#menu");
    await scan("mobile nav", "#rail");
    const { temporaryPassword } = await send("POST", "/v1/users", secret, {
      name: ns, role: "editor", spaces: [ns],
    }, 201);
    try {
      await escape();
      await p.click("#logout");
      await signIn(p, { name: ns, password: temporaryPassword });
      await scan("first password change", "#newPassword");
    } finally {
      await disable(secret, new Set([ns]));
    }
    console.log(
      `axe-core ${await p.evaluate(() => axe.version)} / ${checks} page and overlay states / ${problems} violations / manual review categories: ${[...incomplete].sort().join(", ") || "none"}`,
    );
    assert.equal(problems, 0);
    console.log(
      "PASS automated WCAG A/AA checks for login, workspace, forms, popups, administration and mobile",
    );
  } finally {
    await browser.close();
  }
}
run().catch((e) => {
  console.error(redact(e));
  process.exitCode = 1;
});
