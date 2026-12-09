package handler

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"log"
	"net"
	"net/http"
	"net/url"
	"regexp"
	"slices"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	runtimenft "go-backend/internal/runtime/nftables"
	"go-backend/internal/store/model"
	"go-backend/internal/ws"
)

var errForwardNotFound = errors.New("forward not found")

// EF-NEW-12：隧道级定型业务错误哨兵。Error() 文本与旧 errors.New
// 文案逐字一致（调用方原有的文案匹配/日志/回执不受影响），判型
// 一律走 errors.Is，不再扫文案。
var errTunnelNotFound = errors.New("隧道不存在")

var errTunnelConfigIncomplete = errors.New("隧道配置不完整")

// S-04: 节点离线错误，携带离线节点ID列表
// 用于删除转发时明确告知调用方哪些节点未清理，避免静默成功
type nodeOfflineError struct {
	nodeIDs []int64
}

func (e *nodeOfflineError) Error() string {
	return fmt.Sprintf("S-04: 节点离线，转发未完全删除，离线节点: %v", e.nodeIDs)
}

// IsNodeOfflineError 判断是否为节点离线错误
func IsNodeOfflineError(err error) bool {
	var target *nodeOfflineError
	return errors.As(err, &target)
}

// nodeOfflineAction selects the user-facing tail clause for a translated
// nodeOfflineError: what the failed operation left behind and what the
// operator should do next.
type nodeOfflineAction int

const (
	nodeOfflineDelete nodeOfflineAction = iota
	nodeOfflinePause
	nodeOfflineResume
	// nodeOfflineResumeActive 是恢复失败时转发本就未暂停的形态
	// （EF-R4-NEW-08）：不得谎称“仍处于暂停”，只说未恢复。
	nodeOfflineResumeActive
)

// translateNodeOfflineError converts a *nodeOfflineError into plain
// user-facing text: node names via h.nodeLabel (DB-ID fallback) instead
// of bare IDs, no internal "S-04" code, and the state it leaves behind
// (record kept, still running; retry after reconnect for all actions —
// agent forwards are redeployed on reconnect, so no auto-cleanup is
// promised for deletes). Any other error passes through unchanged, so
// IsNodeOfflineError / shouldDeferTunnelRuntimeApplyError matching on the
// typed value upstream is unaffected: translate only at the point where
// the error is written into a user receipt, never on an error that still
// flows into classification. nodeOfflineError.Error() itself is untouched.
func (h *Handler) translateNodeOfflineError(err error, action nodeOfflineAction) error {
	var offErr *nodeOfflineError
	if !errors.As(err, &offErr) {
		return err
	}
	names := make([]string, 0, len(offErr.nodeIDs))
	for _, id := range offErr.nodeIDs {
		names = append(names, "「"+h.nodeLabel(id)+"」")
	}
	var tail string
	switch action {
	case nodeOfflinePause:
		tail = "转发未暂停、仍在运行；节点重连后请重试"
	case nodeOfflineResume:
		tail = "转发未恢复、仍处于暂停；节点重连后请重试"
	case nodeOfflineResumeActive:
		tail = "转发未恢复；节点重连后请重试"
	default:
		tail = "转发记录已保留、转发仍在运行；节点重连后请重新删除，或用强制删除只删面板记录"
	}
	if len(names) == 0 {
		return fmt.Errorf("节点离线，%s", tail)
	}
	return fmt.Errorf("节点%s离线，%s", strings.Join(names, "、"), tail)
}

type forwardRecord = model.ForwardRecord
type tunnelRecord = model.TunnelRecord
type forwardPortRecord = model.ForwardPortRecord
type nodeRecord = model.NodeRecord

type chainNodeRecord = model.ChainNodeRecord

type forwardRuntimeLimiters struct {
	TrafficLimiter string
	ConnLimiter    string
}

type forwardLimiterConfig struct {
	Name   string
	Limits []string
}

type diagnosisTarget struct {
	Address string
	IP      string
	Port    int
}

type diagnosisWorkItem struct {
	fromNodeID   int64
	targetIP     string
	targetPort   int
	description  string
	metadata     map[string]interface{}
	toNode       chainNodeRecord
	hasChainHop  bool
	ipPreference string
	protocol     string
	// decorate（可空）：结果项产出后由 runDiagnosisWorkItems 统一
	// 调用，供构造方并入附加字段/改写文案（RV3-01：nft applied 的
	// 探测项并入规则字段、给 message 加规则状态前缀——非流式与
	// 流式两面经同一执行器产出，装饰必须在此单点生效）。
	decorate func(item map[string]interface{})
}

type diagnosisExecOptions struct {
	commandTimeout time.Duration
	pingTimeoutMS  int
	pingCount      int
	timeoutMessage string
}

type diagnosisProgress struct {
	Total     int `json:"total"`
	Completed int `json:"completed"`
	Success   int `json:"success"`
	Failed    int `json:"failed"`
	// Unverified 是 UDP 未验证项的单列计数（R6-L4-01）：未验证项
	// 既不计成功也不计失败，成败聚合口径在 countDiagnosisResult
	// 单点收口，流式/非流式/汇总三处共用。
	Unverified int `json:"unverified,omitempty"`
}

// countDiagnosisResult 把一个结果项计入进度：Completed 恒 +1；
// 未验证项（unverified=true）只进 Unverified 列、不参与成败；
// 其余按 success 分成功/失败。全部诊断进度计数（runDiagnosis
// WorkItems 的流式进度、summarizeDiagnosisProgress 的 done 汇总、
// 转发流式 statusItems 前缀）必须经此单点，不得再各自按
// success 二分——否则 UDP 项会被误计为失败（R6-L4-01）。
func countDiagnosisResult(progress *diagnosisProgress, item map[string]interface{}) {
	progress.Completed++
	switch {
	case asBool(item["unverified"], false):
		progress.Unverified++
	case asBool(item["success"], false):
		progress.Success++
	default:
		progress.Failed++
	}
}

type diagnosisItemEmitter func(index int, item map[string]interface{}, progress diagnosisProgress)

func (h *Handler) buildDiagnosisStreamStartItems(workItems []diagnosisWorkItem) []map[string]interface{} {
	if len(workItems) == 0 {
		return []map[string]interface{}{}
	}

	nodeCache := map[int64]*nodeRecord{}
	items := make([]map[string]interface{}, 0, len(workItems))
	for _, workItem := range workItems {
		targetIP := strings.TrimSpace(workItem.targetIP)
		targetPort := workItem.targetPort
		if workItem.hasChainHop && workItem.toNode.Port > 0 {
			fromNode, _ := h.cachedNode(nodeCache, workItem.fromNodeID)
			targetNode, err := h.cachedNode(nodeCache, workItem.toNode.NodeID)
			if err == nil {
				resolvedIP, resolvedPort, resolveErr := resolveChainProbeTarget(fromNode, targetNode, workItem.toNode.Port, workItem.ipPreference, workItem.toNode.ConnectIP)
				if resolveErr == nil {
					targetIP = resolvedIP
					targetPort = resolvedPort
				}
			}
		}
		// L4-07：占位项也不编造端口——链行无真实监听口（port≤0）时
		// 不走解析器回退链、保持 0，最终结果项由 appendChainHopDiagnosis
		// 的守卫以「未分配监听端口」失败项替换本占位项（旧实现填 443）。

		nodeName := fmt.Sprintf("node_%d", workItem.fromNodeID)
		if node, err := h.cachedNode(nodeCache, workItem.fromNodeID); err == nil && strings.TrimSpace(node.Name) != "" {
			nodeName = node.Name
		}

		item := map[string]interface{}{
			"success":     false,
			"diagnosing":  true,
			"description": workItem.description,
			"nodeName":    nodeName,
			"nodeId":      strconv.FormatInt(workItem.fromNodeID, 10),
			"targetIp":    targetIP,
			"targetPort":  targetPort,
			"message":     "诊断中...",
		}
		for key, value := range workItem.metadata {
			item[key] = value
		}
		items = append(items, item)
	}

	return items
}

const diagnosisMaxConcurrency = 8

const (
	defaultNodeCommandTimeout  = 6 * time.Second
	diagnosisCommandTimeout    = 30 * time.Second
	diagnosisRequestTimeout    = 2 * time.Minute
	diagnosisCommandTimeoutMsg = "诊断超时（30秒）"
	diagnosisRequestTimeoutMsg = "诊断超时（2分钟）"
)

func (h *Handler) resolveForwardAccess(r *http.Request, forwardID int64) (*forwardRecord, int64, int, error) {
	userID, roleID, err := userRoleFromRequest(r)
	if err != nil {
		return nil, 0, 0, err
	}
	forward, err := h.ensureForwardAccessByActor(userID, roleID, forwardID)
	if err != nil {
		return nil, userID, roleID, err
	}
	return forward, userID, roleID, nil
}

// isForwardPendingDelete 判定转发是否为 pending-delete 状态（R5-B3 D1-001）。
// D15：所有"激活类"路径必须显式调用此守卫，禁止复活 pending 行。
func isForwardPendingDelete(forward *forwardRecord) bool {
	return forward != nil && forward.Status == model.ForwardStatusPendingDelete
}

// ActivateForwardIfNotPending 是 UpdateForwardStatus(id, 1, ...) 的语义化封装
// （R5-B5 D15）。所有把 status 写成 1（active）的路径必须走此函数，
// pending-delete 行会被拒绝并返回哨兵错误，调用方不得忽略。
var errForwardPendingDelete = errors.New("forward is pending delete")

func (h *Handler) ActivateForwardIfNotPending(forwardID int64, now int64) error {
	if h == nil || h.repo == nil {
		return errors.New("handler not initialized")
	}
	// F-02：原子条件更新——检查与写入合一（WHERE status<>2），
	// 消除先读后写的 TOCTOU：并发删除已置 pending 的行不再被复活。
	updated, err := h.repo.UpdateForwardStatusIfNotPending(forwardID, model.ForwardStatusActive, now)
	if err != nil {
		return markRepoError(err)
	}
	if updated {
		return nil
	}
	// 0 行受影响：行不存在或已 pending-delete，读一次区分。
	forward, readErr := h.getForwardRecord(forwardID)
	if readErr != nil {
		return readErr
	}
	if isForwardPendingDelete(forward) {
		return errForwardPendingDelete
	}
	// 行存在且非 pending（已是 active 且 updated_time 恰与 now
	// 相同致驱动报 0 行）：激活后置条件已成立，按成功返回。
	return nil
}

func (h *Handler) ensureForwardAccessByActor(actorUserID int64, actorRole int, forwardID int64) (*forwardRecord, error) {
	forward, err := h.getForwardRecord(forwardID)
	if err != nil {
		return nil, err
	}
	// R5-B3 D1-001 矩阵 #10: pending-delete 行对用户/管理员详情隐藏，视为不存在（编辑/查看/再次删除都不可达）。
	if isForwardPendingDelete(forward) {
		return nil, errForwardNotFound
	}
	if actorRole != 0 && forward.UserID != actorUserID {
		return nil, errForwardNotFound
	}
	return forward, nil
}

func (h *Handler) ensureTunnelPermission(userID int64, roleID int, tunnelID int64) error {
	// 授权判定与备份导入尾 sweep 共用 repo 的同一实现（管理员恒
	// 授权、其余角色须 status=1 授权行），见
	// repo.UserTunnelUseAuthorized（R3-D-01 判定同源）。
	ok, err := h.repo.UserTunnelUseAuthorized(userID, roleID, tunnelID)
	if err != nil {
		return markRepoError(err)
	}
	if !ok {
		return errors.New("你没有该隧道的权限")
	}
	return nil
}

func (h *Handler) getForwardRecord(forwardID int64) (*forwardRecord, error) {
	fr, err := h.repo.GetForwardRecord(forwardID)
	if err != nil {
		return nil, markRepoError(err)
	}
	if fr == nil {
		return nil, errForwardNotFound
	}
	return fr, nil
}

func (h *Handler) getTunnelRecord(tunnelID int64) (*tunnelRecord, error) {
	tr, err := h.repo.GetTunnelRecord(tunnelID)
	if err != nil {
		return nil, markRepoError(err)
	}
	if tr == nil {
		return nil, errTunnelNotFound
	}
	return tr, nil
}

// getTunnelRecordRaw is the unnormalized variant of getTunnelRecord
// (R4X-004): write-back paths that read the old row to backfill absent
// fields must use it, so stored zero values survive the round trip.
func (h *Handler) getTunnelRecordRaw(tunnelID int64) (*tunnelRecord, error) {
	tr, err := h.repo.GetTunnelRecordRaw(tunnelID)
	if err != nil {
		return nil, markRepoError(err)
	}
	if tr == nil {
		return nil, errTunnelNotFound
	}
	return tr, nil
}

func (h *Handler) listForwardsByTunnel(tunnelID int64) ([]forwardRecord, error) {
	rows, err := h.repo.ListForwardsByTunnel(tunnelID)
	if err != nil {
		return nil, markRepoError(err)
	}
	return rows, nil
}

func (h *Handler) listForwardPorts(forwardID int64) ([]forwardPortRecord, error) {
	// R2-F4-01：纯仓储直通，标记后由调用方守卫泛化。
	ports, err := h.repo.ListForwardPorts(forwardID)
	if err != nil {
		return nil, markRepoError(err)
	}
	return ports, nil
}

func (h *Handler) getNodeRecord(nodeID int64) (*nodeRecord, error) {
	n, err := h.repo.GetNodeRecord(nodeID)
	if err != nil {
		return nil, markRepoError(err)
	}
	if n == nil {
		return nil, errors.New("节点不存在")
	}
	return n, nil
}

func (h *Handler) resolveUserTunnelAndLimiter(userID, tunnelID int64) (int64, *int64, *int, error) {
	info, err := h.repo.ResolveUserTunnelAndLimiter(userID, tunnelID)
	if err != nil {
		return 0, nil, nil, markRepoError(err)
	}
	if info == nil {
		return 0, nil, nil, nil
	}
	return info.UserTunnelID, info.LimiterID, info.Speed, nil
}

func (h *Handler) listUserTunnelIDs(userID, tunnelID int64) ([]int64, error) {
	rows, err := h.repo.ListUserTunnelIDs(userID, tunnelID)
	if err != nil {
		return nil, markRepoError(err)
	}
	return rows, nil
}

func (h *Handler) listUserTunnelIDsByUser(userID int64) ([]int64, error) {
	rows, err := h.repo.ListUserTunnelIDsByUser(userID)
	if err != nil {
		return nil, markRepoError(err)
	}
	return rows, nil
}

// offlineSkipWarningMarker 是 syncForwardServicesWithWarnings 在某入口
// 节点离线/超时、跳过该节点下发时写入 warnings 的用户可见文案（见下）。
// 它只是文案，不再是判型依据：离线跳过改走结构化信号——函数第三个
// 返回值 skippedOfflineNodeIDs（X-NEW-01）。调用方不得再扫 warnings
// 文本识别跳过（文案一改或别处文案巧合都会误判）。
const offlineSkipWarningMarker = "不在线，已跳过下发"

func (h *Handler) syncForwardServices(forward *forwardRecord, method string, allowFallbackAdd bool) error {
	_, _, err := h.syncForwardServicesWithWarnings(forward, method, allowFallbackAdd)
	return err
}

// appendSkippedOfflineNodeID adds nodeID to the typed offline-skip
// set (X-NEW-01) without duplicates: one entry node can be skipped
// from several legs of the same sync (limiter legs, push loop, pause
// path, realm branch), and callers/tests read the set, not a multiset.
func appendSkippedOfflineNodeID(skipped []int64, nodeID int64) []int64 {
	if nodeID <= 0 || slices.Contains(skipped, nodeID) {
		return skipped
	}
	return append(skipped, nodeID)
}

