// Run against the already-started disposable PostgreSQL service with its embedded Vite build.
const assert = require("node:assert/strict");
const { randomBytes } = require("node:crypto");
const { mkdirSync, readFileSync } = require("node:fs");
const { resolve } = require("node:path");
const { chromium } = require("playwright-core");

const { adminUser, origin, session, fillLogin, enroll, disable, sensitive, redact } = require("./session.cjs");
let admin;
const accounts = new Map(), createdUsers = new Set();
const qa = resolve(__dirname, "../.qa");
const runId = randomBytes(6).toString("hex");
const ns = `pg-${runId}`;
const id = `limits-${runId}.json`;
const proposed = `proposed-${runId}.json`;
const key = (name, group = "DEFAULT_GROUP") => `/v1/configs/${ns}/${group}/${name}`;
const config = key(id);
const copy = key(id, "COPY");
const space = `/v1/spaces/${ns}`;
const [one, two, three, four] = [100, 200, 300, 400].map((limit) =>
  JSON.stringify({ limit, windowSeconds: 60, enabled: true }, null, 2),
);
const errors = [];
const unexpected = new Set();
const grants = new Map();

// Independent requests verify the API state and permissions behind the UI.
async function api(url, status, auth = admin, { method = "GET", headers = {}, body = undefined } = {}) {
  const response = await fetch(origin + url, {
    method,
    body,
    headers: { ...(auth && { Authorization: `Bearer ${auth}` }), ...headers },
    redirect: "error",
    signal: AbortSignal.timeout(15000),
  });
  assert.equal(response.status, status, `${method} ${url} returned ${response.status}, expected ${status}`);
  return response;
}
async function read(version, value, url = config, instance = "", gray = false) {
  const headers = instance ? { "X-Vela-Instance": instance } : {};
  const response = await api(url, value === null ? 404 : 200, admin, { headers });
  assert.equal(response.headers.get("x-vela-version"), String(version), url);
  assert.equal(response.headers.get("x-vela-gray"), gray ? "true" : null);
  if (value !== null) assert.equal(await response.text(), value, url);
}

const button = (scope, name) => scope.getByRole("button", { name, exact: true });
const dialog = (p) => p.locator("#modal");
const field = (p, name) => dialog(p).locator(`[name="${name}"]`);
const rows = (p) => p.locator("#list .row");
const row = (p, name = id) => rows(p).and(p.locator(`[title="${name}"]`));
const total = (p, n) => p.locator(`#count:text-is("${n}")`).waitFor();
const version = (p, n) => p.locator(`#detail .bar .chip:text-is("v${n}")`).waitFor();
const inSpace = (p, name) => p.locator(`#spaceId:text-is("${name}")`).waitFor();
async function choose(p, trigger, value) {
  assert.equal(await trigger.getAttribute("data-slot"), "select-trigger");
  await trigger.click();
  const menu = p.getByRole("listbox");
  const item = menu.locator(`[role="option"][data-value="${value}"]`);
  const text = await item.innerText();
  await item.click();
  await menu.waitFor({ state: "detached" });
  await trigger.filter({ hasText: text }).waitFor();
}
const tab = (p, name) => p.getByRole("tab", { name }).click();
const back = (p) => button(p, "返回配置列表").click();
const close = (p) => dialog(p).locator(".actions [data-close]").click();

