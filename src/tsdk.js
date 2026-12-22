'use strict';

/**
 * tsdk.js wraps the official QQ miniapp TSDK WebAssembly build that the farm gateway expects.
 * Request bodies are encrypted with the wasm export table, the first post-login frame carries a
 * TSDK-issued auth_token bound to the player's open_id, and ACE anti-cheat data is produced and
 * consumed through the same runtime. Keeping these operations on one TsdkRuntime instance avoids
 * mixing wasm builds or identities, which would make gateway heartbeats fail validation.
 *
 * The wasm file is pinned by sha256 and loaded from assets/tsdk.wasm. The module emulates the
 * miniapp host imports (clock, files, device identity, version labels, runtime table, and TQOS
 * reporting) so the unmodified official binary can run under Node.js; the export letter mapping
 * matches the official JS wrapper for TSDK v3.9.0.1793764291, and host-side buffers are always
 * allocated through the wasm allocator so memory growth stays consistent.
 */

const crypto = require('node:crypto');
const fs = require('node:fs');
const https = require('node:https');
const os = require('node:os');
const path = require('node:path');
const { performance } = require('node:perf_hooks');

const { CONFIG } = require('./config');
const { createLogger } = require('./logger');

/** Metadata data-segment descriptor pre-decrypted by the host before wasm bootstrap. */
const MERGED_DATA_METADATA = [67371008, 404];
/** Key for the merged-data string table, as passed by the official JS wrapper. */
const MERGED_DATA_KEY = 1871261153;
/** 64-byte runtime fingerprint table returned to the wasm through host import k. */
const OFFICIAL_RUNTIME_TABLE = Buffer.from([
  93, 86, 110, 34, 65, 129, 8, 113, 53, 192, 121, 32, 86, 162, 255, 139,
  217, 70, 223, 0, 45, 176, 85, 103, 234, 116, 120, 194, 206, 7, 176, 222,
  56, 6, 161, 159, 154, 231, 93, 229, 39, 107, 197, 136, 167, 52, 155, 228,
  209, 117, 218, 8, 107, 241, 32, 62, 53, 200, 238,
]);

/** Wasm export letters mapped to semantic names for TSDK v3.9.0 builds. */
const OFFICIAL_EXPORTS = {
  memory: 'w',
  createStats: 'y',
  reportUrls: 'z',
  createBuffer: 'A',
  destroyBuffer: 'B',
  getResult: 'C',
  reportStackHash: 'D',
  sendStatus: 'E',
  setFeatureGrayValue: 'F',
  initRuntime: 'G',
  getEncryptedInitInfo: 'H',
  getMsgLen: 'I',
  getMsg: 'J',
  checkFuncArray: 'K',
  addJsInfo: 'L',
  sendHeartbeatTick: 'M',
  getDataToServer: 'N',
  sendDataFromServer: 'O',
  processReceivedData: 'P',
  sendToGs: 'Q',
  sendToGsFast: 'R',
  notify: 'S',
  notifyUpper: 'T',
  generateToken: 'aa',
  encryptData: 'ba',
  decryptData: 'ca',
  encryptDataV2: 'da',
  decryptDataV2: 'ea',
  detectSpeedHack: 'fa',
};

/** Exports that must exist before the runtime is allowed to bootstrap. */
const REQUIRED_EXPORTS = [
  'memory', 'createBuffer', 'destroyBuffer', 'getResult', 'initRuntime',
  'sendHeartbeatTick', 'getDataToServer', 'sendDataFromServer',
  'generateToken', 'encryptData', 'decryptData',
];

/** Computes the lowercase hex sha256 digest used to pin the wasm build. */
function sha256(buffer) {
  return crypto.createHash('sha256').update(buffer).digest('hex');
}

/** Coerces Buffer, Uint8Array, or array-like input into a Buffer without copying when possible. */
function asBuffer(value) {
  if (Buffer.isBuffer(value)) return value;
  if (value instanceof Uint8Array) return Buffer.from(value);
  if (value == null) return Buffer.alloc(0);
  return Buffer.from(value);
}

