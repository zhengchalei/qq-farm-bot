'use strict';

/**
 * util.js provides protobuf integer conversion, server-clock tracking, and small async helpers.
 * Protobuf int64 fields may arrive as Long objects, strings, or numbers depending on protobufjs
 * configuration, so every module converts through these helpers instead of doing math directly.
 */

const Long = require('long');

/** Server clock anchor in milliseconds; zero means no server time has been observed yet. */
let serverTimeMs = 0;
/** Local Date.now() captured when serverTimeMs was recorded, used to extrapolate elapsed time. */
let localTimeAtSync = 0;

/** Converts a JS number or numeric string into a Long suitable for protobufjs int64 fields. */
function toLong(value) {
  if (Long.isLong(value)) return value;
  const n = Number(value || 0);
  return Long.fromString(String(Math.trunc(Number.isFinite(n) ? n : 0)));
}

/** Converts a protobuf int64 value (Long, string, or number) into a plain JS number. */
function toNum(value) {
  if (Long.isLong(value)) return value.toNumber();
  if (typeof value === 'string') return Number(value) || 0;
  return Number(value) || 0;
}

/**
 * Normalizes a server timestamp to seconds. Values above 1e12 are treated as milliseconds
 * because phase times in the farm protocol have appeared in both units across server builds.
 */
function toTimeSec(value) {
  const n = toNum(value);
  if (n <= 0) return 0;
  return n > 1e12 ? Math.floor(n / 1000) : n;
}

/** Normalizes a server timestamp to milliseconds for clock synchronization. */
function toTimeMs(value) {
  const n = toNum(value);
  if (n <= 0) return 0;
  return n > 1e12 ? n : n * 1000;
}

/** Records a server timestamp (seconds or milliseconds) as the new server-clock anchor. */
function syncServerTime(value) {
  const ms = toTimeMs(value);
  if (!ms) return;
  serverTimeMs = ms;
  localTimeAtSync = Date.now();
}

/** Returns the current server time in seconds, falling back to local time before first sync. */
function getServerTimeSec() {
  if (!serverTimeMs) return Math.floor(Date.now() / 1000);
  return Math.floor((serverTimeMs + (Date.now() - localTimeAtSync)) / 1000);
}

/** Resolves after the given number of milliseconds. */
function sleep(ms) {
  return new Promise((resolve) => setTimeout(resolve, ms));
}

/** Returns a uniformly random integer in [min, max], used for human-like pacing jitter. */
function randomInt(min, max) {
  return Math.floor(Math.random() * (max - min + 1)) + min;
}

/** Formats a duration in seconds as a compact Chinese countdown label such as "2时5分". */
function formatDuration(totalSec) {
  const sec = Math.max(0, Math.floor(totalSec));
  if (sec < 60) return `${sec}秒`;
  const days = Math.floor(sec / 86400);
  const hours = Math.floor((sec % 86400) / 3600);
  const minutes = Math.floor((sec % 3600) / 60);
  const parts = [];
  if (days) parts.push(`${days}天`);
  if (hours) parts.push(`${hours}时`);
  if (minutes && !days) parts.push(`${minutes}分`);
  if (!parts.length) parts.push(`${sec % 60}秒`);
  return parts.join('');
}

/** Builds a random gateway token shaped like the official AceManager.randomStr output. */
function createGatewayToken() {
  const alphabet = 'ABCDEFGHIJKLMNOPQRSTUVWXYZabcdefghijklmnopqrstuvwxyz0123456789';
  const length = randomInt(64, 127);
  let token = '';
  for (let i = 0; i < length; i += 1) token += alphabet[randomInt(0, alphabet.length - 1)];
  return `${token}=`;
}

module.exports = {
  toLong,
  toNum,
  toTimeSec,
  toTimeMs,
  syncServerTime,
  getServerTimeSec,
  sleep,
  randomInt,
  formatDuration,
  createGatewayToken,
};