// syncForwardServicesWithWarnings pushes a forward's services to its
// entry nodes, returning the user-facing warnings, the IDs of the entry
// nodes skipped because they were offline/unreachable, and an error.
// The skipped-node set is the typed offline-skip signal (X-NEW-01):
// redeployLocalNodeRuntime reads it to tell "this node was skipped,
// retry in 30s" apart from a successful push — the warnings text is
// only a receipt, never a classifier.
func (h *Handler) syncForwardServicesWithWarnings(forward *forwardRecord, method string, allowFallbackAdd bool, oldForwards ...*forwardRecord) ([]string, []int64, error) {
	// skippedOfflineNodeIDs collects the entry-node IDs skipped for
	// offline/timeout below (limiter legs + push loop + pause path +
	// realm branch); it is returned alongside every return so a
	// caller on the error path sees the skips that already happened too.
	var skippedOfflineNodeIDs []int64
	if h == nil || forward == nil {
		return nil, nil, errors.New("invalid forward sync context")
	}
	// R20-X-01 ①：可选的更新前快照。仅当调用方持有更新前的转发记录
	// 时传入（forwardUpdate / 批量换隧道 / 隧道删除决议）；无快照的
	// 重推路径（创建、限速重同步、relay 修复）传空，不触发清理。
	var oldForward *forwardRecord
	if len(oldForwards) > 0 {
		oldForward = oldForwards[0]
	}
	// R5-B3 D1-001 补充 D 兜底：pending-delete 行不得被任何同步路径触碰
	//（删除流程由 pending 机制接管）。直接调用 getForwardRecord 的后台路径
	//（如 relay 修复）可能绕过 ensureForwardAccessByActor 的过滤。
	if isForwardPendingDelete(forward) {
		return nil, nil, nil
	}

	// Reconnect, engine switches and restored rules share this policy funnel.
	publicOnly, policyErr := h.forwardTargetPublicOnly(forward)
	if policyErr != nil {
		return nil, nil, policyErr
	}
	copyForward := *forward
	copyForward.TargetPolicy = newForwardTargetPolicy(1, !publicOnly)
	forward = &copyForward

	tunnel, err := h.getTunnelRecord(forward.TunnelID)
	if err != nil {
		return nil, nil, err
	}
	// FIX-UDP-ENTRY (a)：ShadowTLS 前置 SS 入站作中转落地时 UDP
	// 静默丢弃——警告随本函数的既有 warnings 回执通道上行（各
	// 分支在下方分别并入），不静默、不阻断同步。
	shadowWarnings := h.shadowTLSUDPWarningsForForward(forward)
	// FIX-UDP-FIX5 (R1)：PROXY 发送侧守卫——send>0 且目标可解析
	// 到接不住 PROXY 头的入站时，警告随同一通道上行（创建/更新/
	// 中转内同步三面共用本漏斗，一处并入即全覆盖）；只警告、不
	// 改值、不阻断同步，见 proxyProtocolSendWarningsForForward。
	proxyWarnings := h.proxyProtocolSendWarningsForForward(forward)
	nftMode, entryNodeIDs, err := h.tunnelUsesNftables(forward.TunnelID)
	if err != nil {
		return nil, nil, err
	}
	if nftMode {
		// R35-FIX-F01：realm 隧道绝不能走 nft 分支——nft 分支优先于
		// realm 分支会使 realm 配置不被触碰。realm 隧道入口含 nft
		// 节点即为混合态（validateRealmTunnelTx 禁止该组合），拒绝
		// 而不是静默按 nft 下发。
		if tunnelIsRealm(tunnel) {
			return nil, nil, fmt.Errorf("隧道 %d 使用 realm 引擎，入口节点不能为 nftables 模式", forward.TunnelID)
		}
		// R18-C3-03：此处无 BindIP 在手（分发点只校验隧道与目标），
		// 传 ""；混用族由渲染层 ValidatePlan 兜底。
		if err := h.validateNftablesForwardRequest(tunnel, forward.RemoteAddr, entryNodeIDs, ""); err != nil {
			return nil, nil, err
		}
		if len(entryNodeIDs) == 0 {
			return nil, nil, errors.New("nftables 转发缺少入口节点")
		}
		// R3X-019：nftables 渲染无 rate/connlimit 表达，限速/连接数
		// 不执法——按 realm 同谓词（forwardHasIneffectiveLimits：
		// status=1 且 speed>0、连接数裸值、含 UT 级）生成警告并入
		// 本函数的 warnings 回执通道，不再静默丢弃；禁用/零速的
		// 引用本就不生效，不误报。
		var warnings []string
		ineffective, warnErr := h.forwardHasIneffectiveLimits(forward)
		if warnErr != nil {
			return nil, nil, warnErr
		}
		if ineffective {
			warnings = append(warnings, "nftables 模式不支持限速和连接数限制，这些设置不生效")
		}
		warnings = append(warnings, shadowWarnings...)
		warnings = append(warnings, proxyWarnings...)
		if err := h.syncNftablesNode(entryNodeIDs[0]); err != nil {
			// EF-NEW-04：nft 节点离线（SSH 不可达）与 gost/realm 腿
			// 同口径走 pending，不再硬失败——硬失败会被重推记成
			// 真失败、退避越涨越久，连败 10 次后误报需人工重推，
			// 而节点只是离线。恢复收敛由 nft 自动 reconcile 兜底
			//（syncNftablesNode 内 markNftApplyFailed(true) →
			// 采集循环 checkNftNodeRecovered → 自动 reconcile
			// worker），本处只把“未送达”记成类型化跳过。
			if isNodeUnreachableError(err) {
				node, _ := h.getNodeRecord(entryNodeIDs[0])
				nodeName := fmt.Sprintf("%d", entryNodeIDs[0])
				if node != nil && strings.TrimSpace(node.Name) != "" {
					nodeName = strings.TrimSpace(node.Name)
				}
				skippedOfflineNodeIDs = appendSkippedOfflineNodeID(skippedOfflineNodeIDs, entryNodeIDs[0])
				warnings = append(warnings, fmt.Sprintf("节点 %s %s", nodeName, offlineSkipWarningMarker))
				return warnings, skippedOfflineNodeIDs, nil
			}
			return warnings, skippedOfflineNodeIDs, err
		}
		return warnings, skippedOfflineNodeIDs, nil
	}
	if tunnelIsRealm(tunnel) {
		realmWarnings, realmSkipped, realmErr := h.syncRealmForward(forward, nil)
		// EF-P2-01：realm 分支的离线跳过此前硬编码 nil 丢掉——与
		// gost 下发循环腿同口径并入类型化跳过集，否则重推把未
		// 送达读作成功（不排期 30 秒重试、还误跑失势 limiter 清理）。
		for _, nodeID := range realmSkipped {
			skippedOfflineNodeIDs = appendSkippedOfflineNodeID(skippedOfflineNodeIDs, nodeID)
		}
		return append(append(shadowWarnings, proxyWarnings...), realmWarnings...), skippedOfflineNodeIDs, realmErr
	}
	ports, err := h.listForwardPorts(forward.ID)
	if err != nil {
		return nil, nil, err
	}
	if len(ports) == 0 {
		return nil, nil, errors.New("转发入口端口不存在")
	}
	warnings := append(append([]string{}, shadowWarnings...), proxyWarnings...)

	// Resolve user tunnel first so runtime service name can carry the real user_tunnel id.
	userTunnelID, utLimiterID, utSpeed, err := h.resolveUserTunnelAndLimiter(forward.UserID, forward.TunnelID)
	if err != nil {
		return nil, nil, err
	}

	// Determine limiter from forward's SpeedID first, fallback to UserTunnel's limiter
	var limiterID *int64
	var speed *int

	if forward.SpeedID.Valid && forward.SpeedID.Int64 > 0 {
		// Forward has its own speed limit
		speedVal, err := h.repo.GetSpeedLimitSpeed(forward.SpeedID.Int64)
		if err == nil && speedVal > 0 {
			limiterID = &forward.SpeedID.Int64
			speed = &speedVal
		}
	}

	if limiterID == nil {
		// Fall back to UserTunnel speed limit
		limiterID = utLimiterID
		speed = utSpeed
	}

	var ipSpeed *int
	if forward.IPSpeedID.Valid && forward.IPSpeedID.Int64 > 0 {
		if speedVal, err := h.repo.GetSpeedLimitSpeed(forward.IPSpeedID.Int64); err == nil && speedVal > 0 {
			ipSpeed = &speedVal
		}
	}

	serviceBase := buildForwardServiceBaseWithResolvedUserTunnel(forward.ID, forward.UserID, userTunnelID)

	// 入站连接日志（U7）：入口标记按当前拓扑现算（见
	// connlog_marks.go）。查询失败即整单失败——带错标记下发会
	// 让 agent 把上一跳当客户端采集，比同步失败更糟（fail-closed）。
	// 节点开关在逐跳处再与之相与（见下服务组装处）：标记只下发
	// 给采集开关开着的入口节点。
	entryForwardIDs, err := h.connlogEntryForwardIDs()
	if err != nil {
		return nil, nil, err
	}
	connlogEntry := entryForwardIDs[forward.ID]

	user, err := h.repo.GetUserByID(forward.UserID)
	if err != nil {
		return nil, nil, markRepoError(err)
	}

	userMaxConn := 0
	if user != nil && user.MaxConn > 0 {
		userMaxConn = user.MaxConn
	}
	connLimiterConfigs := buildConnLimiterConfigs(forward, userMaxConn)

	// R20-X-01 ①：本轮服务推送成功的入口节点（去重）。循环内任一节点
	// 非离线失败即整函数返回错误、调用方回滚 DB，故失势 limiter 只能
	// 在循环全部成功后删——循环内删会在后继节点失败回滚后造成“DB 仍
	// 有限流、节点 limiter 已删”的窗口。离线跳过的节点不进本集。
	pushedNodeIDs := make([]int64, 0, len(ports))
	pushedNodeSeen := make(map[int64]struct{}, len(ports))
	for _, fp := range ports {
		runtimeLimiters := forwardRuntimeLimiters{ConnLimiter: joinLimiterNames(connLimiterConfigs)}
		trafficLimiterNames := make([]string, 0, 2)
		if limiterID != nil && speed != nil {
			totalLimiterName := strconv.FormatInt(*limiterID, 10)
			if err := h.ensureLimiterOnNode(fp.NodeID, *limiterID, *speed); err != nil {
				// EF-P3-01：限速腿离线与下发循环腿同口径走 pending
				// （记入跳过集、不返硬错误），不再 fail-closed。
				// AUDIT-R7 的旧理由（无补下发机制）已不成立：跳过
				// 是类型化信号，重连重推与 30 秒重试载体会在节点
				// 回来时补下发限速，转发不会永久无速限运行。
				if isNodeOfflineOrTimeoutError(err) {
					node, _ := h.getNodeRecord(fp.NodeID)
					nodeName := fmt.Sprintf("%d", fp.NodeID)
					if node != nil && strings.TrimSpace(node.Name) != "" {
						nodeName = strings.TrimSpace(node.Name)
					}
					skippedOfflineNodeIDs = appendSkippedOfflineNodeID(skippedOfflineNodeIDs, fp.NodeID)
					warnings = append(warnings, fmt.Sprintf("节点 %s %s", nodeName, offlineSkipWarningMarker))
					continue
				}
				// EF-NEW-05：非离线硬返时仍带回已收集的跳过集与
				// 警告——整单仍是硬失败（不误报成功），但调用方
				// 能看到此前端口已发生的离线跳过。
				return warnings, skippedOfflineNodeIDs, err
			}
			trafficLimiterNames = append(trafficLimiterNames, totalLimiterName)
		}
		if ipSpeed != nil {
			ruleLimiterName := fmt.Sprintf("rule_traffic_limit_%d", forward.ID)
			if err := h.ensureTrafficLimiterOnNode(fp.NodeID, ruleLimiterName, nil, ipSpeed); err != nil {
				// EF-P3-01：同总速腿，IP 限速腿离线亦走 pending。
				if isNodeOfflineOrTimeoutError(err) {
					node, _ := h.getNodeRecord(fp.NodeID)
					nodeName := fmt.Sprintf("%d", fp.NodeID)
					if node != nil && strings.TrimSpace(node.Name) != "" {
						nodeName = strings.TrimSpace(node.Name)
					}
					skippedOfflineNodeIDs = appendSkippedOfflineNodeID(skippedOfflineNodeIDs, fp.NodeID)
					warnings = append(warnings, fmt.Sprintf("节点 %s %s", nodeName, offlineSkipWarningMarker))
					continue
				}
				// EF-NEW-05：同总速腿，非离线硬返带回已收集的
				// 跳过集与警告（见上）。
				return warnings, skippedOfflineNodeIDs, err
			}
			trafficLimiterNames = append(trafficLimiterNames, ruleLimiterName)
		}
		runtimeLimiters.TrafficLimiter = strings.Join(trafficLimiterNames, ",")

		for _, connLimiterConfig := range connLimiterConfigs {
			if err := h.ensureConnLimiterOnNode(fp.NodeID, connLimiterConfig); err != nil {
				// EF-R7-NEW-02：本警告进回执（成功路径经
				// tunnelRuntimeWarnings、硬失败路径经 engineWarnings
				// 并入 errMsg），文案须定型——原始错误只记服务端
				// 日志，不得随 "：%v" 进回执（agent 技术错误原文
				// 对调用方不可行动）。
				log.Printf("forward conn limiter push failed forward_id=%d node_id=%d: %v", forward.ID, fp.NodeID, err)
				warnings = append(warnings, fmt.Sprintf("节点 %d 连接限制器下发失败", fp.NodeID))
			}
		}

		node, err := h.getNodeRecord(fp.NodeID)
		if err != nil {
			// EF-R4-NEW-09：与总速/IP 限速两腿同口径——非离线硬返时
			// 仍带回已收集的跳过集与警告，整单仍是硬失败，但调用
			// 方能看到此前端口已发生的离线跳过。
			return warnings, skippedOfflineNodeIDs, err
		}
		// R18-C5-01：本入口的 PROXY 接收 allowlist 按面板已知拓扑
		// 现算；receive 开着但 allowlist 为空时接收不启用
		// （fail-closed），警告进回执、不静默。
		proxyAllowlist := h.proxyProtocolReceiveAllowlistForForward(forward, node, fp.Port)
		if receive, _ := normalizeForwardProxyProtocol(forward.ProxyProtocol, forward.ProxyProtocolReceive, forward.ProxyProtocolSend); receive > 0 && len(proxyAllowlist) == 0 {
			warnings = append(warnings, proxyProtocolReceiveDisabledWarning(forward.Name))
		}
		// U7 入口标记：总开关（connlogEntry，拓扑面）AND 该跳
		// 节点的采集开关——中转连接只由开关开着的入口节点采集。
		services := buildForwardServiceConfigs(serviceBase, forward, tunnel, node, fp.Port, strings.TrimSpace(fp.InIP), runtimeLimiters, connlogEntry && node.ConnLogEnabled == 1, proxyAllowlist)
		_, err = h.sendNodeCommand(node.ID, method, services, true, false)
		if err == nil && (method == "UpdateService" || method == "AddService") {
			// R17-B：UpdateService 成功即 agent 对这些服务名的注册确认
			//（upsert 语义：不存在则创建），记入确认集供补发守卫使用。
			h.noteAddServiceConfirmed(node.ID, extractAddServiceNames(services))
		}
		if err == nil && strings.TrimSpace(fp.InIP) != "" {
			// B08-005：显式监听 IP 已被 agent 接受，清掉该端口历史的
			// 回退告警（best-effort，失败只记日志不挡同步）。
			if cerr := h.repo.ClearForwardPortBindWarning(forward.ID, node.ID, fp.Port); cerr != nil {
				log.Printf("forward bind warning clear failed forward_id=%d node_id=%d port=%d: %v", forward.ID, node.ID, fp.Port, cerr)
			}
		}
		if err != nil && allowFallbackAdd && method == "UpdateService" {
			if isNotFoundError(err) {
				if delErr := h.deleteForwardServicesOnNode(forward, node.ID); delErr != nil && !isNotFoundError(delErr) {
					return warnings, skippedOfflineNodeIDs, fmt.Errorf("节点 %s 清理旧服务失败: %w", node.Name, delErr)
				}
			}
			// R17-B：回退 AddService 走幂等守卫。freshAbsence 一律为真：
			// 刚失败的 UpdateService 本身就是新鲜否定证据——无论错误
			// 文本是 not-found、超时还是 bind 失败，失败都意味着期望
			// 注册态未达成，旧确认不得复用（R3-GATE-F3 / R4B6 回归：
			// 仅 not-found 才作废时，setup 期成功的确认会让 bind 失败
			// 后的补发被跳过，forwardUpdate 被误判成功）。
			_, err = h.guardedAddService(node.ID, services, "update-fallback", true)
		}
		if err != nil && strings.EqualFold(strings.TrimSpace(method), "UpdateService") && isAddressAlreadyInUseError(err) {
			err = h.rebindForwardServiceOnSelfOccupiedPort(forward, node, fp.Port, services)
		}
		if err != nil && strings.EqualFold(strings.TrimSpace(method), "UpdateService") && isCannotAssignRequestedAddressError(err) {
			var warning string
			warning, err = h.fallbackForwardPortToDefaultBind(forward, tunnel, node, fp, serviceBase, runtimeLimiters)
			if err == nil && warning != "" {
				warnings = append(warnings, warning)
			}
		}
		// When a node is offline, skip it with a warning instead of failing.
		// This lets users modify forward rules even when some entry nodes are down.
		if err != nil && isNodeOfflineOrTimeoutError(err) {
			warnings = append(warnings, fmt.Sprintf("节点 %s %s", node.Name, offlineSkipWarningMarker))
			skippedOfflineNodeIDs = appendSkippedOfflineNodeID(skippedOfflineNodeIDs, node.ID)
			continue
		}
		if err != nil {
			return warnings, skippedOfflineNodeIDs, fmt.Errorf("节点 %s 下发失败: %w", node.Name, err)
		}
		if _, ok := pushedNodeSeen[node.ID]; !ok {
			pushedNodeSeen[node.ID] = struct{}{}
			pushedNodeIDs = append(pushedNodeIDs, node.ID)
		}
	}

	// R20-X-01 ①：全部入口节点服务推送成功后，删更新失势的 rule climiter
	//（先推服务后删 limiter；离线节点本轮未推，不删，留待下次成功同步
	// ——重连重推 redeployLocalNodeRuntime 在重推成功后按 ID 补删
	// （R21-X-02 deleteRedeployStaleRuleConnLimiter）——或删除兜底 ②）。
	// 失败只记日志、不挡更新回执（helper 内处理）。
	// FIX-RESIDUAL-2（A1-02 同族）：同序补删更新失势的流量 limiter 条目
	//（总速规则条目＋rule_traffic_limit_<id>）；离线节点同上不删，重连后
	// 由配置上报对账 cleanNodeConfigs 按全集差集兜底（与 A1-02 口径一致，
	// 本类不设重推补删）。
	for _, nodeID := range pushedNodeIDs {
		h.deleteStaleForwardConnLimiterOnNode(oldForward, forward, nodeID)
		h.deleteStaleForwardTrafficLimitersOnNode(oldForward, forward, nodeID)
	}

	// Keep paused forwards paused after UpdateService/AddService, since agent-side UpdateService
	// always restarts services.
	if forward.Status != 1 {
		if err := h.controlForwardServices(forward, "PauseService", false); err != nil {
			// F-3: an offline node never received the UpdateService
			// restart above, so there is nothing to re-pause on it.
			// An offline-only pause failure degrades to the same
			// offline-skip warning the push loop already emits for
			// that node, instead of failing the whole sync (users must
			// stay able to modify forward rules while entry nodes are
			// down). Any other pause error still fails the sync: the
			// data plane may have restarted services without
			// re-pausing them, which must not be reported as success.
			var offErr *nodeOfflineError
			if errors.As(err, &offErr) {
				for _, nodeID := range offErr.nodeIDs {
					warnings = append(warnings, fmt.Sprintf("节点 %s %s", h.nodeLabel(nodeID), offlineSkipWarningMarker))
					skippedOfflineNodeIDs = appendSkippedOfflineNodeID(skippedOfflineNodeIDs, nodeID)
				}
				return warnings, skippedOfflineNodeIDs, nil
			}
			return warnings, skippedOfflineNodeIDs, err
		}
	}
	return warnings, skippedOfflineNodeIDs, nil
}