/** Runtime adapter around one instantiated official TSDK wasm module. */
class TsdkRuntime {
  /**
   * Creates an uninitialized runtime bound to the configured wasm build and data directory.
   * Initialization is explicit through init() so the caller can surface checksum or export
   * mismatches before any network traffic is attempted.
   */
  constructor(options = {}) {
    this.wasmPath = options.wasmPath || CONFIG.paths.tsdkWasm;
    this.version = options.version || CONFIG.tsdk.version;
    this.sha256 = options.sha256 || CONFIG.tsdk.sha256;
    this.appId = String(options.appId || CONFIG.tsdk.appId);
    this.gameId = Number(options.gameId || CONFIG.tsdk.gameId);
    this.appKey = String(options.appKey ?? CONFIG.tsdk.appKey);
    this.dataDir = options.dataDir || path.join(CONFIG.paths.tsdkDataDir, 'default');
    this.deviceInfo = options.deviceInfo || {};
    this.logger = options.logger || createLogger('tsdk');
    this.instance = null;
    this.exports = null;
    this.memory = null;
    this.ready = false;
    this.destroyed = false;
    this.initializing = null;
    this.initializedAt = 0;
    this.loadedSha256 = '';
    /** Generation counter for async server-time hints; stale HTTP replies compare against it. */
    this.serverTimeRequest = 0;
    /** Keys already reported through warnOnce, preventing repeated ACE noise in logs. */
    this.warned = new Set();
  }

  /** Emits a warning once per key because wasm host callbacks can repeat many times. */
  warnOnce(key, message) {
    if (this.warned.has(key)) return;
    this.warned.add(key);
    this.logger.warn(message);
  }

  /** Refreshes typed-array views after wasm calls that might grow or replace linear memory. */
  refreshViews() {
    if (!this.memory) throw new Error('TSDK memory is unavailable');
    this.u8 = new Uint8Array(this.memory.buffer);
    this.i32 = new Int32Array(this.memory.buffer);
    this.u32 = new Uint32Array(this.memory.buffer);
  }

  /** Validates that [ptr, ptr + length) lies inside current wasm linear memory. */
  ensureBounds(ptr, length = 1) {
    const start = Number(ptr);
    const size = Number(length);
    if (!Number.isInteger(start) || !Number.isInteger(size) || start < 0 || size < 0
      || start + size > this.memory.buffer.byteLength) {
      throw new RangeError(`TSDK memory out of bounds: ptr=${start}, length=${size}`);
    }
  }

  /** Reads a NUL-terminated UTF-8 string from wasm memory with a defensive length cap. */
  readCString(ptr, maxLength = 1024 * 1024) {
    this.refreshViews();
    this.ensureBounds(ptr, 1);
    const limit = Math.min(this.u8.length, ptr + maxLength);
    let end = ptr;
    while (end < limit && this.u8[end] !== 0) end += 1;
    if (end === limit) throw new Error('TSDK string is not null terminated');
    return Buffer.from(this.u8.subarray(ptr, end)).toString('utf8');
  }

  /** Writes a NUL-terminated UTF-8 string when it fits, returning bytes written or zero. */
  writeCString(value, ptr, capacity) {
    const data = Buffer.from(String(value), 'utf8');
    if (data.length + 1 > capacity) return 0;
    this.refreshViews();
    this.ensureBounds(ptr, capacity);
    this.u8.set(data, ptr);
    this.u8[ptr + data.length] = 0;
    return data.length + 1;
  }

  /** Writes raw bytes into wasm memory when they fit, returning bytes written or zero. */
  writeBytes(value, ptr, capacity) {
    const data = asBuffer(value);
    if (data.length > capacity) return 0;
    this.refreshViews();
    this.ensureBounds(ptr, capacity);
    this.u8.set(data, ptr);
    return data.length;
  }

  /**
   * Resolves a wasm-requested file path inside this runtime's data directory.
   * Paths escaping the directory are rejected because the host file imports are callable by wasm.
   */
  resolveDataPath(input) {
    const value = String(input || '').replaceAll('\\', '/');
    const relative = value.replace(/^\/+/, '');
    const target = path.resolve(this.dataDir, relative);
    const root = `${path.resolve(this.dataDir)}${path.sep}`;
    if (target !== path.resolve(this.dataDir) && !target.startsWith(root)) {
      throw new Error('TSDK file path escaped its data directory');
    }
    return target;
  }

