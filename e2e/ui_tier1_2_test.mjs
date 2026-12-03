import assert from 'node:assert/strict';
import { after, before, describe, test } from 'node:test';
import { EdgeBrowser, sleep, withPage } from './ui_cdp.mjs';

const BASE_URL = process.env.DOG_E2E_BASE_URL;
const CUSTOM_NET_URL = process.env.DOG_E2E_CUSTOM_NET_URL || BASE_URL;
const LEGACY_TITLE_URL = process.env.DOG_E2E_LEGACY_TITLE_URL || BASE_URL;
const ZERO_NODE_URL = process.env.DOG_E2E_ZERO_NODE_URL;
const CHURN_URL = process.env.DOG_E2E_CHURN_URL;
const LOW_RL_URL = process.env.DOG_E2E_LOW_RL_URL;
const POLICY_URL = process.env.DOG_E2E_POLICY_URL;
const CTRL_URL = process.env.DOG_E2E_CTRL_URL;
const TCP_OPEN_PORT = Number(process.env.DOG_E2E_TCP_OPEN_PORT || '80');
const HTTP_BASE_URL = process.env.DOG_E2E_HTTP_URL;
const TLS_SELF_URL = process.env.DOG_E2E_TLS_SELF_URL;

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
// TIER 1 — UI Feature Coverage (31 Tests)
// =============================================================================

describe('Tier 1 UI — F1: Top-Left Branding (11DOG)', () => {
  test('T1-F1-01: .top-nav .brand renders exact 11DOG on /', async () => {
    await withPage(browser, async (page) => {
      await page.goto(`${BASE_URL}/`);
      await waitForNodesReady(page, 1);
      const brand = normText(await page.textContent('.top-nav .brand'));
      assert.equal(brand, '11DOG');
      assertNoPageErrors(page, 'T1-F1-01');
    });
  });

  test('T1-F1-02: .brand-logo displays 11DOG with no secondary brand spans', async () => {
    await withPage(browser, async (page) => {
      await page.goto(`${BASE_URL}/`);
      const logo = normText(await page.textContent('.top-nav .brand-logo'));
      assert.equal(logo, '11DOG');
      const info = await page.evaluate(`(() => {
        const el = document.querySelector('.top-nav .brand');
        return {
          text: el ? el.textContent.replace(/\\s+/g, ' ').trim() : '',
          childCount: el ? el.children.length : 0,
          hasDn11Span: Boolean(el?.querySelector('.brand-dn11'))
        };
      })()`);
      assert.equal(info.text, '11DOG');
      assert.equal(info.hasDn11Span, false);
      assert.ok(info.childCount <= 1, `expected <=1 child inside .brand, got ${info.childCount}`);
      assertNoPageErrors(page, 'T1-F1-02');
    });
  });

  test('T1-F1-03: .brand displays 11DOG across all 5 public nav tabs', async () => {
    await withPage(browser, async (page) => {
      await page.goto(`${BASE_URL}/`);
      const tabs = ['Ping 测试', 'TCPing', 'HTTP 测速', '路由追踪', 'DNS 查询'];
      for (const tab of tabs) {
        await page.clickByText('.nav-tabs .nav-tab', tab);
        await sleep(80);
        const brand = normText(await page.textContent('.top-nav .brand'));
        assert.equal(brand, '11DOG', `brand mismatch on tab ${tab}`);
      }
      assertNoPageErrors(page, 'T1-F1-03');
    });
  });

  test('T1-F1-04: custom network_name=CORP-NET still renders 11DOG only', async () => {
    await withPage(browser, async (page) => {
      await page.goto(`${CUSTOM_NET_URL}/`);
      await page.waitForFunction(`document.querySelector('.top-nav .brand') !== null`);
      await sleep(300);
      const brand = normText(await page.textContent('.top-nav .brand'));
      assert.equal(brand, '11DOG');
      assert.equal(brand.includes('CORP-NET'), false);
      assert.equal(brand.includes('测速'), false);
      assertNoPageErrors(page, 'T1-F1-04');
    });
  });

  test('T1-F1-05: clicking .brand on /dns navigates back to / with 11DOG', async () => {
    await withPage(browser, async (page) => {
      await page.goto(`${BASE_URL}/dns`);
      await page.waitForSelector('.target-input');
      await page.click('.top-nav .brand');
      await page.waitForFunction(`window.location.pathname === '/'`);
      const prefix = normText(await page.textContent('.target-prefix'));
      assert.equal(prefix, 'ICMP Ping');
      assert.equal(normText(await page.textContent('.top-nav .brand')), '11DOG');
      assertNoPageErrors(page, 'T1-F1-05');
    });
  });
});

describe('Tier 1 UI — F2: Remove Public Online Node Count', () => {
  test('T1-F2-01: header omits 在线监测点 / 在线监测点数 with online agents', async () => {
    await withPage(browser, async (page) => {
      await page.goto(`${BASE_URL}/`);
      await waitForNodesReady(page, 1);
      const navText = normText(await page.innerText('.top-nav'));
      assert.equal(navText.includes('在线监测点'), false);
      assert.equal(navText.includes('在线监测点数'), false);
      assertNoPageErrors(page, 'T1-F2-01');
    });
  });

  test('T1-F2-02: .nav-right, .nav-pill, .dot-online absent from .top-nav on /', async () => {
    await withPage(browser, async (page) => {
      await page.goto(`${BASE_URL}/`);
      await waitForNodesReady(page, 1);
      assert.equal(await page.queryCount('.top-nav .nav-right'), 0);
      assert.equal(await page.queryCount('.top-nav .nav-pill'), 0);
      assert.equal(await page.queryCount('.top-nav .dot-online'), 0);
      assertNoPageErrors(page, 'T1-F2-02');
    });
  });

  test('T1-F2-03: header omits online node count across all 5 probe routes', async () => {
    await withPage(browser, async (page) => {
      for (const route of ['/', '/tcping', '/http', '/traceroute', '/dns']) {
        await page.goto(`${BASE_URL}${route}`);
        await page.waitForSelector('.target-input');
        const navText = normText(await page.innerText('.top-nav'));
        assert.equal(navText.includes('在线监测点'), false, `found 在线监测点 on ${route}`);
        assert.equal(await page.queryCount('.top-nav .nav-pill'), 0, `found .nav-pill on ${route}`);
      }
      assertNoPageErrors(page, 'T1-F2-03');
    });
  });

  test('T1-F2-04: frontend parses meta & nodes cleanly without online_nodes/total', async () => {
    await withPage(browser, async (page) => {
      let seenMeta = false;
      let seenNodes = false;
      await page.interceptRequests(async (req) => {
        if (req.url.endsWith('/api/v1/meta')) seenMeta = true;
        if (req.url.endsWith('/api/v1/nodes')) seenNodes = true;
        await req.continueRequest();
      });
      await page.goto(`${BASE_URL}/`);
      await waitForNodesReady(page, 1);
      assert.ok(seenMeta && seenNodes, 'expected /api/v1/meta and /api/v1/nodes calls');
      assertNoPageErrors(page, 'T1-F2-04');
    });
  });

  test('T1-F2-05: 0 online agents still omits 在线监测点 0 and .nav-pill', async () => {
    assert.ok(ZERO_NODE_URL, 'DOG_E2E_ZERO_NODE_URL must be set');
    await withPage(browser, async (page) => {
      await page.goto(`${ZERO_NODE_URL}/`);
      await sleep(300);
      const navText = normText(await page.innerText('.top-nav'));
      assert.equal(navText.includes('在线监测点'), false);
      assert.equal(await page.queryCount('.top-nav .nav-pill'), 0);
      assertNoPageErrors(page, 'T1-F2-05');
    });
  });
});

describe('Tier 1 UI — F4: Single Concrete Target Placeholders', () => {
  const cases = [
    ['T1-F4-01', '/', '172.16.0.1'],
    ['T1-F4-02', '/tcping', '172.16.0.1'],
    ['T1-F4-03', '/http', 'https://service.dn11'],
    ['T1-F4-04', '/traceroute', '172.16.20.1'],
    ['T1-F4-05', '/dns', 'example.dn11'],
  ];

  for (const [id, route, expected] of cases) {
    test(`${id}: ${route} placeholder equals "${expected}"`, async () => {
      await withPage(browser, async (page) => {
        await page.goto(`${BASE_URL}${route}`);
        await page.waitForSelector('input.target-input');
        const ph = await page.getAttribute('input.target-input', 'placeholder');
        assert.equal(ph, expected);
        assertNoPageErrors(page, id);
      });
    });
  }
});

