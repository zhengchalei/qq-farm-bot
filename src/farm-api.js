'use strict';

/**
 * farm-api.js exposes the farm, shop, and item RPCs as typed async functions over FarmClient.
 * Each helper encodes a protobuf request from the shared registry, sends it through the client's
 * serialized business queue, and decodes the reply into a plain object so callers never handle
 * Long fields or raw buffers directly. Service and method names match the official miniapp wire
 * contract verified for client 1.18.x.
 */

const { encode, decode } = require('./proto');
const { toLong } = require('./util');

/** Gateway service names used by the farm domain. */
const PLANT_SERVICE = 'gamepb.plantpb.PlantService';
const SHOP_SERVICE = 'gamepb.shoppb.ShopService';
const ITEM_SERVICE = 'gamepb.itempb.ItemService';

/** Seed shop id is fixed to 2 in the protocol and management UI. */
const SEED_SHOP_ID = 2;
/** Fertilizer item ids: 1011 is normal fertilizer, 1012 is organic fertilizer. */
const NORMAL_FERTILIZER_ID = 1011;
const ORGANIC_FERTILIZER_ID = 1012;

/**
 * Fetches all land records; host_gid 0 (or the player's own gid) returns the player's own farm.
 * The reply includes operation limits that the caller may inspect for daily caps.
 */
async function getAllLands(client, hostGid = 0) {
  const body = encode('gamepb.plantpb.AllLandsRequest', { host_gid: toLong(hostGid) });
  const { body: replyBody } = await client.request(PLANT_SERVICE, 'AllLands', body);
  return decode('gamepb.plantpb.AllLandsReply', replyBody);
}

/** Harvests the given land ids in one batch; is_all mirrors the game's one-click harvest button. */
async function harvest(client, landIds) {
  const body = encode('gamepb.plantpb.HarvestRequest', {
    land_ids: landIds.map(toLong),
    host_gid: toLong(client.state.gid),
    is_all: true,
  });
  const { body: replyBody } = await client.request(PLANT_SERVICE, 'Harvest', body);
  return decode('gamepb.plantpb.HarvestReply', replyBody);
}

/** Runs the one-click farming action covering watering, weeding, and pest removal on the given lands. */
async function farming(client, landIds) {
  const body = encode('gamepb.plantpb.FarmingRequest', {
    land_ids: landIds.map(toLong),
    host_gid: toLong(client.state.gid),
  });
  const { body: replyBody } = await client.request(PLANT_SERVICE, 'Farming', body);
  return decode('gamepb.plantpb.FarmingReply', replyBody);
}

/** Sends a single-purpose land request (water, weed, or insecticide) for callers needing that split. */
async function landAction(client, method, requestType, replyType, landIds) {
  const body = encode(requestType, {
    land_ids: landIds.map(toLong),
    host_gid: toLong(client.state.gid),
  });
  const { body: replyBody } = await client.request(PLANT_SERVICE, method, body);
  return decode(replyType, replyBody);
}

/** Waters the listed lands through the dedicated WaterLand RPC. */
function waterLand(client, landIds) {
  return landAction(client, 'WaterLand', 'gamepb.plantpb.WaterLandRequest', 'gamepb.plantpb.WaterLandReply', landIds);
}

/** Removes weeds from the listed lands through the dedicated WeedOut RPC. */
function weedOut(client, landIds) {
  return landAction(client, 'WeedOut', 'gamepb.plantpb.WeedOutRequest', 'gamepb.plantpb.WeedOutReply', landIds);
}

/** Removes pests from the listed lands through the dedicated Insecticide RPC. */
function insecticide(client, landIds) {
  return landAction(client, 'Insecticide', 'gamepb.plantpb.InsecticideRequest', 'gamepb.plantpb.InsecticideReply', landIds);
}

/**
 * Removes dead plants or harvest leftovers so the land can be replanted.
 * The server accepts the batch in one RemovePlant RPC.
 */
async function removePlant(client, landIds) {
  const body = encode('gamepb.plantpb.RemovePlantRequest', { land_ids: landIds.map(toLong) });
  const { body: replyBody } = await client.request(PLANT_SERVICE, 'RemovePlant', body);
  return decode('gamepb.plantpb.RemovePlantReply', replyBody);
}

/**
 * Plants one seed type on the given lands using the modern PlantItem list encoding.
 * The server validates level unlocks and seed counts; callers plant one land at a time so a
 * rejected land does not hide which planting succeeded.
 */
