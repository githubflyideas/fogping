// The static demo of fogping: the web UI as shipped, served without a server.
// Every /api/ request the page makes is answered here, in the browser, from a
// model of a few links (see TARGETS). The model is a pure function of the target
// and the clock, so a round looks the same on every visit and every refresh, new
// rounds keep arriving, and "yesterday" and "last week" exist for COMPARE.
// Nothing is saved: a change is answered with a notice.
// Loaded before the page's own script (see build.sh); not part of the product.
(() => {
  'use strict';
  const DAY = 86400, HOUR = 3600;
  const RETENTION_DAYS = 93, HOT_DAYS = 2;
  const LOAD = Math.floor(Date.now() / 1000); // the demo's "now" for events tied to the visit
  const TZ = 9 * HOUR; // the links below live in Japan: evenings are JST evenings

  // ---- deterministic noise -------------------------------------------------
  const strHash = s => { let h = 2166136261; for (let i = 0; i < s.length; i++) h = Math.imul(h ^ s.charCodeAt(i), 16777619); return h >>> 0; };
  const mix = (a, b) => { let h = Math.imul(a ^ (b + 0x9e3779b9 + (a << 6) + (a >>> 2)), 0x85ebca6b); h ^= h >>> 13; h = Math.imul(h, 0xc2b2ae35); return (h ^ (h >>> 16)) >>> 0; };
  function rng(seed) { // mulberry32
    let a = seed >>> 0;
    return () => { a = (a + 0x6d2b79f5) >>> 0; let t = a; t = Math.imul(t ^ (t >>> 15), t | 1); t ^= t + Math.imul(t ^ (t >>> 7), t | 61); return ((t ^ (t >>> 14)) >>> 0) / 4294967296; };
  }
  const gauss = r => { let u = 0; while (!u) u = r(); return Math.sqrt(-2 * Math.log(u)) * Math.cos(2 * Math.PI * r()); };
  const r2 = v => Math.round(v * 100) / 100;

  // ---- the links -----------------------------------------------------------
  // base: quiet-hour RTT (ms); jit: spread of a round's samples; eve: how much
  // the evening peak lifts and widens the smoke; loss: background loss per packet;
  // ev: chance per hour of a congestion event (latency climbs, packets drop, ◆).
  const TARGETS = [
    { id: 1, name: 'Tokyo IX', type: 'ping', host: 'ix-tky.example.net', pace: 'fast', base: 17, jit: 1.6, eve: 1.4, loss: 0.0006, ev: 0.14,
      shift: { at: -3 * DAY - 5 * HOUR, len: 7 * HOUR, by: 9 }, // a reroute three days ago: +9 ms for seven hours
      incident: { start: LOAD - 75 * 60, len: 12 * 60, depth: 0.8 } }, // so the first chart a visitor sees has a burst ◆
    { id: 2, name: 'Cloudflare DNS', type: 'ping', host: '1.1.1.1', pace: 'fast', base: 4.2, jit: 0.35, eve: 0.25, loss: 0.0002, ev: 0.02 },
    { id: 3, name: 'Google DNS', type: 'ping', host: '8.8.8.8', pace: 'normal', base: 8.6, jit: 0.7, eve: 0.35, loss: 0.0003, ev: 0.03 },
    { id: 4, name: 'Home gateway', type: 'ping', host: '192.168.1.1', pace: 'fast', base: 0.9, jit: 0.25, eve: 0.1, loss: 0, ev: 0.01 },
    { id: 5, name: 'AWS us-west-2', type: 'tcp', host: 'ec2.us-west-2.amazonaws.com', port: 443, pace: 'normal', base: 104, jit: 3.5, eve: 0.5, loss: 0.001, ev: 0.05 },
    { id: 6, name: 'Frankfurt edge', type: 'tcp', host: 'fra.edge.example.com', port: 443, pace: 'normal', base: 231, jit: 9, eve: 0.9, loss: 0.002, ev: 0.08 },
    { id: 7, name: 'Shop website', type: 'http', host: 'shop.example.com', port: 443, pace: 'normal', base: 82, jit: 14, eve: 0.7, loss: 0.0008, ev: 0.04,
      options: { scheme: 'https', method: 'GET', path: '/health', expect_status: 200 } },
    { id: 8, name: 'Branch VPN', type: 'ping', host: '10.8.0.1', pace: 'fast', base: 28, jit: 2.2, eve: 1.1, loss: 0.0012, ev: 0.07,
      down: { from: LOAD - 22 * 60 } }, // went dark 22 minutes before the visit: red LED, red bars at the right edge
    { id: 10, name: 'DNS lookup', type: 'dns', host: '1.1.1.1', port: 53, pace: 'normal', base: 6.5, jit: 0.8, eve: 0.2, loss: 0.0004, ev: 0.02,
      options: { query: 'example.com', record: 'A', require_answer: true } },
    { id: 9, name: 'NAS', type: 'tcp', host: 'nas.lan', port: 445, pace: 'slow', base: 1.4, jit: 0.3, eve: 0.1, loss: 0, ev: 0,
      dnsFail: { from: LOAD - 40 * 60, error: 'lookup nas.lan: no such host' } }, // could not be measured: amber LED, not loss
  ];
  const PACE = { fast: [15, 30], normal: [60, 20], slow: [300, 20] }; // interval s, packets per round
  const GROUPS = { 1: 'Upstream', 2: 'DNS', 3: 'DNS', 4: 'LAN', 5: 'Cloud', 6: 'Cloud', 7: 'Services', 8: 'Branches', 9: 'LAN', 10: 'DNS' };
  for (const t of TARGETS) {
    t.seed = strHash(t.name);
    t.group = GROUPS[t.id];
    t.uid = 'demo' + t.seed.toString(16);
    [t.interval, t.packets] = PACE[t.pace];
    t.addr = t.port ? `${t.host}:${t.port}` : t.host;
  }
  const byName = n => TARGETS.find(t => t.name === n);

  // ---- the model -----------------------------------------------------------
  // Evening load, 0..1: rises from 18:00, peaks around 21:30, gone by 01:00;
  // a smaller lunchtime bump; weekends a little busier in the afternoon.
  function load(t) {
    const local = t + TZ, h = ((local % DAY) + DAY) % DAY / HOUR;
    const dow = Math.floor(local / DAY + 4) % 7; // 0 = Sunday
    const bell = (c, w) => Math.exp(-((h - c) ** 2) / (2 * w * w));
    let l = bell(21.5, 1.8) + 0.25 * bell(12.5, 1);
    if (dow === 0 || dow === 6) l += 0.3 * bell(15, 2.5);
    return Math.min(1, l);
  }
  // A congestion event in hour H, if any: { start, len, depth } (seconds, 0..1).
  function eventIn(tg, H) {
    const r = rng(mix(tg.seed, H * 7 + 1));
    const p = tg.ev * (0.4 + 1.6 * load(H * HOUR + HOUR / 2));
    if (r() >= p) return null;
    return { start: H * HOUR + Math.floor(r() * 50) * 60, len: (4 + Math.floor(r() * 18)) * 60, depth: 0.3 + 0.7 * r() };
  }
  function eventAt(tg, t) {
    const H = Math.floor(t / HOUR);
    for (const h of [H, H - 1, null]) {
      const e = h === null ? tg.incident : eventIn(tg, h);
      if (e && t >= e.start && t < e.start + e.len) {
        const x = (t - e.start) / e.len; // 0..1 through the event: a hump
        return e.depth * Math.sin(Math.PI * x);
      }
    }
    return 0;
  }
  // One round at time t (aligned to the target's interval).
  function round(tg, t) {
    const k = Math.floor(t / tg.interval);
    const r = rng(mix(tg.seed, k));
    if (tg.dnsFail && t >= tg.dnsFail.from) return { t, s: 0, r: 0, ms: [], e: tg.dnsFail.error };
    const s = tg.packets;
    if (tg.down && t >= tg.down.from) return { t, s, r: 0, ms: [], b: t < tg.down.from + 2 * tg.interval, z: 9.6 };
    const l = load(t), ev = eventAt(tg, t);
    let base = tg.base * (1 + 0.06 * l) + (tg.base * 0.9 + 6) * ev;
    if (tg.shift && t - LOAD >= tg.shift.at && t - LOAD < tg.shift.at + tg.shift.len) base += tg.shift.by;
    base *= 1 + 0.015 * Math.sin(t / 5400 + tg.seed); // slow wander
    const spread = tg.jit * (1 + tg.eve * l + 3 * ev);
    const pLoss = tg.loss * (1 + 3 * l) + 0.55 * ev ** 1.5;
    const ms = [];
    for (let i = 0; i < s; i++) {
      if (r() < pLoss) continue;
      let v = base + Math.abs(gauss(r)) * spread * 0.8 + gauss(r) * spread * 0.25;
      if (r() < 0.015 + 0.05 * ev) v += spread * (2 + 6 * r()); // the odd straggler
      ms.push(r2(Math.max(tg.base * 0.9, v)));
    }
    const lost = s - ms.length, lp = lost / s;
    const out = { t, s, r: ms.length, ms };
    if (lp >= 0.15) { out.b = true; out.z = r2(3.5 + 12 * lp + r()); }
    else if (lost) out.z = r2(0.6 + 4 * lp);
    return out;
  }
  function rawRounds(tg, from, to) {
    const out = [];
    for (let t = Math.ceil(from / tg.interval) * tg.interval; t <= to; t += tg.interval) out.push(round(tg, t));
    return out;
  }
  const quant = (srt, p) => srt[Math.min(srt.length - 1, Math.floor(srt.length * p))];
  // An hourly bucket, rolled up from a sample of the hour's rounds (every 5 min).
  function bucket(tg, H) {
    const t0 = H * HOUR, all = [];
    let sent = 0, recv = 0, bursts = 0, n = 0, measured = 0, maxLoss = 0, jit = 0, jn = 0;
    for (let t = t0; t < t0 + HOUR; t += 300) {
      const rd = round(tg, Math.floor(t / tg.interval) * tg.interval);
      n++;
      if (!rd.s) continue;
      measured++; sent += rd.s; recv += rd.r; if (rd.b) bursts++;
      maxLoss = Math.max(maxLoss, (rd.s - rd.r) / rd.s * 100);
      for (let i = 1; i < rd.ms.length; i++) { jit += Math.abs(rd.ms[i] - rd.ms[i - 1]); jn++; }
      all.push(...rd.ms);
    }
    const b = { t: t0, loss: sent ? r2((sent - recv) / sent * 100) : 0, n: Math.round(n * 300 / tg.interval) };
    if (bursts) b.bursts = Math.round(bursts * 300 / tg.interval);
    b.max_loss = r2(maxLoss);
    if (all.length) {
      all.sort((a, b) => a - b);
      b.q = [all[0], quant(all, .5), quant(all, .9), quant(all, .99), all[all.length - 1]].map(r2);
      b.fog = [.1, .25, .5, .75, .9].map(p => r2(quant(all, p)));
      b.p95 = r2(quant(all, .95));
      if (jn) b.jitter = r2(jit / jn);
    }
    return measured ? b : null;
  }
  function series(tg, from, to) {
    const floor = Math.floor(Date.now() / 1000) - RETENTION_DAYS * DAY;
    from = Math.max(from, floor);
    if (to <= from) return { tier: 'raw' };
    if (to - from <= DAY) return { tier: 'raw', rounds: rawRounds(tg, from, to) };
    const buckets = [];
    for (let H = Math.floor(from / HOUR); H * HOUR <= to; H++) { const b = bucket(tg, H); if (b) buckets.push(b); }
    return { tier: 'hourly', buckets };
  }
  function stats(rounds) {
    const pool = []; let sent = 0, recv = 0, n = 0, bursts = 0, errs = 0;
    for (const r of rounds) {
      if (!r.s) { errs++; continue; }
      n++; sent += r.s; recv += r.r; if (r.b) bursts++; pool.push(...r.ms);
    }
    pool.sort((a, b) => a - b);
    const q = p => pool.length ? r2(quant(pool, p)) : 0;
    return { rounds: n, p50: q(.5), p90: q(.9), p99: q(.99), loss_pct: sent ? r2((sent - recv) / sent * 100) : 0, bursts, probe_errors: errs };
  }
  let targetsCache = null;
  function targetList() {
    const now = Math.floor(Date.now() / 1000), minute = Math.floor(now / 60);
    if (targetsCache && targetsCache.minute === minute) return targetsCache.items;
    const items = TARGETS.map(tg => {
      const h1 = rawRounds(tg, now - HOUR, now);
      const last = h1[h1.length - 1] || {};
      const item = { id: tg.id, uid: tg.uid, name: tg.name, group: tg.group, type: tg.type, host: tg.host, port: tg.port || 0, addr: tg.addr,
        interval_sec: tg.interval, interval_set: 0, pace: tg.pace, down: !!last.s && last.r === 0,
        last_1h: stats(h1), last_24h: stats(rawRounds(tg, now - DAY, now).filter((_, i) => i % 4 === 0)) };
      if (tg.options) item.options = tg.options;
      if (last.e) item.probe_error = last.e;
      return item;
    });
    targetsCache = { minute, items };
    return items;
  }
  // GET /api/summary: status from the last rounds (as status.go), numbers over the window.
  const RANK = { down: 0, loss: 1, jitter: 2, ok: 3, nodata: 4 };
  function statusOf(rec) {
    const m = rec.filter(r => r.s > 0);
    if (!m.length) return 'nodata';
    if (m[m.length - 1].r === 0) return 'down';
    if (m.length >= 3 && m.slice(-3).every(r => r.r < r.s)) return 'loss';
    if (m.length > 33) {
      const p95 = r => { const s = r.ms.slice().sort((a, b) => a - b); return s.length ? quant(s, .95) : null; };
      const hist = m.slice(0, -3).map(p95).filter(v => v != null).sort((a, b) => a - b);
      const now = m.slice(-3).map(p95).filter(v => v != null).sort((a, b) => a - b);
      if (hist.length >= 30 && now.length) {
        const med = quant(hist, .5), cur = quant(now, .5);
        const mad = quant(hist.map(v => Math.abs(v - med)).sort((a, b) => a - b), .5);
        if (cur - med >= 1 && mad > 0 && 0.6745 * (cur - med) / mad >= 3.5) return 'jitter';
      }
    }
    return 'ok';
  }
  function summary(winSec) {
    const now = Math.floor(Date.now() / 1000), counts = {};
    const items = TARGETS.map(tg => {
      const recent = rawRounds(tg, now - 4 * HOUR, now);
      const win = winSec <= 4 * HOUR ? recent.filter(r => r.t > now - winSec) : rawRounds(tg, now - winSec, now).filter((_, i) => i % 4 === 0);
      const st = stats(win), pool = [];
      let jit = 0, jn = 0;
      for (const r of win) { pool.push(...r.ms); for (let i = 1; i < r.ms.length; i++) { jit += Math.abs(r.ms[i] - r.ms[i - 1]); jn++; } }
      pool.sort((a, b) => a - b);
      const status = statusOf(recent.slice(-60));
      counts[status] = (counts[status] || 0) + 1;
      const last = recent[recent.length - 1] || {};
      const it = { id: tg.id, uid: tg.uid, name: tg.name, group: tg.group, type: tg.type, addr: tg.addr, status,
        p50: st.rounds && pool.length ? st.p50 : null, p95: pool.length ? r2(quant(pool, .95)) : null,
        jitter: jn ? r2(jit / jn) : null, loss_pct: st.rounds ? st.loss_pct : null, bursts: st.bursts, rounds: st.rounds, hours: [] };
      if (last.e) it.probe_error = last.e;
      return it;
    });
    items.sort((a, b) => RANK[a.status] - RANK[b.status] || a.name.localeCompare(b.name));
    return { window: winSec, counts, targets: items };
  }

  // ---- the server's other answers -------------------------------------------
  const PROBE_TYPES = [
    { type: 'ping', label: 'PING', uses_port: false, options: [] },
    { type: 'tcp', label: 'TCP', uses_port: true, options: [] },
    { type: 'http', label: 'HTTP', uses_port: true, options: [
      { key: 'scheme', label: 'Scheme', kind: 'choice', choices: ['https', 'http'], default: 'https', help: 'https verifies the certificate; there is deliberately no option to switch that off' },
      { key: 'method', label: 'Method', kind: 'choice', choices: ['GET', 'HEAD'], default: 'GET' },
      { key: 'path', label: 'Path', kind: 'string', default: '/', max_len: 200, help: 'Starts with /, for example /health. A query string is allowed: /ping?src=fogping' },
      { key: 'host_header', label: 'Host header', kind: 'string', max_len: 253, help: 'Ask for a different site on the same address (virtual hosting). Empty = the target\'s host.' },
      { key: 'expect_status', label: 'Expected status', kind: 'int', max: 599, help: '0 = any status below 400 counts as up. Otherwise only exactly this status does.' },
      { key: 'follow_redirects', label: 'Follow redirects', kind: 'bool', help: 'Off: a 301 is the answer. On: follow up to 5 redirects and time the whole chain.' },
    ] },
    { type: 'dns', label: 'DNS', uses_port: true, plugin: true, icon: 'globe', default_port: 53, options: [
      { key: 'query', label: 'Name to look up', kind: 'string', required: true, max_len: 253, placeholder: 'example.com' },
      { key: 'record', label: 'Record type', kind: 'choice', choices: ['A', 'AAAA', 'MX', 'NS', 'TXT', 'CNAME', 'SOA'], default: 'A' },
      { key: 'require_answer', label: 'Require an answer', kind: 'bool', default: true },
    ] },
    { type: 'ldap', label: 'LDAP', uses_port: true, plugin: true, icon: 'directory', default_port: 389, options: [
      { key: 'security', label: 'Security', kind: 'choice', choices: ['none', 'starttls', 'ldaps'], default: 'none' },
      { key: 'stage', label: 'Measure until', kind: 'choice', choices: ['connect', 'bind', 'rootdse'], default: 'rootdse' },
    ] },
    { type: 'smtp', label: 'SMTP', uses_port: true, plugin: true, icon: 'mail', default_port: 25, options: [
      { key: 'security', label: 'Security', kind: 'choice', choices: ['none', 'starttls', 'tls'], default: 'none' },
      { key: 'stage', label: 'Measure until', kind: 'choice', choices: ['banner', 'ehlo'], default: 'ehlo' },
    ] },
    { type: 'ssh', label: 'SSH', uses_port: true, plugin: true, icon: 'terminal', default_port: 22, options: [
      { key: 'expect_banner', label: 'Banner starts with', kind: 'string', default: 'SSH-2.0-', placeholder: 'SSH-2.0-' },
    ] },
    { type: 'traceroute', label: 'TRACE', uses_port: false, plugin: true, icon: 'route', default_port: 0, options: [
      { key: 'hop', label: 'Hop', kind: 'int', default: 0, min: 0, max: 64, placeholder: '0' },
      { key: 'udp_port', label: 'UDP port', kind: 'int', default: 33434, min: 1, max: 65535, placeholder: '33434' },
    ] },
  ];
  // The package ships all five in probes/ and loads them by default.
  const PLUGINS = { enabled: true, dir: '/opt/fogping/probes',
    loaded: ['dns', 'ldap', 'smtp', 'ssh', 'traceroute'],
    installed: ['dns', 'ldap', 'smtp', 'ssh', 'traceroute'], rejected: [],
    official: [
      { type: 'dns', label: 'DNS', icon: 'globe', language: 'Python', default_port: 53, runtime: { interpreter: 'python3', min: '3.6', recommended: '3.15' } },
      { type: 'ldap', label: 'LDAP', icon: 'directory', language: 'Go', default_port: 389 },
      { type: 'smtp', label: 'SMTP', icon: 'mail', language: 'Ruby', default_port: 25, runtime: { interpreter: 'ruby', min: '2.5', recommended: '4.0' } },
      { type: 'ssh', label: 'SSH', icon: 'terminal', language: 'Bash', default_port: 22, runtime: { interpreter: 'bash', min: '5.0', recommended: '5.3', note: 'GNU coreutils (timeout, sed, head)' } },
      { type: 'traceroute', label: 'TRACE', icon: 'route', language: 'Rust', default_port: 0 },
    ] };
  const lang = (navigator.language || 'en').toLowerCase();
  const L = lang.startsWith('zh') ? 'zh' : lang.startsWith('ja') ? 'ja' : 'en';
  const TXT = {
    en: { saved: 'This is the demo: changes are not saved. Download fogping to use it for real.',
      ribbon: 'This is the fogping demo (read-only, simulated data).', dl: 'Download', gh: 'GitHub' },
    zh: { saved: '这是演示站，修改不会保存。下载 fogping 后即可使用全部功能。',
      ribbon: '这是 fogping 的在线演示（只读，数据为模拟）。', dl: '下载安装', gh: 'GitHub' },
    ja: { saved: 'これはデモです。変更は保存されません。fogping をダウンロードするとすべての機能が使えます。',
      ribbon: 'fogping のオンラインデモです（読み取り専用・シミュレーションデータ）。', dl: 'ダウンロード', gh: 'GitHub' },
  }[L];
  const exportFile = () => ({
    format: 'netping-targets', version: 1, name: 'fogping demo', description: 'The targets of the fogping online demo',
    targets: TARGETS.map(t => { const o = { name: t.name, type: t.type, host: t.host, pace: t.pace }; if (t.port) o.port = t.port; if (t.options) o.options = t.options; return o; }),
  });

  const json = (status, body) => new Response(JSON.stringify(body), { status, headers: { 'Content-Type': 'application/json; charset=utf-8', 'API-Version': '1' } });
  const realFetch = window.fetch.bind(window);
  window.fetch = async (input, init) => {
    const raw = typeof input === 'string' ? input : input.url;
    const url = new URL(raw, location.href);
    const i = url.pathname.indexOf('/api/');
    if (i < 0) return realFetch(input, init);
    const path = url.pathname.slice(i + 4), q = url.searchParams;
    const method = ((init && init.method) || (input && input.method) || 'GET').toUpperCase();
    if (init && init.signal && init.signal.aborted) throw new DOMException('Aborted', 'AbortError');
    if (method !== 'GET') return json(403, { error: TXT.saved, code: 'forbidden' });
    switch (path) {
      case '/version': return json(200, { version: '', retention_days: RETENTION_DAYS, hot_days: HOT_DAYS, editable: true });
      case '/probe-types': return json(200, PROBE_TYPES);
      case '/plugins': return json(200, PLUGINS);
      case '/targets': return json(200, targetList());
      case '/summary': {
        const m = /^(\d+)([mh])$/.exec(q.get('window') || '');
        const sec = m ? +m[1] * (m[2] === 'h' ? HOUR : 60) : 4 * HOUR;
        return json(200, summary(Math.min(DAY, Math.max(60, sec))));
      }
      case '/targets/export': return json(200, exportFile());
      case '/series': {
        const tg = byName(q.get('target'));
        if (!tg) return json(404, { error: 'no such target', code: 'not_found' });
        const now = Math.floor(Date.now() / 1000);
        let from, to;
        if (q.has('from')) { from = +q.get('from'); to = +q.get('to') || now; }
        else { to = now; from = now - (+q.get('minutes') || 240) * 60; }
        await new Promise(r => setTimeout(r, 0)); // let an abort from a newer click land first
        if (init && init.signal && init.signal.aborted) throw new DOMException('Aborted', 'AbortError');
        return json(200, series(tg, from, Math.min(to, now)));
      }
    }
    return json(404, { error: 'not in the demo', code: 'not_found' });
  };

  addEventListener('DOMContentLoaded', () => {
    const b = document.createElement('div');
    b.className = 'demo-ribbon';
    b.append(TXT.ribbon + ' ');
    const a = (href, text) => { const x = document.createElement('a'); x.href = href; x.textContent = text; x.target = '_blank'; x.rel = 'noopener'; return x; };
    b.append(a('https://github.com/githubflyideas/fogping/releases/latest', TXT.dl), ' · ', a('https://github.com/githubflyideas/fogping', TXT.gh));
    document.body.prepend(b);
    const ver = document.getElementById('ver'); if (ver) ver.textContent = 'demo';
    // The export links are plain downloads, which fetch() never sees: hand out the file here.
    document.querySelectorAll('a[href$="/api/targets/export"]').forEach(el => el.addEventListener('click', e => {
      e.preventDefault();
      const blob = new Blob([JSON.stringify(exportFile(), null, 2)], { type: 'application/json' });
      const x = document.createElement('a'); x.href = URL.createObjectURL(blob); x.download = 'fogping-targets.json'; x.click();
      setTimeout(() => URL.revokeObjectURL(x.href), 1000);
    }));
  });
})();
