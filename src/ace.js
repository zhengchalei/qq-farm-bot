'use strict';

/**
 * ace.js drives the periodic anti-cheat (ACE) work required by the farm gateway session.
 * The TSDK wasm exposes several clocks and queues: inbound-data processing, heartbeat ticks,
 * delayed status snapshots, function-integrity checks, speed-hack reports, and the upload queue
 * drained through AceService.AntiData. AceKeeper schedules each one with a single timer slot so
 * a slow AntiData round trip can never stack overlapping polls, and failed uploads back off
 * exponentially while the rest of the schedule continues, because dropping the local timers
 * would make the session look dead to the anti-cheat backend.
 */

const { createLogger } = require('./logger');

/** Default cadence values observed in the reference client for one ACE session. */
const DEFAULTS = {
  processIntervalMs: 5000,
  heartbeatIntervalMs: 25000,
  pollIntervalMs: 5000,
  speedCheckIntervalMs: 30000,
  statusDelayMs: 150000,
  functionCheckDelayMs: 180000,
  maxBackoffMs: 30000,
};

/** Timer-driven controller that keeps TSDK anti-cheat state flowing for one connection. */
class AceKeeper {
  /**
   * Creates a keeper bound to one TsdkRuntime and one anti-data request function.
   * uploadAntiData must resolve with the decoded AntiDataReply bytes ({ data }) and reject on
   * transport or gateway errors; isConnected lets the poll loop pause while reconnecting.
   */
  constructor(options) {
    this.runtime = options.runtime;
    this.uploadAntiData = options.uploadAntiData;
    this.isConnected = options.isConnected || (() => true);
    this.logger = options.logger || createLogger('ace');
    this.options = { ...DEFAULTS, ...(options.options || {}) };
    this.running = false;
    this.pollInFlight = false;
    this.failures = 0;
    this.uploadCount = 0;
    this.lastUploadAt = 0;
    /** Active timeout handles keyed by task name, cleared together on stop. */
    this.timers = new Map();
  }

  /** Starts all ACE schedules if the keeper is not already running. */
  start() {
    if (this.running) return;
    if (!this.runtime || !this.runtime.ready) throw new Error('Cannot start ACE before TSDK is ready');
    this.running = true;
    const { options } = this;

    this.every('process_received_data', options.processIntervalMs, () => {
      try {
        this.runtime.processReceivedData();
      } catch (error) {
        this.logger.warn(`ACE 数据处理失败：${error.message}`);
      }
    });
    this.every('heartbeat_tick', options.heartbeatIntervalMs, () => {
      try {
        this.runtime.heartbeatTick();
      } catch (error) {
        this.logger.warn(`ACE 心跳失败：${error.message}`);
      }
    });
    let lastSpeedCheckAt = Date.now();
    this.every('speed_hack_check', options.speedCheckIntervalMs, () => {
      const now = Date.now();
      try {
        this.runtime.detectSpeedHack(now - lastSpeedCheckAt);
      } catch (error) {
        this.logger.warn(`ACE 测速检查失败：${error.message}`);
      }
      lastSpeedCheckAt = now;
    });
    this.after('send_status', options.statusDelayMs, () => {
      try {
        this.runtime.sendStatus();
      } catch (error) {
        this.logger.warn(`ACE 状态上报失败：${error.message}`);
      }
    });
    this.after('function_check', options.functionCheckDelayMs, () => {
      try {
        this.runtime.checkFunctionArray([
          this.runtime.processReceivedData,
          this.runtime.heartbeatTick,
          this.runtime.getDataToServer,
          this.runtime.sendDataFromServer,
        ], 0);
      } catch (error) {
        this.logger.warn(`ACE 函数完整性检查失败：${error.message}`);
      }
    });
    this.schedulePoll(options.pollIntervalMs);
  }

  /** Runs callback immediately on start and then repeatedly with a fresh timeout each time. */
  every(name, intervalMs, callback) {
    const tick = () => {
      if (!this.running) return;
      callback();
      if (!this.running) return;
      this.timers.set(name, setTimeout(tick, intervalMs));
    };
    this.timers.set(name, setTimeout(tick, intervalMs));
  }

  /** Runs callback once after delayMs unless the keeper has stopped before then. */
  after(name, delayMs, callback) {
    this.timers.set(name, setTimeout(() => {
      if (!this.running) return;
      callback();
    }, delayMs));
  }

  /** Schedules the next poll attempt, replacing any previous poll timer. */
  schedulePoll(delayMs) {
    if (!this.running) return;
    this.timers.set('poll', setTimeout(() => this.poll(), delayMs));
  }

  /**
   * Drains one ACE upload payload and feeds the server reply back into the wasm.
   * Empty queues simply reschedule; upload failures increase backoff up to maxBackoffMs while
   * the in-flight flag is always released so later polls can recover after an outage.
   */
  async poll() {
    if (!this.running) return;
    if (this.pollInFlight || !this.isConnected()) {
      this.schedulePoll();
      return;
    }

    let payload;
    try {
      payload = this.runtime.getDataToServer();
    } catch (error) {
      // Reading the queue failed inside wasm; keep the session alive with bounded backoff.
      this.logger.warn(`ACE 获取上报数据失败：${error.message}`);
      this.schedulePoll(Math.min(this.options.maxBackoffMs, 1000 * (2 ** Math.min(5, ++this.failures))));
      return;
    }
    if (!payload || !payload.length) {
      this.schedulePoll();
      return;
    }

    this.pollInFlight = true;
    try {
      const reply = await this.uploadAntiData(payload);
      const serverData = Buffer.from((reply && reply.data) || []);
      if (serverData.length) this.runtime.sendDataFromServer(serverData);
      this.failures = 0;
      this.uploadCount += 1;
      this.lastUploadAt = Date.now();
      this.logger.debug(`ACE 上报成功：发送 ${payload.length} 字节，回灌 ${serverData.length} 字节`);
      this.schedulePoll(this.options.pollIntervalMs);
    } catch (error) {
      this.failures += 1;
      const delay = Math.min(this.options.maxBackoffMs, 1000 * (2 ** Math.min(5, this.failures)));
      this.logger.warn(`ACE 上报失败：${error.message}，${delay}ms 后重试`);
      this.schedulePoll(delay);
    } finally {
      this.pollInFlight = false;
    }
  }

  /** Stops all timers; an in-flight upload may still finish but will not schedule another poll. */
  stop(reason = '停止') {
    if (!this.running) return;
    this.running = false;
    for (const timer of this.timers.values()) clearTimeout(timer);
    this.timers.clear();
    this.logger.debug(`ACE ${reason}`);
  }

  /** Returns counters used by status output and diagnostics. */
  getStatus() {
    return {
      running: this.running,
      uploadCount: this.uploadCount,
      failures: this.failures,
      lastUploadAt: this.lastUploadAt,
    };
  }
}

module.exports = { AceKeeper };
