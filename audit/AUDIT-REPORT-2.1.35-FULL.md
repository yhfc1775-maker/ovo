# ovo 全量审计报告 — 2.1.35 候选版（main @ 225009e）

- **审计目标**：`yhfc1775-maker/ovo` main @ `225009e`（#14 squash 合并，2026-11-29T07:12:47Z，父提交 `745cde4d` = 2.1.34）
- **审计轮**：Muse 独立审计（非 Codex），5 lane 并行（A 后端 / B 前端-UX / C 生命周期-真机 / D 文档-Pages / E CI-发版）
- **方法**：只读审计。工作树 `~/workspace/audit-2.1.34-full/ovo-225009e` 全程只准 `muse.read` + 只读 grep，禁 git/go/构建/脚本执行；测试证据以 CI 为准；真机只做只读检查，禁部署。无法验证的一律记“未验”。
- **结论**：**P0 0 / P1 1 / P2 11 / P3 22，共 34 条**（已去重：D-01+E-01+E-02 合并为 1 条 P1）
- **Verdict：NO-GO** — 1 个 P1 未清，2.1.35 暂不能切；须修完 + 回头再审到零 P0/P1、P2 修完或明确接受，才切版。
- **本文件来源**：总账 `AUDIT-LEDGER-2.1.35.md` 的合并版，内容取自 5 个 lane 报告（见文末来源）；原先散在 `audit/FINAL-AUDIT-20261129.md`、`PHASE1/2/3-20261129.md`、`CLOSURE-20261129.md`、`TASKS-20261129.md`、`F01-FOLLOWUP-20261129.md`、`MUX-CLOSURE-20261128.md` 的内容已并入本文件（AUD-29 的修复）。

## 发现索引

| 编号 | 严重度 | Lane | 标题 |
|---|---|---|---|
| AUD-01 | P1 | D+E | Pages 部署被环境分支策略拒绝，公开文档站仍在 serve Reality-first 教程 |
| AUD-02 | P2 | A | control_plane.go:710 自占端口重绑的仓储错误裸返回，原始 GORM 文本进转发回执 |
| AUD-03 | P2 | A | upgrade_verify.go:140 verificationWarning 用 %v 嵌原始仓储错误 |
| AUD-04 | P2 | B | relay.tsx:261、subscription.tsx:1481 空态文案“落地”改“节点” |
| AUD-05 | P2 | B | share.tsx:326 Surge hint“不含 VLESS / Reality”与后端已渲染 VLESS 矛盾 |
| AUD-06 | P2 | C | F12 反向缺陷：legacy auto_vacuum=NONE 库无路回收空间 |
| AUD-07 | P2 | C | Lightsail 库距 128 MiB 全量 VACUUM 阈值仅 0.86 MiB，触发的将是无预算旧版 VACUUM |
| AUD-08 | P2 | C | Leg 6 索引迁移预检失败时静默 return nil，无面向管理员提示 |
| AUD-09 | P2 | D | forward.md:101 锚点断链（缺顿号） |
| AUD-10 | P2 | D | check-doc-anchors.mjs 的 slugify 与 VitePress 不一致，对 、/→ 类断链失明 |
| AUD-11 | P2 | D | getting-started.md:23、nodes.md:15 与内嵌手册 8 处以上“节点页”改“服务器页” |
| AUD-12 | P2 | D | flmx-manual PR #2 仍 OPEN，对外手册与面板版本脱节 |
| AUD-13 | P3 | A | getMyInbounds 全表读 + 查库失败静默空列表 |
| AUD-14 | P3 | A | inboundList 只对入站分页，内核与中转仍全表加载 |
| AUD-15 | P3 | A | proxy_parse.go:561-564 注释过时（Vision+WS 网络维“由前端设防”） |
| AUD-16 | P3 | A | 证据残留：manual-reviews.json 62/318 条 basis 不足 60 字符；prior31 body_sha256 不可复现 |
| AUD-17 | P3 | B | inbound-form-modal.tsx:299 validate() 从不校验 Mieru MTU |
| AUD-18 | P3 | B | external.tsx 导入预览白名单不含 multiplexing/handshake-mode/mtu |
| AUD-19 | P3 | B | F10 同族残留：隧道/转发/内核/订阅列表仍是全量接口无分页 |
| AUD-20 | P3 | B | index.tsx:213/234/119 登录页三处错误文案拼接原始错误对象 |
| AUD-21 | P3 | B | 前端原样吐后端 msg，无兜底净化/映射层 |
| AUD-22 | P3 | B | 前端测试缺失：collectListPages / validate() / appearance.ts 无测试 |
| AUD-23 | P3 | B | config.tsx:181-182 “规则页面精简模式”改“转发页面精简模式” |
| AUD-24 | P3 | C | install.sh:3215-3223 F03 跳过分支：遗留目录保留、旧 unit 未禁用 |
| AUD-25 | P3 | C | 全量 VACUUM 仍占满唯一连接最长约 30s、取消只是协作式 |
| AUD-26 | P3 | C | 增量回收排水上限约 1 MiB/小时；NONE 库根本不走增量 |
| AUD-27 | P3 | C | Lightsail agent 实为 gost 2.1.15-p2pacing，live 探针退化为 TCP+UDP 并集 |
| AUD-28 | P3 | C | 卸载两处已知残留：MSS 钳制规则删除失败不计入完成判决；卸载不删面板侧节点记录 |
| AUD-29 | P3 | D | audit/AUDIT-REPORT-2.1.35-FULL.md 缺失（本文件即修复） |
| AUD-30 | P3 | D | audit/INVENTORY-2.1.35.md:5 把 821/7418 写成“当前实际” |
| AUD-31 | P3 | D | doc/guide/install.md:411 配置表仍称“规则页面” |
| AUD-32 | P3 | D | audit/evidence/check-doc-anchors-final.txt 与 check-doc-consistency-final.txt 为 0 字节空文件 |
| AUD-33 | P3 | E | F07 真实发版重建从未执行（线上 2.1.34 body 是旧式手写文案） |
| AUD-34 | P3 | E | Dependabot 积压 12 项（无安全标签，含 10 项 major bump） |

