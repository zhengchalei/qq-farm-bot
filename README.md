# QQ经典农场 多账号全自动助手（Go 服务端 + Web 控制台）

直接与游戏网关通信的 QQ经典农场协议工具：**Go 版多账号服务端（`farmd`）** 自带网页控制台，提交登录 code 即可添加账号，随后全自动完成农场、牧场、餐厅、活动、任务与好友互动；所有自动化功能默认开启，控制台只保留「暂停全部自动化」。登录 code 通过 Windows 本机小工具 `scripts/get-code.py` 从 QQ 小程序进程内存中获取，或手动粘贴，不再依赖 NapCat / 无头 QQ。仓库同时保留了 Windows 本地用的 Node.js 命令行工具（`capture` / `observe` / `run`）以及只读诊断工具 `farmprobe`。

> ⚠️ 自动化操作可能违反游戏服务条款，存在被限流、踢下线或封号的风险；登录 code 等同于游戏会话凭证。请仅用于自己的账号、控制频率，切勿外传 `data/` 目录与 `.env`。

![Web 控制台总览](docs/screenshots/console-overview.png)

> 状态优先总览：今日战果、当前状态与需要关注、接下来事件、农场 / 牧场 / 餐厅状态示意图（账号名称与 QQ 号已做演示化处理）。

![更新登录 code](docs/screenshots/console-code-update.png)

> 账号菜单中的「更新登录 code」面板：配合 `scripts/get-code.py` 或手动粘贴登录 code。

## 功能说明

### 多账号服务端（Go `farmd`）

- **每个账号一个独立 Worker**：独立的 TSDK wasm 实例、网关长连接、心跳 / ACE 上报与自动循环，账号之间不共享登录态。
- **提交登录 code 添加 / 更新账号**：在控制台菜单「手动添加账号」或「更新登录 code」粘贴 code，或用 `python scripts/get-code.py --submit URL --token TOKEN` 一键从本机 QQ 小程序获取并提交；不再依赖 NapCat / 无头 QQ。
- **掉线自愈**：断线按 `10s → 30s → 90s → 300s` 阶梯重连；code 过期时停在「等待登录」，在控制台提交新 code 即可，无需重启服务。新 code 会先验证通过再替换现有会话，坏 code 不会打断正在运行的账号。
- **热重载配置表**：`gameConfig/*.json` 定时检查 mtime 自动重载，控制台也可手动触发；跟进新作物、新活动无需重启。
- **实时状态面板**：每 3 秒刷新总览、每账号农田摘要（可收 / 草 / 虫 / 缺水 / 枯死 / 空地 / 生长中）、下一块成熟倒计时、自动循环统计与全局 / 单账号日志。
- **状态优先的控制台**：首屏先展示「今日战果」（当前资产 + 今日净变化 + 24 小时动作趋势），再展示当前健康状态、需要关注的问题、接下来会发生的事件，以及农场 / 牧场 / 餐厅三大场景的状态示意图；所有功能默认开启，控制台不再展示逐项开关，只保留账号菜单里的「暂停全部自动化」应急动作。
- **账号管理**：账号支持备注、启用 / 停用、更新登录 code 与删除；所有自动化功能默认开启，控制台不再展示逐项开关，只保留「暂停全部自动化」。

### 自动化能力（默认全部开启）