describe('Tier 1 UI — F6: Hide & Fix Continuous Frequency 1s', () => {
  test('T1-F6-01: Ping and TCPing omit frequency <select> and labels', async () => {
    await withPage(browser, async (page) => {
      for (const route of ['/', '/tcping']) {
        await page.goto(`${BASE_URL}${route}`);
        await page.waitForSelector('input.target-input');
        const text = normText(await page.innerText('.container'));
        for (const forbidden of ['频率', '1秒/次', '2秒/次', '3秒/次', '5秒/次']) {
          assert.equal(text.includes(forbidden), false, `found "${forbidden}" on ${route}`);
        }
        const selectCount = await page.queryCount('.probe-form-row select');
        assert.equal(selectCount, 0, `unexpected <select> in probe-form-row on ${route}`);
      }
      assertNoPageErrors(page, 'T1-F6-01');
    });
  });

  test('T1-F6-02: continuous Ping renders 实时持续测试中 and 第 N 轮 without 间隔 badge', async () => {
    await withPage(browser, async (page) => {
      await page.goto(`${BASE_URL}/`);
      await waitForNodesReady(page, 1);
      await page.fill('input.target-input', '127.0.0.1');
      await page.clickByText('.probe-form-row button', '持续测试');
      await page.waitForFunction(`document.body.innerText.includes('实时持续测试中')`);
      await page.waitForFunction(`/第\\s*\\d+\\s*轮/.test(document.body.innerText)`);
      const badges = await page.evaluate(`Array.from(document.querySelectorAll('.cont-title-group .badge')).map(b => b.textContent.trim())`);
      for (const b of badges) {
        assert.equal(b.includes('间隔'), false, `unexpected 间隔 badge: ${b}`);
      }
      await page.clickByText('.probe-form-row button', '停止测试');
      assertNoPageErrors(page, 'T1-F6-02');
    });
  });

  test('T1-F6-03: continuous Ping sends mode=continuous at ~1s cadence and stops cleanly', async () => {
    await withPage(browser, async (page) => {
      await page.goto(`${BASE_URL}/`);
      await waitForNodesReady(page, 1);
      page.clearCapturedRequests();
      const roundTimes = [];
      await page.fill('input.target-input', '127.0.0.1');
      await page.clickByText('.probe-form-row button', '持续测试');

      const deadline = Date.now() + 8000;
      let lastRound = 0;
      while (Date.now() < deadline && roundTimes.length < 3) {
        const cur = await page.evaluate(`(() => {
          const m = document.body.innerText.match(/第\\s*(\\d+)\\s*轮/);
          return m ? Number(m[1]) : 0;
        })()`);
        if (cur > lastRound) {
          lastRound = cur;
          roundTimes.push(Date.now());
        }
        await sleep(50);
      }

      await page.clickByText('.probe-form-row button', '停止测试');
      await page.waitForFunction(`document.body.innerText.includes('持续测试已停止')`);

      assert.ok(lastRound >= 2, `expected round >= 2, got ${lastRound}`);
      if (roundTimes.length >= 2) {
        const delta = roundTimes[1] - roundTimes[0];
        assert.ok(delta >= 650 && delta <= 1750, `expected ~1s tick cadence, got ${delta}ms`);
      }

      const taskReqs = page.capturedRequests.filter((r) => r.method === 'POST' && r.url.endsWith('/api/v1/tasks'));
      assert.ok(taskReqs.length >= 2, `expected >=2 POST /api/v1/tasks calls, got ${taskReqs.length}`);
      for (const r of taskReqs) {
        const body = JSON.parse(r.postData);
        assert.equal(body.mode, 'continuous', `expected mode="continuous", got ${r.postData}`);
      }
      assertNoPageErrors(page, 'T1-F6-03');
    });
  });

  test('T1-F6-04: continuous TCPing records >=2 samples at ~1s cadence without 间隔 badge', async () => {
    await withPage(browser, async (page) => {
      await page.goto(`${BASE_URL}/tcping`);
      await waitForNodesReady(page, 1);
      await page.fill('input.target-input', '127.0.0.1');
      await page.fill('.probe-form-row input[type="number"]', String(TCP_OPEN_PORT));
      await page.clickByText('.probe-form-row button', '持续测试');
      await page.waitForFunction(`(() => {
        const m = document.body.innerText.match(/第\\s*(\\d+)\\s*轮/);
        return m && Number(m[1]) >= 2;
      })()`, 8000);
      const badges = await page.evaluate(`Array.from(document.querySelectorAll('.cont-title-group .badge')).map(b => b.textContent.trim())`);
      for (const b of badges) {
        assert.equal(b.includes('间隔'), false, `unexpected 间隔 badge: ${b}`);
      }
      await page.clickByText('.probe-form-row button', '停止测试');
      await page.waitForFunction(`document.body.innerText.includes('持续测试已停止')`);
      assertNoPageErrors(page, 'T1-F6-04');
    });
  });

  test('T1-F6-05: pause freezes rounds, resume continues, stop marks 持续测试已停止', async () => {
    await withPage(browser, async (page) => {
      await page.goto(`${BASE_URL}/`);
      await waitForNodesReady(page, 1);
      await page.fill('input.target-input', '127.0.0.1');
      await page.clickByText('.probe-form-row button', '持续测试');
      await page.waitForFunction(`(() => {
        const m = document.body.innerText.match(/第\\s*(\\d+)\\s*轮/);
        return m && Number(m[1]) >= 1;
      })()`, 5000);

      await page.clickByText('.cont-controls button', '暂停');
      await page.waitForFunction(`document.body.innerText.includes('已暂停持续测试')`);
      const pausedRound = await page.evaluate(`Number((document.body.innerText.match(/第\\s*(\\d+)\\s*轮/) || [0,0])[1])`);
      await sleep(1500);
      const afterPauseRound = await page.evaluate(`Number((document.body.innerText.match(/第\\s*(\\d+)\\s*轮/) || [0,0])[1])`);
      assert.equal(afterPauseRound, pausedRound, 'round must not increment while paused');

      await page.clickByText('.cont-controls button', '继续');
      await page.waitForFunction(`document.body.innerText.includes('实时持续测试中')`);
      await page.waitForFunction(`Number((document.body.innerText.match(/第\\s*(\\d+)\\s*轮/) || [0,0])[1]) > ${pausedRound}`, 5000);

      await page.clickByText('.probe-form-row button', '停止测试');
      await page.waitForFunction(`document.body.innerText.includes('持续测试已停止')`);
      assertNoPageErrors(page, 'T1-F6-05');
    });
  });
});