## Lane 摘要

### A — 后端（go-backend / go-gost）
- 结论：P0 0 / P1 0 / **P2 2（均为新发现，F01 同族残留）** / P3 4。
- 新发现 A-01/A-02 均为 F01 原始错误外泄族的残留：裸返回扫荡 46 个启发式候选点逐一核对，仅此两处到达回执；其余 45 处或已标记、或收口为通用文案、或仅记日志/吞错。
- 已确认修复：F09/F10（节点/入站分页）、F11（per-node top-1）、F12（ctx+30s+窗口门）、F13（8 列补齐）、F14（查库失败早返）、F15（饱和加减全量覆盖）、F16（Mieru 枚举/MTU 拒收+小写归一）、P2-2/P2-3（ListNodesByIDs 批量）、P2-4（19 条回链处置 330→349）、P2-5（不同 basis 112→165）、P2-6（12 条 prior 再验证，GitHub API 独立核对 forwardDiagnose 行号迁移 +13）。
- 原始错误族抽查 26 条（覆盖 13 类 verdict）0 错；3 个回链家族调用方集合精确复现；N+1 / int64 / 裸返回三族扫荡闭合。
- `subscription.go:1633` 独立重证非泄漏；VLESS Vision+WS+TLS → Surge 三重封死，无问题；go-gost 无新发现。

### B — 前端 / 用户体验走查
- 结论：P0 0 / P1 0 / **P2 2** / P3 7。F10 分页、V01 提示、导航改名、端口复用前端、主题默认项均经代码核实无问题；2 个 P2 均为面向用户的错误指引文案。
- F10 分页真实存在（size=200、code!==0 直接返回错误、重复 ID 报错、短页才收尾、不返回部分成功）；`getNodeList`/`getInboundList` 均走 `collectListPages`，全仓仅这两处 POST `/node/list`、`/inbound/list`，无旁路。
- 端口复用前端正确（UDP-only 入站不进“已自动接入”列表，前端无端口占用预检，不误拦/误放，由后端 Leg 6 协议感知检查裁决）。
- 登录流程除 B-06 三处拼接外无按钮无反馈问题；主题/导航切换、转发/隧道/订阅流程均已核实。
- 未验：全部视觉/交互实测、导入/分享/订阅端到端、端口复用真实流程、Mieru MTU“仅 UDP 生效”说法（mita 侧 TCP 下是否忽略该值不在仓库内）、分页并发写行为、B-06 实际显示效果——均需跑起 225009e 新版面板。

### C — 安装/升级/卸载生命周期（真机）
- 结论：P0 0 / P1 0 / **P2 3** / P3 5。F03 与 Leg 6 在 225009e 代码层面完整；最重的实证在 F12：原 F12 已修，但修复引入维护窗口门 + 仅新建库迁移，使现网 legacy 库事实上永远无法回收空间，且 2.1.34 现网的 Lightsail 距触发一次无预算全量 VACUUM 仅差 0.86 MiB。
- 真机现状（2026-11-29 约 08:48-08:52 CST，只读）：094 面板 2.1.34、节点 1、入站 0，库 auto_vacuum=2、freelist 0，agent gost 2.1.23；Lightsail 面板 2.1.34、节点 15、入站 2（均 kernel_id=0、node_id=0 孤儿行），库 auto_vacuum=0、freelist 32547 页 ≈ 127.14 MiB，agent gost 2.1.15-p2pacing（与简报不符）。
- F03 双代共存迁移完整（19 个测试场景）；Leg 6 三层完整（DB 谓词协议感知、节点锁内复检、5 列唯一索引）；升级流程代码层完备；REPO 钉死 `yhfc1775-maker/ovo`；升级备份一致性（先 pause 后端再整目录 cp，含 -wal/-shm）。
- 未验：任何真实部署/安装/升级/回滚/卸载（硬约束禁改机器状态）；Leg 6 索引迁移首次真机执行在 2.1.35 升级时；VACUUM 30s 预算与协作式取消未实测；面板内自升级 API 不在本次范围；094 当日约 08:40 容器与 agent 重启的原因未查。

### D — 文档 / 手册 / 演示站 / Pages
- 结论：P1 1（D-01，与 E-01/E-02 同一缺陷，合并为 AUD-01）/ P2 4 / P3 4。
- 判定基准（以代码为准）：菜单现为 转发（`/forward`）/ 服务器（`/node`）/ 节点（`/inbound`）/ 中转；`/node` 渲染 `node-hub.tsx`，标签为 节点/内核，新建节点按钮亦在此页；`/inbound`（节点页）标签为 入站/订阅/订阅源。
- 树内 F-21 修复已就位（指南 + 内嵌手册均 IEPL 优先），但 Pages API 仍是 `build_type: legacy`、源 `gh-pages`，最新构建 2026-11-28T06:50:58Z（F-21 合入前）；deploy-docs.yml 在审计目标提交上的运行 46236948643 结论 failure，deploy job 仅存活 2 秒，无 runner、无步骤、无日志。
- 全仓扫锚：`*.md` 内共 31 条带 `#` 的站内链接，30 条有效，仅 forward.md:101 一条断链（AUD-09）；锚点门禁的 slugify 与 VitePress 不一致致假阴性（AUD-10）。
- 未验：live 站内容在修复部署链后的实际变化（须重跑 Deploy Docs 后实抓核对）；flmx-manual 外部仓库的合入后状态（AUD-12）。

