# Phase 3 回头审查记录

## 追加发现 N07（P2）：迁移与物化同步的 Data / warning 字符串化

回查 `rollbackForwardMutation` 的四个生产消费者后，进一步追到隧道替换执行器：`executeTunnelDeleteForwardMigrations` 直接把 SQL 错误放入 `Data.failures[].reason`，单条和批量隧道替换均可复现。继续追查物化同步，发现中转重算、PROXY 同步、入口端口同步和删除旧入口的 warning 仍有十条可注入的存储原文返回链。

这推翻了初查中 I044 / I184 对 warning 子链追溯充分的判断；没有把原分类的“已修”当作证明。修复前两个迁移入口和十个 warning 分支均失败，原始结果见 `evidence/phase3/phase3-migration-before.log.gz` 和 `phase3-warning-before.log.gz`。

修复：

- 纯仓储适配器 `listForwardsByTunnel`、两个授权 ID 列表，以及重算目标的 owner / 出口查询保持仓储身份。
- 替换预览名称读取、迁移 SQL 写入与端口写入在源头标记；业务端口占用哨兵仍保留友好提示。
- 迁移执行器在写入 failure detail 前净化；中转 / PROXY / 入口端口 / 旧服务清理的 warning 生产点采用同样净化，不提前破坏 guard 所需的错误身份。
- 原错保留服务日志，数据库已提交的部分完成提示继续保留。

N07 与 N03 / N05 同属历史 F01 的新增漏口，不把同一历史问题重复累计成新的历史总数。本次新确认的审计记录因此为 **P0 0 / P1 2 / P2 5**，共 **7 条**。

新增回归覆盖单/批迁移完整 JSON、十个物化 warning 分支、五个共同存储来源身份，以及 forwardUpdate 守卫必须接收原 typed error 的约束；相关迁移、旧返回链、路由与原始错误门已通过。

## 最终整包验证

`8f89822` 的完整后端已完成：22 包、3835 项顶层通过，原始日志保留为中间版本记录。N07 修复后对新的冻结源码再跑后端完整包、定向 race / build / vet、PG 与 E2E；最终结果以 `evidence/current/validation.json` 和最终报告为准，中间版本通过不替代最终版本验证。

30 分区 × 7 维度清单见 `evidence/phase3/partition-review.tsv` / `lookback-checklist.json`；本轮重新检查变更路径与关键不变量，并以完整回归补验，不冒称重新逐行审计全部函数。