func (h *Handler) fallbackForwardPortToDefaultBind(forward *forwardRecord, tunnel *tunnelRecord, node *nodeRecord, fp forwardPortRecord, serviceBase string, runtimeLimiters forwardRuntimeLimiters) (string, error) {
	if h == nil || forward == nil || tunnel == nil || node == nil {
		return "", errors.New("invalid bind fallback context")
	}
	if fp.Port <= 0 {
		return "", errors.New("invalid forward port")
	}
	explicitBindIP := strings.TrimSpace(fp.InIP)
	if explicitBindIP == "" {
		return "", errors.New("default bind address cannot be assigned")
	}

	if err := h.deleteForwardServicesOnNode(forward, node.ID); err != nil {
		return "", err
	}

	time.Sleep(150 * time.Millisecond)
	// U7：回退重建同样按当前拓扑现算入口标记，与主同步路径同口径
	// （总开关 AND 该入口节点的采集开关）。
	entryForwardIDs, err := h.connlogEntryForwardIDs()
	if err != nil {
		return "", err
	}
	// R18-C5-01：回退重建同样按当前拓扑现算 PROXY 接收 allowlist，
	// 与主同步路径同口径（为空即不启用接收）。
	proxyAllowlist := h.proxyProtocolReceiveAllowlistForForward(forward, node, fp.Port)
	defaultServices := buildForwardServiceConfigs(serviceBase, forward, tunnel, node, fp.Port, "", runtimeLimiters, entryForwardIDs[forward.ID] && node.ConnLogEnabled == 1, proxyAllowlist)
	// R17-B：默认监听回退的 AddService 走幂等守卫；刚删过旧服务，
	// freshAbsence=true（新鲜缺失证据），不得用旧确认跳过。
	if _, err := h.guardedAddService(node.ID, defaultServices, "default-bind-fallback", true); err != nil {
		return "", err
	}
	if err := h.repo.UpdateForwardPortBindIP(forward.ID, node.ID, fp.Port, ""); err != nil {
		// F2-X-NEW-01（门多点名的第 9 处，见 fix-X.md）：UpdateForwardPortBindIP
		// 返回未标记的 gorm 原错，在此源头标记——该错经下发循环 :743
		// %w、syncForwardServicesWithWarnings、redeployTunnelAndForwards
		// 直达 tunnelBatchRedeploy :5986 的批量 Reason；汇处为 agent
		// 错混合域，不得在汇处统一标记。同步回执亦只守卫已标记错
		// （AUD-02），故标记同时堵住转发创建/修改回执的同型泄漏。
		return "", markRepoError(err)
	}

	warning := fmt.Sprintf("节点 %s 监听IP %s 不在主机网卡地址中，已自动回退为默认监听IP", strings.TrimSpace(node.Name), explicitBindIP)
	// B08-005：回退事件持久落到转发端口行，经转发列表 bindWarnings
	// 长期可见——本函数的返回值只抵达当次同步的调用方，节点重连后的
	// 后台重推触发回退时没有用户在场接收。落库失败只记日志：回退本身
	// 已成功，不得因告警留痕失败把同步判失败。
	if werr := h.repo.UpdateForwardPortBindWarning(forward.ID, node.ID, fp.Port, warning); werr != nil {
		log.Printf("forward bind fallback warning persist failed forward_id=%d node_id=%d port=%d: %v", forward.ID, node.ID, fp.Port, werr)
	}
	// R18-C5-01：回退重建的 PROXY 接收同样 fail-closed——
	// allowlist 为空时接收未启用，警告附在本次回执后（不进上
	// 方持久化的绑定回退告警，那是另一回事）。
	if receive, _ := normalizeForwardProxyProtocol(forward.ProxyProtocol, forward.ProxyProtocolReceive, forward.ProxyProtocolSend); receive > 0 && len(proxyAllowlist) == 0 {
		warning += "；" + proxyProtocolReceiveDisabledWarning(forward.Name)
	}
	return warning, nil
}

func (h *Handler) rebindForwardServiceOnSelfOccupiedPort(forward *forwardRecord, node *nodeRecord, port int, services []map[string]interface{}) error {
	if h == nil || forward == nil || node == nil {
		return errors.New("invalid self-occupy rebind context")
	}
	if port <= 0 {
		return errors.New("invalid forward port")
	}

	conflict, err := h.repo.FindOtherForwardOnNodePort(node.ID, port, forward.ID)
	if err != nil {
		// AUD-02 (2.1.35 audit): the raw GORM error (e.g. "no such table:
		// forward_port") must not reach a forward receipt — syncForwardServicesWithWarnings
		// wraps it with %w and the forwardCreate/forwardUpdate/userUpdate
		// receipts only guard marked errors. Same shape as P2-1 (GetNodePortMux).
		return markRepoError(err)
	}
	if conflict != nil {
		// L9 观察 2：四源判重命中的未必是转发，按来源措辞（助手在
		// mutations.go），不误报「已被其他转发占用」。
		return errors.New(forwardPortConflictMessage(node, port, conflict))
	}

	bases, err := h.forwardServiceBaseCandidates(forward)
	if err != nil {
		return err
	}

	if err := h.deleteForwardServiceBasesOnNode(node.ID, bases); err != nil {
		return err
	}

	time.Sleep(150 * time.Millisecond)

	// R17-B：自占端口重绑的 AddService 走幂等守卫；刚删过旧服务，
	// freshAbsence=true（新鲜缺失证据），不得用旧确认跳过。
	_, err = h.guardedAddService(node.ID, services, "self-occupied-rebind", true)
	if err != nil {
		return err
	}

	return nil
}

func (h *Handler) deleteForwardServicesOnNode(forward *forwardRecord, nodeID int64) error {
	if h == nil || forward == nil {
		return errors.New("invalid forward delete context")
	}
	bases, err := h.forwardServiceBaseCandidates(forward)
	if err != nil {
		return err
	}
	return h.deleteForwardServiceBasesOnNode(nodeID, bases)

}

func (h *Handler) forwardServiceBaseCandidates(forward *forwardRecord) ([]string, error) {
	if h == nil || forward == nil {
		return nil, errors.New("invalid forward service base context")
	}
	userTunnelID, _, _, err := h.resolveUserTunnelAndLimiter(forward.UserID, forward.TunnelID)
	if err != nil {
		return nil, err
	}
	userTunnelIDs, err := h.listUserTunnelIDs(forward.UserID, forward.TunnelID)
	if err != nil {
		return nil, err
	}
	allUserTunnelIDs, err := h.listUserTunnelIDsByUser(forward.UserID)
	if err != nil {
		return nil, err
	}
	candidateTunnelIDs := make([]int64, 0, len(userTunnelIDs)+len(allUserTunnelIDs))
	candidateTunnelIDs = append(candidateTunnelIDs, userTunnelIDs...)
	candidateTunnelIDs = append(candidateTunnelIDs, allUserTunnelIDs...)
	return buildForwardServiceBaseCandidates(forward.ID, forward.UserID, userTunnelID, candidateTunnelIDs), nil

}

func (h *Handler) deleteForwardServiceBasesOnNode(nodeID int64, bases []string) error {
	names := buildForwardServiceDeleteNames(bases)
	if len(names) == 0 {
		return nil
	}
	payload := map[string]interface{}{"services": names}
	_, err := h.sendNodeCommand(nodeID, "DeleteService", payload, false, true)
	if err == nil {
		// R17-B：DeleteService 成功（已不存在也被容忍为成功）即新鲜
		// 否定证据，作废这些服务名的确认条目。
		h.invalidateAddServiceNames(nodeID, names)
	}
	return err
}

func buildForwardServiceDeleteNames(bases []string) []string {
	names := make([]string, 0, len(bases)*3)
	seen := make(map[string]struct{}, len(bases)*3)
	appendName := func(name string) {
		name = strings.TrimSpace(name)
		if name == "" {
			return
		}
		if _, ok := seen[name]; ok {
			return
		}
		seen[name] = struct{}{}
		names = append(names, name)
	}
	for _, base := range bases {
		base = strings.TrimSpace(base)
		if base == "" {
			continue
		}
		appendName(base + "_tcp")
		appendName(base + "_udp")
		appendName(base)
	}
	return names
}

func (h *Handler) controlForwardServices(forward *forwardRecord, commandType string, tolerateNotFound bool) error {
	if h == nil || forward == nil {
		return errors.New("invalid forward control context")
	}
	if tunnel, err := h.getTunnelRecord(forward.TunnelID); err == nil && tunnelIsRealm(tunnel) {
		return h.controlRealmForward(forward, commandType)
	}
	ports, err := h.listForwardPorts(forward.ID)
	if err != nil {
		return err
	}
	if len(ports) == 0 {
		return nil
	}
	userTunnelID, _, _, err := h.resolveUserTunnelAndLimiter(forward.UserID, forward.TunnelID)
	if err != nil {
		return err
	}
	userTunnelIDs, err := h.listUserTunnelIDs(forward.UserID, forward.TunnelID)
	if err != nil {
		return err
	}
	allUserTunnelIDs, err := h.listUserTunnelIDsByUser(forward.UserID)
	if err != nil {
		return err
	}
	candidateTunnelIDs := make([]int64, 0, len(userTunnelIDs)+len(allUserTunnelIDs))
	candidateTunnelIDs = append(candidateTunnelIDs, userTunnelIDs...)
	candidateTunnelIDs = append(candidateTunnelIDs, allUserTunnelIDs...)
	bases := buildForwardServiceBaseCandidates(forward.ID, forward.UserID, userTunnelID, candidateTunnelIDs)
	if strings.EqualFold(strings.TrimSpace(commandType), "DeleteService") {
		seen := map[int64]struct{}{}
		var offlineNodes []int64
		for _, fp := range ports {
			if _, ok := seen[fp.NodeID]; ok {
				continue
			}
			seen[fp.NodeID] = struct{}{}
			deleteErr := h.deleteForwardServiceBasesOnNode(fp.NodeID, bases)
			if deleteErr != nil {
				if isNodeOfflineOrTimeoutError(deleteErr) {
					// S-04: 节点离线时不得静默跳过，记录离线节点，调用方决定如何处理
					// （调用方 forwardDelete 会检查此错误并避免删库）
					offlineNodes = append(offlineNodes, fp.NodeID)
					continue
				}
				if !(tolerateNotFound && isNotFoundError(deleteErr)) {
					return deleteErr
				}
				// 落到此处：服务已不在且调用方容忍缺失，仍清 climiter 收敛。
			}
			// R19-X-03：服务已删后清该转发的 rule 级 climiter。离线节点到不了
			// 这里（上支 continue，已记入 offlineNodes、调用方不删库，重连
			// 清理经同一漏斗重试）；其余失败由 helper 内记日志、不阻塞删库。
			h.deleteForwardConnLimiterOnNode(forward, fp.NodeID)
			// A1-02：同漏斗清该转发的流量 limiter（转发专属条目恒删、
			// 共享总速规则条目仅在无其他存续引用时删）。
			h.deleteForwardTrafficLimitersOnNode(forward, fp.NodeID)
		}
		if len(offlineNodes) > 0 {
			// S-04: 返回离线节点信息，调用方不得静默返回成功
			return &nodeOfflineError{nodeIDs: offlineNodes}
		}
		return nil
	}
	seen := map[int64]struct{}{}
	healed := false
	// F-3: offline nodes hit by PauseService are collected here (S-04
	// style) instead of being silently skipped — see the error branch
	// below.
	offlineNodes := make([]int64, 0)
	for _, fp := range ports {
		if _, ok := seen[fp.NodeID]; ok {
			continue
		}
		seen[fp.NodeID] = struct{}{}

		nodeHandled, lastNotFoundErr, err := h.controlForwardServicesOnNode(fp.NodeID, bases, commandType)
		if err != nil {
			// F-3: offline/timeout must NOT be swallowed for
			// PauseService. The F4/C-05 premise ("data plane already
			// stopped, DB paused state is authoritative") only holds
			// when the agent process is dead; a live-but-disconnected
			// agent keeps forwarding with its old config, so a
			// swallowed pause lets an expired user's traffic keep
			// flowing while the panel claims paused (true-machine
			// reproduced 2026-12-01). Collect offline nodes S-04
			// style and keep pausing the remaining nodes; the caller
			// decides (manual pause fails visibly, expiry/quota
			// keeps the row active and retries, batch records a
			// per-forward failure). ResumeService keeps its existing
			// fail-closed behaviour (F4): its offline error is
			// returned immediately, unchanged.
			if isNodeOfflineOrTimeoutError(err) && isPauseServiceCommand(commandType) {
				offlineNodes = append(offlineNodes, fp.NodeID)
				continue
			}
			return err
		}

		if !nodeHandled && lastNotFoundErr != nil && !healed && shouldSelfHealForwardServiceControl(commandType) {
			if healErr := h.syncForwardServices(forward, "UpdateService", true); healErr != nil {
				return healErr
			}
			healed = true
			nodeHandled, lastNotFoundErr, err = h.controlForwardServicesOnNode(fp.NodeID, bases, commandType)
			if err != nil {
				return err
			}
		}

		// C-04：PauseService 时服务不存在，不重建，验端口实态——
		// 静默即本就已暂停（成功）；仍监听/仍有已建立连接即孤儿
		// 监听者占口（精确冲突错）。探针 agent（>= 2.1.13）才走
		// 此路；旧 agent 无探针命令，沿用自愈重建过渡路径（升级
		// 后自动走探针路），自愈失败仍明错返回。
		if !nodeHandled && lastNotFoundErr != nil && isPauseServiceCommand(commandType) {
			if !h.nodeSupportsPortProbe(fp.NodeID) {
				if healErr := h.syncForwardServices(forward, "UpdateService", true); healErr != nil {
					return healErr
				}
				healed = true
				nodeHandled, lastNotFoundErr, err = h.controlForwardServicesOnNode(fp.NodeID, bases, commandType)
				if err != nil {
					return err
				}
			} else {
				dead, verr := h.verifyForwardPortsDeadOnNode(fp.NodeID, forwardPortsOfNode(ports, fp.NodeID))
				if verr != nil {
					// 探针是此处的唯一证据：探针失败 fail-closed，
					// 不得假设已死（重试由调用方 backstop 承担）。
					return verr
				}
				if !dead {
					return fmt.Errorf("暂停转发失败：节点 %s 上转发端口 %v 仍在监听或仍有已建立连接（服务注册表无此服务，疑似孤儿监听者占用），未重建服务", h.nodeLabel(fp.NodeID), forwardPortsOfNode(ports, fp.NodeID))
				}
				// 端口已静默：暂停目标已达成，视为该节点已处理。
				continue
			}
		}

		// C-04：暂停命令成功后验端口确实已死（监听消失＋无已建立
		// 连接）；探针失败只记日志 fail-open（暂停本身已成功，探
		// 针是安全网不是门）。旧 agent 无探针命令，跳过验证。
		if nodeHandled && isPauseServiceCommand(commandType) && h.nodeSupportsPortProbe(fp.NodeID) {
			if verr := h.verifyPausedPortsDead(fp.NodeID, forwardPortsOfNode(ports, fp.NodeID)); verr != nil {
				return verr
			}
		}

		if nodeHandled {
			continue
		}
		if tolerateNotFound {
			continue
		}
		if lastNotFoundErr != nil {
			return lastNotFoundErr
		}
		return errors.New("service control failed")
	}
	// F-3: PauseService reached one or more offline nodes — the pause
	// was not delivered there, so the caller must not record success.
	// The structured error names the nodes (same carrier as
	// DeleteService, S-04); online nodes of the same forward were
	// already paused by the loop above.
	if len(offlineNodes) > 0 {
		return &nodeOfflineError{nodeIDs: offlineNodes}
	}
	return nil
}

func (h *Handler) controlForwardServicesOnNode(nodeID int64, bases []string, commandType string) (bool, error, error) {
	return controlForwardServiceCommand(bases, commandType, func(name string) error {
		payload := map[string]interface{}{
			"services": []string{name},
		}
		_, err := h.sendNodeCommand(nodeID, commandType, payload, false, false)
		return err
	})
}

func controlForwardServiceCommand(bases []string, commandType string, send func(name string) error) (bool, error, error) {
	var lastNotFoundErr error
	for _, base := range bases {
		variants := []string{base + "_tcp", base + "_udp"}
		if shouldTryLegacySingleService(commandType) || strings.EqualFold(strings.TrimSpace(commandType), "DeleteService") {
			variants = append(variants, base)
		}

		candidateHandled := false
		for _, name := range variants {
			err := send(name)
			if err == nil {
				candidateHandled = true
				continue
			}
			if !isNotFoundError(err) {
				return false, lastNotFoundErr, err
			}
			lastNotFoundErr = err
		}

		if candidateHandled {
			return true, nil, nil
		}
	}
	return false, lastNotFoundErr, nil
}

func deleteForwardServiceCandidates(bases []string, send func(name string) error) error {
	for _, base := range bases {
		for _, name := range append([]string{base + "_tcp", base + "_udp", base}, []string{}...) {
			err := send(name)
			if err == nil {
				continue
			}
			if isNotFoundError(err) {
				continue
			}
			return err
		}
	}
	return nil
}

func shouldSelfHealForwardServiceControl(commandType string) bool {
	// C-04：PauseService 永不自愈重建——暂停时服务不存在，说明 agent
	// 侧注册表已丢该服务；重建会在已监听端口上 bind 撞 EADDRINUSE，
	// 而转发继续跑（登记转发 168 两次失败）。PauseService 的
	// NotFound 改走端口实态验证（见 controlForwardServices），旧
	// agent（无探针命令）才沿用自愈过渡路径。ResumeService 保留自愈：
	// 恢复时服务不存在，重建即恢复意图本身。
	cmd := strings.ToLower(strings.TrimSpace(commandType))
	return cmd == "resumeservice"
}

// isPauseServiceCommand reports whether commandType is PauseService
// (case/space-insensitive, same normalisation as shouldSelfHeal*).
func isPauseServiceCommand(commandType string) bool {
	return strings.EqualFold(strings.TrimSpace(commandType), "PauseService")
}

// isDeleteServiceCommand reports whether commandType is DeleteService
// (same normalisation as isPauseServiceCommand; B-REALM-DEL).
func isDeleteServiceCommand(commandType string) bool {
	return strings.EqualFold(strings.TrimSpace(commandType), "DeleteService")
}

// isResumeServiceCommand reports whether commandType is ResumeService
// (same normalisation as isPauseServiceCommand; B-REALM-RES).
func isResumeServiceCommand(commandType string) bool {
	return strings.EqualFold(strings.TrimSpace(commandType), "ResumeService")
}

// nodeSupportsPortProbe 判定节点 agent 是否含 CheckPortListening
// （C-04 暂停验证的命令，随 2.1.13 出）。版本读不到/不可解析一律
// 按不支持处理（走旧自愈过渡路径，不引入新失败形态）。
func (h *Handler) nodeSupportsPortProbe(nodeID int64) bool {
	if h == nil || h.repo == nil || nodeID <= 0 {
		return false
	}
	node, err := h.repo.GetNodeByID(nodeID)
	if err != nil || node == nil {
		return false
	}
	return agentSupportsPortProbe(node.Version.String)
}

// forwardPortsOfNode returns the forward's ports on one node.
func forwardPortsOfNode(ports []forwardPortRecord, nodeID int64) []int {
	out := make([]int, 0, len(ports))
	for _, fp := range ports {
		if fp.NodeID == nodeID && fp.Port > 0 {
			out = append(out, fp.Port)
		}
	}
	return out
}

func (h *Handler) applyNodeProtocolChange(nodeID int64, httpVal, tlsVal, socksVal int) error {
	_, err := h.sendNodeCommand(nodeID, "SetProtocol", map[string]interface{}{
		"http":  httpVal,
		"tls":   tlsVal,
		"socks": socksVal,
	}, false, false)
	return err
}

func (h *Handler) sendNodeCommand(nodeID int64, commandType string, data interface{}, tolerateExists bool, tolerateNotFound bool) (ws.CommandResult, error) {
	// D-NEW-07 companion：测试缝置位时走假发送方（记录命令顺序），
	// 生产恒为 nil，走真实 WS 下发。
	if h != nil && h.nodeCommandSender != nil {
		return h.nodeCommandSender(nodeID, commandType, data, tolerateExists, tolerateNotFound)
	}
	return h.sendNodeCommandWithTimeout(nodeID, commandType, data, defaultNodeCommandTimeout, tolerateExists, tolerateNotFound)
}

