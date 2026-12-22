'use strict';

/**
 * land-analyzer.js classifies raw land records from AllLands replies and LandsNotify pushes.
 * The server describes each crop as a list of growth phases with start timestamps, so the current
 * phase is the last phase whose begin_time has passed on the server clock. The analyzer turns that
 * schedule plus dry/weed/insect markers into actionable buckets (harvestable, needs care, dead,
 * empty, growing) and per-land detail lines that the CLI and automation loop both consume.
 */

const { toNum, toTimeSec, getServerTimeSec, formatDuration } = require('./util');

/** Human-readable names indexed by the PlantPhase enum value. */
const PHASE_NAMES = ['未知', '种子', '发芽', '小叶', '大叶', '开花', '成熟', '枯死'];
const PHASE_MATURE = 6;
const PHASE_DEAD = 7;

/**
 * Picks the phase active at nowSec: the last phase with a positive begin_time not in the future.
 * When every phase starts in the future (clock skew or just planted), the first phase is used.
 */
function getCurrentPhase(phases, nowSec) {
  if (!Array.isArray(phases) || !phases.length) return null;
  for (let i = phases.length - 1; i >= 0; i -= 1) {
    const begin = toTimeSec(phases[i].begin_time);
    if (begin > 0 && begin <= nowSec) return phases[i];
  }
  return phases[0];
}

/**
 * Finds the server timestamp in seconds when the crop first reaches the mature phase.
 * Returns 0 when the schedule contains no mature phase; multi-season crops may list several,
 * and the earliest future-or-current one is the next harvest moment.
 */
function findMatureAt(phases) {
  let earliest = 0;
  for (const phase of phases || []) {
    if (toNum(phase.phase) !== PHASE_MATURE) continue;
    const begin = toTimeSec(phase.begin_time);
    if (begin > 0 && (!earliest || begin < earliest)) earliest = begin;
  }
  return earliest;
}

/**
 * Classifies every land record against the server clock and returns action buckets plus details.
 * nowSec defaults to the tracked server time; tests may pass a fixed value to keep results stable.
 * A land with an active crop contributes to at most one of harvestable/dead/growing, and a growing
 * land may simultaneously appear in needWater, needWeed, and needBug when several care markers set.
 */
function analyzeLands(lands, nowSec = getServerTimeSec()) {
  const result = {
    nowSec,
    total: 0,
    unlockedCount: 0,
    harvestable: [],
    harvestableInfo: [],
    needWater: [],
    needWeed: [],
    needBug: [],
    dead: [],
    empty: [],
    growing: [],
    locked: [],
    details: [],
  };

  for (const land of lands || []) {
    const id = toNum(land.id);
    result.total += 1;
    if (!land.unlocked) {
      result.locked.push(id);
      result.details.push({ id, unlocked: false });
      continue;
    }
    result.unlockedCount += 1;

    const plant = land.plant;
    if (!plant || !Array.isArray(plant.phases) || plant.phases.length === 0) {
      result.empty.push(id);
      result.details.push({ id, unlocked: true, state: 'empty', level: toNum(land.level) });
      continue;
    }

    const phases = plant.phases;
    const currentPhase = getCurrentPhase(phases, nowSec);
    const phaseValue = toNum(currentPhase.phase);
    const details = {
      id,
      unlocked: true,
      level: toNum(land.level),
      plantId: toNum(plant.id),
      name: plant.name || '未知作物',
      phase: phaseValue,
      phaseName: PHASE_NAMES[phaseValue] || `阶段${phaseValue}`,
      season: toNum(plant.season),
      fruitNum: toNum(plant.fruit_num),
      leftFruitNum: toNum(plant.left_fruit_num),
      growSec: toNum(plant.grow_sec),
      stealable: !!plant.stealable,
      dryNum: toNum(plant.dry_num),
      weedOwners: (plant.weed_owners || []).map(toNum),
      insectOwners: (plant.insect_owners || []).map(toNum),
      matureAt: findMatureAt(phases),
      remainingSec: null,
      needsWater: false,
      needsWeed: false,
      needsBug: false,
    };

    if (phaseValue === PHASE_DEAD) {
      details.state = 'dead';
      result.dead.push(id);
      result.details.push(details);
      continue;
    }

    if (phaseValue === PHASE_MATURE) {
      details.state = 'mature';
      result.harvestable.push(id);
      result.harvestableInfo.push({
        landId: id,
        plantId: details.plantId,
        name: details.name,
        fruitNum: details.fruitNum,
      });
      result.details.push(details);
      continue;
    }

    // A dry counter or an elapsed dry_time both mean the crop is waiting for water.
    const dryTime = toTimeSec(currentPhase.dry_time);
    details.needsWater = details.dryNum > 0 || (dryTime > 0 && dryTime <= nowSec);
    // Owners list means a friend already placed the weed/insect; time marker covers natural spawns.
    const weedsTime = toTimeSec(currentPhase.weeds_time);
    details.needsWeed = details.weedOwners.length > 0 || (weedsTime > 0 && weedsTime <= nowSec);
    const insectTime = toTimeSec(currentPhase.insect_time);
    details.needsBug = details.insectOwners.length > 0 || (insectTime > 0 && insectTime <= nowSec);

    if (details.needsWater) result.needWater.push(id);
    if (details.needsWeed) result.needWeed.push(id);
    if (details.needsBug) result.needBug.push(id);
    if (details.matureAt) details.remainingSec = Math.max(0, details.matureAt - nowSec);

    details.state = 'growing';
    result.growing.push(id);
    result.details.push(details);
  }

  return result;
}

