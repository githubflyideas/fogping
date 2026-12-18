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
    await f.setViewportSize({width:390, height:830});
    assert.equal(await f.evaluate(() => document.documentElement.scrollWidth), 390);
    await f.setViewportSize({width:1280, height:830});
    assert.deepEqual(await f.evaluate(() => {
      const raw = buildModel({tier:'raw', rounds:[{t:1,s:2,r:2,ms:[10,90]}, {t:2,s:4,r:4,ms:[10,10,10,10]}]},0,60,60);
      const hourly = buildModel({tier:'hourly', buckets:[{n:1,sent:2,loss:0},{n:1,sent:18,loss:100}]},0,7200,60);
      return [quant([10,90],.5), raw.stats.jitter, hourly.stats.loss];
    }), [10,40,90]);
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

    await f.goto(follower + '/#/settings/cluster');
    await f.locator('#clInfo dd', {hasText: 'follower'}).waitFor();
    assert.match(await f.locator('#clInfo').textContent(), new RegExp(leader.replace(/[.:/]/g, '\\$&')));
    assert.ok(!(await f.locator('#codeForm').isVisible()), 'no join codes on a follower');

    // Leader: nodes, a join code shown once, revoke.
    const l = await openPage(browser, leader + '/#/settings/cluster', errors);
    await l.locator('#clNodeRows tr', {hasText: 'sh-01'}).waitFor();
    assert.match(await l.locator('#clInfo').textContent(), /2 \/ 3/);
    assert.match(await l.locator('#clNodeRows tr', {hasText: 'sh-01'}).textContent(), /waiting for its first sync/);
    await l.locator('#cUses').fill('2');
    await l.getByRole('button', {name: 'Make a join code'}).click();
    await l.locator('#codeOut').waitFor();
    assert.match(await l.locator('#codeCmd').textContent(), /^FOGPING_JOIN_CODE='[a-z2-7]{26}' \.\/fogping --join=http:\/\/127\.0\.0\.1:\d+ --node-name=NAME$/);
    assert.match(await l.locator('#codeOnce').textContent(), /2 join/);
    assert.equal(await l.evaluate(() => JSON.stringify(localStorage)).then(s => /FOGPING_JOIN_CODE|[a-z2-7]{26}/.test(s)), false, 'the code is not stored');
    await l.goto(leader + '/#/');
    // Switching to a site whose summary fails shows nothing, not the last site's numbers.
    await l.waitForFunction(() => sites.some(x => !x.self));
    await l.evaluate(() => { summary = {targets: [{name: 'this-site-only', uid: 'u'}], counts: {}}; summarySite = 0; });
    const before = errors.length;
    await l.route(/\/api\/summary\?.*node=/, r => r.fulfill({status: 500, contentType: 'application/json', body: '{"error":"x"}'}));
    await l.evaluate(() => setSite(sites.find(x => !x.self).id));
    await l.waitForFunction(() => !summaryOK);
    assert.equal(await l.evaluate(() => summary.targets.length), 0, 'another site\'s targets under this site');
    await l.unroute(/\/api\/summary\?.*node=/);
    await l.evaluate(() => setSite(0));
    await l.waitForFunction(() => summaryOK && currentSite === 0); // the failed requests are over
    await l.waitForTimeout(200);
    errors.splice(before); // the 500 above is the point of the check
    await l.goto(leader + '/#/settings/cluster');
    await l.locator('#clNodeRows tr', {hasText: 'sh-01'}).waitFor();
    // Viewing sh-01's site while revoking it from Settings: the site goes
    // back to this host, and the page stays where the operator is.
    await l.evaluate(() => setSite(sites.find(x => !x.self).id));
    await l.waitForFunction(() => summaryOK && currentSite !== 0);
    await l.evaluate(() => { location.hash = '#/settings/cluster'; });
    await l.locator('#clNodeRows tr', {hasText: 'sh-01'}).getByRole('button', {name: 'Revoke'}).click();
    await l.locator('#clNodeRows tr', {hasText: 'sh-01'}).locator('.tag', {hasText: 'revoked'}).waitFor();
    await l.evaluate(() => loadSites()); // what the next refresh does
    assert.equal(await l.evaluate(() => currentSite), 0);
    assert.equal(await l.evaluate(() => location.hash), '#/settings/cluster');
    assert.match(await l.locator('#clInfo').textContent(), /1 \/ 3/);
    assert.deepEqual(errors, []);

    // Opened by a host name without a login (no --allow-host): the page says
    // why it is refused and what to add, not "connection lost".
    const named = await chromium.launch({args: ['--host-resolver-rules=MAP fogping.test 127.0.0.1']});
    try {
      const n = await named.newPage();
      await n.addInitScript(() => localStorage.setItem('fp_lang', 'en'));
      await n.goto(leader.replace('127.0.0.1', 'fogping.test') + '/');
      await n.locator('#refused').waitFor();
      assert.match(await n.locator('#refused').textContent(), /--allow-host=fogping\.test/);
      assert.equal(await n.locator('#runText').textContent(), 'Access refused');
    } finally {
      await named.close();
    }
  } finally {
    await browser.close();
    process.kill(-child.pid, 'SIGTERM');
  }
});

