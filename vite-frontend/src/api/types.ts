export interface NodeApiItem {
  id: number;
  name: string;
  status: number;
  forwardMode?: "agent" | "nftables";
  sshConfig?: NodeSshConfigApiItem | null;
  inx?: number;
  // 以下字段后端以 nullable* 下发：无值时为显式 null，不是键缺失（F-062）。
  remark?: string | null;
  /** 展示分组标签（纯展示）：后端恒下发字符串，空＝未分组。 */
  displayGroup?: string;
  expiryTime?: number | null;
  renewalCycle?: "month" | "quarter" | "year" | "" | null;
  ip?: string;
  serverIp?: string;
  serverIpV4?: string | null;
  serverIpV6?: string | null;
  extraIPs?: string | null;
  port?: string;
  tcpListenAddr?: string;
  udpListenAddr?: string;
  version?: string | null;
  http?: number;
  tls?: number;
  socks?: number;
  interfaceName?: string | null;
  expiryReminderDismissed?: number;
  /** 节点连接日志总开关（默认关）：关时本节点不采集连接记录。后端列表下发 int（0 关 1 开），与 restartEnabled 同款，不得按 boolean 读——1 === true 恒假，刷新即现原形。 */
  connLogEnabled?: number;
  /** 节点级入站白名单总开关（默认关）：开时本节点全部入站只放行中转机、本机与 whitelistExtra 中的 IP/网段。后端列表下发 int（0 关 1 开），同款不得按 boolean 读。 */
  whitelistEnabled?: number;
  /** 节点级入站白名单额外放行：逗号分隔的 IP 与 CIDR（与入站表单 whitelistExtra 同口径）；关开关时保留不清空。 */
  whitelistExtra?: string;
  /** IX 专线标记（C-C2-01，默认关）：开表示该节点位于只能走非 TLS 传输的 IX 专线链路上。后端列表下发 int（0 关 1 开），与 connLogEnabled 同款，不得按 boolean 读。 */
  isIX?: number;
  /** nftables 状态（后端上报的展示串，如“已安装/已自动安装/安装失败＋原因”；缺失时前端不展示、不崩溃）。 */
  nftablesStatus?: string;
  /** nftables 安装失败原因（后端上报的原文；仅 status 为 failed 时非空，缺失/空串即无错误）。 */
  nftablesError?: string;
  /** nft 采集健康（A-中-2）：""＝未采集过、"ok"＝最近一轮成功、"failing"＝连续失败已达阈值。 */
  nftCollectState?: string;
  /** nft 采集连续失败次数（A-中-2）：>0 时节点页显示失败 streak，原因见 nftCollectLastError。 */
  nftCollectFailCount?: number;
  /** nft 采集最近一次失败原因原文（A-中-2）。 */
  nftCollectLastError?: string;
  /** nft 采集最近一次成功（恢复／首次）的 UnixMilli（A-中-2）。 */
  nftCollectLastOkAt?: number;
  /** 节点最近一次指标上报的 UnixMilli（A-低-6）：0＝从未上报。 */
  lastMetricAt?: number;
  /** 指标是否陈旧（A-低-6）：5 分钟无新指标行即为真，累计数可能停在旧值。 */
  metricStale?: boolean;
  /** Estimated remaining days for the panel-issued tunnel TLS node certificate. */
  tunnelTLSCertDaysLeft?: number;
  /** 与本节点共用整机网卡计数的其他节点 ID（A-低-5）：同机多 agent 时本月流量只计一次。 */
  nicSharedWith?: number[];
  [key: string]: unknown;
}

export interface UserApiItem {
  id: number;
  user: string;
  name?: string;
  roleId?: number;
  status: number;
  createdTime?: number;
  /** 后端 nullableInt64 下发：从未更新过时为 null（F-062）。 */
  updatedTime?: number | null;
  flow: number;
  flowMiB?: number;
  num: number;
  expTime?: number;
  flowResetTime?: number;
  maxConn?: number;
  inFlow?: number;
  outFlow?: number;
  dailyQuotaGB?: number;
  monthlyQuotaGB?: number;
  dailyUsedBytes?: number;
  monthlyUsedBytes?: number;
  disabledByQuota?: number;
  quotaDisabledAt?: number;
  [key: string]: unknown;
}

export interface UserListQuery {
  current?: number;
  size?: number;
  keyword?: string;
  [key: string]: unknown;
}

export interface TunnelApiItem {
  id: number;
  name: string;
  type: number;
  status: number;
  flow?: number;
  trafficRatio?: number;
  /** 后端 nullableString 下发：未设置时为 null（F-062）。 */
  inIp?: string | null;
  ipPreference?: string;
  probeTargetHost?: string;
  probeTargetPort?: number;
  engine?: string;
  inNodeId?: TunnelChainNodePayload[];
  outNodeId?: TunnelChainNodePayload[];
  chainNodes?: TunnelChainNodePayload[][];
  /** R18-R3-B7-02：联邦移除致孤标记——后端 tunnelList 对丢了入口节点的 Type 2 隧道下发 true；无标记时不下发此字段。 */
  orphanedByFederationRemoval?: boolean;
  inx?: number;
  [key: string]: unknown;
}

