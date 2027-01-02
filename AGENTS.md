# AGENTS.md

本文件记录维护 QQ经典农场 Go 版服务端（farmd / qq-farm-bot）时必须注意的坑，尤其是 2026-12 这次排查中踩到的问题。

## 客户端版本与 TSDK 必须成套更新

- 游戏客户端升级后，服务端如果仍用旧 `clientVersion` 登录，**服务端会按旧客户端下发数据**：
  - 典型症状：`特惠商城` 只返回旧的 7 个商品，`黑布林点券礼包`、`黑布林钻石礼包` 等新商品完全不出现，看起来像商城筛选逻辑写错。
  - 实际原因：线上客户端已是 `1.19.0.2_20261228`，而 Go 服务端还在用旧版 `1.18.2.25_20261218` / `1.18.0.6_20261201`，同时旧版 `assets/tsdk.wasm` 也可能不匹配。
- 更新客户端版本时必须同步以下位置，缺一不可：
  1. `internal/gateway/config.go` 的 `DefaultClientVersion`（当前参考值：`1.19.0.2_20261228`）和 `src/config.js` 的 `clientVersion`
  2. `cmd/farmd/main.go` 的 `defaultTSDKVersion` 与 `defaultTSDKSHA256`
  3. `assets/tsdk.wasm`（必须与版本号成对；当前 QQ 版：`v3.9.0.1798376485`，sha256 `354e69c49b7cfba706229a0adfd8aca46c235120d537913980670931c25d43d6`，161051 字节）
  4. `internal/tsdk/tsdk_test.go` 的测试版本号/摘要
- TSDK 版本号字符串与 wasm 二进制必须配对：版本号会写入 wasm 再上报，只改其一会导致 ACE 初始化失败。
- 新版 QQ TSDK wasm 在生成 `getEncryptedInitInfo` 之前要求修补 QQ 宿主特征块（`internal/tsdk/tsdk.go` 的 `normalizeQQHostFeatureStateLocked`，当前偏移 `17288` / `17352`，长度 64，仅允许索引 1 差 1）。升级 wasm 后如果报 `TSDK QQ host feature layout mismatch` 或 ACE 初始化异常，先检查这组偏移是否随新 wasm 变化。
- QQ 宿主设备文本使用官方值 `windows;windows;windows 10.0;0;`，`hostFlag` 返回 QQ 的 `0`；不要随意改回旧值。
- 以后游戏再更新客户端，优先从最新参考实现同步 `DEFAULT_CLIENT_VERSION`、`TSDK_VERSION`、`TSDK_SHA256` 和 `tsdk.wasm`；更新后必须跑 `go test ./internal/tsdk ./...` 并重新构建镜像（wasm 是打进镜像的，不是只替换宿主机文件就生效）。

## Web 控制台（状态优先）注意事项

- 控制台已重构为状态优先布局：`今日战果` → `当前状态 + 需要关注` → `接下来` → `农场 / 牧场 / 餐厅状态示意图` → `活动` → `最近做了什么`。原型在 `docs/prototypes/dashboard-v4.html`，正式页面由 `web/index.html` 提供。
- 控制台**不再展示逐项开关**；所有功能默认开启，只保留账号菜单里的「暂停全部自动化」，对应账号字段 `paused` 与 `PATCH /api/accounts/{id}` 的 `{"paused":true}`。`AccountOptions` 仍保留在 API/持久化中以兼容旧数据。
- `/api/status` 的账号块新增：`ranch`、`restaurant`（由 `internal/farm/scene_status.go` 在场景巡查末尾采集）、`today`（当日基线差值 + 24 小时动作直方图）、`nextEvents`、`health`、`attention`、`events`（结构化动作流）、`farm.details`；活动新增 `scene` 字段（farm / ranch / restaurant）。
- 场景状态示意图只消费结构化状态，不要在前端解析日志文本；未知 scene key 会回退到农场配色。
- 牧场动物状态按官方语义分类：`can_harvest` → 可收获，`can_deliver` → 可生产，`grass_blocked` → 缺少牧草，其余按 `stage`（幼崽期/成长期/生产期/成熟期）展示；`can_feed` 只表示可喂养，绝不能把所有动物标成「待喂养」。场景卡片的动物「剩余时间」取当前阶段对应的 `*_ready_at_ms`，没有可靠的开始时间，因此不画进度条。

## 商城排查注意事项

- 先确认**请求的槽位/场景**是否正确，不要一上来改筛选逻辑：
  - 农场普通商城：slot 1，`global_scene_id=1`
  - SVIP 商城：slot 4
  - **特惠商城：slot 5**（黑布林点券/钻石礼包、金豆豆藏品礼包等都在这里）
  - 牧场每日福利：slot 6，`global_scene_id=2`
  - 农场场景下 slot 6+ 多返回 `1031002 商品不可购买`，属于无效槽位，不要误判为接口故障
