// Only for the disposable TestConsoleAcceptance server. This script writes fixtures.
const { chromium } = require("playwright-core");
const { mkdirSync } = require("node:fs");
const { randomBytes } = require("node:crypto");
const { resolve } = require("node:path");
const assert = require("node:assert/strict");
const { origin: url, session, signIn, redact } = require("./session.cjs");
let token;
const ns = "acceptance-" + randomBytes(4).toString("hex");
const dir = resolve(__dirname, "../.qa");
const yaml =
  "gateway:\r\n  timeout: 1500ms\r\n  retries: 2\r\n  limits:\r\n    enabled: true\r\n    window: 60s\r\n    requests: 1000\r\n";
const path = `/v1/configs/${ns}/EDGE/gateway.yaml`;
async function api(route, method = "GET", body) {
  const r = await fetch(url + route, {
    method,
    redirect: "error",
    signal: AbortSignal.timeout(10000),
    headers: { Authorization: `Bearer ${token}`, "Content-Type": "application/json" },
    body: JSON.stringify(body),
  });
  assert.ok(r.ok, `${method} ${route} ${r.status}`);
  return await r.text();
}
async function test() {
  token = await session();
  mkdirSync(dir, { recursive: true });
  await api("/v1/spaces", "POST", { id: ns, name: "服务集成验证" });
  const fixture = [
    ["log-level.properties", "PLATFORM", "properties", "root=INFO", "调整默认日志级别"],
    ["feature-flags.json", "ACCOUNTS", "json", '{"invoices":true}', "启用发票入口"],
    ["order-worker.toml", "ORDERS", "toml", "concurrency = 8", "更新任务并发数"],
    ["cache.yaml", "CATALOG", "yaml", "ttl: 30s", "缩短库存缓存时间"],
    ["routing.json", "EDGE", "json", '{"timeout":3000}', "验证路由超时设置"],
    ["gateway.yaml", "EDGE", "yaml", yaml, "调整网关重试与请求限额"],
  ];
  for (const [name, group, format, content, note] of fixture)
    await api(`/v1/configs/${ns}/${group}/${name}`, "PUT", { format, content, note, expectedVersion: 0 });
  await api(`/v1/configs/${ns}/EDGE/routing.json/gray`, "PUT", {
    format: "json",
    content: '{"timeout":2000}',
    expectedVersion: 1,
    expectedGray: 0,
    percent: 10,
    note: "验证超时策略",
  });
  const browser = await chromium.launch({ channel: "chrome" });
  try {
    const p = await browser.newPage({ viewport: { width: 1440, height: 900 }, reducedMotion: "reduce" });
    p.setDefaultTimeout(10000);
    const errors = [];
    p.on("pageerror", (e) => errors.push(e.name));
    p.on("response", (r) => {
      if (r.status() >= 400) errors.push(r.status());
    });
    const shot = async (name) => {
      await p.mouse.move(0, 0);
      await p.locator("[data-sonner-toast]").first().waitFor({ state: "hidden" });
      await p.screenshot({ path: resolve(dir, `edge-${name}.png`), animations: "disabled" });
    };
    await p.goto(url);
    await signIn(p);
    await p.click("#namespacePicker");
    await p.click(`[data-ns="${ns}"]`);
    await p.locator("#list .row").nth(5).waitFor();
    await p.locator("#list .state.gray").waitFor();
    await shot("console");
    await p.keyboard.press("/");
    assert.ok(await p.locator("#q").evaluate((el) => el === document.activeElement));
    await p.fill("#q", "gateway");
    await p.locator('#count:text-is("1")').waitFor();
    await p.click("#list .row");
    await p.locator("#detail .code").waitFor();
    await p.click("[data-do=edit]");
    const changed = yaml.replace("1500ms", "2000ms");
    await p.fill("#content", changed.replaceAll("\r\n", "\n"));
    await p.fill("[name=note]", "将网关超时时间调整为 2 秒");
    await p.click("#toggleDiff");
    await p.locator("#draftDiff .line.add").filter({ hasText: "CRLF" }).waitFor();
    await p.click("#modal button[type=submit]");
    await p.locator('#detail .chip:text-is("v2")').waitFor();
    assert.equal(await api(path), changed);
    await p.locator("#detail .code").filter({ hasText: "2000ms" }).waitFor();
    await shot("detail");
    await p.setViewportSize({ width: 390, height: 844 });
    await shot("mobile");
    await p.click("[data-do=back]");
    assert.equal(await p.locator("#q").inputValue(), "gateway");
    console.log("PASS keyboard search, return to filtered list, CRLF diff and byte-exact publish");
    await p.setViewportSize({ width: 320, height: 680 });
    await p.click("#create");
    const name = "a".repeat(124) + ".txt";
    const longText = "行\n".repeat(4100) + "<b>尾行</b>";
    await p.fill("[name=id]", name);
    await p.fill("[name=group]", "B".repeat(128));
    const start = performance.now();
    await p.fill("#content", longText);
    assert.equal(await p.inputValue("#content"), longText);
    console.log(`PASS 4101-line Chrome input in ${Math.round(performance.now() - start)} ms`);
    await p.press("#content", "Control+z");
    assert.equal(await p.inputValue("#content"), "");
    await p.press("#content", "Control+Shift+z");
    assert.equal(await p.inputValue("#content"), longText);
    await p.click("#toggleDiff");
    assert.equal(await p.locator("#draftDiff textarea").last().inputValue(), longText);
    await p.click("#modal button[type=submit]");
    await p.getByText("仅显示前 4000 行", { exact: false }).waitFor();
    assert.equal(await p.locator("#detail .code .line").count(), 4000);
    assert.ok(await p.evaluate(() => document.documentElement.scrollWidth <= innerWidth));
    assert.equal(await api(`/v1/configs/${ns}/${"B".repeat(128)}/${name}`), longText);
    assert.deepEqual(await p.evaluate(() => [localStorage.length, sessionStorage.length]), [0, 0]);
    await p.reload();
    await p.locator("#list .row").first().waitFor();
    assert.equal(new URL(p.url()).hash, `#/configs/${ns}`);
    assert.equal(await p.locator("#loginPassword").count(), 0);
    assert.deepEqual(errors, []);
    console.log(
      "PASS 320px long identifiers, full 4101-line diff fallback and body, preview limit and authenticated reload",
    );
  } finally {
    await browser.close();
  }
}
test().catch((e) => {
  console.error(redact(e));
  process.exitCode = 1;
});