func (h *Handler) sendNodeCommandWithTimeout(nodeID int64, commandType string, data interface{}, timeout time.Duration, tolerateExists bool, tolerateNotFound bool) (ws.CommandResult, error) {
	var (
		result ws.CommandResult
		err    error
	)
	if timeout <= 0 {
		timeout = defaultNodeCommandTimeout
	}

	result, err = h.wsServer.SendCommand(nodeID, commandType, data, timeout)
	if err == nil {
		return result, nil
	}
	if !ws.IsCommandRejected(err) {
		return result, err
	}
	msg := strings.ToLower(strings.TrimSpace(err.Error()))
	if tolerateExists {
		if isAlreadyExistsMessage(msg) {
			return result, nil
		}
	}
	if tolerateNotFound {
		// EF-R3: reuse the shared classifier (control_plane.go
		// isNotFoundError) instead of a third inline copy of the
		// "not found" / "不存在" substring check — the other two
		// tolerateNotFound sites in this file already do, so a
		// future classifier change stays in sync here too.
		if isNotFoundError(err) {
			return result, nil
		}
	}
	return result, err
}

// agentRejectedMessage returns the agent's verbatim rejection text
// when err is a ws CommandRejectedError (the agent refused the
// command), and ("", false) otherwise (X-R6-NEW-02). Agent reply
// text is only a classification signal inside a rejection: the same
// words in a transport error, a timeout sentinel or a panel-side
// wrap are not an agent verdict, so callers must not scan
// err.Error() for them — errors.As unwraps %w panel prefixes and
// hands back the rejection payload itself.
func agentRejectedMessage(err error) (string, bool) {
	var rejected *ws.CommandRejectedError
	if errors.As(err, &rejected) {
		return rejected.Message, true
	}
	return "", false
}

func (h *Handler) diagnoseForwardRuntime(ctx context.Context, forward *forwardRecord) (map[string]interface{}, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	plan, err := h.prepareForwardDiagnosisPlan(forward)
	if err != nil {
		return nil, err
	}

	results := make([]map[string]interface{}, 0, len(plan.statusItems)+len(plan.workItems))
	results = append(results, plan.statusItems...)
	results = append(results, h.runDiagnosisWorkItems(ctx, plan.workItems, nil)...)

	payload := map[string]interface{}{
		"forwardName": plan.name,
		"timestamp":   time.Now().UnixMilli(),
		"results":     results,
	}
	return payload, nil
}

// forwardDiagnosisPlan 是非流式（diagnoseForwardRuntime）与流式
// （forwardDiagnoseStream）两个转发诊断端点共用的准备结果
// （RV3-01）。statusItems 是无需探测的既成结果项（nft 规则未
// applied 入口的规则状态失败项），workItems 是真实探测项；两面
// 的结果集恒为 statusItems ++ workItems 的执行结果。
//
// 此前只有非流式面经 diagnoseNftablesForwardRuntime 走 nft 分支，
// 流式面（前端诊断弹窗首选）直走 prepareForwardDiagnosis：nft
// 转发在规则缺失/下发失败时流式面只剩与规则无关的 agent 直拨
// 探测、目标可达即全绿，与非流式面的规则状态结论互相矛盾
// （L4-04 同机制残留面）。nft 判定与结果构造前置到本 prepare
// 层后，两面同口径。
type forwardDiagnosisPlan struct {
	name        string
	statusItems []map[string]interface{}
	workItems   []diagnosisWorkItem
}

func (h *Handler) prepareForwardDiagnosisPlan(forward *forwardRecord) (*forwardDiagnosisPlan, error) {
	if forward == nil {
		return nil, errForwardNotFound
	}
	nftMode, entryNodeIDs, err := h.tunnelUsesNftables(forward.TunnelID)
	if err != nil {
		return nil, err
	}
	if !nftMode {
		name, workItems, err := h.prepareForwardDiagnosis(forward)
		if err != nil {
			return nil, err
		}
		return &forwardDiagnosisPlan{name: name, workItems: workItems}, nil
	}
	if len(entryNodeIDs) == 0 {
		return nil, errors.New("nftables 转发缺少入口节点")
	}
	targets, err := resolveDiagnosisTargets(forward.RemoteAddr)
	if err != nil {
		return nil, err
	}
	// L4-05：逐个入口节点诊断。此前只查 entryNodeIDs[0]，多入口
	// 转发其余入口的规则缺失/失败完全不检，诊断全绿也可能有入口
	// 未下发。
	plan := &forwardDiagnosisPlan{name: forward.Name}
	for _, nodeID := range entryNodeIDs {
		nodePlan, err := h.planNftablesForwardDiagnosis(forward, nodeID, targets)
		if err != nil {
			return nil, err
		}
		if nodePlan.statusItem != nil {
			plan.statusItems = append(plan.statusItems, nodePlan.statusItem)
		}
		plan.workItems = append(plan.workItems, nodePlan.probeItems...)
	}
	return plan, nil
}

// nftForwardDiagnosisPlan 是单个入口节点的 nft 转发诊断计划：
// 规则未 applied 时只有 statusItem（既成失败项，不探测）；
// applied 时只有 probeItems（真实探测项，结果项产出后经其
// decorate 并入规则字段）。
type nftForwardDiagnosisPlan struct {
	statusItem map[string]interface{}
	probeItems []diagnosisWorkItem
}

func (h *Handler) planNftablesForwardDiagnosis(forward *forwardRecord, nodeID int64, targets []diagnosisTarget) (*nftForwardDiagnosisPlan, error) {
	if h == nil || h.repo == nil {
		return nil, errors.New("handler not initialized")
	}
	node, err := h.getNodeRecord(nodeID)
	if err != nil {
		return nil, err
	}
	bindings, err := h.repo.ListNftRuleBindingsByNode(nodeID)
	if err != nil {
		// R2-F4-01：仓储直通，标记后由调用方守卫泛化。
		return nil, markRepoError(err)
	}
	var binding *model.NftRuleBinding
	for i := range bindings {
		if bindings[i].ForwardID == forward.ID {
			binding = &bindings[i]
			break
		}
	}
	target := diagnosisTarget{}
	if len(targets) > 0 {
		target = targets[0]
	}

	status := "missing"
	message := "nftables 规则未下发"
	inPort := 0
	protocols := ""
	targetAddr := strings.TrimSpace(forward.RemoteAddr)
	ruleHash := ""
	if binding != nil {
		status = strings.ToLower(strings.TrimSpace(binding.Status))
		inPort = binding.InPort
		protocols = strings.TrimSpace(binding.Protocols)
		targetAddr = strings.TrimSpace(binding.TargetAddr)
		ruleHash = strings.TrimSpace(binding.RuleHash)
		if status == "" {
			status = "pending"
		}
		if status != runtimenft.StatusApplied {
			if strings.TrimSpace(binding.LastError) != "" {
				message = binding.LastError
			} else {
				message = "nftables 规则未完成下发"
			}
		}
	}

	nftFields := map[string]interface{}{
		"forwardMode":   "nftables",
		"nftRuleStatus": status,
		"nftRuleHash":   ruleHash,
		"inPort":        inPort,
		"protocols":     protocols,
		"targetAddr":    targetAddr,
	}

	// L4-04：规则未 applied 时该入口的转发路径本身就不成立，如实
	// 报失败＋规则状态原因（averageTime/packetLoss 取失败项的既有
	// 约定值，与探测失败项同形），不做连通探测、更不报成功。
	if status != runtimenft.StatusApplied {
		result := map[string]interface{}{
			"success":       false,
			"nodeName":      node.Name,
			"nodeId":        strconv.FormatInt(nodeID, 10),
			"targetIp":      target.IP,
			"targetPort":    target.Port,
			"description":   fmt.Sprintf("nftables规则(%s)->目标(%s)", node.Name, defaultString(target.Address, targetAddr)),
			"averageTime":   0,
			"packetLoss":    100,
			"message":       message,
			"fromChainType": 1,
		}
		for k, v := range nftFields {
			result[k] = v
		}
		return &nftForwardDiagnosisPlan{statusItem: result}, nil
	}

	// L4-04：规则已下发只说明数据面规则在位，不等于路径可达——旧
	// 实现据此直接报 success 并伪造 packetLoss=0/averageTime=0，
	// 与 gost 真实探测同表呈现，规则在位但目标不通时假阳性误导
	// 排障。现在对每个目标做与 gost 入口→目标腿相同的真实探测，
	// success/averageTime/packetLoss 全部来自探测结果，规则状态经
	// nftRuleStatus 与 message 前缀单独呈现——字段并入与前缀由每个
	// 探测项的 decorate 在结果产出时生效（runDiagnosisWorkItems
	// 统一调用），非流式/流式两面同形。
	// R7-028：目标腿只测 TCP——不再按 binding 协议集逐协议生成探测
	// 项（UDP 项不可实测、无可信信息，见
	// appendTargetDiagnosisWorkItems）；binding 的协议集仍经
	// nftFields 的 protocols 字段如实呈现。
	decorate := func(item map[string]interface{}) {
		for k, v := range nftFields {
			item[k] = v
		}
		if probeMsg := strings.TrimSpace(asString(item["message"])); probeMsg != "" {
			item["message"] = "nftables 规则已下发；" + probeMsg
		} else {
			item["message"] = "nftables 规则已下发"
		}
	}
	workItems := make([]diagnosisWorkItem, 0, len(targets))
	for _, tgt := range targets {
		description := fmt.Sprintf("入口(%s)->目标(%s)", node.Name, defaultString(tgt.Address, targetAddr))
		workItems = append(workItems, diagnosisWorkItem{
			fromNodeID:  nodeID,
			targetIP:    tgt.IP,
			targetPort:  tgt.Port,
			description: fmt.Sprintf("%s · TCP", description),
			protocol:    "tcp",
			metadata: map[string]interface{}{
				"fromChainType": 1,
				"protocol":      "tcp",
			},
			decorate: decorate,
		})
	}
	return &nftForwardDiagnosisPlan{probeItems: workItems}, nil
}

// appendTargetDiagnosisWorkItems 为一条「节点→目标」腿生成单个 TCP
// 探测项（R7-028，用户 2026-11-02 拍板，回退 L4-06 的双协议探测）。
// L4-06 曾按转发恒双协议服务目标生成 TCP+UDP 两项，但 agent 的
// UdpPing 只 Dial 不发包、测不了 UDP 通断，UDP 项无论何种结果都不
// 携带可信信息，且在生产环境恒呈不通/未验证、误导排障——故目标腿
// 只测 TCP。链路段 KCP/UDP 传输协议腿的「未验证」收口
// （appendPathDiagnosis 单点）是隧道自身传输、与目标腿无关，不动。
func appendTargetDiagnosisWorkItems(workItems []diagnosisWorkItem, fromNodeID int64, target diagnosisTarget, description string, fromChainType int) []diagnosisWorkItem {
	return append(workItems, diagnosisWorkItem{
		fromNodeID:  fromNodeID,
		targetIP:    target.IP,
		targetPort:  target.Port,
		description: fmt.Sprintf("%s · TCP", description),
		protocol:    "tcp",
		metadata: map[string]interface{}{
			"fromChainType": fromChainType,
			"protocol":      "tcp",
		},
	})
}

func (h *Handler) prepareForwardDiagnosis(forward *forwardRecord) (string, []diagnosisWorkItem, error) {
	if forward == nil {
		return "", nil, errForwardNotFound
	}
	targets, err := resolveDiagnosisTargets(forward.RemoteAddr)
	if err != nil {
		return "", nil, err
	}

	tunnel, err := h.getTunnelRecord(forward.TunnelID)
	if err != nil {
		return "", nil, err
	}

	chainRows, err := h.listChainNodesForTunnel(forward.TunnelID)
	if err != nil {
		return "", nil, err
	}
	if len(chainRows) == 0 {
		return "", nil, errTunnelConfigIncomplete
	}

	ipPreference := h.repo.GetTunnelIPPreference(forward.TunnelID)
	protocol := strings.ToLower(strings.TrimSpace(tunnel.Protocol))

	inNodes, chainHops, outNodes := splitChainNodeGroups(chainRows)
	workItems := make([]diagnosisWorkItem, 0, len(chainRows)*2+len(targets))

	switch tunnel.Type {
	case 1:
		for _, inNode := range inNodes {
			for _, target := range targets {
				description := fmt.Sprintf("入口(%s)->目标(%s)", inNode.NodeName, target.Address)
				workItems = appendTargetDiagnosisWorkItems(workItems, inNode.NodeID, target, description, 1)
			}
		}
	case 2:
		for _, inNode := range inNodes {
			if len(chainHops) > 0 {
				for _, firstNode := range chainHops[0] {
					description := fmt.Sprintf("入口(%s)->第1跳(%s)", inNode.NodeName, firstNode.NodeName)
					workItems = append(workItems, diagnosisWorkItem{
						fromNodeID:   inNode.NodeID,
						toNode:       firstNode,
						hasChainHop:  true,
						ipPreference: ipPreference,
						description:  description,
						protocol:     defaultString(strings.ToLower(strings.TrimSpace(firstNode.Protocol)), protocol),
						metadata: map[string]interface{}{
							"fromChainType": 1,
							"toChainType":   2,
							"toInx":         firstNode.Inx,
						},
					})
				}
			} else {
				for _, outNode := range outNodes {
					description := fmt.Sprintf("入口(%s)->出口(%s)", inNode.NodeName, outNode.NodeName)
					workItems = append(workItems, diagnosisWorkItem{
						fromNodeID:   inNode.NodeID,
						toNode:       outNode,
						hasChainHop:  true,
						ipPreference: ipPreference,
						description:  description,
						protocol:     defaultString(strings.ToLower(strings.TrimSpace(outNode.Protocol)), protocol),
						metadata: map[string]interface{}{
							"fromChainType": 1,
							"toChainType":   3,
						},
					})
				}
			}
		}

		for i, hop := range chainHops {
			for _, currentNode := range hop {
				if i+1 < len(chainHops) {
					for _, nextNode := range chainHops[i+1] {
						description := fmt.Sprintf("第%d跳(%s)->第%d跳(%s)", i+1, currentNode.NodeName, i+2, nextNode.NodeName)
						workItems = append(workItems, diagnosisWorkItem{
							fromNodeID:   currentNode.NodeID,
							toNode:       nextNode,
							hasChainHop:  true,
							ipPreference: ipPreference,
							description:  description,
							protocol:     defaultString(strings.ToLower(strings.TrimSpace(nextNode.Protocol)), protocol),
							metadata: map[string]interface{}{
								"fromChainType": 2,
								"fromInx":       currentNode.Inx,
								"toChainType":   2,
								"toInx":         nextNode.Inx,
							},
						})
					}
				} else {
					for _, outNode := range outNodes {
						description := fmt.Sprintf("第%d跳(%s)->出口(%s)", i+1, currentNode.NodeName, outNode.NodeName)
						workItems = append(workItems, diagnosisWorkItem{
							fromNodeID:   currentNode.NodeID,
							toNode:       outNode,
							hasChainHop:  true,
							ipPreference: ipPreference,
							description:  description,
							protocol:     defaultString(strings.ToLower(strings.TrimSpace(outNode.Protocol)), protocol),
							metadata: map[string]interface{}{
								"fromChainType": 2,
								"fromInx":       currentNode.Inx,
								"toChainType":   3,
							},
						})
					}
				}
			}
		}

		for _, outNode := range outNodes {
			for _, target := range targets {
				description := fmt.Sprintf("出口(%s)->目标(%s)", outNode.NodeName, target.Address)
				workItems = appendTargetDiagnosisWorkItems(workItems, outNode.NodeID, target, description, 3)
			}
		}
	default:
		for _, inNode := range inNodes {
			for _, target := range targets {
				description := fmt.Sprintf("入口(%s)->目标(%s)", inNode.NodeName, target.Address)
				workItems = appendTargetDiagnosisWorkItems(workItems, inNode.NodeID, target, description, 1)
			}
		}
	}

	return forward.Name, workItems, nil
}

func (h *Handler) diagnoseTunnelRuntime(ctx context.Context, tunnelID int64) (map[string]interface{}, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	tunnelName, tunnelType, workItems, err := h.prepareTunnelDiagnosis(tunnelID)
	if err != nil {
		return nil, err
	}

	results := h.runDiagnosisWorkItems(ctx, workItems, nil)

	payload := map[string]interface{}{
		"tunnelName": tunnelName,
		"tunnelType": tunnelType,
		"timestamp":  time.Now().UnixMilli(),
		"results":    results,
	}
	return payload, nil
}