describe('Tier 1 UI — F8: Remove Advanced Parameters & HTTP Continuous UI', () => {
  test('T1-F8-01: PingView omits advanced params & sends clean payload', async () => {
    await withPage(browser, async (page) => {
      await page.goto(`${BASE_URL}/`);
      await waitForNodesReady(page, 1);
      const text = normText(await page.innerText('.container'));
      for (const f of ['高级参数', '收起参数', '单次发包数', '包间隔', '包大小', '持续总轮数']) {
        assert.equal(text.includes(f), false, `found "${f}" on PingView`);
      }
      assert.equal(await page.queryCount('.advanced-row'), 0);

      page.clearCapturedRequests();
      await page.fill('input.target-input', '127.0.0.1');
      await page.click('button[type="submit"]');
      await page.waitForFunction(`document.body.innerText.includes('探测进度：')`, 8000);
      const postReq = page.capturedRequests.find((r) => r.method === 'POST' && r.url.endsWith('/api/v1/tasks'));
      assert.ok(postReq, 'missing POST /api/v1/tasks');
      const payload = JSON.parse(postReq.postData);
      assert.equal('timeout_ms' in payload, false, 'timeout_ms must be omitted');
      assert.equal(Boolean(payload.params?.ping), false, 'params.ping must be omitted');
      assertNoPageErrors(page, 'T1-F8-01');
    });
  });

  test('T1-F8-02: TcpingView omits advanced params & sends only params.tcping.port', async () => {
    await withPage(browser, async (page) => {
      await page.goto(`${BASE_URL}/tcping`);
      await waitForNodesReady(page, 1);
      const text = normText(await page.innerText('.container'));
      for (const f of ['高级参数', '收起参数', '单次探测次数', '包间隔', '持续总轮数']) {
        assert.equal(text.includes(f), false, `found "${f}" on TcpingView`);
      }
      assert.equal(await page.queryCount('.advanced-row'), 0);

      page.clearCapturedRequests();
      await page.fill('input.target-input', '127.0.0.1');
      await page.fill('.probe-form-row input[type="number"]', String(TCP_OPEN_PORT));
      await page.click('button[type="submit"]');
      await page.waitForFunction(`document.body.innerText.includes('探测进度：')`, 8000);
      const postReq = page.capturedRequests.find((r) => r.method === 'POST' && r.url.endsWith('/api/v1/tasks'));
      assert.ok(postReq, 'missing POST /api/v1/tasks');
      const payload = JSON.parse(postReq.postData);
      assert.equal('timeout_ms' in payload, false);
      assert.deepEqual(Object.keys(payload.params?.tcping || {}), ['port']);
      assertNoPageErrors(page, 'T1-F8-02');
    });
  });

  test('T1-F8-03: HttpView omits continuous & advanced params, sends only params.http.method', async () => {
    await withPage(browser, async (page) => {
      await page.goto(`${BASE_URL}/http`);
      await waitForNodesReady(page, 1);
      const text = normText(await page.innerText('.container'));
      for (const f of ['持续测速', '停止测速', '频率', '高级参数', '自定义 Host', '跟随重定向', '忽略自签', '持续总轮数']) {
        assert.equal(text.includes(f), false, `found "${f}" on HttpView`);
      }
      assert.equal(await page.queryCount('.advanced-row'), 0);

      page.clearCapturedRequests();
      await page.fill('input.target-input', `${HTTP_BASE_URL}/ok`);
      await page.click('button[type="submit"]');
      await page.waitForFunction(`document.body.innerText.includes('探测进度：')`, 8000);
      const postReq = page.capturedRequests.find((r) => r.method === 'POST' && r.url.endsWith('/api/v1/tasks'));
      assert.ok(postReq, 'missing POST /api/v1/tasks');
      const payload = JSON.parse(postReq.postData);
      assert.equal('timeout_ms' in payload, false);
      assert.deepEqual(Object.keys(payload.params?.http || {}), ['method']);
      assertNoPageErrors(page, 'T1-F8-03');
    });
  });

  test('T1-F8-04: TracerouteView omits 最大跳数 & sends clean payload', async () => {
    await withPage(browser, async (page) => {
      await page.goto(`${BASE_URL}/traceroute`);
      await waitForNodesReady(page, 1);
      const text = normText(await page.innerText('.container'));
      assert.equal(text.includes('最大跳数'), false);
      assert.equal(await page.queryCount('.probe-form-row input[type="number"]'), 0);

      page.clearCapturedRequests();
      await page.fill('input.target-input', '127.0.0.1');
      await page.click('button[type="submit"]');
      await page.waitForFunction(`document.body.innerText.includes('探测进度：')`, 8000);
      const postReq = page.capturedRequests.find((r) => r.method === 'POST' && r.url.endsWith('/api/v1/tasks'));
      assert.ok(postReq, 'missing POST /api/v1/tasks');
      const payload = JSON.parse(postReq.postData);
      assert.equal('timeout_ms' in payload, false);
      assert.equal(Boolean(payload.params?.traceroute), false);
      assertNoPageErrors(page, 'T1-F8-04');
    });
  });

  test('T1-F8-05: DnsView omits advanced params, renders optional DNS input in .probe-form-row, and omits dns_server when empty', async () => {
    await withPage(browser, async (page) => {
      await page.goto(`${BASE_URL}/dns`);
      await waitForNodesReady(page, 1);
      const text = normText(await page.innerText('.container'));
      for (const f of ['高级参数', '持续', '频率', '收起参数']) {
        assert.equal(text.includes(f), false, `found "${f}" on DnsView`);
      }
      assert.equal(await page.queryCount('.advanced-row'), 0);
      assert.equal(await page.queryCount('.probe-form-row input'), 2);
      assert.equal(await page.queryCount('.probe-form-row input[type="text"]:not(.target-input)'), 1);

      page.clearCapturedRequests();
      await page.fill('input.target-input', 'example.dn11');
      await page.click('button[type="submit"]');
      await page.waitForFunction(`document.body.innerText.includes('探测进度：')`, 8000);
      const postReq = page.capturedRequests.find((r) => r.method === 'POST' && r.url.endsWith('/api/v1/tasks'));
      assert.ok(postReq, 'missing POST /api/v1/tasks');
      const payload = JSON.parse(postReq.postData);
      assert.equal('timeout_ms' in payload, false);
      assert.deepEqual(Object.keys(payload.params?.dns || {}), ['record_type']);
      assertNoPageErrors(page, 'T1-F8-05');
    });
  });

  test('T1-F8-06: self-signed TLS error omits 可勾选忽略自签证书 hint', async () => {
    await withPage(browser, async (page) => {
      await page.goto(`${BASE_URL}/http`);
      await waitForNodesReady(page, 1);
      await page.fill('input.target-input', `${TLS_SELF_URL}/ok`);
      await page.click('button[type="submit"]');
      await page.waitForFunction(`document.querySelector('.data-table tbody tr') !== null`, 10000);
      await page.waitForFunction(`document.body.innerText.includes('失败') || document.body.innerText.includes('TLS')`, 10000);
      const tableText = normText(await page.innerText('.data-table'));
      assert.equal(tableText.includes('可勾选忽略自签证书'), false, `legacy TLS checkbox hint appeared: ${tableText}`);
      assertNoPageErrors(page, 'T1-F8-06');
    });
  });
});

describe('Tier 1 UI — F9 & F10 UI Tests', () => {
  test('T1-F9-05: UI single Ping and TCPing render 1 check ((1/1) or (0/1))', async () => {
    await withPage(browser, async (page) => {
      await page.goto(`${BASE_URL}/`);
      await waitForNodesReady(page, 1);
      await page.fill('input.target-input', '127.0.0.1');
      await page.click('button[type="submit"]');
      await page.waitForFunction(`document.querySelector('.data-table tbody tr') !== null`, 10000);
      await page.waitForFunction(`/\\((1|0)\\/1\\)|缺少 ICMP 权限/.test(document.querySelector('.data-table')?.innerText || '')`, 10000);
      const pktDots = await page.queryCount('.data-table tbody tr:first-child .pkt-dot');
      if (pktDots > 0) {
        assert.equal(pktDots, 1, `expected 1 .pkt-dot, got ${pktDots}`);
      }

      await page.goto(`${BASE_URL}/tcping`);
      await waitForNodesReady(page, 1);
      await page.fill('input.target-input', '127.0.0.1');
      await page.fill('.probe-form-row input[type="number"]', String(TCP_OPEN_PORT));
      await page.click('button[type="submit"]');
      await page.waitForFunction(`(document.querySelector('.data-table')?.innerText || '').includes('(1/1)')`, 10000);
      assertNoPageErrors(page, 'T1-F9-05');
    });
  });

  test('T1-F10-05: UI /http /r302 renders 成功 and blue 302 badge', async () => {
    await withPage(browser, async (page) => {
      await page.goto(`${BASE_URL}/http`);
      await waitForNodesReady(page, 1);
      await page.fill('input.target-input', `${HTTP_BASE_URL}/r302`);
      await page.click('button[type="submit"]');
      await page.waitForFunction(`(document.querySelector('.data-table')?.innerText || '').includes('302')`, 10000);
      const rowText = normText(await page.innerText('.data-table tbody'));
      assert.ok(rowText.includes('成功'), `expected 成功 in ${rowText}`);
      assert.ok(await page.queryCount('.data-table .badge-blue') >= 1, 'expected blue badge for 302');
      assertNoPageErrors(page, 'T1-F10-05');
    });
  });

  test('T1-F10-06: UI /http self-signed TLS renders 失败 and TLS error (no 200)', async () => {
    await withPage(browser, async (page) => {
      await page.goto(`${BASE_URL}/http`);
      await waitForNodesReady(page, 1);
      await page.fill('input.target-input', `${TLS_SELF_URL}/ok`);
      await page.click('button[type="submit"]');
      await page.waitForFunction(`(document.querySelector('.data-table')?.innerText || '').includes('失败')`, 10000);
      const rowText = normText(await page.innerText('.data-table tbody'));
      assert.ok(rowText.includes('TLS') || rowText.includes('证书'), `expected TLS error summary, got ${rowText}`);
      assert.equal(await page.queryCount('.data-table .badge-green'), 0);
      assertNoPageErrors(page, 'T1-F10-06');
    });
  });
});

