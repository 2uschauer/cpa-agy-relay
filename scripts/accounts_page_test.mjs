import assert from 'node:assert/strict';
import { readFileSync } from 'node:fs';
import test from 'node:test';
import { runInNewContext } from 'node:vm';

const html = readFileSync(new URL('../internal/plugin/accounts_page.html', import.meta.url), 'utf8');
const script = html.replace('__PROVIDER_JSON__', '"agy-relay"').replace('__PLUGIN_ID_JSON__', '"cpa-agy-relay"')
  .match(/<script>([\s\S]*?)<\/script>/)[1];
const origin = 'http://localhost:8317';
const host = new URL(origin).host;
const userAgent = 'test-browser';
const managementKey = 'fixture-management-key';
const registry = '/v8/management/plugins';
const route = '/v8/management/plugin-routes/cpa-agy-relay/agy-relay';
const generation = 871234567890;
const digest = 'a'.repeat(64);

function pluginList(fields = {}) {
  const plugin = {id:'cpa-agy-relay', registered:true, effective_enabled:true, fused:false,
    runtime_generation:generation, artifact_sha256:digest, ...fields};
  return {ok:true, json:async () => ({plugins:[{id:'other',runtime_generation:1}, plugin]})};
}

function rememberedLogin(version, apiBase) {
  const json = JSON.stringify({ state: { apiBase, managementKey, rememberPassword: true }, version: 0 });
  const suffix = version === 1 ? `|${userAgent}` : '';
  const salt = Buffer.from(`cli-proxy-api-webui::secure-storage|${host}${suffix}`);
  const bytes = Buffer.from(json);
  for (let i = 0; i < bytes.length; i++) bytes[i] ^= salt[i % salt.length];
  return `enc::v${version}::${bytes.toString('base64')}`;
}

function pageElements() {
  const elements = new Map();
  const makeEl = (id = '') => {
    const classes = new Set();
    const listeners = new Map();
    return {
      id,
      value: '',
      href: '',
      textContent: '',
      disabled: false,
      checked: false,
      open: false,
      className: '',
      classList: {
        add: (...names) => names.forEach((n) => classes.add(n)),
        remove: (...names) => names.forEach((n) => classes.delete(n)),
        toggle: (name, force) => (force === undefined ? (classes.has(name) ? classes.delete(name) : classes.add(name)) : (force ? classes.add(name) : classes.delete(name))),
        contains: (name) => classes.has(name),
      },
      addEventListener: (type, fn) => {
        if (!listeners.has(type)) listeners.set(type, []);
        listeners.get(type).push(fn);
      },
      dispatch: async (type, ev = { preventDefault() {} }) => {
        for (const fn of listeners.get(type) || []) await fn(ev);
      },
      removeAttribute(attr) { if (attr === 'href') this.href = ''; },
      setAttribute() {},
      style: {},
      children: [],
      replaceChildren(...nodes) { this.children = nodes; },
      append(...nodes) { this.children.push(...nodes); },
      focus() {},
      select() {},
      showModal() { this.open = true; },
      close(value) { this.open = false; this.returnValue = value; },
    };
  };
  const getElementById = (id) => {
    if (!elements.has(id)) elements.set(id, makeEl(id));
    return elements.get(id);
  };
  return { getElementById, makeEl };
}

function failure(status, error) {
  return {ok:false, status, json:async () => ({error, message:'CPA rejected the request'})};
}

async function managementPage(respond, {login = rememberedLogin(2, origin), language = 'en'} = {}) {
  const requests = [];
  const {getElementById: get, makeEl} = pageElements();
  const window = {addEventListener() {}};
  window.parent = window;
  runInNewContext(script, {
    window, TextEncoder, TextDecoder, atob, URL, setTimeout, clearTimeout,
    document: {documentElement:{}, querySelectorAll:() => [], getElementById:get, createElement:() => makeEl()},
    location: {host, origin}, navigator: {userAgent, language},
    localStorage: {getItem:key => key === 'cli-proxy-auth' ? login : null},
    fetch: async (url, req) => {
      const {method, headers, body} = req;
      requests.push({url, method, headers:{...headers}, body});
      const response = respond?.(url, req);
      if (response) return response;
      if (url === registry) return pluginList();
      const data = url.endsWith('/runtime') ? {source:'missing', installed:false, supported:true} :
        url.endsWith('/proxy') ? {enabled:false, state:'disabled'} : {accounts:[]};
      return {ok:true, json:async () => data};
    },
  });
  await new Promise(setImmediate);
  const click = async id => { await get(id).dispatch('click'); await new Promise(setImmediate); };
  return {requests, get, click};
}