### E — CI / 发版链路
- 结论：P0 0 / **P1 1（E-01，Deploy Docs 被环境分支策略拒绝）** / P2 1（E-02，Pages 部署链从未跑通过）/ P3 2。
- main @ 225009e 的 CI：check-runs 共 13 项：12 绿 1 红，无跳过。11 项 ci-build 作业全部 success（push run 46236948709，Go Full Tests 07:12:52–07:28:33Z 绿）；Dependabot 检查 success；Deploy Docs 的 deploy 作业 failure（run 46236948643，job 141264972397，2 秒即死、0 个步骤、无日志）。
- 注意：“#14 合并时的 22/22 全绿”口径有误：22/22 是 PR #14 head `d11c405` 的两轮 ci-build（PR run + push run，各 11 项），不是合并提交本身的 check-runs；合并提交上 ci-build 是 11/11 绿，但算上 Deploy Docs 则是 12/13。
- F07 代码闭合（notes 一次生成 + `--notes-file` 共用，14 资产全部 `--clobber`）；F08 代码闭合（官方链 configure-pages@v5 → upload-pages-artifact@v3 → deploy-pages@v4，全 workflows 内 peaceiris 0 命中）；K11 门禁一致（111/103，CI 机械对账绿）；Golden 命令集完整（KernelMuxApply 已入，route case 39 名 = golden 集 39 名）；GHCR 三包就绪；Release 2.1.34 恰好 14 资产。
- `SingboxForkRepo` 仍指旧仓（按决定待 2.1.35 后迁移，只记录、不作缺陷）；版本机制 tag 驱动，无散落字面量；发版路径有双重门（check-version + verify）。


- **审计目标**：`yhfc1775-maker/ovo` main @ `225009e`（#14 squash 合并，2026-11-29T07:12:47Z，父提交 `745cde4d` = 2.1.34）
- **审计轮**：Muse 独立审计（非 Codex），5 lane 并行（A 后端 / B 前端-UX / C 生命周期-真机 / D 文档-Pages / E CI-发版）
- **方法**：只读审计。工作树 `~/workspace/audit-2.1.34-full/ovo-225009e` 触发过运行时执行风险检查，全程只准 `muse.read` + 只读 grep，禁 git/go/构建/脚本执行；测试证据以 CI 为准；真机只做只读检查，禁部署。无法验证的一律记“未验”。
- **结论**：**P0 0 / P1 1 / P2 11 / P3 22，共 34 条**（已去重：D-01+E-01+E-02 合并为 1 条 P1）
- ** verdict：NO-GO** — 1 个 P1 未清，2.1.35 暂不能切；按 plan §5，须修完 + 回头再审到零 P0/P1、P2 修完或明确接受，才切版。

## P1 × 1

### AUD-01（D-01 + E-01 + E-02）— Pages 部署被环境分支策略拒绝，公开文档站仍在 serve Reality-first 教程
- **位置**：`.github/workflows/deploy-docs.yml:51-52`（`environment: github-pages`）；仓库 `github-pages` 环境分支策略；live 站 `guide/getting-started.html`
- **证据**：check-run `141264972397` 的 annotation 明文 `Branch "main" is not allowed to deploy to github-pages due to environment protection rules`；`github-pages` 环境 `custom_branch_policies=true`，唯一允许分支 `gh-pages`；deploy job 2 秒死、0 步骤、无日志；该工作流 4 次运行 0 成功；Pages 仍 `build_type: legacy`、源 `gh-pages`，最近构建 2026-11-28T06:50:58Z commit `3a21a785`；实抓 live 站 getting-started 仍是“用一台落地机搭一个 VLESS Reality 节点”“点模板 VLESS + Reality + Vision”，全文 0 处 IEPL。
- **机制**：F05/F-21 的代码修复已在树内，但部署链从未跑通过，旧 legacy 站一直在 serve；每次 push 到 main 触及 `doc/**` 等都会重现一次红。此红不阻塞 `docker-build.yml` 的 `verify` 门（2.1.35 构建本身能跑），但发版后文档/演示不更新。
- **修复**：仓库设置 → Pages 源切 GitHub Actions + `github-pages` 环境放行 `main`；在 main 上重跑一次 Deploy Docs 并绿。

## P2 × 11

### AUD-02（A-01）— `control_plane.go:710-712` 自占端口重绑的仓储错误裸返回，原始 GORM 文本进转发回执
- **证据**：`rebindForwardServiceOnSelfOccupiedPort` 对 `FindOtherForwardOnNodePort` 的错误 `return err` 未包 `markRepoError`；经 `syncForwardServicesWithWarnings` 的 `%w` 包装后，在 `forwardCreate`/`forwardUpdate`/`userUpdate` 三处回执绕过守卫直进 `ErrDefault(err.Error())`。与已修 P2-1（`GetNodePortMux` 掉表）完全相同的故障注入形状，只是换了一张表（`forward_port`）。46 个裸返回候选逐一核对，仅此一处到达回执。
- **修复**：该处包 `markRepoError`，`forward_port`/`forward` 掉表加入 `TestAudit2135KernelStorageErrorsStayOutOfReceipts` 的故障注入清单。
- **补记（NEW-3，2.1.35 re-audit）**：`forward` 掉表未进 `TestAudit2135KernelStorageErrorsStayOutOfReceipts` 清单——该测试驱动 c10CallControl，从不查 forward/forward_port 表，硬加会空转。覆盖改在新测试 `TestAudit2135ForwardCreateStorageErrorStaysOutOfReceipt`（`go-backend/internal/http/handler/audit_2135_errors_test.go`），`forward` 与 `forward_port` 掉表均走真实 forwardCreate 回执断言；rebind 路径只查 forward_port，`forward` 掉表在其上无已确认泄漏。

### AUD-03（A-02）— `upgrade_verify.go:140-144` 的 `verificationRecordWarning` 用 `%v` 原样嵌原始仓储错误，进升级成功回执的 `verificationWarning` 字段
- **证据**：fallback 分支 `fmt.Sprintf("升级已下发，但落地核验记录未建立（%v）…", err)` 直接拼接 `err` 原文，`err` 来自 `finishNodeUpgradeDispatch`/`recordNodeUpgradeVerificationDispatch` 的裸返回仓储错误；三处收口均已确认（单节点升级、未知下发、批量升级）。`verificationWarning` 在 349 条普查中出现 0 次——普查只覆盖 Msg 面，不覆盖 Data 字段警告，与 #21 的 N03/N06 同一盲区。
- **修复**：fallback 分支改固定文案（原错只记日志），或在源头包 `markRepoError` 并在三处收口先过 `isRepoError` 守卫；普查补 Data 面警告字段。