| 分组 | 功能 | 说明 |
|---|---|---|
| 农田 | 一键务农 | 自动浇水、除草、除虫（`Farming`） |
| 农田 | 收获 / 铲除 | 成熟作物自动收获，枯死作物自动铲除 |
| 农田 | 播种 / 自动买种 | 背包有空地种子则播种；没种子且开启「自动买种」时购买当前可买的最高等级种子；不自动花费点券 / 钻石购买 |
| 农田 | 施肥 | 新种下的土地自动使用普通化肥（背包没有化肥时静默跳过；服务端返回容器不足不告警） |
| 农田 | 解锁 / 升级土地 | 按服务端可解锁/可升级标记自动调用 `UnlockLand` / `UpgradeLand`，成功后刷新土地再种植 |
| 农田 | 稀有种子商店 | 轮换期间用金币买空稀有种子上架格子，不自动花费点券 / 钻石 |
| 农田（固定选种规则） | 活动种子优先 | 背包有活动种子先种活动种子，否则种当前可种的最高等级作物；`EventPlants.json` 中的活动作物按真实等级参与排序 |
| 活动 | 活动领种 | 每日自动领取当前活动种子（如「琼酿换万金」黑布林种子），并每日用 60 点券购买一次黑布林点券礼包 |
| 活动 | 琼酿换万金 | 黑布林自动酿造（最多 3 轮），分享后按 1.5 倍出售换金豆豆 |
| 活动 | 分享活动奖励 | 自动发现当前分享活动（如「雪乡围炉-有福同享」），刷新活动组后携带可用礼包 `item_uid/item_id` 完成首次分享；暂无可分享礼包时静默跳过首次分享，继续每日奖励与可领档位奖励 |
| 活动 | 狗狗出游 | 自动领见面礼 / 来信 / 结算，补齐食物和玩具并自动出发（食物缺货时用金币买 1 份） |
| 牧场 | 牧场日常（默认全部开启） | 切换至牧场场景后自动执行：收产物、清洁、触发生产、收获动物、放养幼崽（不足用金券买）、补充牧草（不足用金券买）、使用罐头、喂养动物、升级牧场与设施（金券），再切回农场 |
| 农场 | 农场任务与福利 | 补齐客户端上报类成长任务，领取农场每日 / 成长任务、活跃宝箱、农场商城每日免费福利，并自动领取每日分享礼包 |
| 牧场 | 牧场任务与福利 | 补齐客户端上报类成长任务，领取牧场每日 / 成长任务、每日免费福利（罐头等），并自动领取牧场每日分享礼包（share_id=102） |
| 餐厅 | QQ餐厅 | 切换至餐厅场景（scene 3）：清理垃圾与社交物品、订单结账、自动补货（美食金币保留 10000）、上架/升级菜品、研究菜谱（试配+研发，美食金币保留 10000）、领取兼职工资与雇佣结算、自动调整岗位并雇佣可负担的 NPC / 好友候选人补齐厨师/服务员/安保（按灶台配比，美食金币保留 10000）、自动偷师（派遣/召回/结清学费，只允许美食金币，不花钻石）、摆放装饰/外卖道具、领取开业大吉与爆单计划活动奖励、任务（含客户端上报进度）、按商城页签领取每日免费福利/开业分享、自动出售可售物品，结束后切回农场 |
| 自动出售 | 农场自动出售果实 | 定时出售农场背包里的普通作物果实换金币；保留牧草（7001）、活动作物果实（如黑布林 40017）与锁定物品 |
| 自动出售 | 牧场自动出售产物 | 牧场巡查时出售牧场背包里带出售价格且无出售条件的牧场产物（ItemInfo type 106/107） |
| 自动出售 | 餐厅自动出售物品 | 餐厅巡查时出售餐厅背包里带有效出售价格的物品 |
| 好友 | 好友帮忙 | 巡查好友，自动帮忙浇水、除草、除虫 |
| 好友 | 偷菜 | 自动收获好友成熟的可偷作物（默认关闭，按需开启） |
| 好友 | 放草放虫 | 给好友可放置的作物放虫 / 放草，遵守服务器每日额度 |

### Web 控制台

- 单页应用（`web/index.html` 通过 `go:embed` 打进二进制），无需额外前端构建。
- 除 `/api/health` 外所有 API 都需要管理员 Token（`X-Admin-Token` 或 `Authorization: Bearer`），Token 只在浏览器本地保存。
- 更新登录 code 面板、手动添加面板、账号卡片、动作流 / 日志查看、配置热重载一应俱全。

## 工作原理

```
浏览器 ──HTTPS──▶ OpenResty / Nginx ──HTTP──▶ farm-bot:3000 (Go farmd, 多账号)
                                               │  └─ 每账号一个 Worker（独立 TSDK wasm + 网关连接 + 自动循环）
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
  napcat/                  旧版 NapCat 扫码客户端（保留兼容与测试，默认不启用、compose 不再包含）
  server/                  多账号 Manager + Worker 状态机 + HTTP API + 内嵌控制台
  logx/                    日志与每账号日志环
  pb/                      由 proto/ 生成的 Go protobuf 代码
web/                       控制台单页（go:embed 进二进制）
assets/tsdk.wasm           官方 TSDK wasm（版本与 sha256 在 cmd/farmd/main.go 固定校验）
gameConfig/                Plant.json / ItemInfo.json / EventPlants.json / RoleLevel.json / ranch/*.json 等
proto/                     协议定义（更新协议时用于重新生成 internal/pb）
deploy/
  napcat/                  旧版 NapCat 镜像定制（已移除，仅存档）
  init-server.sh           VPS 初始化：生成 .env（随机 ADMIN_TOKEN）
  cacert.pem               镜像内置 TLS 根证书
  remote.py                通过 SSH/SFTP 执行部署脚本（凭据仅来自环境变量，不落盘）
Dockerfile                 Go 多阶段构建 → alpine 运行镜像
docker-compose.yml         farm-bot（仅监听 127.0.0.1:18080）
docs/screenshots/          控制台截图（账号信息已脱敏）
src/ scripts/ package.json 本地 Windows 工具：get-code.py / mem-scan-code.py（登录 code 获取）与 JS 版 capture / observe / run / 旧版 server
```