func (h *Handler) prepareTunnelDiagnosis(tunnelID int64) (string, string, []diagnosisWorkItem, error) {
	tunnel, err := h.getTunnelRecord(tunnelID)
	if err != nil {
		return "", "", nil, err
	}

	tunnelName, err := h.repo.GetTunnelName(tunnelID)
	if err != nil {
		return "", "", nil, err
	}
	if tunnelName == "" {
		return "", "", nil, errTunnelNotFound
	}

	chainRows, err := h.listChainNodesForTunnel(tunnelID)
	if err != nil {
		return "", "", nil, err
	}
	if len(chainRows) == 0 {
		return "", "", nil, errTunnelConfigIncomplete
	}

	ipPreference := h.repo.GetTunnelIPPreference(tunnelID)
	protocol := strings.ToLower(strings.TrimSpace(tunnel.Protocol))
	// R3X-011 下发面：存量坏探测目标跳过外网腿（checked 内部已打
	// 告警日志），链路腿（节点间）不受影响、照常诊断。
	probeTarget, probeTargetOK := checkedTunnelProbeTargetValues(tunnel.ProbeTargetHost, tunnel.ProbeTargetPort)
	inNodes, chainHops, outNodes := splitChainNodeGroups(chainRows)
	workItems := make([]diagnosisWorkItem, 0, len(chainRows)*2)

	switch tunnel.Type {
	case 1:
		if probeTargetOK {
			for _, inNode := range inNodes {
				description := fmt.Sprintf("入口(%s)->外网", inNode.NodeName)
				workItems = append(workItems, diagnosisWorkItem{
					fromNodeID:  inNode.NodeID,
					targetIP:    probeTarget.Host,
					targetPort:  probeTarget.Port,
					description: description,
					protocol:    "tcp",
					metadata: map[string]interface{}{
						"fromChainType": 1,
					},
				})
			}
		}
	case 2:
		for _, inNode := range inNodes {
			if len(chainHops) > 0 {
				for _, firstNode := range chainHops[0] {
					description := fmt.Sprintf("入口(%s)->第1跳(%s)", inNode.NodeName, firstNode.NodeName)
					workItems = append(workItems, diagnosisWorkItem{
						fromNodeID:   inNode.NodeID,
						toNode:       firstNode,
						hasChainHop:  true,
						ipPreference: ipPreference,
						description:  description,
						protocol:     defaultString(strings.ToLower(strings.TrimSpace(firstNode.Protocol)), protocol),
						metadata: map[string]interface{}{
							"fromChainType": 1,
							"toChainType":   2,
							"toInx":         firstNode.Inx,
						},
					})
				}
			} else {
				for _, outNode := range outNodes {
					description := fmt.Sprintf("入口(%s)->出口(%s)", inNode.NodeName, outNode.NodeName)
					workItems = append(workItems, diagnosisWorkItem{
						fromNodeID:   inNode.NodeID,
						toNode:       outNode,
						hasChainHop:  true,
						ipPreference: ipPreference,
						description:  description,
						protocol:     defaultString(strings.ToLower(strings.TrimSpace(outNode.Protocol)), protocol),
						metadata: map[string]interface{}{
							"fromChainType": 1,
							"toChainType":   3,
						},
					})
				}
			}
		}

		for i, hop := range chainHops {
			for _, currentNode := range hop {
				if i+1 < len(chainHops) {
					for _, nextNode := range chainHops[i+1] {
						description := fmt.Sprintf("第%d跳(%s)->第%d跳(%s)", i+1, currentNode.NodeName, i+2, nextNode.NodeName)
						workItems = append(workItems, diagnosisWorkItem{
							fromNodeID:   currentNode.NodeID,
							toNode:       nextNode,
							hasChainHop:  true,
							ipPreference: ipPreference,
							description:  description,
							protocol:     defaultString(strings.ToLower(strings.TrimSpace(nextNode.Protocol)), protocol),
							metadata: map[string]interface{}{
								"fromChainType": 2,
								"fromInx":       currentNode.Inx,
								"toChainType":   2,
								"toInx":         nextNode.Inx,
							},
						})
					}
				} else {
					for _, outNode := range outNodes {
						description := fmt.Sprintf("第%d跳(%s)->出口(%s)", i+1, currentNode.NodeName, outNode.NodeName)
						workItems = append(workItems, diagnosisWorkItem{
							fromNodeID:   currentNode.NodeID,
							toNode:       outNode,
							hasChainHop:  true,
							ipPreference: ipPreference,
							description:  description,
							protocol:     defaultString(strings.ToLower(strings.TrimSpace(outNode.Protocol)), protocol),
							metadata: map[string]interface{}{
								"fromChainType": 2,
								"fromInx":       currentNode.Inx,
								"toChainType":   3,
							},
						})
					}
				}
			}
		}

		if probeTargetOK {
			for _, outNode := range outNodes {
				description := fmt.Sprintf("出口(%s)->外网", outNode.NodeName)
				workItems = append(workItems, diagnosisWorkItem{
					fromNodeID:  outNode.NodeID,
					targetIP:    probeTarget.Host,
					targetPort:  probeTarget.Port,
					description: description,
					protocol:    "tcp",
					metadata: map[string]interface{}{
						"fromChainType": 3,
					},
				})
			}
		}
	default:
		if probeTargetOK {
			for _, inNode := range inNodes {
				description := fmt.Sprintf("入口(%s)->外网", inNode.NodeName)
				workItems = append(workItems, diagnosisWorkItem{
					fromNodeID:  inNode.NodeID,
					targetIP:    probeTarget.Host,
					targetPort:  probeTarget.Port,
					description: description,
					protocol:    "tcp",
					metadata: map[string]interface{}{
						"fromChainType": 1,
					},
				})
			}
		}
	}

	tunnelType := map[bool]string{true: "端口转发", false: "隧道转发"}[tunnel.Type == 1]
	return tunnelName, tunnelType, workItems, nil
}

func splitChainNodeGroups(rows []chainNodeRecord) ([]chainNodeRecord, [][]chainNodeRecord, []chainNodeRecord) {
	inNodes := make([]chainNodeRecord, 0)
	outNodes := make([]chainNodeRecord, 0)
	chainByInx := map[int64][]chainNodeRecord{}
	hopOrder := make([]int64, 0)

	for _, row := range rows {
		switch row.ChainType {
		case 1:
			inNodes = append(inNodes, row)
		case 2:
			if _, ok := chainByInx[row.Inx]; !ok {
				hopOrder = append(hopOrder, row.Inx)
			}
			chainByInx[row.Inx] = append(chainByInx[row.Inx], row)
		case 3:
			outNodes = append(outNodes, row)
		}
	}

	sort.Slice(hopOrder, func(i, j int) bool { return hopOrder[i] < hopOrder[j] })
	chainHops := make([][]chainNodeRecord, 0, len(hopOrder))
	for _, inx := range hopOrder {
		chainHops = append(chainHops, chainByInx[inx])
	}

	return inNodes, chainHops, outNodes
}

func resolveDiagnosisTargets(remoteAddr string) ([]diagnosisTarget, error) {
	rawTargets := splitRemoteTargets(remoteAddr)
	if len(rawTargets) == 0 {
		return nil, errors.New("目标地址不能为空")
	}

	targets := make([]diagnosisTarget, 0, len(rawTargets))
	for _, raw := range rawTargets {
		ip, port, err := parseTargetAddress(raw)
		if err != nil {
			continue
		}
		targets = append(targets, diagnosisTarget{Address: raw, IP: ip, Port: port})
	}
	if len(targets) == 0 {
		return nil, errors.New("目标地址格式错误")
	}
	return targets, nil
}

func diagnosisContextMessage(ctx context.Context) string {
	if ctx == nil {
		return diagnosisRequestTimeoutMsg
	}
	switch ctx.Err() {
	case context.DeadlineExceeded:
		return diagnosisRequestTimeoutMsg
	case context.Canceled:
		return "诊断已取消"
	default:
		return diagnosisRequestTimeoutMsg
	}
}

func diagnosisExecOptionsFromContext(ctx context.Context) diagnosisExecOptions {
	timeout := diagnosisCommandTimeout
	if ctx != nil {
		if deadline, ok := ctx.Deadline(); ok {
			remaining := time.Until(deadline)
			if remaining <= 0 {
				remaining = 100 * time.Millisecond
			}
			if remaining < timeout {
				timeout = remaining
			}
		}
	}
	if timeout <= 0 {
		timeout = 100 * time.Millisecond
	}
	pingTimeoutMS := int(timeout / time.Millisecond)
	if pingTimeoutMS <= 0 {
		pingTimeoutMS = 100
	}
	return diagnosisExecOptions{
		commandTimeout: timeout,
		pingTimeoutMS:  pingTimeoutMS,
		timeoutMessage: diagnosisContextMessage(ctx),
	}
}

func newDiagnosisTimeoutItem(workItem diagnosisWorkItem, message string) map[string]interface{} {
	targetPort := workItem.targetPort
	if targetPort <= 0 {
		targetPort = workItem.toNode.Port
	}
	item := newDiagnosisResultItem(workItem.fromNodeID, workItem.targetIP, targetPort, workItem.description, workItem.metadata)
	item["success"] = false
	if strings.TrimSpace(message) == "" {
		message = diagnosisCommandTimeoutMsg
	}
	item["message"] = message
	return item
}

func (h *Handler) executeDiagnosisWorkItem(workItem diagnosisWorkItem, options diagnosisExecOptions) map[string]interface{} {
	single := make([]map[string]interface{}, 0, 1)
	nodeCache := map[int64]*nodeRecord{}
	if workItem.hasChainHop {
		h.appendChainHopDiagnosis(&single, nodeCache, workItem.fromNodeID, workItem.toNode, workItem.description, workItem.metadata, workItem.ipPreference, workItem.protocol, options)
	} else {
		h.appendPathDiagnosis(&single, nodeCache, workItem.fromNodeID, workItem.targetIP, workItem.targetPort, workItem.description, workItem.metadata, workItem.protocol, options)
	}

	if len(single) == 0 {
		return newDiagnosisTimeoutItem(workItem, "诊断任务未返回结果")
	}
	return single[0]
}

func (h *Handler) runDiagnosisWorkItems(ctx context.Context, workItems []diagnosisWorkItem, emitter diagnosisItemEmitter) []map[string]interface{} {
	if ctx == nil {
		ctx = context.Background()
	}
	results := make([]map[string]interface{}, len(workItems))
	if len(workItems) == 0 {
		return results
	}

	workerLimit := diagnosisMaxConcurrency
	if workerLimit < 1 {
		workerLimit = 1
	}
	if workerLimit > len(workItems) {
		workerLimit = len(workItems)
	}

	type diagnosisWorkResult struct {
		index int
		item  map[string]interface{}
	}

	jobs := make(chan int)
	resultCh := make(chan diagnosisWorkResult, len(workItems))

	var wg sync.WaitGroup
	for i := 0; i < workerLimit; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for index := range jobs {
				select {
				case <-ctx.Done():
					resultCh <- diagnosisWorkResult{index: index, item: newDiagnosisTimeoutItem(workItems[index], diagnosisContextMessage(ctx))}
					continue
				default:
				}
				options := diagnosisExecOptionsFromContext(ctx)
				resultCh <- diagnosisWorkResult{index: index, item: h.executeDiagnosisWorkItem(workItems[index], options)}
			}
		}()
	}

enqueueLoop:
	for i := 0; i < len(workItems); i++ {
		select {
		case <-ctx.Done():
			message := diagnosisContextMessage(ctx)
			for j := i; j < len(workItems); j++ {
				resultCh <- diagnosisWorkResult{index: j, item: newDiagnosisTimeoutItem(workItems[j], message)}
			}
			break enqueueLoop
		case jobs <- i:
		}
	}
	close(jobs)
	go func() {
		wg.Wait()
		close(resultCh)
	}()

	progress := diagnosisProgress{Total: len(workItems)}
	for result := range resultCh {
		results[result.index] = result.item
		if decorate := workItems[result.index].decorate; decorate != nil {
			decorate(result.item)
		}
		countDiagnosisResult(&progress, result.item)
		if emitter != nil {
			emitter(result.index, result.item, progress)
		}
	}

	for i := range results {
		if results[i] == nil {
			results[i] = newDiagnosisTimeoutItem(workItems[i], diagnosisCommandTimeoutMsg)
			if decorate := workItems[i].decorate; decorate != nil {
				decorate(results[i])
			}
		}
	}
	return results
}

func (h *Handler) cachedNode(nodeCache map[int64]*nodeRecord, nodeID int64) (*nodeRecord, error) {
	if node, ok := nodeCache[nodeID]; ok {
		return node, nil
	}
	node, err := h.getNodeRecord(nodeID)
	if err != nil {
		return nil, err
	}
	nodeCache[nodeID] = node
	return node, nil
}

func newDiagnosisResultItem(fromNodeID int64, targetIP string, targetPort int, description string, metadata map[string]interface{}) map[string]interface{} {
	item := map[string]interface{}{
		"nodeName":    fmt.Sprintf("node_%d", fromNodeID),
		"nodeId":      strconv.FormatInt(fromNodeID, 10),
		"targetIp":    targetIP,
		"targetPort":  targetPort,
		"description": description,
		"averageTime": 0,
		"packetLoss":  100,
	}
	for k, v := range metadata {
		item[k] = v
	}
	return item
}

func (h *Handler) appendFailedDiagnosis(results *[]map[string]interface{}, nodeCache map[int64]*nodeRecord, fromNodeID int64, targetIP string, targetPort int, description string, metadata map[string]interface{}, message string) {
	item := newDiagnosisResultItem(fromNodeID, targetIP, targetPort, description, metadata)
	if node, err := h.cachedNode(nodeCache, fromNodeID); err == nil {
		item["nodeName"] = node.Name
	}
	if strings.TrimSpace(message) == "" {
		message = "连接失败"
	}
	item["success"] = false
	item["message"] = message
	*results = append(*results, item)
}

func (h *Handler) appendPathDiagnosis(results *[]map[string]interface{}, nodeCache map[int64]*nodeRecord, fromNodeID int64, targetIP string, targetPort int, description string, metadata map[string]interface{}, protocol string, options diagnosisExecOptions) {
	item := newDiagnosisResultItem(fromNodeID, targetIP, targetPort, description, metadata)

	fromNode, err := h.cachedNode(nodeCache, fromNodeID)
	if err != nil {
		item["success"] = false
		item["message"] = err.Error()
		*results = append(*results, item)
		return
	}
	item["nodeName"] = fromNode.Name

	// E-02：回环目标不探活。转发目标常为出口节点本机的回环服务
	// （如 127.0.0.1:18080），agent 的 TcpPing 在拨号前按
	// PolicyHardDenyOrLoopback 拒绝对回环的探活（"目标地址不允许"），
	// 但真实流量走转发本就通——此前该腿恒报失败是假阴性。本处在
	// 探活前直接收口为「未探活」形态（与 R6-L4-01 的未验证形态同
	// 形：success=false、unverified=true、延迟/丢包为 null，不计
	// 成败，前端据 unverified 呈中性托盘），且绝不向 agent 下发
	// 对回环目标的真实探活连接。
	if diagnosisTargetIsLoopback(targetIP) {
		markDiagnosisItemLoopbackSkipped(item)
		*results = append(*results, item)
		return
	}

	var (
		pingData map[string]interface{}
		pingErr  error
	)
	pingData, pingErr = h.pingViaNode(fromNodeID, targetIP, targetPort, protocol, options)
	if pingErr != nil {
		item["success"] = false
		item["message"] = pingErr.Error()
		*results = append(*results, item)
		return
	}

	// R6-L4-01：UDP 探测不可实测（agent 只 Dial 不发包、无通用回声
	// 协议），其 success/延迟/丢包都不是目标路径的测量值。本组装点
	// 是全部手动诊断呈现面（目标腿/链腿/nft 腿/联邦远端回传）
	// 的唯一汇入口，在此单点把已执行 UDP 探测的结果收口为「未验证」
	// 形态：agent 明确回 unverified 标记（新 agent）或回 success=true
	// （老 agent 的 dial 成功）都收口；agent 回真实失败（DNS 解析
	// 失败等探测前错误、success=false 且无标记）保持失败呈现——
	// 那是与协议无关的目标错误，不是冒充实测。命令级失败
	// （pingErr）同理保持失败（见上方分支）。R7-028 后目标腿与
	// nft 腿只生成 TCP 项，本收口实际服务链路段 UDP 传输腿与
	// 联邦远端回传的 UDP 结果。
	if isUDPBasedProtocol(protocol) && (asBool(pingData["unverified"], false) || asBool(pingData["success"], false)) {
		markDiagnosisItemUnverified(item, protocol)
		*results = append(*results, item)
		return
	}

	success := asBool(pingData["success"], false)
	item["success"] = success
	item["averageTime"] = asFloat(pingData["averageTime"], 0)
	item["packetLoss"] = asFloat(pingData["packetLoss"], 100)

	message := strings.TrimSpace(asString(pingData["message"]))
	if success {
		if message == "" {
			message = "连接成功"
		}
	} else {
		if message == "" {
			message = strings.TrimSpace(asString(pingData["errorMessage"]))
		}
		if message == "" {
			message = "连接失败"
		}
	}
	item["message"] = message
	*results = append(*results, item)
}

// diagnosisUDPUnverifiedMessage 是未验证项的规范文案（R6-L4-01）：
// agent 契约、后端组装与前端呈现三层的「未验证」形态以此为准——
// 未验证项 success=false 但不计成败、averageTime/packetLoss 为
// null（未测），前端据 unverified 标记呈中性「未验证」托盘。
const diagnosisUDPUnverifiedMessage = "UDP 无法实测连通性（无通用回声协议），本项未验证"

// diagnosisLoopbackSkippedMessage 是回环目标「未探活」项的规范文案
// （E-02）：与 diagnosisUDPUnverifiedMessage 同为「未验证」形态的
// 固定文案，但含义不同——UDP 是“测不了”，回环是“不探活”；调用方
// 据 message 与 unverified 标记区分「未探活」与「探活失败」。
const diagnosisLoopbackSkippedMessage = "回环目标不探活：目标为节点本机回环地址，诊断跳过该腿探活（真实流量不受影响）"

// diagnosisTargetIsLoopback 判定诊断目标是否为回环目标：字面回环
// IP（127.0.0.0/8、::1）或回环别名主机名；别名名单与
// tunnel_probe_target.go 的保存面名单同源。
func diagnosisTargetIsLoopback(targetIP string) bool {
	if ip := net.ParseIP(strings.TrimSpace(targetIP)); ip != nil {
		return ip.IsLoopback()
	}
	lower := strings.ToLower(strings.TrimSuffix(strings.TrimSpace(targetIP), "."))
	if lower == "localhost" || strings.HasSuffix(lower, ".localhost") {
		return true
	}
	switch lower {
	case "ip6-localhost", "ip6-loopback", "localhost.localdomain":
		return true
	}
	return false
}

// markDiagnosisItemLoopbackSkipped 把一个回环目标腿收口为「未探活」
// 形态（E-02）：与 markDiagnosisItemUnverified 同形（success=false、
// unverified=true、延迟/丢包为 null，不计成败），文案为回环专用。
func markDiagnosisItemLoopbackSkipped(item map[string]interface{}) {
	item["success"] = false
	item["unverified"] = true
	item["averageTime"] = nil
	item["packetLoss"] = nil
	item["message"] = diagnosisLoopbackSkippedMessage
}

// markDiagnosisItemUnverified 把一个已执行 UDP 探测的结果项收口
// 为未验证形态（R6-L4-01 单点定义）：不得呈 success、不得携带
// 伪造数值（延迟/丢包置 null）。agent 线上报文的数值字段在此
// 形态下只是零值（agent 侧结构体字段无 omitempty、恒序列化），
// 由本处统一覆写为 null 后才出面板——零值不是测量值，任何直接
// 消费 agent 原始报文的新面都须先判 unverified。链路段项的
// metadata 原本不带 protocol，在此补上本腿协议以便呈现层区分
// （已带 protocol 的腿项不覆盖）。
func markDiagnosisItemUnverified(item map[string]interface{}, protocol string) {
	item["success"] = false
	item["unverified"] = true
	item["averageTime"] = nil
	item["packetLoss"] = nil
	item["message"] = diagnosisUDPUnverifiedMessage
	if _, ok := item["protocol"]; !ok {
		item["protocol"] = strings.ToLower(strings.TrimSpace(protocol))
	}
}