// Pair expected failures with the exact response, so an unrelated 400/409 still fails the run.
async function requestFrom(p, control, method, url, status = 200) {
  const [response] = await Promise.all([
    p.waitForResponse((r) => r.request().method() === method && r.url() === origin + url),
    control.click(),
  ]);
  assert.equal(
    response.status(),
    status,
    `${method} ${url} returned ${response.status()}, expected ${status}`,
  );
  if (status >= 400) unexpected.delete(response);
  return response;
}
async function submit(p, name, method, url, status = 200, error) {
  const response = await requestFrom(p, button(dialog(p), name), method, url, status);
  if (error) await dialog(p).getByRole("alert").filter({ hasText: error }).waitFor();
  else await dialog(p).waitFor({ state: "hidden" });
  return response;
}
async function nav(p, name) {
  if (await p.locator("#menu").isVisible()) await button(p, "打开菜单").click();
  const control = button(p.locator("#rail"), name);
  const view = await control.getAttribute("data-view");
  await control.click();
  await p.locator(`[data-page="${view}"] h1`).filter({ hasText: name }).waitFor();
  await p.waitForFunction((label) => document.title === `Vela 星帆 - ${label}`, name);
  assert.equal(new URL(p.url()).hash.split("/")[1], view);
  await p.locator("[role=dialog],[role=alertdialog]").first().waitFor({ state: "detached" });
  if (!(await p.locator("#menu").isVisible()))
    assert.equal(await control.getAttribute("aria-current"), "page");
  assert.equal(await p.locator("#rail [data-ns],#rail #namespacePicker,#status").count(), 0);
  await fits(p);
}
async function selectSpace(p, name) {
  const view = await p.locator(".workbench").getAttribute("data-page");
  await p.locator("main header #namespacePicker").click();
  await p.locator(`#spaces [data-ns="${name}"]`).click();
  await inSpace(p, name);
  await p.locator("#spaces").waitFor({ state: "detached" });
  assert.equal(new URL(p.url()).hash, `#/${view}/${name}`);
}
async function login(browser, user = adminUser, mobile = false) {
  const p = await browser.newPage({
    viewport: mobile ? { width: 375, height: 812 } : { width: 1440, height: 900 },
    isMobile: mobile,
    hasTouch: mobile,
    reducedMotion: "reduce",
  });
  p.setDefaultTimeout(15000);
  p.on("pageerror", (e) => errors.push(e.message));
  p.on("console", (m) => {
    if (m.type() === "error" && !m.text().startsWith("Failed to load resource")) errors.push(m.text());
  });
  p.on("requestfailed", (r) => {
    const reason = r.failure()?.errorText;
    // React Query cancels obsolete GETs on navigation and filter changes.
    if (reason === "net::ERR_ABORTED" && r.method() === "GET" && r.url().startsWith(origin + "/v1/")) return;
    errors.push(`${r.method()} ${new URL(r.url()).pathname} ${reason}`);
  });
  p.on("response", (r) => {
    if (r.status() >= 400) unexpected.add(r);
  });
  await p.addInitScript(() => {
    document.addEventListener("securitypolicyviolation", (e) => console.error(`CSP ${e.effectiveDirective}`));
  });
  const index = await p.goto(origin);
  assert.equal(index.status(), 200);
  const csp = index.headers()["content-security-policy"] || "";
  assert.match(csp, /default-src 'self'(?:;|$)/);
  assert.match(csp, /frame-ancestors 'none'/);
  assert.doesNotMatch(csp, /script-src[^;]*'unsafe-(inline|eval)'/);
  assert.equal(await p.locator('script[type=module][src^="/assets/"]').count(), 1);
  await fillLogin(p, user);
  const response = await requestFrom(p, p.locator("form button[type=submit]"), "GET", "/v1/spaces");
  const catalog = await response.json();
  assert.equal(catalog.principal.name, user.name);
  assert.equal(catalog.storage, "postgresql");
  assert.equal(catalog.encrypted, true);
  await p.locator('[data-page="configs"] h1').waitFor();
  assert.equal(await p.title(), "Vela 星帆 - 配置列表");
  assert.equal(await p.getByText("服务在线").count(), 0);
  await p.locator("#count").waitFor();
  if (user === adminUser) {
    assert.equal(catalog.principal.role, "admin");
    await inSpace(p, "public");
    await total(p, 0);
  } else {
    assert.deepEqual(
      catalog.spaces.map((s) => s.id),
      [ns],
    );
    await inSpace(p, ns);
  }
  return p;
}