  /**
   * Builds the host import object used to instantiate the wasm module.
   * Each import mirrors a miniapp capability: assertions abort, files map under dataDir, clocks
   * report nanoseconds, device and version strings feed fingerprinting, and the two network
   * imports only perform optional background reporting to the anti-cheat service.
   */
  createImports() {
    const runtime = this;
    // The wasm reads identity as one semicolon-delimited string; keep the official order.
    const device = () => {
      const model = runtime.deviceInfo.deviceModel || `${os.type()} ${os.arch()}`;
      const platform = runtime.deviceInfo.platform || process.platform;
      const system = runtime.deviceInfo.system || os.release();
      const brand = runtime.deviceInfo.deviceBrand || 'Node.js';
      const deviceId = runtime.deviceInfo.deviceId || '';
      const deviceMac = runtime.deviceInfo.deviceMac || '';
      const imei = runtime.deviceInfo.imei || '';
      return `${model};${platform};${system};${brand};${deviceId};${deviceMac};${imei};`;
    };
    const stringProvider = (value) => (ptr, capacity) => runtime.writeCString(value(), ptr, capacity);

    return {
      a: {
        a: (expr, file, line, func) => {
          const where = `${file ? runtime.readCString(file) : 'unknown'}:${line}${func ? ` ${runtime.readCString(func)}` : ''}`;
          throw new Error(`TSDK assertion: ${runtime.readCString(expr)} at ${where}`);
        },
        b: (filePtr, dataPtr, encodingPtr) => {
          try {
            const target = runtime.resolveDataPath(runtime.readCString(filePtr));
            fs.mkdirSync(path.dirname(target), { recursive: true });
            fs.writeFileSync(target, runtime.readCString(dataPtr), runtime.readCString(encodingPtr) || 'utf8');
            return 1;
          } catch (error) {
            runtime.warnOnce('file-write', `TSDK file write unavailable: ${error.message}`);
            return 0;
          }
        },
        c: (ptr, capacity) => {
          const stack = new Error('TSDK stack capture').stack || '';
          return runtime.writeCString(stack, ptr, capacity)
            ? Buffer.byteLength(stack, 'utf8') + 1 : 0;
        },
        d: stringProvider(() => runtime.version),
        e: () => {
          runtime.warnOnce('acevm', 'TSDK JS integrity VM is unavailable in Node.js; using the empty-result downgrade.');
          return 0;
        },
        f: () => runtime.warnOnce('sensors', 'TSDK touch and gyroscope input is unavailable in Node.js.'),
        g: (filePtr, outPtr, capacity, encodingPtr) => {
          try {
            const data = fs.readFileSync(
              runtime.resolveDataPath(runtime.readCString(filePtr)),
              runtime.readCString(encodingPtr) || 'utf8',
            );
            return runtime.writeCString(data, outPtr, capacity);
          } catch {
            return 0;
          }
        },
        h: (clockId, low, high, outPtr) => {
          if (clockId < 0 || clockId > 3) return 28;
          const value = Math.round((clockId === 0 ? Date.now() : performance.now()) * 1e6);
          runtime.refreshViews();
          runtime.ensureBounds(outPtr, 8);
          runtime.u32[outPtr >> 2] = value >>> 0;
          runtime.u32[(outPtr + 4) >> 2] = Math.floor(value / 0x100000000) >>> 0;
          return 0;
        },
        i: stringProvider(() => `${runtime.dataDir}${path.sep}`),
        j: stringProvider(device),
        k: (ptr, capacity) => runtime.writeBytes(OFFICIAL_RUNTIME_TABLE, ptr, capacity),
        l: () => 2,
        m: stringProvider(() => runtime.appId),
        n: stringProvider(() => runtime.appId),
        o: () => runtime.warnOnce('integrity-functions', 'TSDK mini-program function integrity checks are unavailable in Node.js.'),
        p: (filePtr) => {
          try {
            const stat = fs.statSync(runtime.resolveDataPath(runtime.readCString(filePtr)));
            if (!runtime.exports || !runtime.exports.createStats) return 0;
            return runtime.exports.createStats(
              stat.mode,
              Math.min(0x7FFFFFFF, stat.size),
              Math.floor(stat.atimeMs),
              Math.floor(stat.mtimeMs),
            );
          } catch {
            return 0;
          }
        },
        q: (outPtr) => {
          const generation = ++runtime.serverTimeRequest;
          runtime.refreshViews();
          runtime.ensureBounds(outPtr, 4);
          runtime.i32[outPtr >> 2] = Math.floor(Date.now() / 1000);
          // The wasm expects an asynchronous server clock hint; failures keep local time.
          https.get('https://api.anticheatexpert.com/test', { timeout: 3000 }, (response) => {
            response.resume();
            if (generation !== runtime.serverTimeRequest) return;
            const parsed = Date.parse(response.headers.date || '');
            runtime.refreshViews();
            if (parsed) runtime.i32[outPtr >> 2] = Math.floor(parsed / 1000);
          }).on('error', () => {});
          return 1;
        },
        r: (size) => {
          throw new Error(`TSDK cannot grow memory to ${size} bytes`);
        },
        s: () => Date.now(),
        t: (filePtr, dataPtr, encodingPtr) => {
          try {
            const target = runtime.resolveDataPath(runtime.readCString(filePtr));
            fs.mkdirSync(path.dirname(target), { recursive: true });
            fs.appendFileSync(target, runtime.readCString(dataPtr), runtime.readCString(encodingPtr) || 'utf8');
            return 1;
          } catch {
            return 0;
          }
        },
        u: () => {
          throw new Error('TSDK aborted');
        },
        v: (ptr, length) => {
          try {
            runtime.refreshViews();
            runtime.ensureBounds(ptr, length);
            const report = JSON.parse(Buffer.from(runtime.u8.subarray(ptr, ptr + length)).toString('utf8'));
            const body = typeof report.message === 'string' ? report.message : JSON.stringify(report.message ?? {});
            const request = https.request('https://api.anticheatexpert.com/tqos', {
              method: 'POST',
              headers: report.headers || {},
              timeout: 5000,
            }, (response) => response.resume());
            request.on('error', (error) => runtime.warnOnce('tqos', `TSDK TQOS report failed: ${error.message}`));
            request.end(body);
            return 1;
          } catch (error) {
            runtime.warnOnce('tqos', `TSDK TQOS report rejected: ${error.message}`);
            return 0;
          }
        },
      },
    };
  }

