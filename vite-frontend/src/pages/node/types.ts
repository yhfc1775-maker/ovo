import { type NodeRenewalCycle } from "@/pages/node/renewal";
import { type NodeSystemInfo } from "@/pages/node/system-info";
import { type InboundProbe } from "@/api/types";

/** Shapes used by the node page. */
export interface Node {
  id: number;
  inx?: number;
  name: string;
  /** 节点到各延迟测试点的延迟。 */
  latency?: InboundProbe;
  /** 节点自选的测试点；null 表示跟随全局默认。 */
  latencyTargets?: { points: string[]; pinned: string[] } | null;
  // 后端 nullable* 下发：无值时为 null（列表经 any 映射透传，须按可空声明，B2 变体同步）。
  remark?: string | null;
  /** 展示分组标签（纯展示）：空/缺失＝未分组，节点页据此分段展示。 */
  displayGroup?: string | null;
  expiryTime?: number | null;
  renewalCycle?: NodeRenewalCycle | null;
  expiryReminderDismissed?: number;
  ip: string;
  serverIp: string;
  connectionIp?: string;
  connectedAt?: number;
  restartLoading?: boolean;
  dispatchReceipt?: { status: string; message: string };
  serverIpV4?: string | null;
  serverIpV6?: string | null;
  port: string;
  tcpListenAddr?: string;
  udpListenAddr?: string;
  extraIPs?: string | null;
  version?: string | null;
  /** Panel-issued tunnel TLS certificate freshness: remaining days. */
  tunnelTLSCertDaysLeft?: number;
  /** A4-V-06 升级/回退落地核验（后端仅回 pending/failed，landed 不下发）：failed 时版本行下显示未落地标记。 */
  upgradeVerification?: {
    dispatchStatus?: string;
    reason?: string;
    retryBlockedReason?: string;
    kind: string; // upgrade | rollback | restart
    targetVersion: string;
    status: string; // pending | failed
    observedVersion?: string;
    fromVersion?: string;
    dispatchedAt?: number;
    deadlineAt?: number;
  } | null;
  /** C4-G2 待卸载登记状态（后端 attachNodeUninstallStates 透出）：
   * issued/acked/succeeded/failed/unconfirmed；无登记时无字段。
   * unavailable 表示读取失败，不能推断有无卸载；附安全的重试提示。
   * failed/unconfirmed 附 uninstallReason。UI 不许合并成「已删除」。 */
  uninstallState?: string;
  uninstallReason?: string;
  http?: number; // 0 关 1 开
  tls?: number; // 0 关 1 开
  socks?: number; // 0 关 1 开
  /** 定时重启 agent 服务（保险丝，默认关）：restartTime 为节点本机时间 HH:MM，jitter 为随机抖动分钟数。 */
  restartEnabled?: number; // 0 关 1 开
  restartTime?: string;
  restartJitterMinutes?: number;
  /** 重启模式：daily＝每天 restartTime 触发（默认）；interval＝每 restartIntervalMinutes 分钟触发一次。 */
  restartMode?: string;
  restartIntervalMinutes?: number;
  /** 定时重启下发结果（后端 node/list 透出，R18-E2-01）：pending＝
   * 已保存未下发（离线保存，等节点上线补发）/applied＝agent 已确认
   * /failed＝下发失败（原因见 restartPushError）；restartPushedAt
   * 为最近一次下发尝试的 UnixMilli。只凭 restartEnabled 渲染
   * 「已启用」会撒谎——failed 时计时器根本没落到节点；空串只剩
   * 存量旧行（下发结果字段上线前已开启的节点），按未知处理。 */
  restartPushStatus?: string;
  restartPushError?: string;
  restartPushedAt?: number;
  /** 节点连接日志总开关（默认关）：关时本节点不采集连接记录；开后新连接开始记录。后端列表下发 int（0 关 1 开），与 restartEnabled 同款，不得按 boolean 读——1 === true 恒假，刷新即现原形。 */
  connLogEnabled?: number;
  /** 节点级入站白名单总开关（默认关）：开时本节点全部入站只放行中转机、本机与 whitelistExtra 中的 IP/网段。后端列表下发 int（0 关 1 开），同款不得按 boolean 读。 */
  whitelistEnabled?: number;
  /** 节点级入站白名单额外放行：逗号分隔的 IP 与 CIDR（与入站表单 whitelistExtra 同口径）；关开关时保留不清空。 */
  whitelistExtra?: string;
  /** IX 专线标记（C-C2-01，默认关）：开表示该节点位于只能走非 TLS
   * 传输的 IX 专线链路上；标记后隧道写面拒绝 TLS 系段协议、入站写面
   * 与下发面拒绝 security != none。后端列表下发 int（0 关 1 开），
   * 与 connLogEnabled 同款，不得按 boolean 读。 */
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
  /** 与本节点共用整机网卡计数的其他节点 ID（A-低-5）：同机多 agent 时本月流量只计一次。 */
  nicSharedWith?: number[];
  /** 转发面会话无进展拆除阈值（秒，保险丝，默认关）：0＝不拆；>0 时只拆双向零流量满该秒数的会话。 */
  idleTimeoutSeconds?: number;
  /** 入口判死窗口（秒，默认关）：0＝关；>0 时客户端方向零字节满该秒数且数据无人签收才拆。 */
  edgeIdleTimeoutSeconds?: number;
  /** 中途兜底窗口（秒，默认关）：0＝关；>0 时源头沉默满该秒数且服务器仅滴流才拆。 */
  backstopIdleTimeoutSeconds?: number;
  /** 兜底滴流速率上限（字节/秒）：0＝agent 默认（256）。 */
  backstopTrickleBps?: number;
  status: number;
  forwardMode?: "agent" | "nftables";
  sshConfig?: {
    host?: string;
    port?: number;
    username?: string;
    authType?: "password" | "private_key";
    password?: string;
    privateKey?: string;
    passphrase?: string;
    sudoMode?: "none" | "sudo" | "sudo_su";
    /** C3-02：已钉入的 SSH 主机密钥指纹（SHA256:…）；缺失＝未钉入。 */
    hostKeyFingerprint?: string;
  } | null;
  interfaceName?: string | null;
  connectionStatus: "online" | "offline";
  systemInfo?: NodeSystemInfo | null;
  copyLoading?: boolean;
  upgradeLoading?: boolean;
  rollbackLoading?: boolean;
}