func (h *Handler) appendChainHopDiagnosis(results *[]map[string]interface{}, nodeCache map[int64]*nodeRecord, fromNodeID int64, toNode chainNodeRecord, description string, metadata map[string]interface{}, ipPreference string, protocol string, options diagnosisExecOptions) {
	fromNode, _ := h.cachedNode(nodeCache, fromNodeID)
	targetNode, err := h.cachedNode(nodeCache, toNode.NodeID)
	if err != nil {
		h.appendFailedDiagnosis(results, nodeCache, fromNodeID, "", 0, description, metadata, err.Error())
		return
	}
	// L4-07：链行未分配监听口（port≤0，仅存量异常行/联邦待预留行）
	// 时不发起探测。resolveChainProbeTarget 的回退链（范围首口→
	// 443）是 R3 收敛的探测面统一代表性口径（质量探测/延迟/best-
	// exit 共用、K7 钉一致性），但诊断呈现面把每条腿当作链路健康
	// 结论：打虚构口得到的结果（443 上无关服务应答/无关失败）不
	// 得冒充该腿结论，故诊断面在此守卫、诚实呈现为未探测失败项。
	if toNode.Port <= 0 {
		h.appendFailedDiagnosis(results, nodeCache, fromNodeID, stripShareHostPort(targetNode.ServerIP), 0, description, metadata, "链路段未分配监听端口，无法探测")
		return
	}
	targetIP, targetPort, err := resolveChainProbeTarget(fromNode, targetNode, toNode.Port, ipPreference, toNode.ConnectIP)
	if err != nil {
		// R28-FIX-F01（sweep）：展示面 targetIp 亦须为裸 host。
		h.appendFailedDiagnosis(results, nodeCache, fromNodeID, stripShareHostPort(targetNode.ServerIP), toNode.Port, description, metadata, err.Error())
		return
	}
	h.appendPathDiagnosis(results, nodeCache, fromNodeID, targetIP, targetPort, description, metadata, protocol, options)
}

func resolveChainProbeTarget(fromNode, targetNode *nodeRecord, preferredPort int, ipPreference string, connectIp string) (string, int, error) {
	if targetNode == nil {
		return "", 0, errors.New("目标节点不存在")
	}
	host, err := selectTunnelDialHost(fromNode, targetNode, ipPreference, connectIp)
	if err != nil {
		// R28-FIX-F01（sweep）：回退拨号 host 可源自含 :port 的
		// ServerIP；剥离后才可作拨号目标，否则 JoinHostPort 式
		// 拼接产出不可拨号地址。
		host = stripShareHostPort(targetNode.ServerIP)
	}
	if host == "" {
		return "", 0, errors.New("目标节点地址为空")
	}
	// 回退链（首选口→范围首口→443）是 R3 收敛的探测面统一代表性
	// 口径：resolveBestExitProbeTarget 已与本函数收敛为同一实现，
	// 质量探测/中转延迟/best-exit 共用，K7 钉两解析器一致——不得
	// 在此单边改动。诊断呈现面对「链行无真实监听口」的诚实性由
	// appendChainHopDiagnosis 的守卫单独保证（L4-07）。
	port := preferredPort
	if port <= 0 {
		port = firstPortFromRange(targetNode.PortRange)
	}
	if port <= 0 {
		port = 443
	}
	return host, port, nil
}

func firstPortFromRange(portRange string) int {
	portRange = strings.TrimSpace(portRange)
	if portRange == "" {
		return 0
	}
	first := strings.Split(portRange, ",")[0]
	first = strings.TrimSpace(first)
	if strings.Contains(first, "-") {
		parts := strings.SplitN(first, "-", 2)
		if len(parts) != 2 {
			return 0
		}
		p, err := strconv.Atoi(strings.TrimSpace(parts[0]))
		if err != nil || p <= 0 || p > 65535 {
			return 0
		}
		return p
	}
	p, err := strconv.Atoi(first)
	if err != nil || p <= 0 || p > 65535 {
		return 0
	}
	return p
}

func (h *Handler) listChainNodesForTunnel(tunnelID int64) ([]chainNodeRecord, error) {
	// R2-F4-01：纯仓储直通，标记后由调用方守卫泛化。
	rows, err := h.repo.ListChainNodesForTunnel(tunnelID)
	if err != nil {
		return nil, markRepoError(err)
	}
	return rows, nil
}

func (h *Handler) tcpPingViaNode(nodeID int64, ip string, port int, options diagnosisExecOptions) (map[string]interface{}, error) {
	if options.commandTimeout <= 0 {
		options.commandTimeout = diagnosisCommandTimeout
	}
	if options.pingTimeoutMS <= 0 {
		options.pingTimeoutMS = int(diagnosisCommandTimeout / time.Millisecond)
	}
	pingCount := options.pingCount
	if pingCount <= 0 {
		pingCount = 4
	}
	res, err := h.sendTCPPing(nodeID, map[string]interface{}{
		"ip":      ip,
		"port":    port,
		"count":   pingCount,
		"timeout": options.pingTimeoutMS,
	}, options.commandTimeout)
	if err != nil {
		return nil, err
	}
	if res.Data == nil {
		return nil, errors.New("节点未返回诊断数据")
	}
	return res.Data, nil
}

func isUDPBasedProtocol(protocol string) bool {
	p := strings.ToLower(strings.TrimSpace(protocol))
	return p == "kcp" || p == "udp" || p == "quic"
}

// chainSegmentProtocol 是段协议的统一判定口径：段行自身协议优先、
// 为空回退隧道协议——与诊断 prepare 构造链腿工作项时的
// defaultString(seg.Protocol, tunnel.Protocol) 逐字一致。质量探测
// （tunnel_quality_prober）判定某段是否 UDP 协议段必须经此口径，
// 不得另行只看段行字段（存量段行 protocol 可为空）。
func chainSegmentProtocol(segmentProtocol, tunnelProtocol string) string {
	p := strings.ToLower(strings.TrimSpace(segmentProtocol))
	if p == "" {
		p = strings.ToLower(strings.TrimSpace(tunnelProtocol))
	}
	return p
}

// nodeListenAddrForProtocol 按协议取节点的监听地址：UDP 族
// （udp/kcp/quic）取 UDPListenAddr，其余取 TCPListenAddr。与
// buildForwardServiceConfigs 的分取口径一致（F-UDP-6：链服务与联邦
// 角色服务曾全协议绑 TCPListenAddr，两地址被配成不同值时绑错
// 地址不可达）。
func nodeListenAddrForProtocol(node *nodeRecord, protocol string) string {
	if node == nil {
		return ""
	}
	if isUDPBasedProtocol(protocol) {
		return node.UDPListenAddr
	}
	return node.TCPListenAddr
}

func (h *Handler) pingViaNode(nodeID int64, ip string, port int, protocol string, options diagnosisExecOptions) (map[string]interface{}, error) {
	if isUDPBasedProtocol(protocol) {
		return h.udpPingViaNode(nodeID, ip, port, options)
	}
	return h.tcpPingViaNode(nodeID, ip, port, options)
}

func (h *Handler) udpPingViaNode(nodeID int64, ip string, port int, options diagnosisExecOptions) (map[string]interface{}, error) {
	if options.commandTimeout <= 0 {
		options.commandTimeout = diagnosisCommandTimeout
	}
	if options.pingTimeoutMS <= 0 {
		options.pingTimeoutMS = int(diagnosisCommandTimeout / time.Millisecond)
	}
	res, err := udpPingSend(h, nodeID, map[string]interface{}{
		"ip":      ip,
		"port":    port,
		"count":   4,
		"timeout": options.pingTimeoutMS,
	}, options.commandTimeout)
	if err != nil {
		return nil, err
	}
	if res.Data == nil {
		return nil, errors.New("节点未返回诊断数据")
	}
	return res.Data, nil
}

// splitRemoteTargets 是转发目标的消费侧切分器（gost 渲染、realm
// 端点、转发诊断、中转延迟共用）。R8-06（H-F3-01）：此前只切逗号，
// 与校验侧 splitRemoteParts（逗号/换行/CR，forward.md 明文承诺）口
// 径分歧——换行分隔的多目标校验按 N 段过、渲染成 1 个含 \n 的不可
// 拨号节点静默全灭。现直接复用 splitRemoteParts 保证两侧恒同口径
// （切分、TrimSpace、丢空段全一致），每段再过 processServerAddress
// 做 IPv6 括号化等渲染归一。存量已落库的换行形态行无需迁移：新口
// 径下自动按多目标正确渲染（复活属预期）。
//
// R9-09（I-F3-01）在此之上加有效段过滤：归一后无有效目标的段
// （"#"、纯 scheme、纯格式符段，判据 remoteNormalizedTargetEffective
// 与写面谓词共用）在消费侧丢弃、不渲染空/不可拨节点——R9-09 前
// 经管理员面/开关面/恢复面落库的存量坏行（如 "1.2.3.4:80,#"）自
// 此只渲染其有效目标，全死行渲染零目标、四消费面（gost 零节点、
// realm 的 len(Remotes)==0 显式拒绝、诊断与中转延迟的 len==0 显
// 式收口）均有定义行为，不再静默生成空节点。切分口径本身不变：
// 有效段与 splitRemoteParts 逐段对应、逐段渲染归一同前。
func splitRemoteTargets(remoteAddr string) []string {
	parts := splitRemoteParts(remoteAddr)
	out := make([]string, 0, len(parts))
	for _, part := range parts {
		processed := processServerAddress(part)
		if !remoteNormalizedTargetEffective(processed) {
			continue
		}
		out = append(out, processed)
	}
	return out
}

func parseTargetAddress(addr string) (string, int, error) {
	addr = strings.TrimSpace(addr)
	if addr == "" {
		return "", 0, errors.New("empty address")
	}
	host, portStr, err := net.SplitHostPort(addr)
	if err != nil {
		idx := strings.LastIndex(addr, ":")
		if idx <= 0 || idx >= len(addr)-1 {
			return "", 0, err
		}
		host = strings.TrimSpace(addr[:idx])
		portStr = strings.TrimSpace(addr[idx+1:])
		// PC-06: the fallback must not silently slice a double-port value
		// ("203.0.113.7:8080:9090" -> host "203.0.113.7:8080"). The sliced
		// host must be a bare IP or contain no colon (hostname); otherwise
		// the input is malformed. The bare-IPv6 fallback ("2001:db8::1:443"
		// -> host "2001:db8::1") is preserved because ParseIP succeeds.
		if net.ParseIP(host) == nil && strings.Contains(host, ":") {
			return "", 0, errors.New("invalid host")
		}
	}
	port, err := strconv.Atoi(strings.TrimSpace(portStr))
	if err != nil || port <= 0 || port > 65535 {
		return "", 0, errors.New("invalid port")
	}
	host = strings.Trim(strings.TrimSpace(host), "[]")
	if host == "" {
		return "", 0, errors.New("invalid host")
	}
	return host, port, nil
}

func buildForwardServiceBase(forwardID, userID, userTunnelID int64) string {
	return fmt.Sprintf("%d_%d_%d", forwardID, userID, userTunnelID)
}

func buildForwardServiceBaseWithResolvedUserTunnel(forwardID, userID, resolvedUserTunnelID int64) string {
	if resolvedUserTunnelID <= 0 {
		return buildForwardServiceBase(forwardID, userID, 0)
	}
	return buildForwardServiceBase(forwardID, userID, resolvedUserTunnelID)
}

func buildForwardServiceBaseCandidates(forwardID, userID, preferredUserTunnelID int64, userTunnelIDs []int64) []string {
	orderedIDs := make([]int64, 0, len(userTunnelIDs)+2)
	seen := make(map[int64]struct{}, len(userTunnelIDs)+2)

	appendID := func(id int64) {
		if _, ok := seen[id]; ok {
			return
		}
		seen[id] = struct{}{}
		orderedIDs = append(orderedIDs, id)
	}

	appendID(preferredUserTunnelID)
	for _, id := range userTunnelIDs {
		appendID(id)
	}
	appendID(0)

	bases := make([]string, 0, len(orderedIDs))
	for _, id := range orderedIDs {
		bases = append(bases, buildForwardServiceBase(forwardID, userID, id))
	}
	return bases
}

func buildForwardControlServiceNames(base, commandType string) []string {
	names := []string{base + "_tcp", base + "_udp"}
	if strings.EqualFold(strings.TrimSpace(commandType), "DeleteService") {
		return append([]string{base}, names...)
	}
	return names
}

func shouldTryLegacySingleService(commandType string) bool {
	cmd := strings.ToLower(strings.TrimSpace(commandType))
	return cmd == "pauseservice" || cmd == "resumeservice"
}

// notFoundWordPattern matches "not found" as whole words, with an
// optional space/hyphen/underscore separator: "service not found",
// "404 not found", "not-found" and "notfound" match, but "not foundry"
// does not. The old strings.Contains(msg, "not found") classified
// any text containing that substring as a missing resource (EF-P3-03:
// tolerateNotFound would swallow a real failure, isRetryableError
// would call it terminal). The compact forms follow the sibling
// isAlreadyExistsMessage, which likewise accepts "alreadyexists".
var notFoundWordPattern = regexp.MustCompile(`\bnot[\s\-_]*found\b`)

func isNotFoundError(err error) bool {
	if err == nil {
		return false
	}
	msg := strings.ToLower(strings.TrimSpace(err.Error()))
	return notFoundWordPattern.MatchString(msg) || strings.Contains(msg, "不存在")
}

func isAlreadyExistsMessage(message string) bool {
	msg := strings.ToLower(strings.TrimSpace(message))
	if msg == "" {
		return false
	}
	if isAddressAlreadyInUseMessage(msg) {
		return false
	}
	compact := compactErrorMessage(msg)
	return strings.Contains(msg, "already exists") || strings.Contains(msg, "已存在") || strings.Contains(compact, "alreadyexists")
}

func isBindAddressInUseError(err error) bool {
	if err == nil {
		return false
	}
	msg := strings.ToLower(strings.TrimSpace(err.Error()))
	if msg == "" {
		return false
	}
	return isAddressAlreadyInUseMessage(msg) || strings.Contains(msg, "cannot assign requested address")
}

func isAddressAlreadyInUseError(err error) bool {
	if err == nil {
		return false
	}
	return isAddressAlreadyInUseMessage(strings.ToLower(strings.TrimSpace(err.Error())))
}

func isAddressAlreadyInUseMessage(msg string) bool {
	if msg == "" {
		return false
	}
	if strings.Contains(msg, "address already in use") {
		return true
	}
	return strings.Contains(compactErrorMessage(msg), "addressalreadyinuse")
}

func isCannotAssignRequestedAddressError(err error) bool {
	if err == nil {
		return false
	}
	msg := strings.ToLower(strings.TrimSpace(err.Error()))
	if msg == "" {
		return false
	}
	if strings.Contains(msg, "cannot assign requested address") {
		return true
	}
	return strings.Contains(compactErrorMessage(msg), "cannotassignrequestedaddress")
}

func compactErrorMessage(msg string) string {
	msg = strings.TrimSpace(msg)
	if msg == "" {
		return ""
	}
	return strings.Join(strings.Fields(strings.ToLower(msg)), "")
}

