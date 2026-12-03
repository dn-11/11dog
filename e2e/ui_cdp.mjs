import { spawn } from 'node:child_process';
import fs from 'node:fs';
import net from 'node:net';
import os from 'node:os';
import path from 'node:path';

export function resolveBrowserBin() {
  const envBin = process.env.DOG_E2E_BROWSER_BIN?.trim();
  if (envBin) {
    if (!fs.existsSync(envBin)) {
      throw new Error(`DOG_E2E_BROWSER_BIN does not exist: ${envBin}`);
    }
    return envBin;
  }

  const candidates =
    process.platform === 'win32'
      ? [
          'C:\\Program Files (x86)\\Microsoft\\Edge\\Application\\msedge.exe',
          'C:\\Program Files\\Microsoft\\Edge\\Application\\msedge.exe',
        ]
      : [
          '/usr/bin/microsoft-edge',
          '/usr/bin/google-chrome',
          '/usr/bin/chromium',
          '/usr/bin/chromium-browser',
        ];

  for (const p of candidates) {
    if (fs.existsSync(p)) return p;
  }
  throw new Error(
    `Headless browser binary not found (checked: ${candidates.join(', ')}; set DOG_E2E_BROWSER_BIN)`
  );
}

async function allocateFreePort() {
  return await new Promise((resolve, reject) => {
    const srv = net.createServer();
    srv.unref();
    srv.on('error', reject);
    srv.listen(0, '127.0.0.1', () => {
      const addr = srv.address();
      const port = typeof addr === 'object' && addr ? addr.port : 0;
      srv.close((err) => (err ? reject(err) : resolve(port)));
    });
  });
}

async function sleep(ms) {
  return await new Promise((r) => setTimeout(r, ms));
}

function removeDirRobust(dirPath) {
  if (!dirPath) return;
  for (let i = 0; i < 6; i++) {
    try {
      fs.rmSync(dirPath, { recursive: true, force: true });
      return;
    } catch {
      // On Windows Edge may briefly hold lockfiles right after exit.
      const waitUntil = Date.now() + 120;
      while (Date.now() < waitUntil) {
        // brief spin
      }
    }
  }
}

class CDPSession {
  constructor(wsUrl) {
    this.wsUrl = wsUrl;
    this.ws = null;
    this.nextId = 1;
    this.pending = new Map();
    this.listeners = new Map();
    this.closed = false;
  }

  async connect() {
    await new Promise((resolve, reject) => {
      const ws = new WebSocket(this.wsUrl);
      this.ws = ws;
      const timer = setTimeout(() => {
        reject(new Error(`CDP WebSocket connect timeout: ${this.wsUrl}`));
      }, 10000);

      ws.addEventListener('open', () => {
        clearTimeout(timer);
        resolve();
      });
      ws.addEventListener('error', (ev) => {
        clearTimeout(timer);
        reject(new Error(`CDP WebSocket error: ${ev?.message || 'unknown'}`));
      });
      ws.addEventListener('close', () => {
        this.closed = true;
        for (const [, p] of this.pending) {
          p.reject(new Error('CDP WebSocket closed'));
        }
        this.pending.clear();
      });
      ws.addEventListener('message', (ev) => {
        let msg;
        try {
          msg = JSON.parse(String(ev.data));
        } catch {
          return;
        }
        if (msg.id !== undefined) {
          const entry = this.pending.get(msg.id);
          if (entry) {
            this.pending.delete(msg.id);
            if (msg.error) {
              entry.reject(new Error(`CDP ${entry.method}: ${msg.error.message} (${msg.error.code})`));
            } else {
              entry.resolve(msg.result ?? {});
            }
          }
          return;
        }
        if (msg.method) {
          const list = this.listeners.get(msg.method);
          if (list) {
            for (const fn of [...list]) {
              try {
                fn(msg.params ?? {});
              } catch {
                // ignore listener errors
              }
            }
          }
        }
      });
    });
  }

  on(method, fn) {
    if (!this.listeners.has(method)) {
      this.listeners.set(method, new Set());
    }
    this.listeners.get(method).add(fn);
    return () => {
      this.listeners.get(method)?.delete(fn);
    };
  }

