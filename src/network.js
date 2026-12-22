'use strict';

/**
 * network.js owns the farm gateway WebSocket session: connecting, PlayerLogin, encrypted RPC
 * framing, reply correlation, heartbeat, server pushes, and ACE keepalive. Every outbound frame
 * is a gatepb.Message whose body is encrypted by the pinned TSDK runtime and whose auth_token is
 * the one-shot TSDK credential after login or a random AceManager-shaped token afterwards.
 *
 * Business RPCs are serialized through one chain with a 250 ms baseline gap plus 0-150 ms jitter,
 * while login, heartbeat, and ACE traffic bypass that chain. This split mirrors a real miniapp's
 * request pacing and keeps control traffic alive: the gateway silently blacklists bursty clients,
 * which then only shows up as RPC timeouts followed by missed heartbeats. Pending requests are
 * keyed by client_seq and rejected together when the socket closes so no caller hangs forever.
 */

const EventEmitter = require('node:events');
const path = require('node:path');
const WebSocket = require('ws');

const { CONFIG, adoptServerClientVersion } = require('./config');
const { createLogger } = require('./logger');
const { loadProto, encode, decode } = require('./proto');
const { TsdkRuntime } = require('./tsdk');
const { AceKeeper } = require('./ace');
const {
  toLong, toNum, syncServerTime, sleep, createGatewayToken,
} = require('./util');

/** WebSocket close codes that should not trigger a reconnect hint. */
const OPEN = 1;

/** Events emitted by FarmClient: ready, close, kickout, lands, items, basic, notify. */

/** Client for one logged-in farm gateway session. */
class FarmClient extends EventEmitter {
  /**
   * Creates a disconnected client using the shared CONFIG unless config overrides are supplied.
   * The optional tsdk instance lets tests or callers reuse one initialized runtime; otherwise a
   * new TsdkRuntime is created lazily on connect.
   */
  constructor(options = {}) {
    super();
    this.config = { ...CONFIG, ...(options.config || {}) };
    this.logger = options.logger || createLogger('network');
    this.tsdk = options.tsdk || null;
    this.ace = null;
    this.ws = null;
    this.clientSeq = 1;
    this.serverSeq = 0;
    /** Pending RPCs keyed by client_seq: { resolve, reject, timer, service, method }. */
    this.pending = new Map();
    /** Latest known player profile; updated from PlayerLogin and server notifications. */
    this.state = {
      gid: 0,
      name: '',
      level: 0,
      gold: 0,
      exp: 0,
      coupon: 0,
      diamond: 0,
      goldBean: 0,
      openId: '',
      avatar: '',
      loginMode: '',
      unlockedSceneIds: [],
      clientVersion: this.config.clientVersion,
    };
    this.connected = false;
    this.ready = false;
    this.initialGateToken = '';
    this.heartbeatTimer = null;
    this.lastHeartbeatReplyAt = 0;
    this.lastInboundAt = 0;
    this.heartbeatMisses = 0;
    /** Tail of the serialized business RPC chain; control traffic never awaits it. */
    this.businessChain = Promise.resolve();
    this.lastBusinessSentAt = 0;
    this.closing = false;
    /** Resolver for the connect() promise while login is in flight. */
    this.connectWaiter = null;
  }

  /** Returns true when the socket is open and login has completed. */
  isConnected() {
    return !!(this.ws && this.ws.readyState === OPEN && this.ready);
  }

  /** Returns a shallow copy of the player state for callers that only display it. */
  getUserState() {
    return { ...this.state };
  }