async function fits(p) {
  const overflow = await p.evaluate(() => {
    const nodes = document.querySelectorAll(
      "html,header,.workbench,.bar,.tabs,.titlebar,.filters,.pagination,.dialogBody,.actions",
    );
    return Array.from(nodes)
      .filter((el) => el.clientWidth && el.scrollWidth > el.clientWidth + 3)
      .map((el) => [innerWidth, el.className || el.tagName, el.scrollWidth, el.clientWidth]);
  });
  assert.deepEqual(overflow, []);
}
async function screenshot(p, name) {
  await p.locator("[data-sonner-toast]").first().waitFor({ state: "hidden" });
  assert.equal(await p.locator("#loginPassword,#tokenSecret").count(), 0);
  await fits(p);
  await p.screenshot({ path: resolve(qa, `pg-${name}.png`), animations: "disabled", fullPage: true });
}
async function newSpace(p, name, duplicate = false) {
  await nav(p, "空间管理");
  await p.locator("#spaceAdd").click();
  await field(p, "name").fill(`验收 ${name}`);
  await field(p, "id").fill(name);
  if (duplicate) {
    await submit(p, "创建空间", "POST", "/v1/spaces", 409, "已存在");
    await close(p);
  } else {
    await submit(p, "创建空间", "POST", "/v1/spaces", 201);
    await p.locator(`[data-page=spaces] [data-space-open="${name}"]`).click();
    await inSpace(p, name);
    await total(p, 0);
  }
}
async function draft(p, name, value) {
  await button(p.locator(".titlebar"), "新建配置").click();
  await field(p, "id").fill(name);
  assert.equal(await p.locator("#format").innerText(), "JSON");
  await field(p, "content").fill(value);
  await field(p, "note").fill("验收发布");
}
async function edit(p, value, fromList = false) {
  if (fromList) await button(row(p), "编辑").click();
  else await button(p, "编辑配置").click();
  await field(p, "content").fill(value);
  await field(p, "note").fill("调整限额");
}
async function published(p, n, value, url = config) {
  await version(p, n);
  await p
    .locator("#detail .code:not(.diff)")
    .filter({ hasText: `"limit": ${JSON.parse(value).limit}` })
    .waitFor();
  await read(n, value, url);
}
async function publishing(p) {
  await newSpace(p, ns);
  await newSpace(p, ns, true);
  await nav(p, "空间管理");
  await p.locator(`[data-space-edit="${ns}"]`).click();
  await field(p, "name").fill(`订单服务 ${runId}`);
  await submit(p, "保存修改", "PATCH", space);
  await p.locator(`[data-space-open="${ns}"]`).click();
  await p
    .locator("#spaceName")
    .filter({ hasText: `订单服务 ${runId}` })
    .waitFor();
  await selectSpace(p, "public");
  await selectSpace(p, ns);
  await draft(p, id, "{");
  for (const [format, text] of [
    ["json", "{"],
    ["yaml", "one: ["],
    ["toml", "[bad"],
  ]) {
    await choose(p, p.locator("#format"), format);
    await field(p, "content").fill(text);
    await submit(p, "发布配置", "PUT", config, 400, new RegExp(format, "i"));
    await read(0, null);
  }
  await choose(p, p.locator("#format"), "json");
  await field(p, "content").fill(one);
  await submit(p, "发布配置", "PUT", config);
  await published(p, 1, one);
  await back(p);
  await edit(p, two, true);
  await button(dialog(p), "预览变更").click();
  await p.locator("#draftDiff .line.add").filter({ hasText: "200" }).waitFor();
  await p.locator("#draftDiff .line.minus").filter({ hasText: "100" }).waitFor();
  await submit(p, "发布配置", "PUT", config);
  await published(p, 2, two);
  await back(p);
  const search = p.getByRole("searchbox", { name: "搜索配置" });
  for (const term of [id, "调整限额", '"limit": 200', "DEFAULT_GROUP", ""]) {
    await search.fill("no-match");
    await total(p, 0);
    await search.fill(term);
    await total(p, 1);
  }
  await choose(p, p.getByRole("combobox", { name: "分组筛选" }), "DEFAULT_GROUP");
  await button(row(p), id).click();
  await version(p, 2);
  console.log("PASS spaces, format validation, create, inline edit, preview and search");

  await tab(p, "历史版本");
  await p.locator('[data-compare="1"]').click();
  await dialog(p).locator(".line.add").filter({ hasText: "100" }).waitFor();
  await submit(p, "确认回滚", "POST", config + "/rollback");
  await published(p, 3, one);
  await nav(p, "发布记录");
  await button(row(p).filter({ hasText: "发布 v2" }), id).click();
  await button(p, "对比与回滚").click();
  await submit(p, "确认回滚", "POST", config + "/rollback");
  await published(p, 4, two);
  await tab(p, "接入方式");
  await p
    .locator(".sample")
    .filter({ hasText: config + "/watch" })
    .waitFor();
  const spring = await p.locator('[data-nacos-guide]').innerText();
  assert(spring.includes(`namespace=${ns}`) && spring.includes(`nacos:${id}?group=DEFAULT_GROUP&refreshEnabled=true`));
  assert(spring.includes('password=${NACOS_PASSWORD}'));
  await button(p, "克隆").click();
  await field(p, "group").fill("COPY");
  await submit(p, "发布配置", "PUT", copy);
  await published(p, 1, two, copy);
  await button(p, "移入回收站").click();
  await submit(p, "确认删除", "DELETE", copy);
  await read(2, null, copy);
  await button(row(p), id).click();
  await published(p, 4, two);
  console.log("PASS history and audit rollback, integration guide, clone and delete");
}