- 免费福利日志里出现 `每日福利 限1/1` 表示**今天已经领取过**，不是没匹配到；`看广告礼包` 的 `ad_only=true`，故意不自动领。看到“今日暂无可领取的免费福利”时先看限购计数。
- 黑布林礼包规则：
  - 【黑布林点券礼包】`goods_id=10007`，60 点券（币种 1002）→ 黑布林种子 20017 ×12，每日限购 1
  - 【黑布林钻石礼包】`goods_id=10008`，60 钻石（币种 1004）→ 黑布林种子 ×12，永久限购 6
  - 自动购买只买**点券版**，绝不自动花钻石；每天最多一次；`limit 1/1` 或 `is_available=false` 都不下单
- 如果商城商品和预期不符，优先对照线上 `/api/status` 返回的 `user.clientVersion` 是否已是最新，再用只读诊断接口核对服务端真实返回：
  - `POST /api/accounts/{id}/probe-mall`（可传 `slots`、`scene`）
  - `POST /api/accounts/{id}/probe-commerce`
  - `POST /api/accounts/{id}/probe-activity`
  - 这些接口只读、需要管理员 Token；排查时注意别高频刷接口。

## QQ餐厅（场景 3）注意事项

- 餐厅协议在 `proto/restaurantpb.proto`，Go 代码生成到独立包 `internal/rpb`（不要生成进 `internal/pb`，`SocialItem` 等消息名会和 `plantpb` 冲突）。重新生成需要 protoc（项目未内置，需下载 protoc 29.x 并配合 `protoc-gen-go`；`-I proto --go_opt=Mrestaurantpb.proto=qqfarm/internal/rpb;rpb --go_opt=Mcorepb.proto=qqfarm/internal/pb;pb --go_opt=Mshoppb.proto=qqfarm/internal/pb;pb`）。
- 餐厅是独立场景 `global_scene_id=3`，所有餐厅 RPC 必须在切到场景 3 后发送，结束后必须切回场景 1（与牧场一致共享 `sceneNeedsFarm` 兜底）。
- 菜品成本/名称来自 `gameConfig/RestaurantDishes.json`（由 fork 的 `restaurant/catalog.ts` 提取）；修改或更新菜品表后补货/上架计划会随 mtime 自动重载。`restaurantCoinReserve=10000` 为保留的美食金币（币种 1034）。
- 餐厅开关为 `doRestaurantClean/Orders/Restock/Place/Research/Staff/Hire/Study/Decor/Activity/Tasks/Gifts/Sell`（optionsVersion 14 起含 `doRestaurantHire/Study/Decor/Activity`，默认开启）。菜谱研发仅允许消耗美食金币并保留 `restaurantCoinReserve=10000`，`RestaurantDishes.json` 已补充每道主菜的 `ingredients` 食材池供试配。
- 餐厅进阶注意事项：
  - 雇佣/研发/偷师/补货共享 `restaurantCoinReserve=10000` 美食金币保留线；自动雇佣候选与官方 `mapCandidate` 一致：`target.source=1` 或缺少 source 且无店铺简况按 NPC（`cfg_id`）处理，`target.source=2` 或缺少 source 但带店铺简况按好友（`target.gid`）处理，排除自己、已雇佣与带 `employer_shop` 的候选；岗位配比按布局家具 `18020001*` 灶台数计算，优先补厨师/安保/服务员空岗。长时间无候选时日志会输出一次候选摘要便于排查。
  - 偷师派遣必须先用 `visitpb.VisitService.EnterScene(global_scene_id=3, reason=2, host_type)` 进入好友餐厅，结束后必须 `LeaveScene`；只有已完成状态（state=2）才召回/结算，`RecallStudy` 返回 `1054111 有待缴学费` 时重读 `GetStudyDispatches` 的 `tuition`。**只允许自动支付美食金币（1034）且不超过可用预算，钻石/其他货币学费一律跳过**。
  - 装饰/外卖道具走 `itempb.ItemService.Use`，请求需带背包 `corepb.Item.uid`，`target.host_gid` 为自己、`use_config_id`：6021/6022/6023 → 602106/602206/602306，80041/80042/80043 → 27/28/29。
  - 餐厅活动在 `ActivityService.List(game_scene_id=3)` 中查找 `ActivityNode` 的 field124(`task`) 开业大吉与 field122(`growth_fund`) 爆单计划；`OperateRequest` 扩展字段 182/183/200，回包字段 176/182/183。`activitypb` 中活动任务消息命名为 `ActivityTaskInfo`（避免与 `taskpb` 的 `TaskInfo` 同包冲突）。
  - 餐厅商城先 `MallService.GetMallProfiles(scene=3)` 获取页签再查对应 slot（8/9），`manual_open=true`；开业分享仅 `share_only && share_status==2` 可领。
- 任务场景过滤必须分开：农场 types 0-3、牧场/家园 4/5/6、餐厅 7/8/9（或 0）。`TaskService.ClientReportProgress` 用于 `cond_type=15/25` 的客户端上报类成长任务。
- 分享自动化：每日分享礼包 `ReportShare(1/42)` + `ClaimShareReward(true)`；牧场分享 `share_id=102 / doc_id=2101`；分享活动（ShareReward，如雪乡围炉-有福同享）Operate cmd 为 70(分享)/71(档位)/74(每日)，新版礼包分享需要从活动节点 unknown field 2 的 `item_links` 读取并携带 `item_uid/item_id`。
- 牧场升级使用 `gameConfig/ranch/MCFacilityConfig.json` + `BigFarmLevel.json`：只允许金券（1007）升级，条件由 `LEVEL:n` / `RANCH_LEVEL:n` 判定；`ActivateFacility` 只处理待激活的棚（6002001，牧场≥21级）和培育所（8001001）。