  /**
   * Opens the gateway WebSocket with the given login code and resolves after PlayerLogin succeeds.
   * TSDK initializes on socket open, then PlayerLogin runs as a control-priority RPC; any socket
   * error, close, login rejection, or timeout before ready rejects the returned promise.
   */
  async connect(code, options = {}) {
    if (!code) throw new Error('connect() requires a login code');
    if (this.ws) this.close('重新连接');
    await loadProto();
    if (!this.tsdk) {
      this.tsdk = new TsdkRuntime({
        dataDir: path.join(this.config.paths.tsdkDataDir, 'default'),
        wasmPath: this.config.paths.tsdkWasm,
        logger: createLogger('tsdk'),
      });
    }
    this.closing = false;
    const timeoutMs = Number(options.timeoutMs) || 30000;
    const { platform, os, clientVersion, serverUrl } = this.config;
    const url = `${serverUrl}?platform=${platform}&os=${os}&ver=${clientVersion}&code=${encodeURIComponent(code)}&openID=`;
    const resourceVersion = clientVersion.split('_')[0];
    const headers = {
      Origin: 'https://gate-obt.nqf.qq.com',
      Referer: `https://appservice.qq.com/1112386029/${resourceVersion}/page-frame.html`,
    };

    return new Promise((resolve, reject) => {
      const timer = setTimeout(() => {
        // Cleanup failures must never escape the timer callback and crash the process.
        this._settleConnect(new Error('连接或登录超时'));
        try {
          this.close('登录超时');
        } catch (error) {
          this.logger.warn(`连接超时清理异常: ${error.message}`);
        }
      }, timeoutMs);
      this.connectWaiter = {
        resolve: (value) => { clearTimeout(timer); resolve(value); },
        reject: (error) => { clearTimeout(timer); reject(error); },
      };

      this.logger.info(`连接网关 ${serverUrl} (ver=${clientVersion})`);
      const ws = new WebSocket(url, { headers, handshakeTimeout: 15000 });
      this.ws = ws;
      ws.binaryType = 'arraybuffer';

      ws.on('open', () => {
        if (this.ws !== ws) return;
        this.lastInboundAt = Date.now();
        this.logger.info('WebSocket 已连接，初始化 TSDK 并登录…');
        this._onOpen().catch((error) => this._failSession(`登录流程失败: ${error.message}`));
      });
      ws.on('message', (data) => {
        if (this.ws !== ws) return;
        this._handleMessage(Buffer.isBuffer(data) ? data : Buffer.from(data));
      });
      ws.on('close', (wsCode) => {
        if (this.ws !== ws) return;
        this.logger.warn(`WebSocket 已关闭 (code=${wsCode})`);
        this._handleClose(`连接关闭 code=${wsCode}`);
      });
      ws.on('error', (error) => {
        if (this.ws !== ws) return;
        this.logger.warn(`WebSocket 错误: ${error.message}`);
        this._handleClose(error.message);
      });
    });
  }

  /** Resolves or rejects the pending connect() promise exactly once. */
  _settleConnect(error, value) {
    const waiter = this.connectWaiter;
    if (!waiter) return;
    this.connectWaiter = null;
    if (error) waiter.reject(error);
    else waiter.resolve(value);
  }

  /** Aborts a session that failed after the socket opened, rejecting connect() and pending RPCs. */
  _failSession(reason) {
    this.logger.error(reason);
    this._settleConnect(new Error(reason));
    this.close(reason);
  }

  /** Initializes TSDK if needed and sends PlayerLogin on a freshly opened socket. */
  async _onOpen() {
    await this.tsdk.init();
    await this._sendLogin();
  }

  /** Builds and encodes the modern PlayerLoginRequest for the configured client version. */
  _buildPlayerLoginBody() {
    return encode('gamepb.userpb.PlayerLoginRequest', {
      sharer_id: toLong(0),
      sharer_open_id: '',
      // The verified reference client reports Windows here while the URL keeps os=iOS.
      device_info: {
        client_version: this.config.clientVersion,
        sys_software: 'Windows',
      },
      share_cfg_id: toLong(0),
      scene_id: '1234567',
      report_data: {
        callback: '', cd_extend_info: '', click_id: '', clue_token: '',
        minigame_channel: 'other-qq', minigame_platid: 2, req_id: '', trackid: '',
      },
      share_key: '',
      game_scene_id: 1,
    });
  }

