'use strict';

/**
 * server.js runs the farm bot as a long-lived, token-protected HTTP service for headless servers.
 * It owns the reconnecting gateway session and the automation loop, exposing a small JSON API
 * and one static dashboard page. When the saved login code is rejected with HTTP 400 the runtime
 * parks in waiting_code instead of exiting, and an operator can supply a fresh code either via
 * the NapCat QR scan flow (start/poll/cancel endpoints) or by posting a manually captured code.
 *
 * Session replacement is transactional: a candidate code is validated with a throwaway client
 * before the healthy client and automation loop are torn down, so a bad code can never interrupt
 * a working farm. Reconnects use a 10s/30s/90s/300s ladder with the current code and fall back to
 * waiting_code when the gateway rejects the code or the ladder is exhausted; NapCat scan tasks are
 * tracked separately so the web UI can poll one task through QR display, confirmation, code
 * exchange, gateway validation, and final failure reporting without restarting the process.
 */

const http = require('node:http');
const fs = require('node:fs');
const path = require('node:path');
const crypto = require('node:crypto');

const { CONFIG } = require('./config');
const { createLogger, addLogListener } = require('./logger');
const { loadProto } = require('./proto');
const { FarmClient } = require('./network');
const { FarmAutomation } = require('./automation');
const { saveSession, loadSession, saveState, loadState } = require('./store');
const { NapCatAuth } = require('./napcat');

/** Delay ladder between reconnect attempts using the current code, in milliseconds. */
const RECONNECT_LADDER_MS = [10000, 30000, 90000, 300000];
/** Ring buffer size for log lines served to the dashboard. */
const MAX_LOG_ENTRIES = 150;
/** Number of trailing log entries returned by /api/status. */
const LOG_TAIL = 60;
/** Timeout for one gateway connect + PlayerLogin attempt. */
const CONNECT_TIMEOUT_MS = 25000;
/** Static assets (the single dashboard page) served by the HTTP server. */
const WEB_DIR = path.join(__dirname, 'web');

/**
 * Runtime supervisor that keeps one farm account connected and automated until stopped.
 * Callers start it once, then interact through submitCode(), startNapcatLogin(),
 * pollNapcatLogin(), cancelNapcatLogin(), getStatus(), and stop().
 */
class FarmRuntime {
  /** Creates a stopped runtime; call start() after proto definitions are loaded. */
  constructor(options = {}) {
    this.logger = options.logger || createLogger('server');
    this.connectTimeoutMs = options.connectTimeoutMs || CONNECT_TIMEOUT_MS;
    this.reconnectLadderMs = options.reconnectLadderMs || RECONNECT_LADDER_MS;
    this.patrolIntervalMs = options.patrolIntervalMs
      || (Number(process.env.FARM_PATROL_INTERVAL_MS) > 0 ? Number(process.env.FARM_PATROL_INTERVAL_MS) : 5000);
    this.automationOptions = options.automationOptions || {};
    // Injectable client constructor lets tests script gateway outcomes without a real socket.
    this.clientFactory = options.clientFactory || ((clientOptions) => new FarmClient(clientOptions));
    this.napcat = options.napcat || new NapCatAuth({ logger: createLogger('napcat') });
    this.state = 'starting';
    this.client = null;
    this.automation = null;
    this.currentCode = '';
    this.lastError = '';
    this.lastSnapshot = null;
    this.lastPatrolAt = 0;
    this.reconnectAttempt = 0;
    this.reconnectTimer = null;
    this.stopping = false;
    this.startedAt = Date.now();
    /** Recent log entries mirrored from logger.write() for the dashboard. */
    this.logs = [];
    /** UI bookkeeping for NapCat scan tasks keyed by taskId: { finalizing, done, failed }. */
    this.napcatTasks = new Map();
    this.unlisten = addLogListener((entry) => {
      this.logs.push(entry);
      if (this.logs.length > MAX_LOG_ENTRIES) this.logs.shift();
    });
  }

  /**
   * Starts the service by loading the saved session code when present.
   * Without a saved code the runtime enters waiting_code so the operator can scan a QR.
   */
  async start() {
    this.stopping = false;
    const session = loadSession();
    if (!session || !session.code) {
      this._setWaiting('还没有登录 code，请点击「QQ 扫码登录」用手机 QQ 扫码');
      return;
    }
    await this._connectWith(session.code);
  }

