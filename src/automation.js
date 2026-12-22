'use strict';

/**
 * automation.js runs the self-farm patrol loop for one connected FarmClient session.
 * Each patrol fetches AllLands, classifies it with the land analyzer, then performs care,
 * harvest, dead-plant removal, replanting, and fertilizing in that order so every stage sees
 * the land state produced by the previous one. After a harvest the loop re-fetches the lands
 * before removing or planting, because multi-season crops stay occupied and must not be treated
 * as empty or dead. Lands pushes from the gateway only shorten the wait before the next patrol;
 * they never trigger mutations directly, which prevents bursty event-driven request storms.
 *
 * The loop is designed for unattended runs but keeps human-like pacing between mutations and
 * replants one land at a time. A dry-run mode reports the planned actions without sending any
 * state-changing RPC, and each feature can be disabled individually by callers or the CLI.
 */

const {
  getAllLands, harvest, farming, removePlant, plant, fertilizeOne, getShopInfo, buyGoods, getBag,
  SEED_SHOP_ID, NORMAL_FERTILIZER_ID,
} = require('./farm-api');
const { analyzeLands, summarize } = require('./land-analyzer');
const { createLogger } = require('./logger');
const {
  getPlantBySeedId, getSeedName, getSeedItem, getGrowSec, expPerHour, getItemName,
} = require('./game-config');
const { toNum, toTimeSec, getServerTimeSec, sleep, randomInt, formatDuration } = require('./util');

/** Pause range between consecutive planting or fertilizing RPCs for one land each. */
const PER_LAND_PAUSE_MS = [200, 450];
/** How long to skip fertilizing after the first fertilizer failure (for example, none in bag). */
const FERTILIZER_COOLDOWN_MS = 10 * 60 * 1000;

/**
 * Checks whether a shop goods entry is inside its promotional window.
 * Farm shop discount price semantics are not confirmed, so callers skip active discounts
 * instead of risking a price-mismatch rejection from BuyGoods.
 */
function isDiscountActive(goods, nowSec) {
  if (Number(goods.discount_price) <= 0) return false;
  const start = toTimeSec(goods.discount_start_time);
  const end = toTimeSec(goods.discount_end_time);
  return start > 0 && end > 0 && nowSec >= start && nowSec < end;
}

/** Returns the level condition embedded in a goods entry, or 0 when it has none. */
function requiredLevelOf(goods) {
  let required = 0;
  for (const cond of goods.conds || []) {
    if (Number(cond.type) === 1) required = Math.max(required, toNum(cond.param));
  }
  return required;
}

/** Patrol loop that turns land observations into farm actions for one client. */
class FarmAutomation {
  /**
   * Creates an automation loop bound to a connected FarmClient.
   * Options toggle individual actions (doCare, doHarvest, doRemove, doPlant, doBuy, doFertilize),
   * enable dryRun, and select the seed strategy: exp, bag, lowest, or highest.
   */
  constructor(client, options = {}) {
    this.client = client;
    this.logger = options.logger || createLogger('auto');
    this.options = {
      intervalMs: 5000,
      jitterMs: 3000,
      strategy: 'exp',
      doCare: true,
      doHarvest: true,
      doRemove: true,
      doPlant: true,
      doBuy: true,
      doFertilize: true,
      dryRun: false,
      saveState: options.saveState || null,
      ...options,
    };
    this.running = false;
    /** True while one patrol is awaiting RPCs; pushes only mark earlyRequested. */
    this.busy = false;
    /** Set by a lands push so the idle wait can end early for the next patrol. */
    this.earlyRequested = false;
    /** Prune time for fertilization after a failure, avoiding repeated error spam. */
    this.fertilizeCooldownUntil = 0;
    this.patrolCount = 0;
    this.lastAnalysis = null;
    /** Bound listener kept so stop() can remove exactly this handler. */
    this.onLandsPush = () => { this.earlyRequested = true; };
  }

  /** Starts the patrol loop and subscribes to land-change pushes; no-op if already running. */
  start() {
    if (this.running) return;
    this.running = true;
    this.client.on('lands', this.onLandsPush);
    this._loop().catch((error) => {
      this.logger.error(`巡田循环异常退出：${error.message}`);
      this.running = false;
    });
  }

  /** Stops the loop after the current patrol and unsubscribes from land pushes. */
  stop() {
    this.running = false;
    this.client.removeListener('lands', this.onLandsPush);
  }

