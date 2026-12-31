# QQ经典农场 多账号全自动助手（Go 服务端 + Web 控制台）

直接与游戏网关通信的 QQ经典农场协议工具：**Go 版多账号服务端（`farmd`）** 自带网页控制台，用手机 QQ 扫码即可添加账号，随后全自动完成农场、牧场、活动、任务与好友互动；每个账号可以独立开关每一项自动化功能。仓库同时保留了 Windows 本地用的 Node.js 命令行工具（`capture` / `observe` / `run`）以及只读诊断工具 `farmprobe`。

> ⚠️ 自动化操作可能违反游戏服务条款，存在被限流、踢下线或封号的风险；登录 code 等同于游戏会话凭证。请仅用于自己的账号、控制频率，切勿外传 `data/` 目录与 `.env`。

![Web 控制台总览](docs/screenshots/console-overview.png)

> 截图中的账号、金币、日志均为演示数据。

## 功能说明

### 多账号服务端（Go `farmd`）

- **每个账号一个独立 Worker**：独立的 TSDK wasm 实例、网关长连接、心跳 / ACE 上报与自动循环，账号之间不共享登录态。
- **手机 QQ 扫码添加 / 更新账号**：通过 NapCat + `qq-miniapp-openauth` 插件完成扫码授权，自动换取登录 code、创建或更新账号并立即注销 NapCat 会话；也支持手动粘贴已有 code。
- **掉线自愈**：断线按 `10s → 30s → 90s → 300s` 阶梯重连；code 过期时停在「等待扫码」，在控制台重新扫码即可，无需重启服务。新 code 会先验证通过再替换现有会话，坏 code 不会打断正在运行的账号。
- **热重载配置表**：`gameConfig/*.json` 定时检查 mtime 自动重载，控制台也可手动触发；跟进新作物、新活动无需重启。
- **实时状态面板**：每 3 秒刷新总览、每账号农田摘要（可收 / 草 / 虫 / 缺水 / 枯死 / 空地 / 生长中）、下一块成熟倒计时、自动循环统计与全局 / 单账号日志。
- **状态优先的控制台**：首屏先展示「今日战果」（当前资产 + 今日净变化 + 24 小时动作趋势），再展示当前健康状态、需要关注的问题、接下来会发生的事件，以及农场 / 牧场 / 餐厅三大场景的状态示意图；所有功能默认开启，控制台不再展示逐项开关，只保留账号菜单里的「暂停全部自动化」应急动作。
- **细粒度开关**：所有自动化功能默认开启；控制台不再展示逐项开关，只保留「暂停全部自动化」。账号支持备注、启用 / 停用、扫码更新与删除。

### 自动化能力（逐账号可开关）

