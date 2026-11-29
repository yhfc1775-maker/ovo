# OVO 2.1.35 candidate inventory

> 历史工作底稿，保留原始结论与计数。本文件生成于 #17 合流及后续 mux 修复之前，表内“已查”“无发现”“不合入、不修改”和各批次归属均属于当时记录，不能直接作为当前代码的验收结论。当前快照与边界见 [本轮收尾报告](./CLOSURE-20261129.md)，mux 修复见 [专项记录](./MUX-CLOSURE-20261128.md)。
>
> 2026-11-29 对账：当前实际注册路由为 **203** 条（管理员 151 / 普通用户 34 / 公开面 18）；源代码 census 为 **821** 个非测试、非生成 Go 文件、**7418** 个函数/方法及包级函数字面量，非字面量回执候选为 **349** 项。旧日志中的 200/148、818/7349、335 与未完成的 349/335 清单均保留作历史，不代表本轮计数。

This inventory was generated from the audit branch (`audit/20261128-full-v2`) by filesystem, AST route census, and symbol searches. It is the Phase 0 coverage list used by the full audit. A finding names the inventory item it belongs to; an item with no finding is explicitly marked below.

## HTTP routes and access surface

- **200 registered routes**: 148 administrator routes, 34 ordinary-user routes, and 18 public/non-API routes. Evidence: `audit/evidence/route-census-after.txt`; source census: `go-backend/internal/http/middleware/route_classification_test.go` and registration in `go-backend/internal/http/handler/handler.go`.
- Route families checked: login/captcha/passkey, config/system, node/group/install/upgrade/rollback/restart/latency/traffic/nftables, kernel/capabilities/install/control/logs, inbound CRUD/import/share/split/relay, forward CRUD/batch/diagnose, tunnel CRUD/diagnose/chain, subscription/source/template/metering, user/quota/profile, monitoring, notification, backup/restore, flow upload, and WebSocket ticket.

## Frontend pages and layouts

Top-level page files (17): `index`, `dashboard`, `forward`, `inbound`, `node`, `node-hub`, `relay`, `subscription`, `tunnel`, `user`, `user-hub`, `monitor`, `limit`, `config`, `profile`, `change-password`, and `my-subscription`. Page subcomponents under those directories were also included in the source walk. Evidence: `audit/evidence/frontend-pages-layouts.txt`.

页面目录共 82 个源文件；17 个顶层文件比提示锚点多 `index.tsx` 登录入口。

Layouts (4): `admin`, `default`, `h5`, `h5-simple`.

## Backend handler domains