  /** Runs patrols until stop() is called, waiting a jittered interval or until a push arrives. */
  async _loop() {
    while (this.running) {
      try {
        await this.patrol();
      } catch (error) {
        if (!this.running) break;
        this.logger.warn(`巡田失败：${error.message}`);
      }
      if (!this.running) break;
      this.earlyRequested = false;
      const waitMs = this.options.intervalMs + Math.random() * this.options.jitterMs;
      const startedAt = Date.now();
      // Sleep in short slices so a lands push can start the next patrol promptly.
      while (this.running && Date.now() - startedAt < waitMs) {
        await sleep(200);
        if (this.earlyRequested) {
          this.earlyRequested = false;
          // Debounce pushes briefly so several notifications coalesce into one patrol.
          await sleep(400);
          break;
        }
      }
    }
  }

  /**
   * Executes one full farm patrol and returns the final land analysis.
   * Actions run in order: farming (care), harvest, refresh after harvest, remove dead plants,
   * buy/plant seeds, fertilize new plants. With dryRun enabled, only the plan is logged.
   */
  async patrol() {
    if (this.busy) return this.lastAnalysis;
    this.busy = true;
    try {
      const reply = await getAllLands(this.client);
      const lands = reply.lands || [];
      if (!lands.length) {
        this.logger.info('没有土地数据');
        return null;
      }
      let analysis = analyzeLands(lands);
      this.patrolCount += 1;
      this.logger.info(`巡田 #${this.patrolCount}：${summarize(analysis)}`);
      this.lastAnalysis = analysis;

      const careIds = uniqueIds([...analysis.needWeed, ...analysis.needBug, ...analysis.needWater]);
      const plan = {
        care: careIds,
        harvest: [...analysis.harvestable],
        dead: [...analysis.dead],
        empty: [...analysis.empty],
      };

      if (this.options.dryRun) {
        this.logger.info(`[dry-run] 计划：务农[${plan.care.join(',')}] 收获[${plan.harvest.join(',')}] 铲除[${plan.dead.join(',')}] 空地[${plan.empty.join(',')}]`);
        if (this.options.saveState) this.options.saveState(this._snapshot(analysis, []));
        return analysis;
      }

      const actions = [];

      // 1. One-click farming covers all lands with weeds, pests, or dryness in one RPC.
      if (this.options.doCare && careIds.length) {
        try {
          await farming(this.client, careIds);
          actions.push(`务农${careIds.length}`);
        } catch (error) {
          this.logger.warn(`一键务农失败：${error.message}`);
        }
      }

      // 2. Harvest mature crops as one batch.
      let harvested = false;
      if (this.options.doHarvest && analysis.harvestable.length) {
        try {
          await harvest(this.client, analysis.harvestable);
          harvested = true;
          actions.push(`收获${analysis.harvestable.length}`);
        } catch (error) {
          this.logger.warn(`收获失败：${error.message}`);
        }
      }

      // 3. Re-read lands after harvesting: multi-season crops remain planted and must be kept.
      if (harvested) {
        try {
          const fresh = await getAllLands(this.client);
          analysis = analyzeLands(fresh.lands || []);
          this.lastAnalysis = analysis;
        } catch (error) {
          // Without fresh state, planting could destroy a second-season crop, so skip the rest.
          this.logger.warn(`收获后刷新土地失败，跳过本轮后续操作：${error.message}`);
          if (this.options.saveState) this.options.saveState(this._snapshot(analysis, actions));
          return analysis;
        }
      }

      // 4. Remove dead plants and harvest leftovers so those lands become plantable.
      let removedDead = [];
      if (this.options.doRemove && analysis.dead.length) {
        try {
          await removePlant(this.client, analysis.dead);
          removedDead = [...analysis.dead];
          actions.push(`铲除${removedDead.length}`);
        } catch (error) {
          this.logger.warn(`铲除失败：${error.message}`);
        }
      }

      // 5. Replant empty lands plus successfully cleared dead lands.
      const plantTargets = uniqueIds([...analysis.empty, ...removedDead]);
      let plantedIds = [];
      if (this.options.doPlant && plantTargets.length) {
        plantedIds = await this._plantLands(plantTargets, actions);
      }

      // 6. Fertilize freshly planted lands with normal fertilizer, one land per request.
      if (this.options.doFertilize && plantedIds.length) {
        await this._fertilizeLands(plantedIds, actions);
      }

      if (actions.length) {
        this.logger.info(`本轮操作：${actions.join(' / ')}`);
      } else {
        this.logger.debug('本轮无需操作');
      }
      if (this.options.saveState) this.options.saveState(this._snapshot(analysis, actions));
      return analysis;
    } finally {
      this.busy = false;
    }
  }

