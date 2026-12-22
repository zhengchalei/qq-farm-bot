'use strict';

/**
 * napcat.js drives the NapCat (headless QQNT) WebUI and the companion miniapp-openauth plugin
 * to obtain a fresh farm gateway login code through a mobile QQ scan. A login task follows a
 * strict lifecycle: clear any stale QQ session, fetch a login QR, poll until the player confirms
 * and NapCat reports the QQ profile, wait for the plugin's QQNT context to become ready, ask the
 * plugin to authorize app 1112386029, then log the NapCat QQ session out again so the player's
 * own QQ client is not displaced by a lingering headless login.
 *
 * Only one scan task is active at a time. Expired or cancelled tasks release their QQ session
 * best-effort, and task state is kept in memory because a login QR lives for about two minutes.
 * WebUI calls re-authenticate once when NapCat rotates its credential after a login or restart,
 * and every HTTP request is bounded by a timeout so a hung container cannot wedge the bot.
 */

const crypto = require('node:crypto');
const fs = require('node:fs');
const QRCode = require('qrcode');

const { createLogger } = require('./logger');
const { sleep } = require('./util');

/** QQ miniapp app id for QQ经典农场. */
const FARM_APP_ID = '1112386029';
/** Default in-container endpoints; docker-compose points these at the napcat service. */
const DEFAULT_WEBUI_URL = 'http://127.0.0.1:6099/api';
const DEFAULT_PLUGIN_URL = 'http://127.0.0.1:6099/plugin/qq-miniapp-openauth/api';
/** How long a generated scan QR stays valid before the task expires. */
const DEFAULT_TASK_TTL_MS = 120000;
/** Plugin readiness polling: 40 attempts x 500 ms = up to 20 seconds after QQ login. */
const PLUGIN_READY_ATTEMPTS = 40;
const PLUGIN_READY_INTERVAL_MS = 500;

/** Trims trailing slashes from a configured base URL. */
function trimSlash(value) {
  return String(value || '').trim().replace(/\/+$/, '');
}

/** Reads a token file, returning an empty string when the file is missing or blank. */
function readTokenFile(filePath) {
  try {
    return String(fs.readFileSync(filePath, 'utf8')).trim();
  } catch {
    return '';
  }
}

/**
 * Resolves NapCat connection settings from environment variables on every call.
 * The token file is re-read each time because the napcat container may create it after this
 * process starts, and the bot must pick it up without a restart.
 */
function resolveConfig(env, overrides = {}) {
  const fileToken = env.NAPCAT_TOKEN_FILE ? readTokenFile(env.NAPCAT_TOKEN_FILE) : '';
  const token = String(env.NAPCAT_TOKEN || fileToken || '').trim();
  const pluginFileToken = env.NAPCAT_PLUGIN_TOKEN_FILE ? readTokenFile(env.NAPCAT_PLUGIN_TOKEN_FILE) : '';
  const pluginToken = String(env.NAPCAT_PLUGIN_TOKEN || pluginFileToken || token).trim();
  const ttlMs = Number(env.NAPCAT_LOGIN_TTL_MS) > 0 ? Number(env.NAPCAT_LOGIN_TTL_MS) : DEFAULT_TASK_TTL_MS;
  return {
    webuiUrl: trimSlash(env.NAPCAT_WEBUI_URL || DEFAULT_WEBUI_URL),
    pluginUrl: trimSlash(env.NAPCAT_OPENAUTH_URL || DEFAULT_PLUGIN_URL),
    token,
    pluginToken,
    ttlMs,
    appId: String(env.NAPCAT_FARM_APP_ID || FARM_APP_ID),
    ...overrides,
  };
}

/** Sends a JSON request with a hard timeout and converts non-2xx responses into errors. */
async function requestJson(url, { method = 'POST', body, token = '', timeout = 15000 } = {}) {
  const headers = { Accept: 'application/json' };
  if (body !== undefined) headers['Content-Type'] = 'application/json';
  if (token) headers.Authorization = `Bearer ${token}`;
  let response;
  try {
    response = await fetch(url, {
      method,
      headers,
      body: body === undefined ? undefined : JSON.stringify(body),
      signal: AbortSignal.timeout(timeout),
    });
  } catch (error) {
    throw new Error(`无法连接 NapCat: ${error.message}`);
  }
  const text = await response.text();
  let payload = {};
  try {
    payload = text ? JSON.parse(text) : {};
  } catch {
    payload = { raw: text };
  }
  if (!response.ok) throw new Error(payload.error || payload.message || `NapCat HTTP ${response.status}`);
  return payload;
}