describe('Tier 1 UI — F12: Optional DNS Server IP Input', () => {
  test('T1-F12-05: /dns renders optional DNS server text input directly in .probe-form-row and omits dns_server when empty', async () => {
    await withPage(browser, async (page) => {
      await page.goto(`${BASE_URL}/dns`);
      await waitForNodesReady(page, 1);
      const text = normText(await page.innerText('.container'));
      assert.equal(text.includes('高级参数'), false);
      assert.equal(await page.queryCount('.advanced-row'), 0);
      assert.equal(await page.queryCount('.probe-form-row input[type="text"]:not(.target-input)'), 1);

      page.clearCapturedRequests();
      await page.fill('input.target-input', 'example.dn11');
      await page.fill('.probe-form-row input[type="text"]:not(.target-input)', '');
      await page.click('button[type="submit"]');
      await page.waitForFunction(`document.body.innerText.includes('探测进度：')`, 8000);
      const postReq = page.capturedRequests.find((r) => r.method === 'POST' && r.url.endsWith('/api/v1/tasks'));
      assert.ok(postReq, 'missing POST /api/v1/tasks');
      const payload = JSON.parse(postReq.postData);
      assert.equal(payload.params?.dns?.record_type, 'A');
      assert.equal('dns_server' in (payload.params?.dns || {}), false);
      assertNoPageErrors(page, 'T1-F12-05');
    });
  });

  test('T1-F12-06: /dns trims whitespace around valid IPv4 dns_server and completes', async () => {
    await withPage(browser, async (page) => {
      const taskCreatedStatuses = [];
      const offResp = page.cdp.on('Network.responseReceived', (params) => {
        if (params.response?.url?.endsWith('/api/v1/tasks')) {
          taskCreatedStatuses.push(params.response.status);
        }
      });
      try {
        await page.goto(`${BASE_URL}/dns`);
        await waitForNodesReady(page, 1);
        page.clearCapturedRequests();
        await page.fill('input.target-input', 'example.dn11');
        await page.fill('.probe-form-row input[type="text"]:not(.target-input)', ' 127.0.0.1 ');
        await page.click('button[type="submit"]');
        await page.waitForFunction(
          `(() => {
            const btn = document.querySelector('button[type="submit"]');
            if (!btn || btn.disabled) return false;
            const m = (document.body.innerText || '').match(/探测进度：\\s*(\\d+)\\s*\\/\\s*(\\d+)/);
            return Boolean(m && Number(m[2]) >= 1 && Number(m[1]) === Number(m[2]));
          })()`,
          15000,
          'DNS SSE task completion'
        );
        const postReq = page.capturedRequests.find((r) => r.method === 'POST' && r.url.endsWith('/api/v1/tasks'));
        assert.ok(postReq, 'missing POST /api/v1/tasks');
        assert.ok(
          taskCreatedStatuses.includes(201),
          `expected POST /api/v1/tasks 201 response, got ${JSON.stringify(taskCreatedStatuses)}`
        );
        const payload = JSON.parse(postReq.postData);
        assert.equal(payload.params?.dns?.dns_server, '127.0.0.1');
        assertNoPageErrors(page, 'T1-F12-06');
      } finally {
        offResp();
      }
    });
  });
});

// =============================================================================
// TIER 2 — UI Boundary & Corner Cases (28 Tests)
// =============================================================================

describe('Tier 2 UI — F1 Boundaries', () => {
  test('T2-F1-01: legacy site_title/network_name still renders 11DOG only', async () => {
    await withPage(browser, async (page) => {
      await page.goto(`${LEGACY_TITLE_URL}/`);
      await sleep(300);
      const navText = normText(await page.innerText('.top-nav'));
      assert.equal(normText(await page.textContent('.top-nav .brand')), '11DOG');
      assert.equal(/11DOGDN11|测速DN11/.test(navText), false);
      assertNoPageErrors(page, 'T2-F1-01');
    });
  });

  test('T2-F1-02: mobile (375x812) and desktop (1440x900) render 11DOG cleanly', async () => {
    await withPage(browser, async (page) => {
      for (const [w, h] of [[375, 812], [1440, 900]]) {
        await page.setViewport(w, h);
        for (const route of ['/', '/http']) {
          await page.goto(`${BASE_URL}${route}`);
          assert.equal(normText(await page.textContent('.top-nav .brand')), '11DOG');
        }
      }
      assertNoPageErrors(page, 'T2-F1-02');
    });
  });

  test('T2-F1-03: direct deep-link hard navigation on all probe routes renders 11DOG', async () => {
    await withPage(browser, async (page) => {
      for (const route of ['/tcping', '/http', '/traceroute', '/dns']) {
        await page.goto(`${BASE_URL}${route}`);
        assert.equal(normText(await page.textContent('.top-nav .brand')), '11DOG');
      }
      assertNoPageErrors(page, 'T2-F1-03');
    });
  });

  test('T2-F1-04: /admin route header displays 11DOG without legacy brand leak', async () => {
    await withPage(browser, async (page) => {
      await page.goto(`${BASE_URL}/admin`);
      const brand = normText(await page.textContent('.top-nav .brand'));
      assert.equal(brand, '11DOG');
      assert.equal(/11DOGDN11|测速DN11/.test(normText(await page.innerText('.top-nav'))), false);
      assertNoPageErrors(page, 'T2-F1-04');
    });
  });

  test('T2-F1-05: regex /11DOGDN11|测速DN11/ matches 0 occurrences across .top-nav', async () => {
    await withPage(browser, async (page) => {
      await page.goto(`${BASE_URL}/`);
      const navText = normText(await page.innerText('.top-nav'));
      assert.equal(/11DOGDN11|测速DN11/.test(navText), false);
      assertNoPageErrors(page, 'T2-F1-05');
    });
  });
});

describe('Tier 2 UI — F2 Boundaries', () => {
  test('T2-F2-01: past 10s polling tick (11s wait) header never renders 在线监测点', { timeout: 25000 }, async () => {
    await withPage(browser, async (page) => {
      await page.goto(`${BASE_URL}/`);
      await waitForNodesReady(page, 1);
      assert.equal((await page.innerText('.top-nav')).includes('在线监测点'), false);
      await sleep(11000);
      assert.equal((await page.innerText('.top-nav')).includes('在线监测点'), false);
      assert.equal(await page.queryCount('.top-nav .nav-pill'), 0);
      assertNoPageErrors(page, 'T2-F2-01');
    });
  });

  test('T2-F2-02: agent disconnect mid-session leaves header clean', { timeout: 25000 }, async () => {
    assert.ok(CHURN_URL && CTRL_URL, 'CHURN_URL and CTRL_URL required');
    await withPage(browser, async (page) => {
      await page.goto(`${CHURN_URL}/`);
      await waitForNodesReady(page, 1);
      const res = await fetch(`${CTRL_URL}/stop-churn-agent`, { method: 'POST' });
      assert.equal(res.ok, true);
      await sleep(11000);
      const navText = normText(await page.innerText('.top-nav'));
      assert.equal(navText.includes('在线监测点'), false);
      assert.equal(await page.queryCount('.top-nav .nav-pill'), 0);
      assertNoPageErrors(page, 'T2-F2-02');
    });
  });

  test('T2-F2-03: regex /在线监测点\\s*\\d+|在线监测点数/ matches 0 across all 5 views', async () => {
    await withPage(browser, async (page) => {
      for (const route of ['/', '/tcping', '/http', '/traceroute', '/dns']) {
        await page.goto(`${BASE_URL}${route}`);
        const navText = normText(await page.innerText('.top-nav'));
        assert.equal(/在线监测点\s*\d+|在线监测点数/.test(navText), false, `leak on ${route}`);
      }
      assertNoPageErrors(page, 'T2-F2-03');
    });
  });

  test('T2-F2-04: /admin -> 返回测速前台 -> / keeps public header free of .nav-pill', async () => {
    await withPage(browser, async (page) => {
      await page.goto(`${BASE_URL}/admin`);
      await page.clickByText('.nav-tabs .nav-tab', '返回测速前台');
      await page.waitForFunction(`window.location.pathname === '/'`);
      await waitForNodesReady(page, 1);
      assert.equal(await page.queryCount('.top-nav .nav-pill'), 0);
      assert.equal((await page.innerText('.top-nav')).includes('在线监测点'), false);
      assertNoPageErrors(page, 'T2-F2-04');
    });
  });

  test('T2-F2-05: network failure on /api/v1/meta & /api/v1/nodes opens ErrorModal cleanly', async () => {
    await withPage(browser, async (page) => {
      await page.interceptRequests(async (req) => {
        if (req.url.endsWith('/api/v1/meta') || req.url.endsWith('/api/v1/nodes')) {
          await req.failRequest('Failed');
          return true;
        }
        return false;
      });
      await page.goto(`${BASE_URL}/`);
      await page.waitForSelector('.err-modal-card', 8000);
      const navText = normText(await page.innerText('.top-nav'));
      assert.equal(navText.includes('在线监测点'), false);
    });
  });
});