## 快速开始（Go 服务端）

本地需要 Go 1.26+。

```bash
go test ./...                                      # TSDK / farm / server 等各模块单元测试
go run ./cmd/farmd                                 # 本机启动服务端（默认 :3000，读取当前目录的 data/ assets/ gameConfig/）
go run ./cmd/farmd observe --code <登录code>       # 单账号只读探测（验证网关登录）
go run ./cmd/farmprobe -h                          # 只读诊断工具，探测地块 / 好友 / 活动等接口
```

- 未设置 `ADMIN_TOKEN` 时进程会生成随机 Token 并打印在日志里；生产环境务必在 `.env` 中固定。
- 浏览器打开控制台，输入管理员 Token 后：点右上角菜单 → **「手动添加账号」** 粘贴登录 code（或运行 `python scripts/get-code.py --submit ...` 自动提交）→ 自动新增账号并开始全自动挂机；已有账号可在菜单点 **「更新登录 code」** 刷新 code。
- 服务端不再包含 NapCat 容器，也不需要在服务器上常驻 QQ。

### 登录 code 是怎么来的？如何快速获取

登录 code 不是账号密码，而是 QQ 小程序打开农场时，放在网关 WebSocket 地址里的临时凭证：

```
wss://gate-obt.nqf.qq.com/prod/ws?platform=qq&os=iOS&ver=1.19.0.2_20261228&code=<登录 code>&openID=
```

它有效期约 2 分钟，过期后网关返回 HTTP 400，需要重新生成。仓库支持通过 Windows 本机的 `scripts/get-code.py` 获取登录 code，再自动提交或粘贴到控制台；服务器不再运行 NapCat / 无头 QQ。

#### 方式一：Windows 本机小工具 `scripts/get-code.py`（推荐）

适用于 Windows 电脑上已登录 PC QQ（QQNT）的场景，一条命令完成「扫描内存 → 提取 code → 提交给服务端」：

```powershell
# 自动扫描并提交到 farmd（服务器只有一个账号时可省略 --account）
python scripts/get-code.py --submit https://farm.xiaoshitou.lol --token <ADMIN_TOKEN>

# 只打印 code，不提交（自己粘贴到控制台「手动添加 / 更新登录 code」）
python scripts/get-code.py
```

操作步骤：先运行上面的命令，然后在 QQ 里**完全关闭并重新打开**「QQ经典农场」小程序（不是最小化/切后台），小程序重新打开时会生成新的 code，工具会在最多 `--seconds` 秒（默认 120）内扫到并自动提交。服务器有多个账号时加 `--account acc_xxxxxxxxxxxx` 指定；也可用 `npm run get-code -- --submit ... --token ...`，或 Node 版 `npm run capture`。

原理与说明：

- 小程序的 WebView 打开时会向 `gate-obt.nqf.qq.com/prod/ws` 发起 WebSocket 连接，带 `code=...` 的完整 URL 会留在当前用户自己的 `QQ.exe` 进程内存里。
- `scripts/mem-scan-code.py` 使用 Windows `ReadProcessMemory` **只读**扫描当前用户的 `QQ.exe` 进程（renderer / network service），匹配网关域名和 `/prod/ws?platform=` 后解析 `code` 参数；`scripts/get-code.py` 是带中文引导和一键提交的友好封装。
- 不安装任何第三方 Python 包，不修改 QQ 进程，不需要系统代理或 TLS 抓包，也不能用于获取他人的 code。
- 仅支持 Windows；Linux 服务器上没有本机 QQ 进程，请在 Windows 电脑上获取后提交给服务端，或直接在控制台粘贴 code。
- 保存过的旧 code 会被自动忽略；如果扫描到的 code 已过期，工具会继续扫描直到超时，这时请确认是彻底关闭后重新打开的小程序窗口。