  /**
   * Resolves wasm export letters into semantic methods, throwing when a required symbol is absent.
   * A mismatch means the loaded wasm is not the pinned build or its export table changed.
   */
  bindExports(rawExports) {
    const bound = {};
    for (const [name, symbol] of Object.entries(OFFICIAL_EXPORTS)) {
      bound[name] = rawExports[symbol];
    }
    const missing = REQUIRED_EXPORTS.filter((name) => !bound[name]);
    if (missing.length) throw new Error(`TSDK exports mismatch: missing ${missing.join(', ')}`);
    return bound;
  }

  /**
   * Verifies the wasm checksum, instantiates it, decrypts its merged data segments, and creates
   * the runtime state for the configured game id. Concurrent callers share one initialization
   * promise; any failure destroys the runtime so a later call cannot observe half-built state.
   */
  async init() {
    if (this.ready) return this;
    if (this.initializing) return this.initializing;
    if (this.destroyed) throw new Error('TSDK runtime has been destroyed');

    this.initializing = (async () => {
      const startedAt = performance.now();
      const wasm = fs.readFileSync(this.wasmPath);
      const actualHash = sha256(wasm);
      if (actualHash !== this.sha256) {
        throw new Error(`TSDK WASM checksum mismatch: expected ${this.sha256}, got ${actualHash}`);
      }
      this.loadedSha256 = actualHash;
      fs.mkdirSync(this.dataDir, { recursive: true });
      const { instance } = await WebAssembly.instantiate(wasm, this.createImports());
      if (this.destroyed) throw new Error('TSDK runtime has been destroyed');
      this.instance = instance;
      this.memory = instance.exports[OFFICIAL_EXPORTS.memory];
      this.exports = this.bindExports(instance.exports);
      this.refreshViews();
      // Official merged-wasm bootstrap: decrypt the metadata chunk, let the wasm decrypt the
      // remaining data segments itself, then call its constructor export x().
      const decryptSegment = instance.exports.__mergewasm_shared____wasm_decrypt_strings;
      const decryptAllData = instance.exports.decrypt_all_data;
      if (typeof decryptSegment !== 'function' || typeof decryptAllData !== 'function') {
        throw new TypeError('TSDK merged-data decryptors are missing');
      }
      const [metadataPtr, metadataLength] = MERGED_DATA_METADATA;
      this.ensureBounds(metadataPtr, metadataLength);
      decryptSegment(metadataPtr, metadataLength, MERGED_DATA_KEY);
      decryptAllData();
      if (typeof instance.exports.x !== 'function') {
        throw new TypeError('TSDK runtime bootstrap export x is missing');
      }
      instance.exports.x();

      const key = this.allocCString(this.appKey);
      try {
        this.exports.initRuntime(this.gameId, key.ptr);
      } finally {
        this.free(key.ptr);
      }
      this.ready = true;
      this.initializedAt = Date.now();
      this.logger.info(`ACE 初始化成功：${this.version}，耗时 ${Math.round(performance.now() - startedAt)}ms`);
      return this;
    })().catch((error) => {
      this.logger.error(`ACE 初始化失败：${error.message}`);
      this.destroy();
      throw error;
    });
    return this.initializing;
  }