### AUD-04（B-01）— `relay.tsx:261`、`subscription.tsx:1481` 空态文案仍写“先在‘落地’里搭建或导入节点”，菜单“落地”已改名“节点”
- **证据**：两处空态文案均为“还没有落地。先在‘落地’里搭建或导入节点……”；导航改名后菜单已无“落地”，`layouts/admin.tsx:121-122` 与 `layouts/h5.tsx:85-86` 均为 `/inbound` → “节点”。F17 只改了菜单 label 与文档，未扫前端空态文案中的引号菜单名。

### AUD-05（B-02）— `share.tsx:326` 分享弹窗称 Surge 订阅“不含 VLESS / Reality”，与后端已渲染 VLESS 矛盾
- **证据**：`SUB_FORMATS` 中 `{ key: "surge", label: "Surge", hint: "不含 VLESS / Reality" }`；后端 `share.go:583-584` 注释即 SurgeLine 渲染 VLESS（含 Reality），`FormatSurge`（`:837-852`）订阅经 `SurgeLine` 出行。该 hint 是 VLESS 移植前的旧文案，全仓仅此一处“不含” Surge 文案。

### AUD-06（C-01）— F12 反向缺陷：legacy auto_vacuum=NONE 库在 225009e 上无路回收空间
- **证据**：`reclaimSQLiteSpaceContext` 按 `AutoVacuum` 分流：`case 2` 只走增量，`case 0` 才调 `VacuumSQLite`，而 `sqliteFullVacuumBudget` 首行即要求 `stats.AutoVacuum == 0` **且** `OVO_SQLITE_MAINTENANCE_WINDOW` 非空且当前时间落在窗口内；启动时 `ensureSQLiteIncrementalVacuum` 只在 `freshDB` 时调用，存量库永不自动迁为 INCREMENTAL。两台真机后端 env 均未设该窗口。legacy 库迁为 INCREMENTAL 的唯一产品内路径就是被门控的全量 VACUUM 本身；不配窗口则该路径恒关，freelist 只增不减。
- **修复（二选一）**：启动时对存量 NONE 库也跑一次 `ensureSQLiteIncrementalVacuum`，或给 `OVO_SQLITE_MAINTENANCE_WINDOW` 一个缺省窗口并在面板/文档中点名。

### AUD-07（C-02）— 现网 Lightsail（2.1.34）距 128 MiB 全量 VACUUM 阈值仅 0.86 MiB，触发的将是无预算旧版 VACUUM
- **证据**：Lightsail 只读实测 `auto_vacuum=0, page_count=38627, freelist_count=32547, page_size=4096`，可回收 `32547×4096 ≈ 127.14 MiB`，距阈值 `128 MiB` 仅差 905,216 B（约 221 页）；库文件 158,216,192 B，磁盘余 17G。2.1.34 版 `reclaimSQLiteSpace` 在阈值下静默 return（21 小时日志 0 条 reclaim 行即因此），阈值上直接调无参 `VacuumSQLite()`（无 ctx、无超时），且无维护窗口门。下一次 prune 周期再攒出 221 页 freelist 即触发一次占用唯一连接、无时间预算的全量重写。225009e 的 30s 预算 + 窗口门只随 2.1.35 上线才生效。
- **建议**：2.1.35 发版说明里点名 Lightsail 库的状态与窗口 env 的配置方法。

### AUD-08（C-03）— Leg 6 索引迁移（v4 四列 → mux 五列）在真机上零运行记录；预检失败时静默延期
- **证据**：两台真机实测 `idx_node_inbound_node_port` 仍是 2 列旧版 `UNIQUE (node_id, port) WHERE kernel_id > 0`；`schema_migration` 台账均无 `r5b4_v4_inbound_protocol_unique` 与 `port_mux_v2_protocol_unique` 行。时间线：2.1.34（`745cde4d`）早于 225009e，两台 2.1.34 面板理应没有这两个迁移，首次真机执行在 2.1.35 升级时。两个迁移的重复组预检失败时只记一条 `PRECHECK FAILED` 日志后 `return nil`（不报错、不写版本行），面板照常启动、旧索引继续生效；失败方向是 fail-closed（合法 TCP+UDP 同端口入站继续被拒，用户可见保存失败），但“升级后 Leg 6 索引没换上”除了一条启动日志外无任何面向管理员的提示，且下次重启才会重试。
- **只读预验证**：Lightsail 现有 2 行入站 `kernel_id` 均为 0，不在预检范围，4 列/5 列重复组计数均为 0——2.1.35 升级时两台机的迁移预检都会通过；094 为 0 入站，同样通过。

### AUD-09（D-02 / V03）— `doc/guide/forward.md:101` 的站内锚点确实断链
- **证据**：链接写 `./relay.md#链协议与-udp-承载-kcp-说明`，而实抓 live 站 `guide/relay.html` 的标题 id 是 `链协议与-udp-承载、kcp-说明`（含顿号 、），点链接只能落到页顶。目标标题 `doc/guide/relay.md:74`。VitePress slugify 会把全角标点折 `-`、字母小写，但保留顿号 `、`与箭头 `→`。全仓扫锚：`*.md` 内共 31 条带 `#` 的站内链接，30 条有效，仅此 1 条断链。

### AUD-10（D-03）— 锚点门禁 `scripts/check-doc-anchors.mjs:19-24` 的 slugify 与 VitePress 构建不一致，对 、/→ 类断链失明
- **证据**：该 checker 的正则 `/[^\p{L}\p{N}_-]+/gu` 会把 `、` 和 `→` 都折成 `-`，恰好与写错的链接同错，于是 AUD-09 的断链在门禁里显示“命中”，`audit/evidence/check-doc-anchors.txt` 称“共 62 条，失效 0 条”是假阴性。
- **修复**：checker 的 slugify 改为与 VitePress 一致（NFKD 归一 + 仅 ASCII 标点/空白折 `-`，保留 `、`/`→`），或以构建产物（`doc/.vitepress/dist/**/*.html` 的 `id=`）为真值对账。

