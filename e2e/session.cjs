// Helpers for the isolated TestConsoleAcceptance instance only. Browser sessions
// and independent API checks always sign in separately; no privileged QA token.
const assert = require("node:assert/strict");
const { randomBytes } = require("node:crypto");
const origin = "http://127.0.0.1:8795";
const privateValues = new Set();
function sensitive(value) {
  if (typeof value === "string" && value) privateValues.add(value);
  return value;
}
const adminUser = { name: "admin", password: sensitive(process.env.VELA_QA_PASSWORD) };
delete process.env.VELA_QA_PASSWORD;
assert.ok(adminUser.password?.length >= 12, "Set VELA_QA_PASSWORD for the isolated acceptance instance");
function redact(error) {
  let message = String(error.stack || error);
  for (const value of privateValues) message = message.replaceAll(value, "[redacted]");
  return message.replace(/vela_[\w-]{43}|Bearer [\w.-]+/g, "[redacted]");
}
function password() {
  return sensitive("Qa9!" + randomBytes(20).toString("hex"));
}
async function send(method, path, token, body, status = 200) {
  const response = await fetch(origin + path, {
    method,
    headers: {
      ...(token && { Authorization: `Bearer ${token}` }),
      ...(body !== undefined && { "Content-Type": "application/json" }),
    },
    body: JSON.stringify(body),
    redirect: "error",
    signal: AbortSignal.timeout(15000),
  });
  assert.equal(response.status, status, `${method} ${path} returned ${response.status}, expected ${status}`);
  if (status === 204 || status >= 400) {
    await response.arrayBuffer();
    return;
  }
  const data = await response.json();
  sensitive(data.token);
  sensitive(data.temporaryPassword);
  return data;
}
async function session(user = adminUser, mustChange = false) {
  const { name, password } = user;
  const result = await send("POST", "/v1/login", null, { name, password });
  assert.equal(result.mustChange, mustChange);
  assert.ok(result.token && Date.parse(result.expiresAt) > Date.now());
  return result.token;
}
async function fillLogin(page, user = adminUser) {
  await page.fill("#loginName", user.name);
  await page.fill("#loginPassword", user.password);
}
async function signIn(page, user = adminUser) {
  await fillLogin(page, user);
  await page.press("#loginPassword", "Enter");
}
async function enroll(admin, name, role, space) {
  const { user, temporaryPassword } = await send(
    "POST", "/v1/users", admin, { name, role, spaces: [space] }, 201,
  );
  assert.equal(user.name, name);
  assert.equal(user.role, role);
  assert.deepEqual(user.spaces, [space]);
  assert.equal(user.mustChange, true);
  assert.ok(temporaryPassword);
  const restricted = await session({ name, password: temporaryPassword }, true);
  await send("GET", "/v1/spaces", restricted, undefined, 403);
  const newPassword = password();
  await send("POST", "/v1/password", restricted, {
    currentPassword: temporaryPassword, newPassword,
  }, 204);
  await send("GET", "/v1/spaces", restricted, undefined, 401);
  return { name, password: newPassword };
}
async function disable(admin, names) {
  if (!names.size) return;
  const users = await send("GET", "/v1/users", admin);
  for (const { name, role, spaces, version, disabled } of users) {
    if (!names.has(name) || disabled) continue;
    await send("PATCH", `/v1/users/${name}`, admin, { role, spaces, version, disabled: true });
  }
}
module.exports = { adminUser, origin, password, redact, sensitive, send, session, fillLogin, signIn, enroll, disable };