async function conflictAndGray(browser, p) {
  const other = await login(browser);
  await selectSpace(other, ns);
  await button(row(other), id).click();
  await published(other, 4, two);
  await edit(p, three);
  await edit(other, four);
  await submit(p, "发布配置", "PUT", config);
  await published(p, 5, three);
  await submit(other, "发布配置", "PUT", config, 409, "版本冲突");
  assert.ok(await button(dialog(other), "发布配置").isDisabled());
  await button(dialog(other), "对比服务器版本并保留草稿").click();
  await dialog(other).locator(".line.minus").filter({ hasText: "300" }).waitFor();
  await button(dialog(other), "基于 v5 继续编辑").click();
  assert.equal(await field(other, "content").inputValue(), four);
  await read(5, three);
  await submit(other, "发布配置", "PUT", config);
  await published(other, 6, four);
  await other.close();
  await button(p, "刷新数据").click();
  await published(p, 6, four);
  console.log("PASS independent sessions, conflict, retained draft and explicit rebase");

  for (const promote of [false, true]) {
    await tab(p, /^灰度/);
    await button(p, "新建灰度").click();
    await field(p, "instances").fill("canaryA");
    await field(p, "content").fill(two);
    await field(p, "note").fill("单实例验证");
    await submit(p, "发布灰度", "PUT", config + "/gray");
    await button(p, "转为全量").waitFor();
    await read(6, four);
    await read(6, four, config, "other");
    await read(6, two, config, "canaryA", true);
    const action = promote ? "转为全量" : "撤销灰度";
    await button(p, action).click();
    await submit(p, `确认${action}`, promote ? "POST" : "DELETE", config + (promote ? "/promote" : "/gray"));
    await published(p, promote ? 7 : 6, promote ? two : four);
    await read(promote ? 7 : 6, promote ? two : four, config, "canaryA");
  }
  console.log("PASS gray routing, cancellation and promotion");
}

async function archive(p, name, empty = false) {
  await nav(p, "空间管理");
  await p.locator(`[data-space-delete="${name}"]`).click();
  await field(p, "confirmId").fill(name);
  const include = field(p, "include");
  if (empty) assert.equal(await include.count(), 0);
  else {
    await button(dialog(p), "确认归档").click();
    assert.ok(await include.evaluate((el) => el.validity.valueMissing));
    await p.locator('#spaceIncludeError[data-slot="field-error"]').waitFor();
    assert.equal(await p.locator("#spaceInclude").getAttribute("aria-invalid"), "true");
    await p.locator("#spaceInclude").click();
    await field(p, "confirmId").fill("wrong");
    await button(dialog(p), "确认归档").click();
    await dialog(p).getByRole("alert").filter({ hasText: "不匹配" }).waitFor();
    await read(7, two);
    await field(p, "confirmId").fill(name);
  }
  await submit(p, "确认归档", "DELETE", `/v1/spaces/${name}`);
  await p.locator(`[data-page=spaces] [data-space-restore="${name}"]`).waitFor();
  await nav(p, "配置列表");
  await inSpace(p, "public");
  if (!empty) await read(8, null);
  await nav(p, "空间管理");
  await p.locator(`[data-space-restore="${name}"]`).click();
  await field(p, "confirmId").fill(name);
  await submit(p, "确认恢复", "POST", `/v1/spaces/${name}/restore`);
  await p.locator(`[data-page=spaces] [data-space-open="${name}"]`).click();
  await inSpace(p, name);
  await total(p, empty ? 0 : 1);
  if (!empty) {
    await read(9, two);
    await read(2, null, copy);
  }
}
async function mobileFlow(browser, p) {
  const mobile = await login(browser, adminUser, true);
  await selectSpace(mobile, ns);
  await button(row(mobile), id).click();
  await published(mobile, 9, two);
  await screenshot(mobile, "mobile");
  await edit(mobile, three);
  await screenshot(mobile, "mobile-editor");
  await submit(mobile, "发布配置", "PUT", config);
  await published(mobile, 10, three);
  await button(mobile, "移入回收站").click();
  await submit(mobile, "确认删除", "DELETE", config);
  await read(11, null);
  await nav(mobile, "回收站");
  await button(row(mobile).filter({ hasText: "DEFAULT_GROUP" }), id).click();
  await mobile.locator('[data-compare="10"]').click();
  await dialog(mobile).locator(".line.add").first().waitFor();
  await fits(mobile);
  await submit(mobile, "确认恢复", "POST", config + "/rollback");
  await published(mobile, 12, three);
  await back(mobile);
  await total(mobile, 1);
  await newSpace(mobile, `m-${ns}`);
  await archive(mobile, `m-${ns}`, true);
  await mobile.close();

  await button(p, "刷新数据").click();
  await row(p).locator(".version").filter({ hasText: "v12" }).waitFor();
  await button(row(p), id).click();
  await published(p, 12, three);
  for (const width of [320, 390, 650, 768, 1024, 1440]) {
    await p.setViewportSize({ width, height: 900 });
    await p.locator(width <= 900 ? "#menu" : "#rail").waitFor();
    await fits(p);
  }
  await back(p);
  console.log(
    "PASS populated and empty archive/restore, retained deletion, mobile edit and recovery, widths 320–1440",
  );
}