  /** Cancels a pending reconnect timer so only one attempt can be scheduled at a time. */
  _clearReconnectTimer() {
    if (this.reconnectTimer) {
      clearTimeout(this.reconnectTimer);
      this.reconnectTimer = null;
    }
  }

  /** Stops the patrol loop without closing the gateway client. */
  _stopAutomation() {
    if (this.automation) {
      this.automation.stop();
      this.automation = null;
    }
  }

  /** Stops automation and detaches the current gateway client, ignoring its late close event. */
  _dropClient(reason) {
    this._stopAutomation();
    const client = this.client;
    this.client = null;
    if (client) {
      client.removeAllListeners('close');
      try { client.close(reason); } catch { /* already closed */ }
    }
  }

  /** Parks the runtime until a fresh code arrives via NapCat scan or POST /api/code. */
  _setWaiting(message) {
    this._clearReconnectTimer();
    this._dropClient('等待新 code');
    this.state = 'waiting_code';
    if (message) {
      this.lastError = message;
      this.logger.warn(message);
    }
  }

  /**
   * Opens a new gateway session with the given code and starts automation on success.
   * A 400 handshake means the QQ code itself is invalid or expired, so the runtime parks in
   * waiting_code immediately; other failures use the reconnect ladder with the same code.
   */
  async _connectWith(code) {
    this._clearReconnectTimer();
    this._dropClient('重新连接');
    this.state = 'connecting';
    const client = this.clientFactory({ logger: createLogger('network') });
    client.on('close', (event) => this._onClientClose(client, event));
    try {
      await client.connect(code, { timeoutMs: this.connectTimeoutMs });
    } catch (error) {
      try { client.removeAllListeners('close'); client.close('连接失败'); } catch { /* already closed */ }
      this._handleConnectFailure(error);
      return false;
    }
    this.client = client;
    this.currentCode = code;
    this.reconnectAttempt = 0;
    this.lastError = '';
    this.state = 'running';
    saveSession({ code, platform: CONFIG.platform, nickname: client.state.name });
    this._startAutomation(client);
    this.logger.info(`服务已就绪：${client.state.name} (Lv${client.state.level})，自动循环已启动`);
    return true;
  }

  /** Classifies a failed connect attempt as invalid code or transient network failure. */
  _handleConnectFailure(error) {
    const message = String((error && error.message) || error);
    if (/400/.test(message)) {
      this._setWaiting(`登录 code 已失效（${message}），请重新扫码登录`);
      return;
    }
    this.lastError = `连接失败：${message}`;
    this.logger.warn(this.lastError);
    this._scheduleReconnect();
  }

  /** Schedules the next reconnect attempt or parks in waiting_code once the ladder is spent. */
  _scheduleReconnect() {
    this._clearReconnectTimer();
    this._stopAutomation();
    if (this.stopping) return;
    if (!this.currentCode) {
      this._setWaiting(this.lastError || '没有可用的登录 code，请重新扫码登录');
      return;
    }
    if (this.reconnectAttempt >= this.reconnectLadderMs.length) {
      this._setWaiting('多次重连失败，登录 code 可能已过期，请重新扫码登录');
      return;
    }
    const delay = this.reconnectLadderMs[this.reconnectAttempt];
    this.reconnectAttempt += 1;
    this.state = 'reconnecting';
    this.logger.info(`${Math.round(delay / 1000)} 秒后尝试重连（第 ${this.reconnectAttempt}/${this.reconnectLadderMs.length} 次）`);
    this.reconnectTimer = setTimeout(() => {
      this.reconnectTimer = null;
      if (!this.stopping) void this._connectWith(this.currentCode);
    }, delay);
    this.reconnectTimer.unref?.();
  }

  /** Handles an unexpected close of the active session by scheduling a reconnect. */
  _onClientClose(client, event) {
    if (this.stopping || client !== this.client) return;
    const reason = (event && event.reason) || '未知原因';
    this._dropClient('连接已断开');
    this.lastError = `连接断开：${reason}`;
    this.logger.warn(this.lastError);
    this._scheduleReconnect();
  }