for (const version of [1, 2]) {
  test(`reuses a same-origin CPAMC v${version} remembered login for v8 discovery and scoped reads`, async () => {
    const {requests} = await managementPage(null, {login:rememberedLogin(version, origin)});
    const auth = {Authorization:`Bearer ${managementKey}`};
    const scoped = {...auth, 'X-CPA-Plugin-Generation':String(generation), 'X-CPA-Plugin-SHA256':digest};
    assert.deepEqual(requests.map(r => [r.method, r.url, r.headers]), [
      ['GET', registry, auth],
      ['GET', route + '/accounts', scoped],
      ['GET', route + '/proxy', scoped],
      ['GET', route + '/runtime', scoped],
    ]);
  });
}

test('does not send a remembered key for a different origin', async () => {
  const {requests} = await managementPage(null, {login:rememberedLogin(2, 'http://127.0.0.1:8317')});
  assert.deepEqual(requests, []);
});

test('an older CPA shows the upgrade requirement, then a refresh can discover v8 without a digest', async () => {
  let upgraded = false;
  const {requests, get, click} = await managementPage(url => {
    if (url === registry) return pluginList({runtime_generation:upgraded ? 17 : undefined, artifact_sha256:undefined});
  }, {language:'zh-CN'});
  assert.deepEqual(requests.map(r => r.url), [registry]);
  assert.match(get('message').textContent, /v8\.1\.29/);
  assert.equal(get('addBtn').disabled, true);
  assert.equal(get('runtimePanel').classList.contains('hidden'), true);
  upgraded = true;
  await click('refreshBtn');
  assert.deepEqual(requests.slice(1).map(r => r.url), [
    registry, route + '/accounts?refresh=1', route + '/proxy', route + '/runtime',
  ]);
  for (const {headers} of requests.slice(2)) {
    assert.equal(headers['X-CPA-Plugin-Generation'], '17');
    assert.equal(headers['X-CPA-Plugin-SHA256'], undefined);
  }
  assert.equal(get('message').textContent, '');
  assert.equal(get('runtimePanel').classList.contains('hidden'), false);
});

test('failed discovery never sends a request to an unverified plugin', async () => {
  for (const response of [
    pluginList({id:'another'}), pluginList({fused:true}), pluginList({effective_enabled:false}),
    pluginList({runtime_generation:0}), pluginList({runtime_generation:Number.MAX_SAFE_INTEGER + 1}),
    pluginList({artifact_sha256:'corrupt'}), failure(500, 'plugin_discovery_failed'),
  ]) {
    const {requests, get} = await managementPage(() => response);
    assert.deepEqual(requests.map(r => r.url), [registry]);
    assert.ok(get('message').textContent);
  }
  const denied = await managementPage(() => failure(401, 'missing credentials'));
  assert.deepEqual(denied.requests.map(r => r.url), [registry]);
  assert.equal(denied.get('accessNote').classList.contains('hidden'), false);
  assert.equal(denied.get('refreshBtn').disabled, true);
});

test('concurrent stale reads share a single rediscovery and use the new identity', async () => {
  let count = 0;
  const {requests, get} = await managementPage((url, req) => {
    if (url === registry) return ++count === 1 ? pluginList() : pluginList({runtime_generation:27, artifact_sha256:'b'.repeat(64)});
    if (req.headers['X-CPA-Plugin-Generation'] === String(generation)) return failure(409, 'plugin_generation_mismatch');
  });
  assert.equal(count, 2);
  const reads = requests.filter(r => r.url !== registry);
  assert.equal(reads.length, 6);
  for (const path of ['/accounts','/proxy','/runtime']) {
    const pair = reads.filter(r => r.url === route + path);
    assert.deepEqual(pair.map(r => r.headers['X-CPA-Plugin-Generation']), [String(generation), '27']);
    assert.deepEqual(pair.map(r => r.headers['X-CPA-Plugin-SHA256']), [digest, 'b'.repeat(64)]);
  }
  assert.equal(get('message').textContent, '');
});

