# OVO 最终审计与修复报告（2026-11-29）

仓内审计、修复及 Phase 3 回头审查完成。**本轮 7 条确认记录全部修复；未处置 P0 / P1 为 0。** 剩余 **318 条**继承分类已逐条复核；349 个当前候选的缺项 / 陈旧项 / 重复项均为 0，继承分类剩余为 5（5 条以未变函数体为据保留继承分类，见 evidence/phase3/prior31-body-reconciliation.json）。提交给 Muse 的对象是本审计分支及其最终 PR；本文不等于 Muse 已验收，也不代替 094 / 生产或真实客户端验收。

## 基线、范围与清单

- 分支：`audit/20261128-full-v2`；PR base：`port/20261128-flyx-3110`，核对的远端头 `097f642`。没有改用未移植的 main。
- Phase 0 将远端基线以 `69c076a` 合入；保留协议 v4 与五列 mux 索引迁移的组合，不把五列降成四列。
- 本轮首个返回链基线为 `632af20`：349 个候选中 31 条有此前审查、318 条继承。本轮新增 Phase 1 / 2 在 `dd8bf4a` / `8f89822`，Phase 3 追加 N07 后的**产品及测试源码冻结提交为 `ba86d7e4c0eb97653c29e7e5249f30bc4c9c3207`**。后续提交仅更新审计文档 / 校验器 / 证据。
- 当前静态普查：**822 个非测试、非生成 Go 源文件 / 7429 个函数 / 212 个 AST 注册点 / 349 个非字面错误回执候选**。实际展开路由为 **203**（151 管理员、34 普通用户、18 公开）；这与注册点是不同口径。
- [逐项任务台账](./TASKS-20261129.md)；[Phase 1 报告](./PHASE1-20261129.md)；[Phase 2 修复](./PHASE2-20261129.md)；[Phase 3 追加复核](./PHASE3-REVIEW-20261129.md)。
- [318 条原身份清单](./evidence/phase3/remaining-baseline.json)、[逐条审查与最终理由](./evidence/phase3/manual-reviews.json)、[当前源文件及哈希](./evidence/current/source-files.json)、[349 条最终分类](./evidence/current/raw-error-reviewed.json)。
- [30 分区 × 7 维度清单](./evidence/phase3/partition-review.tsv) / [210 个范围格（已分流并声明边界）](./evidence/phase3/lookback-checklist.json)；[19 个返回族 / helper 的调用者重扫](./evidence/phase3/return-family-review.json)，未审 / 陈旧直接调用者差集为 0。

## 本轮发现表与逐项修复

| 严重度 | 新确认记录 | 已修复 | 本轮仍未修复 |
|---|---:|---:|---:|
| P0 | 0 | 0 | 0 |
| P1 | 2 | 2 | 0 |
| P2 | 5 | 5 | 0 |
| P3 | 0 | 0 | 0 |
| 合计 | 7 | 7 | 0 |

| 编号 | 级别 | 问题 | 修复 | 主要验证 |
|---|---|---|---|---|
| N01 | P2 | 替换目标 / 恢复转发把存储故障改写为不存在 | 保留仓储身份；单条守卫先于关键词匹配，批量 / 配额消费者同步收口 | helper 三路、五种 HTTP、缺失/禁用对照 |
| N02 | P1 | 撤权清理失败却删授权、回成功，丢失重试载体 | 列举 / 模式 / 删除 / pending 登记失败显式传播；运行时保留授权及幸存转发；备份 tail 失败进 ImportWarnings | 枚举 / 删除失败、备份尾钩子、原有白名单与撤权回归 |
| N03 | P2 | 远程同步 Msg 已净化，Data.errors 仍含 SQL | 守卫查询、删除、尾计数在生产点净化，保留部分完成语义 | 三种完整 JSON 故障回执 |
| N04 | P1 | 字段回滚事务错误被忽略，继续恢复端口 / 重推旧服务 | Repository 返回事务失败；字段失败即停，固定补偿失败文案、原错日志 | 回滚写顺序；四个回滚 helper 消费者追查 |
| N05 | P2 | 次要创建补偿错未标记 / %v 丢失身份 | 删除漏斗标仓储错，普通及 relay 三个补偿聚合多 %w；批错误集中枢净化 | 普通 / relay 两种真实 WS 拒绝后 SQL 删除失败 |
| N06 | P2 | 配额暂时读失败被当缺行并丢恢复 ID；Detail 含 SQL | 失败保留恢复清单；所有 Detail 净化；模式读失败不恢复 | forward 读失败、tunnel / user 两种 Data 故障 |
| N07 | P2 | 替换迁移 Data 与物化同步 warning 仍有存储漏口 | 迁移写入 / 预览 / 共同列表来源保持身份；中转、PROXY、入口端口、旧入口清理在 warning / failure detail 生产处净化 | 单/批迁移、十个 warning 分支、五个共同来源和 guard 身份回归 |