// The golden key of license_test.go, signed with the test key pair the test
// server's leader trusts.
const GOLDEN = 'FPK1.eyJ2IjoxLCJpZCI6IjAxMjM0NTY3ODlhYmNkZWYiLCJsaWNlbnNlZSI6IkV4YW1wbGUgTmV0d29ya3MiLCJub2RlcyI6MTAsImlzc3VlZCI6MTc2NTg0MzIwMCwiZXhwaXJlcyI6MH0.LFGDcReKBArYmqimEakGqA9hHp3dr0hTV5SHtmlgjRXkCU1puYS7v5CcUgT0KQleGfK1JMPlGlujvaK3EubdBA';

// A 1 × 1 PNG.
const PNG = Buffer.from('iVBORw0KGgoAAAANSUhEUgAAAAEAAAABCAQAAAC1HAwCAAAAC0lEQVR42mNkYAAAAAYAAjCB0C8AAAAASUVORK5CYII=', 'base64');

test('registration turns the extras on and off', {timeout: 180000}, async () => {
  const {child, leader} = await startCluster();
  const browser = await chromium.launch();
  const errors = [];
  try {
    // Unregistered, the last tab is Buy me a coffee: Dusk and the header and
    // footer are there to see, locked.
    const p = await openPage(browser, leader + '/#/settings/branding', errors);
    const tab = p.locator('#tabBranding');
    await p.locator('#brandLocked').waitFor();
    assert.equal(await tab.textContent(), 'Buy me a coffee');
    assert.equal(await tab.getAttribute('aria-current'), 'page');
    assert.ok(await p.locator('#themeSeg [data-theme-v="dusk"]').isDisabled(), 'Dusk locked unregistered');
    assert.ok(await p.locator('#bHead').isDisabled(), 'header locked unregistered');
    assert.ok(await p.locator('#logoUpload').isDisabled(), 'logo locked unregistered');
    assert.ok(await p.locator('#logoLocked').isVisible());
    assert.ok(await p.locator('#wordmark').isVisible());
    assert.ok(await p.locator('#regCard').isHidden(), 'one tab at a time');

    await p.getByRole('link', {name: 'Registration'}).click();
    const info = p.locator('#regInfo');
    await info.locator('dd', {hasText: 'not registered'}).waitFor();
    assert.ok(await p.locator('#brandCard').isHidden());
    assert.match(await info.textContent(), /Cluster node limit3/);

    // A wrong key says why and changes nothing.
    await p.locator('#regKey').fill('FPK1.nonsense');
    await p.getByRole('button', {name: 'Register', exact: true}).click();
    await p.locator('#regErr', {hasText: /damaged/}).waitFor();

    await p.locator('#regKey').fill(GOLDEN);
    await p.getByRole('button', {name: 'Register', exact: true}).click();
    await info.locator('dd', {hasText: 'Example Networks'}).waitFor();
    assert.match(await info.textContent(), /Cluster node limit10/);
    assert.equal(await p.locator('#regKey').inputValue(), '', 'the key is cleared from the form');
    assert.match(await p.locator('#regHint').textContent(), /Registered to Example Networks/);
    assert.equal(await tab.textContent(), 'Style and branding');
    assert.ok(await p.locator('#regKey').isHidden(), 'the key box closes once registered');
    await p.getByRole('button', {name: 'Replace the key…'}).click();
    assert.ok(await p.locator('#regKey').isVisible());

    await p.getByRole('link', {name: 'Cluster'}).click();
    await p.locator('#clInfo').waitFor();
    assert.match(await p.locator('#clInfo').textContent(), /2 \/ 10/, 'the cluster card follows at once');

    // Dusk theme, kept across a reload.
    await tab.click();
    await p.locator('#themeSeg').waitFor();
    assert.ok(await p.locator('#brandLocked').isHidden());
    assert.ok(await p.locator('#styleLocked').isHidden());
    await p.locator('#themeSeg [data-theme-v="dusk"]').click();
    assert.equal(await p.evaluate(() => document.documentElement.dataset.theme), 'dusk');
    await p.reload();
    await tab.locator('text=Style and branding').waitFor();
    assert.equal(await p.evaluate(() => document.documentElement.dataset.theme), 'dusk');

    // A logo of their own replaces the wordmark; an SVG is refused.
    assert.ok(await p.locator('#logoLocked').isHidden());
    await p.locator('#logoFile').setInputFiles({name: 'x.svg', mimeType: 'image/svg+xml', buffer: Buffer.from('<svg xmlns="http://www.w3.org/2000/svg"/>')});
    await p.locator('#logoErr', {hasText: /PNG, JPEG or GIF/}).waitFor();
    // Too large is said at once, without sending it.
    await p.locator('#logoFile').setInputFiles({name: 'big.png', mimeType: 'image/png', buffer: Buffer.concat([PNG, Buffer.alloc(300 << 10)])});
    await p.locator('#logoErr', {hasText: 'The file is larger than 256 KB.'}).waitFor();
    await p.locator('#logoFile').setInputFiles({name: 'logo.png', mimeType: 'image/png', buffer: PNG});
    await p.locator('#brandLogo').waitFor();
    assert.ok(await p.locator('#wordmark').isHidden());
    await p.waitForFunction(() => document.getElementById('brandLogo').naturalWidth === 1, null, {timeout: 5000});
    assert.equal(await p.locator('#logoPrev img').count(), 1);
    assert.equal(await p.locator('#logoErr').textContent(), '');

    // Header and footer, as text, on every page.
    await p.locator('#bHead').fill('Acme NOC <b>Tokyo</b>');
    await p.locator('#bFoot').fill('Call the NOC: +81 3 0000 0000');
    await p.locator('#brandForm').getByRole('button', {name: 'Save'}).click();
    await p.locator('#brandOk', {hasText: 'Saved.'}).waitFor();
    await p.goto(leader + '/#/');
    assert.equal(await p.locator('#brandHead').textContent(), 'Acme NOC <b>Tokyo</b>', 'shown as text, never as markup');
    assert.equal(await p.locator('#brandHead b').count(), 0);
    assert.ok(await p.locator('#brandFoot').isVisible());


    // Removing the key takes the extras away; the theme falls back.
    await p.goto(leader + '/#/settings/registration');
    await p.getByRole('button', {name: 'Remove the key'}).click();
    await info.locator('dd', {hasText: 'not registered'}).waitFor();
    assert.equal(await p.evaluate(() => document.documentElement.dataset.theme), 'light');
    assert.equal(await tab.textContent(), 'Buy me a coffee');
    assert.ok(await p.locator('#brandHead').isHidden());
    assert.ok(await p.locator('#brandLogo').isHidden(), 'the wordmark returns');
    assert.ok(await p.locator('#wordmark').isVisible());
    await tab.click();
    await p.locator('#brandLocked').waitFor();
    assert.ok(await p.locator('#themeSeg [data-theme-v="dusk"]').isDisabled());
    assert.ok(await p.locator('#bHead').isDisabled());
    assert.equal(await p.locator('#bHead').inputValue(), '');

    // The two 400s are the wrong key and the SVG sent on purpose above.
    assert.deepEqual(errors.filter(e => !/status of 400/.test(e)), []);
    assert.equal(errors.length, 2);
  } finally {
    await browser.close();
    process.kill(-child.pid, 'SIGTERM');
  }
});