### AUD-11（D-04 / F17 残留）— 指南与内嵌手册仍用旧“节点页”指代现在的“服务器页”
- **证据**：`getting-started.md:23` 与 `nodes.md:15` 写“节点页 → 内核标签”，但内核标签在服务器页（`/node`，`node-hub.tsx:82-83`）；内嵌手册同错 8 处以上（`:334`、`:381`、`:440`、`:448/:455`、`:466`、`:468`、`:301`、`:604`）。导航改名后“节点”已是 `/inbound` 的专属菜单名（标签 入站/订阅/订阅源，无内核标签、无新建节点按钮）；新建节点按钮、新建分组工具栏、节点/内核两个标签全在 `/node`（菜单名 服务器）。按手册字面操作的用户会去节点页找新建节点/内核标签，找不到。注：同文件 `:482`、`:494-495` 与 `getting-started.md:31`、`relay.md:3`、`import.md:47` 的“节点页”用法是对的（所指内容确在节点页）。

### AUD-12（D-05 / F06 外部腿）— flmx-manual 仓库仍是旧版，PR #2 仍 OPEN
- **证据**：live 站 `https://iiiiiiiii7125-art.github.io/flmx-manual/` 实抓仍是 2.1.30（14 处）/ FLMX（11 处），安装命令仍是 `example.com/flmx/panel_install.sh`，无 SHA-256。PR #2（`fix/20261128-f21` → `main`，+18/−18，标题“docs: make IEPL VLESS enc the default tutorial path (F-21)”）自 2026-11-28T09:27:30Z 更新后一直 OPEN 未合，MERGEABLE。2.1.35 发布前须合 PR #2，否则对外手册与面板版本持续脱节。

## P3 × 22

### AUD-13（A-03）— `user_inbound.go:284-285` 的 `getMyInbounds` 仍全表读入站，查库失败时静默返回空列表
- **证据**：`ListNodeInbounds()` 后 `if err == nil` 才填充，`err != nil` 时直接落到 `response.OK({inbounds: nil})`——用户面请求在 DB 故障时看到“无可用入站”而非错误；同函数 `:345` 的 `ListNodeInboundRelays()` 同型。P2-2 的批量加载已修（`:311` 用 `ListNodesByIDs`），但 F10 的全表读未覆盖本端点。

### AUD-14（A-04）— `kernel.go:1068, :1073` 的 `inboundList` 只对入站分页，内核与中转仍全表加载
- **证据**：`inboundList` 已改 `ListNodeInbounds(req.Current, req.Size)` + `ListInboundNodes` 批量，但同请求内 `ListNodeKernels(0)` 与 `ListInboundRelays(0)` 仍是无界全表读，每页请求都付一次。F10 修复的残留半边。

### AUD-15（A-05）— `proxy_parse.go:561-564` 注释称 Vision+WS 网络维“由前端设防”，与同函数 `:665` 的后端 K-01 检查矛盾（代码正确，注释过时）
- **证据**：vless 分支注释写“只查 TLS/ENC 耦合，不查 network（Vision+WS 的网络维由前端设防）”，但 `validateProxyCredentials` 末尾 `:665` 的 `transportSecurityViolation` 检查在同一函数内对 Vision+WS/gRPC/XHTTP 与 Reality+WS 做后端拒收（`TestBatch2K01TransportSecurityCoupling` 已 pin）。

### AUD-16（A-06）— 证据残留：`manual-reviews.json` 62/318 条 basis 仍不足 60 字符；`prior31-body-reconciliation.json` 原始 `body_sha256` 仍不可复现
- **证据**：P2-5 已修（不同 basis 112→**165**，最大共用组 54→**16**），但 62 条 basis 仍短于 60 字符；P3-8 已部分缓解——文件现明文记录“15+ 种规范化均无法复现原始 hash，原始值仅作历史声明保留；等价性以 variant-A 重算列为准”，但原始值本身仍不可由独立检查者重算。不影响任何 verdict。

### AUD-17（B-03）— `inbound-form-modal.tsx:299` 的 `validate()` 从不校验 Mieru MTU，越界只在保存时才被后端拒，非数字静默变默认值 1400
- **证据**：输入框自带说明“范围 1280-1500（仅 UDP 生效）”，但 `validate()` 校验了端口、空闲超时、端口跳跃、Vision、ENC 密钥，却从不校验 `mieruMtu`；`toPayload` 直接 `Number(form.mieruMtu)`。越界值一路发到后端才由 `normalizeMieruOptions`（`model.go:1027-1028`）拒绝；非数字输入 `Number()` 得 `NaN`，经 JSON 序列化成 `null`，后端按 `MTU == 0` 补默认值 1400，用户填的值被静默丢弃。

### AUD-18（B-04）— `external.tsx:540-548` 导入预览白名单不含 `multiplexing`/`handshake-mode`，F16 非法值在确认页不可见
- **证据**：`safeImportPreviewParams`（`kernel_external.go:180-198`）白名单仅含 network/tls/sni/flow/ws-opts 等 16 项，不含 `multiplexing`、`handshake-mode`、`mtu`；前端预览逐条渲染 `params`，故 Mieru 的这两个枚举值在预览里完全不出现。F16 的后端校验已修，但用户在预览确认页看不到这些值，非法值无声通过。

### AUD-19（B-05）— F10 同族残留：隧道 / 转发 / 内核 / 订阅列表仍是全量接口，无分页
- **证据**：`api/index.ts:414`（`getTunnelList`）、`:480`（`getForwardList`）、`:1064`（`getKernelList`）、`:1234`（`getSubscriptions`）均不带 `current/size` 直接 POST 全量；后端 `handler.go:1161`（`tunnelList` → `ListTunnels()`）、`:1254`（`forwardList` → `ListForwards()`）、`kernel.go:318`（`kernelList`）均不解析分页参数、无 `Limit`。F10 只修了节点 / 入站两条热路径。

