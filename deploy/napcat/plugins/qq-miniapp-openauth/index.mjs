// NapCat plugin qq-miniapp-openauth: exposes token-protected HTTP routes that ask QQNT's
// NodeMiscService for a miniapp open-authorization code (used for appId 1112386029) and lets the
// caller log the headless QQ session out afterwards. The route contract and QQNT service calls
// follow the community qq-farm-bot integration verified with napcat-docker v4.18.42.
import fs from 'node:fs';
import os from 'node:os';
import path from 'node:path';

// Reads the plugin config written by the container entrypoint ({ token }).
function loadConfig(ctx) {
  try {
    return JSON.parse(fs.readFileSync(ctx.configPath, 'utf8')) || {};
  } catch {
    return {};
  }
}

// Converts arbitrary QQNT return values into JSON-safe debug data with depth and size caps.
function sanitize(value, seen = new WeakSet(), depth = 0) {
  if (value == null || ['string', 'number', 'boolean'].includes(typeof value)) return value;
  if (depth > 8 || typeof value !== 'object') return String(value);
  if (seen.has(value)) return '[circular]';
  seen.add(value);
  if (Array.isArray(value)) return value.slice(0, 100).map((item) => sanitize(item, seen, depth + 1));
  return Object.fromEntries(Object.keys(value).slice(0, 100).map((key) => {
    try {
      return [key, sanitize(value[key], seen, depth + 1)];
    } catch {
      return [key, '[unreadable]'];
    }
  }));
}

// Resolves the QQ NodeMiscService that exposes miniapp open-auth methods.
function miscService(ctx) {
  return ctx?.core?.context?.session?.getNodeMiscService?.();
}

// Resolves the QQ login service used for logging the headless session out.
function loginService(ctx) {
  return ctx?.core?.context?.session?.getLoginService?.()
    || ctx?.core?.context?.wrapper?.NodeIKernelLoginService?.get?.()
    || ctx?.core?.wrapper?.NodeIKernelLoginService?.get?.();
}

// Collects the currently logged-in QQ profile from NapCat's core objects.
function selfProfile(ctx) {
  const info = ctx?.core?.selfInfo || ctx?.core?.context?.selfInfo || ctx?.selfInfo || {};
  return {
    uin: String(info.uin || info.user_id || info.qq || '').trim(),
    nickname: String(info.nickname || info.nickName || info.nick || info.name || '').trim(),
  };
}

// Builds the offline() argument object used when only the session-level logout path exists.
function offlineArg(ctx, service) {
  const core = ctx?.core;
  const info = core?.selfInfo || {};
  const basic = core?.context?.basicInfoWrapper;
  const platform = process.platform === 'darwin' ? 4 : process.platform === 'linux' ? 5 : 3;
  const read = (fn, fallback = '') => {
    try { return fn() ?? fallback; } catch { return fallback; }
  };
  const accountPath = String(read(() => core.dataPath));
  const clientVer = String(read(() => basic?.getFullQQVersion?.()));
  const appid = String(read(() => basic?.QQVersionAppid));
  const platformName = process.platform === 'win32' ? 'Windows' : process.platform === 'darwin' ? 'macOS' : 'Linux';
  return {
    selfUin: String(info.uin || info.user_id || info.qq || ''),
    selfUid: String(info.uid || info.userUid || ''),
    desktopPathConfig: { account_path: accountPath },
    clientVer, a2: '', d2: '', d2Key: '', machineId: '', platform, platVer: platformName, appid,
    rdeliveryConfig: {
      appKey: '', systemId: 0, appId: '', logicEnvironment: '', platform, language: '',
      sdkVersion: '', userId: '', appVersion: '', osVersion: '', bundleId: '', serverUrl: '',
      fixedAfterHitKeys: [''],
    },
    defaultFileDownloadPath: path.join(accountPath, 'NapCat', 'temp'),
    deviceInfo: {
      guid: String(read(() => service?.getMachineGuid?.())),
      buildVer: clientVer, localId: 2052, devName: os.hostname(), devType: platformName,
      vendorName: '', osVer: platformName, vendorOsName: platformName, vendorType: 0, setMute: false,
    },
    deviceConfig: '{"appearance":{"isSplitViewMode":true},"msg":{}}',
  };
}