describe('Tier 2 UI — F4 Boundaries', () => {
  test('T2-F4-01: placeholders omit legacy multi-example hints on all 5 views', async () => {
    await withPage(browser, async (page) => {
      for (const route of ['/', '/tcping', '/http', '/traceroute', '/dns']) {
        await page.goto(`${BASE_URL}${route}`);
        const ph = await page.getAttribute('input.target-input', 'placeholder');
        for (const bad of ['请输入', '如 ', '或 ', 'DN11 域名', '完整 URL']) {
          assert.equal(ph.includes(bad), false, `placeholder "${ph}" on ${route} contains "${bad}"`);
        }
      }
      assertNoPageErrors(page, 'T2-F4-01');
    });
  });

  test('T2-F4-02: whitespace-only target keeps submit disabled and restores placeholder', async () => {
    await withPage(browser, async (page) => {
      for (const route of ['/', '/tcping', '/http', '/traceroute', '/dns']) {
        await page.goto(`${BASE_URL}${route}`);
        const origPh = await page.getAttribute('input.target-input', 'placeholder');
        await page.fill('input.target-input', '   ');
        assert.equal(await page.isDisabled('button[type="submit"]'), true, `submit should be disabled on ${route}`);
        await page.fill('input.target-input', '');
        assert.equal(await page.getAttribute('input.target-input', 'placeholder'), origPh);
      }
      assertNoPageErrors(page, 'T2-F4-02');
    });
  });

  test('T2-F4-03: focus and blur without typing preserves exact R3 placeholders', async () => {
    await withPage(browser, async (page) => {
      const expected = [
        ['/', '172.16.0.1'],
        ['/tcping', '172.16.0.1'],
        ['/http', 'https://service.dn11'],
        ['/traceroute', '172.16.20.1'],
        ['/dns', 'example.dn11'],
      ];
      for (const [route, ph] of expected) {
        await page.goto(`${BASE_URL}${route}`);
        await page.evaluate(`(() => {
          const el = document.querySelector('input.target-input');
          el.focus();
          el.blur();
        })()`);
        assert.equal(await page.getAttribute('input.target-input', 'placeholder'), ph);
      }
      assertNoPageErrors(page, 'T2-F4-03');
    });
  });

  test('T2-F4-04: switching tabs sequentially never bleeds stale placeholders', async () => {
    await withPage(browser, async (page) => {
      await page.goto(`${BASE_URL}/`);
      const hops = [
        ['Ping 测试', '172.16.0.1'],
        ['TCPing', '172.16.0.1'],
        ['HTTP 测速', 'https://service.dn11'],
        ['路由追踪', '172.16.20.1'],
        ['DNS 查询', 'example.dn11'],
        ['Ping 测试', '172.16.0.1'],
      ];
      for (const [tab, ph] of hops) {
        await page.clickByText('.nav-tabs .nav-tab', tab);
        await sleep(60);
        assert.equal(await page.getAttribute('input.target-input', 'placeholder'), ph);
      }
      assertNoPageErrors(page, 'T2-F4-04');
    });
  });

  test('T2-F4-05: invalid IPv6 ::1 opens validation modal and preserves placeholder on clear', async () => {
    await withPage(browser, async (page) => {
      await page.goto(`${BASE_URL}/`);
      await waitForNodesReady(page, 1);
      await page.fill('input.target-input', '::1');
      await page.click('button[type="submit"]');
      await page.waitForSelector('.err-modal-card');
      await page.click('.err-modal-footer button');
      await page.fill('input.target-input', '');
      assert.equal(await page.getAttribute('input.target-input', 'placeholder'), '172.16.0.1');
      assertNoPageErrors(page, 'T2-F4-05');
    });
  });
});