  /**
   * Sends PlayerLogin and applies the reply to the session state.
   * A successful reply binds the TSDK identity to the player's open_id, arms the one-shot
   * auth_token for the next frame, starts heartbeat and ACE schedules, and resolves connect().
   */
  async _sendLogin() {
    const body = this._buildPlayerLoginBody();
    const { body: replyBody } = await this._sendControl(
      'gamepb.userpb.UserService', 'PlayerLogin', body, this.config.rpcTimeoutMs,
    );
    const reply = decode('gamepb.userpb.PlayerLoginReply', replyBody);
    const basic = reply.basic;
    if (!basic || toNum(basic.gid) <= 0) throw new Error('登录响应缺少有效账号信息');

    this.state.loginMode = 'player';
    this.state.unlockedSceneIds = (reply.unlocked_scene_ids || []).map(toNum);
    this.state.gid = toNum(basic.gid);
    this.state.name = basic.name || '未知';
    this.state.level = toNum(basic.level);
    this.state.gold = toNum(basic.gold);
    this.state.exp = toNum(basic.exp);
    this.state.openId = String(basic.open_id || '').trim();
    this.state.avatar = String(basic.avatar_url || '').trim();
    if (reply.time_now_millis) syncServerTime(reply.time_now_millis);
    this._applyVersionInfo(reply.version_info, '登录');

    if (this.tsdk && this.tsdk.ready && this.state.openId) {
      this.tsdk.bindUser(this.state.openId);
      this.initialGateToken = this.tsdk.getEncryptedInitInfo();
      this.logger.debug(`ACE 用户身份已绑定，初始化凭据长度 ${this.initialGateToken.length}`);
    }

    this.ready = true;
    this.connected = true;
    this.lastHeartbeatReplyAt = Date.now();
    this.heartbeatMisses = 0;
    this.state.clientVersion = this.config.clientVersion;
    this.logger.info(`登录成功：${this.state.name} (Lv${this.state.level}) GID=${this.state.gid} 金币=${this.state.gold} 场景=${this.state.unlockedSceneIds.join(',') || '1'}`);
    this.startHeartbeat();
    this.startAce();
    this._settleConnect(null, this.getUserState());
    this.emit('ready', this.getUserState());
  }

  /** Adopts a newer client version advertised by the server and logs the change. */
  _applyVersionInfo(versionInfo, source) {
    if (!versionInfo) return;
    for (const candidate of [versionInfo.version_force, versionInfo.version_recommend]) {
      const result = adoptServerClientVersion(candidate, this.config);
      if (result.changed) {
        this.state.clientVersion = result.version;
        this.logger.info(`${source}版本信息更新客户端版本：${result.previous} -> ${result.version}`);
      }
      if (result.changed) break;
    }
  }

  /**
   * Sends one business RPC through the serialized, jittered chain and resolves with its reply.
   * The chain waits for the previous business call to settle and for the pacing gap, so bursts
   * from parallel callers reach the gateway spaced like real player requests.
   */
  request(service, method, body, options = {}) {
    const run = async () => {
      const minGap = this.config.requestMinGapMs + Math.random() * this.config.requestJitterMs;
      const wait = this.lastBusinessSentAt + minGap - Date.now();
      if (wait > 0) await sleep(wait);
      if (!this.isConnected()) throw new Error(`连接未就绪: ${service}.${method}`);
      this.lastBusinessSentAt = Date.now();
      return this._dispatch(service, method, body, options.timeout || this.config.rpcTimeoutMs);
    };
    const result = this.businessChain.then(run, run);
    // Keep the chain alive after failures so later requests still run in order.
    this.businessChain = result.then(() => undefined, () => undefined);
    return result;
  }

  /** Sends a business RPC and decodes its reply with the named protobuf type. */
  async call(service, method, requestType, replyType, payload, options = {}) {
    const body = requestType ? encode(requestType, payload || {}) : Buffer.alloc(0);
    const { body: replyBody } = await this.request(service, method, body, options);
    return replyType ? decode(replyType, replyBody) : replyBody;
  }

  /** Sends a control-priority RPC immediately, bypassing the business pacing chain. */
  _sendControl(service, method, body, timeoutMs) {
    return this._dispatch(service, method, body, timeoutMs || this.config.rpcTimeoutMs);
  }

  /**
   * Frames, encrypts, sends, and tracks one RPC. The auth_token slot is consumed exactly once
   * after login; later frames carry a freshly generated random token. Replies are matched by
   * client_seq, and a per-request timer rejects it if the gateway never answers.
   */
  async _dispatch(service, method, body, timeoutMs) {
    if (!this.ws || this.ws.readyState !== OPEN) throw new Error(`连接未打开: ${method}`);
    const seq = this.clientSeq;
    this.clientSeq += 1;

    let finalBody = body && body.length ? Buffer.from(body) : Buffer.alloc(0);
    if (finalBody.length) finalBody = Buffer.from(await this.tsdk.encrypt(finalBody));
    if (!this.ws || this.ws.readyState !== OPEN) throw new Error(`连接已关闭: ${method}`);

    const gatewayToken = this.initialGateToken || createGatewayToken();
    this.initialGateToken = '';
    const frame = encode('gatepb.Message', {
      meta: {
        service_name: service,
        method_name: method,
        message_type: 1,
        client_seq: toLong(seq),
        server_seq: toLong(this.serverSeq),
      },
      body: finalBody,
      auth_token: gatewayToken,
    });

    return new Promise((resolve, reject) => {
      const timer = setTimeout(() => {
        this.pending.delete(seq);
        reject(new Error(`请求超时: ${service}.${method} (seq=${seq})`));
      }, timeoutMs);
      this.pending.set(seq, { resolve, reject, timer, service, method });
      try {
        this.ws.send(frame);
      } catch (error) {
        clearTimeout(timer);
        this.pending.delete(seq);
        reject(error);
      }
    });
  }