test('a second identity conflict stops the read without dropping the refresh query', async () => {
  const {requests, click, get} = await managementPage(url => {
    if (url.includes('?refresh=1')) return failure(409, 'plugin_artifact_mismatch');
  });
  await click('refreshBtn');
  const refresh = route + '/accounts?refresh=1';
  assert.deepEqual(requests.slice(4).map(r => r.url), [refresh, registry, refresh]);
  assert.match(get('message').textContent, /changed/);
});

test('a stale runtime write refreshes status, and only a new click can send another POST', async () => {
  let current = 1;
  const {requests, click, get} = await managementPage((url, req) => {
    if (url === registry) return pluginList({runtime_generation:current});
    if (req.method === 'POST') {
      current++;
      return failure(409, 'plugin_artifact_mismatch');
    }
  });
  await click('runtimeInstall');
  const runtime = route + '/runtime';
  assert.deepEqual(requests.slice(4).map(r => [r.method,r.url]), [['POST',runtime],['GET',registry],['GET',runtime]]);
  assert.equal(requests[4].body, '{"action":"install"}');
  assert.equal(requests[4].headers['X-CPA-Plugin-Generation'], '1');
  assert.equal(requests[6].headers['X-CPA-Plugin-Generation'], '2');
  assert.match(get('message').textContent, /changed/);
  await click('runtimeInstall');
  assert.deepEqual(requests.filter(r => r.method === 'POST').map(r => r.headers['X-CPA-Plugin-Generation']), ['1','2']);
});

test('refreshing accounts cannot authorize a CLI action against a different plugin instance', async () => {
  let current = 1;
  const {requests, click, get} = await managementPage((url, req) => {
    if (url === registry) return pluginList({runtime_generation:current});
    if (req.headers['X-CPA-Plugin-Generation'] !== String(current)) return failure(409, 'plugin_generation_mismatch');
  });
  current = 2;
  await click('refreshBtn');
  await click('runtimeInstall');
  assert.equal(requests.some(r => r.method === 'POST'), false);
  assert.equal(requests.at(-1).url, route + '/runtime');
  assert.match(get('message').textContent, /changed/);
  await click('runtimeInstall');
  const posts = requests.filter(r => r.method === 'POST');
  assert.equal(posts.length, 1);
  assert.equal(posts[0].headers['X-CPA-Plugin-Generation'], '2');
  assert.equal(get('message').textContent, '');
});

test('an ordinary CLI busy response only rechecks runtime status', async () => {
  const {requests, click} = await managementPage((url, req) => {
    if (req.method === 'POST') return {ok:false, status:409, json:async () => ({error:'busy'})};
  });
  await click('runtimeInstall');
  assert.deepEqual(requests.slice(4).map(r => [r.method,r.url]), [
    ['POST',route + '/runtime'], ['GET',route + '/runtime'],
  ]);
});

test('a stalled quota query cannot block the proxy switch or overwrite a newer route', async () => {
  const {getElementById: get, makeEl} = pageElements();
  const window = {addEventListener() {}};
  window.parent = window;
  const off = {enabled:false, state:'disabled'};
  const on = {enabled:true, state:'configured', protocol:'http', address:'proxy.example:8123'};
  let current = off, complete;
  const ok = data => ({ok:true, json:async () => data});
  runInNewContext(script, {
    window, TextEncoder, TextDecoder, atob, URL, setTimeout, clearTimeout,
    document: {documentElement:{}, getElementById:get, createElement: () => makeEl(), querySelectorAll: () => []},
    location: {host, origin}, navigator: {language:'en-US', userAgent},
    localStorage: {getItem: key => key === 'cli-proxy-auth' ? rememberedLogin(2, origin) : null},
    fetch: async (path, req) => {
      if (path === registry) return pluginList();
      if (path.endsWith('/proxy')) return ok(current);
      if (path.endsWith('/runtime')) return ok({source:'system', installed:true});
      if (path.endsWith('/accounts')) {
        if (current === off) return new Promise(resolve => { complete = () => resolve(ok({accounts:[], proxy:off})); });
        return ok({accounts:[], proxy:on});
      }
      assert.equal(req.method, 'PUT');
      current = on;
      return ok({});
    },
  });
  await new Promise(setImmediate);
  assert.equal(get('proxyStatus').textContent, 'Off');
  const toggle = get('proxyToggle');
  assert.equal(toggle.disabled, false);
  toggle.checked = true;
  await toggle.dispatch('change');
  await new Promise(setImmediate);
  complete();
  await new Promise(setImmediate);
  assert.equal(get('proxyStatus').textContent, 'Configured');
  assert.equal(toggle.checked, true);
  assert.equal(get('refreshBtn').disabled, false);
});