describe('Tier 2 UI — F6 Boundaries', () => {
  test('T2-F6-01: DOM/text of / and /tcping contain zero frequency/interval labels', async () => {
    await withPage(browser, async (page) => {
      for (const route of ['/', '/tcping']) {
        await page.goto(`${BASE_URL}${route}`);
        const html = await page.evaluate(`document.querySelector('.container').innerHTML`);
        const text = normText(await page.innerText('.container'));
        for (const s of ['频率', '秒/次', 'intervalSec', '间隔 1s', '间隔 2s']) {
          assert.equal(text.includes(s) || html.includes(s), false, `found "${s}" on ${route}`);
        }
      }
      assertNoPageErrors(page, 'T2-F6-01');
    });
  });

  test('T2-F6-02: 清空数据 resets continuous round to 0 then resumes 1s cadence', async () => {
    await withPage(browser, async (page) => {
      await page.goto(`${BASE_URL}/`);
      await waitForNodesReady(page, 1);
      await page.fill('input.target-input', '127.0.0.1');
      await page.clickByText('.probe-form-row button', '持续测试');
      await page.waitForFunction(`Number((document.body.innerText.match(/第\\s*(\\d+)\\s*轮/) || [0,0])[1]) >= 2`, 8000);
      await page.clickByText('.cont-controls button', '清空数据');
      await page.waitForFunction(`Number((document.body.innerText.match(/第\\s*(\\d+)\\s*轮/) || [0,0])[1]) >= 1`, 5000);
      const badges = await page.evaluate(`Array.from(document.querySelectorAll('.cont-title-group .badge')).map(b => b.textContent.trim())`);
      for (const b of badges) {
        assert.equal(b.includes('间隔'), false);
      }
      await page.clickByText('.probe-form-row button', '停止测试');
      assertNoPageErrors(page, 'T2-F6-02');
    });
  });

  test('T2-F6-03: navigating away to /http stops continuous Ping requests cleanly', async () => {
    await withPage(browser, async (page) => {
      await page.goto(`${BASE_URL}/`);
      await waitForNodesReady(page, 1);
      await page.fill('input.target-input', '127.0.0.1');
      await page.clickByText('.probe-form-row button', '持续测试');
      await page.waitForFunction(`Number((document.body.innerText.match(/第\\s*(\\d+)\\s*轮/) || [0,0])[1]) >= 1`, 5000);

      await page.clickByText('.nav-tabs .nav-tab', 'HTTP 测速');
      await page.waitForFunction(`window.location.pathname === '/http'`);
      page.clearCapturedRequests();
      await sleep(2200);
      const pingPosts = page.capturedRequests.filter((r) => {
        if (r.method !== 'POST' || !r.url.endsWith('/api/v1/tasks')) return false;
        try {
          return JSON.parse(r.postData)?.type === 'ping';
        } catch {
          return false;
        }
      });
      assert.equal(pingPosts.length, 0, 'continuous ping leaked after route unmount');
      assertNoPageErrors(page, 'T2-F6-03');
    });
  });

  test('T2-F6-04: 429 rate-limit ErrorModal omits 3 秒或 5 秒 suggestion', async () => {
    const targetUrl = LOW_RL_URL || BASE_URL;
    await withPage(browser, async (page) => {
      if (!LOW_RL_URL) {
        await page.interceptRequests(async (req) => {
          if (req.method === 'POST' && req.url.endsWith('/api/v1/tasks')) {
            await req.fulfillRequest({
              status: 429,
              headers: { 'Content-Type': 'application/json' },
              body: JSON.stringify({ error: '请求过于频繁，请稍后再试' }),
            });
            return true;
          }
          return false;
        });
      }
      await page.goto(`${targetUrl}/`);
      await waitForNodesReady(page, 1);
      await page.fill('input.target-input', '127.0.0.1');
      // First request consumes burst=1, second triggers real 429 from LOW_RL_URL.
      await page.click('button[type="submit"]');
      await sleep(150);
      if ((await page.queryCount('.err-modal-card')) === 0) {
        await page.waitForFunction(`!document.querySelector('button[type="submit"]').disabled`, 5000);
        await page.click('button[type="submit"]');
      }
      await page.waitForSelector('.err-modal-card', 8000);
      const modalText = normText(await page.innerText('.err-modal-card'));
      assert.equal(modalText.includes('3 秒或 5 秒'), false, `legacy 429 interval hint leaked: ${modalText}`);
      assert.equal(modalText.includes('建议适当调大探测间隔'), false, `legacy 429 interval hint leaked: ${modalText}`);
    });
  });

  test('T2-F6-05: switching from continuous Ping directly to 单次测试 stops continuous loop', async () => {
    await withPage(browser, async (page) => {
      await page.goto(`${BASE_URL}/`);
      await waitForNodesReady(page, 1);
      await page.fill('input.target-input', '127.0.0.1');
      await page.clickByText('.probe-form-row button', '持续测试');
      await page.waitForFunction(`Number((document.body.innerText.match(/第\\s*(\\d+)\\s*轮/) || [0,0])[1]) >= 1`, 5000);

      await page.click('button[type="submit"]');
      await page.waitForFunction(`document.body.innerText.includes('探测进度：')`, 8000);
      page.clearCapturedRequests();
      await sleep(1800);
      const extraContinuous = page.capturedRequests.filter((r) => {
        if (r.method !== 'POST' || !r.url.endsWith('/api/v1/tasks')) return false;
        try {
          return JSON.parse(r.postData)?.mode === 'continuous';
        } catch {
          return false;
        }
      });
      assert.equal(extraContinuous.length, 0, 'leftover continuous ticks fired after 单次测试');
      assertNoPageErrors(page, 'T2-F6-05');
    });
  });

  test('T2-F6-06: continuous 429 立即重试 keeps single timer chain without duplicate loops', { timeout: 20000 }, async () => {
    const targetUrl = LOW_RL_URL || BASE_URL;
    await withPage(browser, async (page) => {
      if (!LOW_RL_URL) {
        let count = 0;
        await page.interceptRequests(async (req) => {
          if (req.method === 'POST' && req.url.endsWith('/api/v1/tasks')) {
            count++;
            if (count >= 2) {
              await req.fulfillRequest({
                status: 429,
                headers: { 'Content-Type': 'application/json' },
                body: JSON.stringify({ error: '请求过于频繁，请稍后再试' }),
              });
              return true;
            }
          }
          return false;
        });
      }
      await page.goto(`${targetUrl}/`);
      await waitForNodesReady(page, 1);
      await page.fill('input.target-input', '127.0.0.1');
      await page.clickByText('.probe-form-row button', '持续测试');

      await page.waitForSelector('.err-modal-card', 10000);
      const retryBtnText = normText(await page.textContent('.err-modal-footer .btn-primary'));
      assert.equal(retryBtnText, '立即重试');

      page.clearCapturedRequests();
      await page.click('.err-modal-footer .btn-primary');
      await sleep(2500);
      if ((await page.queryCount('.err-modal-card')) > 0) {
        await page.click('.err-modal-close');
      }
      await page.clickByText('.probe-form-row button', '停止测试');

      const posts = page.capturedRequests.filter((r) => r.method === 'POST' && r.url.endsWith('/api/v1/tasks'));
      // 1 immediate retry + at most 1 scheduled 2s retry inside 2500ms (duplicate timers would produce >= 3).
      assert.ok(posts.length >= 1 && posts.length <= 2, `expected 1..2 POSTs from single timer chain in 2500ms, got ${posts.length}`);
      assertNoPageErrors(page, 'T2-F6-06');
    });
  });

  test('T2-F6-07: 持续测试 button is disabled on Ping and TCPing while single test is running', async () => {
    await withPage(browser, async (page) => {
      for (const route of ['/', '/tcping']) {
        let releasePost;
        const postHeld = new Promise((resolve) => {
          releasePost = resolve;
        });
        let heldOnce = false;
        await page.interceptRequests(async (req) => {
          if (!heldOnce && req.method === 'POST' && req.url.endsWith('/api/v1/tasks')) {
            heldOnce = true;
            await postHeld;
          }
          return false;
        });

        await page.goto(`${BASE_URL}${route}`);
        await waitForNodesReady(page, 1);
        await page.fill('input.target-input', '127.0.0.1');
        if (route === '/tcping') {
          await page.fill('.probe-form-row input[type="number"]', String(TCP_OPEN_PORT));
        }
        await page.click('button[type="submit"]');
        await page.waitForFunction(`document.querySelector('button[type="submit"]')?.disabled === true`, 5000);

        const contDisabledDuringSingle = await page.isDisabled('.probe-form-row button.btn-success');
        assert.equal(contDisabledDuringSingle, true, `expected 持续测试 disabled during single test on ${route}`);

        releasePost();
        await page.waitForFunction(`document.querySelector('button[type="submit"]')?.disabled === false`, 12000);
        await page.clearInterception();
      }
      assertNoPageErrors(page, 'T2-F6-07');
    });
  });

  test('T2-F6-08: stop/pause-resume during in-flight continuous createTask cancels orphaned tasks and blocks concurrent 3rd POST', { timeout: 25000 }, async () => {
    await withPage(browser, async (page) => {
      // Part 1: Stop during held Tick 1 POST /api/v1/tasks must cancel the created task once it resolves.
      let releaseTick1Stop;
      const tick1StopHeld = new Promise((resolve) => {
        releaseTick1Stop = resolve;
      });
      let stopCreateCount = 0;
      const stopCancelURLs = [];
      await page.interceptRequests(async (req) => {
        if (req.method === 'POST' && req.url.endsWith('/api/v1/tasks')) {
          stopCreateCount++;
          if (stopCreateCount === 1) {
            await tick1StopHeld;
          }
        } else if (req.method === 'POST' && /\/api\/v1\/tasks\/[^/]+\/cancel$/.test(req.url)) {
          stopCancelURLs.push(req.url);
        }
        return false;
      });

      await page.goto(`${BASE_URL}/`);
      await waitForNodesReady(page, 1);
      await page.fill('input.target-input', '127.0.0.1');
      await page.clickByText('.probe-form-row button', '持续测试');
      await page.waitForFunction(`document.querySelector('.probe-form-row button.btn-danger')?.textContent?.includes('停止测试')`, 5000);

      const deadline1 = Date.now() + 5000;
      while (stopCreateCount < 1 && Date.now() < deadline1) {
        await sleep(20);
      }
      assert.equal(stopCreateCount, 1, 'expected Tick 1 POST to be intercepted');

      await page.clickByText('.probe-form-row button', '停止测试');
      releaseTick1Stop();

      const cancelDeadline = Date.now() + 5000;
      while (stopCancelURLs.length < 1 && Date.now() < cancelDeadline) {
        await sleep(25);
      }
      assert.ok(stopCancelURLs.length >= 1, `expected /cancel after stopping during in-flight continuous createTask, got ${stopCancelURLs.length}`);
      await sleep(300);
      assert.equal(stopCreateCount, 1, `expected no extra continuous POST after stop, got ${stopCreateCount}`);
      await page.clearInterception();

      // Part 2: Pause -> Resume -> Pause -> Resume while Tick 1 & Tick 2 are held must not fire concurrent 3rd POST.
      let releaseP2Tick1;
      const p2Tick1Held = new Promise((resolve) => {
        releaseP2Tick1 = resolve;
      });
      let releaseP2Tick2;
      const p2Tick2Held = new Promise((resolve) => {
        releaseP2Tick2 = resolve;
      });
      let p2CreateCount = 0;
      const p2CancelURLs = [];
      await page.interceptRequests(async (req) => {
        if (req.method === 'POST' && req.url.endsWith('/api/v1/tasks')) {
          p2CreateCount++;
          const idx = p2CreateCount;
          if (idx === 1) {
            await p2Tick1Held;
          } else if (idx === 2) {
            await p2Tick2Held;
          }
        } else if (req.method === 'POST' && /\/api\/v1\/tasks\/[^/]+\/cancel$/.test(req.url)) {
          p2CancelURLs.push(req.url);
        }
        return false;
      });

      await page.clickByText('.probe-form-row button', '持续测试');
      await page.waitForFunction(`document.querySelector('.cont-controls') !== null`, 5000);
      const dTick1 = Date.now() + 5000;
      while (p2CreateCount < 1 && Date.now() < dTick1) {
        await sleep(20);
      }
      assert.equal(p2CreateCount, 1);

      // Rapid pause -> resume -> pause -> resume while Tick 1 is held.
      for (let i = 0; i < 2; i++) {
        await page.waitForFunction(`Array.from(document.querySelectorAll('.cont-controls button')).some(b => b.textContent.includes('暂停'))`, 5000);
        await page.clickByText('.cont-controls button', '暂停');
        await page.waitForFunction(`Array.from(document.querySelectorAll('.cont-controls button')).some(b => b.textContent.includes('继续'))`, 5000);
        await page.clickByText('.cont-controls button', '继续');
      }
      await sleep(150);
      assert.equal(p2CreateCount, 1, `expected no concurrent POST while Tick 1 is held, got ${p2CreateCount}`);

      // Release Tick 1: stale Tick 1 must cancel itself and trigger Tick 2 (now held).
      releaseP2Tick1();
      const dTick2 = Date.now() + 5000;
      while ((p2CreateCount < 2 || p2CancelURLs.length < 1) && Date.now() < dTick2) {
        await sleep(25);
      }
      assert.equal(p2CreateCount, 2, `expected Tick 2 to fire after Tick 1 resolved, got ${p2CreateCount}`);
      assert.ok(p2CancelURLs.length >= 1, 'expected stale Tick 1 to be cancelled');

      // Pause -> resume -> pause -> resume while Tick 2 is held must NOT fire concurrent 3rd POST.
      for (let i = 0; i < 2; i++) {
        await page.waitForFunction(`Array.from(document.querySelectorAll('.cont-controls button')).some(b => b.textContent.includes('暂停'))`, 5000);
        await page.clickByText('.cont-controls button', '暂停');
        await page.waitForFunction(`Array.from(document.querySelectorAll('.cont-controls button')).some(b => b.textContent.includes('继续'))`, 5000);
        await page.clickByText('.cont-controls button', '继续');
      }
      await sleep(250);
      assert.equal(p2CreateCount, 2, `expected no concurrent 3rd POST while Tick 2 is held, got ${p2CreateCount}`);

      releaseP2Tick2();
      const dTick3 = Date.now() + 5000;
      while ((p2CreateCount < 3 || p2CancelURLs.length < 2) && Date.now() < dTick3) {
        await sleep(25);
      }
      assert.ok(p2CreateCount >= 3, `expected Tick 3 to run after Tick 2 resolved, got ${p2CreateCount}`);
      assert.ok(p2CancelURLs.length >= 2, 'expected stale Tick 2 to be cancelled');

      await page.clickByText('.probe-form-row button', '停止测试');
      await page.clearInterception();
      assertNoPageErrors(page, 'T2-F6-08');
    });
  });
});

