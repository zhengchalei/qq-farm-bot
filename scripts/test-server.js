'use strict';

/**
 * test-server.js verifies the NapCat QR login client and the headless server runtime without QQ.
 * It starts a mock NapCat HTTP server (WebUI auth, QQ login state machine, miniapp plugin routes),
 * exercises NapCatAuth task lifecycle, then drives FarmRuntime with a scripted fake gateway client
 * through waiting_code, manual submit, reconnect ladders, invalid-code parking, and the full HTTP
 * API flow from QR creation to automatic gateway login. FARM_DATA_DIR points at a temp directory
 * so the real data/session.json and data/state.json are never touched.
 */

const fs = require('node:fs');
const os = require('node:os');
const path = require('node:path');

// Redirect runtime data before config.js is loaded so tests never touch real session files.
process.env.FARM_DATA_DIR = fs.mkdtempSync(path.join(os.tmpdir(), 'qq-farm-test-'));
process.env.LOG_LEVEL = 'error';

const assert = require('node:assert/strict');
const crypto = require('node:crypto');
const EventEmitter = require('node:events');
const http = require('node:http');

const { loadProto, encode } = require('../src/proto');
const { toLong } = require('../src/util');
const { NapCatAuth } = require('../src/napcat');
const { FarmRuntime, createHttpServer } = require('../src/server');
const { loadSession } = require('../src/store');

const NAPCAT_TOKEN = 'test-napcat-token';
const PLUGIN_TOKEN = 'test-plugin-token';
const FARM_CODE = '0123456789abcdef0123456789abcdef';
const ADMIN_TOKEN = 'admin-secret';
const silent = { debug() {}, info() {}, warn() {}, error() {} };

/** Starts an in-process mock of NapCat WebUI plus the qq-miniapp-openauth plugin routes. */
async function startMockNapcat() {
  const state = {
    credential: '',
    credentialSeq: 0,
    /** QQ login phase: logged_out -> scanned -> logged_in, reset by logout/restart. */
    qqPhase: 'logged_out',
    qrCalls: 0,
    refreshCalls: 0,
    miniappCalls: 0,
    logoutCalls: 0,
    restartCalls: 0,
  };
  const server = http.createServer(async (req, res) => {
    const url = new URL(req.url, 'http://localhost');
    const chunks = [];
    for await (const chunk of req) chunks.push(chunk);
    let body = {};
    try { body = chunks.length ? JSON.parse(Buffer.concat(chunks).toString('utf8')) : {}; } catch { body = {}; }
    const send = (status, payload) => {
      const bytes = Buffer.from(JSON.stringify(payload));
      res.writeHead(status, { 'Content-Type': 'application/json', 'Content-Length': bytes.length });
      res.end(bytes);
    };

    if (req.method === 'POST' && url.pathname === '/api/auth/login') {
      const expected = crypto.createHash('sha256').update(`${NAPCAT_TOKEN}.napcat`).digest('hex');
      if (body.hash !== expected) return send(200, { code: -1, message: 'Unauthorized' });
      state.credentialSeq += 1;
      state.credential = `cred-${state.credentialSeq}`;
      return send(200, { code: 0, data: { Credential: state.credential } });
    }

    const pluginPrefix = '/plugin/qq-miniapp-openauth/api';
    if (url.pathname.startsWith(`${pluginPrefix}/`)) {
      if (req.headers.authorization !== `Bearer ${PLUGIN_TOKEN}`) return send(401, { error: 'Unauthorized' });
      const action = url.pathname.slice(pluginPrefix.length);
      if (action === '/status') return send(200, { ok: true, ready: true, uin: '10001', nickname: '测试农场主' });
      if (action === '/miniapp') {
        state.miniappCalls += 1;
        assert.equal(body.appId, '1112386029');
        if (state.qqPhase !== 'logged_in') return send(200, { ok: false, error: 'not logged in' });
        return send(200, { ok: true, operation: 'loginWithAppId', code: FARM_CODE, uin: '10001', nickname: '测试农场主' });
      }
      if (action === '/logout') {
        state.logoutCalls += 1;
        state.qqPhase = 'logged_out';
        // Real NapCat invalidates the WebUI credential after QQ logout; mirror that here.
        state.credential = '';
        return send(200, { ok: true, loggedOut: true });
      }
      return send(404, { error: 'unknown plugin action' });
    }

    if (url.pathname.startsWith('/api/')) {
      if (!state.credential || req.headers.authorization !== `Bearer ${state.credential}`) {
        return send(200, { code: -1, message: 'Unauthorized' });
      }
      const action = url.pathname.slice('/api'.length);
      if (action === '/QQLogin/CheckLoginStatus') {
        if (state.qqPhase === 'logged_in') return send(200, { code: 0, data: { isLogin: true, status: 'online' } });
        if (state.qqPhase === 'scanned') return send(200, { code: 0, data: { isLogin: false, status: 'scanned', message: '待确认' } });
        return send(200, { code: 0, data: { isLogin: false, status: 'offline' } });
      }
      if (action === '/QQLogin/GetQQLoginQrcode') {
        state.qrCalls += 1;
        return send(200, { code: 0, data: { qrcode: 'https://example.com/qq-login-qr' } });
      }
      if (action === '/QQLogin/GetQQLoginInfo') {
        if (state.qqPhase !== 'logged_in') return send(200, { code: -1, message: 'not logged in' });
        return send(200, { code: 0, data: { uin: '10001', nickname: '测试农场主' } });
      }
      if (action === '/QQLogin/SetQuickLoginQQ') return send(200, { code: 0, data: {} });
      if (action === '/QQLogin/RefreshQRcode') {
        state.refreshCalls += 1;
        return send(200, { code: 0, data: {} });
      }
      if (action === '/QQLogin/RestartNapCat') {
        state.restartCalls += 1;
        state.qqPhase = 'logged_out';
        state.credential = '';
        return send(200, { code: 0, data: {} });
      }
      return send(404, { code: -1, message: `unknown action ${action}` });
    }
    return send(404, { error: 'not found' });
  });
  await new Promise((resolve) => server.listen(0, '127.0.0.1', resolve));
  const port = server.address().port;
  const base = `http://127.0.0.1:${port}`;
  return {
    server,
    state,
    env: {
      NAPCAT_WEBUI_URL: `${base}/api`,
      NAPCAT_OPENAUTH_URL: `${base}/plugin/qq-miniapp-openauth/api`,
      NAPCAT_TOKEN,
      NAPCAT_PLUGIN_TOKEN: PLUGIN_TOKEN,
      NAPCAT_LOGIN_TTL_MS: '60000',
    },
  };
}