| 分组 | 功能 | 说明 |
|---|---|---|
| 农田 | 一键务农 | 自动浇水、除草、除虫（`Farming`） |
| 农田 | 收获 / 铲除 | 成熟作物自动收获，枯死作物自动铲除 |
| 农田 | 播种 / 自动买种 | 背包有空地种子则播种；没种子且开启「自动买种」时购买当前可买的最高等级种子；不自动花费点券 / 钻石购买 |
| 农田 | 施肥 | 新种下的土地自动使用普通化肥（需背包有化肥，失败冷却 10 分钟） |
| 农田 | 解锁 / 升级土地 | 按服务端可解锁/可升级标记自动调用 `UnlockLand` / `UpgradeLand`，成功后刷新土地再种植 |
| 农田 | 稀有种子商店 | 轮换期间用金币买空稀有种子上架格子，不自动花费点券 / 钻石 |
| 农田（固定选种规则） | 活动种子优先 | 背包有活动种子先种活动种子，否则种当前可种的最高等级作物；`EventPlants.json` 中的活动作物按真实等级参与排序 |
| 活动 | 活动领种 | 每日自动领取当前活动种子（如「琼酿换万金」黑布林种子），并每日用 60 点券购买一次黑布林点券礼包 |
| 活动 | 琼酿换万金 | 黑布林自动酿造（最多 3 轮），分享后按 1.5 倍出售换金豆豆 |
| 活动 | 分享活动奖励 | 自动发现当前分享活动（如「雪乡围炉-有福同享」），完成首次分享、每日奖励与可领档位奖励 |
| 活动 | 狗狗出游 | 自动领见面礼 / 来信 / 结算，补齐食物和玩具并自动出发（食物缺货时用金币买 1 份） |
| 牧场 | 牧场日常（9 个独立开关） | 切换至牧场场景后按开关执行：收产物、清洁、触发生产、收获动物、放养幼崽（不足用金券买）、补充牧草（不足用金券买）、使用罐头、喂养动物、升级牧场与设施（金券），再切回农场 |
| 农场 | 农场任务与福利 | 补齐客户端上报类成长任务，领取农场每日 / 成长任务、活跃宝箱、农场商城每日免费福利，并自动领取每日分享礼包 |
| 牧场 | 牧场任务与福利 | 补齐客户端上报类成长任务，领取牧场每日 / 成长任务、每日免费福利（罐头等），并自动领取牧场每日分享礼包（share_id=102） |
| 餐厅 | QQ餐厅（13 个独立开关） | 切换至餐厅场景（scene 3）：清理垃圾与社交物品、订单结账、自动补货（美食金币保留 10000）、上架/升级菜品、研究菜谱（试配+研发，美食金币保留 10000）、领取兼职工资与雇佣结算、自动雇佣/调整 NPC 员工（按灶台配比，美食金币保留 10000）、自动偷师（派遣/召回/结清学费，只允许美食金币，不花钻石）、摆放装饰/外卖道具、领取开业大吉与爆单计划活动奖励、任务（含客户端上报进度）、按商城页签领取每日免费福利/开业分享、自动出售可售物品，结束后切回农场 |
| 自动出售 | 农场自动出售果实 | 定时出售农场背包里的普通作物果实换金币；保留牧草（7001）、活动作物果实（如黑布林 40017）与锁定物品 |
| 自动出售 | 牧场自动出售产物 | 牧场巡查时出售牧场背包里带出售价格且无出售条件的牧场产物（ItemInfo type 106/107） |
| 自动出售 | 餐厅自动出售物品 | 餐厅巡查时出售餐厅背包里带有效出售价格的物品 |
| 好友 | 好友帮忙 | 巡查好友，自动帮忙浇水、除草、除虫 |
| 好友 | 偷菜 | 自动收获好友成熟的可偷作物（默认关闭，按需开启） |
| 好友 | 放草放虫 | 给好友可放置的作物放虫 / 放草，遵守服务器每日额度 |

### Web 控制台

- 单页应用（`web/index.html` 通过 `go:embed` 打进二进制），无需额外前端构建。
- 除 `/api/health` 外所有 API 都需要管理员 Token（`X-Admin-Token` 或 `Authorization: Bearer`），Token 只在浏览器本地保存。
- 扫码面板、手动添加面板、账号卡片、分组开关、日志查看、配置热重载一应俱全。

| 控制台总览 | 扫码授权 | 自动化开关与日志 |
|---|---|---|
| ![总览](docs/screenshots/console-overview.png) | ![扫码](docs/screenshots/console-qr-login.png) | ![开关](docs/screenshots/console-automation.png) |

## 工作原理

```
浏览器 ──HTTPS──▶ OpenResty / Nginx ──HTTP──▶ farm-bot:3000 (Go farmd, 多账号)
                                               │  ├─ 每账号一个 Worker（独立 TSDK wasm + 网关连接 + 自动循环）
                                               │  └─ NapCat 客户端 ──内网──▶ napcat:6099 (headless QQNT + 扫码插件)
                                               └── wss://gate-obt.nqf.qq.com/prod/ws（每账号一个长连接）
```