async function download(p, label, url, filename) {
  const [file, response] = await Promise.all([
    p.waitForEvent("download"),
    requestFrom(p, button(url === "/v1/backup" ? p.locator(".workbench") : dialog(p), label), "GET", url),
  ]);
  try {
    assert.equal(await file.failure(), null);
    assert.match(file.suggestedFilename(), filename);
    const bytes = readFileSync(await file.path());
    assert.ok(bytes.equals(await response.body()), "Downloaded bytes differ from the authenticated GET");
    return { bytes, headers: response.headers() };
  } finally {
    await file.delete();
  }
}
async function transfer(p) {
  await button(p, "导入 / 导出").click();
  const { bytes } = await download(p, "导出 JSON", `/v1/export?namespace=${ns}`, /\.json$/);
  const item = { group: "DEFAULT_GROUP", dataId: id, format: "json", content: three };
  assert.deepEqual(JSON.parse(bytes.toString()), { schema: 1, items: [item] });
  const batch = Array.from({ length: 101 }, (_, i) => ({
    ...item,
    group: "BATCH",
    dataId: `service-${String(i).padStart(3, "0")}.json`,
  }));
  const upload = (items) =>
    p.locator("#upload").setInputFiles({
      name: "batch.json",
      mimeType: "application/json",
      buffer: Buffer.from(JSON.stringify({ schema: 1, items })),
    });
  const url = `/v1/import?namespace=${ns}`;
  await upload([batch[0], item]);
  await submit(p, "确认导入", "POST", url, 409, "版本冲突");
  await read(0, null, key(batch[0].dataId, "BATCH"));
  await read(12, three);
  await upload(batch);
  await submit(p, "确认导入", "POST", url);
  await total(p, 102);
  const size = p.getByRole("combobox", { name: "每页条数" });
  assert.equal(await size.innerText(), "10 条 / 页");
  assert.equal(await rows(p).count(), 10);
  await screenshot(p, "desktop");
  const names = () => rows(p).evaluateAll((list) => list.map((r) => r.title));
  const first = await names();
  await button(p, "下一页").click();
  await p.locator('.pagination [aria-current="page"][aria-label="第 2 页"]').waitFor();
  assert.equal(new Set([...first, ...(await names())]).size, 20);
  await choose(p, size, "100");
  await rows(p).nth(99).waitFor();
  const all = await names();
  await button(p, "下一页").click();
  await row(p).waitFor();
  assert.equal(await rows(p).count(), 2);
  assert.deepEqual([...all, ...(await names())].sort(), [id, ...batch.map((r) => r.dataId)].sort());
  assert.ok(await button(p, "下一页").isDisabled());
  await choose(p, p.getByRole("combobox", { name: "分组筛选" }), "DEFAULT_GROUP");
  await total(p, 1);
  await row(p).waitFor();
  console.log("PASS authenticated export, atomic import rejection, 101 imports, paging and group filter");
}

