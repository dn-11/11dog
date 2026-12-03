import assert from 'node:assert/strict';
import { after, before, describe, test } from 'node:test';
import { EdgeBrowser, sleep, withPage } from './ui_cdp.mjs';

const BASE_URL = process.env.DOG_E2E_BASE_URL;
const ADMIN_TOKEN = process.env.DOG_E2E_ADMIN_TOKEN || 'e2e-admin-secret';
const T406_URL = process.env.DOG_E2E_T406_URL;
const CTRL_URL = process.env.DOG_E2E_CTRL_URL;
const TCP_OPEN_PORT = Number(process.env.DOG_E2E_TCP_OPEN_PORT || '80');
const TCP_CLOSED_PORT = Number(process.env.DOG_E2E_TCP_CLOSED_PORT || '1');
const HTTP_BASE_URL = process.env.DOG_E2E_HTTP_URL;
const TLS_SELF_URL = process.env.DOG_E2E_TLS_SELF_URL;
const TLS_EXPIRED_URL = process.env.DOG_E2E_TLS_EXPIRED_URL;
const TLS_WRONGSAN_URL = process.env.DOG_E2E_TLS_WRONGSAN_URL;

assert.ok(BASE_URL, 'DOG_E2E_BASE_URL must be set');

function normText(s) {
  return (s || '').replace(/\s+/g, ' ').trim();
}

function assertNoPageErrors(page, label) {
  assert.deepEqual(page.consoleErrors, [], `${label}: unexpected console errors: ${page.consoleErrors.join(' | ')}`);
  assert.deepEqual(page.pageErrors, [], `${label}: unexpected page errors: ${page.pageErrors.join(' | ')}`);
}

async function waitForNodesReady(page, minCount = 1) {
  await page.waitForFunction(
    `(() => {
      const btn = Array.from(document.querySelectorAll('.node-filter-bar .link-btn.primary'))[0];
      if (!btn) return false;
      const m = (btn.textContent || '').match(/\\(\\d+\\/(\\d+)\\)/);
      return m && Number(m[1]) >= ${minCount};
    })()`,
    10000,
    `nodes >= ${minCount}`
  );
}

let browser;

before(async () => {
  browser = new EdgeBrowser();
  await browser.launch();
});

after(async () => {
  await browser?.close();
});

// =============================================================================
// TIER 3 — Cross-Feature Pairwise Combinations (10 UI & Full-Stack Tests)
// =============================================================================