- 每帧是 `gatepb.Message { meta, body, auth_token }`：请求体由官方 `tsdk.wasm`（wazero 运行）加密，登录后第一帧携带 TSDK 的 `getEncryptedInitInfo()` 作为 `auth_token`，之后每帧使用随机 token。
- `PlayerLogin` 登录，心跳 25s，ACE `AntiData` 上报每 5s 轮询；登录、心跳、ACE 与业务 RPC 共用同一个「在途请求槽位」串行发送，业务请求额外带 `250ms + 0~150ms` 抖动，避免突发请求被网关静默拉黑。
- 心跳连续失败或 80 秒收不到任何网关帧时主动断开重连，避免半开连接假死。
- 农田状态来自 `PlantService/AllLands`：按服务器时钟判断每块地的生长阶段、成熟倒计时与缺水 / 草 / 虫标记；`LandsNotify` 推送只用于提前唤醒下一轮巡田。
- 默认巡田间隔 `5s + 0~3s` 随机抖动；好友、牧场等模块有各自更慢的节流间隔，不会阻塞主循环。

## 目录结构

```
cmd/farmd/main.go          Go 入口：serve（多账号服务端）/ observe（只读探测）
cmd/farmprobe/             只读诊断客户端：登录后探测 AllLands、好友发现、活动与商城接口
internal/
  tsdk/                    wazero 运行官方 TSDK wasm（主机导入、加解密、ACE 接口）
  gateway/                 网关客户端：连接、登录、组帧、请求队列、心跳、推送、ACE 调度
  farm/                    农田 / 好友 / 牧场 / 活动 / 任务 / 出游 / 商店等 RPC 与自动循环
  gamecfg/                 Plant/ItemInfo/EventPlants 等配置表加载与热重载
  napcat/                  NapCat WebUI + qq-miniapp-openauth 插件客户端（扫码任务）
  server/                  多账号 Manager + Worker 状态机 + HTTP API + 内嵌控制台
  logx/                    日志与每账号日志环
  pb/                      由 proto/ 生成的 Go protobuf 代码
web/                       控制台单页（go:embed 进二进制）
assets/tsdk.wasm           官方 TSDK wasm（版本与 sha256 在 cmd/farmd/main.go 固定校验）
gameConfig/                Plant.json / ItemInfo.json / EventPlants.json / RoleLevel.json / ranch/*.json 等
proto/                     协议定义（更新协议时用于重新生成 internal/pb）
deploy/
  napcat/                  NapCat 镜像定制：entrypoint、qq-miniapp-openauth 插件、Dockerfile
  init-server.sh           VPS 初始化：生成 .env（随机 ADMIN_TOKEN）与 data/secrets/napcat-token
  cacert.pem               镜像内置 TLS 根证书
  remote.py                通过 SSH/SFTP 执行部署脚本（凭据仅来自环境变量，不落盘）
Dockerfile                 Go 多阶段构建 → alpine 运行镜像
docker-compose.yml         farm-bot（仅监听 127.0.0.1:18080）+ napcat（仅内网 6099）
docs/screenshots/          控制台截图（演示数据）
src/ scripts/ package.json 本地 Windows 工具：get-code.py / mem-scan-code.py（登录 code 获取）与 JS 版 capture / observe / run / 旧版 server
```

## 快速开始（Go 服务端）

本地需要 Go 1.26+。

```bash
go test ./...                                      # TSDK / NapCat / farm 各模块单元测试
go run ./cmd/farmd                                 # 本机启动服务端（默认 :3000，读取当前目录的 data/ assets/ gameConfig/）
go run ./cmd/farmd observe --code <登录code>       # 单账号只读探测（验证网关登录）
go run ./cmd/farmprobe -h                          # 只读诊断工具，探测地块 / 好友 / 活动等接口
```