  /**
   * Chooses a seed and plants as many target lands as it can cover.
   * Shop purchases are limited to affordable, unlocked, non-limited-out goods without an active
   * discount; the granted item id from BuyGoods becomes the seed id used for planting. Each land
   * is planted with its own Plant RPC so a rejection only affects that land.
   */
  async _plantLands(landIds, actions) {
    let choice;
    try {
      choice = await this._chooseSeed(landIds.length);
    } catch (error) {
      this.logger.warn(`选择种子失败：${error.message}`);
      return [];
    }
    if (!choice) {
      this.logger.warn('没有可用的种子（背包为空且商店无满足条件的种子）');
      return [];
    }

    let seedId = choice.seedId;
    let seedCount = Math.min(landIds.length, choice.availableCount);
    if (choice.source === 'shop') {
      const affordable = choice.price > 0 ? Math.floor(this.client.state.gold / choice.price) : seedCount;
      seedCount = Math.min(seedCount, affordable);
      if (seedCount <= 0) {
        this.logger.warn(`金币不足：${choice.name} 单价 ${choice.price}，当前金币 ${this.client.state.gold}`);
        return [];
      }
      try {
        const buyReply = await buyGoods(this.client, choice.goodsId, seedCount, choice.price);
        const granted = (buyReply.get_items || [])[0];
        if (granted && toNum(granted.id) > 0) seedId = toNum(granted.id);
        // Trust the granted count when present; it may differ from the requested quantity.
        if (granted && toNum(granted.count) > 0) seedCount = Math.min(seedCount, toNum(granted.count));
        this.logger.info(`购买种子：${getSeedName(seedId)} x${seedCount}，花费 ${choice.price * seedCount} 金币`);
      } catch (error) {
        this.logger.warn(`购买种子失败：${error.message}`);
        return [];
      }
    }

    const planted = [];
    for (const landId of landIds) {
      if (planted.length >= seedCount) break;
      try {
        await plant(this.client, seedId, [landId]);
        planted.push(landId);
      } catch (error) {
        this.logger.warn(`土地#${landId} 播种失败：${error.message}`);
        // A level/lock rejection applies to every land for this seed, so stop retrying it.
        if (/锁定|未解锁|等级不足|level|lock|unlock/i.test(error.message)) break;
      }
      if (landIds.length > 1) await sleep(randomInt(...PER_LAND_PAUSE_MS));
    }
    if (planted.length) {
      actions.push(`播种${getSeedName(seedId)}x${planted.length}`);
      this.logger.info(`已播种 ${getSeedName(seedId)}：土地 ${planted.join(',')}`);
    }
    return planted;
  }