export interface ForwardApiItem {
  id: number;
  name: string;
  status: number;
  tunnelName?: string;
  tunnelTrafficRatio?: number;
  /** 后端 nullable 下发：无入口 IP/端口时为 null（F-062）。 */
  inIp?: string | null;
  inPort?: number | null;
  remoteAddr?: string;
  inFlow?: number;
  outFlow?: number;
  userId?: number;
  tunnelId?: number;
  speedId?: number | null;
  ipMaxConn?: number;
  ipSpeedId?: number | null;
  ipSpeedLimitName?: string;
  maxConn?: number;
  proxyProtocol?: number;
  proxyProtocolReceive?: number;
  proxyProtocolSend?: number;
  /** B08-005：监听 IP 同步回退为默认监听后持久化的告警（按端口一条）；无回退时后端不下发此字段。 */
  bindWarnings?: string[];
  inx?: number;
  [key: string]: unknown;
}

export interface UserTunnelApiItem {
  id: number;
  name: string;
  /** /tunnel/user/tunnel 仅在隧道有入口转发时下发端口范围（F-144）。 */
  portRangeMin?: number;
  portRangeMax?: number;
  [key: string]: unknown;
}

export interface UserTunnelPermissionApiItem {
  id: number;
  userId: number;
  tunnelId: number;
  tunnelName: string;
  status: number;
  flow: number;
  flowMiB?: number;
  num: number;
  expTime: number;
  flowResetTime: number;
  speedId?: number | null;
  speedLimitName?: string;
  inFlow: number;
  outFlow: number;
  tunnelFlow?: number;
  [key: string]: unknown;
}

export interface StatisticsFlowApiItem {
  id: number;
  userId: number;
  flow: number;
  totalFlow: number;
  time: string;
  [key: string]: unknown;
}

export interface SpeedLimitApiItem {
  id: number;
  name: string;
  speed: number;
  status: number;
  /** 后端 int64（毫秒）；updatedTime 经 nullableInt64 下发，未更新过为 null（F-140）。 */
  createdTime: number;
  updatedTime: number | null;
  [key: string]: unknown;
}

export interface TunnelDiagnosisApiItem {
  success: boolean;
  /** 流式诊断的起始帧标记（control_plane 起始项），页面本地类型早已自备（F-144）。 */
  diagnosing?: boolean;
  /**
   * UDP 未验证标记（R6-L4-01）：UDP 无通用回声协议、不可实测，后端
   * 对 UDP 探测项恒以此形态回传——success=false 但不计成败，延迟/
   * 丢包为 null（未测），呈现层须走中性「未验证」形态。
   */
  unverified?: boolean;
  protocol?: string;
  description: string;
  nodeName: string;
  nodeId: string;
  targetIp: string;
  targetPort?: number;
  message?: string;
  averageTime?: number | null;
  packetLoss?: number | null;
  fromChainType?: number;
  fromInx?: number;
  toChainType?: number;
  toInx?: number;
  [key: string]: unknown;
}

export interface TunnelDiagnosisApiData {
  tunnelName: string;
  tunnelType: string;
  timestamp: number;
  results: TunnelDiagnosisApiItem[];
}

export interface ForwardDiagnosisApiData {
  forwardName: string;
  timestamp: number;
  results: TunnelDiagnosisApiItem[];
}

export interface NodeReleaseApiItem {
  version: string;
  name: string;
  publishedAt: string;
  prerelease: boolean;
  channel: "stable" | "dev";
}

export interface SystemUpgradeReleaseApiItem {
  version: string;
  name: string;
  publishedAt: string;
  prerelease: boolean;
  channel: "stable" | "dev";
}

export interface UserPackageInfoApiData {
  userInfo: {
    id: number;
    name: string;
    user: string;
    status: number;
    flow: number;
    flowMiB: number;
    inFlow: number;
    outFlow: number;
    num: number;
    /** 后端 int64 毫秒（F-141）；后端不下发 maxConn，勿在此声明。 */
    expTime: number;
    flowResetTime: number;
    createdTime: number;
    /** 从未更新过时为 null。 */
    updatedTime: number | null;
    [key: string]: unknown;
  };
  tunnelPermissions: UserTunnelPermissionApiItem[];
  forwards: ForwardApiItem[];
  statisticsFlows: StatisticsFlowApiItem[];
  [key: string]: unknown;
}

/** 删节点连带删除的一条隧道（后端 nodeDeletePreview / nodeDelete / nodeBatchDelete 的 deletedTunnels，id + 名称）。 */
export interface DeletedTunnel {
  id: number;
  name: string;
  [key: string]: unknown;
}

export interface BatchOperationResult {
  successCount: number;
  failCount: number;
  failures?: BatchOperationFailure[];
  /** 批量删除中转为 pending-delete 的条数与明细（节点不可达时，后端 mutations.go）（F-144）。 */
  pendingCount?: number;
  pending?: BatchOperationFailure[];
  /** 批量同步的非致命告警（与单条 create/update 的 data.warnings 同义，后端 mutations.go batchOperationResult.Warnings；目前仅批量重下发/批量换隧道两处填充）（R3X-024）。 */
  warnings?: string[];
  /** 批量删节点连带卸载 agent 的三态计数（仅请求带 uninstall 时由后端填充）：已确认卸载 / 离线待重连卸载 / agent 过旧不支持。 */
  uninstalledCount?: number;
  uninstallPendingCount?: number;
  uninstallUnsupportedCount?: number;
  /** 连带卸载的逐条告警（带节点名前缀，后端 batchOperationResult.UninstallWarnings）。 */
  uninstallWarnings?: string[];
  /** 批量删节点使隧道失去唯一入口/出口的点名（后端 batchOperationResult.SoleRoleWarnings，仅删节点批量入口填充）。 */
  soleRoleWarnings?: string[];
  /** 批量删节点连带删除的隧道（后端 batchOperationResult.DeletedTunnels，所选节点参与隧道的并集，仅删节点批量入口填充）。 */
  deletedTunnels?: DeletedTunnel[];
  deletedTunnelCount?: number;
  [key: string]: unknown;
}