func buildForwardServiceConfigs(baseName string, forward *forwardRecord, tunnel *tunnelRecord, node *nodeRecord, port int, bindIP string, runtimeLimiters forwardRuntimeLimiters, connlogEntry bool, proxyProtocolAllowlist []string) []map[string]interface{} {
	protocols := []string{"tcp", "udp"}
	services := make([]map[string]interface{}, 0, 2)
	targets := splitRemoteTargets(forward.RemoteAddr)
	strategy := strings.TrimSpace(forward.Strategy)
	proxyProtocolReceive, proxyProtocolSend := normalizeForwardProxyProtocol(forward.ProxyProtocol, forward.ProxyProtocolReceive, forward.ProxyProtocolSend)
	if strategy == "" {
		strategy = "fifo"
	}

	for _, protocol := range protocols {
		listenerAddr := node.TCPListenAddr
		if protocol == "udp" {
			listenerAddr = node.UDPListenAddr
		}
		var serviceAddr string
		if bindIP != "" {
			trimmedBindIP := strings.TrimSpace(bindIP)
			if _, _, err := net.SplitHostPort(trimmedBindIP); err == nil {
				serviceAddr = processServerAddress(trimmedBindIP)
			} else {
				serviceAddr = processServerAddress(net.JoinHostPort(strings.Trim(trimmedBindIP, "[]"), strconv.Itoa(port)))
			}
		} else {
			// R32-FIX-F01：监听地址先剥离 :port 再与服务端口拼接
			// （bindIP 分支为 D-01「端口胜出」设计，不动）。须用
			// JoinHostPort 而非 "%s:%d" 直拼：裸 IPv6 监听地址拼
			// 端口后会被 processServerAddress 误读成另一个合法
			// IPv6 地址（见 realm.go 同注释）。
			serviceAddr = processServerAddress(net.JoinHostPort(strings.Trim(stripListenAddrPort(listenerAddr), "[]"), strconv.Itoa(port)))
		}
		service := map[string]interface{}{
			"name": fmt.Sprintf("%s_%s", baseName, protocol),
			"addr": serviceAddr,
			"handler": map[string]interface{}{
				"type": protocol,
			},
			"listener": map[string]interface{}{
				"type": protocol,
			},
			"forwarder": map[string]interface{}{
				"nodes": buildForwarderNodes(targets),
				"selector": map[string]interface{}{
					"strategy":    strategy,
					"maxFails":    1,
					"failTimeout": "600s",
				},
			},
		}
		if runtimeLimiters.ConnLimiter != "" {
			service["climiter"] = runtimeLimiters.ConnLimiter
		}
		if runtimeLimiters.TrafficLimiter != "" {
			service["limiter"] = runtimeLimiters.TrafficLimiter
		}
		// L1（Fix-1）：PROXY 协议只写给 TCP 服务。UDP 服务一旦带
		// proxyProtocol，forward handler 拨号后即把 PROXY 头写进
		// 已拨连接、成为 UDP 首个 relay 帧；Xray 的
		// acceptProxyProtocol 是 TCP 流选项，UDP 面不解析，该帧
		// 在 SS 入站做 AEAD 认证失败而丢弃（直连 SS 腿上头是独立
		// 数据报，只丢该头数据报；经隧道链时头字节进入已建好的
		// relay TCP 流、成为首帧前的垃圾字节，首帧被污染——是否
		// 吃掉游戏首包取决于 FUDP 帧解析容错，未验）。接收侧同
		// 理：UDP listener 根本不读 ProxyProtocol 选项，写上也
		// 是死配置，故两档一并只给 TCP。
		// R18-C5-01：PROXY 接收只在 allowlist 非空时才装配。
		// proxyProtocolAllowlist 是调用方按面板已知拓扑现算的
		// 可信发送方（见 proxyProtocolReceiveAllowlistForForward）；
		// 为空表示没有面板已知的可信发送方——此时装配 receive
		// 等于让任意直连客户端伪造日志里的“真实客户端 IP”，故
		// fail-closed：不写 proxyProtocol（agent 侧不解析 PROXY
		// 头），调用方另以警告告知管理员。非空时 allowlist 随
		// 服务 metadata 与 listener metadata 一并下发，agent 侧
		// 以 Lax 白名单策略执行（白名单外发来的头直接忽略、按
		// 真实对端记日志，连接本身不受影响）。
		if protocol == "tcp" && proxyProtocolReceive > 0 && len(proxyProtocolAllowlist) > 0 {
			serviceMetadata := ensureServiceMetadata(service)
			serviceMetadata["proxyProtocol"] = proxyProtocolReceive
			serviceMetadata["proxyProtocolAllowlist"] = proxyProtocolAllowlist
			listenerConfig := service["listener"].(map[string]interface{})
			listenerMetadata, _ := listenerConfig["metadata"].(map[string]interface{})
			if listenerMetadata == nil {
				listenerMetadata = map[string]interface{}{}
				listenerConfig["metadata"] = listenerMetadata
			}
			listenerMetadata["proxyProtocolAllowlist"] = proxyProtocolAllowlist
		}
		if node.IdleTimeoutSeconds > 0 {
			// 节点级无进展拆除阈值（秒）随服务 metadata 下发，
			// agent 加载配置时收敛为全节点窗口（默认关，见
			// doc/guide/forward.md「会话无进展拆除」）。
			ensureServiceMetadata(service)["idleTimeout"] = node.IdleTimeoutSeconds
		}
		// 根治两档窗口（秒）与兜底滴流上限（字节/秒）随同一通道
		// 下发，agent 加载时收敛为全节点值（默认关）。
		if node.EdgeIdleTimeoutSeconds > 0 {
			ensureServiceMetadata(service)["edgeIdleTimeout"] = node.EdgeIdleTimeoutSeconds
		}
		if node.BackstopIdleTimeoutSeconds > 0 {
			ensureServiceMetadata(service)["backstopIdleTimeout"] = node.BackstopIdleTimeoutSeconds
		}
		if node.BackstopTrickleBps > 0 {
			ensureServiceMetadata(service)["backstopTrickleBps"] = node.BackstopTrickleBps
		}
		{
			// 僵尸会话根治角色标记：本 builder 产出的服务（tcp/
			// udp 一对）就是客户端直连的入口面——接受连接的对端
			// 即真实客户端（NAT 只改写报文头、不终止 TCP，签收
			// 证据仍属客户端），agent 只在此角色上启用「入口判
			// 死」（客户端腿 TCP_INFO 证明数据无人签收才拆）。
			// udp 一侧没有 TCP 套接字、判死天然不适用，标记仅为
			// 角色口径统一，agent 侧对无 TCP 的会话不取证、不拆。
			// 隧道段服务（tunnel_<id>）恒为 backstop（见
			// buildTunnelChainServiceConfig）；内核入站/nftables
			// 链头没有 gost 服务、不在此覆盖内。
			handlerConfig := service["handler"].(map[string]interface{})
			handlerMetadata, _ := handlerConfig["metadata"].(map[string]interface{})
			if handlerMetadata == nil {
				handlerMetadata = map[string]interface{}{}
				handlerConfig["metadata"] = handlerMetadata
			}
			handlerMetadata["reapRole"] = "edge"
		}
		if mark := connlogEntryMetadata(connlogEntry, service["name"].(string)); mark != nil {
			// 入站连接日志（U7）：托管中转的入口服务显式标记，
			// agent 只对带标记的服务采集连接事件（见
			// connlog_marks.go）。普通转发恒无此标记。
			serviceMetadata := ensureServiceMetadata(service)
			for k, v := range mark {
				serviceMetadata[k] = v
			}
		}
		// L1（Fix-1）：见上方接收侧注释——UDP 服务不得带
		// proxyProtocol，发送侧只写给 TCP 服务。
		if protocol == "tcp" && proxyProtocolSend > 0 {
			handlerConfig := service["handler"].(map[string]interface{})
			if handlerConfig["metadata"] == nil {
				handlerConfig["metadata"] = map[string]interface{}{}
			}
			handlerConfig["metadata"].(map[string]interface{})["proxyProtocol"] = proxyProtocolSend
		}
		if protocol == "udp" {
			listenerMetadata := map[string]interface{}{
				"keepAlive": true,
				// UDP session idle TTL 5m: the pool reaps only after
				// two ticks, so the effective window is (5m, 10m];
				// 30s reaped sessions after 30-60s of bidirectional
				// silence. Aligned with internal/net/udp DefaultTTL
				// and with sing-box udp_timeout / Xray connIdle
				// defaults (both 300s).
				"ttl": "300s",
			}
			service["listener"].(map[string]interface{})["metadata"] = listenerMetadata
		}
		if forward.TargetPolicy == "public" {
			service["bypass"] = "ovo-no-private"
		}
		if tunnel != nil && tunnel.Type == 2 {
			service["handler"].(map[string]interface{})["chain"] = fmt.Sprintf("chains_%d", forward.TunnelID)
		}
		if tunnel != nil && tunnel.Type == 1 && strings.TrimSpace(node.InterfaceName) != "" {
			serviceMetadata := ensureServiceMetadata(service)
			serviceMetadata["interface"] = node.InterfaceName
		}
		services = append(services, service)
	}

	return services
}

func buildForwarderNodes(targets []string) []map[string]interface{} {
	nodes := make([]map[string]interface{}, 0, len(targets))
	for i, addr := range targets {
		nodes = append(nodes, map[string]interface{}{
			"name": fmt.Sprintf("node_%d", i+1),
			"addr": addr,
		})
	}
	return nodes
}

func ensureServiceMetadata(service map[string]interface{}) map[string]interface{} {
	if service["metadata"] == nil {
		service["metadata"] = map[string]interface{}{}
	}
	metadata, ok := service["metadata"].(map[string]interface{})
	if !ok {
		metadata = map[string]interface{}{}
		service["metadata"] = metadata
	}
	return metadata
}

func normalizeForwardProxyProtocol(legacy, receive, send int) (int, int) {
	if send == 0 && legacy > 0 {
		send = legacy
	}
	return receive, send
}

// proxyProtocolReceiveDisabledWarning 是 PROXY 接收被 fail-closed
// 弃用时进回执 warnings 的文案：点名转发、说明原因（没有面板
// 已知的可信发送方）与后果（接收未启用、伪造不再可能）。
func proxyProtocolReceiveDisabledWarning(forwardName string) string {
	return fmt.Sprintf("转发「%s」开启了 PROXY 接收，但未找到面板已知的可信 PROXY 发送方，已不启用接收，直连客户端无法伪造日志中的真实 IP", forwardName)
}

// proxyProtocolEntryTargetMatches reports whether one RemoteAddr
// target (host:port) dials the given forward entry (node, port),
// mirroring targetDialsInbound's matching rules: the host must be
// one of the entry node's addresses, or loopback with the sender's
// entry running on this node (senderEntryNodeIDs). A hostname is
// never matched (no DNS here). The second return value reports a
// loopback match, whose dial originates on this node itself.
func proxyProtocolEntryTargetMatches(target string, node *nodeRecord, port int, senderEntryNodeIDs map[int64]bool) (matched bool, loopback bool) {
	host, targetPort, err := parseTargetAddress(target)
	if err != nil || targetPort != port {
		return false, false
	}
	host = strings.Trim(strings.TrimSpace(host), "[]")
	if host == "" {
		return false, false
	}
	if ip := net.ParseIP(host); ip != nil && ip.IsLoopback() {
		return senderEntryNodeIDs[node.ID], true
	}
	if strings.EqualFold(host, "localhost") {
		return senderEntryNodeIDs[node.ID], true
	}
	if node != nil {
		for _, cand := range []string{strings.TrimSpace(node.ServerIP), strings.TrimSpace(node.ServerIPv4), strings.TrimSpace(node.ServerIPv6)} {
			if cand != "" && strings.EqualFold(strings.Trim(cand, "[]"), host) {
				return true, false
			}
		}
	}
	return false, false
}

// proxyProtocolReceiveAllowlistForForward derives the trusted
// PROXY senders for one forward entry (node, port) from the
// panel-known topology (R18-C5-01): a forward counts as a sender
// only when its send side is on AND one of its RemoteAddr targets
// dials this entry. Each such sender contributes the IPs of the
// nodes its entry services run on — the dial originates there —
// plus a loopback literal when the matching target was loopback
// (the dial then originates on this node itself). Hostnames never
// match, and a sender with no usable node IPs contributes
// nothing. The list is sorted and deduplicated. An empty result
// means "no trusted sender is known": the caller must not arm
// PROXY receive at all (fail-closed). A repository read failure
// also yields empty (fail-closed) and is only logged.
func (h *Handler) proxyProtocolReceiveAllowlistForForward(forward *forwardRecord, node *nodeRecord, port int) []string {
	if h == nil || h.repo == nil || forward == nil || node == nil || port <= 0 {
		return nil
	}
	if receive, _ := normalizeForwardProxyProtocol(forward.ProxyProtocol, forward.ProxyProtocolReceive, forward.ProxyProtocolSend); receive <= 0 {
		return nil
	}
	items, err := h.repo.ListForwards()
	if err != nil {
		log.Printf("proxy-protocol receive allowlist: list forwards failed forward_id=%d: %v", forward.ID, err)
		return nil
	}
	allowed := make(map[string]struct{})
	for _, item := range items {
		senderID := asInt64(item["id"], 0)
		if senderID <= 0 || senderID == forward.ID {
			continue
		}
		if asInt(item["proxyProtocolSend"], 0) <= 0 {
			continue
		}
		if strings.TrimSpace(asString(item["remoteAddr"])) == "" {
			continue
		}
		ports, err := h.listForwardPorts(senderID)
		if err != nil || len(ports) == 0 {
			continue
		}
		senderEntryNodeIDs := make(map[int64]bool, len(ports))
		for _, fp := range ports {
			if fp.NodeID > 0 {
				senderEntryNodeIDs[fp.NodeID] = true
			}
		}
		matched := false
		loopback := false
		for _, target := range splitRemoteTargets(asString(item["remoteAddr"])) {
			if m, lb := proxyProtocolEntryTargetMatches(target, node, port, senderEntryNodeIDs); m {
				matched = true
				if lb {
					loopback = true
				}
			}
		}
		if !matched {
			continue
		}
		if loopback {
			allowed["127.0.0.1"] = struct{}{}
			allowed["::1"] = struct{}{}
		}
		for entryNodeID := range senderEntryNodeIDs {
			rec, err := h.getNodeRecord(entryNodeID)
			if err != nil || rec == nil {
				continue
			}
			for _, cand := range []string{rec.ServerIP, rec.ServerIPv4, rec.ServerIPv6} {
				if ip := net.ParseIP(strings.Trim(strings.TrimSpace(cand), "[]")); ip != nil {
					allowed[ip.String()] = struct{}{}
				}
			}
		}
	}
	if len(allowed) == 0 {
		return nil
	}
	out := make([]string, 0, len(allowed))
	for ip := range allowed {
		out = append(out, ip)
	}
	sort.Strings(out)
	return out
}

func processServerAddress(serverAddr string) string {
	serverAddr = normalizeServerAddressInput(serverAddr)
	if serverAddr == "" {
		return serverAddr
	}
	if strings.HasPrefix(serverAddr, "[") {
		return serverAddr
	}
	// If the input is a bare IPv6 host (no port), bracket it.
	// IPv6-with-port must be provided in bracket form: [::1]:443.
	if looksLikeIPv6(serverAddr) {
		if ip := net.ParseIP(serverAddr); ip != nil && ip.To4() == nil {
			// PC-03: "2001:db8::1:443" parses as a valid IPv6 literal, but
			// it arrives here as a bare-IPv6 host + Sprintf port
			// (mutations.go, control_plane.go,
			// realm.go). If the tail after the last ":" is a decimal
			// port and the prefix is itself a valid IP, treat the input as
			// host:port instead of bracketing the whole string (which would
			// fold the port into the address and drop the port component).
			if idx := strings.LastIndex(serverAddr, ":"); idx > 0 {
				if hostPart, portPart := serverAddr[:idx], serverAddr[idx+1:]; isDecimalPort(portPart) && net.ParseIP(hostPart) != nil {
					return "[" + hostPart + "]:" + portPart
				}
			}
			return "[" + serverAddr + "]"
		}
	}

	idx := strings.LastIndex(serverAddr, ":")
	if idx < 0 {
		if looksLikeIPv6(serverAddr) {
			return "[" + serverAddr + "]"
		}
		return serverAddr
	}
	host := strings.TrimSpace(serverAddr[:idx])
	port := strings.TrimSpace(serverAddr[idx+1:])
	if host == "" || port == "" {
		return serverAddr
	}
	if looksLikeIPv6(host) {
		return "[" + host + "]:" + port
	}
	return serverAddr
}

func normalizeServerAddressInput(serverAddr string) string {
	serverAddr = strings.TrimSpace(serverAddr)
	if serverAddr == "" {
		return serverAddr
	}

	if idx := strings.Index(serverAddr, "://"); idx > 0 {
		if parsed, err := url.Parse(serverAddr); err == nil {
			if host := strings.TrimSpace(parsed.Host); host != "" {
				return host
			}
		}
		serverAddr = serverAddr[idx+3:]
	}

	if idx := strings.IndexAny(serverAddr, "/?#"); idx >= 0 {
		serverAddr = serverAddr[:idx]
	}
	return strings.TrimSpace(serverAddr)
}

func looksLikeIPv6(address string) bool {
	return strings.Count(address, ":") >= 2
}

// isDecimalPort reports whether s is a decimal TCP/UDP port number (1-65535).
func isDecimalPort(s string) bool {
	if s == "" || len(s) > 5 {
		return false
	}
	for _, r := range s {
		if r < '0' || r > '9' {
			return false
		}
	}
	port, err := strconv.Atoi(s)
	return err == nil && port >= 1 && port <= 65535
}

func asBool(v interface{}, def bool) bool {
	s := strings.TrimSpace(strings.ToLower(asString(v)))
	if s == "" {
		return def
	}
	switch s {
	case "1", "t", "true", "yes", "y":
		return true
	case "0", "f", "false", "no", "n":
		return false
	default:
		return def
	}
}

func (h *Handler) ensureLimiterOnNode(nodeID int64, limiterID int64, speed int) error {
	if err := h.upsertLimiterOnNode(nodeID, limiterID, speed); err != nil {
		return fmt.Errorf("限速规则下发失败: %w", err)
	}

	return nil
}

func (h *Handler) ensureConnLimiterOnNode(nodeID int64, cfg forwardLimiterConfig) error {
	if cfg.Name == "" || len(cfg.Limits) == 0 {
		return nil
	}
	payload := map[string]interface{}{"name": cfg.Name, "limits": cfg.Limits}
	if _, err := h.sendNodeCommand(nodeID, "AddCLimiters", payload, false, false); err != nil {
		if !isAlreadyExistsMessage(err.Error()) {
			return fmt.Errorf("连接限制器下发失败: %w", err)
		}
		updatePayload := map[string]interface{}{"limiter": cfg.Name, "data": payload}
		if _, updateErr := h.sendNodeCommand(nodeID, "UpdateCLimiters", updatePayload, false, false); updateErr != nil {
			return fmt.Errorf("连接限制器更新失败: %w", updateErr)
		}
	}
	return nil
}

func buildConnLimiterConfigs(forward *forwardRecord, userMaxConn int) []forwardLimiterConfig {
	if forward == nil {
		return nil
	}
	if forward.MaxConn > 0 {
		limits := []string{fmt.Sprintf("$ %d", forward.MaxConn)}
		if forward.IPMaxConn > 0 {
			limits = append(limits, fmt.Sprintf("$$ %d", forward.IPMaxConn))
		}
		return []forwardLimiterConfig{{Name: forwardRuleConnLimiterName(forward), Limits: limits}}
	}
	configs := make([]forwardLimiterConfig, 0, 2)
	if userMaxConn > 0 {
		configs = append(configs, forwardLimiterConfig{Name: fmt.Sprintf("user_conn_limit_%d", forward.UserID), Limits: []string{fmt.Sprintf("$ %d", userMaxConn)}})
	}
	if forward.IPMaxConn > 0 {
		configs = append(configs, forwardLimiterConfig{Name: forwardRuleConnLimiterName(forward), Limits: []string{fmt.Sprintf("$$ %d", forward.IPMaxConn)}})
	}
	return configs
}

// R19-X-03：转发级连接限流器名。仅当转发带 rule 级连接限制
// （MaxConn>0 或 IPMaxConn>0）时存在，与 buildConnLimiterConfigs 发出
// rule_conn_limit_<id> 的条件一致；无限制时返回 ""，调用方跳过删除。
// user_conn_limit_<uid> 是同用户全部转发共享的，永不在此删除。
func forwardRuleConnLimiterName(forward *forwardRecord) string {
	if forward == nil || (forward.MaxConn <= 0 && forward.IPMaxConn <= 0) {
		return ""
	}
	return forwardRuleConnLimiterNameByID(forward.ID)
}

// forwardRuleConnLimiterNameByID 是 rule 级 climiter 的确定性名：只由
// 转发 ID 决定，与当前记录的限流值无关。R20-X-01 ②：删除兜底不得只按
// 当前记录值取名——更新清零限流后删除再也算不出旧名，孤儿永久残留；
// 按 ID 取名则更新-删除序列仍能命中旧名。agent 侧删不存在者为 noop，
// 从未带过限流的转发多发一次 DeleteCLimiters 亦无害。
func forwardRuleConnLimiterNameByID(forwardID int64) string {
	if forwardID <= 0 {
		return ""
	}
	return fmt.Sprintf("rule_conn_limit_%d", forwardID)
}

// deleteForwardConnLimiterOnNode 在转发服务已删后，尽力删除该转发在节点上
// 的 rule_conn_limit_<id> climiter。R19-X-03 根因：删转发路径只发
// DeleteService，从不发 DeleteCLimiters，climiter 在 gost.json 里永久残留
// （R20-F04 起 agent 启动自愈亦剪无引用 limiter，存量孤儿在 agent 下次
// 启动/重载时自愈；此处仍尽力删，不等重启）。失败只记日志、不向
// 调用方返回错误：服务已删、删库不应被一个 cosmetic 残留挡住；节点离线时
// 调用方本就走 S-04/重连清理分支、会经同一漏斗重试。agent 侧
// deleteConnLimiter 对不存在的名字亦返回成功，故重复发送无害。
// R20-X-01 ②：取名只按转发 ID，不再按当前记录的限流值（无限制返 "" 即
// 跳过的旧口径会在更新清零后漏删孤儿）；user_conn_limit_* 共享，永不删。
func (h *Handler) deleteForwardConnLimiterOnNode(forward *forwardRecord, nodeID int64) {
	if forward == nil {
		return
	}
	name := forwardRuleConnLimiterNameByID(forward.ID)
	if name == "" {
		return
	}
	if _, err := h.sendNodeCommand(nodeID, "DeleteCLimiters", map[string]interface{}{"limiter": name}, false, true); err != nil {
		log.Printf("forward delete: conn limiter cleanup failed node_id=%d forward_id=%d limiter=%s err=%v (continuing)", nodeID, forward.ID, name, err)
	}
}