/**
 * Formats the analyzer result as human-readable lines for the observe command.
 * Each unlocked land gets one line; locked lands are summarized in a single trailing count.
 */
function formatAnalysis(analysis) {
  const lines = [];
  for (const d of analysis.details) {
    if (!d.unlocked) continue;
    if (d.state === 'empty') {
      lines.push(`#${String(d.id).padStart(2, ' ')} 空地`);
      continue;
    }
    if (d.state === 'dead') {
      lines.push(`#${String(d.id).padStart(2, ' ')} 枯死  ${d.name}`);
      continue;
    }
    if (d.state === 'mature') {
      lines.push(`#${String(d.id).padStart(2, ' ')} 成熟可收  ${d.name}  果实x${d.fruitNum}`);
      continue;
    }
    const needs = [];
    if (d.needsWater) needs.push('缺水');
    if (d.needsWeed) needs.push('有草');
    if (d.needsBug) needs.push('有虫');
    const eta = d.remainingSec !== null ? `  约${formatDuration(d.remainingSec)}后成熟` : '';
    const needText = needs.length ? `  需处理:${needs.join('/')}` : '';
    lines.push(`#${String(d.id).padStart(2, ' ')} ${d.phaseName}  ${d.name}${eta}${needText}`);
  }
  if (analysis.locked.length) lines.push(`（另有 ${analysis.locked.length} 块未解锁土地：${analysis.locked.join(',')}）`);
  return lines;
}

/** Builds a one-line summary of actionable buckets for logs and automation decisions. */
function summarize(analysis) {
  const parts = [];
  if (analysis.harvestable.length) parts.push(`可收:${analysis.harvestable.length}`);
  if (analysis.needWeed.length) parts.push(`草:${analysis.needWeed.length}`);
  if (analysis.needBug.length) parts.push(`虫:${analysis.needBug.length}`);
  if (analysis.needWater.length) parts.push(`水:${analysis.needWater.length}`);
  if (analysis.dead.length) parts.push(`枯:${analysis.dead.length}`);
  if (analysis.empty.length) parts.push(`空:${analysis.empty.length}`);
  parts.push(`生长:${analysis.growing.length}`);
  return parts.join(' ');
}

module.exports = {
  PHASE_NAMES,
  getCurrentPhase,
  findMatureAt,
  analyzeLands,
  formatAnalysis,
  summarize,
};