export interface BatchOperationFailure {
  id?: number;
  name?: string;
  reason?: string;
  [key: string]: unknown;
}

export interface TunnelDeletePreviewForwardApiItem {
  id: number;
  name: string;
  userId: number;
  userName: string;
  inPort: number;
  [key: string]: unknown;
}

export interface TunnelDeletePreviewApiData {
  tunnelId: number;
  tunnelName: string;
  forwardCount: number;
  sampleForwards: TunnelDeletePreviewForwardApiItem[];
  [key: string]: unknown;
}

export interface TunnelBatchDeletePreviewApiData {
  tunnelCount: number;
  totalForwardCount: number;
  items: TunnelDeletePreviewApiData[];
  [key: string]: unknown;
}

export interface TunnelDeleteWithForwardsApiData {
  forwardCount: number;
  migratedCount: number;
  deletedForwardCount: number;
  portAdjustedCount: number;
  warnings?: string[];
  [key: string]: unknown;
}

export interface TunnelBatchDeleteWithForwardsApiData {
  successCount: number;
  failCount: number;
  failures?: BatchOperationFailure[];
  deletedForwardCount: number;
  migratedCount: number;
  portAdjustedCount: number;
  warnings?: string[];
  [key: string]: unknown;
}

export interface UserMutationPayload {
  id?: number;
  user?: string;
  // X-P3-7（K-01）：后端 userCreate/userUpdate 只读 pwd（mutations.go），
  // 此前误声明 password 会误导调用方传错字段名、密码静默不生效。
  pwd?: string;
  status?: number;
  flow?: number;
  // R2X-042（K-05）：补后端实读的 flowMiB（此前只能靠 any 透传）；
  // 删后端从不读的 name/tunnelFlow 死字段（tunnelFlow 是 user-tunnel 字段）。
  // groupIds 已随分组三件套移除删除：后端 userCreate/userUpdate 不再读。
  flowMiB?: number;
  num?: number;
  /** 只收毫秒时间戳数字：字符串会被后端 asInt64 解析失败后静默回退默认到期（F-144）。 */
  expTime?: number;
  flowResetTime?: number;
  maxConn?: number;
  dailyQuotaGB?: number;
  monthlyQuotaGB?: number;
}

export interface NodeMutationPayload {
  id?: number | null;
  name?: string;
  // R2X-042（K-05）：删 status/inx 死字段——均由服务端计算（status 按在线
  // 判定、inx 走 NextIndex），nodeCreate/nodeUpdate 从不读，声明只会误导调用方。
  forwardMode?: "agent" | "nftables";
  sshConfig?: NodeSshConfigMutationPayload | null;
  remark?: string;
  /** 展示分组标签（纯展示）：编辑面 presence 口径，未传保持现值、传空＝脱组。 */
  displayGroup?: string;
  expiryTime?: number;
  renewalCycle?: "month" | "quarter" | "year" | "";
  serverIp?: string;
  serverIpV4?: string;
  serverIpV6?: string;
  extraIPs?: string;
  port?: string;
  tcpListenAddr?: string;
  udpListenAddr?: string;
  interfaceName?: string;
  http?: number;
  tls?: number;
  socks?: number;
  /** 僵尸会话根治三字段（presence 口径，未传保持现值）：判死/兜底窗口秒数与滴流上限字节/秒，0＝关/默认。 */
  edgeIdleTimeoutSeconds?: number;
  backstopIdleTimeoutSeconds?: number;
  backstopTrickleBps?: number;
  /** 节点连接日志总开关（presence 口径，未传保持现值）：默认关；开后新连接开始记录。 */
  connLogEnabled?: boolean;
  /** 节点级入站白名单总开关（presence 口径，未传保持现值）：默认关；开时本节点全部入站只放行中转机、本机与 whitelistExtra 中的 IP/网段。 */
  whitelistEnabled?: boolean;
  /** 节点级入站白名单额外放行（presence 口径，未传保持现值）：逗号分隔的 IP 与 CIDR（与入站表单 whitelistExtra 同口径）；关开关时保留不清空。 */
  whitelistExtra?: string;
  /** IX 专线标记（C-C2-01，presence 口径，未传保持现值）：默认关；开表示该节点位于只能走非 TLS 传输的 IX 专线链路上，标记后隧道写面拒绝 TLS 系段协议、入站写面与下发面拒绝 security != none。 */
  isIX?: boolean;
}

export interface NodeSshConfigApiItem {
  host?: string;
  port?: number;
  username?: string;
  authType?: "password" | "private_key";
  password?: string;
  privateKey?: string;
  passphrase?: string;
  sudoMode?: "none" | "sudo" | "sudo_su";
  /** C3-02：已钉入的 SSH 主机密钥指纹（SHA256:…）；空/缺失＝未钉入。 */
  hostKeyFingerprint?: string;
  [key: string]: unknown;
}

/**
 * POST /node/nftables/test 的回执 data（C3-02）：仅当本次测连通发生
 * 钉入（未钉入首次测，或带 resetHostKey 重钉）时后端才带指纹字段
 * 与核对 warning；已钉入且未重置时 data 为空（OKEmpty）。
 */
export interface NftablesTestResult {
  hostKeyFingerprint?: string;
  hostKeyPinned?: boolean;
  hostKeyRepinned?: boolean;
  warning?: string;
}

