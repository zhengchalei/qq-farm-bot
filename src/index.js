'use strict';

/**
 * index.js is the command-line entry point for capture, observe, run, and decode commands.
 * It resolves a login code from --code or data/session.json (captured by the memory-scan helper,
 * because QQ blocks the devtools QR flow), then wires FarmClient, the land analyzer, the
 * automation loop, and snapshot storage together. Long-running commands stop cleanly on Ctrl+C.
 */

const fs = require('node:fs');
const path = require('node:path');
const { spawnSync } = require('node:child_process');

const { CONFIG, ROOT } = require('./config');
const { createLogger } = require('./logger');
const { loadProto, decode } = require('./proto');
const { FarmClient } = require('./network');
const { getAllLands } = require('./farm-api');
const { analyzeLands, formatAnalysis, summarize } = require('./land-analyzer');
const { FarmAutomation } = require('./automation');
const { loadSession, saveSession, saveState } = require('./store');
const { toNum } = require('./util');

const cliLog = createLogger('cli');

/** Splits argv into positional arguments and --flag[=value] / --flag value pairs. */
function parseArgs(argv) {
  const positional = [];
  const flags = {};
  for (let i = 0; i < argv.length; i += 1) {
    const token = argv[i];
    if (!token.startsWith('--')) {
      positional.push(token);
      continue;
    }
    const eq = token.indexOf('=');
    if (eq > 0) {
      flags[token.slice(2, eq)] = token.slice(eq + 1);
      continue;
    }
    const key = token.slice(2);
    const next = argv[i + 1];
    if (next !== undefined && !next.startsWith('--')) {
      flags[key] = next;
      i += 1;
    } else {
      flags[key] = true;
    }
  }
  return { positional, flags };
}

/** Prints the top-level usage text. */
function showHelp() {
  console.log(`
QQ经典农场 协议观测 / 自动化工具

用法:
  node src/index.js capture [--seconds 180]       扫描本机 QQ 进程内存捕获登录 code 并保存
  node src/index.js observe [--code <code>] [--watch] [--interval 15]
                                                  登录并读取农田状态（只读观测）
  node src/index.js run [--code <code>] [--dry-run] [--once] [--strategy exp|bag|lowest|highest]
                        [--no-care] [--no-harvest] [--no-remove] [--no-plant]
                        [--no-buy] [--no-fertilize] [--interval 5000]
                                                  自动务农 / 收获 / 播种 / 施肥循环（--once 只巡田一轮）
  node src/index.js decode <base64|hex> [--hex] [--type <全限定消息名>]
                                                  解码一条 gatepb.Message 帧

不传 --code 时读取 data/session.json；没有就先运行 capture。
`);
}

/** Prints the account summary shared by observe and run. */
function printProfile(state) {
  console.log(`用户：${state.name}  Lv${state.level}  GID=${state.gid}  金币=${state.gold}  经验=${state.exp}`);
  if (state.unlockedSceneIds && state.unlockedSceneIds.length) {
    console.log(`已解锁场景：${state.unlockedSceneIds.join(',')}（1=农场，2=牧场）`);
  }
}

/**
 * Captures a fresh gateway login code from QQ miniapp memory and validates it immediately.
 * The scanner ignores the previously saved code and any candidate that fails a live gateway
 * login, then keeps scanning until the player reopens the farm miniapp and mints a new code.
 * On success the verified code and the first farm snapshot are persisted under data/.
 */
