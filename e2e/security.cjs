// Invoked only by TestSecurityBrowser. No persistent profile or network services.
const assert = require('node:assert/strict');
const { readFileSync } = require('node:fs');
const { randomBytes } = require('node:crypto');
const { chromium } = require('playwright-core');
let stage = 'fixture';

async function run() {
  const { origin, password, content } = JSON.parse(readFileSync(0, 'utf8'));
  assert.match(origin, /^http:\/\/127\.0\.0\.1:\d+$/);
  const browser = await chromium.launch({ channel: 'chrome' });
  try {
    const page = await browser.newPage({ reducedMotion: 'reduce' });
    page.setDefaultTimeout(10000);
    const errors = [];
    page.on('pageerror', () => errors.push('page'));
    await page.route('**/*', route => new URL(route.request().url()).origin === origin ? route.continue() : route.abort());
    const nav = view => page.click(`#rail [data-view="${view}"]`);
    const submit = () => page.click('#modal button[type=submit]');
    const login = async (name, secret) => {
      await page.fill('#loginName', name);
      await page.fill('#loginPassword', secret);
      await page.press('#loginPassword', 'Enter');
    };
    stage = 'login history';
    await page.goto(`${origin}/#/security`);
    await login('admin', password);
    await page.locator('#loginsTable').getByText('登录成功').first().waitFor();
    await page.reload();
    await page.locator('#loginsTable').waitFor();
    stage = 'idle session check';
    const idle = await browser.newPage();
    idle.setDefaultTimeout(8000);
    await idle.clock.install();
    await idle.goto(`${origin}/#/security`);
    await idle.fill('#loginName', 'admin');
    await idle.fill('#loginPassword', password);
    await idle.press('#loginPassword', 'Enter');
    await idle.locator('#loginsTable').waitFor();
    await idle.route('**/v1/session', route => route.fulfill({ status: 503 }), { times: 1 });
    const probe = () => idle.waitForResponse(r => r.url() === origin + '/v1/session');
    const [unavailable] = await Promise.all([probe(), idle.clock.fastForward(25_100)]);
    assert.equal(unavailable.status(), 503);
    assert.ok(await idle.locator('#loginsTable').isVisible());
    stage = 'device revocation';
    await page.click('[data-security=devices]');
    await page.locator('#devicesTable').getByText('当前设备').waitFor();
    await page.locator('[data-end-device]').first().click();
    await submit();
    await page.locator('#modal').waitFor({ state: 'detached' });
    const [revoked] = await Promise.all([probe(), idle.clock.fastForward(25_100)]);
    assert.equal(revoked.status(), 204);
    await idle.locator('#loginPassword').waitFor();
    await idle.close();
    await page.click('[data-security=audit]');
    await page.locator('#securityAudit').getByText('结束会话').first().waitFor();
    stage = 'channel opt-in';
    await nav('account');
    await page.click('[data-do=alert]');
    await submit();
    await page.getByRole('button', { name: '关闭锁定告警' }).waitFor();
    stage = 'pre-protect and undo';
    await nav('configs');
    for (const undo of [false, true]) {
      await page.click('#protectKey');
      if (undo) {
        await page.click('#protectionMode');
        await page.click('[role=option][data-value=remove]');
      }
      await page.fill('#protectDataId', 'never-published.txt');
      await page.fill('#protectConfirm', 'public/DEFAULT_GROUP/never-published.txt');
      const [result] = await Promise.all([
        page.waitForResponse(r => r.url().endsWith('/never-published.txt/sensitivity')), submit(),
      ]);
      assert.equal(result.status(), 204);
      await page.locator('#modal').waitFor({ state: 'detached' });
    }
    stage = 'protect';
    await page.getByText('protected.txt', { exact: true }).click();
    await page.click('#protectKey');
    await page.fill('#protectConfirm', 'public/ops/protected.txt');
    await submit();
    await page.getByText('敏感 · 正文已隐藏').waitFor();
    await page.getByText('protected.txt', { exact: true }).click();
    await page.click('[data-reveal]');
    assert.ok(!(await page.locator('body').innerText()).includes(content));
    stage = 'one-time reveal';
    await page.fill('#revealPassword', password);
    await submit();
    await page.locator('[data-revealed]').waitFor();
    assert.ok((await page.locator('[data-revealed]').textContent()) === content);
    await page.click('#modal [data-close]');
    await page.locator('#modal').waitFor({ state: 'detached' });
    assert.ok(!(await page.locator('body').innerText()).includes(content));
    stage = 'delegation';
    await nav('users');
    await page.click('#userNew');
    await page.fill('#userName', 'security-reader');
    await page.click('#userRole');
    await page.click('[role=option][data-value=auditor]');
    await submit();
    const initial = await page.inputValue('#temporaryPassword');
    await page.click('#modal [data-close]');
    await page.click('#logout');
    await login('security-reader', initial);
    const next = randomBytes(24).toString('hex');
    await page.fill('#newPassword', next);
    await page.fill('#confirmPassword', next);
    await page.press('#confirmPassword', 'Enter');
    await login('security-reader', next);
    stage = 'audit-only mobile';
    await page.locator('#loginsTable').waitFor();
    assert.equal(await page.locator('#rail [data-view=configs],#rail [data-view=users]').count(), 0);
    await page.setViewportSize({ width: 375, height: 812 });
    await page.click('[data-security=audit]');
    await page.locator('#securityAudit').getByText('查看敏感配置').waitFor();
    assert.ok(await page.evaluate(() => document.documentElement.scrollWidth <= innerWidth));
    assert.equal(errors.length, 0);
  } finally {
    await browser.close();
  }
}
run().then(() => console.log('PASS'), () => { console.log(stage); process.exitCode = 1; });