export interface NodeSshConfigMutationPayload {
  host?: string;
  port?: number;
  username?: string;
  authType?: "password" | "private_key";
  password?: string;
  privateKey?: string;
  passphrase?: string;
  sudoMode?: "none" | "sudo" | "sudo_su";
}

export interface TunnelChainNodePayload {
  nodeId: number;
  protocol?: string;
  strategy?: string;
  connectIp?: string;
  chainType?: number;
  inx?: number;
}

export interface TunnelMutationPayload {
  id?: number;
  name?: string;
  type?: number;
  status?: number;
  // R2X-042（K-05）：删 forwardMode 死字段——它是 node 字段，
  // tunnelCreate/tunnelUpdate 从不读（隧道页本地 form 仍按节点派生该值走 wire，后端忽略）。
  flow?: number;
  trafficRatio?: number;
  inIp?: string;
  ipPreference?: string;
  probeTargetHost?: string;
  probeTargetPort?: number;
  engine?: string;
  inNodeId?: TunnelChainNodePayload[];
  outNodeId?: TunnelChainNodePayload[];
  chainNodes?: TunnelChainNodePayload[][];
}

export interface UserQuotaResetPayload {
  userId: number;
  scope?: "daily" | "monthly" | "all";
}

export interface UserTunnelAssignPayload {
  userId?: number;
  id?: number;
  tunnelId?: number;
  flow?: number;
  flowMiB?: number;
  num?: number;
  expTime?: number;
  flowResetTime?: number;
  maxConn?: number;
  status?: number;
  speedId?: number | null;
  tunnels?: Array<{ tunnelId: number; speedId?: number | null }>;
}

export interface UserTunnelListQuery {
  userId?: number;
  tunnelId?: number;
  current?: number;
  size?: number;
}

export interface UserTunnelRemovePayload {
  id?: number;
  userId?: number;
  tunnelId?: number;
}

export interface ForwardMutationPayload {
  id?: number;
  name?: string;
  // R2X-042（K-05）：删 status/forwardMode 死字段——status 走独立启停路径、
  // forwardMode 是 node 字段，forwardCreate/forwardUpdate 均不读。
  tunnelId?: number | null;
  inIp?: string;
  inPort?: number | null;
  remoteAddr?: string;
  strategy?: string;
  speedId?: number | null;
  ipMaxConn?: number;
  ipSpeedId?: number | null;
  maxConn?: number;
  proxyProtocol?: number;
  proxyProtocolReceive?: number;
  proxyProtocolSend?: number;
}

export interface SpeedLimitMutationPayload {
  id?: number;
  name?: string;
  speed?: number;
  status?: number;
}

export interface UpdatePasswordPayload {
  currentPassword: string;
  newPassword: string;
  /** 后端必填：空值即拒绝「确认密码不能为空」（F-143）。 */
  confirmPassword: string;
  /** 后端必填：空值即拒绝「新用户名不能为空」（F-143）。 */
  newUsername: string;
}

export interface BackupImportPayload {
  types: string[];
  [key: string]: unknown;
}

export interface NodeMetricApiItem {
  id: number;
  nodeId: number;
  timestamp: number;
  cpuUsage: number;
  memoryUsage: number;
  diskUsage: number;
  netInBytes: number;
  netOutBytes: number;
  netInSpeed: number;
  netOutSpeed: number;
  load1: number;
  load5: number;
  load15: number;
  tcpConns: number;
  udpConns: number;
  uptime: number;
}

export interface TunnelMetricApiItem {
  /** 聚合查询不选 id 列，恒为 0；图表以 timestamp 为键，勿依赖此字段（F-144）。 */
  id?: number;
  tunnelId: number;
  nodeId: number;
  timestamp: number;
  bytesIn: number;
  bytesOut: number;
  connections: number;
  errors: number;
  avgLatencyMs: number;
}

export interface ServiceMonitorApiItem {
  id: number;
  name: string;
  // Keep as string for forward-compatibility.
  type: string;
  target: string;
  intervalSec: number;
  timeoutSec: number;
  nodeId: number;
  enabled: number;
  createdTime: number;
  updatedTime: number;
}

export interface ServiceMonitorResultApiItem {
  id: number;
  monitorId: number;
  nodeId: number;
  timestamp: number;
  success: number;
  latencyMs: number;
  // R2-C2-B01：agent 侧已删 statusCode 字段（恒 0），前端声明同步删除，
  // 不得再以它渲染或断言。对应后端 health/checker.go 读口归路 2。
  errorMessage: string;
}

export interface ServiceMonitorMutationPayload {
  id?: number;
  name: string;
  type: "tcp" | "icmp";
  target: string;
  intervalSec?: number;
  timeoutSec?: number;
  nodeId?: number;
  enabled?: number;
}

export interface ServiceMonitorLimitsApiData {
  checkerScanIntervalSec: number;
  workerLimit: number;
  minIntervalSec: number;
  defaultIntervalSec: number;
  minTimeoutSec: number;
  defaultTimeoutSec: number;
  maxTimeoutSec: number;
}

export interface StorageSummaryApiData {
  dbType: string;
  databaseSizeBytes: number;
  databaseSizeText: string;
}

export interface SystemUpgradeCapabilityApiData {
  capable: boolean;
  reasons: string[];
  deployDir: string;
  backendContainer: string;
}

/** 待执行迁移的预检状态（后端 repo.PendingMigrationStatus）（F-144）。 */
export interface PendingMigrationStatusApiData {
  required: boolean;
  tables?: Array<{
    table: string;
    duplicateGroups: number;
    sample?: string;
  }>;
  guide?: string;
}