const identityName = (role) => `${role}-${ns}`;
async function deniedPublish(auth) {
  await api(config, 403, auth, {
    method: "PUT",
    headers: { "Content-Type": "application/json" },
    body: JSON.stringify({ expectedVersion: 12, format: "json", content: four, note: "验证发布权限" }),
  });
  await read(12, three);
}
async function permissions(browser, p) {
  await nav(p, "权限管理");
  const tokens = {};
  {
    const role = "app";
    await p.locator("#tokenNew").click();
    await field(p, "name").fill(identityName(role));
    assert.equal(await p.locator("#tokenRole").count(), 0);
    await p.locator(`#tokenSpaces [id="tokenSpace-${ns}"]`).click();
    const response = await requestFrom(p, button(dialog(p), "签发令牌"), "POST", "/v1/tokens", 201);
    const issued = await response.json();
    grants.set(role, issued.id);
    assert.equal(issued.role, role);
    assert.ok(
      Math.abs((Date.parse(issued.expiresAt) - Date.now()) / 86400000 - 30) < 0.1,
      "Default expiry differs from 30 local days",
    );
    assert.deepEqual(issued.spaces, [ns]);
    tokens[role] = sensitive(await p.locator("#tokenSecret").inputValue());
    assert.ok(tokens[role].startsWith("vela_") && tokens[role] === issued.token, "Unexpected one-time token");
    await p.locator("#tokenBack").click();
    await button(p.locator("#tokenList"), `撤销 ${identityName(role)}`).waitFor();
    assert.equal(await p.locator("#tokenSecret").count(), 0);
  }
  await screenshot(p, "tokens");
  for (const role of ["viewer", "editor", "publisher"]) {
    const name = identityName(role);
    createdUsers.add(name);
    const user = await enroll(admin, name, role, ns);
    accounts.set(role, user);
    tokens[role] = await session(user);
    await api(`/v1/configs/public/DEFAULT_GROUP/${id}`, 403, tokens[role]);
    await api("/v1/users", 403, tokens[role]);
  }
  const listing = await (await api("/v1/tokens", 200)).text();
  for (const secret of Object.values(tokens))
    assert.ok(!listing.includes(secret), "Token list leaked a secret");
  assert.equal(await (await api(config, 200, tokens.app)).text(), three);
  await api("/v1/spaces", 403, tokens.app);
  await api(`/v1/configs/public/DEFAULT_GROUP/${id}`, 403, tokens.app);
  await api("/v1/tokens", 403, tokens.viewer);
  await api("/v1/backup", 403, tokens.publisher);
  for (const auth of [tokens.app, tokens.viewer, tokens.editor]) await deniedPublish(auth);
  const viewer = await login(browser, accounts.get("viewer"));
  await total(viewer, 102);
  await viewer.locator("#namespacePicker").click();
  assert.equal(await viewer.locator("#spaces [data-ns]").count(), 1);
  assert.equal(await viewer.locator("#spaces button").count(), 0);
  await viewer.keyboard.press("Escape");
  await viewer.evaluate(() => (location.hash = "#/tokens"));
  await viewer.waitForFunction((ns) => location.hash === `#/configs/${ns}`, ns);
  await viewer.evaluate(() => (location.hash = "#/audit/public"));
  await viewer.waitForFunction((ns) => location.hash === `#/audit/${ns}`, ns);
  await nav(viewer, "配置列表");
  assert.equal(await viewer.locator("#access,#manageSpaces,#ops,#create,[data-edit]").count(), 0);
  await button(viewer, "导出配置").click();
  await button(dialog(viewer), "导出 JSON").waitFor();
  assert.equal(await viewer.locator("#upload").count(), 0);
  await close(viewer);
  await viewer.getByRole("searchbox").fill(id);
  await button(row(viewer), id).click();
  await published(viewer, 12, three);
  assert.equal(await viewer.locator("[data-do=edit],[data-do=delete],[data-do=clone]").count(), 0);
  await tab(viewer, "历史版本");
  await viewer.locator('[data-compare="1"]').click();
  await dialog(viewer).locator(".line.add").first().waitFor();
  assert.equal(await dialog(viewer).locator("[type=submit]").count(), 0);
  await viewer.close();
  console.log("PASS scoped user accounts, mandatory password rotation, one-time app token and viewer restrictions");
  return tokens;
}
async function propose(p, url, operation) {
  const response = await submit(p, "提交审批", "POST", url + "/proposals", 201);
  const proposal = await response.json();
  assert.equal(proposal.operation, operation);
  assert.equal(proposal.author, identityName("editor"));
  assert.equal(proposal.status, "pending");
  return proposal;
}
async function review(p, proposal, action) {
  await nav(p, "变更审批");
  await p.locator(`[data-proposal="${proposal.id}"]`).waitFor();
  if (action === "withdraw") await screenshot(p, "approvals");
  await p.locator(`[data-proposal="${proposal.id}"]`).click();
  const page = p.locator("[data-page=approvals]");
  await page.locator('h1:text-is("申请详情")').waitFor();
  assert.ok(p.url().endsWith(`#/approvals/${ns}/${proposal.id}`));
  assert.equal(await p.locator("[role=dialog],#modal").count(), 0);
  const withdrawal = action === "withdraw";
  const deletion = proposal.operation === "delete";
  const label = withdrawal
    ? "撤回申请"
    : action === "reject"
      ? "确认驳回"
      : deletion
        ? "同意并删除"
        : "同意并发布";
  if (withdrawal) {
    assert.equal(await page.locator("#approvalDecision").count(), 0);
    await page.getByText(/不能审批自己的申请/).waitFor();
  } else {
    await choose(p, page.locator("#approvalDecision"), action);
    if (action === "reject") {
      await button(page, label).click();
      await page.getByRole("alert").filter({ hasText: "请填写原因" }).waitFor();
      await page.locator("[name=reason]").fill("请核对流量");
    }
  }
  const response = await requestFrom(p, button(page, label), "POST", `/v1/releases/${proposal.id}/${action}`);
  await page.locator("#approvalStatus").waitFor();
  if (withdrawal) await nav(p, "配置列表");
  const result = await response.json();
  assert.equal(result.status, { withdraw: "withdrawn", reject: "rejected", approve: "approved" }[action]);
  assert.equal(result.reviewer, identityName(withdrawal ? "editor" : "publisher"));
  if (action === "reject") assert.equal(result.reason, "请核对流量");
  if (action === "approve") assert.equal(result.published, proposal.request.expectedVersion + 1);
}
async function approvals(browser, p, tokens) {
  await nav(p, "空间管理");
  await p.locator(`[data-space-edit="${ns}"]`).click();
  await p.locator("#spaceApproval").click();
  await submit(p, "保存修改", "PATCH", space);
  await nav(p, "配置列表");
  await p.locator(".titlebar").getByText("双人审批").waitFor();
  await deniedPublish(tokens.publisher);
  const editor = await login(browser, accounts.get("editor"));
  const publisher = await login(browser, accounts.get("publisher"));
  await button(publisher, "导出配置").waitFor();
  for (const action of ["withdraw", "reject", "approve"]) {
    await draft(editor, proposed, four);
    const pending = await propose(editor, key(proposed), "publish");
    await read(0, null, key(proposed));
    await review(action === "withdraw" ? editor : publisher, pending, action);
    if (action === "approve") await read(1, four, key(proposed));
    else await read(0, null, key(proposed));
  }
  await editor.getByRole("searchbox").fill(id);
  await button(row(editor), id).click();
  await published(editor, 12, three);
  await tab(editor, "历史版本");
  await editor.locator('[data-compare="1"]').click();
  await field(editor, "note").fill("审批回滚");
  const rollback = await propose(editor, config, "rollback");
  await read(12, three);
  await review(publisher, rollback, "approve");
  await read(13, one);
  await button(editor, "刷新数据").click();
  await version(editor, 13);
  await button(editor, "移入回收站").click();
  await field(editor, "note").fill("审批删除");
  const deletion = await propose(editor, config, "delete");
  await read(13, one);
  await review(publisher, deletion, "approve");
  await read(14, null);
  await editor.close();
  await publisher.close();
  console.log(
    "PASS withdrawal, rejection with reason and separate approval for publish, rollback and deletion",
  );
}
async function revoke(p, tokens) {
  await nav(p, "权限管理");
  for (const [role, tokenId] of grants) {
    await button(p.locator("#tokenList"), `撤销 ${identityName(role)}`).click();
    await requestFrom(p, button(dialog(p), "确认撤销"), "DELETE", `/v1/tokens/${tokenId}`, 204);
    grants.delete(role);
    await dialog(p).waitFor({ state: "detached" });
    await p.locator(`[data-token-id="${tokenId}"]`).waitFor({ state: "detached" });
    await api(key(proposed), 401, tokens[role]);
  }

  await nav(p, "用户管理");
  for (const [role, user] of accounts) {
    const target = p.locator(`[data-user="${user.name}"]`);
    await target.locator('[data-do="disable"]').click();
    await requestFrom(p, dialog(p).locator('button[type="submit"]'), "PATCH", `/v1/users/${user.name}`);
    await dialog(p).waitFor({ state: "detached" });
    await target.locator('[data-do="enable"]').waitFor();
    await api(key(proposed), 401, tokens[role]);
    createdUsers.delete(user.name);
  }
  console.log("PASS UI revocation of the app token, user disablement and invalidation of all three sessions");
}