N03 / N05 / N07 是历史 F01 的新增漏口，不把同一历史问题重复累计成“17 + 7 个互不重叠问题”。正式旧发现 F01–F17、F21 教程关联项、V01–V04 及 Leg 6 的处置在任务台账逐项列出。旧 3 项 P1（F03 并存迁移、F04 SNI mux / peer、F05 IX 教程）已在仓内修复并纳入回归；F06 独立手册仍作为外部项目保留，F10 明确保留旧 API 兼容及浏览器收集全表边界。

Phase 3 曾推翻 I044 / I184 初查中对 warning 子链追溯充分的判断，追加十种故障注入并修复 N07。没有用“已分类”“存在 guard”“Msg 固定”替代真实返回来源和 Data / warning 复查。共同来源必须保持 typed error，净化不能提前破坏 guard 的来源判断。

## 最终验证结果

| 检查 | 结果与范围 |
|---|---|
| 后端完整包 | **22 包完成**：20 包有测试、2 包只编译；**3839 项顶层通过 / 18 项顶层跳过**。handler 完整包 2350 通过、1 跳过；逐项名称见包结果 |
| 跳过项补验 | 普通完整运行中 16 项 PG 没有 DSN 而跳过，已在独立 ICU 数据库另跑全 16 项；需要 root 的升级路径夹具用本次新编译静态测试二进制，在断网 root 容器补验通过。其余跳过不计通过 |
| 真实 PostgreSQL | PostgreSQL 16 临时隔离容器、ICU `und`：16 项 `TestPostgres*` **全部通过**；另通过 mux / 网络索引及指标方言契约，不使用 SQLite 冒充 PG |
| agent / x | agent 2 包通过；x 按 CI `-short` 完成 214 包：111 包有测试、103 包仅编译。x 顶层 1432 通过、1 跳过；不外推全协议公网行为 |
| build / vet / race | 三模块 build / vet 通过；本轮新增返回链及 TLS / 诊断 race、完整 auth / WS race 通过。agent 模块源码未随最终 backend-only 修复变化，沿用同一轮已完成且源文件哈希一致的结果 |
| 本轮新增回归 | **15 个顶层 `TestAuditPhase3*`** 均在最终完整包中通过；包括 N07 后新增的来源身份和 guard 约束。故障注入不等同于对全部 318 条都作运行时注入 |
| 前端 | Node 22：18 checks、12 个既有 import-format 用例、tsc / rolldown-vite build 通过；ESLint **0 errors / 2371 warnings**，未使用 `--fix` 清扫无关源码 |
| API / 浏览器 | 最终冻结 backend 的 API / Chromium **41 项通过**。第一轮 40 通过 / 1 个 React 根挂载等待超时和完整重跑结果均保留，未放宽断言或超时伪造通过 |
| 文档 / 工作流门 | VitePress 构建、文档 / 路由 / 超时 / 前端一致性门、release 工作流桩自测、skill / E2E 门通过；构建 warning 保留，不声称真实 Pages / Release 已部署 |
| 旧范围保留 | 安装整套、84 种并存、Alpine、root / Docker 配置隔离夹具、nft `-c`、27 个 shell 语法、demo 17 页及此前完整变异套件均为已完成且相关源码未变的**先前执行证据**，本轮未冒充重新实装 / 重新截图 |
| 审计证据门 | 源码快照、318 / 210 / 19 族收尾校验、原始记录哈希 / 完成结果校验及各自反例均通过 |

所有最终命令、退出码与日志名见 [commands.json](./evidence/phase3/commands.json)；[后端包结果](./evidence/phase3/backend-package-results.json)；[PG 16 项](./evidence/phase3/postgres-test-results.json)；[当前验证元数据](./evidence/current/validation.json)。[原始压缩证据清单](./evidence/phase3/manifest.json) 包含 126 份当前 / 先前范围记录，逐份给出压缩与展开内容 SHA-256；先前范围通过不代表本轮全部重跑。

## 失败、中间版本与证据限制

- 修复前 N01–N05、配额 N06、迁移 / 物化 warning N07 的红证均保留；传播修复期间批恢复 / 重部署消费者的漏净化也留有红证。
- 首次 PG 使用 key/value DSN，与契约夹具需要 URI 不匹配；没有把连接失败称为 PG 测试通过，重建临时 ICU 库并用 URI 完成。
- 首次浏览器执行有一次 React 根未挂载超时；保留失败和整套重跑。没有以单项重跑掩盖整套失败。
- `8f89822` 的完整后端 22 包 / 3835 项通过，是 N07 前已完成的中间结果；N07 后重新冻结 `ba86d7e`，最终完整包结果见上表。临时源码编辑中把 guard 的参数提前净化的问题经源审纠正后才提交，并增加 guard 身份回归；中间局部探针通过不作为最终结果。
- 历史 70 个文件原样留存；其中 23 个空捕获没有执行结果。没有认证历史每项“无发现”结论，也没有把空日志算通过。