export interface SystemUpgradeVersionApiData {
  currentVersion: string;
  latestVersion: string;
  hasUpdate: boolean;
  channel: "stable" | "dev";
  reason?: string;
  capability: SystemUpgradeCapabilityApiData;
  /** 预检发现待执行迁移时非空（F-144）。 */
  pendingMigrations?: PendingMigrationStatusApiData;
  /** 节点 SSH 凭据密钥健康状态（后端 repo.SSHCredentialKeyStatus；库里有加密凭据时才披露）。 */
  sshCredentialKeyStatus?: SSHCredentialKeyStatusApiData;
  /** 需要人工补建管理员时为 true（F-144）。 */
  adminBootstrapRequired?: boolean;
}

/** 节点 SSH 凭据密钥健康状态（后端 repo.SSHCredentialKeyStatus，P2-2）。 */
export interface SSHCredentialKeyStatusApiData {
  /** 库里含 enc:v1: 凭据的行数。 */
  encryptedRows: number;
  /** 其中至少一个凭据值无法用当前密钥解开的行数；> 0 即密钥已更换/丢失。 */
  undecryptableRows: number;
  /** 库里含 enc:v1: 入站密钥的行数（R2-P2-2）。 */
  inboundEncryptedRows?: number;
  /** 其中无法用当前密钥解开的入站行数（R2-P2-2）。 */
  inboundUndecryptableRows?: number;
  /** 当前是否注入了加密器。 */
  keyConfigured: boolean;
}

export interface SystemUpgradeCheckApiData extends SystemUpgradeVersionApiData {
  releases: SystemUpgradeReleaseApiItem[];
}

export interface SystemUpgradeRunApiData {
  version: string;
  channel: "stable" | "dev";
  composeAsset: string;
  helperContainer: string;
  backendImageId: string;
  message: string;
  /** 本次升级的 DB 快照相对路径（SQLite 模式；PG 模式切出时缺省） */
  snapshotPath?: string;
  /** PG 模式下升级前 DB 快照未落盘的显式标记（SQLite 模式恒缺省） */
  pgSnapshotDeferred?: boolean;
}

// 面板升级状态（后端 GET /api/v1/system/upgrade/status；进程重启后不丢失）。
export interface SystemUpgradeStatusApiData {
  inProgress: boolean;
  startedAt?: string;
  version?: string;
  /** 后端落盘的升级终态：success / rolled_back / aborted / helper_start_failed */
  result?: string;
  finishedAt?: string;
  /** R8-003：本次升级的第二锚降级点名（单锚降级时非空、双锚通过时缺省） */
  anchorNote?: string;
  /** 本次升级的 DB 快照相对路径（SQLite 模式；无快照时缺省） */
  snapshotPath?: string;
  /** PG 模式下升级前 DB 快照未落盘的显式标记（与回执面同口径） */
  pgSnapshotDeferred?: boolean;
}

export interface MonitorNodeApiItem {
  id: number;
  inx: number;
  name: string;
  status: number;
  version?: string;
  updatedTime: number;
}

export interface MonitorTunnelApiItem {
  id: number;
  inx: number;
  name: string;
  status: number;
  updatedTime: number;
}

export interface MonitorPermissionApiItem {
  id: number;
  userId: number;
  createdTime: number;
}

export interface MonitorAccessApiData {
  allowed: boolean;
  // R2X-038：是否管理员，前端据此对只读用户隐藏写入口。
  admin: boolean;
  reason?: string;
}

export interface TunnelQualityHopApiItem {
  fromNodeId: number;
  fromNodeName: string;
  toNodeId: number;
  toNodeName: string;
  latency: number;
  loss: number;
  targetIp?: string;
  targetPort?: number;
  /**
   * 未测标记（R6-L4-02）：UDP 协议段不可实测，latency/loss 为
   * -1/100 未测哨兵而非失败实测，呈现层须走中性「未测」形态。
   */
  untested?: boolean;
}

export interface TunnelQualityCandidateHopApiItem
  extends TunnelQualityHopApiItem {
  fromRole: "entry" | "middle" | "exit";
  toRole: "middle" | "exit" | "target";
  hopIndex: number;
  selected: boolean;
  errorMessage?: string;
}

export interface TunnelQualityChainDetailsApiItem {
  primaryPath?: TunnelQualityHopApiItem[];
  candidateHops?: TunnelQualityCandidateHopApiItem[];
}

/**
 * 隧道质量（归一化形态）：快照端点的 success 本就是 bool；历史端点
 * success 是 int(0/1)、且无 probeTarget*，由 api 层
 * getMonitorTunnelQualityHistory 归一化成本形态后再交出（F-063）。
 */
export interface TunnelQualityApiItem {
  tunnelId: number;
  entryToExitLatency: number;
  exitToBingLatency: number;
  entryToExitLoss: number;
  exitToBingLoss: number;
  /** 部分未测标记（R8-024）：入口→出口总值只含实测跳、至少一跳未测时为真。 */
  entryToExitPartialUntested?: boolean;
  probeTargetHost?: string;
  probeTargetPort?: number;
  success: boolean;
  errorMessage?: string;
  timestamp: number;
  chainDetails?: string;
}

/** 隧道质量历史端点的线缆形态（model.TunnelQuality 原样返回）：success 为 int 0/1、有 id、无 probeTarget*。 */
export interface TunnelQualityHistoryApiItem {
  id: number;
  tunnelId: number;
  entryToExitLatency: number;
  exitToBingLatency: number;
  entryToExitLoss: number;
  exitToBingLoss: number;
  /** 部分未测标记（R8-024）：1 = 入口→出口总值为部分和（落库列原样）。 */
  entryToExitPartial?: number;
  success: number;
  errorMessage?: string;
  timestamp: number;
  chainDetails?: string;
}