- 未设置 `ADMIN_TOKEN` 时进程会生成随机 Token 并打印在日志里；生产环境务必在 `.env` 中固定。
- 浏览器打开控制台，输入管理员 Token 后：点 **「＋ 扫码添加账号」** → 手机 QQ 扫码并确认 → 自动新增账号并开始全自动挂机；已有账号可点「扫码更新」刷新 code，或在「手动添加」里粘贴抓包得到的 code。
- 扫码功能依赖 NapCat 容器；不启动 NapCat 时服务端和页面也能运行，只是扫码按钮不可用。

### 登录 code 是怎么来的？如何快速获取

登录 code 不是账号密码，而是 QQ 小程序打开农场时，放在网关 WebSocket 地址里的临时凭证：

```
wss://gate-obt.nqf.qq.com/prod/ws?platform=qq&os=iOS&ver=1.19.0.2_20261228&code=<登录 code>&openID=
```

它有效期约 2 分钟，过期后网关返回 HTTP 400，需要重新生成。仓库支持两种获取方式：

#### 方式一：NapCat 扫码（服务器部署推荐）

1. 在控制台点「＋ 扫码添加账号」或已有账号的「扫码更新」。
2. `farmd` 通过 NapCat WebUI 创建扫码登录任务，手机 QQ 扫码确认后，NapCat 内的无头 QQNT 临时登录。
3. `farmd` 请求 NapCat 插件 `qq-miniapp-openauth`，插件调用 QQNT 的 `NodeMiscService`（`checkSessionForMiniApp` / `loginWithAppId` / `getOpenCodeWithAppId` / `getOpenAuth`）获取农场小程序（appId `1112386029`）的授权 code。
4. `farmd` 用该 code 连接游戏网关并验证成功，随后立即注销 NapCat 的临时 QQ 会话，避免长期占用你的 QQ 登录。
5. 如果设置 `NAPCAT_KEEP_LOGIN=true`，扫码后 NapCat 会保持 QQ 登录不注销；之后 `farmd` 每次重启、容器重建或 code 过期时，会自动请求插件用这个常驻会话换取新的农场 code 并重新连接，不需要再重开小程序。代价是服务器上的 NapCat 会一直占着你的 QQ 在线，电脑端 QQ 可能被顶下线（手机 QQ 不受影响）；随时可把该变量改回 `false` 并重启恢复原行为。

#### 方式二：Windows 本机小工具 `scripts/get-code.py`（无需 NapCat）

适用于 Windows 电脑上已登录 PC QQ（QQNT）的场景，一条命令完成「扫描内存 → 提取 code → 提交给服务端」：

```powershell
# 自动扫描并提交到 farmd（服务器只有一个账号时可省略 --account）
python scripts/get-code.py --submit https://farm.xiaoshitou.lol --token <ADMIN_TOKEN>

# 只打印 code，不提交（自己粘贴到控制台「手动添加 / 提交 code」）
python scripts/get-code.py
```

操作步骤：先运行上面的命令，然后在 QQ 里**完全关闭并重新打开**「QQ经典农场」小程序（不是最小化/切后台），小程序重新打开时会生成新的 code，工具会在最多 `--seconds` 秒（默认 120）内扫到并自动提交。服务器有多个账号时加 `--account acc_xxxxxxxxxxxx` 指定；也可用 `npm run get-code -- --submit ... --token ...`，或 Node 版 `npm run capture`。

原理与说明：

