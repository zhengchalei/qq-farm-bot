'use strict';

/**
 * config.js defines the connection, pacing, device, and path settings shared by all modules.
 * The live server can override the client version through heartbeat replies, so the network
 * layer updates only this object and the TSDK runtime reads the same values for one session.
 */

const path = require('node:path');

/** Repository root used to resolve proto, asset, and runtime data paths. */
const ROOT = path.join(__dirname, '..');

/** Runtime data directory; FARM_DATA_DIR lets servers, Docker, and tests redirect session/state files. */
const DATA_DIR = process.env.FARM_DATA_DIR ? path.resolve(process.env.FARM_DATA_DIR) : path.join(ROOT, 'data');

/**
 * Runtime configuration. Pacing values follow the verified reference client: business RPCs
 * are serialized with a 250 ms baseline gap plus 0-150 ms jitter because the gateway silently
 * blacklists bursts that look unlike a real miniapp connection, which then shows up as
 * request timeouts followed by heartbeat timeouts.
 */
const CONFIG = {
  serverUrl: 'wss://gate-obt.nqf.qq.com/prod/ws',
  // Client version verified together with assets/tsdk.wasm (v3.9.0.1793764291).
  clientVersion: '1.18.2.25_20261218',
  platform: 'qq',
  os: 'iOS',

  heartbeatIntervalMs: 25000,
  rpcTimeoutMs: 20000,
  requestMinGapMs: 250,
  requestJitterMs: 150,
  // Minimum pause between two farm patrols; the patrol loop adds its own random jitter.
  farmPatrolIntervalMs: 4000,

  // Default fingerprint reported in the WebSocket query string and login body.
  device: {
    sysSoftware: 'iOS 26.2.1',
    deviceBrand: 'Apple',
    deviceModel: 'iPhone18,3',
    deviceId: 'iPhone X<iPhone18,3>',
    memory: '7672',
    network: 'wifi',
  },

  paths: {
    root: ROOT,
    protoDir: path.join(ROOT, 'proto'),
    tsdkWasm: path.join(ROOT, 'assets', 'tsdk.wasm'),
    gameConfigDir: path.join(ROOT, 'gameConfig'),
    dataDir: DATA_DIR,
    tsdkDataDir: path.join(DATA_DIR, 'tsdk'),
    sessionFile: path.join(DATA_DIR, 'session.json'),
    stateFile: path.join(DATA_DIR, 'state.json'),
    qrImage: path.join(DATA_DIR, 'login-qr.png'),
  },

  // Official TSDK build (QQ miniapp 1112386029); the sha256 pins the exact wasm file.
  tsdk: {
    version: 'v3.9.0.1793764291',
    sha256: '253033edbfa7bde60de71f198d207cc862b0db479ab843ec61099e1f24360165',
    appId: '1112386029',
    gameId: 3167,
    appKey: '0',
  },
};

/**
 * Parses a client version such as "1.18.0.6_20261201" into comparable parts and date.
 * Returns null when the string does not follow the version format advertised by the server.
 */
function parseClientVersion(value) {
  const match = String(value || '').trim().match(/^(\d+(?:\.\d+){2,4})_(\d{8})$/);
  return match ? { parts: match[1].split('.').map(Number), date: Number(match[2]) } : null;
}

/**
 * Orders two parsed versions by build date first and dotted parts second.
 * The network layer uses it to accept only server-advertised versions that are newer than
 * the running baseline, never a downgrade suggested by a stale reply.
 */
function compareClientVersion(a, b) {
  if (a.date !== b.date) return a.date - b.date;
  const width = Math.max(a.parts.length, b.parts.length);
  for (let i = 0; i < width; i += 1) {
    const delta = (a.parts[i] || 0) - (b.parts[i] || 0);
    if (delta !== 0) return delta;
  }
  return 0;
}

/**
 * Applies a server-advertised client version when it is valid and not older than the current
 * configured baseline. Returns the version now in effect and whether it changed.
 */
function adoptServerClientVersion(candidate, config = CONFIG) {
  const parsed = parseClientVersion(candidate);
  if (!parsed) return { version: config.clientVersion, changed: false };
  const current = parseClientVersion(config.clientVersion);
  if (current && compareClientVersion(parsed, current) <= 0) {
    return { version: config.clientVersion, changed: false };
  }
  const previous = config.clientVersion;
  config.clientVersion = String(candidate).trim();
  return { version: config.clientVersion, changed: true, previous };
}

module.exports = {
  CONFIG,
  ROOT,
  parseClientVersion,
  compareClientVersion,
  adoptServerClientVersion,
};