test('CPA proxy switch saves only the flag and waits for the running plugin', async () => {
  const {getElementById: get, makeEl} = pageElements();
  const window = {addEventListener() {}};
  window.parent = window;
  const writes = [];
  let current = {enabled:false, state:'disabled'};
  let pending, fail = false;
  runInNewContext(script, {
    window, TextEncoder, TextDecoder, atob, URL, clearTimeout, setTimeout: fn => setImmediate(fn),
    document: {documentElement:{}, getElementById:get, createElement: () => makeEl(), querySelectorAll: () => []},
    location: {host, origin}, navigator: {language:'zh-CN', userAgent},
    localStorage: {getItem: key => key === 'cli-proxy-auth' ? rememberedLogin(2, origin) : null},
    fetch: async (path, req) => {
      if (path === registry) return pluginList();
      assert.equal(req.headers.Authorization, 'Bearer ' + managementKey);
      const ok = data => ({ok:true, json:async () => data});
      if (path.startsWith(route + '/accounts')) return ok({accounts:[],proxy:current});
      if (path.endsWith('/runtime')) return ok({source:'system', installed:true});
      if (path === route + '/proxy') {
        if (pending) {
          const old = current;
          current = pending;
          pending = null;
          return ok(old);
        }
        return ok(current);
      }
      assert.equal(path, '/v8/management/config/plugins/configs/cpa-agy-relay/use_cpa_proxy');
      assert.equal(req.method, 'PUT');
      assert.equal(req.headers['X-CPA-Plugin-Generation'], undefined);
      assert.equal(req.headers['X-CPA-Plugin-SHA256'], undefined);
      assert.equal(req.headers['Content-Type'], 'application/json');
      writes.push(req.body);
      if (fail) return {ok:false,status:409,json:async()=>({error:'conflict'})};
      pending = JSON.parse(req.body)
        ? {enabled:true,state:'configured',protocol:'socks5',address:'host.docker.internal:7890'}
        : {enabled:false,state:'disabled'};
      return ok({status:'ok'});
    },
  });
  await new Promise(setImmediate);
  const toggle = get('proxyToggle');
  assert.equal(toggle.checked, false);
  toggle.checked = true;
  const changing = toggle.dispatch('change');
  assert.equal(toggle.disabled, true);
  await changing;
  assert.equal(toggle.checked, true);
  assert.equal(get('proxyStatus').textContent, '已配置');
  assert.match(get('proxyAddress').textContent, /SOCKS5.*host\.docker\.internal:7890/);
  fail = true;
  toggle.checked = false;
  await toggle.dispatch('change');
  assert.equal(toggle.checked, true);
  assert.match(get('message').textContent, /保存失败/);
  fail = false;
  toggle.checked = false;
  await toggle.dispatch('change');
  assert.equal(get('proxyStatus').textContent, '已关闭');
  assert.equal(get('proxyAddress').textContent, '');
  assert.deepEqual(writes, ['true','false','false']);
  current = {enabled:true,state:'missing'};
  await get('refreshBtn').dispatch('click');
  await new Promise(setImmediate);
  assert.equal(get('proxyStatus').textContent, '未配置');
  assert.equal(toggle.disabled, false);
  assert.equal(get('addBtn').disabled, true);
});