- 小程序的 WebView 打开时会向 `gate-obt.nqf.qq.com/prod/ws` 发起 WebSocket 连接，带 `code=...` 的完整 URL 会留在当前用户自己的 `QQ.exe` 进程内存里。
- `scripts/mem-scan-code.py` 使用 Windows `ReadProcessMemory` **只读**扫描当前用户的 `QQ.exe` 进程（renderer / network service），匹配网关域名和 `/prod/ws?platform=` 后解析 `code` 参数；`scripts/get-code.py` 是带中文引导和一键提交的友好封装。
- 不安装任何第三方 Python 包，不修改 QQ 进程，不需要系统代理或 TLS 抓包，也不能用于获取他人的 code。
- 仅支持 Windows；Linux 服务器上没有本机 QQ 进程，请使用方式一（NapCat 扫码）。
- 保存过的旧 code 会被自动忽略；如果扫描到的 code 已过期，工具会继续扫描直到超时，这时请确认是彻底关闭后重新打开的小程序窗口。

### 环境变量

| 变量 | 默认值 | 说明 |
|---|---|---|
| `ADMIN_TOKEN` | 随机生成 | 控制台与 API 的管理员 Token（`X-Admin-Token` 或 `Authorization: Bearer`） |
| `PORT` | `3000` | 容器内监听端口 |
| `FARM_DATA_DIR` | `./data` | 数据目录（`accounts.json`、`tsdk/<账号>`、`accounts/<账号>/state.json`） |
| `GAME_CONFIG_DIR` | `./gameConfig` | 配置表目录（挂载后可直接替换 JSON 热更新） |
| `TSDK_WASM_PATH` | `./assets/tsdk.wasm` | TSDK wasm 路径 |
| `FARM_TSDK_VERSION` / `FARM_TSDK_SHA256` | 见 `cmd/farmd/main.go` | 更换新版 wasm 时覆盖（无需重新编译） |
| `FARM_TSDK_APP_ID` / `FARM_TSDK_GAME_ID` | `1112386029` / `3167` | TSDK 使用的 AppID / GameID |
| `NAPCAT_WEBUI_URL` | `http://napcat:6099/api` | NapCat WebUI 地址 |
| `NAPCAT_OPENAUTH_URL` | `http://napcat:6099/plugin/qq-miniapp-openauth/api` | 扫码插件地址 |
| `NAPCAT_TOKEN_FILE` | — | 与 NapCat 共享的 Token 文件（compose 中为 `/app/secrets/napcat-token`） |
| `NAPCAT_KEEP_LOGIN` | `false` | 设为 `true` 时扫码后保留 NapCat 的 QQ 登录态，farmd 重启 / 掉线 / code 过期时自动通过插件续取新 code（免去每次重开小程序；代价是 NapCat 长期占用该 QQ 在线，可能顶掉电脑端 QQ） |
| `FARM_PATROL_INTERVAL_MS` / `FARM_PATROL_JITTER_MS` | `5000` / `3000` | 巡田间隔与随机抖动 |
| `LOG_LEVEL` | `info` | `debug` / `info` / `warn` / `error` |

### HTTP API

所有 `/api/*`（除 `/api/health`）都需要管理员 Token。

| 接口 | 说明 |
|---|---|
| `GET /` | 控制台页面（引导输入管理员 Token） |
| `GET /api/health` | 健康检查（Docker healthcheck 用） |
| `GET /api/status` | 全部账号状态、农田摘要、下一块成熟倒计时、自动化统计、配置表计数、全局日志 |
| `POST /api/napcat/login` `{accountId?, refresh?}` | 创建扫码任务；不传 `accountId` 表示新增账号，传入则更新该账号 code；返回 `taskId` 与二维码 data URL |
| `GET /api/napcat/login/{id}` | 轮询任务：`waiting_scan → scanned → confirmed → done / failed / expired / cancelled`；确认后自动换取 code、创建/更新账号并连接 |
| `POST /api/napcat/login/{id}/cancel` | 取消任务并清理 NapCat 的临时 QQ 登录 |
| `POST /api/accounts` `{code, label?, strategy?}` | 用已有登录 code 手动添加账号（先验证再接入） |
| `POST /api/accounts/{id}/code` `{code}` | 为已有账号提交新的登录 code（失败会回滚，不影响正在运行的连接） |
| `PATCH /api/accounts/{id}` `{enabled?, options?, label?, uin?, strategy?}` | 启用/停用、编辑全部自动化开关、备注、绑定 UIN |
| `DELETE /api/accounts/{id}` | 删除账号并停止其 Worker |
| `POST /api/admin/reload-config` | 热重载 `gameConfig/*.json` |
| `POST /api/accounts/{id}/giftcode` `{code? / codes?}` | 口令码兑换（游戏内「设置 → 口令码兑换」），支持一次提交多个码，按顺序兑换并返回每个码的奖励/失败原因 |
| `POST /api/accounts/{id}/probe-mall` `{slots?, scene?}` | 诊断：读取商城指定槽位 |
| `POST /api/accounts/{id}/probe-commerce` | 诊断：读取商城场景与商店服务信息 |
| `POST /api/accounts/{id}/probe-activity` | 诊断：读取当前活动元数据 |