/** Scripted stand-in for FarmClient: connect outcomes come from behavior.connect(code). */
class FakeClient extends EventEmitter {
  constructor(options, behavior) {
    super();
    this.behavior = behavior;
    this.state = { gid: 0, name: '', level: 0, gold: 0, exp: 0, unlockedSceneIds: [1] };
    this.ready = false;
    this.closed = [];
  }

  async connect(code) {
    await new Promise((resolve) => setImmediate(resolve));
    this.behavior.connects.push(code);
    const outcome = this.behavior.connect(code);
    if (!outcome.ok) throw new Error(outcome.error || 'connect failed');
    Object.assign(this.state, outcome.user || {
      gid: 1001, name: '测试号', level: 60, gold: 123456, exp: 9999, unlockedSceneIds: [1],
    });
    this.ready = true;
    return { ...this.state };
  }

  getUserState() { return { ...this.state }; }

  close(reason) { this.ready = false; this.closed.push(reason); }

  async request(service, method) {
    if (service === 'gamepb.plantpb.PlantService' && method === 'AllLands') {
      return {
        body: encode('gamepb.plantpb.AllLandsReply', {
          lands: [
            { id: toLong(1), unlocked: true },
            { id: toLong(2), unlocked: true },
          ],
        }),
      };
    }
    throw new Error(`unexpected RPC in test: ${service}.${method}`);
  }
}

/** Reads a JSON HTTP response from the local test server. */
async function apiFetch(base, pathname, { method = 'GET', token, body } = {}) {
  const headers = {};
  if (token) headers['X-Admin-Token'] = token;
  if (body !== undefined) headers['Content-Type'] = 'application/json';
  const response = await fetch(`${base}${pathname}`, {
    method, headers, body: body === undefined ? undefined : JSON.stringify(body),
  });
  return { status: response.status, json: await response.json() };
}