async function cmdCapture(flags) {
  const totalSeconds = Number(flags.seconds) > 0 ? Math.floor(Number(flags.seconds)) : 180;
  const deadline = Date.now() + totalSeconds * 1000;
  const script = path.join(ROOT, 'scripts', 'mem-scan-code.py');
  const candidatesFile = path.join(CONFIG.paths.dataDir, 'session-candidates.json');
  // The saved code is usually stale because QQ codes live only a couple of minutes.
  const excluded = new Set();
  const previous = loadSession();
  if (previous && previous.code) excluded.add(previous.code);

  console.log('');
  console.log('QQ 已封禁扫码登录，登录 code 需从小程序连接网关的 URL 中获取。');
  console.log('请现在打开 QQ 主窗口（可能在系统托盘），进入「QQ经典农场」小程序；');
  console.log('如果农场已经开着，请先关闭农场窗口再重新打开，让它生成新的登录 code。');
  console.log(`正在扫描 QQ 进程内存并在登录成功后自动保存（最多 ${totalSeconds} 秒）…`);
  console.log('');

  while (Date.now() < deadline) {
    const remainingSec = Math.max(5, Math.ceil((deadline - Date.now()) / 1000));
    const args = [
      '-u', script, '--seconds', String(remainingSec), '--interval', '1',
      '--exclude', [...excluded].join(','), '--candidates', candidatesFile,
    ];
    const result = spawnSync('python', args, { cwd: ROOT, stdio: 'inherit' });
    if (result.error) {
      throw new Error(`无法启动 python：${result.error.message}（本命令需要 Python 3.9+）`);
    }
    if (result.status !== 0) break;

    let candidates = [];
    try {
      candidates = JSON.parse(fs.readFileSync(candidatesFile, 'utf8'));
    } catch {
      candidates = [];
    }
    // Try the newest candidate first: it was most likely minted by the farm window just opened.
    for (const candidate of [...candidates].reverse()) {
      const code = String(candidate.code || '');
      if (!code || excluded.has(code)) continue;
      excluded.add(code);
      // A freshly minted code can race with the miniapp's own login, so try a second time
      // before discarding it; each attempt uses a clean client to avoid stale socket state.
      for (let attempt = 1; attempt <= 2; attempt += 1) {
        console.log(`尝试验证候选 code ${code.slice(0, 8)}…（第 ${attempt} 次）`);
        const client = new FarmClient();
        try {
          const state = await client.connect(code, { timeoutMs: 25000 });
          const reply = await getAllLands(client);
          const analysis = analyzeLands(reply.lands || []);
          saveSession({ code, platform: CONFIG.platform, nickname: state.name });
          saveState(buildSnapshot(client, analysis));
          printProfile(state);
          console.log(`农田状态：${summarize(analysis)}`);
          client.close('capture 完成');
          console.log(`登录 code 已保存：${code.slice(0, 8)}…（接下来可运行 observe 或 run）`);
          return;
        } catch (error) {
          console.log(`候选 code ${code.slice(0, 8)}… 验证失败：${error.message}`);
          try { client.close('验证失败'); } catch { /* already closed */ }
        }
      }
    }
    if (Date.now() >= deadline) break;
    console.log('未发现有效的新 code，继续扫描（请关闭并重新打开 QQ经典农场 小程序）…');
  }
  throw new Error('未捕获到新的有效登录 code：请关闭 QQ经典农场 窗口后重新打开，再运行 capture');
}

/**
 * Returns a usable login code from --code or the saved session.
 * A missing session is a hard error because the QR login path is disabled by Tencent.
 */
function ensureCode(flags) {
  if (typeof flags.code === 'string' && flags.code) return flags.code;
  const session = loadSession();
  if (session && session.code) return session.code;
  throw new Error('未找到登录 code：请先运行 `npm run capture`（或 node src/index.js capture）');
}

/** Builds the snapshot object stored in data/state.json after an observation. */
function buildSnapshot(client, analysis) {
  return {
    savedAt: new Date().toISOString(),
    user: client.getUserState(),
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
  };
}

/** Implements the read-only observe command, optionally watching push updates until Ctrl+C. */
async function cmdObserve(flags) {
  await loadProto();
  const code = ensureCode(flags);
  const client = new FarmClient();
  const state = await client.connect(code);
  printProfile(state);

  const refresh = async (reason) => {
    const reply = await getAllLands(client);
    const analysis = analyzeLands(reply.lands || []);
    saveState(buildSnapshot(client, analysis));
    console.log(`\n[${new Date().toLocaleTimeString()}] 农田状态（${reason}）：${summarize(analysis)}`);
    for (const line of formatAnalysis(analysis)) console.log(`  ${line}`);
    return analysis;
  };

  await refresh('首次');

  if (!flags.watch) {
    client.close('观察完成');
    return;
  }

  const intervalSec = Number(flags.interval) > 0 ? Number(flags.interval) : 15;
  cliLog.info(`进入监听模式：每 ${intervalSec}s 刷新一次，土地/物品推送会加速刷新；按 Ctrl+C 退出`);
  let refreshing = false;
  let queuedReason = '';
  const scheduleRefresh = (reason) => {
    if (refreshing) {
      queuedReason = reason;
      return;
    }
    refreshing = true;
    refresh(reason)
      .catch((error) => cliLog.warn(`刷新失败：${error.message}`))
      .finally(() => {
        refreshing = false;
        if (queuedReason) {
          const next = queuedReason;
          queuedReason = '';
          scheduleRefresh(next);
        }
      });
  };

  // Push events coalesce into one refresh through the queuedReason slot above.
  client.on('lands', ({ lands }) => {
    cliLog.info(`收到土地推送：${lands.length} 块发生变化`);
    scheduleRefresh('土地推送');
  });
  client.on('basic', () => cliLog.info(`基本信息变化：Lv${client.state.level} 金币=${client.state.gold} 经验=${client.state.exp}`));
  client.on('items', (changes) => {
    const text = changes.map((c) => `${c.item ? c.item.id : '?'}:${toNum(c.delta) >= 0 ? '+' : ''}${toNum(c.delta)}`).join(' ');
    cliLog.info(`物品变化：${text}`);
  });
  client.on('kickout', ({ reason }) => cliLog.warn(`被踢下线：${reason}`));
  client.on('close', ({ reason }) => {
    cliLog.warn(`连接已关闭：${reason}`);
    process.exitCode = 1;
  });

  const timer = setInterval(() => scheduleRefresh('定时'), intervalSec * 1000);
  await new Promise((resolve) => {
    const stop = () => {
      clearInterval(timer);
      client.close('用户退出');
      resolve();
    };
    process.once('SIGINT', stop);
    client.once('close', () => {
      clearInterval(timer);
      resolve();
    });
  });
}