// ---- 代理内核 / 入站 ----

export interface KernelTransportCap {
  type: string;
  securities: string[];
}

export interface KernelProtocolCap {
  protocol: string;
  transports: KernelTransportCap[];
}

export interface KernelInfo {
  type: string;
  name: string;
  implemented: boolean;
  /** Runs realm-engine tunnel forwards; installed by the panel itself. */
  relay?: boolean;
  protocols: KernelProtocolCap[] | null;
  versions?: string[];
  /** F-LB-01：开放版本列表内核的安装框默认版本（sing-box 为 fork 版）；无此字段时默认 latest。 */
  defaultVersion?: string;
  /** 后端无 omitempty：未配置时下发 null 而非缺失（F-144）。 */
  certModes?: string[] | null;
}

/** A preset 分流 category (geosite list, China IPs, BT). */
export interface SplitCategory {
  key: string;
  label: string;
  group: string;
}

/** A 分流 rule as stored on an inbound. */
export interface SplitRule {
  categories?: string[];
  domains?: string[];
  ips?: string[];
  action: "direct" | "block" | "proxy";
  outboundId?: number;
}

export interface KernelCapabilitiesApiData {
  kernels: KernelInfo[];
  ssMethods: string[];
  splitCategories?: SplitCategory[];
  defaults: {
    realitySni: string;
    fingerprint: string;
    ssMethod: string;
    flow: string;
  };
}

export interface KernelApiItem {
  id: number;
  nodeId: number;
  nodeName: string;
  nodeOnline: boolean;
  kernelType: string;
  version: string;
  installedVersion: string;
  status: "pending" | "running" | "stopped" | "error" | string;
  lastError: string;
  synced: boolean;
  enabled: boolean;
  inboundCount: number;
  updatedTime: number;
  /** E-02：伴生拆分未落地的原因（仅主 sing-box 行携带；后端
   * kernel/list 填充，前端此前无此字段、节点页永不显示）。 */
  companionSplitNote?: string;
}

export interface KernelStateApiData {
  type: string;
  running: boolean;
  enabled: boolean;
  pid: number;
  version: string;
  error: string;
  restarts: number;
  startedAt: number;
  logs?: string[];
}

export interface InboundSettings {
 mtu?:number;
 mieruMultiplexing?:string;
 mieruHandshakeMode?:string;
  uuid?: string;
  flow?: string;
  encryptionAuth?: string;
  encryptionMode?: string;
  encryptionSecret?: string;
  /** List output only: an ENC server secret is stored but not returned. */
  encryptionSecretSet?: boolean;
  password?: string;
  method?: string;
  masquerade?: string;
  backendPort?: number;
  portHopping?: string;
  username?: string;
}

export interface InboundTransport {
  type: string;
  path?: string;
  host?: string;
  serviceName?: string;
  mode?: string;
}

export interface InboundSecurity {
  type: string;
  sni?: string;
  alpn?: string[];
  fingerprint?: string;
  certMode?: string;
  /** 仅请求侧：自签 PEM 内容；响应侧被后端遮蔽、从不回显（F-144）。 */
  certPem?: string;
  keyPem?: string;
  certFile?: string;
  keyFile?: string;
  realityDest?: string;
  realityPrivateKey?: string;
  /** List output only: the Reality server private key is stored but not returned. */
  realityPrivateKeySet?: boolean;
  realityPublicKey?: string;
  realityShortIds?: string[];
  realityMinClientVer?: string;
  shadowTlsPassword?: string;
  acmeEmail?: string;
  acmeDns?: string;
  acmeDnsKey?: string;
  acmeDnsSecret?: string;
  /** List output only: DNS credentials are stored but not returned. */
  acmeDnsSet?: boolean;
}

export interface InboundProbe {
  ok: boolean;
  skipped?: boolean;
  latencyMs?: number;
  /** 通过节点 agent 探测时的丢包率。 */
  lossPct?: number;
  /** 探测发起方（如"浙江移动"）；空表示面板服务器。 */
  from?: string;
  error?: string;
  checkedAt: number;
  /** 各测试点的延迟结果（节点延迟功能）。 */
  points?: InboundProbePoint[];
}

export interface InboundProbePoint {
  name: string;
  /** 在设置中固定显示在卡片上。 */
  pinned?: boolean;
  ok: boolean;
  latencyMs?: number;
  lossPct?: number;
  error?: string;
  /** 未测标记（R7-006）：未实测点位，ok=false 但非不通，走中性呈现。 */
  untested?: boolean;
  /**
   * 部分未测标记（R8-024）：点位值只含实测腿、至少一腿未测，总值
   * 为部分和，呈现须与全实测总值区分（如附「部分未测」注记）。
   */
  partialUntested?: boolean;
  /** 到该测试点的回程路由，如"电信 CN2 GIA"（第四批填充）。 */
  route?: string;
  /** The IPv6 return route of a dual-stack node, when traced. */
  routeV6?: string;
}