/** Flattens NapCat WebUI envelopes that nest fields under data and result. */
function normalizePayload(value) {
  if (!value || typeof value !== 'object') return value;
  return { ...value, ...(value.data || {}), ...(value.result || {}), ...(value.data?.result || {}) };
}

/** Recognises auth failures so callers can re-login to the NapCat WebUI exactly once. */
function isAuthError(error) {
  return /unauthorized|credential|凭证|认证|登录失败|401/i.test(String(error && error.message));
}

/**
 * Converts a QR payload from NapCat into a browser-usable PNG data URL.
 * NapCat may return a ready data URL, raw base64 PNG bytes, or a text/URL to encode locally.
 */
async function toQrDataUrl(raw) {
  const value = String(raw || '').trim();
  if (/^data:image\//i.test(value)) return value;
  if (/^[a-z0-9+/]+={0,2}$/i.test(value) && value.length > 128) return `data:image/png;base64,${value}`;
  return QRCode.toDataURL(value, { width: 280, margin: 1, errorCorrectionLevel: 'M' });
}

/** Client for the NapCat WebUI API and the qq-miniapp-openauth plugin. */
class NapCatAuth {
  /**
   * Creates a client that reads its endpoints and tokens from the environment on each request.
   * overrides lets tests inject fixed URLs, tokens, and a shorter task TTL.
   */
  constructor(options = {}) {
    this.env = options.env || process.env;
    this.overrides = options.overrides || {};
    this.logger = options.logger || createLogger('napcat');
    this.credential = '';
    this.tasks = new Map();
    this.activeTaskId = '';
  }

  /** Returns the current resolved configuration. */
  get cfg() {
    return resolveConfig(this.env, this.overrides);
  }

  /** Reports whether the token and endpoints are present so the UI can explain what is missing. */
  capability() {
    const cfg = this.cfg;
    const reasons = [];
    if (!cfg.token) reasons.push(`未读取到 NapCat Token（${this.env.NAPCAT_TOKEN_FILE || 'NAPCAT_TOKEN'} 不存在或为空）`);
    if (!cfg.webuiUrl) reasons.push('NAPCAT_WEBUI_URL 为空');
    if (!cfg.pluginUrl) reasons.push('NAPCAT_OPENAUTH_URL 为空');
    if (!cfg.pluginToken) reasons.push('扫码插件 Token 为空');
    return { configured: reasons.length === 0, reasons, webuiUrl: cfg.webuiUrl, pluginUrl: cfg.pluginUrl };
  }

  /**
   * Logs in to the NapCat WebUI and stores the returned Credential.
   * NapCat expects sha256("<WebUI token>.napcat") as the login hash and invalidates credentials
   * after QQ login/logout or container restarts, which is why callers retry through this method.
   */
  async webUiLogin() {
    const cfg = this.cfg;
    if (!cfg.token) throw new Error('NapCat WebUI 登录失败：未配置 Token');
    const hash = crypto.createHash('sha256').update(`${cfg.token}.napcat`).digest('hex');
    const login = await requestJson(`${cfg.webuiUrl}/auth/login`, { body: { hash } });
    const credential = login?.data?.Credential || '';
    if (!credential || (login.code !== undefined && Number(login.code) !== 0)) {
      throw new Error('NapCat WebUI 登录失败：请检查 Token 是否正确或关闭了 2FA');
    }
    this.credential = credential;
    return credential;
  }

  /**
   * Calls one NapCat WebUI action and returns its flattened payload.
   * On an authentication error the credential is refreshed and the call is retried once,
   * because NapCat reports stale credentials as HTTP 200 with a non-zero code.
   */
  async webUi(action, body = {}) {
    const cfg = this.cfg;
    if (!this.credential) await this.webUiLogin();
    for (let attempt = 0; attempt < 2; attempt += 1) {
      try {
        const payload = await requestJson(`${cfg.webuiUrl}${action}`, { body, token: this.credential, timeout: 15000 });
        if (payload.code !== undefined && Number(payload.code) !== 0) throw new Error(payload.message || 'NapCat WebUI 请求失败');
        return normalizePayload(payload);
      } catch (error) {
        if (attempt === 0 && isAuthError(error)) {
          await this.webUiLogin();
          continue;
        }
        if (isAuthError(error)) throw new Error('NapCat WebUI 鉴权失败：Token 与 NapCat 实际配置不一致');
        throw error;
      }
    }
    throw new Error('NapCat WebUI 请求失败');
  }

  /** Calls one miniapp-openauth plugin route with the plugin bearer token. */
  async pluginRequest(action, { method = 'GET', body, timeout = 15000 } = {}) {
    const cfg = this.cfg;
    try {
      return await requestJson(`${cfg.pluginUrl}${action}`, { method, body, token: cfg.pluginToken, timeout });
    } catch (error) {
      if (isAuthError(error)) throw new Error('扫码插件鉴权失败：插件 Token 与 NapCat 不一致');
      throw error;
    }
  }

  /** Returns true when a WebUI login-state payload indicates an existing QQ session. */
  hasQqSession(state) {
    return !!(state && (state.isLogin === true || state.isOffline === true));
  }

  /** Reads the NapCat QQ login state; "QQ Is Logined" errors are translated to isLogin true. */
  async getLoginState() {
    try {
      return await this.webUi('/QQLogin/CheckLoginStatus');
    } catch (error) {
      if (/QQ Is Logined/i.test(error.message)) return { isLogin: true, message: error.message };
      throw error;
    }
  }

  /**
   * Logs the headless QQ session out of NapCat and verifies it is gone.
   * If the plugin logout does not clear the session, NapCat is restarted as a fallback because
   * leaving the QQ logged in would displace the player's own QQ client on other devices.
   */
  async logout() {
    await this.webUi('/QQLogin/SetQuickLoginQQ', { uin: '' }).catch(() => {});
    const payload = await this.pluginRequest('/logout', { method: 'POST' });
    if (payload.ok !== true || payload.loggedOut !== true) throw new Error(payload.error || 'NapCat 注销失败');
    await sleep(250);
    try {
      const state = await this.webUi('/QQLogin/CheckLoginStatus');
      if (!this.hasQqSession(state)) return;
    } catch { /* fall through to restart */ }
    await this.restartNapcat();
  }

  /** Restarts NapCat and waits up to about seven seconds for the QQ session to disappear. */
  async restartNapcat() {
    await this.webUi('/QQLogin/RestartNapCat');
    // A restart always invalidates the WebUI credential; force re-login on the next call.
    this.credential = '';
    for (let i = 0; i < 24; i += 1) {
      await sleep(i ? 250 : 1000);
      try {
        const state = await this.webUi('/QQLogin/CheckLoginStatus');
        if (!this.hasQqSession(state)) return;
      } catch { /* NapCat may still be restarting */ }
    }
    throw new Error('NapCat 重启后仍未确认退出登录');
  }

  /** Logs out any stale QQ session before a new QR is requested. */
  async clearStaleSession() {
    try {
      const state = await this.getLoginState();
      if (this.hasQqSession(state)) await this.logout();
    } catch (error) {
      if (/QQ Is Logined/i.test(error.message)) await this.logout();
    }
  }

  /** Builds the public, JSON-safe view of a task without exposing an obtained login code. */
  publicTask(task) {
    return {
      taskId: task.id,
      status: task.status,
      qrImage: task.qrImage,
      expiresAt: task.expiresAt,
      error: task.error || '',
      user: task.user || null,
      result: task.result ? { uin: task.result.uin, nickname: task.result.nickname } : null,
    };
  }

  /** Returns the task or throws when the id is unknown or already released. */
  task(id) {
    const task = this.tasks.get(String(id || ''));
    if (!task) throw new Error('登录任务不存在或已过期');
    return task;
  }

  /** Marks a task expired and releases its QQ session when the QR lifetime elapses. */
  async _expireTask(id) {
    const task = this.tasks.get(id);
    if (!task || task.result) return;
    task.status = 'expired';
    task.error = '二维码已过期，请重新获取';
    await this.release(id, '').catch(() => {});
  }

  /**
   * Creates a new scan-login task and returns its QR image as a data URL.
   * Any previous task or stale QQ session is cleared first; refresh=true forces a QR refresh
   * when the previous QR was already scanned or is close to expiry.
   */
  async createTask({ refresh = false } = {}) {
    const capability = this.capability();
    if (!capability.configured) throw new Error(`NapCat 扫码登录未配置：${capability.reasons.join('；')}`);
    const ttlMs = this.cfg.ttlMs;
    const active = this.tasks.get(this.activeTaskId);
    if (active && active.expiresAt > Date.now() && !active.result) return this.publicTask(active);
    if (active) {
      await this.release(active.id, active.status === 'confirmed' ? 'logout' : '').catch(() => {});
    }

    await this.clearStaleSession();
    if (refresh) {
      await this.webUi('/QQLogin/RefreshQRcode');
      await sleep(300);
    }
    let result;
    try {
      result = await this.webUi('/QQLogin/GetQQLoginQrcode');
    } catch (error) {
      if (/QQ Is Logined/i.test(error.message)) {
        await this.logout();
      } else if (refresh) {
        throw error;
      }
      await this.webUi('/QQLogin/RefreshQRcode');
      await sleep(300);
      result = await this.webUi('/QQLogin/GetQQLoginQrcode');
    }
    const raw = result.qrcode || result.qrCode || result.qrUrl || result.qr_url || result.image || result.base64;
    if (!raw) throw new Error('NapCat 未返回登录二维码');
    const qrImage = await toQrDataUrl(raw);

    const task = {
      id: crypto.randomBytes(18).toString('hex'),
      status: 'waiting_scan',
      qrImage,
      createdAt: Date.now(),
      expiresAt: Date.now() + ttlMs,
      user: null,
      result: null,
      error: '',
      codePromise: null,
      cleanupPromise: null,
      timer: null,
    };
    // The timer releases the task shortly after the QR lifetime so stale QQ sessions do not linger.
    task.timer = setTimeout(() => { void this._expireTask(task.id); }, ttlMs + 10);
    task.timer.unref?.();
    this.tasks.set(task.id, task);
    this.activeTaskId = task.id;
    return this.publicTask(task);
  }

  /**
   * Polls NapCat for the scan state of a task and updates it in place.
   * Confirmation is only accepted when NapCat reports isLogin and a non-empty QQ uin, so a
   * transient half-logged-in state cannot trigger the miniapp authorization prematurely.
   */
  async checkStatus(id) {
    const task = this.task(id);
    if (task.result) return this.publicTask(task);
    if (Date.now() > task.expiresAt) {
      if (task.timer) clearTimeout(task.timer);
      task.status = 'expired';
      task.error = task.error || '二维码已过期，请重新获取';
      void this.release(id, '').catch(() => {});
      return this.publicTask(task);
    }
    const state = await this.getLoginState();
    const text = `${state.status || ''} ${state.message || ''}`.toLowerCase();
    if (state.isLogin === true) {
      try {
        const info = normalizePayload(await this.webUi('/QQLogin/GetQQLoginInfo'));
        const user = {
          uin: String(info.uin || info.user_id || info.qq || '').trim(),
          nickname: String(info.nickname || info.nick || info.name || '').trim(),
        };
        if (user.uin) {
          task.user = user;
          task.status = 'confirmed';
        }
      } catch { /* profile may not be ready yet; next poll retries */ }
    } else if (/scanned|待确认|等待确认|已扫码/.test(text)) {
      task.status = 'scanned';
    } else if (/expired|timeout|过期|失效/.test(text)) {
      task.status = 'expired';
      task.error = '二维码已过期，请重新获取';
    }
    return this.publicTask(task);
  }

  /**
   * Obtains the farm miniapp authorization code for a confirmed task.
   * The plugin is polled until its QQNT misc service is ready, then /miniapp is called; on success
   * the NapCat QQ session is logged out asynchronously and the resulting code plus QQ identity
   * are cached on the task so repeated calls do not mint extra codes.
   */
  async fetchCode(id) {
    const task = this.task(id);
    if (task.result) return task.result;
    await this.checkStatus(id);
    if (task.status !== 'confirmed') throw new Error('请先完成 QQ 扫码确认');
    if (!task.codePromise) task.codePromise = this._requestMiniAppCode(task);
    return task.codePromise;
  }

  /** Calls the plugin /miniapp endpoint and schedules QQ logout cleanup after a code is returned. */
  async _requestMiniAppCode(task) {
    const cfg = this.cfg;
    let ready = false;
    for (let i = 0; i < PLUGIN_READY_ATTEMPTS; i += 1) {
      try {
        const health = await this.pluginRequest('/status', { method: 'GET', timeout: 5000 });
        if (health.ok === true && health.ready === true) {
          ready = true;
          break;
        }
      } catch { /* plugin may still be booting inside NapCat */ }
      await sleep(PLUGIN_READY_INTERVAL_MS);
    }
    if (!ready) {
      await this.release(task.id, 'logout').catch(() => {});
      throw new Error('QQ 已确认登录，但扫码插件上下文尚未就绪，请重试');
    }

    let result;
    try {
      result = await this.pluginRequest('/miniapp', {
        method: 'POST',
        body: { appId: cfg.appId, interactive: true },
        timeout: cfg.ttlMs,
      });
    } catch (error) {
      await this.release(task.id, 'logout').catch(() => {});
      throw new Error(`获取小程序授权 code 失败：${error.message}`);
    }
    const code = String(result.code || (result.operation === 'loginWithAppId' ? result.result : '') || '').trim();
    if (!result.ok || !code) {
      await this.release(task.id, 'logout').catch(() => {});
      throw new Error(result.error || 'NapCat 插件未返回小程序授权 code');
    }

    task.result = {
      code,
      uin: String(result.uin || task.user?.uin || '').trim(),
      nickname: String(result.nickname || task.user?.nickname || '').trim(),
    };
    task.status = 'done';
    if (task.timer) {
      clearTimeout(task.timer);
      task.timer = null;
    }
    // Free the QQ session right away so the player's own QQ client is not displaced; cleanup
    // failures keep the task around as cleanup_failed for diagnostics instead of hiding them.
    task.cleanupPromise = this.logout()
      .then(() => {
        this.tasks.delete(task.id);
        if (this.activeTaskId === task.id) this.activeTaskId = '';
      })
      .catch((error) => {
        task.status = 'cleanup_failed';
        task.error = error.message;
        this.logger.warn(`NapCat 注销失败：${error.message}`);
      });
    return task.result;
  }

  /** Releases the task's resources and QQ session according to its last scan state. */
  async release(id, cleanup = '') {
    const task = this.tasks.get(String(id || ''));
    if (!task) return;
    if (task.timer) {
      clearTimeout(task.timer);
      task.timer = null;
    }
    if (cleanup === 'logout') await this.logout();
    else if (cleanup === 'restart') await this.restartNapcat();
    this.tasks.delete(task.id);
    if (this.activeTaskId === task.id) this.activeTaskId = '';
  }

  /** Cancels an unfinished task and cleans up any partial QQ login in NapCat. */
  async cancel(id) {
    const task = this.tasks.get(String(id || ''));
    if (!task || task.result) return;
    const previous = task.status;
    task.status = 'cancelled';
    task.error = '';
    const cleanup = previous === 'confirmed' ? 'logout' : previous === 'scanned' ? 'restart' : '';
    await this.release(id, cleanup);
  }

  /** Stops timers and best-effort logs out any QQ session held by NapCat. */
  async dispose() {
    for (const task of this.tasks.values()) {
      if (task.timer) clearTimeout(task.timer);
    }
    this.tasks.clear();
    this.activeTaskId = '';
    try {
      const state = await this.getLoginState();
      if (this.hasQqSession(state)) await this.logout();
    } catch { /* NapCat may be unavailable during shutdown */ }
  }
}

module.exports = {
  NapCatAuth,
  resolveConfig,
  normalizePayload,
  toQrDataUrl,
  FARM_APP_ID,
};