## 活动「琼酿换万金」注意事项

- 活动组 `2026121700`；日种子节点 `2026121701`（领取 cmd=4，`field103.grant_id=5`，奖励 20017 种子 ×24；查询 cmd=7 在日种子节点不可用，会返回 `1034004 活动参数错误`）。
- 酿造节点 `2026121702`：查询 cmd=7、开始 cmd=14（`field112.ingredients{uid,count}`）、继续 cmd=15、出售 cmd=16（`settlement_mode=2` 分享 1.5 倍）。
- 活动列表会返回大量历史窗口，必须选当前时间窗内且标题/payload 命中的组，不要拿第一条 window 就执行。

## 登录 code、重登与部署注意事项

- 登录 code 有效期约 2 分钟（同一 code 在有效期内可重复建立会话，过期后任何重连都会 HTTP 400）；bot 重启/重建后旧 code 通常已过期，账号会进入 `waiting_code`，需要用户**彻底关闭并重新打开 QQ经典农场小程序**（不是最小化/切后台）才会生成新 code。
- 已建立的会话意外断开（网络抖动、心跳超时、被踢下线）后，**不要用旧 code 走重连阶梯**：会话通常已运行很久，旧 code 早已过期，重试只会连续报 HTTP 400 并刷屏。当前实现是 `handleClientClose` 直接进入 `waiting_code` 并提示重新获取登录 code；重连阶梯只用于首次连接/启动阶段的临时网络失败。
- 网页控制台只应展示有意义的操作与告警：`logx.Entry.Level == "debug"` 的协议明细和空巡田摘要不得进入账号日志环（`Worker.newLogger` 的 sink）和全局日志环（`Manager.Start` 的 listener）。新增日志时，无操作的周期摘要用 `Debugf`，只有实际执行了操作或需要用户处理的情况才用 `Infof`/`Warnf`。
- 只关聊天窗口或把小程序切后台，内存里还是旧 code，`scripts/mem-scan-code.py` 会一直扫不到“新候选”。
- 扫描 code 时要把历史 `data/session-candidates.json` 和最近用过的 code 加入 `--exclude`，否则容易把旧 code 当新 code 提交，触发 HTTP 400。
- **NapCat 已从 `docker-compose.yml` 与线上移除**：不再运行 `qq-farm-napcat` 容器、不再常驻 QQ / 自动续 code，控制台也不再提供扫码按钮；`internal/napcat` 与 `/api/napcat/*` 仅作为旧版兼容代码保留，默认 capability 未配置，不要重新引入为部署依赖。
- 获取 code 的唯一线上流程：Windows 本机 `python scripts/get-code.py [--submit URL --token TOKEN]`（读取当前用户 `QQ.exe` 进程内存里的网关 WebSocket URL `...&code=...`，只读，无第三方依赖；`scripts/mem-scan-code.py` 是底层扫描器，Node `npm run capture` 复用它；macOS/Linux 不支持内存扫描），或手动把 code 粘贴到控制台「手动添加账号」/「更新登录 code」/ `POST /api/accounts/{id}/code`。修改扫描逻辑或启用参数时，注意保持 `mem-scan-code.py` 的 `FOUND_CODE=` 输出与 `--exclude/--candidates/--seconds/--interval` 参数兼容，Node `capture` 依赖这些约定。
- 同一个 code 不要并发使用（会互踢或 HTTP 400/握手失败）；提交后等 10~15 秒再查状态。
- 重启容器如果发生在原 code 仍有效的 2 分钟窗口内，可能直接恢复；超过时间窗则必须重新获取 code。
- SSH 密码认证可能失效/变更；线上管理 API 走公网 HTTPS 时可直接用管理员 Token 更新 code：
  - `POST https://farm.xiaoshitou.lol/api/accounts/<account_id>/code`，Header `X-Admin-Token`，Body `{"code":"..."}`
  - `GET https://farm.xiaoshitou.lol/api/status` 查询状态
- 部署时只重建 `farm-bot`，不要重启或重建无关容器；线上已无 NapCat，如果仍看到旧容器 `qq-farm-napcat` 应停止并移除（`docker stop qq-farm-napcat && docker rm qq-farm-napcat`）：
  - `cd /opt/qq-farm && docker compose build farm-bot && docker compose up -d --no-deps farm-bot`
- 长 SSH 命令可能因远端输出阻塞在 paramiko 读超时；构建/重启后单独查一次容器状态和日志，确认真的起来了，不要只看命令返回。
- 更新 `assets/tsdk.wasm`、`gameConfig/*.json` 或 Go 代码后都要重新 build 镜像；部署后检查日志里的 `ACE 初始化成功` 版本号是否为新版。
