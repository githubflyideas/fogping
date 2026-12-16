// Browser test for the cluster parts of the interface, against a real leader
// and a follower that joined it (TestBrowserServer, BROWSER_TEST_SERVE=cluster).
// Run: cd browser && npm ci && npm test
const {test} = require('node:test');
const assert = require('node:assert/strict');
const path = require('node:path');
const {spawn} = require('node:child_process');
const {chromium} = require(process.env.PLAYWRIGHT_MODULE || 'playwright');

function startCluster() {
  const child = spawn('go', ['test', '-count=1', '-run', '^TestBrowserServer$'], {
    cwd: path.join(__dirname, '..'),
    env: {...process.env, BROWSER_TEST_SERVE: 'cluster'},
    stdio: ['ignore', 'pipe', 'inherit'],
    detached: true,
  });
  return new Promise((resolve, reject) => {
    let out = '';
    const timer = setTimeout(() => reject(new Error('server did not start\n' + out)), 120000);
    child.stdout.on('data', b => {
      out += b;
      const l = out.match(/BROWSER_TEST_LEADER_URL=(\S+)/), f = out.match(/BROWSER_TEST_URL=(\S+)/);
      if (l && f) { clearTimeout(timer); resolve({child, leader: l[1], follower: f[1]}); }
    });
    child.on('exit', code => reject(new Error('server exited ' + code + '\n' + out)));
  });
}

async function openPage(browser, url, errors) {
  const page = await browser.newPage();
  await page.addInitScript(() => localStorage.setItem('fp_lang', 'en'));
  page.on('console', m => { if (m.type() === 'error') errors.push(m.text()); });
  page.on('pageerror', e => errors.push(e.message));
  page.on('dialog', d => d.accept());
  await page.goto(url);
  return page;
}
const row = (page, name) => page.locator('#tgtRows tr', {has: page.locator('td:first-child', {hasText: new RegExp('^' + name + '$')})});

test('follower and leader show and drive the cluster', {timeout: 180000}, async () => {
  const {child, leader, follower} = await startCluster();
  const browser = await chromium.launch();
  const errors = [];
  try {
    // Follower: the source of each target, and what can be done with it.
    const f = await openPage(browser, follower + '/#/targets', errors);
    await row(f, 'edge-tokyo').waitFor();
    assert.ok(await f.locator('#thOrigin').isVisible(), 'source column on a follower');
    assert.equal(await row(f, 'edge-tokyo').locator('.tag').textContent(), 'leader');
    assert.equal(await row(f, 'office-gw').locator('.tag').textContent(), 'this host');
    assert.equal(await row(f, 'edge-tokyo').getByRole('button', {name: 'Edit'}).count(), 0, 'a synced target is not edited here');
    assert.equal(await row(f, 'office-gw').getByRole('button', {name: 'Pause probing'}).count(), 0, 'a local target is not paused');

    // Paused here and the name clash are listed.
    assert.match(await f.locator('#stopCard').textContent(), /edge-paris/);
    assert.match(await f.locator('#clashCard').textContent(), /shared-dns[\s\S]*local target/);

    // Save as local: the form takes the settings, under a new name.
    await row(f, 'edge-tokyo').getByRole('button', {name: 'Save as local'}).click();
    assert.equal(await f.locator('#fName').inputValue(), 'edge-tokyo');
    assert.equal(await f.locator('#fSave').textContent(), 'Add');
    await f.locator('#fName').fill('edge-tokyo-here');
    await f.locator('#fSave').click();
    await row(f, 'edge-tokyo-here').waitFor();
    assert.equal(await row(f, 'edge-tokyo-here').locator('.tag').textContent(), 'this host');

    // Pause the synced one; it moves to the paused list. Resume edge-paris.
    await row(f, 'edge-tokyo').getByRole('button', {name: 'Pause probing'}).click();
    await f.locator('#stopRows tr', {hasText: 'edge-tokyo'}).waitFor();
    assert.equal(await row(f, 'edge-tokyo').count(), 0);
    await f.locator('#stopRows tr', {hasText: 'edge-paris'}).getByRole('button', {name: 'Resume'}).click();
    await f.locator('#stopRows tr', {hasText: 'edge-paris'}).waitFor({state: 'detached'});

    await f.goto(follower + '/#/settings');
    await f.locator('#clInfo dd', {hasText: 'follower'}).waitFor();
    assert.match(await f.locator('#clInfo').textContent(), new RegExp(leader.replace(/[.:/]/g, '\\$&')));
    assert.ok(!(await f.locator('#codeForm').isVisible()), 'no join codes on a follower');

    // Leader: nodes, a join code shown once, revoke.
    const l = await openPage(browser, leader + '/#/settings', errors);
    await l.locator('#clNodeRows tr', {hasText: 'sh-01'}).waitFor();
    assert.match(await l.locator('#clInfo').textContent(), /2 \/ 3/);
    assert.match(await l.locator('#clNodeRows tr', {hasText: 'sh-01'}).textContent(), /waiting for its first sync/);
    await l.locator('#cUses').fill('2');
    await l.getByRole('button', {name: 'Make a join code'}).click();
    await l.locator('#codeOut').waitFor();
    assert.match(await l.locator('#codeCmd').textContent(), /^FOGPING_JOIN_CODE='[a-z2-7]{26}' \.\/fogping --join=http:\/\/127\.0\.0\.1:\d+ --node-name=NAME$/);
    assert.match(await l.locator('#codeOnce').textContent(), /2 join/);
    assert.equal(await l.evaluate(() => JSON.stringify(localStorage)).then(s => /FOGPING_JOIN_CODE|[a-z2-7]{26}/.test(s)), false, 'the code is not stored');
    await l.locator('#clNodeRows tr', {hasText: 'sh-01'}).getByRole('button', {name: 'Revoke'}).click();
    await l.locator('#clNodeRows tr', {hasText: 'sh-01'}).locator('.tag', {hasText: 'revoked'}).waitFor();
    assert.match(await l.locator('#clInfo').textContent(), /1 \/ 3/);

    assert.deepEqual(errors, []);
  } finally {
    await browser.close();
    process.kill(-child.pid, 'SIGTERM');
  }
});