## 仍需 Muse / 外部环境核验

1. F06 独立手册仓库：本轮未修改 / 发布；归档只读核验和其待办不等于外部项目已发布修复。
2. 094 / 生产、真实 IX 多机、Reality / HTTPS 回落、各真实客户端、Passkey 设备、通知供应商、公网限速 / 性能、真实用户库恢复、跨面板进程并写没有执行。
3. F10 当前 UI 每请求 200 条，仍为本地搜索 / 选择器收集全表；旧无分页调用仍兼容全量。未承诺全局常量内存或旧接口强制封顶。
4. 备份数据库提交与远端运行态不是原子事务；已立即尝试清理，失败保留可见残留并在 ImportWarnings 点名，须操作者重试，不能把告警称为已清理或保证自动收敛。
5. 进程状态缓存磁盘耗尽 / 断电持久性未注入；不能因使用原子文件替换就推断 crash-durable ACK。
6. 本轮交付仅推审计分支并创建 / 更新 PR 给 Muse 核验；未合并 PR、未发布 Release / GHCR、未变更 Pages 配置或生产环境。

## 可复核入口

```bash
python3 audit/tools/check_snapshot.py --selftest
python3 audit/tools/check_phase3.py --selftest
python3 audit/tools/check_validation.py
python3 audit/tools/check_validation_selftest.py
```

这些命令检验证据与当前源文件 / 分类 / 已记录执行相符，不是重新运行全部产品测试，更不是全程序形式化安全证明。Phase 3 的 210 个范围格是变更路径和关键不变量的分流审查（已声明边界），不冒称本轮重新逐行读完 7429 个函数；动态派发、所有 Data / log / WS 链和所有并发交错也不由静态计数证明。

## PR #21 核验后的修复（2026-11-29，Muse 直接修复）

针对 PR #21 核验 NO-GO（P1 1 / P2 6 / P3 9）的修复，代码与证据均已更新：

- P1-1：5 条记录（kernelInstall:717/:720、kernelControl:833/:858/:902）改标为 `inherited-justified-by-unchanged-body`；函数体经 variant-A 重算哈希确认 632af20→ba86d7e4 字节相同（见 evidence/phase3/prior31-body-reconciliation.json）。继承分类剩余 0→5。
- P2-1：kernel.go GetNodePortMux 裸返回以 markRepoError 包装；新增故障注入测试 TestAudit2135KernelMuxStorageErrorStaysOutOfReceipts（删 node_port_mux 表，断言回执与 last_error 不含表名）。核验报告所列 realm.go 两处在 PR 头已是 markRepoError 包装，非遗漏。
- P2-2/P2-3：新增 ListNodesByIDs 批量加载，getMyInbounds 与 inboundEndpoints 改为每 distinct node 一次批量查询，保留 per-node map 缓存。
- P2-4：补齐 19 条返回链处置（14 条重审为 current-return-chain-review，5 条按 P1-1 改标）；reviewed-chains.json 现为 349 条处置；prior-* 链的 12 处 source_functions 行号按新普查纠正。
- P2-5：54 条共用 basis 按机制拆分重写（升级版本校验 19 条 / 请求校验 24 条 / 冲突与固定值 11 条），每条点名实际生产函数与插值内容；manual-reviews.json 与 raw-error-reviewed.json 同步。
- P2-6：新增 evidence/followup-20261129/reverification-ba86d7e4.json，12 条 followup 处置在 ba86d7e4 复核通过（10 条行号不变，forwardDiagnose 两处 +13 行迁移）。
- P3-2：路由普查重跑，203 条路由（管理员 151 / 普通用户 34 / 公开面 18）；route-final-merged.txt 以合并普查结果填充。
- P3-7："210 项"改为"210 个范围格（已分流并声明边界）"。
- P3-8：prior31-body-reconciliation.json 写入哈希方法；原记录哈希经 15+ 种规范化均无法复现，原文保留为历史声明，新增 variant-A 重算列。
- P3-9：return-family-review.json 方法注明 callers[].line 为调用函数的定义行，非调用点行。
- 普查：822 文件 / 7429 函数（ListNodesByIDs 新增 1 个函数）；候选仍 349 条，仅 kernelVersions:3486→3490 与 openSubscription:1948→1962 两处行号迁移。
- PR #16（F-21）已被本 PR 的 b9efd83 取代，不单独合并。