There are **90 non-test handler Go files**. Domains covered: kernel plus chain/egress/external/probe/protect/relay/share-address (mux is reviewed separately in #17); node CRUD/install/delete/uninstall/display/group/latency/reconnect/restart/route/secret/status/swap/traffic/tune; tunnel/forward; subscription/source/front/template/metering/traffic/capability; user/inbound/quota/subscription; connlog/readiness/marks; nftables runtime/reconcile/traffic/sweeps; backup/import/restore; system upgrade and node upgrade verification; monitoring/jobs/health/flow upload/ownership/policy; notification/bot/reports; GitHub mirror/token/routes; login rate limiting; secure fetch, storage, realm, passkey, and shared response/error guards.

**已查、无发现（不含下表已列出的修复项）：** login/passkey, user/profile/quota, backup/restore, GitHub mirror, flow upload/auth, nftables reconciliation, node CRUD/latency/restart/swap, tunnel CRUD/diagnosis, subscription signing and template rendering, and route middleware classification.

## Kernel and protocol surface

- `go-backend/internal/kernel`: 32 production files; `go-gost/x/kernel`: 18 production files. Evidence: `audit/evidence/kernel-files.txt`.
- Engines: Xray, sing-box (including companion), Mieru, and realm/forwarding engine.
- Protocols: VLESS, VMess, Trojan, Shadowsocks, Shadowsocks 2022, Hysteria2, TUIC, AnyTLS, Snell, SOCKS5, HTTP, NaiveProxy, and Mieru.
- Features: Reality/Vision, VLESS ENC, MUX, TLS/ShadowTLS, chain/egress/split rules, user marks, connection logs, traffic counters, subscription rendering/signatures, and client formats (Clash/Mihomo, sing-box, Surge, Shadowrocket, Loon, Quantumult X, Stash).

**All checked, no new finding:** protocol render matrices, client-share round trips, Reality/ENC validation, Mieru local parser/render paths, and agent kernel lifecycle tests. The external Mieru enum issue and Surge VLESS type issue remain owned by the listed batch work and are not duplicated here.

## Data plane and operations

- Tunnel/chain forwarding, TCP/UDP forwarding, nftables direct mode; #17 diff adds 443 TCP SNI port mux and PROXY v1 preservation, connection logs and targeted connection cleanup, nftables metering, traffic/metric aggregation, subscription v3 signing with legacy flmx compatibility, users/authentication, backup/restore, system upgrade, jobs, monitoring, and latency probes.
- **本次修复（既有台账与新发现分开计数）：** F01 raw-error family was mechanically expanded across kernel/chain/external/forward warning paths; F13/F14/F15 were repaired and regression-tested. The remaining audited error sinks were rescanned with the route raw-error gate and package tests.

## Lifecycle and release chain

- `install.sh`: 118 column-zero shell declaration matches in the current file. Lifecycle functions include new install (`install_ovo_agent`), update (`update_ovo_agent`), rollback, uninstall (`uninstall_ovo_agent`), Flux/FLMX migration, backup/restore, route ranking and download fallback, release/asset and binary SHA-256 verification, swap/dependency setup, service management, ownership/takeover guards, and cleanup.
- `panel_install.sh`: 160 column-zero shell declaration matches. Lifecycle includes panel install/update/uninstall, PostgreSQL migration, compose/image ownership checks, resource pinning, backup and rollback, Caddy/domain setup, download-route ranking and verification, port conflict checks, and health checks.
- Compose and CI/release: `docker-compose-v4.yml`, `docker-compose-v6.yml`, `.github/workflows/ci-build.yml`, `docker-build.yml`, and `deploy-docs.yml`; release assets include binaries, scripts, checksums, compose files, and the skill tarball.

**All checked, no new finding:** shell syntax, route ordering, checksum gates, ownership guards, rollback markers, compose identity preservation, and Alpine/OpenRC test entry points. Real-host 094 and Lightsail execution remains unverified for Muse.

正则计数不是 shell AST 运行时函数数：追加索引还列出缩进定义的回滚/临时助手与 heredoc 中生成的 OpenRC 函数；它们属于源文本审查范围，但不重复当成顶层安装脚本函数。Mihomo 是客户端输出格式，不是面板所安装的第五个服务端内核。

## Compatibility and migration audit list

E1–E13 (environment/version, kernel fork recognition, nft names, panel/PG identities, persistent secrets and HMAC domains, subscription v3/flmx/flvx compatibility, dual-write, agent generation detection, ownership guards, migration/rollback, and frontend entity keys) and M-01–M-20 were rechecked against the prior report. No new compatibility regression was found; E12/M-07/M-16 retain known F03. F03/F04/F05/F09–F12/V01–V04 and Leg 6 remain owned by the stated batch or PR work and are not modified here.

## Unverified boundary

No 094, Lightsail, production panel, real public multi-node IX path, real client matrix, real Passkey device, real notification provider, or real host install/upgrade/uninstall was used. Local code, package, shell, route, documentation, and release workflow checks are recorded in the full report and evidence files.

## 逐项复核索引（Phase 1 与 Phase 3）

以下每行的“已查”指源码及基线差异复核；执行层级和真机边界见报告。历史已知项仅核验归属，不重复计为新发现。

### 路由（R：200 条）

| 项目 | 分类 | 修复后复核 |
|---|---|---|
| R `/flow/config` | pub | 已查、无发现 |
| R `/flow/test` | pub | 已查、无发现 |
| R `/flow/upload` | pub | 已查、无发现 |
| R `/flow/upload/v2` | pub | 已查、无发现 |
| R `/flow/connlog/v2` | pub | 已查、无发现 |
| R `/api/v1/open_api/gh/` | pub | 已查、无发现 |
| R `/api/v1/open_api/sub/` | pub | 已查、无发现 |
| R `/api/v1/open_api/sub_store` | pub | 已查、无发现 |
| R `/api/v1/captcha/check` | pub | 已查、无发现 |
| R `/api/v1/captcha/verify` | pub | 已查、无发现 |
| R `/api/v1/user/login` | pub | 已查、无发现 |
| R `/api/v1/user/passkey/status` | pub | 已查、无发现 |
| R `/api/v1/user/passkey/login/begin` | pub | 已查、无发现 |
| R `/api/v1/user/passkey/login/finish` | pub | 已查、无发现 |
| R `/api/v1/public/config/get` | pub | 已查、无发现 |
| R `/api/v1/config/get` | pubOpt | 已查、无发现 |
| R `/error` | pubNA | 已查、无发现 |
| R `/system-info` | pubNA | 已查、无发现 |
| R `/api/v1/api/v1/backup/export` | adm | 已查、无发现 |
| R `/api/v1/api/v1/backup/import` | adm | 已查、无发现 |
| R `/api/v1/api/v1/backup/import-auto-backup` | adm | 已查、无发现 |
| R `/api/v1/api/v1/backup/import-auto-backup/status` | adm | 已查、无发现 |
| R `/api/v1/api/v1/backup/restore` | adm | 已查、无发现 |
| R `/api/v1/backup/export` | adm | 已查、无发现 |
| R `/api/v1/backup/import` | adm | 已查、无发现 |
| R `/api/v1/backup/import-auto-backup` | adm | 已查、无发现 |
| R `/api/v1/backup/import-auto-backup/status` | adm | 已查、无发现 |
| R `/api/v1/backup/restore` | adm | 已查、无发现 |
| R `/api/v1/config/update` | adm | 已查、无发现 |
| R `/api/v1/config/update-single` | adm | 已查、无发现 |
| R `/api/v1/inbound/batch-delete` | adm | 已查；F01 修复及回执族复扫 |
| R `/api/v1/inbound/batch-toggle` | adm | 已查；F01 修复及回执族复扫 |
| R `/api/v1/inbound/create` | adm | 已查；F01 修复及回执族复扫 |
| R `/api/v1/inbound/delete` | adm | 已查；F01 修复及回执族复扫 |
| R `/api/v1/inbound/external/update` | adm | 已查；F01 修复及回执族复扫 |
| R `/api/v1/inbound/import` | adm | 已查；F01 修复及回执族复扫 |
| R `/api/v1/inbound/import/preview` | adm | 已查、无发现 |
| R `/api/v1/inbound/list` | adm | 已查、无发现 |
| R `/api/v1/inbound/probe` | adm | 已查、无发现 |
| R `/api/v1/inbound/regenerate` | adm | 已查；F01 修复及回执族复扫 |
| R `/api/v1/inbound/relay/create` | adm | 已查、无发现 |
| R `/api/v1/inbound/relay/delete` | adm | 已查、无发现 |
| R `/api/v1/inbound/relay/list` | adm | 已查、无发现 |
| R `/api/v1/inbound/relay/probe` | adm | 已查、无发现 |
| R `/api/v1/inbound/reset-traffic` | adm | 已查、无发现 |
| R `/api/v1/inbound/share` | adm | 已查、无发现 |
| R `/api/v1/inbound/split` | adm | 已查；F01 修复及回执族复扫 |
| R `/api/v1/inbound/toggle` | adm | 已查；F01 修复及回执族复扫 |
| R `/api/v1/inbound/update` | adm | 已查；F01 修复及回执族复扫 |
| R `/api/v1/kernel/capabilities` | adm | 已查、无发现 |
| R `/api/v1/kernel/control` | adm | 已查；F01 修复及回执族复扫 |
| R `/api/v1/kernel/install` | adm | 已查；F01 修复及回执族复扫 |
| R `/api/v1/kernel/list` | adm | 已查、无发现 |
| R `/api/v1/kernel/logs` | adm | 已查、无发现 |
| R `/api/v1/kernel/versions` | adm | 已查、无发现 |
| R `/api/v1/monitor/permission/assign` | adm | 已查、无发现 |
| R `/api/v1/monitor/permission/list` | adm | 已查、无发现 |
| R `/api/v1/monitor/permission/remove` | adm | 已查、无发现 |
| R `/api/v1/node/batch-delete` | adm | 已查、无发现 |
| R `/api/v1/node/batch-set-group` | adm | 已查、无发现 |
| R `/api/v1/node/batch-upgrade` | adm | 已查、无发现 |
| R `/api/v1/node/check-status` | adm | 已查、无发现 |
| R `/api/v1/node/connlog` | adm | 已查、无发现 |
| R `/api/v1/node/connlog-readiness` | adm | 已查、无发现 |
| R `/api/v1/node/connlog-repush` | adm | 已查、无发现 |
| R `/api/v1/node/create` | adm | 已查、无发现 |
| R `/api/v1/node/delete` | adm | 已查、无发现 |
| R `/api/v1/node/dismiss-expiry-reminder` | adm | 已查、无发现 |
| R `/api/v1/node/group/create` | adm | 已查、无发现 |
| R `/api/v1/node/group/delete` | adm | 已查、无发现 |
| R `/api/v1/node/group/rename` | adm | 已查、无发现 |
| R `/api/v1/node/install` | adm | 已查、无发现 |
| R `/api/v1/node/latency/history` | adm | 已查、无发现 |
| R `/api/v1/node/latency/probe` | adm | 已查、无发现 |
| R `/api/v1/node/latency/targets` | adm | 已查、无发现 |
| R `/api/v1/node/list` | adm | 已查；F14 修复；F09–F12 归 batch-1 |
| R `/api/v1/node/nftables/clear` | adm | 已查、无发现 |
| R `/api/v1/node/nftables/pending-deletes` | adm | 已查、无发现 |
| R `/api/v1/node/nftables/reconcile` | adm | 已查、无发现 |
| R `/api/v1/node/nftables/test` | adm | 已查、无发现 |
| R `/api/v1/node/releases` | adm | 已查、无发现 |
| R `/api/v1/node/restart-schedule` | adm | 已查、无发现 |
| R `/api/v1/node/restart` | adm | 已查、无发现 |
| R `/api/v1/node/batch-restart` | adm | 已查、无发现 |
| R `/api/v1/node/rotate-secret` | adm | 已查、无发现 |
| R `/api/v1/node/rollback` | adm | 已查、无发现 |
| R `/api/v1/node/route` | adm | 已查、无发现 |
| R `/api/v1/node/route/probe` | adm | 已查、无发现 |
| R `/api/v1/node/swap-info` | adm | 已查、无发现 |
| R `/api/v1/node/swap-set` | adm | 已查、无发现 |
| R `/api/v1/node/traffic/month` | adm | 已查、无发现 |
| R `/api/v1/node/traffic/dropped` | adm | 已查、无发现 |
| R `/api/v1/node/tune` | adm | 已查、无发现 |
| R `/api/v1/node/update` | adm | 已查、无发现 |
| R `/api/v1/node/update-order` | adm | 已查、无发现 |
| R `/api/v1/node/upgrade` | adm | 已查、无发现 |
| R `/api/v1/node/upgrade-verification/clear` | adm | 已查、无发现 |
| R `/api/v1/notify/test` | adm | 已查、无发现；N01 在定时提醒/机器人查询链 |
| R `/api/v1/notify/health` | adm | 已查、无发现 |
| R `/api/v1/speed-limit/create` | adm | 已查、无发现 |
| R `/api/v1/speed-limit/delete` | adm | 已查、无发现 |
| R `/api/v1/speed-limit/list` | adm | 已查、无发现 |
| R `/api/v1/speed-limit/update` | adm | 已查、无发现 |
| R `/api/v1/subscription/delete` | adm | 已查；F01 修复及回执族复扫 |
| R `/api/v1/subscription/list` | adm | 已查、无发现 |
| R `/api/v1/subscription/preview` | adm | 已查、无发现 |
| R `/api/v1/subscription/reset` | adm | 已查；F01 修复及回执族复扫 |
| R `/api/v1/subscription/reset-traffic` | adm | 已查、无发现 |
| R `/api/v1/subscription/save` | adm | 已查；F01 修复及回执族复扫 |
| R `/api/v1/subscription/source/delete` | adm | 已查、无发现 |
| R `/api/v1/subscription/source/list` | adm | 已查、无发现 |
| R `/api/v1/subscription/source/refresh` | adm | 已查、无发现 |
| R `/api/v1/subscription/source/save` | adm | 已查、无发现 |
| R `/api/v1/subscription/template/catalog` | adm | 已查、无发现 |
| R `/api/v1/subscription/template/check` | adm | 已查、无发现 |
| R `/api/v1/subscription/template/delete` | adm | 已查、无发现 |
| R `/api/v1/subscription/template/list` | adm | 已查、无发现 |
| R `/api/v1/subscription/template/refresh` | adm | 已查、无发现 |
| R `/api/v1/subscription/template/save` | adm | 已查、无发现 |
| R `/api/v1/subscription/traffic` | adm | 已查、无发现 |
| R `/api/v1/system/check-updates` | adm | 已查；F02 回执分层 |
| R `/api/v1/system/gh-cache/purge` | adm | 已查、无发现 |
| R `/api/v1/system/storage` | adm | 已查、无发现 |
| R `/api/v1/system/upgrade` | adm | 已查；F02 回执分层 |
| R `/api/v1/system/upgrade/status` | adm | 已查；F02 回执分层 |
| R `/api/v1/system/version` | adm | 已查；F02 回执分层 |
| R `/api/v1/tunnel/batch-delete` | adm | 已查、无发现 |
| R `/api/v1/tunnel/batch-delete-preview` | adm | 已查、无发现 |
| R `/api/v1/tunnel/batch-delete-with-forwards` | adm | 已查、无发现 |
| R `/api/v1/tunnel/batch-redeploy` | adm | 已查、无发现 |
| R `/api/v1/tunnel/create` | adm | 已查、无发现 |
| R `/api/v1/tunnel/delete` | adm | 已查、无发现 |
| R `/api/v1/tunnel/delete-preview` | adm | 已查、无发现 |
| R `/api/v1/tunnel/delete-with-forwards` | adm | 已查、无发现 |
| R `/api/v1/tunnel/diagnose` | adm | 已查、无发现 |
| R `/api/v1/tunnel/diagnose/stream` | adm | 已查、无发现 |
| R `/api/v1/tunnel/get` | adm | 已查、无发现 |
| R `/api/v1/tunnel/list` | adm | 已查、无发现 |
| R `/api/v1/tunnel/update` | adm | 已查、无发现 |
| R `/api/v1/tunnel/update-order` | adm | 已查、无发现 |
| R `/api/v1/tunnel/user/assign` | adm | 已查、无发现 |
| R `/api/v1/tunnel/user/batch-assign` | adm | 已查、无发现 |
| R `/api/v1/tunnel/user/list` | adm | 已查、无发现 |
| R `/api/v1/tunnel/user/remove` | adm | 已查、无发现 |
| R `/api/v1/tunnel/user/update` | adm | 已查、无发现 |
| R `/api/v1/user/create` | adm | 已查、无发现 |
| R `/api/v1/user/delete` | adm | 已查、无发现 |
| R `/api/v1/user/list` | adm | 已查、无发现 |
| R `/api/v1/user/quota/reset` | adm | 已查、无发现 |
| R `/api/v1/user/reset` | adm | 已查、无发现 |
| R `/api/v1/user/update` | adm | 已查、无发现 |
| R `/api/v1/user-inbound/list` | adm | 已查、无发现 |
| R `/api/v1/user-inbound/set` | adm | 已查、无发现 |
| R `/api/v1/user-subscription/list` | adm | 已查、无发现 |
| R `/api/v1/user-subscription/set` | adm | 已查、无发现 |
| R `/api/v1/monitor/nodes` | admH | 已查、无发现 |
| R `/api/v1/monitor/nodes/` | admH | 已查、无发现 |
| R `/api/v1/monitor/services` | admH | 已查、无发现 |
| R `/api/v1/monitor/services/` | admH | 已查、无发现 |
| R `/api/v1/monitor/services/create` | admH | 已查、无发现 |
| R `/api/v1/monitor/services/delete` | admH | 已查、无发现 |
| R `/api/v1/monitor/services/latest-results` | admH | 已查、无发现 |
| R `/api/v1/monitor/services/limits` | admH | 已查、无发现 |
| R `/api/v1/monitor/services/run` | admH | 已查、无发现 |
| R `/api/v1/monitor/services/update` | admH | 已查、无发现 |
| R `/api/v1/forward/force-delete` | admH | 已查、无发现 |
| R `/api/v1/config/list` | usr | 已查、无发现 |
| R `/api/v1/forward/batch-change-tunnel` | usr | 已查、无发现 |
| R `/api/v1/forward/batch-delete` | usr | 已查、无发现 |
| R `/api/v1/forward/batch-pause` | usr | 已查、无发现 |
| R `/api/v1/forward/batch-redeploy` | usr | 已查、无发现 |
| R `/api/v1/forward/batch-resume` | usr | 已查、无发现 |
| R `/api/v1/forward/create` | usr | 已查、无发现 |
| R `/api/v1/forward/delete` | usr | 已查；F01 修复及回执族复扫 |
| R `/api/v1/forward/diagnose` | usr | 已查、无发现 |
| R `/api/v1/forward/diagnose/stream` | usr | 已查、无发现 |
| R `/api/v1/forward/list` | usr | 已查、无发现 |
| R `/api/v1/forward/pause` | usr | 已查；F01 修复及回执族复扫 |
| R `/api/v1/forward/reset-flow` | usr | 已查、无发现 |
| R `/api/v1/forward/resume` | usr | 已查；F01 修复及回执族复扫 |
| R `/api/v1/forward/update` | usr | 已查；F01 修复及回执族复扫 |
| R `/api/v1/forward/update-order` | usr | 已查、无发现 |
| R `/api/v1/inbound/sub/info` | usr | 已查、无发现 |
| R `/api/v1/monitor/access` | usr | 已查、无发现 |
| R `/api/v1/monitor/tunnels` | usr | 已查、无发现 |
| R `/api/v1/monitor/tunnels/` | usr | 已查、无发现 |
| R `/api/v1/monitor/tunnels/quality` | usr | 已查、无发现 |
| R `/api/v1/tunnel/user/tunnel` | usr | 已查、无发现 |
| R `/api/v1/user/package` | usr | 已查、无发现 |
| R `/api/v1/user/subscription/traffic` | usr | 已查、无发现 |
| R `/api/v1/user/updatePassword` | usr | 已查、无发现 |
| R `/api/v1/user/logout` | usr | 已查、无发现 |
| R `/api/v1/system-info/ticket` | usr | 已查、无发现 |
| R `/api/v1/user/passkey/list` | usr | 已查、无发现 |
| R `/api/v1/user/passkey/delete` | usr | 已查、无发现 |
| R `/api/v1/user/passkey/register/begin` | usr | 已查、无发现 |
| R `/api/v1/user/passkey/register/finish` | usr | 已查、无发现 |
| R `/api/v1/user-inbound/mine` | usr | 已查、无发现 |
| R `/api/v1/user-subscription/mine` | usr | 已查、无发现 |
| R `/api/v1/user/quota/mine` | usr | 已查、无发现 |

### vite-frontend/src/pages

| 项目 | 修复后复核 |
|---|---|
| P `change-password.tsx` | 已查、无发现 |
| P `config.tsx` | 已查、无发现 |
| P `dashboard.tsx` | 已查、无发现 |
| P `forward.tsx` | 已查、无发现 |
| P `inbound.tsx` | 已查、无发现 |
| P `index.tsx` | 已查、无发现 |
| P `limit.tsx` | 已查、无发现 |
| P `monitor.tsx` | 已查、无发现 |
| P `my-subscription.tsx` | 已查、无发现 |
| P `node-hub.tsx` | 已查、无发现 |
| P `node.tsx` | 已查、无发现 |
| P `profile.tsx` | 已查、无发现 |
| P `relay.tsx` | 已查、无发现 |
| P `subscription.tsx` | 已查、无发现 |
| P `tunnel.tsx` | 已查、无发现 |
| P `user-hub.tsx` | 已查、无发现 |
| P `user.tsx` | 已查、无发现 |

### vite-frontend/src/layouts

| 项目 | 修复后复核 |
|---|---|
| L `admin.tsx` | 已查、无发现 |
| L `default.tsx` | 已查、无发现 |
| L `h5-simple.tsx` | 已查、无发现 |
| L `h5.tsx` | 已查、无发现 |

### go-backend/internal/http/handler

| 项目 | 修复后复核 |
|---|---|
| H `add_service_guard.go` | 已查、无发现 |
| H `agent_image_digest.go` | 已查、无发现 |
| H `backup_import_repush.go` | 已查、无发现 |
| H `config_access.go` | 已查、无发现 |
| H `connlog.go` | 已查、无发现 |
| H `connlog_mark.go` | 已查、无发现 |
| H `connlog_marks.go` | 已查；F01 |
| H `connlog_readiness.go` | 已查、无发现 |
| H `control_plane.go` | 已查；F01 |
| H `diagnosis_stream.go` | 已查、无发现 |
| H `dns_budget.go` | 已查、无发现 |
| H `flow_auth_fail_limit.go` | 已查、无发现 |
| H `flow_ownership.go` | 已查、无发现 |
| H `flow_policy.go` | 已查、无发现 |
| H `flow_upload_batch.go` | 已查、无发现 |
| H `flow_upload_v2.go` | 已查、无发现 |
| H `forward_target_policy.go` | 已查；F01 |
| H `gh_mirror.go` | 已查、无发现 |
| H `github_routes.go` | 已查、无发现 |
| H `github_token.go` | 已查、无发现 |
| H `handler.go` | 已查；F01 |
| H `idempotency.go` | 已查、无发现 |
| H `import_auto_backup.go` | 已查、无发现 |
| H `jobs.go` | 已查；F15 |
| H `kcp_tuning.go` | 已查、无发现 |
| H `kernel.go` | 已查；F01；既有 F09/F10/V01 留所属批次 |
| H `kernel_chain.go` | 已查；F01 |
| H `kernel_egress.go` | 已查、无发现 |
| H `kernel_external.go` | 已查；F01 |
| H `kernel_probe.go` | 已查、无发现 |
| H `kernel_protect.go` | 已查；F01 |
| H `kernel_relay.go` | 已查、无发现 |
| H `kernel_share_address.go` | 已查、无发现 |
| H `login_rate_limit.go` | 已查、无发现 |
| H `monitoring.go` | 已查、无发现 |
| H `mutations.go` | 已查；F01 |
| H `nft_blocked_sweep.go` | 已查、无发现 |
| H `nftables_reconcile_guard.go` | 已查、无发现 |
| H `nftables_runtime.go` | 已查、无发现 |
| H `nftables_serialized_manager.go` | 已查、无发现 |
| H `nftables_traffic.go` | 已查、无发现 |
| H `node_collect_health.go` | 已查；F14 |
| H `node_delete_uninstall.go` | 已查、无发现 |
| H `node_display_group.go` | 已查、无发现 |
| H `node_latency.go` | 已查、无发现 |
| H `node_latency_history.go` | 已查、无发现 |
| H `node_ping_slots.go` | 已查、无发现 |
| H `node_reconnect_probe.go` | 已查、无发现 |
| H `node_restart.go` | 已查、无发现 |
| H `node_route.go` | 已查、无发现 |
| H `node_secret_header.go` | 已查、无发现 |
| H `node_status_reconcile.go` | 已查、无发现 |
| H `node_swap.go` | 已查、无发现 |
| H `node_traffic.go` | 已查、无发现 |
| H `node_tune.go` | 已查、无发现 |
| H `notify.go` | 已查、无发现 |
| H `notify_bot.go` | 已查；N01（F15 同族） |
| H `notify_reports.go` | 已查；N01（F15 同族） |
| H `panel_disk.go` | 已查、无发现 |
| H `passkey.go` | 已查、无发现 |
| H `port_live_probe.go` | 已查、无发现 |
| H `realm.go` | 已查；F01 |
| H `relay_latency.go` | 已查、无发现 |
| H `remote_source.go` | 已查、无发现 |
| H `resource_alert.go` | 已查、无发现 |
| H `secure_fetch.go` | 已查、无发现 |
| H `security_utils.go` | 已查、无发现 |
| H `state_sweep.go` | 已查、无发现 |
| H `storage.go` | 已查、无发现 |
| H `subscription.go` | 已查、无发现 |
| H `subscription_capability.go` | 已查、无发现 |
| H `subscription_front.go` | 已查、无发现 |
| H `subscription_metering.go` | 已查、无发现 |
| H `subscription_template.go` | 已查、无发现 |
| H `subscription_traffic.go` | 已查、无发现 |
| H `system_upgrade.go` | 已查；F02 |
| H `traffic_limit.go` | 已查、无发现 |
| H `tunnel_best_exit.go` | 已查、无发现 |
| H `tunnel_best_exit_display.go` | 已查、无发现 |
| H `tunnel_delete_resolution.go` | 已查、无发现 |
| H `tunnel_metrics_ingestion.go` | 已查、无发现 |
| H `tunnel_probe_target.go` | 已查、无发现 |
| H `tunnel_quality_prober.go` | 已查、无发现 |
| H `tunnel_tls.go` | 已查、无发现 |
| H `upgrade.go` | 已查、无发现 |
| H `upgrade_verify.go` | 已查、无发现 |
| H `user_inbound.go` | 已查、无发现 |
| H `user_quota.go` | 已查、无发现 |
| H `user_subscription.go` | 已查、无发现 |
| H `write_deadline.go` | 已查、无发现 |

### go-backend/internal/kernel

| 项目 | 修复后复核 |
|---|---|
| KB `capabilities.go` | 已查、无发现 |
| KB `chain.go` | 已查、无发现 |
| KB `chain_strategy.go` | 已查、无发现 |
| KB `credentials.go` | 已查、无发现 |
| KB `egress.go` | 已查、无发现 |
| KB `egress_xray.go` | 已查、无发现 |
| KB `forward_strategy.go` | 已查、无发现 |
| KB `import.go` | 已查、无发现 |
| KB `model.go` | 已查、无发现 |
| KB `private_ranges.go` | 已查、无发现 |
| KB `proxy.go` | 已查、无发现 |
| KB `proxy_parse.go` | 已查；F16/V02 归 batch-1，未重复修改 |
| KB `proxy_produce.go` | 已查、无发现 |
| KB `realm.go` | 已查、无发现 |
| KB `render.go` | 已查、无发现 |
| KB `render_mieru.go` | 已查、无发现 |
| KB `render_singbox.go` | 已查、无发现 |
| KB `render_xray.go` | 已查、无发现 |
| KB `share.go` | 已查、无发现 |
| KB `share_clients.go` | 已查、无发现 |
| KB `split.go` | 已查、无发现 |
| KB `sub_chain.go` | 已查、无发现 |
| KB `sub_count.go` | 已查、无发现 |
| KB `sub_notice.go` | 已查、无发现 |
| KB `sub_options.go` | 已查、无发现 |
| KB `sub_rules.go` | 已查、无发现 |
| KB `sub_template.go` | 已查、无发现 |
| KB `sub_template_builder.go` | 已查、无发现 |
| KB `sub_template_service_groups.go` | 已查、无发现 |
| KB `users.go` | 已查、无发现 |
| KB `vless_encryption.go` | 已查、无发现 |
| KB `yaml.go` | 已查、无发现 |

### go-gost/x/kernel

| 项目 | 修复后复核 |
|---|---|
| KA `clashapi.go` | 已查、无发现 |
| KA `connlog.go` | 已查、无发现 |
| KA `coredump.go` | 已查、无发现 |
| KA `geodata.go` | 已查、无发现 |
| KA `install.go` | 已查、无发现 |
| KA `manager.go` | 已查、无发现 |
| KA `manager_workers.go` | 已查、无发现 |
| KA `nft.go` | 已查、无发现 |
| KA `nft_install.go` | 已查、无发现 |
| KA `panel_route.go` | 已查、无发现 |
| KA `process.go` | 已查、无发现 |
| KA `rulesets.go` | 已查、无发现 |
| KA `sockkill.go` | 已查、无发现 |
| KA `sys_linux.go` | 已查、无发现 |
| KA `sys_other.go` | 已查、无发现 |
| KA `sys_windows.go` | 已查、无发现 |
| KA `types.go` | 已查、无发现 |
| KA `xrayusers.go` | 已查、无发现 |

### 生命周期（C：全部函数定义位置）

以下为定义位置普查，含嵌套回滚函数与 OpenRC 服务模板内的 `depend()`；模板位置也逐条保留，避免把文本当作 Bash 运行期函数。

| 项目 | 行 | 修复后复核 |
|---|---:|---|
| C `install.sh:apk_with_proxy_retry` | 30 | 已查、无新发现；F03 保留既有批次归属 |
| C `install.sh:gh_curl` | 112 | 已查、无新发现；F03 保留既有批次归属 |
| C `install.sh:github_api_release_json` | 121 | 已查、无新发现；F03 保留既有批次归属 |
| C `install.sh:github_api_asset_id` | 138 | 已查、无新发现；F03 保留既有批次归属 |
| C `install.sh:api_fetch_release_sha256` | 152 | 已查、无新发现；F03 保留既有批次归属 |
| C `install.sh:github_download_failure_hint` | 167 | 已查、无新发现；F03 保留既有批次归属 |
| C `install.sh:get_architecture` | 175 | 已查、无新发现；F03 保留既有批次归属 |
| C `install.sh:ensure_alpine_runtime_dependencies` | 303 | 已查、无新发现；F03 保留既有批次归属 |
| C `install.sh:ensure_small_host_swap` | 364 | 已查、无新发现；F03 保留既有批次归属 |
| C `install.sh:swap_step_abort` | 431 | 已查、无新发现；F03 保留既有批次归属 |
| C `install.sh:route_mode` | 528 | 已查、无新发现；F03 保留既有批次归属 |
| C `install.sh:normalize_proxy_prefix` | 547 | 已查、无新发现；F03 保留既有批次归属 |
| C `install.sh:derive_panel_prefix` | 567 | 已查、无新发现；F03 保留既有批次归属 |
| C `install.sh:route_url` | 590 | 已查、无新发现；F03 保留既有批次归属 |
| C `install.sh:release_tag_pattern` | 607 | 已查、无新发现；F03 保留既有批次归属 |
| C `install.sh:probe_route` | 614 | 已查、无新发现；F03 保留既有批次归属 |
| C `install.sh:rank_proxy_routes` | 643 | 已查、无新发现；F03 保留既有批次归属 |
| C `install.sh:direct_latency_within_gate` | 675 | 已查、无新发现；F03 保留既有批次归属 |
| C `install.sh:probe_panel_throughput` | 698 | 已查、无新发现；F03 保留既有批次归属 |
| C `install.sh:routes_insert_ranked_member` | 728 | 已查、无新发现；F03 保留既有批次归属 |
| C `install.sh:routes_insert_slow_direct` | 751 | 已查、无新发现；F03 保留既有批次归属 |
| C `install.sh:ensure_download_routes` | 760 | 已查、无新发现；F03 保留既有批次归属 |
| C `install.sh:extend_download_routes` | 833 | 已查、无新发现；F03 保留既有批次归属 |
| C `install.sh:latest_tag_pattern` | 859 | 已查、无新发现；F03 保留既有批次归属 |
| C `install.sh:fetch_latest_tag_from_route` | 870 | 已查、无新发现；F03 保留既有批次归属 |
| C `install.sh:latest_source_is_trusted` | 892 | 已查、无新发现；F03 保留既有批次归属 |
| C `install.sh:corroborate_latest_tag` | 916 | 已查、无新发现；F03 保留既有批次归属 |
| C `install.sh:resolve_latest_release_tag` | 965 | 已查、无新发现；F03 保留既有批次归属 |
| C `install.sh:version_value_format_ok` | 1041 | 已查、无新发现；F03 保留既有批次归属 |
| C `install.sh:resolve_version` | 1057 | 已查、无新发现；F03 保留既有批次归属 |
| C `install.sh:build_download_url` | 1093 | 已查、无新发现；F03 保留既有批次归属 |
| C `install.sh:corroborate_binary_anchor` | 1131 | 已查、无新发现；F03 保留既有批次归属 |
| C `install.sh:verify_binary_against_expected` | 1200 | 已查、无新发现；F03 保留既有批次归属 |
| C `install.sh:verify_downloaded_binary` | 1226 | 已查、无新发现；F03 保留既有批次归属 |
| C `install.sh:download_agent_binary_via_api` | 1288 | 已查、无新发现；F03 保留既有批次归属 |
| C `install.sh:download_agent_binary` | 1345 | 已查、无新发现；F03 保留既有批次归属 |
| C `install.sh:ensure_download_url_initialized` | 1405 | 已查、无新发现；F03 保留既有批次归属 |
| C `install.sh:show_menu` | 1424 | 已查、无新发现；F03 保留既有批次归属 |
| C `install.sh:ovo_script_file_is_self` | 1451 | 已查、无新发现；F03 保留既有批次归属 |
| C `install.sh:delete_self` | 1461 | 已查、无新发现；F03 保留既有批次归属 |
| C `install.sh:attempt_install_tcpkill` | 1501 | 已查、无新发现；F03 保留既有批次归属 |
| C `install.sh:verify_tcpkill_available` | 1571 | 已查、无新发现；F03 保留既有批次归属 |
| C `install.sh:check_and_install_tcpkill` | 1582 | 已查、无新发现；F03 保留既有批次归属 |
| C `install.sh:json_escape` | 1591 | 已查、无新发现；F03 保留既有批次归属 |
| C `install.sh:json_unescape` | 1626 | 已查、无新发现；F03 保留既有批次归属 |
| C `install.sh:agent_config_addr` | 1665 | 已查、无新发现；F03 保留既有批次归属 |
| C `install.sh:agent_config_protocol_count` | 1681 | 已查、无新发现；F03 保留既有批次归属 |
| C `install.sh:agent_dir_has_agent` | 1693 | 已查、无新发现；F03 保留既有批次归属 |
| C `install.sh:guard_agent_dir_ownership` | 1707 | 已查、无新发现；F03 保留既有批次归属 |
| C `install.sh:guard_agent_dir_ownership_menu` | 1753 | 已查、无新发现；F03 保留既有批次归属 |
| C `install.sh:guard_agent_reinstall_conflict` | 1793 | 已查、无新发现；F03 保留既有批次归属 |
| C `install.sh:write_ovo_agent_config` | 1824 | 已查、无新发现；F03 保留既有批次归属 |
| C `install.sh:ensure_service_manager` | 1862 | 已查、无新发现；F03 保留既有批次归属 |
| C `install.sh:ovo_agent_service_exists` | 1893 | 已查、无新发现；F03 保留既有批次归属 |
| C `install.sh:stop_ovo_agent_service` | 1907 | 已查、无新发现；F03 保留既有批次归属 |
| C `install.sh:disable_ovo_agent_service` | 1920 | 已查、无新发现；F03 保留既有批次归属 |
| C `install.sh:agent_memory_limits` | 1946 | 已查、无新发现；F03 保留既有批次归属 |
| C `install.sh:write_ovo_agent_service` | 1967 | 已查、无新发现；F03 保留既有批次归属 |
| C `install.sh:depend` | 2042 | 已查、无新发现；F03 保留既有批次归属 |
| C `install.sh:enable_and_start_ovo_agent_service` | 2056 | 已查、无新发现；F03 保留既有批次归属 |
| C `install.sh:start_ovo_agent_service` | 2076 | 已查、无新发现；F03 保留既有批次归属 |
| C `install.sh:ovo_agent_service_is_active` | 2092 | 已查、无新发现；F03 保留既有批次归属 |
| C `install.sh:ovo_agent_service_status` | 2105 | 已查、无新发现；F03 保留既有批次归属 |
| C `install.sh:ovo_agent_main_pid` | 2118 | 已查、无新发现；F03 保留既有批次归属 |
| C `install.sh:ovo_agent_health_ok` | 2136 | 已查、无新发现；F03 保留既有批次归属 |
| C `install.sh:write_ovo_agent_logrotate_config` | 2158 | 已查、无新发现；F03 保留既有批次归属 |
| C `install.sh:remove_ovo_agent_service` | 2179 | 已查、无新发现；F03 保留既有批次归属 |
| C `install.sh:ovo_agent_service_status_hint` | 2198 | 已查、无新发现；F03 保留既有批次归属 |
| C `install.sh:legacy_flux_agent_service_exists` | 2215 | 已查、无新发现；F03 保留既有批次归属 |
| C `install.sh:stop_legacy_flux_agent_service` | 2229 | 已查、无新发现；F03 保留既有批次归属 |
| C `install.sh:disable_legacy_flux_agent_service` | 2242 | 已查、无新发现；F03 保留既有批次归属 |
| C `install.sh:remove_legacy_flux_agent_service` | 2255 | 已查、无新发现；F03 保留既有批次归属 |
| C `install.sh:legacy_flux_agent_service_file_path` | 2273 | 已查、无新发现；F03 保留既有批次归属 |
| C `install.sh:write_legacy_flux_agent_service` | 2292 | 已查、无新发现；F03 保留既有批次归属 |
| C `install.sh:depend` | 2331 | 已查、无新发现；F03 保留既有批次归属 |
| C `install.sh:enable_and_start_legacy_flux_agent_service` | 2340 | 已查、无新发现；F03 保留既有批次归属 |
| C `install.sh:legacy_flux_agent_service_is_active` | 2358 | 已查、无新发现；F03 保留既有批次归属 |
| C `install.sh:legacy_flux_agent_main_pid` | 2371 | 已查、无新发现；F03 保留既有批次归属 |
| C `install.sh:legacy_flux_agent_health_ok` | 2387 | 已查、无新发现；F03 保留既有批次归属 |
| C `install.sh:legacy_flux_agent_service_status_hint` | 2405 | 已查、无新发现；F03 保留既有批次归属 |
| C `install.sh:migrate_legacy_agent_install` | 2434 | 已查、无新发现；F03 保留既有批次归属 |
| C `install.sh:rollback_legacy_agent_migration` | 2468 | 已查、无新发现；F03 保留既有批次归属 |
| C `install.sh:legacy_gost_matched_service_files` | 2560 | 已查、无新发现；F03 保留既有批次归属 |
| C `install.sh:legacy_gost_footprint_present` | 2580 | 已查、无新发现；F03 保留既有批次归属 |
| C `install.sh:legacy_gost_cleanup_ownership_confirmed` | 2594 | 已查、无新发现；F03 保留既有批次归属 |
| C `install.sh:cleanup_legacy_gost_installation` | 2624 | 已查、无新发现；F03 保留既有批次归属 |
| C `install.sh:get_config_params` | 2690 | 已查、无新发现；F03 保留既有批次归属 |
| C `install.sh:rollback_install_replaced_agent` | 2774 | 已查、无新发现；F03 保留既有批次归属 |
| C `install.sh:legacy_flmx_agent_service_exists` | 2808 | 已查、无新发现；F03 保留既有批次归属 |
| C `install.sh:stop_legacy_flmx_agent_service` | 2823 | 已查、无新发现；F03 保留既有批次归属 |
| C `install.sh:disable_legacy_flmx_agent_service` | 2837 | 已查、无新发现；F03 保留既有批次归属 |
| C `install.sh:remove_legacy_flmx_agent_service` | 2851 | 已查、无新发现；F03 保留既有批次归属 |
| C `install.sh:legacy_flmx_agent_service_file_path` | 2867 | 已查、无新发现；F03 保留既有批次归属 |
| C `install.sh:write_legacy_flmx_agent_service` | 2877 | 已查、无新发现；F03 保留既有批次归属 |
| C `install.sh:depend` | 2952 | 已查、无新发现；F03 保留既有批次归属 |
| C `install.sh:enable_and_start_legacy_flmx_agent_service` | 2967 | 已查、无新发现；F03 保留既有批次归属 |
| C `install.sh:legacy_flmx_agent_service_is_active` | 2986 | 已查、无新发现；F03 保留既有批次归属 |
| C `install.sh:legacy_flmx_agent_main_pid` | 3000 | 已查、无新发现；F03 保留既有批次归属 |
| C `install.sh:legacy_flmx_agent_health_ok` | 3016 | 已查、无新发现；F03 保留既有批次归属 |
| C `install.sh:legacy_flmx_agent_service_status_hint` | 3035 | 已查、无新发现；F03 保留既有批次归属 |
| C `install.sh:migrate_legacy_flmx_agent_install` | 3049 | 已查、无新发现；F03 保留既有批次归属 |
| C `install.sh:rollback_legacy_flmx_agent_migration` | 3083 | 已查、无新发现；F03 保留既有批次归属 |
| C `install.sh:write_legacy_flmx_agent_logrotate_config` | 3171 | 已查、无新发现；F03 保留既有批次归属 |
| C `install.sh:install_ovo_agent` | 3193 | 已查、无新发现；F03 保留既有批次归属 |
| C `install.sh:panel_version_cmp` | 3449 | 已查、无新发现；F03 保留既有批次归属 |
| C `install.sh:panel_version_gate_cmp` | 3488 | 已查、无新发现；F03 保留既有批次归属 |
| C `install.sh:extract_leading_semver` | 3514 | 已查、无新发现；F03 保留既有批次归属 |
| C `install.sh:ovo_agent_installed_version` | 3533 | 已查、无新发现；F03 保留既有批次归属 |
| C `install.sh:update_ovo_agent` | 3541 | 已查、无新发现；F03 保留既有批次归属 |
| C `install.sh:rollback_ovo_agent` | 3705 | 已查、无新发现；F03 保留既有批次归属 |
| C `install.sh:ovo_agent_uninstall_write_sysctl_value` | 3729 | 已查、无新发现；F03 保留既有批次归属 |
| C `install.sh:ovo_agent_uninstall_write_tuning_defaults` | 3738 | 已查、无新发现；F03 保留既有批次归属 |
| C `install.sh:uninstall_ovo_agent_host_cleanup` | 3790 | 已查、无新发现；F03 保留既有批次归属 |
| C `install.sh:configured_kernel_dir_for` | 4068 | 已查、无新发现；F03 保留既有批次归属 |
| C `install.sh:configured_kernel_dir` | 4086 | 已查、无新发现；F03 保留既有批次归属 |
| C `install.sh:resolve_custom_kernel_dir` | 4104 | 已查、无新发现；F03 保留既有批次归属 |
| C `install.sh:remove_ovo_agent_log_files` | 4154 | 已查、无新发现；F03 保留既有批次归属 |
| C `install.sh:uninstall_ovo_agent` | 4190 | 已查、无新发现；F03 保留既有批次归属 |
| C `install.sh:require_root_privileges` | 4350 | 已查、无新发现；F03 保留既有批次归属 |
| C `install.sh:acquire_install_lock` | 4370 | 已查、无新发现；F03 保留既有批次归属 |
| C `install.sh:release_install_lock` | 4407 | 已查、无新发现；F03 保留既有批次归属 |
| C `install.sh:main` | 4415 | 已查、无新发现；F03 保留既有批次归属 |
| C `panel_install.sh:gh_curl` | 32 | 已查、无新发现；F03 保留既有批次归属 |
| C `panel_install.sh:github_api_release_json` | 41 | 已查、无新发现；F03 保留既有批次归属 |
| C `panel_install.sh:github_api_asset_id` | 78 | 已查、无新发现；F03 保留既有批次归属 |
| C `panel_install.sh:api_fetch_sha256_for_url` | 94 | 已查、无新发现；F03 保留既有批次归属 |
| C `panel_install.sh:github_download_failure_hint` | 131 | 已查、无新发现；F03 保留既有批次归属 |
| C `panel_install.sh:self_update_check` | 170 | 已查、无新发现；F03 保留既有批次归属 |
| C `panel_install.sh:ensure_small_host_swap` | 341 | 已查、无新发现；F03 保留既有批次归属 |
| C `panel_install.sh:swap_step_abort` | 408 | 已查、无新发现；F03 保留既有批次归属 |
| C `panel_install.sh:route_mode` | 474 | 已查、无新发现；F03 保留既有批次归属 |
| C `panel_install.sh:normalize_proxy_prefix` | 493 | 已查、无新发现；F03 保留既有批次归属 |
| C `panel_install.sh:route_url` | 508 | 已查、无新发现；F03 保留既有批次归属 |
| C `panel_install.sh:release_tag_pattern` | 524 | 已查、无新发现；F03 保留既有批次归属 |
| C `panel_install.sh:probe_route` | 531 | 已查、无新发现；F03 保留既有批次归属 |
| C `panel_install.sh:rank_proxy_routes` | 560 | 已查、无新发现；F03 保留既有批次归属 |
| C `panel_install.sh:direct_latency_within_gate` | 590 | 已查、无新发现；F03 保留既有批次归属 |
| C `panel_install.sh:probe_throughput_rate_ok` | 599 | 已查、无新发现；F03 保留既有批次归属 |
| C `panel_install.sh:probe_route_throughput` | 617 | 已查、无新发现；F03 保留既有批次归属 |
| C `panel_install.sh:routes_insert_slow_direct` | 634 | 已查、无新发现；F03 保留既有批次归属 |
| C `panel_install.sh:ensure_download_routes` | 657 | 已查、无新发现；F03 保留既有批次归属 |
| C `panel_install.sh:extend_download_routes` | 707 | 已查、无新发现；F03 保留既有批次归属 |
| C `panel_install.sh:panel_budget_seconds` | 727 | 已查、无新发现；F03 保留既有批次归属 |
| C `panel_install.sh:resolve_latest_release_tag` | 742 | 已查、无新发现；F03 保留既有批次归属 |
| C `panel_install.sh:panel_validate_explicit_version` | 813 | 已查、无新发现；F03 保留既有批次归属 |
| C `panel_install.sh:panel_normalize_explicit_version` | 828 | 已查、无新发现；F03 保留既有批次归属 |
| C `panel_install.sh:resolve_version` | 836 | 已查、无新发现；F03 保留既有批次归属 |
| C `panel_install.sh:panel_version_cmp` | 872 | 已查、无新发现；F03 保留既有批次归属 |
| C `panel_install.sh:panel_version_gate_cmp` | 911 | 已查、无新发现；F03 保留既有批次归属 |
| C `panel_install.sh:set_compose_urls_by_version` | 930 | 已查、无新发现；F03 保留既有批次归属 |
| C `panel_install.sh:ensure_compose_urls_initialized` | 936 | 已查、无新发现；F03 保留既有批次归属 |
| C `panel_install.sh:get_docker_compose_url` | 948 | 已查、无新发现；F03 保留既有批次归属 |
| C `panel_install.sh:check_docker` | 961 | 已查、无新发现；F03 保留既有批次归属 |
| C `panel_install.sh:run_verified_installer_script` | 1019 | 已查、无新发现；F03 保留既有批次归属 |
| C `panel_install.sh:start_docker_daemon` | 1065 | 已查、无新发现；F03 保留既有批次归属 |
| C `panel_install.sh:install_docker` | 1075 | 已查、无新发现；F03 保留既有批次归属 |
| C `panel_install.sh:check_ipv6_support` | 1132 | 已查、无新发现；F03 保留既有批次归属 |
| C `panel_install.sh:configure_docker_ipv6` | 1151 | 已查、无新发现；F03 保留既有批次归属 |
| C `panel_install.sh:restart_docker_checked` | 1264 | 已查、无新发现；F03 保留既有批次归属 |
| C `panel_install.sh:docker_ipv6_usable` | 1279 | 已查、无新发现；F03 保留既有批次归属 |
| C `panel_install.sh:caddyfile_without_site` | 1292 | 已查、无新发现；F03 保留既有批次归属 |
| C `panel_install.sh:caddyfile_split_global_block` | 1369 | 已查、无新发现；F03 保留既有批次归属 |
| C `panel_install.sh:caddyfile_without_panel_port_blocks` | 1407 | 已查、无新发现；F03 保留既有批次归属 |
| C `panel_install.sh:uninstall_caddy_panel_blocks` | 1455 | 已查、无新发现；F03 保留既有批次归属 |
| C `panel_install.sh:panel_uninstall_frontend_port` | 1528 | 已查、无新发现；F03 保留既有批次归属 |
| C `panel_install.sh:caddy_menu_prereqs` | 1545 | 已查、无新发现；F03 保留既有批次归属 |
| C `panel_install.sh:caddy_install_prereqs` | 1555 | 已查、无新发现；F03 保留既有批次归属 |
| C `panel_install.sh:resolve_caddy_frontend_port` | 1586 | 已查、无新发现；F03 保留既有批次归属 |
| C `panel_install.sh:caddy_restore_backup` | 1635 | 已查、无新发现；F03 保留既有批次归属 |
| C `panel_install.sh:setup_domain_proxy` | 1648 | 已查、无新发现；F03 保留既有批次归属 |
| C `panel_install.sh:setup_subscription_front_domain` | 1941 | 已查、无新发现；F03 保留既有批次归属 |
| C `panel_install.sh:show_menu` | 2102 | 已查、无新发现；F03 保留既有批次归属 |
| C `panel_install.sh:generate_random` | 2117 | 已查、无新发现；F03 保留既有批次归属 |
| C `panel_install.sh:upsert_env_var` | 2133 | 已查、无新发现；F03 保留既有批次归属 |
| C `panel_install.sh:panel_persist_admin_password_to_env` | 2208 | 已查、无新发现；F03 保留既有批次归属 |
| C `panel_install.sh:parse_env_file_value` | 2235 | 已查、无新发现；F03 保留既有批次归属 |
| C `panel_install.sh:get_env_var` | 2289 | 已查、无新发现；F03 保留既有批次归属 |
| C `panel_install.sh:get_env_var_exact` | 2295 | 已查、无新发现；F03 保留既有批次归属 |
| C `panel_install.sh:panel_reject_env_dollar_values` | 2342 | 已查、无新发现；F03 保留既有批次归属 |
| C `panel_install.sh:get_env_var_raw` | 2364 | 已查、无新发现；F03 保留既有批次归属 |
| C `panel_install.sh:normalize_db_type` | 2404 | 已查、无新发现；F03 保留既有批次归属 |
| C `panel_install.sh:get_current_db_type` | 2415 | 已查、无新发现；F03 保留既有批次归属 |
| C `panel_install.sh:get_container_compose_label` | 2430 | 已查、无新发现；F03 保留既有批次归属 |
| C `panel_install.sh:panel_image_prefix` | 2445 | 已查、无新发现；F03 保留既有批次归属 |
| C `panel_install.sh:panel_image_ref_owned` | 2452 | 已查、无新发现；F03 保留既有批次归属 |
| C `panel_install.sh:is_own_panel_container` | 2466 | 已查、无新发现；F03 保留既有批次归属 |
| C `panel_install.sh:panel_container_belongs_to_deploy_dir` | 2475 | 已查、无新发现；F03 保留既有批次归属 |
| C `panel_install.sh:panel_compose_image_value` | 2484 | 已查、无新发现；F03 保留既有批次归属 |
| C `panel_install.sh:panel_compose_images` | 2504 | 已查、无新发现；F03 保留既有批次归属 |
| C `panel_install.sh:panel_compose_service_images` | 2517 | 已查、无新发现；F03 保留既有批次归属 |
| C `panel_install.sh:panel_compose_has_image_refs` | 2544 | 已查、无新发现；F03 保留既有批次归属 |
| C `panel_install.sh:panel_compose_references_own_image` | 2556 | 已查、无新发现；F03 保留既有批次归属 |
| C `panel_install.sh:panel_compose_references_only_foreign_images` | 2572 | 已查、无新发现；F03 保留既有批次归属 |
| C `panel_install.sh:panel_backend_name_is_known_ours` | 2586 | 已查、无新发现；F03 保留既有批次归属 |
| C `panel_install.sh:panel_backend_name_is_exclusive_ours` | 2597 | 已查、无新发现；F03 保留既有批次归属 |
| C `panel_install.sh:panel_instance_id` | 2608 | 已查、无新发现；F03 保留既有批次归属 |
| C `panel_install.sh:panel_instance_suffix` | 2626 | 已查、无新发现；F03 保留既有批次归属 |
| C `panel_install.sh:panel_instance_id_is_valid` | 2638 | 已查、无新发现；F03 保留既有批次归属 |
| C `panel_install.sh:panel_assert_instance_id_valid` | 2649 | 已查、无新发现；F03 保留既有批次归属 |
| C `panel_install.sh:is_own_panel_deploy_dir` | 2667 | 已查、无新发现；F03 保留既有批次归属 |
| C `panel_install.sh:is_foreign_panel_deploy_dir` | 2680 | 已查、无新发现；F03 保留既有批次归属 |
| C `panel_install.sh:panel_other_instance_backend_containers` | 2696 | 已查、无新发现；F03 保留既有批次归属 |
| C `panel_install.sh:detect_panel_backend_container` | 2717 | 已查、无新发现；F03 保留既有批次归属 |
| C `panel_install.sh:panel_deploy_dir_is_ours` | 2785 | 已查、无新发现；F03 保留既有批次归属 |
| C `panel_install.sh:ensure_panel_install_id` | 2819 | 已查、无新发现；F03 保留既有批次归属 |
| C `panel_install.sh:write_new_panel_identity` | 2837 | 已查、无新发现；F03 保留既有批次归属 |
| C `panel_install.sh:panel_sqlite_volume_name` | 2882 | 已查、无新发现；F03 保留既有批次归属 |
| C `panel_install.sh:panel_postgres_volume_name` | 2888 | 已查、无新发现；F03 保留既有批次归属 |
| C `panel_install.sh:panel_network_default_name` | 2901 | 已查、无新发现；F03 保留既有批次归属 |
| C `panel_install.sh:panel_network_name` | 2909 | 已查、无新发现；F03 保留既有批次归属 |
| C `panel_install.sh:panel_sibling_default` | 2936 | 已查、无新发现；F03 保留既有批次归属 |
| C `panel_install.sh:panel_stop_remove_container` | 2975 | 已查、无新发现；F03 保留既有批次归属 |
| C `panel_install.sh:panel_volume_file_exists` | 2989 | 已查、无新发现；F03 保留既有批次归属 |
| C `panel_install.sh:panel_volume_file_state` | 3002 | 已查、无新发现；F03 保留既有批次归属 |
| C `panel_install.sh:panel_volume_file_read` | 3012 | 已查、无新发现；F03 保留既有批次归属 |
| C `panel_install.sh:print_initial_admin_credentials` | 3027 | 已查、无新发现；F03 保留既有批次归属 |
| C `panel_install.sh:panel_pin_missing_resource_keys` | 3092 | 已查、无新发现；F03 保留既有批次归属 |
| C `panel_install.sh:panel_identity_rename_enabled` | 3278 | 已查、无新发现；F03 保留既有批次归属 |
| C `panel_install.sh:migrate_panel_env_keys` | 3303 | 已查、无新发现；F03 保留既有批次归属 |
| C `panel_install.sh:panel_postgres_url_identity` | 3320 | 已查、无新发现；F03 保留既有批次归属 |
| C `panel_install.sh:panel_pin_postgres_identity` | 3340 | 已查、无新发现；F03 保留既有批次归属 |
| C `panel_install.sh:apply_panel_identity_rename` | 3354 | 已查、无新发现；F03 保留既有批次归属 |
| C `panel_install.sh:resolve_panel_deployment` | 3440 | 已查、无新发现；F03 保留既有批次归属 |
| C `panel_install.sh:run_panel_compose` | 3526 | 已查、无新发现；F03 保留既有批次归属 |
| C `panel_install.sh:validate_panel_update_environment` | 3530 | 已查、无新发现；F03 保留既有批次归属 |
| C `panel_install.sh:panel_download_leg_cap` | 3598 | 已查、无新发现；F03 保留既有批次归属 |
| C `panel_install.sh:panel_retry_max_args` | 3621 | 已查、无新发现；F03 保留既有批次归属 |
| C `panel_install.sh:download_verified_via_api` | 3639 | 已查、无新发现；F03 保留既有批次归属 |
| C `panel_install.sh:download_verified` | 3738 | 已查、无新发现；F03 保留既有批次归属 |
| C `panel_install.sh:corroborate_download_anchor` | 3849 | 已查、无新发现；F03 保留既有批次归属 |
| C `panel_install.sh:download_verified_routed` | 3940 | 已查、无新发现；F03 保留既有批次归属 |
| C `panel_install.sh:download_panel_update_compose` | 3968 | 已查、无新发现；F03 保留既有批次归属 |
| C `panel_install.sh:validate_panel_compose_content` | 3993 | 已查、无新发现；F03 保留既有批次归属 |
| C `panel_install.sh:validate_panel_update_compose` | 4027 | 已查、无新发现；F03 保留既有批次归属 |
| C `panel_install.sh:prune_timestamped_backups` | 4048 | 已查、无新发现；F03 保留既有批次归属 |
| C `panel_install.sh:backup_sqlite_for_update` | 4075 | 已查、无新发现；F03 保留既有批次归属 |
| C `panel_install.sh:cleanup_paused_backend` | 4079 | 已查、无新发现；F03 保留既有批次归属 |
| C `panel_install.sh:backup_postgres_for_update` | 4114 | 已查、无新发现；F03 保留既有批次归属 |
| C `panel_install.sh:panel_stop_container_if_present` | 4159 | 已查、无新发现；F03 保留既有批次归属 |
| C `panel_install.sh:restore_sqlite_for_update` | 4180 | 已查、无新发现；F03 保留既有批次归属 |
| C `panel_install.sh:restore_postgres_for_update` | 4205 | 已查、无新发现；F03 保留既有批次归属 |
| C `panel_install.sh:create_panel_update_backup` | 4251 | 已查、无新发现；F03 保留既有批次归属 |
| C `panel_install.sh:pull_panel_update_images` | 4283 | 已查、无新发现；F03 保留既有批次归属 |
| C `panel_install.sh:cleanup_old_panel_images_after_update` | 4318 | 已查、无新发现；F03 保留既有批次归属 |
| C `panel_install.sh:preserve_compose_networks` | 4352 | 已查、无新发现；F03 保留既有批次归属 |
| C `panel_install.sh:panel_reconcile_network_label` | 4419 | 已查、无新发现；F03 保留既有批次归属 |
| C `panel_install.sh:compose_backend_env_has_hops_line` | 4472 | 已查、无新发现；F03 保留既有批次归属 |
| C `panel_install.sh:compose_hops_injection_problem` | 4499 | 已查、无新发现；F03 保留既有批次归属 |
| C `panel_install.sh:panel_compose_network_subnets` | 4538 | 已查、无新发现；F03 保留既有批次归属 |
| C `panel_install.sh:ensure_compose_trusted_proxy_hops` | 4574 | 已查、无新发现；F03 保留既有批次归属 |
| C `panel_install.sh:activate_panel_update_files` | 4634 | 已查、无新发现；F03 保留既有批次归属 |
| C `panel_install.sh:start_panel_after_update` | 4655 | 已查、无新发现；F03 保留既有批次归属 |
| C `panel_install.sh:rollback_panel_update` | 4666 | 已查、无新发现；F03 保留既有批次归属 |
| C `panel_install.sh:verify_panel_update_sqlite_volume_before_rebuild` | 4723 | 已查、无新发现；F03 保留既有批次归属 |
| C `panel_install.sh:verify_panel_update_sqlite_volume` | 4744 | 已查、无新发现；F03 保留既有批次归属 |
| C `panel_install.sh:verify_panel_update_postgres_volume` | 4781 | 已查、无新发现；F03 保留既有批次归属 |
| C `panel_install.sh:wait_for_postgres_healthy` | 4798 | 已查、无新发现；F03 保留既有批次归属 |
| C `panel_install.sh:wait_for_backend_healthy` | 4841 | 已查、无新发现；F03 保留既有批次归属 |
| C `panel_install.sh:wait_for_frontend_healthy` | 4887 | 已查、无新发现；F03 保留既有批次归属 |
| C `panel_install.sh:wait_for_panel_healthy` | 4926 | 已查、无新发现；F03 保留既有批次归属 |
| C `panel_install.sh:panel_script_file_is_self` | 4947 | 已查、无新发现；F03 保留既有批次归属 |
| C `panel_install.sh:delete_self` | 4958 | 已查、无新发现；F03 保留既有批次归属 |
| C `panel_install.sh:get_public_ip` | 4980 | 已查、无新发现；F03 保留既有批次归属 |
| C `panel_install.sh:get_config_params` | 5002 | 已查、无新发现；F03 保留既有批次归属 |
| C `panel_install.sh:print_force_reinstall_guidance` | 5076 | 已查、无新发现；F03 保留既有批次归属 |
| C `panel_install.sh:panel_force_reinstall_data_gate` | 5097 | 已查、无新发现；F03 保留既有批次归属 |
| C `panel_install.sh:panel_pull_log_is_ghcr_auth_failure` | 5161 | 已查、无新发现；F03 保留既有批次归属 |
| C `panel_install.sh:panel_print_image_download_guidance` | 5167 | 已查、无新发现；F03 保留既有批次归属 |
| C `panel_install.sh:check_ghcr_image_access` | 5176 | 已查、无新发现；F03 保留既有批次归属 |
| C `panel_install.sh:report_compose_up_failure` | 5205 | 已查、无新发现；F03 保留既有批次归属 |
| C `panel_install.sh:panel_port_listener_text` | 5235 | 已查、无新发现；F03 保留既有批次归属 |
| C `panel_install.sh:panel_port_is_listening` | 5247 | 已查、无新发现；F03 保留既有批次归属 |
| C `panel_install.sh:panel_port_container_owners` | 5253 | 已查、无新发现；F03 保留既有批次归属 |
| C `panel_install.sh:panel_port_owned_by` | 5263 | 已查、无新发现；F03 保留既有批次归属 |
| C `panel_install.sh:panel_port_listener_owner` | 5278 | 已查、无新发现；F03 保留既有批次归属 |
| C `panel_install.sh:panel_find_free_port` | 5295 | 已查、无新发现；F03 保留既有批次归属 |
| C `panel_install.sh:panel_preflight_install_conflicts` | 5308 | 已查、无新发现；F03 保留既有批次归属 |
| C `panel_install.sh:install_panel` | 5409 | 已查、无新发现；F03 保留既有批次归属 |
| C `panel_install.sh:get_deployed_panel_version` | 5715 | 已查、无新发现；F03 保留既有批次归属 |
| C `panel_install.sh:panel_preflight_update_port_conflicts` | 5735 | 已查、无新发现；F03 保留既有批次归属 |
| C `panel_install.sh:update_panel` | 5763 | 已查、无新发现；F03 保留既有批次归属 |
| C `panel_install.sh:migrate_to_postgres` | 6078 | 已查、无新发现；F03 保留既有批次归属 |
| C `panel_install.sh:migrate_restore_snapshot` | 6317 | 已查、无新发现；F03 保留既有批次归属 |
| C `panel_install.sh:migrate_reconcile_row_counts` | 6506 | 已查、无新发现；F03 保留既有批次归属 |
| C `panel_install.sh:migrate_reconcile_row_counts_via_scratch` | 6553 | 已查、无新发现；F03 保留既有批次归属 |
| C `panel_install.sh:reconcile_scratch_drop` | 6557 | 已查、无新发现；F03 保留既有批次归属 |
| C `panel_install.sh:uninstall_panel` | 6707 | 已查、无新发现；F03 保留既有批次归属 |
| C `panel_install.sh:panel_acquire_run_lock` | 6903 | 已查、无新发现；F03 保留既有批次归属 |
| C `panel_install.sh:main` | 6921 | 已查、无新发现；F03 保留既有批次归属 |

### 其余独立项

| 项目 | 修复后复核 |
|---|---|
| CI-REL Release/GHCR/版本机制 | F07；新建/重建同正文桩验证 |
| CI-PAGES 文档与 demo 发布 | F08；artifact/deploy；线上部署由 Muse 核验 |
| DOC-MANUAL doc 与内嵌手册 | F06 当前仓库侧闭合；N02 文档兄弟点修复 |
| TOOL-COMP 三代测试脚本 | N03 工作树临时目录问题修复 |
| D-443 SNI mux | 只审 #17 diff：D17-01/02/03；不合入、不修改 |
| DOC-F21 默认 IEPL ENC 教程 | 只审 #16 diff：已查、无新增确认发现；V03 属 batch-1 |
| D-TUNNEL tunnel/chain | 已查、无新发现；F01 回执共用链修复 |
| D-FORWARD TCP/UDP/nft 直通 | 已查；F01；nft 计数加法已有上界守卫 |
| D-CONNLOG 定向清连接/补发/采集 | 已查；F01 辅助查询源标记；公网真实地址待 Muse |
| D-METER nft/流量计量 | 已查、无新发现；N01 仪表汇总族修复 |
| D-SUB 签名 v3/flmx 兼容 | 已查、无新发现 |
| D-AUTH 用户/鉴权 | 已查、无发现 |
| D-BACKUP 备份/恢复/失败中途 | 已查、无发现；SQLite/PG contract |
| D-UPGRADE 升级/回滚/失败中途 | 已查；F02 |
| D-METRIC 监控/指标/延迟 | 已查；F13/F14/F15/N01 |
| D-JOBS 任务/清理/重置 | 已查；F15 |
| DOC-DEMO 录制 fixture/页面与主题 | 已查、无新增确认发现；V01–V04 留所属批次 |