// deleteStaleForwardConnLimiterOnNode 是 R20-X-01 ① 的更新路径清理：
// 旧配置带 rule 级限流、新配置已无时，失势的 rule_conn_limit_<id> 已
// 不再被任何服务引用，须删。调用方保证在服务推送成功后才调本函数
// （先推服务后删 limiter）；新配置仍带限流时不删——新 limiter 由
// ensureConnLimiterOnNode 原地 Add/Update，无需清理。user_conn_limit_*
// 为同用户共享，永不在此删除（新旧名均不含它）。
func (h *Handler) deleteStaleForwardConnLimiterOnNode(oldForward, newForward *forwardRecord, nodeID int64) {
	if oldForward == nil || newForward == nil {
		return
	}
	if forwardRuleConnLimiterName(oldForward) == "" {
		return
	}
	if forwardRuleConnLimiterName(newForward) != "" {
		return
	}
	h.deleteForwardConnLimiterOnNode(newForward, nodeID)
}

// A1-02：流量 limiter（DeleteLimiters）的删除编排。此前删转发只发
// DeleteService＋DeleteCLimiters，限速规则在节点上落的 LimiterConfig
// 条目无人删除，服务清零后仍残留在 agent gost.json（DeleteLimiters
// 全程零下发，真机收据总账实证）。与 deleteForwardConnLimiterOnNode
// 同纪律：服务已删后才调、失败只记日志不阻塞删库、离线节点由调用方
// S-04 分支拦截不到此处（重连后由配置上报对账 cleanNodeConfigs 按
// 全集差集兜底）。
//
// 删除对象两类：
//  1. rule_traffic_limit_<forwardID>：转发专属条目，名只由转发 ID
//     派生（与 forwardRuleConnLimiterNameByID 同口径，不依赖当前
//     记录的限速值——更新清零后删除仍须命中旧名）；agent 删不存
//     在者为 noop，无条件发送安全。
//  2. 总速规则条目（名＝规则 ID 字符串）：可被多条转发共享（直引
//     SpeedID 或经 user_tunnel 回退），仅当引用集正本
//     （SpeedLimitAffectedForwardIDs）内除本转发外再无存续引用时
//     才删；枚举失败按「仍有引用」处理，宁留残、不误删在用条目
//     （残留由删规则路径与配置上报对账兜底清理）。
func (h *Handler) deleteForwardTrafficLimitersOnNode(forward *forwardRecord, nodeID int64) {
	if forward == nil || nodeID <= 0 {
		return
	}
	names := []string{fmt.Sprintf("rule_traffic_limit_%d", forward.ID)}
	for _, ruleID := range h.forwardTotalLimiterRuleIDs(forward) {
		if h.speedLimitHasOtherReferrer(ruleID, forward.ID) {
			continue
		}
		names = append(names, strconv.FormatInt(ruleID, 10))
	}
	for _, name := range names {
		if _, err := h.sendNodeCommand(nodeID, "DeleteLimiters", map[string]interface{}{"limiter": name}, false, true); err != nil {
			log.Printf("forward delete: traffic limiter cleanup failed node_id=%d forward_id=%d limiter=%s err=%v (continuing)", nodeID, forward.ID, name, err)
		}
	}
}

// deleteStaleForwardTrafficLimitersOnNode 是 A1-02 同族的更新路径清理
// （FIX-RESIDUAL-2）：转发更新清零/改绑 SpeedID 时，更新路径此前从不
// 发 DeleteLimiters，节点上失势的流量 limiter 条目永久残留（删除编排
// A1-02 与配置上报对账之外无第三个清理者；CLimiter 有
// deleteStaleForwardConnLimiterOnNode 对位、流量 limiter 此前无）。
// 调用方保证在服务推送成功后才调（先推服务后删 limiter，与 R20-X-01
// ① 同序）；失败只记日志、不挡更新回执。
//
// 两类条目与 A1-02 同口径：
//  1. rule_traffic_limit_<forwardID>（转发专属，IP 限速落点）：旧记录
//     有、新记录已无时恒删——名只属本转发、无共享可能；新记录仍有
//     时同步刚以新值原地 Add/Update，不得删。
//  2. 总速规则条目（名＝规则 ID）：以「新旧生效总速规则不同」为闸
//     （forwardEffectiveTotalLimiterRuleID 折算，清零/改绑/回退变化
//     才触发），扫旧记录候选集（forwardTotalLimiterRuleIDs：直引＋
//     user_tunnel 回退，与 A1-02 枚举同口径）：仍是新记录生效规则的
//     跳过；引用集正本内除本转发外还有存续引用的跳过
//     （speedLimitHasOtherReferrer，枚举失败按仍有引用保留）。
//     任一侧生效规则解析出错则整类跳过——无法判定即不删。
func (h *Handler) deleteStaleForwardTrafficLimitersOnNode(oldForward, newForward *forwardRecord, nodeID int64) {
	if oldForward == nil || newForward == nil || nodeID <= 0 {
		return
	}
	send := func(name string) {
		if _, err := h.sendNodeCommand(nodeID, "DeleteLimiters", map[string]interface{}{"limiter": name}, false, true); err != nil {
			log.Printf("forward update: stale traffic limiter cleanup failed node_id=%d forward_id=%d limiter=%s err=%v (continuing)", nodeID, newForward.ID, name, err)
		}
	}
	if h.forwardHasIPTrafficLimiter(oldForward) && !h.forwardHasIPTrafficLimiter(newForward) {
		send(fmt.Sprintf("rule_traffic_limit_%d", newForward.ID))
	}
	oldEffective, oldErr := h.forwardEffectiveTotalLimiterRuleID(oldForward)
	newEffective, newErr := h.forwardEffectiveTotalLimiterRuleID(newForward)
	if oldErr != nil || newErr != nil {
		log.Printf("forward update: stale traffic limiter sweep skipped node_id=%d forward_id=%d old_err=%v new_err=%v (keeping limiters)", nodeID, newForward.ID, oldErr, newErr)
		return
	}
	if oldEffective == newEffective {
		return
	}
	for _, ruleID := range h.forwardTotalLimiterRuleIDs(oldForward) {
		if ruleID == newEffective {
			continue
		}
		if h.speedLimitHasOtherReferrer(ruleID, newForward.ID) {
			continue
		}
		send(strconv.FormatInt(ruleID, 10))
	}
}

// deleteStaleUserTunnelLimiter 是 LB-01（A1-02 同族）的 user_tunnel
// 更新面清理：UT 的 speed_id 改绑/清零时，syncUserTunnelForwards 只
// 按新绑定建新条目，旧回退规则在节点上落的总速条目（名＝旧规则
// ID）无人下发删除；对账 cleanOrphanedLimiters 又以 SpeedLimitExists
// 判存活——旧规则仍存在且启用时条目被判「在用」永久保留（条目实际
// 无任何服务引用、不生效，与 A1-02 残留同级）。本 helper 只挂在 UT
// 更新的成功路径（单条 upsert／批量 assign／userTunnelUpdate 三面，
// 同步已按新绑定下发完毕之后），prevSpeedID 取 upsert outcome 在更
// 新前捕获的旧值。口径与 FIX-RESIDUAL-2 完全一致：
//   - prevSpeedID 无效/非正（新建 UT、无旧回退）零删除；与当前 UT
//     解析出的生效规则相同（限速未变更）零删除；当前解析出错整类
//     跳过——无法判定即不删；
//   - 共享守卫用引用集正本 SpeedLimitAffectedForwardIDs（更新后口
//     径重新枚举）：仍有任一存续引用（其他转发直引、其他 UT 回
//     退、本 UT 转发对旧规则的直引）即整条保留；枚举失败同样保
//     留。守卫通过即证明全网再无任何转发引用旧规则，条目必为孤
//     儿，删除为对账兜底补不上的那一格；
//   - 删除面＝本 UT 名下转发（与 syncUserTunnelForwards 同集）的
//     入口节点并集——条目按节点落盘、与单条转发无关，一节点一
//     发。失败只记日志、不挡更新回执（与 deleteStale* 同纪律）。
//     离线节点本轮达不到：其残留待下一次该 UT 成功更新（节点在线
//     时）或旧规则被删除/禁用后由对账收敛，如实登记为本轮边界。
//   - X-R4-NEW-01：skipNodeIDs 是本轮同步的离线跳过集——跳过节点
//     的转发仍跑旧配置（旧 limiter 仍在生效），本轮绝不能对它发
//     DeleteLimiters，否则直接断速；跳过节点的残留留待重试收敛
//     后下一次更新清理。
func (h *Handler) deleteStaleUserTunnelLimiter(userID, tunnelID int64, prevSpeedID sql.NullInt64, skipNodeIDs ...int64) {
	if h == nil || !prevSpeedID.Valid || prevSpeedID.Int64 <= 0 {
		return
	}
	skipNodes := make(map[int64]struct{}, len(skipNodeIDs))
	for _, nodeID := range skipNodeIDs {
		skipNodes[nodeID] = struct{}{}
	}
	prevRuleID := prevSpeedID.Int64
	_, curLimiterID, _, err := h.resolveUserTunnelAndLimiter(userID, tunnelID)
	if err != nil {
		log.Printf("user tunnel update: stale limiter sweep skipped user_id=%d tunnel_id=%d err=%v (keeping limiters)", userID, tunnelID, err)
		return
	}
	if curLimiterID != nil && *curLimiterID == prevRuleID {
		return
	}
	referrers, err := h.repo.SpeedLimitAffectedForwardIDs(prevRuleID)
	if err != nil {
		log.Printf("user tunnel update: enumerate stale limiter referrers failed speed_limit_id=%d err=%v (keeping limiter)", prevRuleID, err)
		return
	}
	if len(referrers) > 0 {
		return
	}
	forwards, err := h.listForwardsByTunnel(tunnelID)
	if err != nil {
		log.Printf("user tunnel update: enumerate forwards for stale limiter sweep failed tunnel_id=%d err=%v (keeping limiters)", tunnelID, err)
		return
	}
	name := strconv.FormatInt(prevRuleID, 10)
	seenNodes := make(map[int64]struct{})
	for i := range forwards {
		f := &forwards[i]
		if f.UserID != userID {
			continue
		}
		ports, err := h.listForwardPorts(f.ID)
		if err != nil {
			log.Printf("user tunnel update: enumerate forward ports for stale limiter sweep failed forward_id=%d err=%v (continuing)", f.ID, err)
			continue
		}
		for _, fp := range ports {
			if fp.NodeID <= 0 {
				continue
			}
			// X-R4-NEW-01：跳过节点仍跑旧配置，旧 limiter 仍在
			// 生效——本轮不删，留待重试收敛后下一次更新清理。
			if _, skipped := skipNodes[fp.NodeID]; skipped {
				continue
			}
			if _, ok := seenNodes[fp.NodeID]; ok {
				continue
			}
			seenNodes[fp.NodeID] = struct{}{}
			if _, err := h.sendNodeCommand(fp.NodeID, "DeleteLimiters", map[string]interface{}{"limiter": name}, false, true); err != nil {
				log.Printf("user tunnel update: stale limiter cleanup failed node_id=%d user_id=%d tunnel_id=%d limiter=%s err=%v (continuing)", fp.NodeID, userID, tunnelID, name, err)
			}
		}
	}
}

// forwardEffectiveTotalLimiterRuleID 按同步侧口径折算转发实际生效的
// 总速 limiter 规则 ID：直引 SpeedID 且规则速度可读、>0 时优先，否则
// user_tunnel 回退（ResolveUserTunnelAndLimiter 的 JOIN 已保证回退
// 规则启用且速度 >0）；无生效总速返回 0。GetSpeedLimitSpeed 读取失败
// 按同步侧同口径视为无直引限速（非枚举失败）；user_tunnel 解析出错
// 返回 err，调用方须按「无法判定」保留条目（fail-safe 方向为不删）。
func (h *Handler) forwardEffectiveTotalLimiterRuleID(forward *forwardRecord) (int64, error) {
	if forward == nil {
		return 0, nil
	}
	if forward.SpeedID.Valid && forward.SpeedID.Int64 > 0 {
		if speedVal, err := h.repo.GetSpeedLimitSpeed(forward.SpeedID.Int64); err == nil && speedVal > 0 {
			return forward.SpeedID.Int64, nil
		}
	}
	_, utLimiterID, utSpeed, err := h.resolveUserTunnelAndLimiter(forward.UserID, forward.TunnelID)
	if err != nil {
		return 0, err
	}
	if utLimiterID != nil && utSpeed != nil && *utLimiterID > 0 {
		return *utLimiterID, nil
	}
	return 0, nil
}

// forwardHasIPTrafficLimiter 判断转发是否落 rule_traffic_limit_<id>
// 专属条目：与同步侧 ipSpeed 解析同口径（IPSpeedID 指向的规则速度
// 可读、>0 才算落；读取失败按同步侧同口径视为未落）。
func (h *Handler) forwardHasIPTrafficLimiter(forward *forwardRecord) bool {
	if forward == nil || !forward.IPSpeedID.Valid || forward.IPSpeedID.Int64 <= 0 {
		return false
	}
	speedVal, err := h.repo.GetSpeedLimitSpeed(forward.IPSpeedID.Int64)
	return err == nil && speedVal > 0
}

// forwardTotalLimiterRuleIDs 枚举转发总速 limiter 的候选规则 ID：
// 直引 forward.SpeedID 与 user_tunnel 回退规则，与同步侧
// syncForwardServicesWithWarnings 的解析口径一致（直引优先、回退
// 次之）。两候选都返回、由引用集守卫逐个裁决：转发实际未落某候选
// 条目时删除为 noop，无害。
func (h *Handler) forwardTotalLimiterRuleIDs(forward *forwardRecord) []int64 {
	if forward == nil {
		return nil
	}
	var ids []int64
	if forward.SpeedID.Valid && forward.SpeedID.Int64 > 0 {
		ids = append(ids, forward.SpeedID.Int64)
	}
	if _, utLimiterID, _, err := h.resolveUserTunnelAndLimiter(forward.UserID, forward.TunnelID); err == nil && utLimiterID != nil && *utLimiterID > 0 {
		dup := false
		for _, id := range ids {
			if id == *utLimiterID {
				dup = true
				break
			}
		}
		if !dup {
			ids = append(ids, *utLimiterID)
		}
	}
	return ids
}

// speedLimitHasOtherReferrer 判断除 excludeForwardID 外是否再无存续
// 转发引用该限速规则；枚举失败返回 true（保留条目，fail-closed
// 方向为不删）。
func (h *Handler) speedLimitHasOtherReferrer(ruleID, excludeForwardID int64) bool {
	ids, err := h.repo.SpeedLimitAffectedForwardIDs(ruleID)
	if err != nil {
		log.Printf("forward delete: enumerate speed limit referrers failed speed_limit_id=%d err=%v (keeping limiter)", ruleID, err)
		return true
	}
	for _, id := range ids {
		if id != excludeForwardID {
			return true
		}
	}
	return false
}

func joinLimiterNames(configs []forwardLimiterConfig) string {
	names := make([]string, 0, len(configs))
	for _, cfg := range configs {
		if cfg.Name != "" {
			names = append(names, cfg.Name)
		}
	}
	return strings.Join(names, ",")
}

func speedToLimitLine(key string, speed int) string {
	// F-019（A4-002）：换算必须与 agent 侧解析口径一致——agent 用
	// alecthomas/units.ParseBase2Bytes（1MB = 1024*1024 B）还原速率。
	// 旧实现 speed/8 后用 %.1f 量化到 0.1MiB（≈0.84Mbps）步进，
	// 1 Mbps 实际只剩约 0.84 Mbps（偏低约 16%）。现按目标 B/s
	// （Mbps×10^6/8）折算 MiB/s 并保留 3 位小数，还原误差 <0.2%。
	rate := float64(speed) * 1000000 / 8 / (1024 * 1024)
	return fmt.Sprintf("%s %.3fMB %.3fMB", key, rate, rate)
}

func buildTrafficLimiterPayload(name string, totalSpeed *int, ipSpeed *int) map[string]interface{} {
	limits := make([]string, 0, 3)
	if totalSpeed != nil && *totalSpeed > 0 {
		limits = append(limits, speedToLimitLine("$", *totalSpeed))
	}
	if ipSpeed != nil && *ipSpeed > 0 {
		limits = append(limits, speedToLimitLine("0.0.0.0/0", *ipSpeed), speedToLimitLine("::/0", *ipSpeed))
	}
	return map[string]interface{}{"name": name, "limits": limits}
}

func buildLimiterAddPayload(limiterID int64, speed int) (string, map[string]interface{}) {
	name := strconv.FormatInt(limiterID, 10)

	return name, map[string]interface{}{
		"name":   name,
		"limits": []string{speedToLimitLine("$", speed)},
	}
}

func buildLimiterUpdatePayload(name string, data map[string]interface{}) map[string]interface{} {
	return map[string]interface{}{
		"limiter": name,
		"data":    data,
	}
}

func (h *Handler) upsertLimiterOnNode(nodeID int64, limiterID int64, speed int) error {
	name, addPayload := buildLimiterAddPayload(limiterID, speed)
	if _, err := h.sendNodeCommand(nodeID, "AddLimiters", addPayload, false, false); err != nil {
		if !isAlreadyExistsMessage(err.Error()) {
			return err
		}
		payload := map[string]interface{}{
			"name":   name,
			"limits": addPayload["limits"],
		}
		if _, updateErr := h.sendNodeCommand(nodeID, "UpdateLimiters", buildLimiterUpdatePayload(name, payload), false, false); updateErr != nil {
			return updateErr
		}
	}

	return nil
}

func (h *Handler) ensureTrafficLimiterOnNode(nodeID int64, name string, totalSpeed *int, ipSpeed *int) error {
	payload := buildTrafficLimiterPayload(name, totalSpeed, ipSpeed)
	limits, _ := payload["limits"].([]string)
	if name == "" || len(limits) == 0 {
		return nil
	}
	if _, err := h.sendNodeCommand(nodeID, "AddLimiters", payload, false, false); err != nil {
		if !isAlreadyExistsMessage(err.Error()) {
			return fmt.Errorf("限速规则下发失败: %w", err)
		}
		if _, updateErr := h.sendNodeCommand(nodeID, "UpdateLimiters", buildLimiterUpdatePayload(name, payload), false, false); updateErr != nil {
			return fmt.Errorf("限速规则更新失败: %w", updateErr)
		}
	}
	return nil
}