/** Polls a predicate with short sleeps until it returns true or the timeout expires. */
async function waitFor(predicate, timeoutMs = 2000) {
  const started = Date.now();
  while (Date.now() - started < timeoutMs) {
    if (await predicate()) return true;
    await new Promise((resolve) => setTimeout(resolve, 15));
  }
  return false;
}

/** Runs NapCatAuth against the mock NapCat through the full QR scan lifecycle. */
async function testNapCatClient(env) {
  const napcat = new NapCatAuth({ env, logger: silent });
  assert.equal(napcat.capability().configured, true);
  const missing = new NapCatAuth({ env: {}, logger: silent });
  assert.equal(missing.capability().configured, false);
  assert.ok(missing.capability().reasons.length > 0);

  const task = await napcat.createTask({ refresh: true });
  assert.equal(task.status, 'waiting_scan');
  assert.ok(task.qrImage.startsWith('data:image/png;base64,'));
  assert.ok(task.expiresAt > Date.now());

  assert.equal((await napcat.checkStatus(task.taskId)).status, 'waiting_scan');
  mockState.qqPhase = 'scanned';
  assert.equal((await napcat.checkStatus(task.taskId)).status, 'scanned');
  mockState.qqPhase = 'logged_in';
  const confirmed = await napcat.checkStatus(task.taskId);
  assert.equal(confirmed.status, 'confirmed');
  assert.equal(confirmed.user.uin, '10001');
  assert.equal(confirmed.user.nickname, '测试农场主');

  const result = await napcat.fetchCode(task.taskId);
  assert.equal(result.code, FARM_CODE);
  assert.equal(result.uin, '10001');
  assert.equal((await napcat.fetchCode(task.taskId)).code, FARM_CODE, 'code is cached per task');

  assert.ok(await waitFor(() => napcat.tasks.size === 0 && mockState.qqPhase === 'logged_out'), 'logout cleanup completes');
  assert.ok(mockState.logoutCalls >= 1);
  console.log('ok  napcat auth: qr -> scanned -> confirmed -> code -> logout');
}

let mockState;