// backup.go uses minio/sio DARE 2.0. Check framing without a database key or restore CLI.
function checkBackup(bytes) {
  assert.ok(bytes.length > 32, "Empty backup");
  for (let offset = 0; offset < bytes.length;) {
    assert.equal(bytes[offset], 0x20, "Expected DARE 2.0");
    assert.equal(bytes[offset + 1], 0, "Expected AES-GCM");
    const length = bytes.readUInt16LE(offset + 2) + 1;
    const final = Boolean(bytes[offset + 4] & 0x80);
    offset += 16 + length + 16; // Header, encrypted payload and tag.
    assert.ok(offset <= bytes.length, "Truncated encrypted package");
    assert.equal(final, offset === bytes.length, "Invalid final package flag");
    if (!final) assert.equal(length, 65536);
  }
  for (const plain of ["vela/postgres/1\n", "vela/postgres/2\n", "PGCOPY\n", ns, id, three, admin, adminUser.password]) {
    assert.ok(!bytes.includes(plain), "Plaintext in encrypted backup");
  }
}
async function backup(p) {
  await nav(p, "系统与审计");
  await p.locator(".workbench").getByText("服务就绪", { exact: true }).waitFor();
  await p.locator(".workbench").getByText("PostgreSQL", { exact: true }).waitFor();
  await p.locator(".workbench").getByText("已开启", { exact: true }).waitFor();
  await p
    .locator("#opsList tbody tr")
    .filter({ hasText: ns })
    .filter({ hasText: "审批通过" })
    .first()
    .waitFor();
  await screenshot(p, "ops");
  const { headers, bytes } = await download(p, "下载备份", "/v1/backup", /\.vela$/);
  assert.match(headers["content-type"], /^application\/octet-stream/);
  assert.match(headers["content-disposition"], /attachment;.*\.vela/);
  assert.equal(headers["cache-control"], "no-store");
  checkBackup(bytes);

  console.log("PASS PostgreSQL status, audit and encrypted backup framing, download and plaintext checks");
}