// Extracts an authorization code from the various QQNT OpenAuth result shapes.
function extractCode(value) {
  if (typeof value === 'string') return value.trim();
  if (!value || typeof value !== 'object') return '';
  const direct = String(value.code || value.authorizationCode || value.authCode || '').trim();
  return direct || extractCode(value.result) || extractCode(value.data);
}

// Returns an empty string for non-zero QQNT error codes, otherwise the extracted auth code.
function codeFrom(operation, value) {
  const err = Number(value?.errCode ?? value?.errorCode ?? value?.result?.errCode ?? 0);
  if (err !== 0) return '';
  return extractCode(operation === 'loginWithAppId' ? value?.result : value);
}

// Enforces bearer-token auth when a plugin token is configured; returns false after replying 401.
function authorized(req, res, token) {
  if (!token || req.headers.authorization === `Bearer ${token}`) return true;
  res.status(401).json({ ok: false, error: 'Unauthorized' });
  return false;
}

// Registers the plugin routes on NapCat's router when NapCat loads the plugin.
export async function plugin_init(ctx) {
  const token = String(loadConfig(ctx).token || '');

  ctx.router.getNoAuth('/status', async (req, res) => {
    if (!authorized(req, res, token)) return;
    const service = miscService(ctx);
    res.json({
      ok: true,
      ready: Boolean(service),
      ...selfProfile(ctx),
      methods: ['checkSessionForMiniApp', 'loginWithAppId', 'getOpenCodeWithAppId', 'getOpenAuth']
        .filter((name) => typeof service?.[name] === 'function'),
    });
  });

  ctx.router.postNoAuth('/miniapp', async (req, res) => {
    if (!authorized(req, res, token)) return;
    const appId = String(req.body?.appId || '');
    if (!/^\d{6,20}$/.test(appId)) return res.status(400).json({ ok: false, error: 'Invalid appId' });
    const service = miscService(ctx);
    if (!service) return res.status(503).json({ ok: false, error: 'QQ NodeMiscService is not ready' });
    const attempts = [];
    for (const operation of ['checkSessionForMiniApp', 'loginWithAppId', 'getOpenCodeWithAppId', 'getOpenAuth']) {
      if (typeof service[operation] !== 'function') continue;
      try {
        const value = operation === 'getOpenAuth' ? await service[operation](true, appId) : await service[operation](appId);
        const code = codeFrom(operation, value);
        attempts.push({ operation, result: sanitize(value) });
        if (code) return res.json({ ok: true, operation, code, ...selfProfile(ctx) });
      } catch (error) {
        attempts.push({ operation, error: error?.message || String(error) });
      }
    }
    res.status(502).json({ ok: false, error: 'QQNT OpenAuth methods returned no authorization code', attempts });
  });

  ctx.router.postNoAuth('/logout', async (req, res) => {
    if (!authorized(req, res, token)) return;
    const service = loginService(ctx);
    try {
      for (const method of ['offline', 'logout', 'logOut', 'signOut']) {
        if (typeof service?.[method] === 'function') {
          const result = await service[method]();
          return res.json({ ok: true, loggedOut: true, method, result: sanitize(result) });
        }
      }
      const session = ctx?.core?.context?.session;
      for (const method of ['offLine', 'offLineSync']) {
        if (typeof session?.[method] === 'function') {
          const result = await session[method](offlineArg(ctx, service));
          return res.json({ ok: true, loggedOut: true, method, result: sanitize(result) });
        }
      }
      res.status(503).json({ ok: false, error: 'NapCat logout method is unavailable' });
    } catch (error) {
      res.status(500).json({ ok: false, error: error?.message || String(error) });
    }
  });
}

// NapCat calls plugin_cleanup when unloading the plugin; no persistent resources are held.
export async function plugin_cleanup() {}