  /** Creates and starts the automation loop bound to a freshly connected client. */
  _startAutomation(client) {
    this._stopAutomation();
    this.automation = new FarmAutomation(client, {
      ...this.automationOptions,
      intervalMs: this.patrolIntervalMs,
      saveState: (snapshot) => {
        saveState(snapshot);
        this.lastSnapshot = snapshot;
        this.lastPatrolAt = Date.now();
      },
    });
    this.automation.start();
  }

  /**
   * Validates a candidate login code with a throwaway client, then swaps the live session to it.
   * Validation runs before teardown so an invalid code never interrupts an already healthy farm.
   */
  async submitCode(code) {
    const value = String(code || '').trim();
    if (value.length < 8) throw new Error('登录 code 格式不正确');
    this.logger.info(`验证新的登录 code：${value.slice(0, 8)}…`);
    const probe = this.clientFactory({ logger: createLogger('probe') });
    try {
      await probe.connect(value, { timeoutMs: this.connectTimeoutMs });
    } catch (error) {
      try { probe.close('验证结束'); } catch { /* already closed */ }
      throw new Error(`登录 code 验证失败：${error.message}`);
    }
    probe.close('验证完成');
    const connected = await this._connectWith(value);
    if (!connected) throw new Error(this.lastError || '使用新 code 连接失败');
    return this.getStatus();
  }

  /** Builds the farm summary block shown by the dashboard from the latest snapshot. */
  _farmStatus() {
    const snapshot = this.lastSnapshot || loadState();
    if (!snapshot || !snapshot.summary) return null;
    const buckets = snapshot.summary;
    const nowSec = Math.floor(Date.now() / 1000);
    const next = (snapshot.details || [])
      .filter((detail) => detail.state === 'growing' && detail.matureAt > 0)
      .sort((a, b) => a.matureAt - b.matureAt)[0];
    return {
      summary: `可收:${(buckets.harvestable || []).length} 草:${(buckets.needWeed || []).length} 虫:${(buckets.needBug || []).length} 水:${(buckets.needWater || []).length} 枯:${(buckets.dead || []).length} 空:${(buckets.empty || []).length} 生长:${(buckets.growing || []).length}`,
      buckets,
      nextMature: next ? { landId: next.id, name: next.name, at: next.matureAt, inSec: Math.max(0, next.matureAt - nowSec) } : null,
      savedAt: snapshot.savedAt || null,
    };
  }

  /** Returns the full status payload consumed by GET /api/status and the dashboard. */
  getStatus() {
    return {
      state: this.state,
      user: this.client && this.client.ready ? this.client.getUserState() : null,
      farm: this._farmStatus(),
      automation: {
        running: !!(this.automation && this.automation.running),
        patrolCount: this.automation ? this.automation.patrolCount : 0,
      },
      lastPatrolAt: this.lastPatrolAt || null,
      lastError: this.lastError || '',
      reconnectAttempt: this.reconnectAttempt,
      uptimeSec: Math.floor((Date.now() - this.startedAt) / 1000),
      napcat: this.napcat.capability(),
      logs: this.logs.slice(-LOG_TAIL).map((entry) => ({
        time: entry.time, level: entry.level, tag: entry.tag, message: entry.message,
      })),
    };
  }

  /** Creates a NapCat QR login task after checking that the container endpoints are configured. */
  async startNapcatLogin({ refresh = false } = {}) {
    const capability = this.napcat.capability();
    if (!capability.configured) throw new Error(`NapCat 扫码登录未配置：${capability.reasons.join('；')}`);
    // Drop stale bookkeeping entries so the map cannot grow across many login attempts.
    const cutoff = Date.now() - 10 * 60 * 1000;
    for (const [id, entry] of this.napcatTasks) {
      if (entry.done && entry.at < cutoff) this.napcatTasks.delete(id);
    }
    const task = await this.napcat.createTask({ refresh: !!refresh });
    this.napcatTasks.set(task.taskId, { finalizing: false, done: false, failed: '', at: Date.now() });
    return task;
  }