export interface InboundApiItem {
  id: number;
  kernelId: number;
  kernelType: string;
  kernelStatus: string;
  /** Imported node: not deployed by the panel, only relayed and shared. */
  external: boolean;
  /** Remote subscription the imported node came from. */
  sourceId?: number;
  sourceName?: string;
  /** Imported nodes: protocol summary and flattened parameters. */
  importedSummary?: string;
  importedParams?: [string, string][];
  nodeId: number;
  nodeName: string;
  nodeServerIp: string;
  name: string;
  protocol: string;
  listen: string;
  port: number;
  network: string;
  settings: InboundSettings;
  transport: InboundTransport;
  security: InboundSecurity;
  extra: string;
  shareAddressMode?: string;
  shareAddress?: string;
  shareHost: string;
  remark: string;
  relayOnly: boolean;
  relayCount: number;
  /** IRL-7: relays whose backing forward is deleted/paused. */
  relayInvalidCount?: number;
  acceptProxyProtocol: boolean;
  relayWhitelist: boolean;
  whitelistExtra: string;
  enabled: boolean;
  uploadBytes: number;
  downloadBytes: number;
  createdTime: number;
  updatedTime: number;
  /** Last reachability check of an imported node, from the panel. */
  probe?: InboundProbe;
  /** Inbound this one's traffic is chained through; 0 leaves directly. */
  outboundId: number;
  outboundName?: string;
  /** The chain target was deleted; traffic is dropped until changed. */
  outboundMissing?: boolean;
  /** 分流 rules, tried in order before the default exit. */
  splitRules: SplitRule[];
  /** Local egress address family, independent of the inbound listener. */
  outboundIpStrategy?:
    | "auto"
    | "ipv4_only"
    | "ipv6_only"
    | "prefer_ipv4"
    | "prefer_ipv6";
  /** Legacy companion-era metering switch, stored as-is. The backend
   * accepts it on save but ignores it — it no longer produces
   * metering; it only marks an origin for the migration hint. */
  meteringEnabled: boolean;
  /** In-place metering is currently live for this origin (switch on
   * and the kernel's current config acknowledged by the agent). */
  meteringActive: boolean;
  /**
   * In-place per-subscription SS users switch (Xray / sing-box SS,
   * SS2022 + legacy). Sent by the backend in the inbound view.
   */
  ssSubscriptionUsers: boolean;
  /** Per-inbound idle timeout (seconds) for Xray (policy connIdle); 0 = unset (Xray default 300s), -1 = unlimited (renders as 31536000 = 365d). */
  connIdleSeconds: number;
  /**
   * Decrypt-failures output only (R3-P1-1): the row's previously
   * encrypted server-secret field names that must be re-recorded
   * (no values), and whether the non-secret snapshot parsed
   * completely — false means the row JSON itself is damaged and
   * the panel must offer delete only, never re-record.
   */
  encryptedFields?: string[];
  snapshotOk?: boolean;
}

export interface InboundMutationPayload {
  id?: number;
  nodeId?: number;
  kernelType?: string;
  name: string;
  protocol: string;
  listen: string;
  port: number;
  settings: InboundSettings;
  transport: InboundTransport;
  security: InboundSecurity;
  extra: string;
  shareHost: string;
  shareAddressMode?: string;
  remark: string;
  relayOnly: boolean;
  acceptProxyProtocol: boolean;
  relayWhitelist: boolean;
  whitelistExtra: string;
  outboundId: number;
  splitRules: SplitRule[];
  outboundIpStrategy?:
    | "auto"
    | "ipv4_only"
    | "ipv6_only"
    | "prefer_ipv4"
    | "prefer_ipv6";
  enabled?: boolean;
  /** Legacy companion-era metering switch; accepted but ignored by
   * the backend — the frontend no longer sends it. Omitted keeps the
   * stored value. */
  meteringEnabled?: boolean;
  /** In-place per-subscription SS users switch; omitted keeps the stored value. */
  ssSubscriptionUsers?: boolean;
  /** Per-inbound idle timeout (seconds) for Xray; 0 clears it (Xray default 300s), -1 = unlimited (renders as 31536000). */
  connIdleSeconds?: number;
}

export interface InboundShareEntry {
  name: string;
  kind: "direct" | "relay";
  host: string;
  port: number;
  uri: string;
  surge: string;
}

/**
 * Query for GET /node/connlog: one page of a node's connection log,
 * newest first. The backend answers
 * `{rows, total, enabled, dropped, retentionDays}`; `offset`/`limit`
 * drive server-side paging (no size+1 probe).
 */
export interface NodeConnLogQuery {
  nodeId: number;
  ip?: string;
  offset?: number;
  limit?: number;
}

/**
 * One node connection-log row. Times are epoch milliseconds on the
 * collecting machine. `durationMs`/`endTime` stay empty while the
 * connection is open; `event_only` rows (Xray degradation, ruling
 * 2026-11-10 (a)) never carry a duration.
 */
export interface NodeConnLogItem {
  clientIp: string;
  /** Raw previous hop, only when the stack exposes both addresses. */
  peerIp?: string | null;
  clientPort?: number | null;
  /** Local port the client connected to (parsed from the record). */
  localPort?: number | null;
  /** Entry service / inbound the connection arrived through. */
  entryName?: string | null;
  network?: "tcp" | "udp" | string;
  sessionKind?:
    | "tcp_conn"
    | "udp_session"
    | "kernel_session"
    | "event_only"
    | string;
  startTime: number;
  endTime?: number | null;
  durationMs?: number | null;
  status: "open" | "closed" | "interrupted" | string;
}

/**
 * One page of a node's connection log. `enabled` is the server-side
 * collection switch for this node (false = the modal shows the
 * not-enabled state even when the list state is stale); `dropped` is
 * the node's cumulative collector drop count and `retentionDays` the
 * current retention window, both for the modal footer.
 */