### AUD-20（B-06）— `index.tsx:213`、`:234`、`:119` 登录页三处错误文案拼接原始错误对象，可显示 `[object Object]` 或无分隔符
- **证据**：`:213` 为 `"检查验证码状态失败，请重试" + checkResponse.msg`（无分隔符）；`:234` 为 `"网络错误，请稍后重试" + error`（`catch (error)` 的 `error` 为 unknown，非 Error 对象时拼出 `[object Object]`）；`:119` 为 `toast.error(error.message)`（Passkey 路径，直接吐原始异常文本）。

### AUD-21（B-07）— 前端原样吐出后端 `msg`，无兜底净化 / 映射层（纵深防御缺口）
- **证据**：全仓前端错误展示均为 `res.msg` 原样 toast（`kernel-panel.tsx:193`、`inbound-form-modal.tsx:471` 等数十处），`error-message.ts` 的 `extractApiErrorMessage` 回落到 `error.message`，无白名单映射、无内部文本过滤。属纵深防御缺口而非现网泄漏——PR21 P2-1 的两处残留已核实本树修好，故定 P3。

### AUD-22（B-08）— 前端测试缺失关键路径：F10 核心 `collectListPages` 无测试
- **证据**：`collectListPages`（`api/index.ts:220-246`，200 条分页、去重、异常非部分成功）与 `validate()`（入站表单）、`appearance.ts` 均无任何测试覆盖；全前端唯一测试仍是 `import-format.test.ts`。约定本身被遵守，不算违规；但 F10 修复的核心函数零测试，后续改动无回归网。

### AUD-23（B-09）— `config.tsx:181-182` 设置页残留旧称“规则页面精简模式”
- **证据**：`{ key: "forward_compact_mode", label: "规则页面精简模式", description: "开启后，规则页面列表使用 2.1.6-alpha8 样式（全局配置）" }`；该设置控制的即 `/forward` 页，现菜单名为“转发”。与 AUD-04 同族（F17 改名漏扫），但只是设置项 label，用户仍能按 key 猜到，故定 P3。

### AUD-24（C-04）— `install.sh:3215-3223` 的 F03 跳过分支：现版已装 + 旧服务未运行时，遗留目录被无限期保留，旧 unit 未被禁用
- **证据**：`has_current` 非空且 flux/flmx 服务均未运行时，函数打印“跳过 legacy 迁移，遗留目录原样保留”并 `return 0`，安装/更新继续；遗留目录与旧 unit 文件原样留在磁盘上。测试文件将此行为断言为预期（`test-install-scripts-proxy.sh` 的 `current-inactive` 场景）。该状态下旧服务只是“未运行”，未被 `disable`；若旧 unit 仍为 enabled，一次主机重启即可让旧 agent 与新 ovo_agent 同时拉起、双双连上面板——正是 F03 要消灭的形态。触发须前置异常态（此前某次迁移/安装半途而废留下三代目录），且卸载路径会三代同清，故定 P3。

### AUD-25（C-05）— F12 残留：225009e 的全量 VACUUM 仍占满唯一连接，最长约 30s，且取消只是协作式（原 F12 降级为 P3）
- **证据**：`VacuumSQLite(ctx)`（`repository_storage.go:160-192`）的 doc 注释自认“cancellation is cooperative, not a hard wall-clock bound on filesystem I/O”；30s 预算经 `sqlite3_interrupt` 传导，文件 I/O 本身无硬性时限；期间唯一连接被整库重写占用，并发读写须等。原 F12“无 context 预算”的主干已修（225009e 加了 ctx + 30s + 窗口门），残留只是一个有界的 30s 管理窗口内 stall。

### AUD-26（C-06）— 增量回收排水速率上限约 1 MiB/小时；NONE 库根本不走增量
- **证据**：每 prune 周期 256 页、100ms（`ingestion.go:622-624`），256 页 × 4 KiB = 1 MiB/小时；`PRAGMA incremental_vacuum(1)` 每次只释放 1 页（`repository_storage.go:113-122`）。Lightsail 量级的 freelist（32,547 页）即使库是 INCREMENTAL，也要约 127 个 prune 周期（5 天以上）才能排空；Lightsail 的库是 NONE（AUD-06），增量路径根本不触发。

### AUD-27（C-07）— Lightsail agent 版本与简报不符：实为 `gost 2.1.15-p2pacing`，live 探针退化为 TCP+UDP 并集
- **证据**：Lightsail `/etc/flmx_agent/flmx_agent -V` 输出 `gost 2.1.15-p2pacing (go1.25.0 linux/amd64)`；运行中进程 `/proc/2285682/exe` 指向同一文件（2026-11-26 18:19 落盘）。简报称两台 agent 均为 2.1.23，094 实测确为 `gost 2.1.23`，Lightsail 不符。`port_listening.go` 的 TCP/UDP 分字段在 2.1.34 才随 squash 提交进入树，2.1.15-p2pacing 的 agent 大概率不回 `tcp`/`udp` 字段，面板探针此时取 `listening` 并集（fail-closed：只会多判占用，不会漏判）。影响：Leg 6 在 Lightsail 上的 live 探针精度降级（UDP-only 入站建在已被 TCP 占用的端口上会被并集误拒），安全性方向无损。

### AUD-28（C-08）— 卸载两处已知残留：MSS 钳制规则删除失败不计入完成判决；卸载不删面板侧节点记录
- **证据**：MSS 规则删除失败只打印人工清理命令，注释明言“不计 failures（规则会残留至宿主机重启或人工清理）”；其余清理失败均计入 `uninstall_failures` 并阻断“✅ 卸载完成”。`uninstall_ovo_agent` 全程无任何面板 API 调用，确认提示只说“该节点将从其所属面板掉线”——节点行留在面板里呈离线态，须在面板内另行删除。两者均为有意设计，但用户若只看“✅ 卸载完成”会误以为主机与面板双清。