test('quota cards label history, expire open windows and recover on manual refresh', async () => {
  const { getElementById, makeEl } = pageElements();
  const window = { addEventListener() {} };
  window.parent = window;
  const requests = [];
  const checked = '2026-12-17T05:00:00Z';
  let now = Date.parse(checked) + 1000;
  const fiveHour = { window: '5h', remaining_fraction: 0.02, reset_time: '2026-12-17T10:00:00Z' };
  const weekly = { window: 'weekly', remaining_fraction: 0.64, reset_time: '2026-12-21T05:00:00Z' };
  const account = { email: 'test@example.com', signed_in: true, fetched_at: checked,
    groups: [{ name: 'Gemini Models', buckets: [fiveHour, weekly] }], error: 'EOF test@example.com' };
  let onExpiry;
  let failRequest = false;
  runInNewContext(script, {
    window, TextEncoder, TextDecoder, atob, URL,
    document: { documentElement: {}, querySelectorAll: () => [], getElementById, createElement: () => makeEl() },
    location: { host, origin }, navigator: { language: 'zh-CN', userAgent },
    localStorage: { getItem: key => key === 'cli-proxy-auth' ? rememberedLogin(2, origin) : null },
    Date: class extends Date { static now() { return now; } },
    setTimeout(fn, delay) { onExpiry = { fn, delay }; return 1; },
    clearTimeout() { onExpiry = null; },
    fetch: async path => {
      requests.push(path);
      if (path === registry) return pluginList();
      if (failRequest) throw new Error('offline');
      return { ok: true, json: async () => ({ accounts: [structuredClone(account)], tracking: true }) };
    },
  });
  await new Promise(setImmediate);
  function textOf(node) {
    return typeof node === 'string' ? node : node.children.map(textOf).join(' ');
  }
  const card = () => getElementById('accounts').children[0];
  const refresh = async () => {
    await getElementById('refreshBtn').dispatch('click');
    await new Promise(setImmediate);
    assert.equal(requests.at(-1), route + '/accounts?refresh=1');
  };
  const lastSuccess = new Date(checked).toLocaleString('zh-CN');
  assert.match(textOf(card()), /额度刷新失败.*上次成功查询/);
  assert.ok(textOf(card()).includes(lastSuccess));
  assert.match(textOf(card()), /2%.*64%/);
  assert.equal(onExpiry.delay, Date.parse(fiveHour.reset_time) - now);
  now += onExpiry.delay;
  onExpiry.fn();
  assert.match(textOf(card()), /5 小时.*已过期，额度未知.*64%/);
  assert.doesNotMatch(textOf(card()), /2%/);
  assert.deepEqual(requests, [registry, route + '/accounts', route + '/proxy', route + '/runtime']);
  const toggle = getElementById('privacyToggle');
  toggle.checked = true;
  await toggle.dispatch('change');
  assert.doesNotMatch(textOf(card()), /@|EOF/);
  assert.match(textOf(card()), /额度刷新失败/);

  account.groups = [];
  delete account.fetched_at;
  await refresh();
  assert.match(textOf(card()), /额度刷新失败/);
  assert.doesNotMatch(textOf(card()), /上次成功查询|%/);
  account.groups = [{ name: 'Gemini Models', buckets: [{ window: '5h', remaining_fraction: 1 }, weekly] }];
  account.fetched_at = new Date(now).toISOString();
  delete account.error;
  await refresh();
  assert.match(textOf(card()), /100%.*64%/);
  assert.doesNotMatch(textOf(card()), /失败|已过期|上次成功查询/);
  failRequest = true;
  await refresh();
  assert.match(textOf(card()), /额度刷新失败.*上次成功查询/);
});

test('shows and copies the raw sign-in URL and clears it on cancel', async () => {
  const signInUrl = 'https://accounts.google.com/o/oauth2/v2/auth?client_id=test&state=abc123';
  const { getElementById, makeEl } = pageElements();
  const copied = [];
  const window = { addEventListener() {} };
  window.parent = window;
  runInNewContext(script, {
    window, TextEncoder, TextDecoder, atob, URL, setTimeout, clearTimeout,
    document: { documentElement: {}, querySelectorAll: () => [], getElementById, createElement: () => makeEl(), createTextNode: (text) => text },
    location: { host, origin },
    navigator: {
      userAgent,
      clipboard: { writeText: async (text) => { copied.push(text); } },
    },
    localStorage: { getItem: (key) => (key === 'cli-proxy-auth' ? rememberedLogin(2, origin) : null) },
    fetch: async (url) => {
      if (url === registry) return pluginList();
      if (url === route + '/accounts') return { ok: true, json: async () => ({ accounts: [] }) };
      if (url === '/v8/management/oauth/auth-url?provider=agy-relay') {
        return { ok: true, json: async () => ({ url: signInUrl, state: 'st-1' }) };
      }
      if (url.startsWith('/v8/management/oauth/session?state=')) return { ok: true, json: async () => ({ ok: true }) };
      throw new Error(`unexpected fetch: ${url}`);
    },
  });
  await new Promise(setImmediate);

  await getElementById('addBtn').dispatch('click');
  assert.equal(getElementById('loginUrlInput').value, signInUrl);
  assert.equal(getElementById('loginLink').href, signInUrl);
  assert.equal(getElementById('loginUrlRow').classList.contains('hidden'), false);

  await getElementById('copyLoginUrlBtn').dispatch('click');
  assert.deepEqual(copied, [signInUrl]);
  assert.equal(getElementById('copyLoginUrlBtn').textContent, 'Copied');

  await getElementById('cancelBtn').dispatch('click');
  assert.equal(getElementById('loginUrlInput').value, '');
  assert.equal(getElementById('loginLink').href, '');
  assert.equal(getElementById('loginUrlRow').classList.contains('hidden'), true);
  assert.equal(getElementById('copyLoginUrlBtn').textContent, 'Copy URL');
});