  /** Throws unless the runtime is initialized and not destroyed, guarding every wasm call. */
  assertReady() {
    if (!this.ready || !this.exports || this.destroyed) throw new Error('TSDK runtime is not ready');
  }

  /** Throws when destroy() has run, because wasm memory may already be gone. */
  assertNotDestroyed() {
    if (this.destroyed) throw new Error('TSDK runtime has been destroyed');
    if (!this.exports) throw new Error('TSDK runtime is not initialized');
  }

  /** Allocates wasm-owned memory of at least size bytes and returns its pointer. */
  alloc(length) {
    this.assertNotDestroyed();
    const size = Math.max(1, Number(length) || 0);
    const ptr = this.exports.createBuffer(size);
    if (!ptr) throw new Error(`TSDK failed to allocate ${size} bytes`);
    this.refreshViews();
    this.ensureBounds(ptr, size);
    return ptr;
  }

  /** Copies a buffer into fresh wasm-owned memory and returns its pointer and length. */
  allocBytes(value) {
    const data = asBuffer(value);
    const ptr = this.alloc(data.length || 1);
    if (data.length) this.u8.set(data, ptr);
    return { ptr, length: data.length };
  }

  /** Copies a NUL-terminated UTF-8 string into wasm-owned memory. */
  allocCString(value) {
    const data = Buffer.from(String(value), 'utf8');
    const ptr = this.alloc(data.length + 1);
    this.u8.set(data, ptr);
    this.u8[ptr + data.length] = 0;
    return { ptr, length: data.length };
  }

  /** Releases wasm-owned memory; zero pointers are ignored so callers can pass empty results. */
  free(ptr) {
    if (ptr && this.exports && this.exports.destroyBuffer) this.exports.destroyBuffer(ptr);
  }

  /**
   * Runs an in-place wasm transformation on a copied buffer and returns the transformed copy.
   * The wasm allocator is always freed in finally so failed calls do not leak linear memory.
   */
  transformInPlace(value, operation) {
    this.assertReady();
    const input = this.allocBytes(value);
    try {
      operation(input.ptr, input.length);
      this.refreshViews();
      this.ensureBounds(input.ptr, input.length);
      return Buffer.from(this.u8.subarray(input.ptr, input.ptr + input.length));
    } finally {
      this.free(input.ptr);
    }
  }

  /** Encrypts a protobuf request body with the official wasm transform. */
  encrypt(value) {
    return this.transformInPlace(value, this.exports.encryptData);
  }

  /** Decrypts a buffer produced by the official wasm transform, used for offline inspection. */
  decrypt(value) {
    return this.transformInPlace(value, this.exports.decryptData);
  }

  /**
   * Generates a TSDK token string for the given input value.
   * The wasm may return either a raw token or a JSON object with token and nonce fields.
   */
  generateToken(value) {
    this.assertReady();
    const input = this.allocBytes(value);
    let resultPtr = 0;
    try {
      resultPtr = this.exports.generateToken(input.ptr, input.length);
      if (!resultPtr) throw new Error('TSDK returned an empty token pointer');
      const text = this.readCString(resultPtr, 64 * 1024);
      let token = text;
      if (text.startsWith('{')) {
        const parsed = JSON.parse(text);
        token = String(parsed.token || '');
      }
      if (!token) throw new Error('TSDK returned an invalid token result');
      return token;
    } finally {
      this.free(input.ptr);
      this.free(resultPtr);
    }
  }

  /**
   * Rebinds the TSDK identity to the logged-in player's open_id and arms the one-shot gateway
   * credential. The network layer must call this after login and before the next request.
   */
  bindUser(openId) {
    this.assertReady();
    const value = String(openId || '').trim();
    if (!value) return false;
    const input = this.allocCString(value);
    try {
      // The official wrapper re-runs initRuntime with the user identity after AnoUserLogin.
      this.exports.initRuntime(this.gameId, input.ptr);
      return true;
    } finally {
      this.free(input.ptr);
    }
  }