### AUD-29（D-06）— `audit/AUDIT-REPORT-2.1.35-FULL.md` 在 225009e 上仍缺失，内容散在 8 个文件
- **证据**：`audit/` 下无此文件，内容仍分布在 `audit/FINAL-AUDIT-20261129.md` + `PHASE1/2/3-20261129.md` + `CLOSURE-20261129.md` + `TASKS-20261129.md` + `F01-FOLLOWUP-20261129.md` + `MUX-CLOSURE-20261128.md`。仅文件名与 brief 不符，内容都在。

### AUD-30（D-07）— `audit/INVENTORY-2.1.35.md:5` 仍把 821/7418 写成“当前实际”
- **证据**：`INVENTORY-2.1.35.md:5` 仍称源代码 census 为“821 个…7418 个函数”，与同批文件给的 822/7429 矛盾；`CLOSURE-20261129.md:20`、路由 census 证据（203 条）均已更新。仅 INVENTORY 头部未同步，靠其自身“历史底稿、不能作验收结论”的声明兜底。

### AUD-31（D-08）— `install.md:411` 配置表仍称“规则页面”（菜单已是转发）
- **证据**：`doc/guide/install.md:411` 配置表仍称“规则页面”；同族见 AUD-04/AUD-11/AUD-23。

### AUD-32（D-09）— `audit/evidence/check-doc-anchors-final.txt` 与 `check-doc-consistency-final.txt` 均为 0 字节空文件
- **证据**：两份“final”证据文件均为 0 字节（前者应为 AUD-10 的门禁输出，后者为一致性检查输出），与 P3-2 的 `route-final-merged.txt` 空文件同型问题。

### AUD-33（E-03）— F07 真实发版重建从未执行：现存唯一 Release 2.1.34 的 body 是旧式手写文案
- **证据**：线上 2.1.34 的 body 以 `Rename the complete d73af7b2 content snapshot to OVO 2.1.34…` 开头，与新模板 `Build ${VERSION} from commit…` 完全不符。代码侧 F07 已闭合（notes 生成一次落盘 `release-notes.md`，`gh release edit` 与 `gh release create` 共用 `--notes-file`，14 个资产全部 `--clobber`，CI 自测通过），但自 F07 修复以来从未真实创建/重建过 Release。首次带新流程的真实发版就是 2.1.35 本身——发版后须核对新 Release 的 body 是否为模板生成、资产是否 14 个。

### AUD-34（E-04）— Dependabot 积压 12 项（#2–#13），无安全标签、不阻塞 2.1.35，但含 10 项 major bump
- **证据**：12 项的 label 只有 `dependencies` + 生态，无一项带 `security` 标签。其中 10 项是 major 跨代：`actions/checkout 4.4.0→7.0.1`（#10）、`actions/setup-node 4.4.0→7.1.0`（#12）、`actions/upload-artifact 4.6.2→7.0.2`（#4）、`actions/cache 4.3.0→6.1.0`（#7）、`golang 1.25→1.27-bookworm` ×2（#2、#8）、`node 22→26-alpine`（#9）、`postgres 16→19-alpine`（#5）、`docker 27-cli→28-cli`（#11）、`docker/login-action 3.7.0→4.8.0`（#13）。另 #3、#6 为 debian 摘要（digest）更新，不跨 major。CI 当前钉死 Go 1.25 与 postgres 16-alpine，运行时 major bump 会改变构建矩阵，须在 2.1.35 发版后分批评估、逐个过 CI，不可打包合入。

## 去重与交叉引用

- D-01 + E-01 + E-02 → AUD-01（同一缺陷：部署被环境策略拒绝 → 站点仍旧；D-01 是用户可见后果，E-01 是根因，E-02 是同一链路的另一面）。
- B-05 ↔ A-04：F10 同族不同层（前端 4 个列表函数 vs 后端 `inboundList` 的内核/中转全表），各计一条。
- A-03 ↔ B-05：同为 F10 同族；A-03 另有“查库失败静默空列表”行为。
- B-07 ↔ A-02：纵深防御同族；A-02 是已确认的 Data 面泄漏点，B-07 是前端无兜底。
- B-01 / B-09 / D-04 / D-08：F17 改名漏扫同族，四处不同位置。
- A-06 / D-06 / D-07 / D-09：证据完整性同族。
- C-05 是原 F12 降级后的残留；C-01/C-02 是其修复引入的反向缺陷与现网暴露。

## 已确认修复（逐项重验，非采信旧报告）

| 项 | 结论 |
|---|---|
| F01 原始错误外泄族 | 已修（P2-1 含 `node_port_mux` 故障注入测试）；新残留见 AUD-02、AUD-03 |
| F02 / F07 / F08 代码 | 已修（F07 notes 一次生成 + `--notes-file` 共用；F08 官方 Pages 链、权限收窄、peaceiris 零残留）；真实部署见 AUD-01、AUD-33 |
| F03 双代共存迁移 | 完整（19 个测试场景）；残留见 AUD-24 |
| F04 443 SNI 复用 | 已修（本轮未发现新问题；live 探针精度见 AUD-27） |
| F05 / F-21 树内 | 已修（指南 + 内嵌手册均 IEPL 优先）；公开站未更新见 AUD-01 |
| F06 ovo 侧 | 已修（pinned 2.1.34 + .sha256 + `sha256sum -c`）；外部腿见 AUD-12 |
| F09 / F10（节点/入站）/ F11 / F13 / F14 / F15 | 已修（F11 改为 per-node top-1；F13 补 8 列；F14 查库失败早返；F15 全链饱和加减）；F10 残留见 AUD-13、AUD-14、AUD-19 |
| F12 | 已修（ctx + 30s 预算 + 窗口门），降级为 P3 残留 AUD-25；反向缺陷见 AUD-06、AUD-07 |
| F16 Mieru 导入校验 | 已修（枚举拒收 + MTU 拒收 + 小写归一，测试已 pin）；前端预览盲区见 AUD-18 |
| F17 菜单/路由 | 已改；残留见 AUD-04、AUD-11、AUD-23、AUD-31 |
| #21 修复轮 P1-1、P2-1–P2-6 | 全部属实（P2-5 不同 basis 112→165；P2-6 附录已用 GitHub API 独立核对 `forwardDiagnose` 行号迁移 +13） |
| #21 边界（`kernel_relay.go:410/:670`、`kernel.go:1708`、`kernel_protect.go:46`、5 条 inherited-justified） | 均成立 |
| `subscription.go:1633` | 独立重证非泄漏 |
| VLESS Vision+WS+TLS → Surge | 三重封死，无问题（导入拒收 + 渲染面跳过毒行 + 自建面 `flowConditionError`） |
| 原始错误族抽查 | 26 条（覆盖 13 类 verdict）0 错；3 个回链家族调用方集合精确复现；N+1 / int64 / 裸返回三族扫荡闭合（46 个裸返回候选逐一核对，仅 AUD-02/AUD-03 到达回执） |
| go-gost | 无新发现 |
| CI（main @ 225009e） | ci-build 11/11 绿（Go Full Tests 07:12:52–07:28:33Z）；K11 111/103 一致（CI 机械对账绿）；`KernelMuxApply` 已在 golden 集（39 名 = route case 39 名）；GHCR 三包 `:2.1.34` + `:latest` 齐全；Release 2.1.34 恰好 14 资产 |
| V03 全仓扫锚 | 31 条中仅 1 条断（AUD-09） |
| 版本机制 | tag 驱动，无散落字面量；`SingboxForkRepo` 仍指旧仓（按决定待 2.1.35 后迁移，只记录、不作缺陷） |