  /**
   * Decodes one inbound gate frame and routes it by message_type: responses settle the pending
   * request with the same client_seq, notifications are unpacked into EventMessage events.
   * Any frame refreshes the liveness timestamp so idle sessions with pushes are not misjudged.
   */
  _handleMessage(buffer) {
    this.lastInboundAt = Date.now();
    let msg;
    try {
      msg = decode('gatepb.Message', buffer);
    } catch (error) {
      this.logger.warn(`GateMessage 解码失败: ${error.message}`);
      return;
    }
    const meta = msg.meta;
    if (!meta) return;
    const serverSeq = toNum(meta.server_seq);
    if (serverSeq > this.serverSeq) this.serverSeq = serverSeq;

    const messageType = Number(meta.message_type) || 0;
    if (messageType === 3) {
      this._handleNotify(msg);
      return;
    }
    if (messageType !== 2) return;

    const seq = toNum(meta.client_seq);
    const entry = this.pending.get(seq);
    const errorCode = toNum(meta.error_code);
    if (!entry) {
      if (errorCode !== 0) {
        this.logger.warn(`未匹配的错误回包: ${meta.service_name}.${meta.method_name} code=${errorCode} ${meta.error_message || ''}`);
      }
      return;
    }
    this.pending.delete(seq);
    clearTimeout(entry.timer);
    if (errorCode !== 0) {
      const detail = meta.error_message ? ` ${meta.error_message}` : '';
      entry.reject(new Error(`${entry.service}.${entry.method} 错误: code=${errorCode}${detail}`));
    } else {
      entry.resolve({ body: Buffer.from(msg.body || []), meta });
    }
  }

  /**
   * Unpacks a gate notification (EventMessage) and updates local state for the events the tool
   * consumes. Unknown notification types are still re-emitted as raw "notify" events so future
   * features can decode them without changing the transport.
   */
  _handleNotify(msg) {
    if (!msg.body || !msg.body.length) return;
    let event;
    try {
      event = decode('gatepb.EventMessage', Buffer.from(msg.body));
    } catch (error) {
      this.logger.warn(`EventMessage 解码失败: ${error.message}`);
      return;
    }
    const type = event.message_type || '';
    const eventBody = Buffer.from(event.body || []);
    this.emit('notify', { type, body: eventBody });

    try {
      if (type.includes('Kickout')) {
        const notify = decode('gatepb.KickoutNotify', eventBody);
        const reason = notify.reason_message || '未知';
        this.logger.warn(`被踢下线：${reason}`);
        this.emit('kickout', { type, reason });
        this.close(`被踢下线：${reason}`);
        return;
      }
      if (type.includes('LandsNotify')) {
        const notify = decode('gamepb.plantpb.LandsNotify', eventBody);
        const hostGid = toNum(notify.host_gid);
        const lands = notify.lands || [];
        if (lands.length && (hostGid === this.state.gid || hostGid === 0)) {
          this.emit('lands', { hostGid, lands });
        }
        return;
      }
      if (type.includes('ItemNotify')) {
        const notify = decode('gamepb.itempb.ItemNotify', eventBody);
        const changes = notify.items || [];
        for (const change of changes) {
          const item = change.item;
          if (!item) continue;
          const id = toNum(item.id);
          const count = toNum(item.count);
          const delta = toNum(change.delta);
          if (id === 1101) {
            // Item id 1101 is the authoritative total experience value.
            this.state.exp = count > 0 ? count : Math.max(0, this.state.exp + delta);
          } else if (id === 1 || id === 1001) {
            if (count > 0 || delta >= 0) this.state.gold = Math.max(0, (count > 0 ? count : this.state.gold + delta));
          } else if (id === 1002) {
            this.state.coupon = Math.max(0, (count > 0 ? count : this.state.coupon + delta));
          } else if (id === 1004) {
            this.state.diamond = Math.max(0, (count > 0 ? count : this.state.diamond + delta));
          } else if (id === 1005) {
            this.state.goldBean = Math.max(0, (count > 0 ? count : this.state.goldBean + delta));
          }
        }
        if (changes.length) this.emit('items', changes);
        return;
      }
      if (type.includes('BasicNotify')) {
        const notify = decode('gamepb.userpb.BasicNotify', eventBody);
        const basic = notify.basic;
        if (basic) {
          const oldLevel = this.state.level;
          if (basic.level !== undefined) this.state.level = toNum(basic.level) || this.state.level;
          if (basic.gold !== undefined) this.state.gold = toNum(basic.gold);
          if (basic.exp !== undefined) this.state.exp = toNum(basic.exp);
          if (this.state.level !== oldLevel) this.logger.info(`升级：Lv${oldLevel} -> Lv${this.state.level}`);
          this.emit('basic', basic);
        }
        return;
      }
    } catch (error) {
      this.logger.warn(`通知 ${type} 处理失败: ${error.message}`);
    }
  }