  /**
   * Ranks seed candidates according to the configured strategy.
   * Bag seeds cost nothing and shop seeds require gold, unlocked goods, level conditions, and
   * remaining purchase limits; efficiency ties prefer bag seeds and then higher required level.
   */
  async _chooseSeed(landCount) {
    const candidates = [];
    const nowSec = getServerTimeSec();

    let bagItems = [];
    try {
      const bag = await getBag(this.client);
      bagItems = (bag.item_bag && bag.item_bag.items) || [];
    } catch (error) {
      this.logger.warn(`读取背包失败，仅从商店选种：${error.message}`);
    }
    for (const item of bagItems) {
      const count = toNum(item.count);
      if (count <= 0) continue;
      const seedId = toNum(item.id);
      const plantMeta = getPlantBySeedId(seedId);
      if (!plantMeta) continue;
      const requiredLevel = Number((getSeedItem(seedId) || {}).level) || 0;
      // Seeds above the player's level are rejected by the server; skip them before ranking.
      if (requiredLevel > this.client.state.level) continue;
      candidates.push({
        source: 'bag',
        seedId,
        name: getSeedName(seedId),
        availableCount: count,
        requiredLevel,
        price: 0,
        expPerHour: expPerHour(seedId),
      });
    }

    if (this.options.doBuy) {
      try {
        const shop = await getShopInfo(this.client, SEED_SHOP_ID);
        for (const goods of shop.goods_list || []) {
          if (!goods.unlocked) continue;
          const seedId = toNum(goods.item_id);
          const plantMeta = getPlantBySeedId(seedId);
          if (!plantMeta) continue;
          const requiredLevel = requiredLevelOf(goods);
          if (requiredLevel > this.client.state.level) continue;
          const limitCount = toNum(goods.limit_count);
          const boughtNum = toNum(goods.bought_num);
          const remaining = limitCount > 0 ? Math.max(0, limitCount - boughtNum) : landCount;
          if (remaining <= 0) continue;
          // Skip active discounts because the farm shop's discount price semantics are unverified.
          if (isDiscountActive(goods, nowSec)) continue;
          const price = toNum(goods.price);
          candidates.push({
            source: 'shop',
            goodsId: toNum(goods.id),
            seedId,
            name: getSeedName(seedId),
            availableCount: remaining,
            requiredLevel,
            price,
            expPerHour: expPerHour(seedId),
          });
        }
      } catch (error) {
        this.logger.warn(`读取种子商店失败，仅使用背包种子：${error.message}`);
      }
    }

    if (!candidates.length) return null;
    const strategy = this.options.strategy;
    const byExp = (a, b) => (b.expPerHour - a.expPerHour)
      || (b.requiredLevel - a.requiredLevel)
      || ((a.source === 'bag' ? 0 : 1) - (b.source === 'bag' ? 0 : 1));
    let pool = candidates;
    if (strategy === 'bag') {
      pool = candidates.filter((c) => c.source === 'bag');
      if (!pool.length) pool = candidates;
    }
    if (strategy === 'lowest') {
      pool = [...pool].sort((a, b) => (a.requiredLevel - b.requiredLevel) || byExp(a, b));
    } else if (strategy === 'highest') {
      pool = [...pool].sort((a, b) => (b.requiredLevel - a.requiredLevel) || byExp(a, b));
    } else {
      pool = [...pool].sort(byExp);
    }
    const best = pool[0];
    this.logger.info(`选种：${best.name}（${best.source === 'bag' ? '背包' : `商店 ${best.price} 金币`}，需Lv${best.requiredLevel}，约${expPerHour(best.seedId).toFixed(1)}经验/时，生长${formatDuration(getGrowSec(getPlantBySeedId(best.seedId)))}）`);
    return best;
  }

  /**
   * Fertilizes each planted land with normal fertilizer, one land per RPC.
   * The first failure (commonly an empty fertilizer bag) pauses further attempts for a cooldown
   * so the patrol loop does not spam failing requests every cycle.
   */
  async _fertilizeLands(landIds, actions) {
    if (Date.now() < this.fertilizeCooldownUntil) return;
    let ok = 0;
    for (const landId of landIds) {
      try {
        await fertilizeOne(this.client, landId, NORMAL_FERTILIZER_ID);
        ok += 1;
      } catch (error) {
        this.fertilizeCooldownUntil = Date.now() + FERTILIZER_COOLDOWN_MS;
        this.logger.warn(`施肥失败，暂停施肥 ${Math.round(FERTILIZER_COOLDOWN_MS / 60000)} 分钟：${error.message}`);
        break;
      }
      if (landIds.length > 1) await sleep(randomInt(...PER_LAND_PAUSE_MS));
    }
    if (ok) {
      actions.push(`施肥${ok}`);
      this.logger.info(`已施肥 ${ok}/${landIds.length} 块（${getItemName(NORMAL_FERTILIZER_ID)}）`);
    }
  }

  /** Builds a JSON-safe observation snapshot for data/state.json. */
  _snapshot(analysis, actions) {
    return {
      savedAt: new Date().toISOString(),
      user: this.client.getUserState(),
      summary: {
        harvestable: analysis.harvestable,
        needWater: analysis.needWater,
        needWeed: analysis.needWeed,
        needBug: analysis.needBug,
        dead: analysis.dead,
        empty: analysis.empty,
        growing: analysis.growing,
        locked: analysis.locked,
      },
      details: analysis.details,
      actions,
    };
  }
}

/** Removes duplicate land ids while preserving their first-seen order. */
function uniqueIds(ids) {
  return [...new Set(ids.map(Number).filter((id) => id > 0))];
}

module.exports = { FarmAutomation, isDiscountActive, requiredLevelOf, uniqueIds };