### 多账号与重连模型

- 每个账号一个 `Worker`：独立的 TSDK wasm 实例（约 65MB 线性内存 + 运行开销，建议每账号预留 100~150MB）、独立网关连接与自动循环，互不共享登录态。
- 连接失败按 `10s → 30s → 90s → 300s` 用当前 code 重连；网关返回 HTTP 400（code 过期）立即停在 `waiting_code`，在控制台重新扫码即可，无需重启服务。
- 新 code 先用临时 TSDK + 临时连接验证通过后才替换现有会话，坏 code 不会打断健康运行中的账号。
- 账号数据保存在 `data/accounts.json`（含 code，权限 600）；每轮观测快照写入 `data/accounts/<id>/state.json`。

## 服务器部署（Docker Compose）

### 1. 启动容器

```bash
cd /opt/qq-farm
bash deploy/init-server.sh          # 生成 .env（随机 ADMIN_TOKEN 并打印）与 data/secrets/napcat-token
docker compose up -d --build        # 构建 Go 镜像 + NapCat 镜像
docker compose ps                   # farm-bot: 127.0.0.1:18080->3000；napcat: 仅内网 6099
```

要点：

- `farm-bot` 只发布到宿主机 `127.0.0.1:18080`，由 OpenResty / Nginx 对外提供 HTTPS；NapCat 的 6099 不映射公网。
- **共享 Token 文件名必须一致**：`farm-bot` 读 `/app/secrets/napcat-token`（宿主机 `data/secrets/napcat-token`），NapCat 侧 `NAPCAT_TOKEN_FILE` 必须是 `/app/napcat-auth/napcat-token`；否则 NapCat 会自建另一个 token 导致 WebUI 登录 `token is invalid`。
- `gameConfig/` 与 `assets/` 从宿主机只读挂载，更新配置表或 wasm 不必重建镜像。
- 原 `mlikiowa/napcat-docker` 已于 2026-11-16 从 Docker Hub 下架；compose 默认使用社区备份镜像 `superen7527/napcat-docker:v4.18.42`，可在 `.env` 里用 `NAPCAT_IMAGE` 切换镜像源。
- 请自行准备 `.env` 与 HTTPS 反向代理，不要把 `.env`、`data/` 提交到仓库或发给他人。

### 2. 反向代理参考（OpenResty / Nginx）

将域名反向代理到 `http://127.0.0.1:18080`，并保留 WebSocket / 长连接所需的头与超时：

```nginx
location ^~ / {
    proxy_pass http://127.0.0.1:18080;
    proxy_set_header Host $host;
    proxy_set_header X-Real-IP $remote_addr;
    proxy_set_header X-Forwarded-For $proxy_add_x_forwarded_for;
    proxy_set_header Upgrade $http_upgrade;
    proxy_set_header Connection $http_connection;
    proxy_set_header X-Forwarded-Proto $scheme;
    proxy_http_version 1.1;
    proxy_read_timeout 300s;
}
```