  async send(method, params = {}, timeoutMs = 15000) {
    if (!this.ws || this.closed) {
      throw new Error(`CDP session closed before sending ${method}`);
    }
    const id = this.nextId++;
    return await new Promise((resolve, reject) => {
      const timer = setTimeout(() => {
        this.pending.delete(id);
        reject(new Error(`CDP ${method} timed out after ${timeoutMs}ms`));
      }, timeoutMs);

      this.pending.set(id, {
        method,
        resolve: (res) => {
          clearTimeout(timer);
          resolve(res);
        },
        reject: (err) => {
          clearTimeout(timer);
          reject(err);
        },
      });

      this.ws.send(JSON.stringify({ id, method, params }));
    });
  }

  close() {
    if (this.ws && !this.closed) {
      this.closed = true;
      try {
        this.ws.close();
      } catch {
        // ignore
      }
    }
  }
}

export class EdgePage {
  constructor(browser, targetId, browserContextId, cdp, downloadDir) {
    this.browser = browser;
    this.targetId = targetId;
    this.browserContextId = browserContextId;
    this.cdp = cdp;
    this.downloadDir = downloadDir;
    this.consoleErrors = [];
    this.pageErrors = [];
    this.capturedRequests = [];
    this._fetchHandler = null;
    this._fetchEnabled = false;
    this._downloads = new Map();
    this._downloadWaiters = [];
  }

  async init() {
    this.cdp.on('Runtime.consoleAPICalled', (params) => {
      if (params.type === 'error') {
        const text = (params.args || []).map((a) => a.value ?? a.description ?? '').join(' ');
        this.consoleErrors.push(text);
      }
    });
    this.cdp.on('Runtime.exceptionThrown', (params) => {
      const details = params.exceptionDetails || {};
      const msg = details.exception?.description || details.text || 'uncaught exception';
      this.pageErrors.push(msg);
    });
    this.cdp.on('Network.requestWillBeSent', (params) => {
      const req = params.request || {};
      this.capturedRequests.push({
        requestId: params.requestId,
        url: req.url,
        method: req.method,
        postData: req.postData ?? null,
        ts: Date.now(),
      });
    });
    this.cdp.on('Browser.downloadWillBegin', (params) => {
      this._downloads.set(params.guid, {
        guid: params.guid,
        suggestedFilename: params.suggestedFilename,
        state: 'inProgress',
      });
    });
    this.cdp.on('Browser.downloadProgress', (params) => {
      const rec = this._downloads.get(params.guid) || { guid: params.guid };
      rec.state = params.state;
      this._downloads.set(params.guid, rec);
      if (params.state === 'completed' || params.state === 'canceled') {
        for (const w of [...this._downloadWaiters]) {
          w(rec);
        }
      }
    });
    this.cdp.on('Fetch.requestPaused', async (params) => {
      const { requestId, request } = params;
      if (this._fetchHandler) {
        try {
          const handled = await this._fetchHandler({
            requestId,
            url: request.url,
            method: request.method,
            headers: request.headers || {},
            postData: request.postData ?? null,
            continueRequest: () => this.cdp.send('Fetch.continueRequest', { requestId }).catch(() => {}),
            failRequest: (errorReason = 'Failed') =>
              this.cdp.send('Fetch.failRequest', { requestId, errorReason }).catch(() => {}),
            fulfillRequest: ({ status = 200, headers = {}, body = '' }) => {
              const responseHeaders = Object.entries(headers).map(([name, value]) => ({
                name,
                value: String(value),
              }));
              return this.cdp
                .send('Fetch.fulfillRequest', {
                  requestId,
                  responseCode: status,
                  responseHeaders,
                  body: Buffer.from(body, 'utf8').toString('base64'),
                })
                .catch(() => {});
            },
          });
          if (handled === true) return;
        } catch {
          // fall through to continue
        }
      }
      await this.cdp.send('Fetch.continueRequest', { requestId }).catch(() => {});
    });

    await this.cdp.send('Page.enable');
    await this.cdp.send('Runtime.enable');
    await this.cdp.send('Network.enable');
    await this.cdp.send('Browser.setDownloadBehavior', {
      behavior: 'allowAndName',
      browserContextId: this.browserContextId,
      downloadPath: this.downloadDir,
      eventsEnabled: true,
    });
  }