  /**
   * Polls one NapCat scan task; on confirmed scan it starts code exchange and gateway login once.
   * Repeated polls while finalization is in flight return a synthetic "confirmed" status so the
   * dashboard keeps showing progress instead of firing duplicate plugin requests.
   */
  async pollNapcatLogin(id) {
    const taskId = String(id || '');
    const local = this.napcatTasks.get(taskId);
    if (!local) throw new Error('登录任务不存在或已过期');
    if (local.done) {
      return {
        taskId,
        status: local.failed ? 'failed' : 'done',
        error: local.failed || '',
        user: this.client && this.client.ready ? this.client.getUserState() : null,
      };
    }
    if (local.finalizing) {
      return { taskId, status: 'confirmed', message: '扫码成功，正在获取登录 code 并连接农场…' };
    }
    const info = await this.napcat.checkStatus(taskId);
    if (info.status === 'confirmed') {
      local.finalizing = true;
      void this._finalizeNapcatLogin(taskId, local);
      return { ...info, message: '扫码成功，正在获取登录 code…' };
    }
    return info;
  }

  /** Exchanges the confirmed NapCat scan for a farm code and applies it to the runtime. */
  async _finalizeNapcatLogin(taskId, local) {
    try {
      const result = await this.napcat.fetchCode(taskId);
      this.logger.info(`NapCat 已返回农场登录 code（QQ ${result.uin || '?'}${result.nickname ? ` ${result.nickname}` : ''}），开始连接…`);
      await this.submitCode(result.code);
      local.done = true;
      local.finalizing = false;
      local.failed = '';
      this.logger.info('NapCat 扫码登录完成，自动循环已启动');
    } catch (error) {
      local.done = true;
      local.finalizing = false;
      local.failed = String(error.message || error);
      this.logger.warn(`NapCat 扫码登录失败：${local.failed}`);
      try { await this.napcat.cancel(taskId); } catch { /* task may already be released */ }
    }
  }

  /** Cancels an in-flight NapCat scan task and cleans up any partial QQ login in NapCat. */
  async cancelNapcatLogin(id) {
    const taskId = String(id || '');
    const local = this.napcatTasks.get(taskId);
    if (local && !local.done) {
      local.done = true;
      local.failed = '已取消';
    }
    await this.napcat.cancel(taskId).catch(() => {});
    return { cancelled: true };
  }

  /** Stops timers, automation, the gateway client, and releases any NapCat QQ session. */
  async stop() {
    this.stopping = true;
    this._clearReconnectTimer();
    this._dropClient('服务停止');
    this.unlisten();
    try { await this.napcat.dispose(); } catch { /* best-effort cleanup */ }
    this.state = 'stopped';
  }
}

/** Writes a JSON response with no-store caching so status polls always see fresh data. */
function sendJson(res, status, payload) {
  const body = Buffer.from(JSON.stringify(payload));
  res.writeHead(status, {
    'Content-Type': 'application/json; charset=utf-8',
    'Content-Length': body.length,
    'Cache-Control': 'no-store',
  });
  res.end(body);
}

/** Reads and parses a JSON request body, rejecting anything above limitBytes or malformed. */
function readJsonBody(req, limitBytes = 64 * 1024) {
  return new Promise((resolve, reject) => {
    const chunks = [];
    let total = 0;
    req.on('data', (chunk) => {
      total += chunk.length;
      if (total > limitBytes) {
        reject(new Error('请求体过大'));
        req.destroy();
        return;
      }
      chunks.push(chunk);
    });
    req.on('end', () => {
      if (!chunks.length) {
        resolve({});
        return;
      }
      try {
        resolve(JSON.parse(Buffer.concat(chunks).toString('utf8')));
      } catch {
        reject(new Error('请求体不是合法 JSON'));
      }
    });
    req.on('error', reject);
  });
}

/** Constant-time token comparison that rejects empty tokens. */
function safeEqual(a, b) {
  const left = Buffer.from(String(a || ''));
  const right = Buffer.from(String(b || ''));
  return left.length > 0 && left.length === right.length && crypto.timingSafeEqual(left, right);
}

/** Extracts the admin token from X-Admin-Token, Authorization: Bearer, or ?token=. */
function extractToken(req, url) {
  const header = req.headers['x-admin-token'];
  if (header) return String(header);
  const auth = String(req.headers.authorization || '');
  if (/^Bearer\s+/i.test(auth)) return auth.replace(/^Bearer\s+/i, '').trim();
  return url.searchParams.get('token') || '';
}

/**
 * Builds the HTTP server exposing the dashboard, health probe, and token-protected JSON API.
 * /api/health stays unauthenticated for container health checks; every other /api route requires
 * the admin token. Route errors are returned as { ok:false, error } with HTTP 400.
 */