验证：`curl -I https://你的域名/` 返回 200，`/api/health` 返回 `{"ok":true,...}`。

### 3. 使用流程

1. 打开控制台地址，填入 `ADMIN_TOKEN`（在服务器 `.env` 里）。
2. 点 **「＋ 扫码添加账号」**，手机 QQ 扫码并确认。
3. 页面显示 `✅ 登录成功，自动循环已启动` 后，该账号出现在「我的农场账号」列表：持续巡田、自动务农 / 收获 / 铲除 / 补种 / 施肥，并按需执行活动、牧场、任务与好友自动化；可随时开关单项操作、停用或删除。
4. 扫码期间 NapCat 会临时登录该 QQ（电脑端 QQ 可能被短暂顶下线），拿到 code 后服务端立即注销 NapCat 会话；`data/napcat/` 仅保存 NapCat 自身配置。
5. 掉线且 code 过期时，账号状态变为「等待扫码」——点该账号的「扫码更新」重新扫一次即可，或「手动添加 / 提交 code」。

## 维护与更新（跟进游戏活动和版本）

- **活动作物 / 新作物（最常见）**：把更新后的 `Plant.json`、`ItemInfo.json`、`EventPlants.json` 覆盖到服务器的 `gameConfig/`，在控制台点「重载配置表」（或调用 `POST /api/admin/reload-config`）；服务端也会定时检查文件 mtime 自动重载。活动种子会优先种植，`EventPlants.json` 里等级为真实等级，可绕过基础表中的占位等级限制。
- **客户端版本更新**：登录 / 心跳回包里的 `version_info.version_force / version_recommend` 会自动采用更新、不降级；`ver` 参数、Referer 资源版本随配置更新。当前默认客户端版本见 `internal/gateway/config.go` 的 `DefaultClientVersion`。
- **协议字段变化**：替换 `proto/*.proto` 后用 `protoc` + `protoc-gen-go` 重新生成 `internal/pb/*.pb.go`，再 `docker compose up -d --build`。
- **TSDK wasm 更新**：从官方小程序缓存取新 `tsdk.wasm`，替换 `assets/tsdk.wasm`，在 `.env` 设置 `FARM_TSDK_VERSION`、`FARM_TSDK_SHA256`（必要时调整 `internal/tsdk/tsdk.go` 的导出表映射与主机导入），重启容器。
- **登录 code 过期**：控制台重新扫码（见上），不需要改任何配置。

重新生成 protobuf（Windows 示例，`protoc` 29.3 + `protoc-gen-go` 1.36.12）：

```powershell
$files = 'game.proto','corepb.proto','userpb.proto','plantpb.proto','itempb.proto','shoppb.proto','friendpb.proto','visitpb.proto','weatherpb.proto','notifypb.proto','taskpb.proto','acepb.proto'
$opts = $files | ForEach-Object { "--go_opt=M$_=qqfarm/internal/pb;pb" }
protoc -I proto --go_out=internal/pb --go_opt=paths=source_relative @opts ($files | ForEach-Object { "proto/$_" })
```

## 本地 Windows 工具（JS CLI，可选）

保留的 Node.js 工具适合在 Windows 本机做只读探测或单账号运行：

```powershell
npm install
python scripts/get-code.py               # 快速获取登录 code（Windows，需 Python 3.9+，可加 --submit 自动提交）
npm run capture                          # 扫描本机 QQ 小程序进程内存抓取并验证登录 code（Windows，需 Python 3.9+）
npm run observe                          # 只读观测：账号信息 + 每块地状态
npm run observe -- --watch               # 持续监听 + 推送刷新
npm run run -- --dry-run                 # 只读空跑，打印计划
npm run run                              # 单账号自动循环（--strategy highest 可切最高等级）
npm run test:offline                     # 离线自检（proto / TSDK / 农田分析）
npm run test:server                      # 旧版 Node 服务端自检（mock NapCat + fake 网关）
```