test('ignores stale copy completion after cancel and restart', async () => {
  const urls = [
    'https://accounts.google.com/o/oauth2/v2/auth?client_id=test&state=first',
    'https://accounts.google.com/o/oauth2/v2/auth?client_id=test&state=second',
  ];
  let loginCall = 0;
  let resolveCopy;
  let execCommandCalls = 0;
  const { getElementById, makeEl } = pageElements();
  const window = { addEventListener() {} };
  window.parent = window;
  runInNewContext(script, {
    window, TextEncoder, TextDecoder, atob, URL, setTimeout, clearTimeout,
    document: {
      documentElement: {}, querySelectorAll: () => [], getElementById,
      createElement: () => makeEl(),
      createTextNode: (text) => text,
      execCommand: () => { execCommandCalls += 1; return true; },
    },
    location: { host, origin },
    navigator: {
      userAgent,
      clipboard: { writeText: () => new Promise((resolve) => { resolveCopy = resolve; }) },
    },
    localStorage: { getItem: (key) => (key === 'cli-proxy-auth' ? rememberedLogin(2, origin) : null) },
    fetch: async (url) => {
      if (url === registry) return pluginList();
      if (url === route + '/accounts') return { ok: true, json: async () => ({ accounts: [] }) };
      if (url === '/v8/management/oauth/auth-url?provider=agy-relay') {
        const nextUrl = urls[loginCall];
        loginCall += 1;
        return { ok: true, json: async () => ({ url: nextUrl, state: `st-${loginCall}` }) };
      }
      if (url.startsWith('/v8/management/oauth/session?state=')) return { ok: true, json: async () => ({ ok: true }) };
      throw new Error(`unexpected fetch: ${url}`);
    },
  });
  await new Promise(setImmediate);

  await getElementById('addBtn').dispatch('click');
  const pendingCopy = getElementById('copyLoginUrlBtn').dispatch('click');
  await getElementById('cancelBtn').dispatch('click');
  await getElementById('addBtn').dispatch('click');
  assert.equal(getElementById('loginUrlInput').value, urls[1]);
  assert.equal(getElementById('copyLoginUrlBtn').textContent, 'Copy URL');

  resolveCopy();
  await pendingCopy;
  assert.equal(getElementById('copyLoginUrlBtn').textContent, 'Copy URL');
  assert.equal(execCommandCalls, 0);
});