describe('Tier 3 — Cross-Feature Pairwise Combinations (UI & Full-Stack)', () => {
  test('T3-01: F1+F2+F3+F4 combined API & DOM invariant on /', async () => {
    const [metaRes, nodesRes, readyRes] = await Promise.all([
      fetch(`${BASE_URL}/api/v1/meta`),
      fetch(`${BASE_URL}/api/v1/nodes`),
      fetch(`${BASE_URL}/readyz`),
    ]);
    const meta = await metaRes.json();
    const nodes = await nodesRes.json();
    const ready = await readyRes.json();

    assert.equal('online_nodes' in meta, false);
    assert.equal(meta.continuous_interval_sec, 1);
    assert.equal('total' in nodes, false);
    assert.equal('online_nodes' in nodes, false);
    assert.equal(nodes.nodes.length, 2);
    assert.deepEqual(ready, { status: 'ready' });

    await withPage(browser, async (page) => {
      await page.goto(`${BASE_URL}/`);
      await waitForNodesReady(page, 2);
      assert.equal(normText(await page.textContent('.top-nav .brand')), '11DOG');
      assert.equal(await page.queryCount('.top-nav .nav-pill'), 0);
      assert.equal((await page.innerText('.top-nav')).includes('在线监测点'), false);
      assert.equal(await page.getAttribute('input.target-input', 'placeholder'), '172.16.0.1');
      assertNoPageErrors(page, 'T3-01');
    });
  });

  test('T3-02: F4+F8 across all 5 views (placeholders & absent legacy controls)', async () => {
    await withPage(browser, async (page) => {
      const specs = [
        ['/', '172.16.0.1', ['高级参数', '频率', '最大跳数']],
        ['/tcping', '172.16.0.1', ['高级参数', '频率', '最大跳数']],
        ['/http', 'https://service.dn11', ['高级参数', '频率', '持续测速', '跟随重定向', '忽略自签']],
        ['/traceroute', '172.16.20.1', ['高级参数', '频率', '最大跳数']],
        ['/dns', 'example.dn11', ['高级参数', '频率', '持续', '最大跳数']],
      ];
      for (const [route, ph, forbidden] of specs) {
        await page.goto(`${BASE_URL}${route}`);
        await page.waitForSelector('input.target-input');
        assert.equal(await page.getAttribute('input.target-input', 'placeholder'), ph);
        const text = normText(await page.innerText('.container'));
        for (const f of forbidden) {
          assert.equal(text.includes(f), false, `found "${f}" on ${route}`);
        }
      }
      assertNoPageErrors(page, 'T3-02');
    });
  });

  test('T3-03: F5+F6 continuous Ping lifecycle + 1s cadence + pause/resume + JSON export', { timeout: 25000 }, async () => {
    await withPage(browser, async (page) => {
      await page.goto(`${BASE_URL}/`);
      await waitForNodesReady(page, 2);
      assert.equal(await page.queryCount('.probe-form-row select'), 0);

      page.clearCapturedRequests();
      await page.fill('input.target-input', '127.0.0.1');
      await page.clickByText('.probe-form-row button', '持续测试');
      await page.waitForFunction(`Number((document.body.innerText.match(/第\\s*(\\d+)\\s*轮/) || [0,0])[1]) >= 3`, 9000);

      await page.clickByText('.cont-controls button', '暂停');
      await page.waitForFunction(`document.body.innerText.includes('已暂停持续测试')`);
      await sleep(1500);
      await page.clickByText('.cont-controls button', '继续');
      await page.waitForFunction(`document.body.innerText.includes('实时持续测试中')`);
      await sleep(1500);

      const dl = await page.waitForDownload(() => page.clickByText('.cont-controls button', '导出 JSON'));
      const exported = JSON.parse(dl.content);
      assert.ok(exported.round >= 3, `expected >=3 rounds in exported JSON, got ${exported.round}`);
      assert.equal(exported.interval_sec, 1, `expected interval_sec=1, got ${exported.interval_sec}`);

      await page.clickByText('.probe-form-row button', '停止测试');
      await page.waitForFunction(`document.body.innerText.includes('持续测试已停止')`);

      const badges = await page.evaluate(`Array.from(document.querySelectorAll('.cont-title-group .badge')).map(b => b.textContent.trim())`);
      for (const b of badges) assert.equal(b.includes('间隔'), false);

      const taskReqs = page.capturedRequests.filter((r) => r.method === 'POST' && r.url.endsWith('/api/v1/tasks'));
      assert.ok(taskReqs.length >= 3);
      for (const r of taskReqs) {
        assert.equal(JSON.parse(r.postData).mode, 'continuous');
      }
      assertNoPageErrors(page, 'T3-03');
    });
  });

  test('T3-04: F6+F9 mode transition continuous Ping -> single TCPing (1/1)', async () => {
    await withPage(browser, async (page) => {
      await page.goto(`${BASE_URL}/`);
      await waitForNodesReady(page, 2);
      await page.fill('input.target-input', '127.0.0.1');
      await page.clickByText('.probe-form-row button', '持续测试');
      await page.waitForFunction(`Number((document.body.innerText.match(/第\\s*(\\d+)\\s*轮/) || [0,0])[1]) >= 2`, 7000);

      await page.clickByText('.nav-tabs .nav-tab', 'TCPing');
      await page.waitForFunction(`window.location.pathname === '/tcping'`);
      page.clearCapturedRequests();
      await waitForNodesReady(page, 2);
      await page.fill('input.target-input', '127.0.0.1');
      await page.fill('.probe-form-row input[type="number"]', String(TCP_OPEN_PORT));
      await page.click('button[type="submit"]');
      await page.waitForFunction(`(document.querySelector('.data-table')?.innerText || '').includes('(1/1)')`, 10000);

      const pingPosts = page.capturedRequests.filter((r) => {
        if (r.method !== 'POST' || !r.url.endsWith('/api/v1/tasks')) return false;
        try {
          return JSON.parse(r.postData).type === 'ping';
        } catch {
          return false;
        }
      });
      assert.equal(pingPosts.length, 0, 'continuous ping should stop on unmount');
      assertNoPageErrors(page, 'T3-04');
    });
  });

  test('T3-06: F7+F8+F10 HTTP GET/HEAD /r302 + self-signed TLS strict verification', async () => {
    await withPage(browser, async (page) => {
      await page.goto(`${BASE_URL}/http`);
      await waitForNodesReady(page, 2);
      page.clearCapturedRequests();

      // GET /r302
      await page.fill('input.target-input', `${HTTP_BASE_URL}/r302`);
      await page.click('button[type="submit"]');
      await page.waitForFunction(`(document.querySelector('.data-table')?.innerText || '').includes('302')`, 10000);
      await page.waitForFunction(`!document.querySelector('button[type="submit"]').disabled`, 5000);

      // HEAD /r302
      await page.selectOption('.probe-form-row select', 'HEAD');
      await page.click('button[type="submit"]');
      await page.waitForFunction(`document.querySelectorAll('.data-table tbody tr').length === 2`, 10000);
      await page.waitForFunction(`(document.querySelector('.data-table')?.innerText || '').includes('302')`, 10000);
      await page.waitForFunction(`!document.querySelector('button[type="submit"]').disabled`, 5000);

      // Self-signed TLS
      await page.selectOption('.probe-form-row select', 'GET');
      await page.fill('input.target-input', `${TLS_SELF_URL}/ok`);
      await page.click('button[type="submit"]');
      await page.waitForFunction(`(document.querySelector('.data-table')?.innerText || '').includes('失败')`, 10000);
      await page.waitForFunction(`!document.querySelector('button[type="submit"]').disabled`, 5000);
      const tableText = normText(await page.innerText('.data-table'));
      assert.equal(tableText.includes('可勾选忽略自签证书'), false);

      const taskReqs = page.capturedRequests.filter((r) => r.method === 'POST' && r.url.endsWith('/api/v1/tasks'));
      assert.equal(taskReqs.length, 3);
      for (const r of taskReqs) {
        const body = JSON.parse(r.postData);
        assert.equal('timeout_ms' in body, false);
        assert.deepEqual(Object.keys(body.params?.http || {}), ['method']);
      }
      assertNoPageErrors(page, 'T3-06');
    });
  });

  test('T3-09: F3+F5+NodeFiltering scopes task node_ids to 华东 only', async () => {
    const nodesRes = await fetch(`${BASE_URL}/api/v1/nodes`);
    const nodesJson = await nodesRes.json();
    assert.equal('total' in nodesJson, false);
    assert.equal(nodesJson.nodes.length, 2);
    const eastNode = nodesJson.nodes.find((n) => n.region === '华东');
    assert.ok(eastNode, 'expected 华东 node');

    await withPage(browser, async (page) => {
      await page.goto(`${BASE_URL}/`);
      await waitForNodesReady(page, 2);
      await page.clickByText('.node-filter-bar .chip', '华东');

      page.clearCapturedRequests();
      await page.fill('input.target-input', '127.0.0.1');
      await page.clickByText('.probe-form-row button', '持续测试');
      await page.waitForFunction(`Number((document.body.innerText.match(/第\\s*(\\d+)\\s*轮/) || [0,0])[1]) >= 1`, 6000);
      await page.clickByText('.probe-form-row button', '停止测试');

      const contReq = page.capturedRequests.find((r) => r.method === 'POST' && r.url.endsWith('/api/v1/tasks'));
      assert.ok(contReq);
      assert.deepEqual(JSON.parse(contReq.postData).node_ids, [eastNode.id]);

      await page.goto(`${BASE_URL}/tcping`);
      await waitForNodesReady(page, 2);
      await page.clickByText('.node-filter-bar .chip', '华东');
      page.clearCapturedRequests();
      await page.fill('input.target-input', '127.0.0.1');
      await page.fill('.probe-form-row input[type="number"]', String(TCP_OPEN_PORT));
      await page.click('button[type="submit"]');
      await page.waitForFunction(`(document.querySelector('.data-table')?.innerText || '').includes('1 / 1') || (document.body.innerText || '').includes('1 / 1')`, 10000);
      const tcpReq = page.capturedRequests.find((r) => r.method === 'POST' && r.url.endsWith('/api/v1/tasks'));
      assert.deepEqual(JSON.parse(tcpReq.postData).node_ids, [eastNode.id]);
      const rowsText = normText(await page.innerText('.data-table tbody'));
      assert.ok(rowsText.includes('华东'));
      assert.equal(rowsText.includes('华南'), false);
      assertNoPageErrors(page, 'T3-09');
    });
  });

  test('T3-10: F4+F8+F10 error modal & recovery flow on /http', async () => {
    await withPage(browser, async (page) => {
      await page.goto(`${BASE_URL}/http`);
      await waitForNodesReady(page, 2);
      assert.equal(await page.getAttribute('input.target-input', 'placeholder'), 'https://service.dn11');

      // 1. Empty submit disabled; submit via form or invalid scheme
      assert.equal(await page.isDisabled('button[type="submit"]'), true);
      await page.fill('input.target-input', 'service.dn11');
      await page.click('button[type="submit"]');
      await page.waitForSelector('.err-modal-card');
      await page.click('.err-modal-footer button');
      await page.waitForFunction(`document.querySelector('.err-modal-card') === null`);

      // 2. Self-signed TLS failure (no checkbox hint)
      await page.fill('input.target-input', `${TLS_SELF_URL}/ok`);
      await page.click('button[type="submit"]');
      await page.waitForFunction(`(document.querySelector('.data-table')?.innerText || '').includes('失败')`, 10000);
      assert.equal((await page.innerText('.data-table')).includes('可勾选忽略自签证书'), false);

      // 3. Valid /r302 recovers and displays 302
      await page.fill('input.target-input', `${HTTP_BASE_URL}/r302`);
      await page.click('button[type="submit"]');
      await page.waitForFunction(`(document.querySelector('.data-table')?.innerText || '').includes('302')`, 10000);
      assertNoPageErrors(page, 'T3-10');
    });
  });

  test('T3-11: F5+F6 concurrent API continuous Ping + Browser single DNS without leakage', async () => {
    await withPage(browser, async (page) => {
      await page.goto(`${BASE_URL}/dns`);
      await waitForNodesReady(page, 2);

      // Client A runs 2 continuous Ping ticks via API concurrently
      const apiLoop = (async () => {
        for (let i = 0; i < 2; i++) {
          const r = await fetch(`${BASE_URL}/api/v1/tasks`, {
            method: 'POST',
            headers: { 'Content-Type': 'application/json' },
            body: JSON.stringify({ type: 'ping', target: '127.0.0.1', mode: 'continuous' }),
          });
          assert.equal(r.status, 201);
          await sleep(1000);
        }
      })();

      await page.fill('input.target-input', 'example.dn11');
      await page.click('button[type="submit"]');
      await page.waitForFunction(`document.body.innerText.includes('探测进度：')`, 10000);
      await page.waitForFunction(`(document.body.innerText || '').includes('2 / 2')`, 15000);
      await apiLoop;

      const bodyText = normText(await page.innerText('.container'));
      assert.ok(bodyText.includes('example.dn11'));
      assert.equal(bodyText.includes('127.0.0.1'), false, 'API continuous Ping target leaked into Browser DNS view');
      assertNoPageErrors(page, 'T3-11');
    });
  });

  test('T3-12: F1+F2+F3+/admin boundary isolation', async () => {
    const [metaRes, nodesRes] = await Promise.all([
      fetch(`${BASE_URL}/api/v1/meta`),
      fetch(`${BASE_URL}/api/v1/nodes`),
    ]);
    const meta = await metaRes.json();
    const nodes = await nodesRes.json();
    assert.equal('online_nodes' in meta, false);
    assert.equal('total' in nodes, false);

    // Authenticated /admin/overview remains functional
    const ovRes = await fetch(`${BASE_URL}/api/v1/admin/overview`, {
      headers: { 'X-Admin-Token': ADMIN_TOKEN },
    });
    assert.equal(ovRes.status, 200);
    const ov = await ovRes.json();
    assert.equal(ov.online_nodes, 2);

    await withPage(browser, async (page) => {
      await page.goto(`${BASE_URL}/`);
      await waitForNodesReady(page, 2);
      assert.equal(normText(await page.textContent('.top-nav .brand')), '11DOG');
      assert.equal(await page.queryCount('.top-nav .nav-pill'), 0);

      await page.goto(`${BASE_URL}/admin`);
      await page.fill('.login-input', ADMIN_TOKEN);
      await page.click('.login-form button[type="submit"]');
      await page.waitForFunction(`document.body.innerText.includes('运行概览')`, 8000);
      assert.equal(normText(await page.textContent('.top-nav .brand')), '11DOG');

      await page.clickByText('.nav-tabs .nav-tab', '返回测速前台');
      await page.waitForFunction(`window.location.pathname === '/'`);
      await waitForNodesReady(page, 2);
      assert.equal(await page.queryCount('.top-nav .nav-pill'), 0);
      assert.equal(/测速DN11|11DOGDN11/.test(await page.innerText('.top-nav')), false);
      assertNoPageErrors(page, 'T3-12');
    });
  });

  test('T3-13: F12+NodeFilter+F4+F8 /dns with 华东 node, TXT, and optional dns_server', async () => {
    const nodesRes = await fetch(`${BASE_URL}/api/v1/nodes`);
    const nodesJson = await nodesRes.json();
    assert.equal(nodesJson.nodes.length, 2);
    const eastNode = nodesJson.nodes.find((n) => n.region === '华东');
    assert.ok(eastNode, 'expected 华东 node');

    await withPage(browser, async (page) => {
      await page.goto(`${BASE_URL}/dns`);
      await waitForNodesReady(page, 2);
      assert.equal(await page.getAttribute('input.target-input', 'placeholder'), 'example.dn11');
      assert.equal((await page.innerText('.container')).includes('高级参数'), false);
      assert.equal(await page.queryCount('.advanced-row'), 0);

      await page.clickByText('.node-filter-bar .chip', '华东');
      await page.selectOption('.probe-form-row select', 'TXT');
      await page.fill('input.target-input', 'example.dn11');
      await page.fill('.probe-form-row input[type="text"]:not(.target-input)', '127.0.0.1');

      page.clearCapturedRequests();
      await page.click('button[type="submit"]');
      await page.waitForFunction(`(document.body.innerText || '').includes('1 / 1')`, 12000);
      await page.waitForFunction(`!document.querySelector('button[type="submit"]').disabled`, 5000);

      const firstReq = page.capturedRequests.find((r) => r.method === 'POST' && r.url.endsWith('/api/v1/tasks'));
      assert.ok(firstReq, 'missing first POST /api/v1/tasks');
      const firstBody = JSON.parse(firstReq.postData);
      assert.deepEqual(firstBody.node_ids, [eastNode.id]);
      assert.deepEqual(firstBody.params?.dns, { record_type: 'TXT', dns_server: '127.0.0.1' });

      const rowsText = normText(await page.innerText('.data-table tbody'));
      assert.ok(rowsText.includes('华东'));
      assert.equal(rowsText.includes('华南'), false);

      // Clear dns_server and re-submit -> dns_server omitted
      await page.fill('.probe-form-row input[type="text"]:not(.target-input)', '');
      page.clearCapturedRequests();
      await page.click('button[type="submit"]');
      const postDeadline = Date.now() + 5000;
      while (Date.now() < postDeadline) {
        if (page.capturedRequests.some((r) => r.method === 'POST' && r.url.endsWith('/api/v1/tasks'))) {
          break;
        }
        await sleep(30);
      }
      await page.waitForFunction(`!document.querySelector('button[type="submit"]').disabled && (document.body.innerText || '').includes('1 / 1')`, 15000);

      const secondReq = page.capturedRequests.find((r) => r.method === 'POST' && r.url.endsWith('/api/v1/tasks'));
      assert.ok(secondReq, 'missing second POST /api/v1/tasks');
      const secondBody = JSON.parse(secondReq.postData);
      assert.deepEqual(secondBody.node_ids, [eastNode.id]);
      assert.deepEqual(secondBody.params?.dns, { record_type: 'TXT' });
      assertNoPageErrors(page, 'T3-13');
    });
  });
});

