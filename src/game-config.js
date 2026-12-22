'use strict';

/**
 * game-config.js loads the static game tables (plants, items, role levels) from gameConfig/.
 * The tables come from the official miniapp client and let the tool name crops, compute growth
 * time and experience efficiency from grow_phases, and resolve required levels without asking
 * the server. Files are loaded lazily once and indexed by seed id, plant id, and item id.
 */

const fs = require('node:fs');
const path = require('node:path');

const { CONFIG } = require('./config');

/** Lazily populated indexes shared by all lookups in this module. */
let loaded = false;
let items = [];
let plants = [];
let itemsById = new Map();
let plantsBySeedId = new Map();
let plantsById = new Map();

/** Reads one JSON table and returns its array form whether the file is an array or a map. */
function readTable(fileName) {
  const raw = JSON.parse(fs.readFileSync(path.join(CONFIG.paths.gameConfigDir, fileName), 'utf8'));
  return Array.isArray(raw) ? raw : Object.values(raw);
}

/** Builds all lookup indexes once; safe to call repeatedly. */
function ensureLoaded() {
  if (loaded) return;
  items = readTable('ItemInfo.json');
  plants = readTable('Plant.json');
  itemsById = new Map(items.map((item) => [Number(item.id), item]));
  plantsBySeedId = new Map();
  plantsById = new Map();
  for (const plant of plants) {
    if (Number(plant.seed_id) > 0) plantsBySeedId.set(Number(plant.seed_id), plant);
    if (Number(plant.id) > 0) plantsById.set(Number(plant.id), plant);
  }
  loaded = true;
}

/** Returns the plant record for a seed item id (20000+), or undefined when unknown. */
function getPlantBySeedId(seedId) {
  ensureLoaded();
  return plantsBySeedId.get(Number(seedId));
}

/** Returns the plant record for a plant id (1020000+), or undefined when unknown. */
function getPlantById(plantId) {
  ensureLoaded();
  return plantsById.get(Number(plantId));
}

/** Returns the item table record for an item id, or undefined when unknown. */
function getItem(itemId) {
  ensureLoaded();
  return itemsById.get(Number(itemId));
}

/** Returns a display name for any item id, falling back to "物品<id>" for unknown ids. */
function getItemName(itemId) {
  const item = getItem(itemId);
  return (item && item.name) || `物品${itemId}`;
}

/** Returns a display name for a seed id, preferring the plant name over the seed item name. */
function getSeedName(seedId) {
  const plant = getPlantBySeedId(seedId);
  if (plant && plant.name) return plant.name;
  return getItemName(seedId);
}

/**
 * Sums the non-zero grow_phases durations of a plant record into seconds.
 * The table format is "种子:30;发芽:30;成熟:0;", where each value is the phase duration in seconds.
 */
function getGrowSec(plant) {
  if (!plant || typeof plant.grow_phases !== 'string') return 0;
  let total = 0;
  for (const segment of plant.grow_phases.split(';')) {
    const parts = segment.split(':');
    const value = Number(parts[1]);
    if (Number.isFinite(value) && value > 0) total += value;
  }
  return total;
}

/**
 * Computes experience per hour for a seed using its plant record, or 0 when data is missing.
 * Returns 0 for unknown seeds so candidates without metadata sort to the end instead of crashing.
 */
function expPerHour(seedId) {
  const plant = getPlantBySeedId(seedId);
  if (!plant) return 0;
  const growSec = getGrowSec(plant);
  const exp = Number(plant.exp) || 0;
  if (!growSec || !exp) return 0;
  return (exp * 3600) / growSec;
}

/** Returns the seed item metadata (required level, shop price) from ItemInfo, or undefined. */
function getSeedItem(seedId) {
  return getItem(seedId);
}

module.exports = {
  ensureLoaded,
  getPlantBySeedId,
  getPlantById,
  getItem,
  getItemName,
  getSeedName,
  getSeedItem,
  getGrowSec,
  expPerHour,
};