test('tracks the panel language while an OAuth form is open', async () => {
  const { getElementById, makeEl } = pageElements();
  const addButton = getElementById('addBtn');
  addButton.textContent = 'Add account';
  addButton.dataset = { zh: '添加账号' };
  const document = {
    documentElement: {}, getElementById, createElement: () => makeEl(),
    querySelectorAll: () => [addButton],
  };
  const panelRoot = { lang: 'zh-TW' };
  const window = { parent: { document: { documentElement: panelRoot } }, addEventListener() {} };
  let update;
  class MutationObserver {
    constructor(callback) { update = callback; }
    observe(target, options) {
      assert.equal(target, panelRoot);
      assert.deepEqual([...options.attributeFilter], ['lang']);
    }
  }
  const requests = [];
  const url = 'https://accounts.google.com/example';
  runInNewContext(script, {
    window, document, MutationObserver, URL, TextEncoder, TextDecoder, atob,
    location: { host, origin }, navigator: { language: 'en-US', userAgent },
    localStorage: { getItem: key => key === 'cli-proxy-auth' ? rememberedLogin(2, origin) : null },
    fetch: async path => {
      requests.push(path);
      if (path === registry) return pluginList();
      const data = path.endsWith('/accounts') ? { accounts: [] } : { url, state: 'st-1' };
      return { ok: true, json: async () => data };
    },
  });
  await new Promise(setImmediate);
  assert.equal(document.documentElement.lang, 'zh-CN');
  assert.equal(addButton.textContent, '添加账号');
  await addButton.dispatch('click');
  const code = getElementById('codeInput');
  code.value = 'partly-entered-code';

  for (const lang of ['en', 'zh-CN', 'ru']) {
    panelRoot.lang = lang;
    update();
    const chinese = lang === 'zh-CN';
    assert.equal(document.documentElement.lang, chinese ? 'zh-CN' : 'en');
    assert.equal(addButton.textContent, chinese ? '添加账号' : 'Add account');
    assert.equal(getElementById('addStatus').textContent, chinese ? '等待你完成登录。' : 'Waiting for you to sign in.');
    assert.equal(code.placeholder, chinese ? '授权码或回调地址' : 'Authorization code or callback URL');
    assert.equal(code.value, 'partly-entered-code');
    assert.equal(getElementById('loginUrlInput').value, url);
  }
  assert.deepEqual(requests, [registry, route + '/accounts', route + '/proxy', route + '/runtime', '/v8/management/oauth/auth-url?provider=agy-relay']);
});

async function runtimePage(initial, proxy = {enabled: false, state: 'disabled'}) {
  const {getElementById: get, makeEl} = pageElements();
  const window = {addEventListener() {}};
  window.parent = window;
  const actions = [], copied = [], timers = [];
  const state = {os:'linux', arch:'arm64', data_dir:'/agy-relay', mount:'mounted', source:'missing',
    installed:false, supported:true, path:'/agy-relay/bin/agy', ...initial};
  const response = data => ({ok:true, json:async () => structuredClone(data)});
  runInNewContext(script, {
    window, TextEncoder, TextDecoder, atob, URL,
    setTimeout: (fn, ms) => { timers.push({fn,ms}); return timers.length; }, clearTimeout() {},
    document: {documentElement:{}, getElementById:get, createElement: () => makeEl(), querySelectorAll: () => []},
    location: {host, origin}, navigator: {language:'zh-CN', userAgent, clipboard:{writeText: async value => copied.push(value)}},
    localStorage: {getItem: key => key === 'cli-proxy-auth' ? rememberedLogin(2, origin) : null},
    fetch: async (path, req) => {
      if (path === registry) return pluginList();
      assert.equal(req.headers.Authorization, 'Bearer ' + managementKey);
      if (path.endsWith('/proxy')) return response(proxy);
      if (path.endsWith('/accounts')) return response({accounts:[],proxy});
      assert.equal(path, route + '/runtime');
      assert.equal(req.headers['X-CPA-Plugin-Generation'], String(generation));
      assert.equal(req.headers['X-CPA-Plugin-SHA256'], digest);
      if (req.method === 'POST') {
        const body = JSON.parse(req.body);
        assert.deepEqual(Object.keys(body), ['action']);
        actions.push(body.action);
        Object.assign(state, {running:true, action:body.action, phase:'downloading', percent:42});
        return response(body);
      }
      assert.equal(req.method, 'GET');
      return response(state);
    },
  });
  const tick = async () => { await new Promise(setImmediate); };
  await tick();
  const click = async id => { await get(id).dispatch('click'); await tick(); };
  return {get, click, state, actions, copied, timers, tick};
}

test('a missing container mount offers a one-line Compose fix, retry and temporary dismissal', async () => {
  const {get, click, state, actions, copied} = await runtimePage({mount:'unmounted'});
  assert.equal(get('runtimePanel').classList.contains('hidden'), false);
  assert.equal(get('mountWarning').classList.contains('hidden'), false);
  assert.match(get('mountReason').textContent, /重建/);
  await click('copyMount');
  assert.deepEqual(copied, ['- ./agy-relay:/agy-relay']);
  await click('dismissMount');
  assert.equal(get('mountWarning').classList.contains('hidden'), true);
  state.mount = 'mounted';
  await click('runtimeRefresh');
  assert.match(get('mountLabel').textContent, /已挂载/);
  assert.deepEqual(actions, []);
});