#### 方式二：控制台手动提交

在 Windows 或手机端获取到登录 code 后，打开控制台：
- 新增账号：右上角菜单 →「手动添加账号」→ 粘贴 code（可选备注）→ 服务端先验证再接入。
- 已有账号更新：右上角菜单 →「更新登录 code」→ 粘贴新 code；验证失败会回滚，不影响正在运行的连接。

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
| `FARM_PATROL_INTERVAL_MS` / `FARM_PATROL_JITTER_MS` | `5000` / `3000` | 巡田间隔与随机抖动 |
| `LOG_LEVEL` | `info` | `debug` / `info` / `warn` / `error` |

### HTTP API

所有 `/api/*`（除 `/api/health`）都需要管理员 Token。

| 接口 | 说明 |
|---|---|
| `GET /` | 控制台页面（引导输入管理员 Token） |
| `GET /api/health` | 健康检查（Docker healthcheck 用） |
| `GET /api/status` | 全部账号状态、农田摘要、下一块成熟倒计时、自动化统计、配置表计数、全局日志 |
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
- 连接失败按 `10s → 30s → 90s → 300s` 用当前 code 重连；网关返回 HTTP 400（code 过期）立即停在 `waiting_code`，在控制台提交新登录 code 即可，无需重启服务。
- 新 code 先用临时 TSDK + 临时连接验证通过后才替换现有会话，坏 code 不会打断健康运行中的账号。
- 账号数据保存在 `data/accounts.json`（含 code，权限 600）；每轮观测快照写入 `data/accounts/<id>/state.json`。

## 服务器部署（Docker Compose）

### 1. 启动容器

```bash
cd /opt/qq-farm
bash deploy/init-server.sh          # 生成 .env（随机 ADMIN_TOKEN 并打印）
docker compose up -d --build        # 构建 Go 镜像（仅 farm-bot）
docker compose ps                   # farm-bot: 127.0.0.1:18080->3000
```

要点：

- `farm-bot` 只发布到宿主机 `127.0.0.1:18080`，由 OpenResty / Nginx 对外提供 HTTPS。
- 不再包含 NapCat 服务；从旧版本升级时执行 `docker stop qq-farm-napcat && docker rm qq-farm-napcat` 移除旧容器即可（`/opt/qq-farm/data/napcat` 为旧 NapCat 数据，可按需删除）。
- `gameConfig/` 与 `assets/` 从宿主机只读挂载，更新配置表或 wasm 不必重建镜像。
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
2. 在本机运行 `python scripts/get-code.py`（或加 `--submit` 自动提交），或直接把获取到的 code 粘贴到控制台菜单 →「手动添加账号」。
3. 页面显示 `✅ 登录成功，自动循环已启动` 后，该账号出现在账号列表：持续巡田、自动务农 / 收获 / 铲除 / 补种 / 施肥，并自动执行活动、牧场、餐厅、任务与好友操作；可随时暂停全部自动化、停用或删除。
4. 掉线且 code 过期时，账号状态变为「等待登录」——点顶部「更新登录 code」（或菜单「更新登录 code」）重新提交一次即可。

## 维护与更新（跟进游戏活动和版本）

- **活动作物 / 新作物（最常见）**：把更新后的 `Plant.json`、`ItemInfo.json`、`EventPlants.json` 覆盖到服务器的 `gameConfig/`，在控制台点「重载配置表」（或调用 `POST /api/admin/reload-config`）；服务端也会定时检查文件 mtime 自动重载。活动种子会优先种植，`EventPlants.json` 里等级为真实等级，可绕过基础表中的占位等级限制。
- **客户端版本更新**：登录 / 心跳回包里的 `version_info.version_force / version_recommend` 会自动采用更新、不降级；`ver` 参数、Referer 资源版本随配置更新。当前默认客户端版本见 `internal/gateway/config.go` 的 `DefaultClientVersion`。
- **协议字段变化**：替换 `proto/*.proto` 后用 `protoc` + `protoc-gen-go` 重新生成 `internal/pb/*.pb.go`，再 `docker compose up -d --build`。
- **TSDK wasm 更新**：从官方小程序缓存取新 `tsdk.wasm`，替换 `assets/tsdk.wasm`，在 `.env` 设置 `FARM_TSDK_VERSION`、`FARM_TSDK_SHA256`（必要时调整 `internal/tsdk/tsdk.go` 的导出表映射与主机导入），重启容器。
- **登录 code 过期**：重新运行 `python scripts/get-code.py --submit ...` 或在控制台「更新登录 code」提交新 code（见上），不需要改任何配置。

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