/** Implements the automation command with feature toggles derived from CLI flags. */
async function cmdRun(flags) {
  await loadProto();
  const code = ensureCode(flags);
  const client = new FarmClient();
  const state = await client.connect(code);
  printProfile(state);

  const automation = new FarmAutomation(client, {
    dryRun: !!flags['dry-run'],
    strategy: typeof flags.strategy === 'string' ? flags.strategy : 'exp',
    doCare: !flags['no-care'],
    doHarvest: !flags['no-harvest'],
    doRemove: !flags['no-remove'],
    doPlant: !flags['no-plant'],
    doBuy: !flags['no-buy'],
    doFertilize: !flags['no-fertilize'],
    intervalMs: Number(flags.interval) > 0 ? Number(flags.interval) : 5000,
    saveState: (snapshot) => saveState(snapshot),
    logger: createLogger('auto'),
  });
  if (flags['dry-run']) cliLog.info('dry-run 模式：只分析和打印计划，不发送任何修改类请求');
  if (flags.once) {
    // Single-patrol mode is used for verification and cron-style scheduling; no loop starts.
    await automation.patrol();
    client.close('单轮完成');
    return;
  }
  automation.start();

  await new Promise((resolve) => {
    const stop = (signal) => {
      cliLog.info(`收到 ${signal}，正在停止…`);
      automation.stop();
      client.close('用户退出');
      resolve();
    };
    process.once('SIGINT', () => stop('SIGINT'));
    process.once('SIGTERM', () => stop('SIGTERM'));
    client.once('close', ({ reason }) => {
      automation.stop();
      if (reason) cliLog.warn(`连接断开：${reason}`);
      resolve();
    });
  });
}

/** Decodes a gatepb.Message given as base64 or hex and optionally decodes its body type. */
async function cmdDecode(positional, flags) {
  await loadProto();
  const raw = positional[0];
  if (!raw) throw new Error('用法: decode <base64|hex> [--hex] [--type <fullName>]');
  let buffer;
  if (flags.hex) {
    buffer = Buffer.from(raw.replace(/^0x/i, ''), 'hex');
  } else {
    buffer = Buffer.from(raw, 'base64');
  }
  const message = decode('gatepb.Message', buffer);
  const meta = message.meta || {};
  console.log('meta:', JSON.stringify({
    service_name: meta.service_name,
    method_name: meta.method_name,
    message_type: Number(meta.message_type) || 0,
    client_seq: toNum(meta.client_seq),
    server_seq: toNum(meta.server_seq),
    error_code: toNum(meta.error_code),
    error_message: meta.error_message || '',
  }));
  const body = Buffer.from(message.body || []);
  console.log(`body: ${body.length} bytes`);
  if (typeof flags.type === 'string' && flags.type) {
    const decoded = decode(flags.type, body);
    console.log(JSON.stringify(decoded, (key, value) => (value && value.type === 'Buffer' ? `<Buffer ${value.data.length}>` : value), 2));
  }
}

/** Parses the command name and dispatches to the matching implementation. */
async function main() {
  const [command, ...rest] = process.argv.slice(2);
  const { positional, flags } = parseArgs(rest);
  switch (command) {
    case 'capture':
      await cmdCapture(flags);
      break;
    case 'observe':
      await cmdObserve(flags);
      break;
    case 'run':
      await cmdRun(flags);
      break;
    case 'decode':
      await cmdDecode(positional, flags);
      break;
    case 'help':
    case '--help':
    case '-h':
    case undefined:
      showHelp();
      break;
    default:
      console.error(`未知命令：${command}`);
      showHelp();
      process.exitCode = 1;
  }
}

main().catch((error) => {
  console.error(`[错误] ${error.message}`);
  // A 400 handshake or auth error usually means the captured QQ code has expired or was consumed.
  if (/400|登录|code=|连接关闭|已中断/i.test(error.message)) {
    console.error('提示：登录 code 可能已过期，请重新运行 `npm run capture` 获取新的 code。');
  }
  process.exitCode = 1;
});