  clearCapturedRequests() {
    this.capturedRequests.length = 0;
  }

  clearErrors() {
    this.consoleErrors.length = 0;
    this.pageErrors.length = 0;
  }

  async interceptRequests(handler, urlPattern = '*/api/v1/*') {
    this._fetchHandler = handler;
    if (!this._fetchEnabled) {
      await this.cdp.send('Fetch.enable', {
        patterns: [{ urlPattern, requestStage: 'Request' }],
      });
      this._fetchEnabled = true;
    }
  }

  async clearInterception() {
    this._fetchHandler = null;
    if (this._fetchEnabled) {
      await this.cdp.send('Fetch.disable').catch(() => {});
      this._fetchEnabled = false;
    }
  }

  async setViewport(width, height) {
    await this.cdp.send('Emulation.setDeviceMetricsOverride', {
      width,
      height,
      deviceScaleFactor: 1,
      mobile: width < 600,
    });
  }

  async evaluate(expr) {
    const res = await this.cdp.send('Runtime.evaluate', {
      expression: expr,
      returnByValue: true,
      awaitPromise: true,
    });
    if (res.exceptionDetails) {
      const msg = res.exceptionDetails.exception?.description || res.exceptionDetails.text || 'evaluate exception';
      throw new Error(`Page evaluate error: ${msg}`);
    }
    return res.result?.value;
  }

  async goto(url, waitReadySelector = '.top-nav') {
    const loadPromise = new Promise((resolve) => {
      let off;
      const timer = setTimeout(() => {
        off?.();
        resolve();
      }, 10000);
      off = this.cdp.on('Page.loadEventFired', () => {
        clearTimeout(timer);
        off();
        resolve();
      });
    });
    await this.cdp.send('Page.navigate', { url });
    await loadPromise;
    await this.waitForFunction(() => document.readyState === 'complete', 10000);
    if (waitReadySelector) {
      await this.waitForSelector(waitReadySelector, 10000);
    }
  }

  async waitForSelector(selector, timeoutMs = 10000) {
    const selJson = JSON.stringify(selector);
    await this.waitForFunction(
      `(() => {
        const el = document.querySelector(${selJson});
        if (!el) return false;
        const s = getComputedStyle(el);
        return s.display !== 'none' && s.visibility !== 'hidden';
      })()`,
      timeoutMs,
      `waitForSelector(${selector})`
    );
  }

  async waitForFunction(fnOrExpr, timeoutMs = 10000, label = 'waitForFunction') {
    const expr =
      typeof fnOrExpr === 'function' ? `(${fnOrExpr.toString()})()` : `Boolean(${fnOrExpr})`;
    const deadline = Date.now() + timeoutMs;
    while (Date.now() < deadline) {
      const ok = await this.evaluate(expr);
      if (ok) return ok;
      await sleep(60);
    }
    throw new Error(`Timed out after ${timeoutMs}ms waiting for ${label}`);
  }

  async queryCount(selector) {
    return await this.evaluate(`document.querySelectorAll(${JSON.stringify(selector)}).length`);
  }

  async textContent(selector) {
    return await this.evaluate(`(() => {
      const el = document.querySelector(${JSON.stringify(selector)});
      return el ? el.textContent : null;
    })()`);
  }

  async innerText(selector) {
    return await this.evaluate(`(() => {
      const el = document.querySelector(${JSON.stringify(selector)});
      return el ? el.innerText : null;
    })()`);
  }

  async getAttribute(selector, attr) {
    return await this.evaluate(`(() => {
      const el = document.querySelector(${JSON.stringify(selector)});
      return el ? el.getAttribute(${JSON.stringify(attr)}) : null;
    })()`);
  }

  async isDisabled(selector) {
    return await this.evaluate(`(() => {
      const el = document.querySelector(${JSON.stringify(selector)});
      return el ? Boolean(el.disabled) : null;
    })()`);
  }