## 未验项（汇总）

| # | 项 | 原因 |
|---|---|---|
| 1 | 全部需跑起 225009e 新版面板的实测（渲染、H5、导入/分享/订阅端到端、mux 真实流程、登录异常显示） | 094 / Lightsail 现为 2.1.34，不能作证 |
| 2 | 任何真实部署/升级/回滚/卸载 | 只读约束；F03 五分支、Leg 6 索引迁移首次真机执行、VACUUM 30s 预算均待 2.1.35 升级时验证 |
| 3 | F07/F08 真实部署验证 | 见 AUD-01、AUD-33 |
| 4 | K11 本地计数 | 工作树禁令，以 CI 为准 |
| 5 | 094 当日约 08:40 容器与 agent 重启的原因 | 只读现状核对未见异常日志指针，未查 |
| 6 | 面板内自升级 API（`system_upgrade.go`） | 不在本次任务范围（只点名了 `panel_install.sh` 与 `install.sh`） |

## 2.1.35 切版 checklist（E lane，只列、不执行）

1. **先修 AUD-01**：仓库设置 → Pages 源切 GitHub Actions；`github-pages` 环境分支策略放行 `main`；在 main 上重跑一次 Deploy Docs 并绿。否则 2.1.35 发版后文档/演示仍不更新。
2. 确认发版基线：`main` HEAD（`225009e` 或其后继）即为发版提交；`docker-build.yml` 的 check-version 会断言 tag 提交在 `main` 上。
3. `skills/ovo-api/package.json:3` 的 `version` 由 `2.1.34` 改为 `2.1.35`——**硬门**：create-release 断言 `PKG_VERSION == VERSION`，不一致发版中止。
4. `skills/ovo-api/SKILL.md:6`（`version`）、`:29`、`:33` 三处、`doc/ai-skill.md` 下载示例（`:10`、`:13`、`:64`、`:92`、`:220`、`:226`）→ `2.1.35`。
5. 文档安装命令：`doc/guide/install.md:18/125/131`、`doc/guide/getting-started.md:8`、`doc/guide/upgrade.md:45/68`、`README.md:48`；`doc/public/manual/index.html`（25 处）→ `2.1.35`；`doc/guide/nodes.md:462` 的“原始 2.1.34 Agent”表述须结合 2.1.35 的 agent 语义复核。
6. `panel_install.sh:137` 的 `SCRIPT_VERSION`：自 2.1.34 tag 起正文若有变，须递增（`YYYYMMDD.NN`）；CI 的 script-version-bump 门会强制。`PINNED_VERSION` 保持空占位，不要手工填值。
7. 发版执行：打纯数字 tag `2.1.35`（或从 `main` 做 `workflow_dispatch` 填 `2.1.35`）；`docker-build` 自动跑 `verify`（全套 ci-build）→ 构建三镜像（`:2.1.35` + `:latest`）→ 生成一次 notes、建 Release、上传 14 资产。
8. 发版后核对：Release `2.1.35` 资产 14 个且 body 为模板生成；GHCR 三包 `:2.1.35` 可公开拉取；`releases/latest` 指向 `2.1.35`；Deploy Docs 的 workflow_run 链跑通、线上 demo 服务 `2.1.35`。
9. 发版后（不同步做）：sing-box fork 迁移到 `yhfc1775-maker/sing-box`；Dependabot 12 项分批评估。

## 来源

- 总账：`~/workspace/audit-2.1.34-full/AUDIT-LEDGER-2.1.35.md`
- A 后端：`~/workspace/audit-2.1.34-full/findings-A-backend.md`
- B 前端/UX：`~/workspace/audit-2.1.34-full/findings-B-frontend.md`
- C 生命周期/真机：`~/workspace/audit-2.1.34-full/findings-C-lifecycle.md`
- D 文档/Pages：`~/workspace/audit-2.1.34-full/findings-D-docs.md`
- E CI/发版：`~/workspace/audit-2.1.34-full/findings-E-ci-release.md`
- 审计工作树：`~/workspace/audit-2.1.34-full/ovo-225009e`（main @ 225009e，只读）
- 本文件取代 `audit/` 下散在的 8 个历史文件（`FINAL-AUDIT-20261129.md`、`PHASE1/2/3-20261129.md`、`CLOSURE-20261129.md`、`TASKS-20261129.md`、`F01-FOLLOWUP-20261129.md`、`MUX-CLOSURE-20261128.md`），内容已并入上文；历史文件本身保留，不删除。