  /** Returns the encrypted init credential sent as auth_token on the first post-login frame. */
  getEncryptedInitInfo() {
    this.assertReady();
    const ptr = this.exports.getEncryptedInitInfo();
    return ptr ? this.readCString(ptr, 64 * 1024) : '';
  }

  /** Drains one ACE payload queued by the wasm for upload to AceService.AntiData. */
  getDataToServer() {
    this.assertReady();
    const lengthPtr = this.alloc(4);
    try {
      this.refreshViews();
      this.i32[lengthPtr >> 2] = 0;
      const dataPtr = this.exports.getDataToServer(lengthPtr);
      this.refreshViews();
      const length = this.i32[lengthPtr >> 2];
      if (!dataPtr || length <= 0) return Buffer.alloc(0);
      this.ensureBounds(dataPtr, length);
      return Buffer.from(this.u8.subarray(dataPtr, dataPtr + length));
    } finally {
      this.free(lengthPtr);
    }
  }

  /** Feeds an AceService.AntiData reply payload back into the ACE state machine. */
  sendDataFromServer(value) {
    this.assertReady();
    const input = this.allocBytes(value);
    try {
      this.exports.sendDataFromServer(input.ptr, input.length);
    } finally {
      this.free(input.ptr);
    }
  }

  /** Advances the ACE heartbeat state; called every heartbeat interval by AceKeeper. */
  heartbeatTick() {
    this.assertReady();
    this.exports.sendHeartbeatTick();
  }

  /** Lets ACE process inbound server data and timers; called on every poll tick. */
  processReceivedData() {
    this.assertReady();
    this.exports.processReceivedData();
  }

  /** Sends the delayed ACE status snapshot expected by the anti-cheat backend. */
  sendStatus() {
    this.assertReady();
    this.exports.sendStatus();
  }

  /** Reports elapsed time so ACE can flag clock manipulation (speed hacks). */
  detectSpeedHack(elapsedMs) {
    this.assertReady();
    if (typeof this.exports.detectSpeedHack === 'function') {
      this.exports.detectSpeedHack(Math.max(0, Math.floor(Number(elapsedMs) || 0)));
    }
  }

  /** Submits JS function sources for the ACE integrity check when the export exists. */
  checkFunctionArray(functions, type) {
    this.assertReady();
    const values = (functions || [])
      .filter((value) => typeof value === 'function' || typeof value === 'string')
      .map((value) => (typeof value === 'function' ? value.toString() : value));
    if (!values.length) return;

    const strings = values.map((value) => this.allocCString(value));
    const pointers = this.alloc(strings.length * 4);
    try {
      this.refreshViews();
      strings.forEach((value, index) => {
        this.u32[(pointers >> 2) + index] = value.ptr;
      });
      this.exports.checkFuncArray(pointers, strings.length, Number(type) || 0);
    } finally {
      strings.forEach((value) => this.free(value.ptr));
      this.free(pointers);
    }
  }

  /** Returns the ACE result vector, used only for diagnostics. */
  getResult() {
    this.assertReady();
    const ptr = this.exports.getResult();
    if (!ptr) return [];
    this.refreshViews();
    this.ensureBounds(ptr, 64);
    return Array.from(this.u8.subarray(ptr, ptr + 64));
  }

  /** Returns a diagnostic snapshot of the runtime state and pinned build identity. */
  getStatus() {
    return {
      version: this.version,
      wasmPath: this.wasmPath,
      wasmSha256: this.loadedSha256,
      ready: this.ready,
      destroyed: this.destroyed,
      initializedAt: this.initializedAt,
      memoryBytes: this.memory ? this.memory.buffer.byteLength : 0,
    };
  }

  /** Releases wasm references; the instance cannot be re-initialized after destruction. */
  destroy() {
    this.ready = false;
    this.destroyed = true;
    this.serverTimeRequest += 1;
    this.instance = null;
    this.exports = null;
    this.memory = null;
    this.u8 = null;
    this.i32 = null;
    this.u32 = null;
  }
}

module.exports = { TsdkRuntime, OFFICIAL_EXPORTS, OFFICIAL_RUNTIME_TABLE };
