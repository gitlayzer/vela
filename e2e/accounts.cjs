// TestConsoleAcceptance on 8795 uses an isolated notification transport.
// No real webhook credentials, device clipboard, or production server here.
const { chromium } = require("playwright-core");
const assert = require("node:assert/strict");
const { randomBytes, randomUUID } = require("node:crypto");
const { mkdirSync } = require("node:fs");
const { resolve } = require("node:path");
const { setTimeout: delay } = require("node:timers/promises");
const {
  adminUser, origin, password, redact, sensitive, send, session, signIn, enroll, disable,
} = require("./session.cjs");

const runId = randomBytes(5).toString("hex");
const ns = `people-${runId}`;
const developer = { name: `dev-${runId}`, password: password() };
const reviewerName = `review-${runId}`;
const alternateName = `other-${runId}`;
const target = `/v1/users/${developer.name}`;
const bindings = `/v1/users/${reviewerName}/channels`;
const config = `/v1/configs/${ns}/DEFAULT_GROUP/routing.json`;
const issued = new Set();
const errors = [];
const qa = resolve(__dirname, "../.qa");
const row = (page, name) => page.locator(`[data-user="${name}"]`);
const submit = (page) => page.locator("#modal button[type=submit]").click();
const close = async (page) => {
  await page.click("#modal [data-close]");
  await page.locator("#modal").waitFor({ state: "detached" });
};
async function fromUI(page, method, path, action, status = 200) {
  const [response] = await Promise.all([
    page.waitForResponse((r) => r.url() === origin + path && r.request().method() === method),
    action(),
  ]);
  assert.equal(response.status(), status, `${method} ${path}: ${response.status()}`);
  if (status === 204) return;
  const data = await response.json();
  sensitive(data.temporaryPassword);
  sensitive(data.token);
  return data;
}
async function choose(page, selector, value) {
  const trigger = page.locator(selector);
  assert.equal(await trigger.getAttribute("data-slot"), "select-trigger");
  await trigger.click();
  await page.click(`[role=listbox] [role=option][data-value="${value}"]`);
  await page.locator("[role=listbox]").waitFor({ state: "detached" });
}
async function newPage(browser, route) {
  const page = await browser.newPage({ viewport: { width: 1440, height: 900 }, reducedMotion: "reduce" });
  page.setDefaultTimeout(15000);
  page.on("pageerror", (error) => errors.push(error.message));
  page.on("console", (m) => {
    if (m.type() === "error" && !m.text().startsWith("Failed to load resource")) errors.push(m.text());
  });
  await page.goto(origin + "/#/" + route);
  return page;
}
async function shot(page, label) {
  await page.locator("[data-sonner-toast]").first().waitFor({ state: "detached" });
  assert.equal(await page.locator("#temporaryPassword,#channelUrl,#channelSecret,#tokenSecret").count(), 0);
  assert.ok(await page.evaluate(() =>
    document.documentElement.scrollWidth <= innerWidth &&
    [...document.querySelectorAll('input[type=password]')].every((el) => !el.value),
  ));
  await page.screenshot({ path: resolve(qa, `accounts-${label}.png`), animations: "disabled" });
}
async function noStorage(page) {
  assert.deepEqual(await page.evaluate(() => [localStorage.length, sessionStorage.length]), [0, 0]);
  const cookies = await page.context().cookies(origin + "/v1/session");
  assert.equal(cookies.length, 1);
  assert.ok(cookies[0].httpOnly && cookies[0].sameSite === "Strict" && cookies[0].path === "/v1/");
}
async function checkTemporary(page, result) {
  await page.locator("#temporaryPassword").waitFor();
  const value = await page.locator("#temporaryPassword").inputValue();
  assert.ok(value && value === result.temporaryPassword, "Temporary password was not shown exactly once");
  assert.ok(!(await page.locator("[data-sonner-toast]").allTextContents()).some((v) => v.includes(value)));
  await close(page);
  assert.ok(!(await page.locator("body").innerText()).includes(value));
  return value;
}
async function createDeveloper(page, admin) {
  await page.click("#userNew");
  await page.fill("#userName", developer.name);
  await choose(page, "#userRole", "editor");
  await submit(page);
  await page.locator("#userSpacesError").waitFor();
  await page.click(`#userSpace-${ns}`);
  await page.locator("#userSpacesError").waitFor({ state: "detached" });
  const result = await fromUI(page, "POST", "/v1/users", () => submit(page), 201);
  issued.add(developer.name);
  assert.equal(result.user.name, developer.name);
  assert.equal(result.user.role, "editor");
  assert.deepEqual(result.user.spaces, [ns]);
  assert.equal(result.user.mustChange, true);
  const initial = await checkTemporary(page, result);
  await row(page, developer.name).waitFor();
  assert.equal(await row(page, "admin").locator("[data-do=disable],[data-do=edit],[data-do=reset]").count(), 0);
  const users = await send("GET", "/v1/users", admin);
  assert.ok(!JSON.stringify(users).includes(initial));
  assert.ok(users.every((u) => !Object.keys(u).some((k) => /password|salt|hash|session|secret/i.test(k))));
  await shot(page, "users");
  return initial;
}
async function firstChange(browser, initial) {
  const page = await newPage(browser, `configs/${ns}`);
  const old = { name: developer.name, password: initial };
  const restricted = await fromUI(page, "POST", "/v1/login", () => signIn(page, old));
  assert.equal(restricted.mustChange, true);
  await page.locator("#newPassword").waitFor();
  await page.locator("#confirmPassword").waitFor();
  assert.equal(await page.locator(".workbench,#rail").count(), 0);
  assert.ok(restricted.sessionId && !restricted.token);
  const restrictedApi = await session(old, true);
  await send("GET", "/v1/spaces", restrictedApi, undefined, 403);
  await send("GET", "/v1/users", restrictedApi, undefined, 403);
  await noStorage(page);
  await shot(page, "first-change");
  await page.setViewportSize({ width: 375, height: 812 });
  await shot(page, "first-change-mobile");
  const [restored] = await Promise.all([
    page.waitForResponse((r) => r.url() === origin + "/v1/session"), page.reload(),
  ]);
  const resume = await restored.json();
  assert.ok(resume.mustChange && !resume.token && resume.sessionId === restricted.sessionId);
  assert.equal(resume.expiresAt, restricted.expiresAt);
  await page.locator("#currentPassword").waitFor();
  assert.ok(!(await page.inputValue("#currentPassword")));
  assert.equal(await page.locator(".workbench,#rail").count(), 0);
  await page.fill("#currentPassword", password());
  await page.fill("#newPassword", developer.password);
  await page.fill("#confirmPassword", developer.password);
  await page.press("#confirmPassword", "Enter");
  await page.locator('#currentPassword[aria-invalid="true"]:focus').waitFor();
  assert.equal(await page.locator('#newPassword[aria-invalid="true"]').count(), 0);
  await page.fill("#currentPassword", initial);
  const passwordRequests = [];
  page.on("request", (request) => {
    if (request.url() === origin + "/v1/password") passwordRequests.push(request.method());
  });
  await page.fill("#newPassword", developer.password);
  await page.fill("#confirmPassword", password());
  await page.press("#confirmPassword", "Enter");
  await page.locator('#confirmPassword[aria-invalid="true"]').waitFor();
  assert.deepEqual(passwordRequests, []);
  await page.fill("#confirmPassword", developer.password);
  await fromUI(page, "POST", "/v1/password", () => page.press("#confirmPassword", "Enter"), 204);
  await page.locator("#loginPassword").waitFor();
  assert.equal(await page.inputValue("#loginName"), developer.name);
  assert.ok(!(await page.inputValue("#loginPassword")));
  assert.equal(new URL(page.url()).hash, `#/configs/${ns}`);
  await send("GET", "/v1/spaces", restrictedApi, undefined, 401);
  await send("POST", "/v1/login", null, old, 401);
  await page.setViewportSize({ width: 1440, height: 900 });
  await signIn(page, developer);
  await page.locator("#create").waitFor();
  const security = page.getByRole("group", { name: "管理与安全", exact: true });
  assert.deepEqual(await security.locator("[data-view]").allTextContents(), ["账号安全", "个人设置"]);
  assert.equal(await page.locator("#rail :is([data-view=spaces],[data-view=users],[data-view=tokens],[data-view=ops])").count(), 0);
  assert.equal(new URL(page.url()).hash, `#/configs/${ns}`);
  await noStorage(page);
  console.log("PASS user creation, one-time password, first-login gate, rotation, session invalidation and deep link");
  return page;
}
async function changeOwnPassword(page, reviewer) {
  const previousApi = await session(reviewer);
  const original = await fromUI(page, "POST", "/v1/login", () => signIn(page, reviewer));
  assert.ok(original.sessionId && !original.token);
  await page.locator("[data-view=account]:visible").first().click();
  await page.click("#changePassword");
  const replacement = password();
  await page.fill("#currentPassword", reviewer.password);
  await page.fill("#newPassword", replacement);
  await page.fill("#confirmPassword", replacement);
  await fromUI(page, "POST", "/v1/password", () => submit(page), 204);
  await page.locator("#loginPassword").waitFor();
  await send("GET", "/v1/spaces", previousApi, undefined, 401);
  await send("POST", "/v1/login", null, reviewer, 401);
  const updated = { name: reviewer.name, password: replacement };
  const signedIn = await fromUI(page, "POST", "/v1/login", () => signIn(page, updated));
  assert.ok(!signedIn.mustChange && !signedIn.token && signedIn.sessionId !== original.sessionId);
  // A page bound to the old session cannot act on the newly installed cookie.
  assert.equal(await page.evaluate(async (id) => (await fetch('/v1/logout', {
    method: 'POST', headers: { 'X-Vela-Console': id },
  })).status, original.sessionId), 401);
  return session(updated);
}
async function bindReviewer(page, admin, reviewerToken) {
  const url = sensitive("https://open.feishu.cn/open-apis/bot/v2/hook/" + randomUUID());
  const secret = sensitive(randomBytes(18).toString("hex"));
  await page.locator("[data-view=account]:visible").first().click();
  await page.click("#channelNew");
  await page.fill("#channelName", "发布审批通知");
  await choose(page, "#channelKind", "feishu");
  await page.fill("#channelUrl", url);
  await page.fill("#channelSecret", secret);
  const created = await fromUI(page, "POST", bindings, () => submit(page), 201);
  await page.locator("#modal").waitFor({ state: "detached" });
  await page.getByText("发布审批通知", { exact: true }).first().waitFor();
  for (const token of [reviewerToken, admin]) {
    const channels = await send("GET", bindings, token);
    assert.equal(channels.length, 1);
    assert.equal(channels[0].kind, "feishu");
    assert.equal(channels[0].id, created.id);
    for (const value of [url.split("/").pop(), secret]) {
      assert.ok(!JSON.stringify([created, channels]).includes(value), "Channel secret leaked in API response");
      assert.ok(!(await page.locator("body").innerText()).includes(value), "Channel secret still visible");
    }
  }
  await noStorage(page);
  await shot(page, "account");
  return created.id;
}
async function submitAssigned(page, devToken) {
  await page.click("#create");
  await page.fill("#dataId", "routing.json");
  await page.fill("#content", '{"enabled":true}');
  await page.fill("#changeNote", "提交路由变更");
  await page.click("#assignee");
  const menu = page.getByRole("listbox");
  const option = (name) => menu.locator(`[role=option][data-value="${name}"]`);
  await option(reviewerName).waitFor();
  await option(alternateName).waitFor();
  assert.equal(await option(developer.name).count(), 0);
  await shot(page, "assignee");
  await option(reviewerName).click();
  await menu.waitFor({ state: "detached" });
  const proposal = await fromUI(page, "POST", config + "/proposals", () => submit(page), 201);
  assert.equal(proposal.status, "pending");
  assert.equal(proposal.author, developer.name);
  assert.equal(proposal.assignee, reviewerName);
  assert.ok(!proposal.reviewer);
  await send("GET", config, devToken, undefined, 404);
  return proposal;
}
async function waitForDelivery(token) {
  const start = Date.now();
  do {
    const [channel] = await send("GET", bindings, token);
    if (channel.status === "sent") {
      if (channel.attempts !== undefined) assert.equal(channel.attempts, 1);
      return;
    }
    await delay(150);
  } while (Date.now() - start < 15000);
  assert.fail("No successful delivery through the isolated QA transport");
}
async function decide(page, proposal, otherProposal, alternateToken, devToken) {
  const action = `/v1/releases/${proposal.id}`;
  await send("POST", action + "/approve", alternateToken, {}, 403);
  await send("POST", action + "/reject", alternateToken, { reason: "不是指定审批人" }, 403);
  await send("POST", action + "/approve", devToken, {}, 403);
  await send("GET", config, devToken, undefined, 404);
  await page.click("#rail [data-view=approvals]");
  const mine = page.locator("#mineOnly");
  const item = (id) => page.locator(`[data-proposal="${id}"]`);
  await mine.waitFor();
  if ((await mine.getAttribute("aria-checked")) === "true") await mine.click();
  await item(otherProposal.id).waitFor();
  await mine.click();
  await item(proposal.id).waitFor();
  await item(otherProposal.id).waitFor({ state: "detached" });
  await item(proposal.id).click();
  await page.locator("#approvalDecision").waitFor();
  assert.equal(new URL(page.url()).hash, `#/approvals/${ns}/${proposal.id}`);
  assert.ok((await page.locator(".workbench").innerText()).includes(reviewerName));
  await shot(page, "assigned-review");
  const result = await fromUI(page, "POST", action + "/approve", () =>
    page.locator("[data-page=approvals] form button[type=submit]").click(),
  );
  assert.equal(result.status, "approved");
  assert.equal(result.assignee, reviewerName);
  assert.equal(result.reviewer, reviewerName);
  assert.equal(result.published, 1);
  const read = await send("GET", config, devToken);
  assert.deepEqual(read, { enabled: true });
  await send("POST", `/v1/releases/${otherProposal.id}/withdraw`, devToken, {});
  console.log("PASS isolated Feishu delivery, no-channel submission, assigned-only review, alternate denial and publication");
}
async function manage(page, devToken) {
  // The developer rotated their password since this administrator opened the
  // page, so refresh the revision before each optimistic update.
  await fromUI(page, "GET", "/v1/users", () => page.click("#refresh"));
  const developerRow = row(page, developer.name);
  await developerRow.locator("[data-do=edit]").click();
  await choose(page, "#userRole", "viewer");
  const changed = await fromUI(page, "PATCH", target, () => submit(page));
  assert.equal(changed.role, "viewer");
  await page.locator("#modal").waitFor({ state: "detached" });
  await send("GET", "/v1/spaces", devToken, undefined, 401);
  const next = await session(developer);
  const catalog = await send("GET", "/v1/spaces", next);
  assert.equal(catalog.principal.role, "viewer");
  await fromUI(page, "GET", "/v1/users", () => page.click("#refresh"));
  await developerRow.locator("[data-do=reset]").click();
  const reset = await fromUI(page, "POST", target + "/reset", () => submit(page));
  const temporary = await checkTemporary(page, reset);
  await send("GET", "/v1/spaces", next, undefined, 401);
  await send("POST", "/v1/login", null, developer, 401);
  const forced = await session({ name: developer.name, password: temporary }, true);
  await send("GET", "/v1/spaces", forced, undefined, 403);
  await send("POST", "/v1/logout", forced, {}, 204);
  await send("GET", "/v1/spaces", forced, undefined, 401);
  console.log("PASS role change and password reset revoke live sessions, temporary login is restricted, logout is durable");
}
async function run() {
  mkdirSync(qa, { recursive: true });
  const admin = await session();
  await send("POST", "/v1/spaces", admin, { id: ns, name: "路由服务" }, 201);
  const browser = await chromium.launch({ channel: "chrome" });
  let channel;
  try {
    const management = await newPage(browser, "users");
    await signIn(management, adminUser);
    await management.locator("#userNew").waitFor();
    const initial = await createDeveloper(management, admin);
    const creator = await firstChange(browser, initial);
    const devToken = await session(developer);
    for (const name of [reviewerName, alternateName]) issued.add(name);
    const reviewer = await enroll(admin, reviewerName, "publisher", ns);
    const alternate = await enroll(admin, alternateName, "publisher", ns);
    const alternateToken = await session(alternate);
    const approver = await newPage(browser, `configs/${ns}`);
    const reviewerToken = await changeOwnPassword(approver, reviewer);
    channel = await bindReviewer(approver, admin, reviewerToken);
    await send("GET", bindings, devToken, undefined, 403);
    const proposal = await submitAssigned(creator, devToken);
    await waitForDelivery(reviewerToken);
    await send("POST", `/v1/releases/${proposal.id}/approve`, admin, {}, 403);
    await fromUI(management, "GET", "/v1/users", () => management.click("#refresh"));
    await row(management, reviewerName).locator("[data-do=channels]").click();
    await management.locator("#channelNew").waitFor();
    await management.getByText("发布审批通知", { exact: true }).first().waitFor();
    await management.locator(`[data-channel="${channel}"]`).filter({ hasText: "尝试 1 次" }).waitFor();
    await shot(management, "delivery");
    const unbound = await send("POST", config + ".other/proposals", devToken, {
      content: "{}", format: "json", expectedVersion: 0, operation: "publish",
      note: "未绑定渠道仍可送审", assignee: alternateName,
    }, 201);
    assert.equal(unbound.status, "pending");
    assert.deepEqual(await send("GET", `/v1/users/${alternateName}/channels`, alternateToken), []);
    await decide(approver, proposal, unbound, alternateToken, devToken);
    await management.locator(`[data-channel="${channel}"] [data-do=unbind]`).click();
    await fromUI(management, "DELETE", `${bindings}/${channel}`, () => submit(management), 204);
    await management.locator(`[data-channel="${channel}"]`).waitFor({ state: "detached" });
    channel = undefined;
    await management.getByRole("button", { name: "返回用户管理" }).click();
    await management.locator("#userNew").waitFor();
    assert.deepEqual(await send("GET", bindings, admin), []);
    await fromUI(approver, "POST", "/v1/logout", () => approver.click("#logout"), 204);
    await approver.locator("#loginName").waitFor();
    await approver.reload();
    await approver.locator("#loginName").waitFor();
    await send("GET", "/v1/spaces", reviewerToken);
    await send("POST", "/v1/logout", reviewerToken, {}, 204);
    await manage(management, devToken);
    await creator.reload();
    await creator.locator("#loginPassword").waitFor();
    assert.equal(await creator.locator(".workbench").count(), 0);
    assert.deepEqual(errors, []);
  } finally {
    await browser.close();
    if (channel) await send("DELETE", `${bindings}/${channel}`, admin, undefined, 204);
    await disable(admin, issued);
  }
}
run().catch((error) => {
  console.error(redact(error));
  process.exitCode = 1;
});