describe('Tier 2 UI — F8 Boundaries', () => {
  test('T2-F8-01: PingView omits all legacy Ping controls', async () => {
    await withPage(browser, async (page) => {
      await page.goto(`${BASE_URL}/`);
      const text = normText(await page.innerText('.container'));
      for (const s of ['高级参数', '收起参数', '单次发包数', '包间隔', '包大小', '持续总轮数', '频率']) {
        assert.equal(text.includes(s), false);
      }
      assert.equal(await page.queryCount('.advanced-row'), 0);
      assertNoPageErrors(page, 'T2-F8-01');
    });
  });

  test('T2-F8-02: TcpingView omits legacy controls and validates port 1..65535', async () => {
    await withPage(browser, async (page) => {
      await page.goto(`${BASE_URL}/tcping`);
      await waitForNodesReady(page, 1);
      const text = normText(await page.innerText('.container'));
      for (const s of ['高级参数', '收起参数', '单次探测次数', '包间隔', '持续总轮数', '频率']) {
        assert.equal(text.includes(s), false);
      }
      assert.equal(await page.queryCount('.advanced-row'), 0);

      await page.fill('input.target-input', '127.0.0.1');
      for (const badPort of ['0', '70000']) {
        await page.fill('.probe-form-row input[type="number"]', badPort);
        const valid = await page.evaluate(`document.querySelector('.probe-form-row input[type="number"]').checkValidity()`);
        assert.equal(valid, false, `expected HTML5 constraint invalid for port ${badPort}`);
        await page.clickByText('.probe-form-row button', '持续测试');
        await page.waitForSelector('.err-modal-card', 5000);
        const modalText = normText(await page.innerText('.err-modal-card'));
        assert.ok(modalText.includes('端口号无效'), `expected 端口号无效 for port ${badPort}, got ${modalText}`);
        await page.click('.err-modal-footer button');
        await page.waitForFunction(`document.querySelector('.err-modal-card') === null`);
      }
      assertNoPageErrors(page, 'T2-F8-02');
    });
  });

  test('T2-F8-03: HttpView omits continuous & all legacy HTTP controls', async () => {
    await withPage(browser, async (page) => {
      await page.goto(`${BASE_URL}/http`);
      const text = normText(await page.innerText('.container'));
      for (const s of ['持续测速', '停止测速', '频率', '高级参数', '自定义 Host', '跟随重定向', '忽略自签 TLS 证书校验', '持续总轮数']) {
        assert.equal(text.includes(s), false, `found "${s}" on /http`);
      }
      assertNoPageErrors(page, 'T2-F8-03');
    });
  });

  test('T2-F8-04: TracerouteView omits 最大跳数, number inputs, 高级参数, 持续', async () => {
    await withPage(browser, async (page) => {
      await page.goto(`${BASE_URL}/traceroute`);
      const text = normText(await page.innerText('.container'));
      for (const s of ['最大跳数', '高级参数', '持续']) {
        assert.equal(text.includes(s), false, `found "${s}" on /traceroute`);
      }
      assert.equal(await page.queryCount('.probe-form-row input[type="number"]'), 0);
      assertNoPageErrors(page, 'T2-F8-04');
    });
  });

  test('T2-F8-05: DnsView omits advanced params, renders optional DNS text input outside .advanced-row & lists all 7 record types', async () => {
    await withPage(browser, async (page) => {
      await page.goto(`${BASE_URL}/dns`);
      const text = normText(await page.innerText('.container'));
      for (const s of ['高级参数', '持续', '频率', '收起参数']) {
        assert.equal(text.includes(s), false, `found "${s}" on /dns`);
      }
      assert.equal(await page.queryCount('.advanced-row'), 0);
      assert.equal(await page.queryCount('.probe-form-row input[type="text"]:not(.target-input)'), 1);
      const opts = await page.evaluate(`Array.from(document.querySelectorAll('.probe-form-row select option')).map(o => o.value)`);
      assert.deepEqual(opts, ['A', 'CNAME', 'MX', 'TXT', 'NS', 'PTR', 'SOA']);
      assertNoPageErrors(page, 'T2-F8-05');
    });
  });

  test('T2-F8-06: malformed URL & oversized target open friendly ErrorModal & close cleanly', async () => {
    await withPage(browser, async (page) => {
      await page.goto(`${BASE_URL}/http`);
      await waitForNodesReady(page, 1);
      await page.fill('input.target-input', 'service.dn11');
      await page.click('button[type="submit"]');
      await page.waitForSelector('.err-modal-card');
      await page.pressKey('Escape');
      await page.waitForFunction(`document.querySelector('.err-modal-card') === null`);

      await page.goto(`${BASE_URL}/`);
      await waitForNodesReady(page, 1);
      await page.fill('input.target-input', `${'a'.repeat(530)}.dn11`);
      await page.click('button[type="submit"]');
      await page.waitForSelector('.err-modal-card');
      await page.clickByText('.err-modal-footer button', '我知道了');
      await page.waitForFunction(`document.querySelector('.err-modal-card') === null`);
      assertNoPageErrors(page, 'T2-F8-06');
    });
  });

  test('T2-F8-07: /traceroute 取消追踪 immediately renders 已取消 instead of staying stuck at 等待中', async () => {
    await withPage(browser, async (page) => {
      let releaseStream;
      const streamHeld = new Promise((resolve) => {
        releaseStream = resolve;
      });
      await page.interceptRequests(async (req) => {
        if (req.url.includes('/api/v1/tasks/') && req.url.includes('/stream')) {
          await streamHeld;
        }
        return false;
      });

      await page.goto(`${BASE_URL}/traceroute`);
      await waitForNodesReady(page, 1);
      await page.fill('input.target-input', '172.16.20.1');
      await page.click('button[type="submit"]');

      await page.waitForSelector('.probe-form-row button.btn-danger', 5000);
      await page.waitForFunction(`document.body.innerText.includes('探测进度：')`, 5000);
      await page.click('.probe-form-row button.btn-danger');
      releaseStream?.();

      await page.waitForFunction(`(document.querySelector('.trace-list')?.innerText || '').includes('已取消')`, 5000);
      const traceText = normText(await page.innerText('.trace-list'));
      assert.equal(traceText.includes('已取消'), true, `expected 已取消 in trace list, got ${traceText}`);
      assert.equal(traceText.includes('等待中'), false, `unexpected 等待中 after cancel: ${traceText}`);
      assert.equal(traceText.includes('探测中'), false, `unexpected 探测中 after cancel: ${traceText}`);
      const bodyText = normText(await page.innerText('.container'));
      const m = bodyText.match(/探测进度：\s*(\d+)\s*\/\s*(\d+)/);
      assert.ok(m && Number(m[2]) >= 1 && Number(m[1]) === Number(m[2]), `expected completed === total after cancel, got ${bodyText}`);
      assertNoPageErrors(page, 'T2-F8-07');
    });
  });

  test('T2-F8-08: late Task 1 /cancel response does not overwrite newly started Task 2 snapshot', { timeout: 20000 }, async () => {
    await withPage(browser, async (page) => {
      let releaseStream;
      const streamHeld = new Promise((resolve) => {
        releaseStream = resolve;
      });
      let streamIntercepted = false;
      let releaseCancel;
      const cancelHeld = new Promise((resolve) => {
        releaseCancel = resolve;
      });
      let cancelIntercepted = false;
      let cancelResponseCount = 0;

      const offResp = page.cdp.on('Network.responseReceived', (params) => {
        if (params.response?.url && /\/api\/v1\/tasks\/[^/]+\/cancel$/.test(params.response.url)) {
          cancelResponseCount++;
        }
      });

      try {
        await page.interceptRequests(async (req) => {
          if (!streamIntercepted && req.url.includes('/api/v1/tasks/') && req.url.includes('/stream')) {
            streamIntercepted = true;
            await streamHeld;
          } else if (!cancelIntercepted && req.method === 'POST' && /\/api\/v1\/tasks\/[^/]+\/cancel$/.test(req.url)) {
            cancelIntercepted = true;
            await cancelHeld;
          }
          return false;
        });

        await page.goto(`${BASE_URL}/traceroute`);
        await waitForNodesReady(page, 1);

        // Start Task 1 (172.16.20.1)
        await page.fill('input.target-input', '172.16.20.1');
        await page.click('button[type="submit"]');
        await page.waitForFunction(`document.querySelector('.progress-target')?.textContent?.trim() === '172.16.20.1'`, 8000);
        await page.waitForSelector('.probe-form-row button.btn-danger', 5000);

        // Cancel Task 1 (held in-flight) and immediately start Task 2 (172.16.20.2)
        await page.click('.probe-form-row button.btn-danger');
        releaseStream?.();
        const dCancel = Date.now() + 5000;
        while (!cancelIntercepted && Date.now() < dCancel) {
          await sleep(20);
        }
        assert.equal(cancelIntercepted, true, 'expected Task 1 /cancel request to be intercepted');

        await page.fill('input.target-input', '172.16.20.2');
        await page.click('button[type="submit"]');
        await page.waitForFunction(`document.querySelector('.progress-target')?.textContent?.trim() === '172.16.20.2'`, 8000);

        // Release Task 1 /cancel and verify Task 2 snapshot is not overwritten
        releaseCancel();
        const dResp = Date.now() + 5000;
        while (cancelResponseCount < 1 && Date.now() < dResp) {
          await sleep(25);
        }
        assert.ok(cancelResponseCount >= 1, 'expected Task 1 /cancel HTTP response');
        await sleep(150);

        const activeTarget = normText(await page.textContent('.progress-target'));
        assert.equal(activeTarget, '172.16.20.2', `late Task 1 /cancel overwrote Task 2 target: ${activeTarget}`);

        // Clean up Task 2 if still running
        await page.clearInterception();
        if ((await page.queryCount('.probe-form-row button.btn-danger')) > 0) {
          await page.click('.probe-form-row button.btn-danger');
        }
        assertNoPageErrors(page, 'T2-F8-08');
      } finally {
        releaseStream?.();
        releaseCancel?.();
        offResp();
      }
    });
  });
});