说明：JS 版 `src/server.js` 为早期的单账号 Node 服务端，已由 Go `farmd` 取代；`npm run capture` / `scripts/get-code.py` 依赖 Windows QQ 小程序进程，不适用于 Linux 服务器——服务器上请从 Windows 本机获取 code 后提交到控制台或管理 API。

## 已知限制与风险

- **登录 code 短时效**：实测约 2~3 分钟内可多次连接，过期后网关返回 HTTP 400；长连接期间靠心跳保活，断线重连需 code 仍有效或重新获取并提交新 code。
- **无内置扫码**：服务器不再内置 NapCat / 无头 QQ，登录 code 需在 Windows 本机打开小程序后通过 `scripts/get-code.py` 获取，或手动粘贴；容器重启超过 code 有效期后需要重新获取。
- **资源占用**：每个账号一个 TSDK wasm 实例，约 100~150MB 内存；多账号交错运行，建议低频率、不要多号猛刷。
- **风控**：云服务器机房 IP 的风险高于家用宽带；保持默认节奏，出现频繁限流 / 踢下线时调大 `FARM_PATROL_INTERVAL_MS`。
- **游戏版本迭代**：协议、配置表与活动 id 会随官方更新变化，失效时请对照最新客户端抓包更新 `proto/`、`gameConfig/` 与对应模块。

## 近期更新日志

完整记录见 [CHANGELOG.md](CHANGELOG.md)，近期重点：

- **2027-01-02**：移除 NapCat 运行依赖（compose 仅保留 `farm-bot`，控制台改为手动提交 / 更新登录 code，配合 `scripts/get-code.py` 使用）；修复牧场动物状态全量误判为「待喂养」且仅按 stage=3 触发生产的问题、餐厅自动补员工候选兼容性、雪乡围炉首次分享缺少礼包链接导致 `code=1034005`、无化肥时反复告警的问题。
- **2027-01-01**：更新客户端到 `1.19.0.2_20261228` 与 TSDK `v3.9.0.1798376485`；补齐任务进度上报与场景过滤、每日/牧场分享、分享活动、土地解锁/升级、牧场设施升级、餐厅菜谱研发，以及餐厅自动雇佣/调岗、偷师（派遣/召回/结清学费）、装饰/外卖道具、开业大吉/爆单计划活动奖励和商城页签福利/开业分享。
- **2026-12-21**：新增牧场打理（收产物 / 清洁 / 生产 / 收获 / 放养幼崽 / 补牧草 / 喂罐头）、宠物出游、每日任务与活跃宝箱、好友帮忙 / 偷菜 / 放草放虫、活动领种与琼酿换万金、稀有种子商店、每日免费福利与黑布林点券礼包；控制台新增分组开关、每账号日志与诊断接口；升级到客户端 `1.18.2.24_20261218` 与 TSDK `v3.9.0.1797539261`，修复 TSDK 初始化 token、网关半开连接检测与 NapCat 二维码恢复。
- **2026-12-19 ~ 12-20**：Go 多账号服务端 `farmd` 与 Web 控制台、NapCat 扫码链路、Docker Compose 部署上线；TSDK 运行时、网关串行请求队列、农田分析器与基础自动循环完成实测。

## 数据来源与致谢

- 协议字段、服务名与登录流程参考社区开源项目：`linguo2625469/qq-farm-bot`（MIT）、`sulimu2/qq-farm-bot`（MIT）、`BUGDey/qq-farm-bot`、`Penty-d/qq-farm-bot-ui`，以及本机官方小程序缓存中的 `tsdk.wasm`、`Plant.json`、`ItemInfo.json` 等资源。
- 旧版 NapCat 扫码链路（已移除运行依赖，仅保留兼容代码与存档）参考 `BUGDey/qq-farm-bot` 针对 `napcat-docker v4.18.42` 的实现。

## 免责声明与许可

本项目仅供学习、研究与个人账号辅助使用，请遵守游戏服务条款与所在地法律法规，因使用本项目产生的任何后果由使用者自行承担。

[MIT License](LICENSE)