说明：JS 版 `src/server.js` 为早期的单账号 Node 服务端，已由 Go `farmd` 取代；`npm run capture` 依赖 Windows QQ 小程序进程，不适用于 Linux 服务器——服务器上一律用网页里的 NapCat 扫码。

## 已知限制与风险

- **登录 code 短时效**：实测约 2~3 分钟内可多次连接，过期后网关返回 HTTP 400；长连接期间靠心跳保活，断线重连需 code 仍有效或重新扫码。
- **NapCat 临时顶号**：扫码期间 NapCat 登录同一 QQ 号，可能顶掉电脑端 QQ；拿到 code 后会自动注销，失败时日志 / 任务标记 `cleanup_failed`。新设备首次登录可能触发 QQ 安全验证。
- **资源占用**：每个账号一个 TSDK wasm 实例，约 100~150MB 内存；多账号交错运行，建议低频率、不要多号猛刷。
- **风控**：云服务器机房 IP 的风险高于家用宽带；保持默认节奏，出现频繁限流 / 踢下线时调大 `FARM_PATROL_INTERVAL_MS`。
- **NapCat 生态变化**：原上游镜像已下架，当前依赖备份镜像与 `v4.18.42` 的插件接口；NapCat 升级后需重新核对 `deploy/napcat/entrypoint.sh`（插件白名单注入）与插件代码。
- **游戏版本迭代**：协议、配置表与活动 id 会随官方更新变化，失效时请对照最新客户端抓包更新 `proto/`、`gameConfig/` 与对应模块。

## 近期更新日志

完整记录见 [CHANGELOG.md](CHANGELOG.md)，近期重点：

- **2027-01-01**：更新客户端到 `1.19.0.2_20261228` 与 TSDK `v3.9.0.1798376485`；补齐任务进度上报与场景过滤、每日/牧场分享、分享活动、土地解锁/升级、牧场设施升级、餐厅菜谱研发，以及餐厅自动雇佣/调岗、偷师（派遣/召回/结清学费）、装饰/外卖道具、开业大吉/爆单计划活动奖励和商城页签福利/开业分享。
- **2026-12-21**：新增牧场打理（收产物 / 清洁 / 生产 / 收获 / 放养幼崽 / 补牧草 / 喂罐头）、宠物出游、每日任务与活跃宝箱、好友帮忙 / 偷菜 / 放草放虫、活动领种与琼酿换万金、稀有种子商店、每日免费福利与黑布林点券礼包；控制台新增分组开关、每账号日志与诊断接口；升级到客户端 `1.18.2.24_20261218` 与 TSDK `v3.9.0.1797539261`，修复 TSDK 初始化 token、网关半开连接检测与 NapCat 二维码恢复。
- **2026-12-19 ~ 12-20**：Go 多账号服务端 `farmd` 与 Web 控制台、NapCat 扫码链路、Docker Compose 部署上线；TSDK 运行时、网关串行请求队列、农田分析器与基础自动循环完成实测。

## 数据来源与致谢

- 协议字段、服务名与登录流程参考社区开源项目：`linguo2625469/qq-farm-bot`（MIT）、`sulimu2/qq-farm-bot`（MIT）、`BUGDey/qq-farm-bot`、`Penty-d/qq-farm-bot-ui`，以及本机官方小程序缓存中的 `tsdk.wasm`、`Plant.json`、`ItemInfo.json` 等资源。
- NapCat 扫码链路（WebUI 调用顺序、`qq-miniapp-openauth` 插件路由契约、容器入口脚本的插件注入方式）参考 `BUGDey/qq-farm-bot` 针对 `napcat-docker v4.18.42` 的实现并做了精简重写。

## 免责声明与许可

本项目仅供学习、研究与个人账号辅助使用，请遵守游戏服务条款与所在地法律法规，因使用本项目产生的任何后果由使用者自行承担。

[MIT License](LICENSE)
