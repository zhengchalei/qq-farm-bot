'use strict';

/**
 * test-offline.js validates every local building block that does not require a QQ scan or gateway login.
 * It loads the proto registry, initializes the pinned TSDK wasm, exercises encrypt/decrypt and token
 * generation, checks the static game tables, runs the land analyzer on synthetic land records, and
 * round-trips a gatepb.Message so regressions surface before any live session is attempted.
 */

const assert = require('node:assert/strict');

const { loadProto, encode, decode } = require('../src/proto');
const { TsdkRuntime } = require('../src/tsdk');
const { analyzeLands, formatAnalysis, summarize } = require('../src/land-analyzer');
const { expPerHour, getSeedName, getGrowSec, getPlantBySeedId, getItemName } = require('../src/game-config');
const { toLong, toNum, toTimeSec, formatDuration, createGatewayToken } = require('../src/util');

/** Runs every offline assertion and prints one line per passed section. */
async function main() {
  await loadProto();
  for (const name of [
    'gatepb.Message', 'gamepb.userpb.PlayerLoginRequest', 'gamepb.userpb.PlayerLoginReply',
    'gamepb.plantpb.AllLandsReply', 'gamepb.plantpb.PlantRequest', 'gamepb.acepb.AntiDataRequest',
  ]) {
    assert.ok(decode, 'decode helper exists');
    const T = require('../src/proto').lookup(name);
    assert.equal(T.name, name.split('.').pop());
  }
  console.log('ok  proto registry');

  const silent = { debug() {}, info() {}, warn() {}, error() {} };
  const tsdk = new TsdkRuntime({ logger: silent });
  await tsdk.init();
  const plain = Buffer.from('farm-protocol-offline-check');
  const encrypted = tsdk.encrypt(plain);
  assert.notDeepEqual(encrypted, plain);
  assert.deepEqual(tsdk.decrypt(encrypted), plain);
  assert.ok(tsdk.generateToken(Buffer.from('abc')).length > 0);
  assert.ok(tsdk.getEncryptedInitInfo().length > 0);
  assert.equal(tsdk.getDataToServer().length, 0);
  console.log('ok  tsdk init + encrypt/decrypt + token');

  const gate = encode('gatepb.Message', {
    meta: { service_name: 'gamepb.plantpb.PlantService', method_name: 'AllLands', message_type: 1, client_seq: toLong(7), server_seq: toLong(3) },
    body: Buffer.from([8, 1, 18, 2, 1, 2]),
    auth_token: createGatewayToken(),
  });
  const parsed = decode('gatepb.Message', gate);
  assert.equal(parsed.meta.service_name, 'gamepb.plantpb.PlantService');
  assert.equal(toNum(parsed.meta.client_seq), 7);
  assert.equal(parsed.auth_token.endsWith('='), true);
  console.log('ok  gate frame round-trip');

  const strawberry = getPlantBySeedId(20001);
  assert.equal(getSeedName(20001), '草莓');
  assert.equal(getGrowSec(strawberry), 5760 * 5);
  assert.ok(expPerHour(20001) > 0);
  assert.equal(getItemName(1001), '金币');
  console.log('ok  game tables');

  const nowSec = 1_800_000_000;
  const lands = [
    { id: 1, unlocked: true, plant: { id: 1020001, name: '草莓', phases: [{ phase: 5, begin_time: nowSec - 100 }, { phase: 6, begin_time: nowSec - 10 }], fruit_num: 12 } },
    { id: 2, unlocked: true, plant: { id: 1020002, name: '白萝卜', phases: [{ phase: 2, begin_time: nowSec - 10, dry_time: nowSec - 5 }, { phase: 6, begin_time: nowSec + 50 }], dry_num: 1, weed_owners: [], insect_owners: [99] } },
    { id: 3, unlocked: true, plant: { id: 1020002, name: '白萝卜', phases: [{ phase: 7, begin_time: nowSec - 20 }] } },
    { id: 4, unlocked: true },
    { id: 5, unlocked: false },
  ];
  const analysis = analyzeLands(lands, nowSec);
  assert.deepEqual(analysis.harvestable, [1]);
  assert.deepEqual(analysis.needWater, [2]);
  assert.deepEqual(analysis.needBug, [2]);
  assert.deepEqual(analysis.needWeed, []);
  assert.deepEqual(analysis.dead, [3]);
  assert.deepEqual(analysis.empty, [4]);
  assert.deepEqual(analysis.locked, [5]);
  assert.equal(analysis.details[1].remainingSec, 50);
  assert.equal(toTimeSec(nowSec * 1000), nowSec);
  assert.equal(formatDuration(3665), '1时1分');
  assert.ok(formatAnalysis(analysis).length >= 4);
  assert.ok(summarize(analysis).includes('可收:1'));
  console.log('ok  land analyzer');

  console.log('ALL OFFLINE CHECKS PASSED');
}

main().catch((error) => {
  console.error('OFFLINE CHECK FAILED:', error);
  process.exit(1);
});