// =============================================================================
// TIER 4 — Real-World Application Scenarios (6 End-to-End Scenarios)
// =============================================================================

describe('Tier 4 — Real-World Application Scenarios', () => {
  test('T4-01: First-Time Operator Landing & Health/Meta/Node Inspection', async () => {
    const [hz, rz, meta, nodes] = await Promise.all([
      fetch(`${BASE_URL}/healthz`).then((r) => r.json()),
      fetch(`${BASE_URL}/readyz`).then((r) => r.json()),
      fetch(`${BASE_URL}/api/v1/meta`).then((r) => r.json()),
      fetch(`${BASE_URL}/api/v1/nodes`).then((r) => r.json()),
    ]);
    assert.deepEqual(hz, { status: 'ok' });
    assert.deepEqual(rz, { status: 'ready' });
    assert.equal('online_nodes' in meta, false);
    assert.equal(meta.continuous_interval_sec, 1);
    assert.equal('total' in nodes, false);
    assert.equal(nodes.nodes.length, 2);

    await withPage(browser, async (page) => {
      await page.goto(`${BASE_URL}/`);
      await waitForNodesReady(page, 2);

      const checks = [
        ['Ping 测试', '172.16.0.1'],
        ['TCPing', '172.16.0.1'],
        ['HTTP 测速', 'https://service.dn11'],
        ['路由追踪', '172.16.20.1'],
        ['DNS 查询', 'example.dn11'],
      ];
      for (const [tab, ph] of checks) {
        await page.clickByText('.nav-tabs .nav-tab', tab);
        await sleep(60);
        assert.equal(normText(await page.textContent('.top-nav .brand')), '11DOG');
        assert.equal((await page.innerText('.top-nav')).includes('在线监测点'), false);
        assert.equal(await page.getAttribute('input.target-input', 'placeholder'), ph);
        const containerText = normText(await page.innerText('.container'));
        for (const absent of ['高级参数', '频率', '最大跳数']) {
          assert.equal(containerText.includes(absent), false);
        }
      }
      await page.clickByText('.node-filter-bar .link-btn.primary', '节点明细');
      await page.waitForSelector('.node-grid .node-check-item');
      assert.equal(await page.queryCount('.node-grid .node-check-item'), 2);
      assertNoPageErrors(page, 'T4-01');
    });
  });

  test('T4-02: Ping Diagnostic Workflow (Single -> Continuous 1s -> Pause/Resume -> Cancel & CSV Export)', { timeout: 25000 }, async () => {
    await withPage(browser, async (page) => {
      await page.goto(`${BASE_URL}/`);
      await waitForNodesReady(page, 2);

      // 1. Single Ping
      await page.fill('input.target-input', '127.0.0.1');
      await page.click('button[type="submit"]');
      await page.waitForFunction(`(document.body.innerText || '').includes('2 / 2')`, 10000);
      const pktDots = await page.queryCount('.data-table tbody tr:first-child .pkt-dot');
      if (pktDots > 0) {
        assert.equal(pktDots, 1);
      }

      // 2. Continuous Ping 1s
      await page.clickByText('.probe-form-row button', '持续测试');
      await page.waitForFunction(`Number((document.body.innerText.match(/第\\s*(\\d+)\\s*轮/) || [0,0])[1]) >= 3`, 9000);
      const badges = await page.evaluate(`Array.from(document.querySelectorAll('.cont-title-group .badge')).map(b => b.textContent.trim())`);
      for (const b of badges) assert.equal(b.includes('间隔'), false);

      // 3. Pause / Resume
      await page.clickByText('.cont-controls button', '暂停');
      await page.waitForFunction(`document.body.innerText.includes('已暂停持续测试')`);
      const pausedRound = await page.evaluate(`Number((document.body.innerText.match(/第\\s*(\\d+)\\s*轮/) || [0,0])[1])`);
      await sleep(1200);
      assert.equal(await page.evaluate(`Number((document.body.innerText.match(/第\\s*(\\d+)\\s*轮/) || [0,0])[1])`), pausedRound);

      await page.clickByText('.cont-controls button', '继续');
      await page.waitForFunction(`document.body.innerText.includes('实时持续测试中')`);
      await sleep(1500);

      // 4. Export CSV & Stop
      const csvDl = await page.waitForDownload(() => page.clickByText('.cont-controls button', '导出 CSV'));
      const csvLines = csvDl.content.trim().split(/\r?\n/);
      assert.ok(csvLines.length >= 2, `expected non-empty CSV rows, got ${csvLines.length}`);

      await page.clickByText('.probe-form-row button', '停止测试');
      await page.waitForFunction(`document.body.innerText.includes('持续测试已停止')`);
      assertNoPageErrors(page, 'T4-02');
    });
  });

  test('T4-03: TCPing Port Reachability & Refused-Port Troubleshooting', async () => {
    await withPage(browser, async (page) => {
      await page.goto(`${BASE_URL}/tcping`);
      await waitForNodesReady(page, 2);

      // 1. Open port
      await page.fill('input.target-input', '127.0.0.1');
      await page.fill('.probe-form-row input[type="number"]', String(TCP_OPEN_PORT));
      await page.click('button[type="submit"]');
      await page.waitForFunction(`(document.querySelector('.data-table')?.innerText || '').includes('open')`, 10000);
      const openText = normText(await page.innerText('.data-table tbody'));
      assert.ok(openText.includes(`:${TCP_OPEN_PORT} open`));
      assert.ok(openText.includes('0.0% (1/1)'));

      // 2. Closed port
      await page.fill('.probe-form-row input[type="number"]', String(TCP_CLOSED_PORT));
      await page.click('button[type="submit"]');
      await page.waitForFunction(`(document.querySelector('.data-table')?.innerText || '').includes('refused')`, 10000);
      const closedText = normText(await page.innerText('.data-table tbody'));
      assert.ok(closedText.includes(`:${TCP_CLOSED_PORT} refused`));
      assert.ok(closedText.includes('100.0% (0/1)'));

      // 3. Continuous on open port >=2 ticks
      await page.fill('.probe-form-row input[type="number"]', String(TCP_OPEN_PORT));
      await page.clickByText('.probe-form-row button', '持续测试');
      await page.waitForFunction(`Number((document.body.innerText.match(/第\\s*(\\d+)\\s*轮/) || [0,0])[1]) >= 2`, 8000);
      await page.clickByText('.probe-form-row button', '停止测试');
      await page.waitForFunction(`document.body.innerText.includes('持续测试已停止')`);
      assertNoPageErrors(page, 'T4-03');
    });
  });

  test('T4-04: HTTP Endpoint Hardening Audit (GET/HEAD, 302 Non-Follow, Strict TLS, No Continuous)', async () => {
    const hitsBefore = CTRL_URL ? await fetch(`${CTRL_URL}/http-hits`).then((r) => r.json()) : null;

    await withPage(browser, async (page) => {
      await page.goto(`${BASE_URL}/http`);
      await waitForNodesReady(page, 2);
      const uiText = normText(await page.innerText('.container'));
      assert.equal(uiText.includes('持续测速'), false);

      // GET /r302
      await page.fill('input.target-input', `${HTTP_BASE_URL}/r302`);
      await page.click('button[type="submit"]');
      await page.waitForFunction(`(document.querySelector('.data-table')?.innerText || '').includes('302')`, 10000);
      await page.waitForFunction(`!document.querySelector('button[type="submit"]').disabled`, 5000);

      // HEAD /r301
      await page.selectOption('.probe-form-row select', 'HEAD');
      await page.fill('input.target-input', `${HTTP_BASE_URL}/r301`);
      await page.click('button[type="submit"]');
      await page.waitForFunction(`(document.querySelector('.data-table')?.innerText || '').includes('301')`, 10000);
      await page.waitForFunction(`!document.querySelector('button[type="submit"]').disabled`, 5000);

      // 3 bad TLS servers
      await page.selectOption('.probe-form-row select', 'GET');
      for (const badTLS of [TLS_SELF_URL, TLS_EXPIRED_URL, TLS_WRONGSAN_URL]) {
        await page.fill('input.target-input', `${badTLS}/ok`);
        await page.click('button[type="submit"]');
        await page.waitForFunction(`(document.querySelector('.data-table')?.innerText || '').includes('失败')`, 10000);
        await page.waitForFunction(`!document.querySelector('button[type="submit"]').disabled`, 5000);
        const tbl = normText(await page.innerText('.data-table'));
        assert.equal(tbl.includes('可勾选忽略自签证书'), false);
        assert.equal(await page.queryCount('.data-table .badge-green'), 0);
      }
      assertNoPageErrors(page, 'T4-04');
    });

    if (CTRL_URL && hitsBefore) {
      const hitsAfter = await fetch(`${CTRL_URL}/http-hits`).then((r) => r.json());
      assert.equal(hitsAfter.dest - hitsBefore.dest, 0, '/dest must remain unvisited');
    }

    // Backend API rejects HTTP continuous and legacy insecure_skip_verify
    const rCont = await fetch(`${BASE_URL}/api/v1/tasks`, {
      method: 'POST',
      headers: { 'Content-Type': 'application/json' },
      body: JSON.stringify({ type: 'http', target: `${HTTP_BASE_URL}/ok`, mode: 'continuous' }),
    });
    assert.equal(rCont.status, 400);

    const rTls = await fetch(`${BASE_URL}/api/v1/tasks`, {
      method: 'POST',
      headers: { 'Content-Type': 'application/json' },
      body: JSON.stringify({ type: 'http', target: `${TLS_SELF_URL}/ok`, params: { http: { insecure_skip_verify: true } } }),
    });
    assert.equal(rTls.status, 400);
  });

  test('T4-05: Traceroute & Multi-Record DNS Operational Workflow', async () => {
    await withPage(browser, async (page) => {
      // 1. Traceroute
      await page.goto(`${BASE_URL}/traceroute`);
      await waitForNodesReady(page, 2);
      assert.equal(await page.getAttribute('input.target-input', 'placeholder'), '172.16.20.1');
      assert.equal((await page.innerText('.container')).includes('最大跳数'), false);

      await page.fill('input.target-input', '127.0.0.1');
      await page.click('button[type="submit"]');
      await page.waitForFunction(`(document.body.innerText || '').includes('2 / 2')`, 15000);
      assert.ok(await page.queryCount('.trace-list .card') >= 1);

      // 2. DNS: default A, invalid dns_server error recovery, explicit 127.0.0.1 TXT + JSON export
      await page.goto(`${BASE_URL}/dns`);
      await waitForNodesReady(page, 2);
      assert.equal(await page.getAttribute('input.target-input', 'placeholder'), 'example.dn11');

      // (a) Default DNS A query (dns_server empty)
      await page.fill('input.target-input', 'example.dn11');
      await page.fill('.probe-form-row input[type="text"]:not(.target-input)', '');
      await page.click('button[type="submit"]');
      await page.waitForFunction(`(document.body.innerText || '').includes('2 / 2')`, 15000);
      await page.waitForFunction(`!document.querySelector('button[type="submit"]').disabled`, 5000);

      // (b) Invalid dns_server ("dns.google") -> ErrorModal dismissal
      await page.fill('.probe-form-row input[type="text"]:not(.target-input)', 'dns.google');
      await page.click('button[type="submit"]');
      await page.waitForSelector('.err-modal-card', 5000);
      await page.click('.err-modal-footer button');
      await page.waitForFunction(`document.querySelector('.err-modal-card') === null`, 5000);

      // (c) Explicit valid IPv4 dns_server "127.0.0.1" + TXT -> 2 / 2 + JSON export
      await page.fill('.probe-form-row input[type="text"]:not(.target-input)', '127.0.0.1');
      await page.selectOption('.probe-form-row select', 'TXT');
      page.clearCapturedRequests();
      await page.click('button[type="submit"]');
      const txtDeadline = Date.now() + 5000;
      while (Date.now() < txtDeadline) {
        if (page.capturedRequests.some((r) => r.method === 'POST' && r.url.endsWith('/api/v1/tasks') && r.postData?.includes('"TXT"'))) {
          break;
        }
        await sleep(30);
      }
      await page.waitForFunction(`!document.querySelector('button[type="submit"]').disabled && (document.body.innerText || '').includes('2 / 2')`, 15000);

      const dl = await page.waitForDownload(() => page.clickByText('.export-actions button', '导出 JSON'));
      const snap = JSON.parse(dl.content);
      assert.equal(snap.type, 'dns');
      assert.equal(snap.target, 'example.dn11');
      assert.equal(snap.total_nodes, 2);
      assert.equal(snap.params?.dns?.record_type, 'TXT');
      assert.equal(snap.params?.dns?.dns_server, '127.0.0.1');
      assertNoPageErrors(page, 'T4-05');
    });
  });

  test('T4-06: Multi-Node Region Filtering + SSE Resiliency & Node Churn', { timeout: 65000 }, async () => {
    assert.ok(T406_URL && CTRL_URL, 'T406_URL and CTRL_URL required');
    await withPage(browser, async (page) => {
      await page.goto(`${T406_URL}/`);
      await waitForNodesReady(page, 2);

      // Filter to 华东 -> 1 / 1
      await page.clickByText('.node-filter-bar .chip', '华东');
      page.clearCapturedRequests();
      await page.fill('input.target-input', '127.0.0.1');
      await page.click('button[type="submit"]');
      await page.waitForFunction(`(document.body.innerText || '').includes('1 / 1')`, 10000);
      await page.waitForFunction(`!document.querySelector('button[type="submit"]').disabled`, 5000);
      const eastReq = page.capturedRequests.find((r) => r.method === 'POST' && r.url.endsWith('/api/v1/tasks'));
      assert.equal(JSON.parse(eastReq.postData).node_ids.length, 1);

      // Click 全选 -> 2 / 2
      await page.clickByText('.node-filter-bar .link-btn', '全选');
      await page.click('button[type="submit"]');
      await page.waitForFunction(`(document.body.innerText || '').includes('2 / 2')`, 10000);

      // Kill node-west and wait for NATS KV TTL (35s) + 10s useNodes poll refresh
      const killRes = await fetch(`${CTRL_URL}/kill-t406-west`, { method: 'POST' });
      assert.equal(killRes.ok, true);
      await page.waitForFunction(
        `(() => {
          const btn = Array.from(document.querySelectorAll('.node-filter-bar .link-btn.primary'))[0];
          return btn && /\\(\\d+\\/1\\)/.test(btn.textContent || '');
        })()`,
        55000,
        'node count drop to 1 after node-west killed'
      );

      assert.equal(normText(await page.textContent('.top-nav .brand')), '11DOG');
      assert.equal((await page.innerText('.top-nav')).includes('在线监测点'), false);
      assert.equal(await page.queryCount('.top-nav .nav-pill'), 0);
      assertNoPageErrors(page, 'T4-06');
    });
  });
});
