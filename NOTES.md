# NOTES.md - fix/security-r4 分支

## 已完成

### S-02 (commit 39235fa)
关闭 UpgradeAgent 下载链：
- 面板：`isValidAgentVersion` 严格校验 `^v?[0-9]+\.[0-9]+\.[0-9]+$`，只发送 `version` 参数
- Agent：拒绝面板传入的 `downloadUrl`，面板只下发版本；agent 用编译期常量 `yhfc1775-maker/ovo` 本地拼 Release 下载地址（sing-box 内核下载另按 `SingboxForkRepo`（`yhfc1775-maker/sing-box`）的 Release 资产解析）
- Checksum 强制：拿不到/为空/不匹配 → 删除临时文件并中止，不再降级跳过

测试：
- `TestS02_ValidAgentVersion`：修复前编译失败（函数不存在），修复后通过
- `TestS02_InvalidAgentVersionRejected`：同上

## 变体搜索：面板下发到 Agent 的下载/执行路径

| 路径 | 文件:行号 | 来源 | 校验 | 执行身份 | 可触发者 | 状态 |
|------|-----------|------|------|----------|----------|------|
| UpgradeAgent | upgrade.go:203 | 面板构造 | **已强制** | root | 管理员 | ✅ 已修 |
| 批量升级 | upgrade.go:277 | 面板构造 | **已强制** | root | 管理员 | ✅ 已修 |
| 内核安装 | mutations.go:633 | 面板指定版本 | **已强制**（钉选 SHA-256／sing-box 强制 GitHub asset digest，无可立校验值即拒装） | root | 管理员 | ✅ 已收敛 |
| Xray升级 | kernel/manager | 版本号 | **已强制**（checksumUrl 必备、逐腿比对） | root | 管理员 | ✅ 已收敛 |
| 证书下发 | federation.go | 联邦peer | 传输面**已校验**（标准 TLS 校验＋钉拨） | root | 联邦peer | ⚠️ 残面 B6-01：资源配置内证书文件路径未校验 |
| service hook | service.go:329 | 本地配置 | **已拒绝** | root | 无 | ✅ S-01已修 |

**状态（2026-11-05 全量审计核销）**：内核安装/Xray 升级的"版本号+本地拼 URL+强制校验"收敛已在 1.9.9 基线落地，与 S-02 同口径，本表旧「需收敛」标记过期。残面仅锚质量类：A3-01/02/03（install.sh 面）、C2-02（Xray 同置锚）、D1-05（checksumUrl 静默忽略），均已另行立案；证书下发的残面是资源配置内的证书**文件路径**未校验（B6-01），不是传输面。

## 未完成（需继续）

### 任务2: S-04 离线删除
- 状态：**按面分化、已定稿**。nft 转发：pending-delete 已实现（状态＋侧表＋退避重试，旧「需 DB 迁移/API 变更」设想已以此形态落地）；gost 隧道删除：删库后靠节点重连对账清扫残留；gost 单转发：节点离线时删除**报错且记录保留、不排队**，等节点恢复后由管理员手动重试——此为已定设计（fail-closed、不另建第二套队列），非缺陷，本条就此关闭。管理员强制删除为另一语义（先删库、尽力清理），不在此口径内。

### 任务3: S-05 nft 暂停/恢复
- 状态：**已实现**（独立 `flmx_quota` 表、conntrack 按原始端口 drop 已建立连接、block-before-reconcile、孤儿清扫俱在）；2026-11-05 全量审计已在真机 netns 实证暂停/恢复全链通过，本条关闭。旧「需规则逻辑/需 root 测试」记录过期。

### 任务4: S-06 隧道换入口
- 状态：**主路径已实现**（入口变更差集计算与清理下发已落地）；残面 B4-03：入口变更清理函数吞失败、无自愈，被摘入口节点上的陈旧服务可长期残留，见审计台账。

### 任务5: SSRF/R-001/R-002
- SSRF：**主体已完成**——硬拒集已收口 netguard，全部出站面单次解析钉拨＋逐跳重定向复检；残面仅 clientip 的 CIDR 信任收窄（C4-01，属限流面、非 SSRF 本体）。
- R-001：**已修**——限流键为纯 IP、经 clientip.RateLimitKey 单点，XFF 仅信可信对端；残面同 C4-01（可信对端判定未按 CIDR 名单收窄）。
- R-002：**已修**——改密判定以存储哈希为准（isStoredDefaultPassword），密码与 passkey 两登录面同口径。

## 需要人工决策

1. **旧 Agent 引导**：已部署的旧 Agent 仍接受任意 URL。是否在面板加版本检查，拒绝向旧 Agent 下发升级？
2. **签名校验**：用户模板提到 ed25519 签名（任务1e）。是否现在实施，还是留待后续？
3. **内核安装收敛**：是否将 Xray/sing-box 安装也改为"版本号模式"？——已落地（见变体搜索表状态注），本题关闭；残面为锚质量类 A3-01/02/03、C2-02、D1-05。
