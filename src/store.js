'use strict';

/**
 * store.js persists the gateway login code and the latest observed farm snapshot under data/.
 * The login code is a short-lived credential equivalent to a game session, so it lives only in
 * data/session.json which is gitignored; readers must treat that file as a secret and never log
 * its full value. Snapshots in data/state.json are plain observations for debugging and future UI.
 */

const fs = require('node:fs');
const path = require('node:path');

const { CONFIG } = require('./config');

/** Creates the runtime data directories on demand before any write. */
function ensureDataDir() {
  fs.mkdirSync(CONFIG.paths.dataDir, { recursive: true });
}

/**
 * Saves the login code and platform to data/session.json.
 * Callers pass only the code, platform, and optional nickname; the function stamps savedAt.
 */
function saveSession(session) {
  ensureDataDir();
  const payload = {
    code: String(session.code || ''),
    platform: session.platform || CONFIG.platform,
    nickname: session.nickname || '',
    savedAt: new Date().toISOString(),
  };
  fs.writeFileSync(CONFIG.paths.sessionFile, JSON.stringify(payload, null, 2), 'utf8');
  return payload;
}

/** Loads the saved session, returning null when no file exists or it cannot be parsed. */
function loadSession() {
  try {
    const session = JSON.parse(fs.readFileSync(CONFIG.paths.sessionFile, 'utf8'));
    if (!session || !session.code) return null;
    return session;
  } catch {
    return null;
  }
}

/** Deletes the saved session file if it exists; used when the login code is expired or invalid. */
function clearSession() {
  try {
    fs.unlinkSync(CONFIG.paths.sessionFile);
  } catch { /* nothing to clear */ }
}

/**
 * Writes the latest observed farm snapshot to data/state.json.
 * The snapshot is best-effort diagnostics: write failures are swallowed so observation continues.
 */
function saveState(snapshot) {
  try {
    ensureDataDir();
    fs.writeFileSync(CONFIG.paths.stateFile, JSON.stringify(snapshot, null, 2), 'utf8');
    return true;
  } catch {
    return false;
  }
}

/** Reads the last saved farm snapshot, or null when none exists yet. */
function loadState() {
  try {
    return JSON.parse(fs.readFileSync(CONFIG.paths.stateFile, 'utf8'));
  } catch {
    return null;
  }
}

module.exports = { saveSession, loadSession, clearSession, saveState, loadState };