function createHttpServer(runtime, options = {}) {
  const adminToken = options.adminToken;
  if (!adminToken) throw new Error('createHttpServer requires adminToken');
  const logger = options.logger || createLogger('http');

  return http.createServer(async (req, res) => {
    const url = new URL(req.url || '/', 'http://localhost');
    const pathname = url.pathname;
    try {
      if (req.method === 'GET' && (pathname === '/' || pathname === '/index.html')) {
        const html = fs.readFileSync(path.join(WEB_DIR, 'index.html'));
        res.writeHead(200, { 'Content-Type': 'text/html; charset=utf-8', 'Content-Length': html.length, 'Cache-Control': 'no-store' });
        res.end(html);
        return;
      }
      if (req.method === 'GET' && pathname === '/api/health') {
        sendJson(res, 200, { ok: true, state: runtime.state });
        return;
      }
      if (!pathname.startsWith('/api/')) {
        sendJson(res, 404, { ok: false, error: 'Not Found' });
        return;
      }
      if (!safeEqual(extractToken(req, url), adminToken)) {
        sendJson(res, 401, { ok: false, error: '未授权：请提供有效的 Admin Token' });
        return;
      }

      if (req.method === 'GET' && pathname === '/api/status') {
        sendJson(res, 200, { ok: true, data: runtime.getStatus() });
        return;
      }
      if (req.method === 'POST' && pathname === '/api/code') {
        const body = await readJsonBody(req);
        const data = await runtime.submitCode(body.code);
        sendJson(res, 200, { ok: true, data });
        return;
      }
      if (req.method === 'POST' && pathname === '/api/napcat/login') {
        const body = await readJsonBody(req);
        const data = await runtime.startNapcatLogin({ refresh: body.refresh === true });
        sendJson(res, 200, { ok: true, data });
        return;
      }
      const taskMatch = pathname.match(/^\/api\/napcat\/login\/([a-f0-9]+)$/i);
      if (req.method === 'GET' && taskMatch) {
        const data = await runtime.pollNapcatLogin(taskMatch[1]);
        sendJson(res, 200, { ok: true, data });
        return;
      }
      const cancelMatch = pathname.match(/^\/api\/napcat\/login\/([a-f0-9]+)\/cancel$/i);
      if (req.method === 'POST' && cancelMatch) {
        const data = await runtime.cancelNapcatLogin(cancelMatch[1]);
        sendJson(res, 200, { ok: true, data });
        return;
      }
      sendJson(res, 404, { ok: false, error: '接口不存在' });
    } catch (error) {
      const message = String((error && error.message) || error);
      logger.warn(`${req.method} ${pathname} 失败：${message}`);
      sendJson(res, 400, { ok: false, error: message });
    }
  });
}

/** Starts the production service: admin token, runtime, HTTP listener, and signal handlers. */
async function main() {
  const logger = createLogger('server');
  let adminToken = String(process.env.ADMIN_TOKEN || '').trim();
  if (!adminToken) {
    adminToken = crypto.randomBytes(24).toString('hex');
    logger.warn('未设置 ADMIN_TOKEN，本次进程使用随机 Token（重启后会变化，请尽快在 .env 中固定）');
    console.log(`[server] 本次随机 Admin Token：${adminToken}`);
  }
  await loadProto();
  const runtime = new FarmRuntime();
  const port = Number(process.env.PORT) || 3000;
  const server = createHttpServer(runtime, { adminToken });
  await new Promise((resolve, reject) => {
    server.once('error', reject);
    server.listen(port, '0.0.0.0', resolve);
  });
  logger.info(`Farm 服务已启动：http://0.0.0.0:${port}/ （控制台需要 Admin Token）`);
  runtime.start().catch((error) => logger.error(`启动连接失败：${error.message}`));

  let shuttingDown = false;
  const shutdown = async (signal) => {
    if (shuttingDown) return;
    shuttingDown = true;
    logger.info(`收到 ${signal}，正在关闭…`);
    server.close();
    await runtime.stop();
    process.exit(0);
  };
  process.on('SIGINT', () => { void shutdown('SIGINT'); });
  process.on('SIGTERM', () => { void shutdown('SIGTERM'); });
}

if (require.main === module) {
  main().catch((error) => {
    console.error(error);
    process.exit(1);
  });
}

module.exports = { FarmRuntime, createHttpServer, RECONNECT_LADDER_MS };