  async fill(selector, value) {
    await this.waitForSelector(selector, 8000);
    const ok = await this.evaluate(`(() => {
      const el = document.querySelector(${JSON.stringify(selector)});
      if (!el) return false;
      el.focus();
      const proto = el.tagName === 'TEXTAREA' ? HTMLTextAreaElement.prototype : HTMLInputElement.prototype;
      const setter = Object.getOwnPropertyDescriptor(proto, 'value')?.set;
      if (setter) setter.call(el, ${JSON.stringify(String(value))});
      else el.value = ${JSON.stringify(String(value))};
      el.dispatchEvent(new Event('input', { bubbles: true }));
      el.dispatchEvent(new Event('change', { bubbles: true }));
      return true;
    })()`);
    if (!ok) throw new Error(`fill: selector not found: ${selector}`);
  }

  async selectOption(selector, value) {
    await this.waitForSelector(selector, 8000);
    const ok = await this.evaluate(`(() => {
      const el = document.querySelector(${JSON.stringify(selector)});
      if (!el) return false;
      const setter = Object.getOwnPropertyDescriptor(HTMLSelectElement.prototype, 'value')?.set;
      if (setter) setter.call(el, ${JSON.stringify(String(value))});
      else el.value = ${JSON.stringify(String(value))};
      el.dispatchEvent(new Event('input', { bubbles: true }));
      el.dispatchEvent(new Event('change', { bubbles: true }));
      return true;
    })()`);
    if (!ok) throw new Error(`selectOption: selector not found: ${selector}`);
  }

  async click(selector) {
    await this.waitForSelector(selector, 8000);
    const ok = await this.evaluate(`(() => {
      const el = document.querySelector(${JSON.stringify(selector)});
      if (!el || el.disabled) return false;
      el.scrollIntoView({ block: 'center' });
      el.click();
      return true;
    })()`);
    if (!ok) throw new Error(`click: element missing or disabled: ${selector}`);
  }

  async clickByText(selector, textMatch) {
    const ok = await this.evaluate(`(() => {
      const els = Array.from(document.querySelectorAll(${JSON.stringify(selector)}));
      const match = els.find((el) => {
        const s = getComputedStyle(el);
        return s.display !== 'none' && s.visibility !== 'hidden' && (el.textContent || '').includes(${JSON.stringify(textMatch)});
      });
      if (!match || match.disabled) return false;
      match.scrollIntoView({ block: 'center' });
      match.click();
      return true;
    })()`);
    if (!ok) throw new Error(`clickByText: "${textMatch}" not found or disabled in ${selector}`);
  }

  async pressKey(key) {
    const codeMap = {
      Escape: { key: 'Escape', code: 'Escape', windowsVirtualKeyCode: 27 },
      Enter: { key: 'Enter', code: 'Enter', windowsVirtualKeyCode: 13 },
    };
    const info = codeMap[key] || { key, code: key, windowsVirtualKeyCode: 0 };
    await this.cdp.send('Input.dispatchKeyEvent', {
      type: 'keyDown',
      key: info.key,
      code: info.code,
      windowsVirtualKeyCode: info.windowsVirtualKeyCode,
    });
    await this.cdp.send('Input.dispatchKeyEvent', {
      type: 'keyUp',
      key: info.key,
      code: info.code,
      windowsVirtualKeyCode: info.windowsVirtualKeyCode,
    });
  }

  async waitForDownload(actionFn, timeoutMs = 10000) {
    const prevGuids = new Set(this._downloads.keys());
    const waiterPromise = new Promise((resolve, reject) => {
      const timer = setTimeout(() => {
        this._downloadWaiters = this._downloadWaiters.filter((w) => w !== onDone);
        reject(new Error(`Timed out waiting for download after ${timeoutMs}ms`));
      }, timeoutMs);
      const onDone = (rec) => {
        if (prevGuids.has(rec.guid)) return;
        if (rec.state === 'completed') {
          clearTimeout(timer);
          this._downloadWaiters = this._downloadWaiters.filter((w) => w !== onDone);
          resolve(rec);
        } else if (rec.state === 'canceled') {
          clearTimeout(timer);
          this._downloadWaiters = this._downloadWaiters.filter((w) => w !== onDone);
          reject(new Error(`Download canceled: ${rec.suggestedFilename}`));
        }
      };
      this._downloadWaiters.push(onDone);
    });
    await actionFn();
    const rec = await waiterPromise;
    const filePath = path.join(this.downloadDir, rec.guid);
    const content = fs.readFileSync(filePath, 'utf8');
    return { filename: rec.suggestedFilename, content };
  }