/** Runs the runtime + HTTP API state machine against the mock NapCat and fake gateway clients. */
async function testRuntimeAndHttp(mock) {
  const behavior = {
    connects: [],
    connect(code) {
      if (code === FARM_CODE) return { ok: true };
      return { ok: false, error: 'Unexpected server response: 400' };
    },
  };
  const napcat = new NapCatAuth({ env: mock.env, logger: silent });
  const runtime = new FarmRuntime({
    logger: silent,
    napcat,
    clientFactory: (options) => new FakeClient(options, behavior),
    connectTimeoutMs: 500,
    reconnectLadderMs: [50, 80],
    patrolIntervalMs: 60000,
  });

  await runtime.start();
  assert.equal(runtime.state, 'waiting_code', 'no saved code parks in waiting_code');

  await assert.rejects(() => runtime.submitCode('short'), /格式不正确/);
  await assert.rejects(() => runtime.submitCode('expired-code-000000'), /验证失败/);
  assert.equal(runtime.state, 'waiting_code', 'invalid code keeps waiting_code');

  const status = await runtime.submitCode(FARM_CODE);
  assert.equal(status.state, 'running');
  assert.equal(status.user.name, '测试号');
  assert.equal(loadSession().code, FARM_CODE, 'verified code is persisted');
  assert.ok(runtime.automation && runtime.automation.running);
  assert.ok(await waitFor(() => runtime.lastSnapshot !== null), 'automation patrol writes a snapshot');
  assert.equal(runtime.getStatus().farm.summary, '可收:0 草:0 虫:0 水:0 枯:0 空:2 生长:0');

  // Unexpected close schedules a reconnect and succeeds with the still-valid code.
  const beforeCloses = behavior.connects.length;
  runtime.client.emit('close', { reason: '连接关闭 code=1006' });
  assert.equal(runtime.state, 'reconnecting');
  assert.ok(await waitFor(() => runtime.state === 'running'), 'reconnect succeeds');
  assert.ok(behavior.connects.length > beforeCloses);

  // A gateway 400 during reconnect parks in waiting_code instead of looping forever.
  behavior.connect = () => ({ ok: false, error: 'Unexpected server response: 400' });
  runtime.client.emit('close', { reason: '被踢下线' });
  assert.equal(runtime.state, 'reconnecting');
  assert.ok(await waitFor(() => runtime.state === 'waiting_code'), '400 parks in waiting_code');

  // A rejected candidate code never tears down a healthy session.
  behavior.connect = (code) => (code === FARM_CODE ? { ok: true } : { ok: false, error: 'Unexpected server response: 400' });
  await runtime.submitCode(FARM_CODE);
  assert.equal(runtime.state, 'running');
  const healthyClient = runtime.client;
  await assert.rejects(() => runtime.submitCode('another-bad-code-123456'), /验证失败/);
  assert.equal(runtime.state, 'running');
  assert.equal(runtime.client, healthyClient, 'healthy client stays attached after rejected code');
  runtime.client.emit('close', { reason: 'test teardown' });
  assert.equal(runtime.state, 'reconnecting');
  // Park the runtime deterministically so the HTTP section controls the next connection state.
  runtime._clearReconnectTimer();
  runtime.state = 'waiting_code';

  // HTTP API: health is open, everything else requires the admin token.
  const server = createHttpServer(runtime, { adminToken: ADMIN_TOKEN, logger: silent });
  await new Promise((resolve) => server.listen(0, '127.0.0.1', resolve));
  const base = `http://127.0.0.1:${server.address().port}`;
  try {
    const health = await apiFetch(base, '/api/health');
    assert.equal(health.status, 200);
    assert.equal(health.json.ok, true);
    assert.equal((await apiFetch(base, '/api/status')).status, 401);
    assert.equal((await apiFetch(base, '/api/status', { token: 'wrong' })).status, 401);
    const statusResp = await apiFetch(base, '/api/status', { token: ADMIN_TOKEN });
    assert.equal(statusResp.status, 200);
    assert.equal(statusResp.json.data.state, 'waiting_code');
    assert.ok(statusResp.json.data.napcat.configured);

    const login = await apiFetch(base, '/api/napcat/login', { method: 'POST', token: ADMIN_TOKEN, body: { refresh: true } });
    assert.equal(login.status, 200, JSON.stringify(login.json));
    const taskId = login.json.data.taskId;
    assert.ok(taskId);
    assert.ok(login.json.data.qrImage.startsWith('data:image/png;base64,'));

    const waiting = await apiFetch(base, `/api/napcat/login/${taskId}`, { token: ADMIN_TOKEN });
    assert.equal(waiting.json.data.status, 'waiting_scan');

    mockState.qqPhase = 'logged_in';
    const confirming = await apiFetch(base, `/api/napcat/login/${taskId}`, { token: ADMIN_TOKEN });
    assert.equal(confirming.json.data.status, 'confirmed');

    assert.ok(await waitFor(async () => {
      const polled = await apiFetch(base, `/api/napcat/login/${taskId}`, { token: ADMIN_TOKEN });
      return polled.json.data.status === 'done';
    }, 3000), 'napcat task finishes as done');
    const done = await apiFetch(base, `/api/napcat/login/${taskId}`, { token: ADMIN_TOKEN });
    assert.equal(done.json.data.status, 'done');
    assert.equal(done.json.data.user.name, '测试号');
    assert.equal(runtime.state, 'running', 'runtime connected using the NapCat code');
    assert.equal(mockState.miniappCalls >= 1, true);
    assert.ok(await waitFor(() => mockState.qqPhase === 'logged_out'), 'NapCat QQ session is logged out after use');

    const badCode = await apiFetch(base, '/api/code', { method: 'POST', token: ADMIN_TOKEN, body: { code: 'bad' } });
    assert.equal(badCode.status, 400);
    assert.equal(badCode.json.ok, false);
    console.log('ok  runtime + http: submit / reconnect / 400 parking / NapCat QR flow');
  } finally {
    server.close();
  }
  await runtime.stop();
  assert.equal(runtime.state, 'stopped');
}

/** Entry point: loads protos, boots the mock NapCat, and runs both test groups. */
async function main() {
  await loadProto();
  const mock = await startMockNapcat();
  mockState = mock.state;
  try {
    await testNapCatClient(mock.env);
    await testRuntimeAndHttp(mock);
  } finally {
    mock.server.close();
  }
  console.log('ALL SERVER CHECKS PASSED');
}

main().catch((error) => {
  console.error('SERVER CHECK FAILED:', error);
  process.exit(1);
});