describe('Tier 2 UI — F10 Boundaries', () => {
  test('T2-F10-07: uppercase HTTP:// target completes 200 成功 without DNS lookup failure', async () => {
    await withPage(browser, async (page) => {
      await page.goto(`${BASE_URL}/http`);
      await waitForNodesReady(page, 1);
      const upperTarget = `${HTTP_BASE_URL.replace(/^http:\/\//i, 'HTTP://')}/ok`;
      await page.fill('input.target-input', upperTarget);
      await page.click('button[type="submit"]');
      await page.waitForFunction(`(document.querySelector('.data-table')?.innerText || '').includes('200')`, 10000);
      const rowText = normText(await page.innerText('.data-table tbody'));
      assert.equal(rowText.includes('成功'), true, `expected 成功 for uppercase HTTP://, got ${rowText}`);
      assert.equal(rowText.includes('域名无法解析'), false, `uppercase HTTP:// failed DNS lookup: ${rowText}`);
      assertNoPageErrors(page, 'T2-F10-07');
    });
  });
});

describe('Tier 2 UI — F12 Boundaries', () => {
  test('T2-F12-05: invalid DNS server inputs open ErrorModal (zero 201 tasks), close cleanly, and recover', async () => {
    await withPage(browser, async (page) => {
      const createdResponses = [];
      const offResp = page.cdp.on('Network.responseReceived', (params) => {
        if (params.response?.url?.endsWith('/api/v1/tasks') && params.response.status === 201) {
          createdResponses.push(params.response);
        }
      });
      try {
        await page.goto(`${BASE_URL}/dns`);
        await waitForNodesReady(page, 1);
        await page.fill('input.target-input', 'example.dn11');

        for (const badServer of [
          'dns.google',
          '172.16.255.53:53',
          '::1',
          '::ffff:127.0.0.1',
          '0172.016.255.053',
          '127.0.0.1 8.8.8.8',
          '172.16.0.0/12',
          '999.1.1.1',
        ]) {
          await page.fill('.probe-form-row input[type="text"]:not(.target-input)', badServer);
          await page.click('button[type="submit"]');
          await page.waitForSelector('.err-modal-card', 5000);
          const modalText = normText(await page.innerText('.err-modal-card'));
          assert.ok(modalText.length > 0, `expected non-empty ErrorModal text for ${badServer}`);
          assert.match(
            modalText,
            /DNS|IPv4|格式|服务器|合法/i,
            `expected DNS IPv4 validation message in ErrorModal for ${badServer}, got: ${modalText}`
          );
          await page.click('.err-modal-footer button');
          await page.waitForFunction(`document.querySelector('.err-modal-card') === null`, 5000);
        }
        assert.equal(createdResponses.length, 0, `expected zero 201 tasks for invalid dns_server, got ${createdResponses.length}`);

        // Recover with empty dns_server
        page.clearCapturedRequests();
        await page.fill('.probe-form-row input[type="text"]:not(.target-input)', '');
        await page.click('button[type="submit"]');
        await page.waitForFunction(`document.body.innerText.includes('探测进度：')`, 8000);
        await page.waitForFunction(`!document.querySelector('button[type="submit"]').disabled`, 10000);

        // Recover with valid IPv4 dns_server
        page.clearCapturedRequests();
        await page.fill('.probe-form-row input[type="text"]:not(.target-input)', '127.0.0.1');
        await page.click('button[type="submit"]');
        const deadline = Date.now() + 5000;
        while (Date.now() < deadline) {
          if (page.capturedRequests.some((r) => r.method === 'POST' && r.url.endsWith('/api/v1/tasks') && r.postData?.includes('127.0.0.1'))) {
            break;
          }
          await sleep(30);
        }
        await page.waitForFunction(`!document.querySelector('button[type="submit"]').disabled && document.body.innerText.includes('探测进度：')`, 12000);
        assertNoPageErrors(page, 'T2-F12-05');
      } finally {
        offResp();
      }
    });
  });

  test('T2-F12-06: TargetPolicy rejects outside-allowlist and denied DNS server IPs via ErrorModal, then recovers', async () => {
    assert.ok(POLICY_URL, 'DOG_E2E_POLICY_URL must be set');
    await withPage(browser, async (page) => {
      await page.goto(`${POLICY_URL}/dns`);
      await waitForNodesReady(page, 1);
      await page.fill('input.target-input', 'example.dn11');

      for (const blockedIP of ['8.8.8.8', '172.16.255.99']) {
        await page.fill('.probe-form-row input[type="text"]:not(.target-input)', blockedIP);
        await page.click('button[type="submit"]');
        await page.waitForSelector('.err-modal-card', 8000);
        const modalTitle = normText(await page.textContent('.err-modal-title'));
        assert.equal(modalTitle, 'DNS 服务器受访问策略限制', `unexpected ErrorModal title for ${blockedIP}: ${modalTitle}`);
        const modalText = normText(await page.innerText('.err-modal-card'));
        assert.match(
          modalText,
          /DNS 服务器受访问策略限制.*(不在全局允许的测试范围内|命中全局禁止规则)/,
          `expected TargetPolicy rejection message for ${blockedIP}, got: ${modalText}`
        );
        await page.click('.err-modal-footer button');
        await page.waitForFunction(`document.querySelector('.err-modal-card') === null`, 5000);
      }

      // Recover with allowlisted DNS server
      await page.fill('.probe-form-row input[type="text"]:not(.target-input)', '172.16.255.53');
      await page.click('button[type="submit"]');
      await page.waitForFunction(`document.body.innerText.includes('探测进度：')`, 8000);
      await page.waitForFunction(`(document.body.innerText || '').includes('1 / 1')`, 15000);
      assert.equal(await page.queryCount('.err-modal-card'), 0);
      assertNoPageErrors(page, 'T2-F12-06');
    });
  });
});