test('CLI installation reports progress, blocks duplicate work and enables login only when ready', async () => {
  const {get,click,state,actions,timers,tick} = await runtimePage({});
  assert.equal(get('addBtn').disabled, true);
  assert.deepEqual(actions, []);
  await click('runtimeInstall');
  assert.equal(get('runtimeInstall').disabled, true);
  assert.equal(get('proxyToggle').disabled, true);
  assert.match(get('runtimeFeedback').textContent, /42%/);
  await click('runtimeInstall');
  assert.deepEqual(actions, ['install']);
  assert.equal(timers.length, 1);
  Object.assign(state, {installed:true, version:'1.6.4', source:'managed', running:false, latest:'1.6.4'});
  await timers.shift().fn(); await tick();
  assert.equal(get('addBtn').disabled, false);
  assert.equal(get('proxyToggle').disabled, false);
  assert.match(get('cliVersion').textContent, /1\.6\.4/);
  assert.equal(get('runtimeInstall').classList.contains('hidden'), true);
  assert.equal(timers.length, 0);
});

test('local rollback requires confirmation and remains available when the proxy is blocked', async () => {
  const {get,click,actions,tick} = await runtimePage({source:'managed',installed:true,version:'1.6.4',previous:'1.5.31'}, {enabled:true,state:'missing'});
  assert.equal(get('runtimeCheck').disabled,true);
  assert.equal(get('runtimeReinstall').disabled,true);
  assert.equal(get('runtimeRollback').disabled,false);
  await click('runtimeRollback');
  assert.equal(get('runtimeDialog').open,true);
  assert.deepEqual(actions,[]);
  get('runtimeDialog').close('confirm');
  await get('runtimeDialog').dispatch('close'); await tick();
  assert.deepEqual(actions,['rollback']);
});

test('a previously installed newer version is distinct from an online update', async () => {
  const {get, state, click} = await runtimePage({source:'managed', installed:true, version:'1.6.3',
    latest:'1.6.4', previous:'1.6.4', update_available:true});
  assert.match(get('runtimeRollback').textContent, /本地.*1\.6\.4/);
  assert.match(get('runtimeUpdate').textContent, /在线.*1\.6\.4/);
  Object.assign(state, {version:'1.6.4', previous:'1.6.3', update_available:false, action:'reinstall'});
  await click('runtimeRefresh');
  assert.match(get('runtimeFeedback').textContent, /已重新安装.*1\.6\.4/);
  await click('runtimeReinstall');
  assert.match(get('runtimeConfirmTitle').textContent, /最新版/);
});

test('manual installs are read-only and an unhealthy mount prevents switching', async () => {
  const {get, state, click} = await runtimePage({source:'configured',installed:true,version:'1.5.31',latest:'1.6.4',update_available:true});
  for (const id of ['runtimeUpdate','runtimeReinstall','runtimeInstall','runtimeRollback']) {
    assert.equal(get(id).classList.contains('hidden'),true,id);
  }
  assert.equal(get('addBtn').disabled, false);
  Object.assign(state,{source:'managed', mount:'noexec'});
  await click('runtimeRefresh');
  assert.equal(get('runtimeUpdate').disabled,true);
  assert.match(get('mountReason').textContent,/noexec/);
  assert.equal(get('runtimeCheck').disabled,false);
  Object.assign(state,{mount:'mounted',error:'checksum'});
  await click('runtimeRefresh');
  assert.match(get('runtimeFeedback').textContent,/SHA-512/);
  assert.equal(get('runtimeUpdate').disabled,false);
});

test('runtime shows the loaded plugin ABI and schema, then clears stale diagnostics', async () => {
  const {get, state, click, actions} = await runtimePage({plugin_abi:1, plugin_schema:6});
  assert.match(get('runtimeMeta').textContent, /插件 ABI v1 · Schema 6/);
  state.plugin_abi = 2;
  await click('runtimeRefresh');
  assert.match(get('runtimeMeta').textContent, /插件 ABI v2 · Schema 6/);
  delete state.plugin_schema;
  await click('runtimeRefresh');
  assert.doesNotMatch(get('runtimeMeta').textContent, /ABI|Schema|undefined/);
  assert.deepEqual(actions, []);
});