export interface NodeConnLogData {
  rows: NodeConnLogItem[];
  total: number;
  /** 节点采集开关实值（服务端）；弹窗以此兜底校验列表态。 */
  enabled?: boolean;
  /** 该节点累计采集丢弃数（入口机缓冲溢出时丢事件）；页脚据此提示日志可能不完整。 */
  dropped?: number;
  /** 当前保留期（天，面板配置 connlog_retention_days）。 */
  retentionDays?: number;
}

/**
 * Readiness for GET /node/connlog-readiness: whether this node's
 * connection log is actually collecting, not just switched on.
 * `readiness` is ready (switch on + agent supported + online +
 * rows already reported — rows are the only panel-side proof the
 * agent is collecting) / off (master or node switch off) /
 * not_ready (a definite blocker: nftables mode, agent too old,
 * node offline) / unknown (agent version unknown, or no rows yet
 * so effectiveness cannot be confirmed). `lastPush` is always
 * unknown: the panel persists no record of runtime-config
 * redeploy results, and the restart-schedule push fields must
 * not be read as a runtime-push record. `connLogEnabled` is an
 * int (0/1) from the backend — read it with === 1, never as a
 * boolean.
 */
export interface NodeConnLogReadiness {
  nodeId: number;
  agentVersion: string;
  agentSupport: "supported" | "unsupported" | "unknown" | string;
  agentMinVersion: string;
  masterEnabled: boolean;
  connLogEnabled: number;
  online: boolean;
  forwardMode?: string;
  lastPush: {
    status: string;
    pushedAt: number | null;
    source: string;
    note: string;
  };
  lastRowAt: number | null;
  readiness: "ready" | "off" | "not_ready" | "unknown" | string;
  reason: string;
  reasons?: string[] | null;
}

/**
 * Result of POST /node/connlog-repush: a synchronous full
 * runtime redeploy of the node (same funnel the connlog toggle
 * uses). `redeployed` is true only when the redeploy returned
 * success; a failure comes back as a non-zero envelope code,
 * never as a silent success. A code 0 with `redeployed` false
 * is queued pending (node offline at push time — see the
 * envelope `warning`), not a failure (R5-B-01).
 */
export interface NodeConnLogRepushResult {
  nodeId: number;
  redeployed: boolean;
  tunnelCount: number;
  forwardCount: number;
}

export interface InboundRelayApiItem {
  id: number;
  inboundId: number;
  forwardId: number;
  name: string;
  shareHost: string;
  managed: boolean;
  mode: "port" | "tunnel";
  forwardName: string;
  forwardStatus: number;
  forwardExists: boolean;
  tunnelId: number;
  tunnelName: string;
  remoteAddr: string;
  entries: { Host: string; Port: number }[];
  createdTime: number;
  /** Last measurement of the line, when made. */
  latency?: RelayLatency;
}

/** One leg of a relay line, measured from its first node. */
export interface RelayHop {
  from: string;
  to: string;
  ok: boolean;
  latencyMs?: number;
  lossPct?: number;
  error?: string;
  /**
   * 未测标记（R7-006）：目标段为 UDP 基协议段时本腿未实测，
   * ok=false 是未测而非不通，呈现层须走中性「未测」形态。
   */
  untested?: boolean;
}

/**
 * A relay line's estimated latency to each reference point: the entry
 * node's latency plus every leg to the landing. Without reference points
 * the only point is the path itself.
 */
export interface RelayLatency extends InboundProbe {
  entry?: string;
  entryNodeId?: number;
  hops: RelayHop[];
  pathMs?: number;
  /** 部分未测标记（R8-024）：pathMs 只含实测腿、至少一腿未测时为真。 */
  partialUntested?: boolean;
}

export interface SubInfoApiData {
  token: string;
  path: string;
}

/** 回程路由追踪的一跳。 */
export interface NodeRouteHop {
  ttl: number;
  ip?: string;
  rttMs?: number;
  /** 所属骨干网：CN2、163、4837、9929、CMI。 */
  net?: string;
}

export interface NodeRoutePoint {
  name: string;
  route?: string;
  reached: boolean;
  /** "IPv6" when traced over IPv6. */
  family?: string;
  hops?: NodeRouteHop[];
  error?: string;
  /** A dual-stack node's IPv6 trace to the same point. */
  ipv6?: NodeRoutePoint;
}

export interface NodeRoute {
  checkedAt: number;
  points: NodeRoutePoint[];
}

export interface LatencyTrendPoint {
  name: string;
  /** Averaged buckets; ms is null when every probe in it failed. */
  samples: { t: number; ms: number | null; lossPct: number }[];
  avgMs: number;
  maxMs: number;
  lossPct: number;
}

export interface LatencyTrend {
  since: number;
  until: number;
  points: LatencyTrendPoint[];
}

export interface NodePortMuxRule {
  sni: string;
  target: string;
  proxyProtocol?: boolean;
  remark?: string;
}

export interface NodePortMuxInboundBinding {
  id: number;
  name: string;
  kernelType: string;
  protocol: string;
  sni: string;
  muxPort: number;
  enabled: boolean;
}

export interface NodePortMuxApiData {
  nodeId: number;
  enabled: boolean;
  listen: string;
  port: number;
  rules: NodePortMuxRule[];
  fallbackTarget: string;
  fallbackProxy: boolean;
  status: string;
  lastError: string;
  synced: boolean;
  updatedTime: number;
  inbounds: NodePortMuxInboundBinding[];
}

export interface NodePortMuxSavePayload {
  nodeId: number;
  enabled: boolean;
  listen: string;
  port: number;
  rules: NodePortMuxRule[];
  fallbackTarget: string;
  fallbackProxy: boolean;
}
