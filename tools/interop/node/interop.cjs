'use strict';
const { randomUUID } = require('node:crypto');
const { writeSync } = require('node:fs');
const { join } = require('node:path');
const { setTimeout: delay } = require('node:timers/promises');

const out = line => writeSync(1, line + '\n');
function check(ok, step) {
  if (!ok) throw new Error(step);
  out(`OK ${step}`);
}

async function main() {
  const sdk = process.env.NACOS_NODE_SDK || 'nacos';
  const { NacosConfigClient, DataClient } = require(sdk);
  // The cluster wrapper would also listen on a local IPC port (7777).
  check(require(sdk + '/package.json').version === '2.6.3' &&
    NacosConfigClient.DataClient === DataClient && typeof DataClient.prototype.subscribe === 'function', 'load');
  if (process.argv.includes('--check')) return;

  const { NACOS_ADDR: serverAddr, NACOS_NAMESPACE: namespace,
    NACOS_USERNAME: username, NACOS_PASSWORD: password } = process.env;
  const port = /^127\.0\.0\.1:([1-9][0-9]{0,4})$/.exec(serverAddr);
  if (!port || Number(port[1]) > 64535 || namespace !== 'sdk-test' || !username?.trim() || !password?.trim()) {
    throw new Error('fixture');
  }
  const group = 'DEFAULT_GROUP';
  const dataId = 'interop-node-' + randomUUID().replaceAll('-', '');
  out(`DATA_ID ${dataId}`);
  // This SDK authenticates every config request with username and password.
  const client = new DataClient({ serverAddr, namespace, username, password,
    cacheDir: join(process.cwd(), 'cache'), requestTimeout: 3000 });
  const initial = Promise.withResolvers();
  const changed = Promise.withResolvers();
  const fault = Promise.withResolvers();
  client.on('error', () => fault.resolve(false));
  function listener(content) {
    if (content === 'first') initial.resolve(true);
    if (content === 'second') changed.resolve(true);
  }
  const wait = (event, ms) => Promise.race([event.promise, fault.promise, delay(ms, false)]);
  try {
    check(await client.publishSingle(dataId, group, 'first'), 'publish');
    try {
      check(await client.getConfig(dataId, group) === 'first', 'read');
      client.subscribe({ dataId, group }, listener);
      try {
        // Wait for the SDK's initial fetch before testing the long-poll callback.
        check(await wait(initial, 8000), 'initial');
        check(await client.publishSingle(dataId, group, 'second'), 'update');
        check(await wait(changed, 45000), 'callback');
        check(await client.getConfig(dataId, group) === 'second', 'reread');
      } finally {
        client.unSubscribe({ dataId, group }, listener);
      }
    } finally {
      check(await client.remove(dataId, group), 'delete');
    }
    check(await client.getConfig(dataId, group) === null, 'absent');
  } finally {
    client.close();
  }
}

// close() leaves any outstanding long poll alive. Never print SDK errors containing credentials.
main().then(() => process.exit(0), error => {
  const status = /Server Error Status: ([1-5][0-9]{2}),/.exec(error?.message)?.[1];
  out(status ? `FAIL HTTP ${status}` : 'FAIL NodeClient');
  process.exit(1);
});