  /** Starts the periodic heartbeat that reports gid + client version and syncs server time. */
  startHeartbeat() {
    if (this.heartbeatTimer) clearInterval(this.heartbeatTimer);
    this.heartbeatTimer = setInterval(() => this._heartbeat(), this.config.heartbeatIntervalMs);
  }

  /**
   * Sends one Heartbeat RPC and records liveness. Consecutive failures are counted but do not
   * force a disconnect on their own; the socket close handler owns teardown.
   */
  async _heartbeat() {
    if (!this.isConnected()) return;
    try {
      const body = encode('gamepb.userpb.HeartbeatRequest', {
        gid: toLong(this.state.gid),
        client_version: this.config.clientVersion,
        field_3: toLong(0),
      });
      const { body: replyBody } = await this._sendControl('gamepb.userpb.UserService', 'Heartbeat', body, 20000);
      const reply = decode('gamepb.userpb.HeartbeatReply', replyBody);
      this.lastHeartbeatReplyAt = Date.now();
      this.heartbeatMisses = 0;
      if (reply.server_time) syncServerTime(reply.server_time);
      this._applyVersionInfo(reply.version_info, '心跳');
    } catch (error) {
      this.heartbeatMisses += 1;
      this.logger.warn(`心跳失败(${this.heartbeatMisses}): ${error.message}`);
    }
  }

  /** Starts the ACE keeper that drains anti-cheat uploads through AceService.AntiData. */
  startAce() {
    if (this.ace) this.ace.stop('重新启动');
    this.ace = new AceKeeper({
      runtime: this.tsdk,
      isConnected: () => this.isConnected(),
      logger: createLogger('ace'),
      uploadAntiData: async (payload) => {
        const body = encode('gamepb.acepb.AntiDataRequest', { data: payload });
        const { body: replyBody } = await this._sendControl('gamepb.acepb.AceService', 'AntiData', body, 10000);
        return decode('gamepb.acepb.AntiDataReply', replyBody);
      },
    });
    this.ace.start();
  }

  /** Stops timers, releases the socket, and rejects every pending RPC with the given reason. */
  close(reason = '主动关闭') {
    this.closing = true;
    this.ready = false;
    this.connected = false;
    if (this.heartbeatTimer) {
      clearInterval(this.heartbeatTimer);
      this.heartbeatTimer = null;
    }
    if (this.ace) {
      this.ace.stop(reason);
      this.ace = null;
    }
    const ws = this.ws;
    this.ws = null;
    if (ws) {
      ws.removeAllListeners();
      try { ws.close(); } catch { /* socket already closed */ }
    }
    this._rejectPending(reason);
    this._settleConnect(new Error(reason));
  }

  /** Tears down after a socket error/close and notifies connect() waiters. */
  _handleClose(reason) {
    const wasReady = this.ready;
    this.close(reason);
    if (wasReady) this.emit('close', { reason });
  }

  /** Rejects and clears all in-flight RPCs; used on close so callers never await forever. */
  _rejectPending(reason) {
    const entries = Array.from(this.pending.values());
    this.pending.clear();
    for (const entry of entries) {
      clearTimeout(entry.timer);
      entry.reject(new Error(`${entry.service}.${entry.method} 已中断: ${reason}`));
    }
  }
}

module.exports = { FarmClient };
