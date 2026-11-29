# 端口复用修复收尾

基线：`897de925e88ef7b3f00c9a8a279a478c9c37e63c`。本记录只覆盖本次端口复用修复；工作区原有的全量审计清单和历史日志不作为本次验证结果。

## 修复后的行为

- 多个 Xray 入站可以使用同一个公开端口、不同内部端口。启动迁移 `port_mux_v1_inbound_unique` 将索引键调整为 `(node_id, port, mux_port)`，保留 `kernel_id > 0` 的部分索引条件。直连入站的 `mux_port=0`，同节点同端口的直连重复仍被数据库拒绝，导入行不受此索引限制。
- 索引替换与迁移登记在同一事务中执行。写入失败恢复原索引；真正重复的数据保留并显示待迁移状态。SQLite 和 PostgreSQL 都验证了旧索引升级、合法共享端口数据重启，以及禁止重复直连监听。
- mux 配置和全部入站的内部端口、PROXY 接收状态一起提交，任何一步失败都回滚。保存时复用现有节点端口分配锁，提交后释放，再执行节点下发。
- `SaveNodeInbound` 写回 `MuxPort`。入站改名、进入复用、退出复用时，分流器生成的 PROXY 接收开关不会被误当成用户开启了“仅中转”；退出复用后恢复直连状态。
- 新入站不再以 ID 0 查询全部中继，避免被无关托管转发误拦截；已有入站的中继校验读取失败时拒绝保存并释放端口锁。
- mux 视图、端口分配和白名单构建的关键读取失败时返回错误。mux 下发链的仓储错误经类型标记与既有净化函数处理，回执和持久化错误状态不包含仓储诊断原文。
- mux 路由继承节点级白名单覆盖；未开启节点覆盖时继续使用入站自己的白名单。共享链式引用索引，构建失败时不发送缺少白名单的路由。
- mux 列表对全部节点共执行三次查询，保留视图内容和排序；24 节点回归验证查询预算。新增子查询已登记到 IN 查询门禁。
- mux 下发锁按引用计数回收，保持同节点串行，支持幂等释放；并发测试已使用 race detector 验证。

## 验证

验证汇总由 `audit/evidence/mux-closure-validation.json` 记录。回归覆盖 handler API、持久化状态、事务故障、索引迁移故障、真实 PostgreSQL 和 SQLite。

执行命令：

```bash
cd go-backend
OVO_POSTGRES_TEST_DSN=<本机临时测试库> go test -json -timeout 30m ./...
go test -json -timeout 30m ./internal/store/repo
go test -race ./internal/http/handler -run TestNodeMuxApplyLockSerializesAndReclaims -count=1
go vet ./...
go build -o /tmp/ovo-paneld-mux ./cmd/paneld
```

首轮全量运行发现 `TestInListSiteRegistry` 缺少新增数据库子查询的登记；补上分类依据后，定向检查通过并完整复跑仓储包。初始临时 PostgreSQL 的 locale 不折叠 Unicode 的见证字符，`TestPostgresUsernameFoldLockFoldFromSQL` 在 ICU 数据库单独补跑。

文档与接口契约检查：`check-doc-consistency.sh`、`check-doc-anchors.mjs`、`check-contract-fields.mjs`；只读排查 SQL 已用合法复用行与非法直连重复行验证。升级说明同步了共享端口数据的清理和手动回退要求。

本轮没有在生产节点上部署或执行公网流量测试；handler 下发交互使用既有测试夹具，数据库验证使用本机临时实例。