async function plant(client, seedId, landIds) {
  const body = encode('gamepb.plantpb.PlantRequest', {
    items: [{ seed_id: toLong(seedId), land_ids: landIds.map(toLong) }],
  });
  const { body: replyBody } = await client.request(PLANT_SERVICE, 'Plant', body);
  return decode('gamepb.plantpb.PlantReply', replyBody);
}

/**
 * Applies fertilizer to one land per RPC; the server rejects batches, so callers loop with pauses.
 * Returns the FertilizeReply carrying the updated lands and remaining fertilizer details.
 */
async function fertilizeOne(client, landId, fertilizerId = NORMAL_FERTILIZER_ID) {
  const body = encode('gamepb.plantpb.FertilizeRequest', {
    land_ids: [toLong(landId)],
    fertilizer_id: toLong(fertilizerId),
  });
  const { body: replyBody } = await client.request(PLANT_SERVICE, 'Fertilize', body);
  return decode('gamepb.plantpb.FertilizeReply', replyBody);
}

/** Requests the goods list of one shop; SEED_SHOP_ID (2) is the seed shop. */
async function getShopInfo(client, shopId = SEED_SHOP_ID) {
  const body = encode('gamepb.shoppb.ShopInfoRequest', { shop_id: toLong(shopId) });
  const { body: replyBody } = await client.request(SHOP_SERVICE, 'ShopInfo', body);
  return decode('gamepb.shoppb.ShopInfoReply', replyBody);
}

/** Lists the available shops and their ids. */
async function getShopProfiles(client) {
  const body = encode('gamepb.shoppb.ShopProfilesRequest', {});
  const { body: replyBody } = await client.request(SHOP_SERVICE, 'ShopProfiles', body);
  return decode('gamepb.shoppb.ShopProfilesReply', replyBody);
}

/** Buys num units of a goods entry at the quoted unit price and returns granted/cost items. */
async function buyGoods(client, goodsId, num, price) {
  const body = encode('gamepb.shoppb.BuyGoodsRequest', {
    goods_id: toLong(goodsId),
    num: toLong(num),
    price: toLong(price),
  });
  const { body: replyBody } = await client.request(SHOP_SERVICE, 'BuyGoods', body);
  return decode('gamepb.shoppb.BuyGoodsReply', replyBody);
}

/** Reads the player's item bag (seeds, fruits, fertilizers, and currencies). */
async function getBag(client) {
  const body = encode('gamepb.itempb.BagRequest', {});
  const { body: replyBody } = await client.request(ITEM_SERVICE, 'Bag', body);
  return decode('gamepb.itempb.BagReply', replyBody);
}

/** Sells items ({ id, count }) from the bag and returns the sold items and proceeds. */
async function sell(client, items) {
  const body = encode('gamepb.itempb.SellRequest', {
    items: items.map((item) => ({ id: toLong(item.id), count: toLong(item.count) })),
  });
  const { body: replyBody } = await client.request(ITEM_SERVICE, 'Sell', body);
  return decode('gamepb.itempb.SellReply', replyBody);
}

/** Unlocks a locked land when the server marks it as unlockable. */
async function unlockLand(client, landId, doShared = false) {
  const body = encode('gamepb.plantpb.UnlockLandRequest', {
    land_id: toLong(landId),
    do_shared: !!doShared,
  });
  const { body: replyBody } = await client.request(PLANT_SERVICE, 'UnlockLand', body);
  return decode('gamepb.plantpb.UnlockLandReply', replyBody);
}

/** Upgrades a land when the server marks it as upgradable. */
async function upgradeLand(client, landId) {
  const body = encode('gamepb.plantpb.UpgradeLandRequest', { land_id: toLong(landId) });
  const { body: replyBody } = await client.request(PLANT_SERVICE, 'UpgradeLand', body);
  return decode('gamepb.plantpb.UpgradeLandReply', replyBody);
}

module.exports = {
  PLANT_SERVICE,
  SHOP_SERVICE,
  ITEM_SERVICE,
  SEED_SHOP_ID,
  NORMAL_FERTILIZER_ID,
  ORGANIC_FERTILIZER_ID,
  getAllLands,
  harvest,
  farming,
  waterLand,
  weedOut,
  insecticide,
  removePlant,
  plant,
  fertilizeOne,
  getShopInfo,
  getShopProfiles,
  buyGoods,
  getBag,
  sell,
  unlockLand,
  upgradeLand,
};