export interface NodeForm {
  id: number | null;
  name: string;
  remark: string;
  displayGroup: string;
  expiryTime: number;
  renewalCycle: NodeRenewalCycle;
  serverHost: string;
  serverIpV4: string;
  serverIpV6: string;
  port: string;
  tcpListenAddr: string;
  udpListenAddr: string;
  interfaceName: string;
  extraIPs: string;
  forwardMode: "agent" | "nftables";
  sshHost: string;
  sshPort: string;
  sshUsername: string;
  sshAuthType: "password" | "private_key";
  sshPassword: string;
  sshPrivateKey: string;
  sshPassphrase: string;
  sshSudoMode: "none" | "sudo" | "sudo_su";
  http: number; // 0 关 1 开
  tls: number; // 0 关 1 开
  socks: number; // 0 关 1 开
  idleTimeoutSeconds: number; // 会话无进展拆除阈值（秒），0＝关闭（默认）
  edgeIdleTimeoutSeconds: number; // 入口判死窗口（秒），0＝关闭（默认），推荐 ≥900
  backstopIdleTimeoutSeconds: number; // 中途兜底窗口（秒），0＝关闭（默认），推荐 ≥3600
  backstopTrickleBps: number; // 兜底滴流速率上限（字节/秒），0＝agent 默认（256）
}

export type NodeTab = "local";

export type NodeExpiryState =
  | "permanent"
  | "healthy"
  | "expiringSoon"
  | "expired";

export type NodeFilterMode = "all" | "expiringSoon" | "expired" | "withExpiry";
