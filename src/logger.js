'use strict';

/**
 * logger.js prints timestamped, module-tagged console lines for the CLI and library modules.
 * A single formatting path keeps command output readable and lets tests or embedding programs
 * silence debug chatter through the LOG_LEVEL environment variable without touching callers.
 */

const LEVELS = { debug: 10, info: 20, warn: 30, error: 40 };

/** Numeric threshold below which messages are dropped; defaults to info. */
const threshold = LEVELS[String(process.env.LOG_LEVEL || 'info').toLowerCase()] || LEVELS.info;

/** Sinks notified of every emitted log entry regardless of console verbosity, e.g. the server ring buffer. */
const listeners = new Set();

/**
 * Registers a listener that receives { time, level, tag, message } for every write() call.
 * Returns an unsubscribe function so long-lived servers can detach test or shutdown hooks.
 */
function addLogListener(listener) {
  listeners.add(listener);
  return () => listeners.delete(listener);
}

/**
 * Formats a local HH:MM:SS timestamp used as the prefix of every console line.
 * Local time is enough because the CLI is interactive and server time is tracked separately.
 */
function timestamp() {
  const now = new Date();
  const pad = (n, w = 2) => String(n).padStart(w, '0');
  return `${pad(now.getHours())}:${pad(now.getMinutes())}:${pad(now.getSeconds())}`;
}

/**
 * Writes one formatted line when its level passes the configured threshold.
 * Listeners are notified before filtering so the web status page still receives full history.
 */
function write(level, tag, message) {
  const entry = { time: Date.now(), level, tag, message };
  for (const listener of listeners) {
    try { listener(entry); } catch { /* a broken sink must not break logging */ }
  }
  if (LEVELS[level] < threshold) return;
  const stream = level === 'error' || level === 'warn' ? console.error : console.log;
  stream(`[${timestamp()}] [${tag}] ${message}`);
}

/** Convenience wrapper returning a logger bound to a fixed tag such as "network". */
function createLogger(tag) {
  return {
    debug: (msg) => write('debug', tag, msg),
    info: (msg) => write('info', tag, msg),
    warn: (msg) => write('warn', tag, msg),
    error: (msg) => write('error', tag, msg),
  };
}

module.exports = { createLogger, write, addLogListener };