  async close() {
    await this.clearInterception();
    this.cdp.close();
    await this.browser.closeContext(this.targetId, this.browserContextId);
  }
}

export class EdgeBrowser {
  constructor() {
    this.proc = null;
    this.port = 0;
    this.userDataDir = '';
    this.downloadDir = '';
    this.browserCdp = null;
    this._exitHandler = null;
  }

  async launch() {
    const bin = resolveBrowserBin();
    this.port = await allocateFreePort();
    const tmpBase = process.env.DOG_E2E_TMP_DIR?.trim() || os.tmpdir();
    fs.mkdirSync(tmpBase, { recursive: true });
    this.userDataDir = fs.mkdtempSync(path.join(tmpBase, 'edge-profile-'));
    this.downloadDir = fs.mkdtempSync(path.join(tmpBase, 'edge-dl-'));

    const args = [
      '--headless=new',
      '--disable-gpu',
      '--no-first-run',
      '--no-default-browser-check',
      '--disable-extensions',
      '--disable-background-networking',
      '--disable-sync',
      `--remote-debugging-port=${this.port}`,
      `--user-data-dir=${this.userDataDir}`,
      'about:blank',
    ];

    this.proc = spawn(bin, args, {
      stdio: 'ignore',
      windowsHide: true,
    });

    this._exitHandler = () => {
      try {
        this.proc?.kill('SIGKILL');
      } catch {
        // ignore
      }
      removeDirRobust(this.userDataDir);
      removeDirRobust(this.downloadDir);
    };
    process.on('exit', this._exitHandler);

    const versionUrl = `http://127.0.0.1:${this.port}/json/version`;
    const deadline = Date.now() + 12000;
    let wsBrowserUrl = '';
    while (Date.now() < deadline) {
      try {
        const res = await fetch(versionUrl);
        if (res.ok) {
          const data = await res.json();
          if (data.webSocketDebuggerUrl) {
            wsBrowserUrl = data.webSocketDebuggerUrl;
            break;
          }
        }
      } catch {
        // waiting for Edge CDP
      }
      await sleep(100);
    }
    if (!wsBrowserUrl) {
      await this.close();
      throw new Error('Timed out waiting for headless Edge CDP endpoint');
    }

    this.browserCdp = new CDPSession(wsBrowserUrl);
    await this.browserCdp.connect();
  }

  async newPage() {
    const { browserContextId } = await this.browserCdp.send('Target.createBrowserContext', {
      disposeOnDetach: true,
    });
    const { targetId } = await this.browserCdp.send('Target.createTarget', {
      url: 'about:blank',
      browserContextId,
    });
    const pageWsUrl = `ws://127.0.0.1:${this.port}/devtools/page/${targetId}`;
    const pageCdp = new CDPSession(pageWsUrl);
    await pageCdp.connect();
    const page = new EdgePage(this, targetId, browserContextId, pageCdp, this.downloadDir);
    await page.init();
    return page;
  }

  async closeContext(targetId, browserContextId) {
    if (!this.browserCdp || this.browserCdp.closed) return;
    await this.browserCdp.send('Target.closeTarget', { targetId }).catch(() => {});
    if (browserContextId) {
      await this.browserCdp.send('Target.disposeBrowserContext', { browserContextId }).catch(() => {});
    }
  }

  async close() {
    if (this._exitHandler) {
      process.off('exit', this._exitHandler);
      this._exitHandler = null;
    }
    if (this.browserCdp) {
      await this.browserCdp.send('Browser.close').catch(() => {});
      this.browserCdp.close();
      this.browserCdp = null;
    }
    if (this.proc) {
      const p = this.proc;
      this.proc = null;
      await new Promise((resolve) => {
        const timer = setTimeout(() => {
          try {
            p.kill('SIGKILL');
          } catch {
            // ignore
          }
          resolve();
        }, 2000);
        p.once('exit', () => {
          clearTimeout(timer);
          resolve();
        });
        try {
          p.kill();
        } catch {
          clearTimeout(timer);
          resolve();
        }
      });
    }
    removeDirRobust(this.userDataDir);
    removeDirRobust(this.downloadDir);
  }
}

export async function withPage(browser, fn) {
  const page = await browser.newPage();
  try {
    return await fn(page);
  } finally {
    await page.close();
  }
}

export { sleep };