async function run() {
  admin = await session();
  await api("/v1/spaces", 401, "");
  mkdirSync(qa, { recursive: true });
  const browser = await chromium.launch({ channel: "chrome" });
  try {
    console.log(`Chrome ${browser.version()} / ${ns}`);
    const p = await login(browser);
    await publishing(p);
    await conflictAndGray(browser, p);
    await archive(p, ns);
    await mobileFlow(browser, p);
    await transfer(p);
    const tokens = await permissions(browser, p);
    await approvals(browser, p, tokens);
    await revoke(p, tokens);
    await backup(p);
    await requestFrom(p, button(p, "退出登录"), "POST", "/v1/logout", 204);
    await p.locator("#loginPassword").waitFor();
    assert.equal(await p.title(), "Vela 星帆 - 登录");
    assert.ok(!(await p.locator("#loginPassword").inputValue()), "Credential retained after logout");
  } finally {
    await browser.close();
    // If a later assertion failed, revoke only the grants issued during this run.
    for (const tokenId of grants.values()) {
      await api(`/v1/tokens/${tokenId}`, 204, admin, { method: "DELETE" }).catch((e) =>
        errors.push(e.message),
      );
    }
    await disable(admin, createdUsers).catch((e) => errors.push(e.message));
    for (const r of unexpected)
      errors.push(`${r.status()} ${r.request().method()} ${new URL(r.url()).pathname}`);
  }
  assert.equal(errors.length, 0, "Browser or HTTP errors");
  console.log("PASS logout, CSP and no unexpected HTTP, network, console or page errors");
}
run().catch((error) => {
  console.error(redact([error.stack || error.message, ...errors].join("\n")));
  process.exitCode = 1;
});
