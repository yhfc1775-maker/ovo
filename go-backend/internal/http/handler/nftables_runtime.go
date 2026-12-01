package handler

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"log"
	"net"
	"net/http"
	"sort"
	"strings"
	"time"

	"go-backend/internal/http/response"
	runtimenft "go-backend/internal/runtime/nftables"
	"go-backend/internal/store/model"
	"go-backend/internal/store/repo"

	"gorm.io/gorm"
)

type nftablesRuntimeManager interface {
	Test(ctx context.Context, cfg runtimenft.SSHConfig) error
	Reconcile(ctx context.Context, cfg runtimenft.SSHConfig, plan runtimenft.NodePlan) (runtimenft.ApplyResult, error)
	// Clear drops the node's nft state. migratePlain carries the
	// B-01 ownership proof (see buildNftablesNodePlanWithOverrides):
	// only with proof may the one-shot plain-table migration run.
	Clear(ctx context.Context, cfg runtimenft.SSHConfig, migratePlain bool) error
	CollectCounters(ctx context.Context, cfg runtimenft.SSHConfig) ([]runtimenft.CounterSample, error)
	// SetBlocked 切换暂停过滤表中的端口封禁状态。cleanupLegacy
	// 只在解除（blocked=false）时有意义：为 true 时一并清理
	// 升级前 plain 表里同端口的残留元素（R18-R2-C3-03：只
	// 有 sync 的恢复收敛可带 true——被恢复的是本面板自己的
	// 转发端口；清扫解除无主端口必须带 false，plain 表元素
	// 归属无法证明，绝不能碰）。
	SetBlocked(ctx context.Context, cfg runtimenft.SSHConfig, port int, blocked bool, cleanupLegacy bool) error
	ListBlockedPorts(ctx context.Context, cfg runtimenft.SSHConfig) ([]int, error)
}

func isNftablesForwardMode(mode string) bool {
	return strings.EqualFold(strings.TrimSpace(mode), runtimenft.ModeNftables)
}

// errNftablesNodeNotFound 是 nodeUsesNftables(Tx) 对「节点不存在」的
// 转译哨兵（B04-004）：repo 层把未找到归一为 sql.ErrNoRows，旧实现经
// 各 handler 以 Err(-2, err.Error()) 原样回出，泄漏 SQL 原文
// （"sql: no rows in result set"）。前置查询统一在此转译，上层按
// errors.Is 命中后回人话「节点不存在」；其余传播路径 err.Error()
// 亦为该人话文案。
var errNftablesNodeNotFound = errors.New("节点不存在")

func (h *Handler) nodeUsesNftables(nodeID int64) (bool, error) {
	return h.nodeUsesNftablesTx(nil, nodeID)
}

func (h *Handler) nodeUsesNftablesTx(tx *gorm.DB, nodeID int64) (bool, error) {
	if h == nil || h.repo == nil {
		return false, errors.New("handler not initialized")
	}
	var (
		mode string
		err  error
	)
	if tx != nil {
		mode, err = h.repo.GetNodeForwardModeTx(tx, nodeID)
	} else {
		mode, err = h.repo.GetNodeForwardMode(nodeID)
	}
	if err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return false, errNftablesNodeNotFound
		}
		// R2-F4-01：仓储直通，标记后由调用方守卫泛化。
		return false, markRepoError(err)
	}
	return isNftablesForwardMode(mode), nil
}

func (h *Handler) tunnelUsesNftables(tunnelID int64) (bool, []int64, error) {
	entryNodeIDs, err := h.tunnelEntryNodeIDs(tunnelID)
	if err != nil {
		return false, nil, err
	}
	for _, nodeID := range entryNodeIDs {
		ok, modeErr := h.nodeUsesNftables(nodeID)
		if modeErr != nil {
			return false, nil, modeErr
		}
		if ok {
			return true, entryNodeIDs, nil
		}
	}
	return false, entryNodeIDs, nil
}

// effectiveNftBindIP resolves the BindIP the intake family check
// must judge (R18-C3-03): an explicitly submitted inIp wins,
// otherwise the forward's stored per-port inIp — editing only the
// target must not slip past the intake while a v6 inIp stays stored.
func effectiveNftBindIP(req map[string]interface{}, oldPorts []forwardPortRecord) string {
	if raw, ok := req["inIp"]; ok {
		return strings.TrimSpace(asString(raw))
	}
	for _, fp := range oldPorts {
		if s := strings.TrimSpace(fp.InIP); s != "" {
			return s
		}
	}
	return ""
}

func (h *Handler) validateNftablesForwardRequest(tunnel *tunnelRecord, remoteAddr string, entryNodeIDs []int64, bindIP string) error {
	if tunnel == nil {
		return errors.New("隧道不存在")
	}
	// C-1：type/入口数两支委托给共用门
	// repo.ValidateNftTunnelEntryGate（创建/更新/导入三面同款，
	// hasNftEntry=true——本函数只在已确认含 nft 入口时调用）。
	if err := repo.ValidateNftTunnelEntryGate(tunnel.Type, entryNodeIDs, true); err != nil {
		return err
	}
	target, err := runtimenft.ParseSingleTarget(remoteAddr)
	if err != nil {
		return err
	}
	ip := net.ParseIP(strings.Trim(strings.TrimSpace(target.Host), "[]"))
	if ip == nil {
		return errors.New("nftables 节点仅支持 IP 目标地址")
	}
	// R18-C3-04：主机名形式的监听IP（inIp）整单拒收——渲染层会
	// 静默丢弃它，转发退化为全地址监听（fail-open）。无 BindIP
	// 在手的调用点传 ""，由渲染层 ValidatePlan 兜底（恢复/导入
	// 面同样过该门）。
	if err := runtimenft.ValidateBindIP(bindIP); err != nil {
		return err
	}
	// R18-C3-03：监听IP 与目标地址族混用（v6 inIp + v4 目标或
	// 反之）渲染出的规则集会被 nft 以 conflicting protocols 整批
	// 拒绝，一条这样的转发会把整节点 sync 永久冻住。intake 在此
	// 拒收；无 BindIP 在手的调用点传 ""，由渲染层 ValidatePlan
	// 兜底（恢复/导入面同样过该门）。
	if err := runtimenft.ValidateBindIPTargetFamily(bindIP, target.Host); err != nil {
		return err
	}
	// L2（AUDIT-HIST 域外观察，总协调裁定）：DNAT 到回环目标的包在
	// 入口节点上命中规则后仍会被内核丢弃（route_localnet=0 时发往
	// 127.0.0.0/8、::1 的 DNAT 包不走本地回环），转发建了也不通。
	// 建转发时直接拒收回环目标并点名；不静默改节点内核的
	// route_localnet（内核级副作用，不在面板转发职责内）。本函数
	// 是创建/编辑 intake 与同步漏斗的共用口径，拒绝覆盖三面。
	if ip.IsLoopback() {
		return fmt.Errorf("nftables 转发目标不能是回环地址 %s：DNAT 到回环地址的流量会被入口节点内核丢弃（route_localnet 未开启），请改用节点的局域网或公网地址", target.Host)
	}
	return nil
}

// validateNftForwardBindIP 校验一条端口行的真实 BindIP（P2-1）：
// 主机名 InIP（R18-C3-04）与 BindIP/目标族混用（R18-C3-03）与
// 渲染层 ValidatePlan 同口径。空 BindIP 是通配形态、放行。由计
// 划构建器逐端口调用——intake 只见了 ""，此处是遗留行与
// gost→nft 翻转行进入渲染前的唯一逐条关口。
func validateNftForwardBindIP(bindIP, targetHost string) error {
	if err := runtimenft.ValidateBindIP(bindIP); err != nil {
		return err
	}
	return runtimenft.ValidateBindIPTargetFamily(bindIP, targetHost)
}

// mixedNftForwardStateError 是 [0]-only 的 nft 分发点的 fail-closed
// 守卫（R35-F-01）：nft 分支只对「单入口、非 realm、直连隧道」的转发合
// 法——此时全部入口节点就是 entryNodeIDs[0]，取首元即全量。多入口含
// nft 节点、或 realm 隧道入口为 nft 节点时，[0] 分支会静默漏掉其余引
// 擎的服务（gost/realm 继续监听而 DB 称成功），此时拒绝操作而不是报
// 成功。validateNftablesForwardRequest 只在转发创建/编辑 intake 与
// sync 漏斗设防，本函数是其余分发点的同一口径后防线（单入口门不再是
// 唯一防线）；遗留混合态的修复路径是先编辑隧道去掉 nft/多余入口，
// 而不是在此处静默放行。
// mixedNftForwardStateRejection 是 mixedNftForwardStateError 的
// 定型拒绝（R3-GEN-04）：四支文案均为面向用户的行动指引（错在哪、
// 下一步先编辑隧道），不含仓储原文。定型后删除面披露漏斗
// （respondForwardDeleteDisclosureErrorWithNote）得以 errors.As
// 识别并原样回执，与其余回执面（forward 系守卫点原文回）口径
// 一致；此前为无型 plain error、流经漏斗时被全量泛化。
type mixedNftForwardStateRejection struct {
	msg string
}

func (e *mixedNftForwardStateRejection) Error() string { return e.msg }

func mixedNftForwardStateError(tunnel *tunnelRecord, entryNodeIDs []int64) error {
	if tunnel == nil {
		return &mixedNftForwardStateRejection{msg: "隧道不存在"}
	}
	if len(entryNodeIDs) != 1 {
		return &mixedNftForwardStateRejection{msg: "nftables 节点仅支持单入口隧道：该转发所在隧道存在多个入口且其中有 nftables 节点，请先编辑隧道去掉多余入口"}
	}
	if tunnel.Type != 1 {
		return &mixedNftForwardStateRejection{msg: "nftables 节点仅支持直连隧道"}
	}
	if tunnelIsRealm(tunnel) {
		return &mixedNftForwardStateRejection{msg: fmt.Sprintf("隧道 %d 使用 realm 引擎，入口节点不能为 nftables 模式", tunnel.ID)}
	}
	return nil
}

// rejectMixedNftForwardState 是 mixedNftForwardStateError 的调用点版：
// 非 nft 隧道直接放行（走 gost/realm 分支）；nft 隧道先取隧道记录再
// 按同一口径校验。调用方在 nftMode 分支内、触碰数据面前调用。
func (h *Handler) rejectMixedNftForwardState(tunnelID int64, nftMode bool, entryNodeIDs []int64) error {
	if !nftMode {
		return nil
	}
	tunnel, err := h.getTunnelRecord(tunnelID)
	if err != nil {
		return err
	}
	return mixedNftForwardStateError(tunnel, entryNodeIDs)
}

// isMixedNftForwardRejection 识别定型混合态拒绝（C-3）：只有这类
// 拒绝才走待清理台账路径；仓储错等其余错误不得建行。
func isMixedNftForwardRejection(err error) bool {
	var mixed *mixedNftForwardStateRejection
	return errors.As(err, &mixed)
}

// firstNftEntryNodeID 返回入口集中首个 nftables 模式节点（C-3/C-4）：
// 待清理台账按节点聚合 reconcile，混合隧道的 [0] 未必是 nft 节点，
// 必须按模式定位，不能默认取首元。
func (h *Handler) firstNftEntryNodeID(entryNodeIDs []int64) (int64, error) {
	for _, nodeID := range entryNodeIDs {
		ok, err := h.nodeUsesNftables(nodeID)
		if err != nil {
			return 0, err
		}
		if ok {
			return nodeID, nil
		}
	}
	return 0, errors.New("nftables 转发缺少 nft 入口节点")
}

// markMixedNftForwardPendingDelete 把一条混合态转发记入待清理台账
// （C-3）：拒绝发生在建行之前即无重试、无可见项。本函数在删除意图
// 的混合拒绝分支调用——行 status 置 pending-delete，后台 60s 重试环
// reconcile 该节点（规则下线）后删行；只建行、不立即删库，调用方
// 回“已入待清理队列”回执。暂停/恢复/重部署意图不得调用（意图不是删除）。
func (h *Handler) markMixedNftForwardPendingDelete(forwardID int64, entryNodeIDs []int64) error {
	nodeID, err := h.firstNftEntryNodeID(entryNodeIDs)
	if err != nil {
		return err
	}
	return h.repo.MarkForwardPendingDelete(forwardID, nodeID, time.Now())
}

// mixedNftForwardQueuedMessage 是删除意图混合拒绝建行后的回执文案
// （C-3/C-6）：只说已入队，不谎称“节点不可达”。
const mixedNftForwardQueuedMessage = "转发所在隧道为混合态，已加入待清理队列，后台将自动重试"

// entryNodeTunnelWithForwards 找节点作为入口节点、且名下已有转发的第一
// 条隧道（按隧道 ID 升序），供 nodeUpdate 翻转发模式前置拒绝时点名。
// 无此类隧道时返回 tunnelID 0。
// entryTunnelRef 是 entryNodeTunnelWithForwards 的返回值：入口隧道的 ID
// 与名称。字段是纯数据（不含错误文本），调用方可以将其拼进回执文案。
type entryTunnelRef struct {
	ID   int64
	Name string
}

func (h *Handler) entryNodeTunnelWithForwards(nodeID int64) (entryTunnelRef, error) {
	if h == nil || h.repo == nil || nodeID <= 0 {
		return entryTunnelRef{}, errors.New("handler not initialized")
	}
	tunnelIDs, err := h.repo.TunnelIDsByEntryNode(nodeID)
	if err != nil {
		return entryTunnelRef{}, err
	}
	for _, tunnelID := range tunnelIDs {
		forwards, err := h.repo.ListForwardsByTunnel(tunnelID)
		if err != nil {
			return entryTunnelRef{}, err
		}
		if len(forwards) == 0 {
			continue
		}
		name, _ := h.repo.GetTunnelName(tunnelID)
		return entryTunnelRef{ID: tunnelID, Name: name}, nil
	}
	return entryTunnelRef{}, nil
}

func sshConfigFromModel(cfg *model.NodeSSHConfig) (runtimenft.SSHConfig, error) {
	if cfg == nil {
		return runtimenft.SSHConfig{}, errors.New("节点缺少 SSH 配置")
	}
	if strings.TrimSpace(cfg.Host) == "" || strings.TrimSpace(cfg.Username) == "" {
		return runtimenft.SSHConfig{}, errors.New("节点 SSH 配置不完整")
	}
	return runtimenft.SSHConfig{
		Host:       strings.TrimSpace(cfg.Host),
		Port:       cfg.Port,
		Username:   strings.TrimSpace(cfg.Username),
		AuthType:   strings.TrimSpace(cfg.AuthType),
		Password:   cfg.Password.String,
		PrivateKey: cfg.PrivateKey.String,
		Passphrase: cfg.Passphrase.String,
		SudoMode:   strings.TrimSpace(cfg.SudoMode),
		// C3-02：已钉入指纹随配置进入 runner，未钉入为空（runner
		// fail-closed），钉入动作只发生在 nodeNftablesTest。
		HostKeyFingerprint: strings.TrimSpace(cfg.HostKeyFingerprint),
	}, nil
}

// nftSSHConfigError 是 collectNftablesSSHConfigsTx 的定型校验失
// 败（R3-GEN-03）：SSH 配置缺失/不完整，文案由配置态唯一确定、
// 不含仓储原文。调用方以 errors.As 分流后以 msg 字段原样回执；
// 仓储错在 helper 内已标记、由调用方守卫泛化。「handler not
// initialized」是内部故障、刻意不定型（回执泛化）。
type nftSSHConfigError struct{ msg string }

func (e *nftSSHConfigError) Error() string { return e.msg }

// nftablesNodeSSHConfig 是入口节点的 nftables 模式判定 + SSH 配置
// 快照（纯 DB 数据，不含任何网络校验结果）。
type nftablesNodeSSHConfig struct {
	nodeID int64
	cfg    runtimenft.SSHConfig
}

// collectNftablesSSHConfigsTx 只做 DB 侧校验：入口节点是否为
// nftables 模式、SSH 配置是否存在且完整。A3-01：SSH 能力校验
// （manager.Test，单节点最长 15s 的网络调用）禁止在此执行——
// 调用方可能正持有 DB 事务与端口分配锁，SQLite 单连接下会连带
// 阻塞全站读写。Test 由 testNftablesNodeCapabilities 在事务/锁外
// 单独执行，口径与 port_alloc_lock「锁内禁止网络调用」一致。
func (h *Handler) collectNftablesSSHConfigsTx(tx *gorm.DB, entryNodeIDs []int64) ([]nftablesNodeSSHConfig, error) {
	if h == nil || h.repo == nil {
		return nil, errors.New("handler not initialized")
	}
	pairs := make([]nftablesNodeSSHConfig, 0, len(entryNodeIDs))
	for _, nodeID := range entryNodeIDs {
		isNft, err := h.nodeUsesNftablesTx(tx, nodeID)
		if err != nil {
			return nil, markRepoError(err)
		}
		if !isNft {
			continue
		}
		var cfg *model.NodeSSHConfig
		if tx != nil {
			cfg, err = h.repo.GetNodeSSHConfigTx(tx, nodeID)
		} else {
			cfg, err = h.repo.GetNodeSSHConfig(nodeID)
		}
		if err != nil {
			if errors.Is(err, sql.ErrNoRows) {
				return nil, &nftSSHConfigError{msg: "nftables 节点缺少 SSH 配置"}
			}
			return nil, markRepoError(err)
		}
		sshCfg, err := sshConfigFromModel(cfg)
		if err != nil {
			// sshConfigFromModel 的失败为自著配置校验（配置不完整），
			// 在本 helper 边界定型（其余调用面不受影响）。
			return nil, &nftSSHConfigError{msg: err.Error()}
		}
		pairs = append(pairs, nftablesNodeSSHConfig{nodeID: nodeID, cfg: sshCfg})
	}
	return pairs, nil
}

// testNftablesNodeCapabilities 对已收集的 SSH 配置逐个执行节点能力
// 校验（SSH 网络调用）。只能在不持有 DB 事务与端口锁的阶段调用。
func (h *Handler) testNftablesNodeCapabilities(pairs []nftablesNodeSSHConfig) error {
	if len(pairs) == 0 {
		return nil
	}
	if h == nil || h.nftablesManager == nil {
		return errors.New("nftables manager not initialized")
	}
	for _, pair := range pairs {
		if err := h.nftablesManager.Test(context.Background(), pair.nodeID, pair.cfg); err != nil {
			return fmt.Errorf("nftables 节点能力校验失败: %w", err)
		}
	}
	return nil
}

// validateNftablesTunnelState 是完整校验（DB 校验 + SSH 能力校验），
// 只能在事务/锁外调用（测试与无事务入口）。
func (h *Handler) validateNftablesTunnelState(entryNodeIDs []int64) error {
	pairs, err := h.collectNftablesSSHConfigsTx(nil, entryNodeIDs)
	if err != nil {
		return err
	}
	return h.testNftablesNodeCapabilities(pairs)
}

// validateNftablesTunnelStateTx 是事务内可调用的 DB 侧校验（模式 +
// SSH 配置存在性/完整性），不做任何网络调用；SSH 能力校验由调用方
// 在事务外用 collectNftablesSSHConfigsTx 的快照 +
// testNftablesNodeCapabilities 补做（A3-01）。
func (h *Handler) validateNftablesTunnelStateTx(tx *gorm.DB, entryNodeIDs []int64) error {
	_, err := h.collectNftablesSSHConfigsTx(tx, entryNodeIDs)
	return err
}

func (h *Handler) buildNftablesNodePlan(nodeID int64) (runtimenft.NodePlan, *model.NodeSSHConfig, error) {
	return h.buildNftablesNodePlanWithOverrides(nodeID, nil, nil)
}

// buildNftablesNodePlanWithOverrides builds the node plan with explicit
// intent overrides for D6 pause/resume ordering (R5-B3 D1-012):
//   - exclude: forward IDs to drop from the plan even if active (pause intent);
//     the data plane is reconciled BEFORE the DB status flips.
//   - include: specific forwards to add even if not active (resume intent).
func (h *Handler) buildNftablesNodePlanWithOverrides(nodeID int64, exclude map[int64]bool, include []*forwardRecord) (runtimenft.NodePlan, *model.NodeSSHConfig, error) {
	cfg, err := h.repo.GetNodeSSHConfig(nodeID)
	if err != nil {
		// R10X-007（F-001）：与同文件 collectNftablesSSHConfigsTx /
		// loadNftablesSSHConfig / clearNftablesNode 的正本措辞对齐——
		// 缺行时点名「nftables 节点缺少 SSH 配置」，禁把仓储层
		// sql.ErrNoRows 字面量透传到同步回执（forwardCreate 的同步
		// 失败回执即经此路径）。
		if errors.Is(err, sql.ErrNoRows) {
			return runtimenft.NodePlan{}, nil, errors.New("nftables 节点缺少 SSH 配置")
		}
		// R2-F4-01：仓储直通，标记后由调用方守卫泛化。
		return runtimenft.NodePlan{}, nil, markRepoError(err)
	}
	forwards, err := h.repo.ListActiveForwardsByNode(nodeID)
	if err != nil {
		// R2-F4-01：仓储直通，标记后由调用方守卫泛化。
		return runtimenft.NodePlan{}, nil, markRepoError(err)
	}
	if len(exclude) > 0 {
		kept := forwards[:0]
		for _, f := range forwards {
			if !exclude[f.ID] {
				kept = append(kept, f)
			}
		}
		forwards = kept
	}
	if include != nil {
		seen := make(map[int64]bool, len(forwards))
		for _, f := range forwards {
			seen[f.ID] = true
		}
		for _, inc := range include {
			if inc == nil || seen[inc.ID] {
				continue
			}
			seen[inc.ID] = true
			forwards = append(forwards, *inc)
		}
	}
	plan := runtimenft.NodePlan{NodeID: nodeID, InstanceID: panelInstanceID(), InstallID: panelInstallID(), Rules: make([]runtimenft.Rule, 0, len(forwards))}
	for i := range forwards {
		forward := &forwards[i]
		tunnel, err := h.getTunnelRecord(forward.TunnelID)
		if err != nil || tunnel == nil || tunnel.Status != 1 {
			continue
		}
		entryNodeIDs, err := h.tunnelEntryNodeIDs(forward.TunnelID)
		if err != nil {
			return runtimenft.NodePlan{}, nil, err
		}
		if len(entryNodeIDs) != 1 {
			// C-4：多入口转发不毒化整节点计划——跳过并点名（与
			// Type-2 单入口同口径），其余健康转发继续渲染；多入口
			// 转发仍经其余引擎服务，只记名、不入待清理台账。
			plan.Skipped = append(plan.Skipped, runtimenft.SkippedForward{
				ForwardID: forward.ID,
				Reason:    "多入口隧道，nft 侧不渲染",
			})
			continue
		}
		if entryNodeIDs[0] != nodeID {
			// 单入口在他节点：本节点只是中继/出口口行，不渲染。
			continue
		}
		// R18-C3-03：此处 BindIP 按端口行才有（见下方 fp.InIP），
		// 逐转发校验时无值可传，传 ""；真实 BindIP 由下方端口循环
		// 逐条校验（P2-1），ValidatePlan 只退回兜底。
		if err := h.validateNftablesForwardRequest(tunnel, forward.RemoteAddr, entryNodeIDs, ""); err != nil {
			// C-4：一条坏转发不毒化整节点计划——记入 skipped 并继
			// 续渲染其余健康转发；同步成功后由 sync 侧记入待清理台账。
			plan.Skipped = append(plan.Skipped, runtimenft.SkippedForward{
				ForwardID:   forward.ID,
				Reason:      err.Error(),
				NeedsLedger: true,
			})
			continue
		}
		ports, err := h.listForwardPorts(forward.ID)
		if err != nil {
			return runtimenft.NodePlan{}, nil, err
		}
		target, err := runtimenft.ParseSingleTarget(forward.RemoteAddr)
		if err != nil {
			return runtimenft.NodePlan{}, nil, err
		}
		// P2-1：逐端口校验真实 BindIP——intake 只见了 ""，端口行
		// InIP 原样入规则会使一条坏 BindIP 在渲染层整单拒收、毒
		// 化整节点同步（遗留行与 gost→nft 翻转行同此）。先验全部
		// 本节点端口行再渲染：任一端口坏则整条转发记入 Skipped
		// （NeedsLedger，复用 reportSkippedNftForwards 收敛），
		// 不渲染其任一端口；其余健康转发继续渲染。
		var nodePorts []forwardPortRecord
		for _, fp := range ports {
			if fp.NodeID == nodeID {
				nodePorts = append(nodePorts, fp)
			}
		}
		badBindIP := ""
		for _, fp := range nodePorts {
			if err := validateNftForwardBindIP(fp.InIP, target.Host); err != nil {
				badBindIP = fmt.Sprintf("端口 %d 的监听IP无效：%s", fp.Port, err.Error())
				break
			}
		}
		if badBindIP != "" {
			plan.Skipped = append(plan.Skipped, runtimenft.SkippedForward{
				ForwardID:   forward.ID,
				Reason:      badBindIP,
				NeedsLedger: true,
			})
			continue
		}
		for _, fp := range nodePorts {
			plan.Rules = append(plan.Rules, runtimenft.Rule{
				ForwardID:  forward.ID,
				InPort:     fp.Port,
				BindIP:     strings.TrimSpace(fp.InIP),
				TargetHost: target.Host,
				TargetPort: target.Port,
				Protocols:  []string{"tcp", "udp"},
			})
		}
	}
	// B-01 归属证明：只有本面板曾对该节点成功下发过 nft 规则
	// （nft_rule_binding 行存在——写面只在 Reconcile 成功后），
	// 升级迁移才可删 plain 表；无证明时节点上的 plain 表可能是
	// 另一套面板的 live 表，绝不能碰。无需新列：现成的绑定表即
	// 证明（agent 侧同等物是 nft.json 里的持久化签名）。证明读
	// 失败时按 agent 侧同款口径处理：读不到签名即无证明、只记
	// 日志点名、不阻塞本次下发（R3-MR-01：读失败绝不当作空集
	// 静默跳过，但 R3B 亦定：绑定读失败不得让同步本身失败）。
	// 代价是窄窗口残留：若读失败恰发生在升级后首次同步、且本
	// 安装自己的旧 plain 表仍在，它会被孤儿化（隔离表已建、迁
	// 移窗口关闭）；该表需运维手工清理，见 B-01 回头看登记。
	owned, err := h.repo.HasNftRuleBindingsForNode(nodeID)
	if err != nil {
		log.Printf("nftables sync: plain-table migration proof read failed, migration skipped node_id=%d err=%v", nodeID, err)
		owned = false
	}
	plan.MigratePlainTables = owned
	return plan, cfg, nil
}

func (h *Handler) syncNftablesNode(nodeID int64) error {
	return h.syncNftablesNodeWithOverrides(nodeID, nil, nil)
}

// syncNftablesNodeWithOverrides reconciles the node with explicit plan
// overrides (see buildNftablesNodePlanWithOverrides). Used by D6 pause/resume
// to converge the data plane BEFORE the DB status flips.
//
// R5-B3 §3/§4 顺序不变量（所有 reconcile 入口必经此处，新路径必须经此函数）：
//  1. status=1 的转发，其规则应存在，或处于可观测的待 reconcile 状态。
//  2. 不允许“DB 已删、规则仍在”且无 pending 记录（删库前必须数据面成功）。
//  3. 任何触碰节点 nft 状态的操作都必须经 per-node single-flight
//     （R5-B5 D14：下沉到 serializedNftManager 层，Reconcile/Clear/
//     CollectCounters/Test 全覆盖；锁粒度为 node_id，不用全局锁）。
//  4. 数据面失败时 DB 不前进（delete/pause/resume 一致；DB 写失败记日志，
//     靠下一次 reconcile 收敛，方向为“可用”而非“静默计费”）。
//
// R3: 锁内不持有 DB 事务；SSH 超时由 runner 的 15s 单操作超时兜底。
func (h *Handler) syncNftablesNodeWithOverrides(nodeID int64, exclude map[int64]bool, include []*forwardRecord) error {
	return h.syncNftablesNodeWithOverridesCtx(context.Background(), nodeID, exclude, include)
}

// syncNftablesNodeWithOverridesCtx 与 syncNftablesNodeWithOverrides
// 相同，但把 ctx 透传给 drain 采集与 manager.Reconcile：带超时的
// 调用方（reconcileNodeWithTimeout，F-135）取消时，底层 SSH 操作
// 随之退出、per-node 锁释放，而不是继续持锁执行到完成。
func (h *Handler) syncNftablesNodeWithOverridesCtx(ctx context.Context, nodeID int64, exclude map[int64]bool, include []*forwardRecord) error {
	if h == nil || h.repo == nil {
		return errors.New("handler not initialized")
	}
	// R5-B5 D14: per-node 串行化已下沉到 serializedNftManager。
	// F-134（X1-205）注释订正：旧注释称「drain 经 CollectCounters
	// 加锁」与实现不符。真实口径——Reconcile/Clear/Test 经 per-node
	// 锁互斥；CollectCounters 按 D18 设计不取锁，采集靠
	// generation/applying 协议丢弃脏读；drain（D1-004）在本函数内、
	// Reconcile 取锁之前执行，其采集同为不取锁路径，靠累计计数器
	// 语义兜底（重建后负 delta 走 reset 分支只推进基线、不重复计费）。

	plan, cfgModel, err := h.buildNftablesNodePlanWithOverrides(nodeID, exclude, include)
	if err != nil {
		return err
	}
	sshCfg, err := sshConfigFromModel(cfgModel)
	if err != nil {
		return err
	}
	// 暂停过滤先于 NAT reconcile 落地：封禁集先行，已建立连接在 DNAT
	// 规则移除/重建的窗口内同样被 drop，不留继续转发的空档。封禁失败
	// 即整次 sync 失败（与 D6 一致：数据面未达成则调用方不前进 DB），
	// 避免出现「DB 显示暂停、流量实际还在跑」的静默缺口。封禁集独立
	// 于主表，主表重建不影响它，故放在 drain 之前执行无碍计费口径。
	blockedPorts, err := h.nftBlockedPorts(nodeID, exclude, include)
	if err != nil {
		return err
	}
	for _, port := range sortedBlockedPorts(blockedPorts) {
		if err := h.nftablesManager.SetBlocked(ctx, nodeID, sshCfg, port, true, false); err != nil {
			return err
		}
	}
	// R5-B3 D1-004/D8: reconcile（delete table + nft -f）会清零全部计数器。
	// 先 best-effort drain：CollectCounters → delta 落库，再重建。
	// drain 失败不阻塞 apply（记 gap），重建后重新基线。
	// 取舍（写死）：可用性优先于计费精确性，但每次 gap 必须可观测。
	h.drainNftCountersBeforeReconcileCtx(ctx, nodeID, cfgModel, time.Now())
	result, err := h.nftablesManager.Reconcile(ctx, nodeID, sshCfg, plan)
	now := time.Now().UnixMilli()
	if err != nil {
		// D9(b): 记录 apply 失败，节点恢复后由采集循环触发自动 reconcile。
		h.markNftApplyFailed(nodeID, true)
		// R3-MR-01：绑定读失败不得装空集静默跳过标错——标错不全会
		// 让失败绑定的待删账被误清；失败点名记日志，下轮 sync 再结清。
		bindings, bindErr := h.repo.ListNftRuleBindingsByNode(nodeID)
		if bindErr != nil {
			log.Printf("nftables sync: list rule bindings for error marking failed node_id=%d err=%v", nodeID, bindErr)
		}
		for _, binding := range bindings {
			_ = h.repo.MarkNftRuleBindingError(binding.ForwardID, nodeID, err.Error(), now)
		}
		return err
	}
	h.markNftApplyFailed(nodeID, false)
	// 恢复收敛：plan 内端口若残留封禁（节点离线期间在面板恢复、封禁
	// 后未及解除、或端口曾被已删转发封禁后复用）一律解除，保证恢复
	// 后规则清零、不残留。应封禁的端口不在 plan 内，不受影响。
	// R18-R2-C3-03：此处带 cleanupLegacy=true——被恢复的是本面板
	// 自己的转发端口，升级前 plain 表里的同端口残留必须一并清
	// 掉，否则恢复后流量仍被残留规则 drop。残留窗口：若另一套
	// 尚未升级的面板同号端口正暂停，其 plain 表元素会被一并摘
	// 掉，直到对方下次 sync 按 DB 期望集重封（有界、自愈；集合
	// 元素本身不带归属，无法再分清）。
	for _, rule := range plan.Rules {
		if blockedPorts[rule.InPort] {
			continue
		}
		if err := h.nftablesManager.SetBlocked(ctx, nodeID, sshCfg, rule.InPort, false, true); err != nil {
			return err
		}
	}
	activeForwardIDs := make(map[int64]struct{}, len(plan.Rules))
	for _, rule := range plan.Rules {
		activeForwardIDs[rule.ForwardID] = struct{}{}
		hash := result.Hashes[rule.ForwardID]
		_ = h.repo.UpsertNftRuleBinding(modelToRuleBindingInput(nodeID, rule, hash), now)
	}
	// R3-MR-01：陈旧绑定清理的读失败必须显式跳过本轮清理并记
	// 日志——空集绝不参与删除差集判定（旧形态恰为不删、但静默
	// 不可审计）；孤儿绑定由下一轮 sync 再清。
	bindings, bindErr := h.repo.ListNftRuleBindingsByNode(nodeID)
	if bindErr != nil {
		log.Printf("nftables sync: list rule bindings for stale sweep failed, sweep skipped node_id=%d err=%v", nodeID, bindErr)
	}
	for _, binding := range bindings {
		if _, ok := activeForwardIDs[binding.ForwardID]; ok {
			continue
		}
		_ = h.repo.DeleteNftRuleBindingsByForward(binding.ForwardID)
	}
	// R2-E2-02（FIX-BASELINE）：新绑定/新 hash 的计数基线在落成
	// 时刻钉定，不再等首个 30s 周期样本（窗口内流量会被首样本
	// 基线吞掉）。失败不阻塞 sync，见 settleNftCountersAfterSync。
	h.settleNftCountersAfterSync(ctx, nodeID, cfgModel)
	// C-4：被跳过的转发点名。校验失败的混合行规则已被本次成功的
	// reconcile 撤下，须入待清理台账使行与数据面收敛（否则行保持
	// active 却无规则、继续计费）；多入口行只记名。
	h.reportSkippedNftForwards(nodeID, plan.Skipped)
	return nil
}

// reportSkippedNftForwards 点名一次成功 sync 里被跳过的转发（C-4）：
// NeedsLedger 的混合行记入待清理台账（重试环删行收敛），其余只记日志。
func (h *Handler) reportSkippedNftForwards(nodeID int64, skipped []runtimenft.SkippedForward) {
	if len(skipped) == 0 {
		return
	}
	now := time.Now()
	for _, s := range skipped {
		if !s.NeedsLedger {
			log.Printf("nftables sync: forward skipped node_id=%d forward_id=%d reason=%q", nodeID, s.ForwardID, s.Reason)
			continue
		}
		if err := h.repo.MarkForwardPendingDelete(s.ForwardID, nodeID, now); err != nil {
			log.Printf("nftables sync: queue skipped mixed forward failed node_id=%d forward_id=%d reason=%q err=%v", nodeID, s.ForwardID, s.Reason, err)
			continue
		}
		log.Printf("nftables sync: mixed forward skipped and queued for pending-delete node_id=%d forward_id=%d reason=%q", nodeID, s.ForwardID, s.Reason)
	}
}

// nftBlockedPorts 计算本次 sync 后该节点应处于封禁状态的入口端口集：
//   - DB 中已暂停且在该节点有端口的转发（稳态来源：节点重启后封禁表
//     丢失、或某次解除未落地，都靠任意一次 sync 重新封禁自愈）；
//   - exclude 意图中的转发（D6 数据面优先：暂停先 reconcile 后写库，
//     此刻 DB 仍为 active，靠意图补入，否则暂停瞬间封不上）。
//
// include 意图中的转发正在恢复，纵然 DB 仍记为 paused 也不封禁。
// 端口按 forward_port 的节点归属过滤，隧道已改配置的转发不会把
// 别的节点的端口封到本节点上。
func (h *Handler) nftBlockedPorts(nodeID int64, exclude map[int64]bool, include []*forwardRecord) (map[int]bool, error) {
	resumed := make(map[int64]bool, len(include))
	for _, f := range include {
		if f != nil {
			resumed[f.ID] = true
		}
	}
	blocked := make(map[int]bool)
	addForwardPorts := func(forwardID int64) error {
		ports, err := h.listForwardPorts(forwardID)
		if err != nil {
			return err
		}
		for _, fp := range ports {
			if fp.NodeID == nodeID && fp.Port >= 1 && fp.Port <= 65535 {
				blocked[fp.Port] = true
			}
		}
		return nil
	}
	paused, err := h.repo.ListPausedForwardsByNode(nodeID)
	if err != nil {
		// R2-F4-01：仓储直通，标记后由调用方守卫泛化。
		return nil, markRepoError(err)
	}
	for i := range paused {
		if resumed[paused[i].ID] {
			continue
		}
		if err := addForwardPorts(paused[i].ID); err != nil {
			return nil, err
		}
	}
	for id := range exclude {
		if resumed[id] {
			continue
		}
		if err := addForwardPorts(id); err != nil {
			return nil, err
		}
	}
	return blocked, nil
}

func sortedBlockedPorts(blocked map[int]bool) []int {
	ports := make([]int, 0, len(blocked))
	for port := range blocked {
		ports = append(ports, port)
	}
	sort.Ints(ports)
	return ports
}

func modelToRuleBindingInput(nodeID int64, rule runtimenft.Rule, hash string) repo.NftRuleBindingInput {
	return repo.NftRuleBindingInput{
		ForwardID:  rule.ForwardID,
		NodeID:     nodeID,
		InPort:     rule.InPort,
		Protocols:  strings.Join(rule.Protocols, ","),
		TargetAddr: fmt.Sprintf("%s:%d", rule.TargetHost, rule.TargetPort),
		BindIP:     rule.BindIP,
		RuleHash:   hash,
		Status:     runtimenft.StatusApplied,
	}
}

func (h *Handler) nftablesNodeIDFromRequest(r *http.Request, w http.ResponseWriter) (int64, bool) {
	nodeID := asInt64FromBodyKey(r, w, "nodeId")
	if nodeID <= 0 {
		return 0, false
	}
	return nodeID, true
}

func (h *Handler) loadNftablesSSHConfig(nodeID int64) (runtimenft.SSHConfig, error) {
	cfg, err := h.repo.GetNodeSSHConfig(nodeID)
	if err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return runtimenft.SSHConfig{}, errors.New("nftables 节点缺少 SSH 配置")
		}
		return runtimenft.SSHConfig{}, err
	}
	return sshConfigFromModel(cfg)
}

// nodeDeleteNftClearTimeout 是删节点漏斗 nft 清表的 SSH Clear
// 单次上界（F-03）：旧实现 context.Background()，drain + Clear
// 均可被远端 SSH 无限拖住；漏斗级总预算已兜底全段，此处再给
// Clear 自身一个上界，防其他 Clear 调用方同样被拖住。
var nodeDeleteNftClearTimeout = 30 * time.Second

func (h *Handler) clearNftablesNode(nodeID int64) error {
	if h == nil || h.repo == nil {
		return errors.New("handler not initialized")
	}
	cfgModel, err := h.repo.GetNodeSSHConfig(nodeID)
	if err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return errors.New("nftables 节点缺少 SSH 配置")
		}
		return err
	}
	sshCfg, err := sshConfigFromModel(cfgModel)
	if err != nil {
		return err
	}
	if h.nftablesManager == nil {
		return errors.New("nftables manager not initialized")
	}
	// F-020：与 sync/reconcile 路径一致，清表前先 best-effort drain
	// 把最近一个采集周期内的增量落库并推进基线；drain 失败已在其
	// 内部记 M-005 gap 告警，不阻塞 Clear（可用性优先口径与 sync
	// 路径相同）。旧实现直接 Clear，最近一周期流量随清表静默丢失。
	h.drainNftCountersBeforeReconcile(nodeID, cfgModel, time.Now())
	// B-01：Clear 与 Reconcile 共用 buildApplyCommand 的迁移门控，
	// 同样须持归属证明才可删 plain 表。先读证明再清表；读失败
	// 只记日志点名、按无证明清表（与 sync 路径同款 agent 平行
	// 口径：读不到签名即无证明，不阻塞本次操作）。
	owned, err := h.repo.HasNftRuleBindingsForNode(nodeID)
	if err != nil {
		log.Printf("nftables clear: plain-table migration proof read failed, migration skipped node_id=%d err=%v", nodeID, err)
		owned = false
	}
	clearCtx, clearCancel := context.WithTimeout(context.Background(), nodeDeleteNftClearTimeout)
	defer clearCancel()
	if err := h.nftablesManager.Clear(clearCtx, nodeID, sshCfg, owned); err != nil {
		return err
	}
	bindings, listErr := h.repo.ListNftRuleBindingsByNode(nodeID)
	if listErr != nil {
		return listErr
	}
	for _, binding := range bindings {
		if err := h.repo.DeleteNftRuleBindingsByForward(binding.ForwardID); err != nil {
			return err
		}
	}
	return nil
}

func (h *Handler) reconcileNftablesNodeByRequest(nodeID int64) error {
	usesNft, err := h.nodeUsesNftables(nodeID)
	if err != nil {
		return err
	}
	if !usesNft {
		return errors.New("节点未启用 nftables 转发模式")
	}
	return h.syncNftablesNode(nodeID)
}

func (h *Handler) nodeNftablesTest(w http.ResponseWriter, r *http.Request) {
	// 本入口除 nodeId 外还读 resetHostKey（C3-02 显式重钉），故自行
	// 一次性解析请求体；错误回执口径与 nftablesNodeIDFromRequest 一致。
	if r.Method != http.MethodPost {
		response.WriteJSON(w, response.ErrDefault("请求失败"))
		return
	}
	var req map[string]interface{}
	if err := decodeJSON(r.Body, &req); err != nil {
		response.WriteJSON(w, response.ErrDefault("请求参数错误"))
		return
	}
	nodeID := asInt64(req["nodeId"], 0)
	if nodeID <= 0 {
		response.WriteJSON(w, response.ErrDefault("参数错误"))
		return
	}
	resetHostKey := asBool(req["resetHostKey"], false)
	usesNft, err := h.nodeUsesNftables(nodeID)
	if err != nil {
		if errors.Is(err, errNftablesNodeNotFound) {
			response.WriteJSON(w, response.ErrDefault("节点不存在"))
			return
		}
		respondInternalError(w, "nodeNftablesTest", err)
		return
	}
	if !usesNft {
		response.WriteJSON(w, response.ErrDefault("节点未启用 nftables 转发模式"))
		return
	}
	cfgModel, err := h.repo.GetNodeSSHConfig(nodeID)
	if err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			response.WriteJSON(w, response.ErrDefault("nftables 节点缺少 SSH 配置"))
			return
		}
		respondInternalError(w, "nodeNftablesTest", err)
		return
	}
	sshCfg, err := sshConfigFromModel(cfgModel)
	if err != nil {
		response.WriteJSON(w, response.ErrDefault(err.Error()))
		return
	}
	if h.nftablesManager == nil {
		response.WriteJSON(w, response.Err(-2, "nftables manager not initialized"))
		return
	}
	ctx := context.Background()
	// C3-02 主机密钥钉入（TOFU）：未钉入、或运维显式 resetHostKey 时，
	// 先探对端呈现的指纹（探针只握手不认证，不发凭据），内存钉入后
	// 跑完整能力校验——runner 按探到的指纹校验，探针与校验之间密钥
	// 被替换必然 fail-closed；全过才落库。已钉入且未要求重置时绝不
	// 重探，杜绝静默重钉（冒名者无法借测连通洗白自己的密钥）。
	pinned := strings.TrimSpace(cfgModel.HostKeyFingerprint)
	pinning := pinned == "" || resetHostKey
	probed := ""
	if pinning {
		probed, err = h.nftablesManager.ProbeHostKey(ctx, nodeID, sshCfg)
		if err != nil {
			response.WriteJSON(w, response.ErrDefault(err.Error()))
			return
		}
		sshCfg.HostKeyFingerprint = probed
	}
	if err := h.nftablesManager.Test(ctx, nodeID, sshCfg); err != nil {
		response.WriteJSON(w, response.ErrDefault(err.Error()))
		return
	}
	if pinning {
		if err := h.repo.UpdateNodeSSHHostKeyFingerprint(nodeID, probed, time.Now().UnixMilli()); err != nil {
			respondInternalError(w, "nodeNftablesTest", err)
			return
		}
		response.WriteJSON(w, response.OK(map[string]interface{}{
			"hostKeyFingerprint": probed,
			"hostKeyPinned":      true,
			"hostKeyRepinned":    resetHostKey && pinned != "",
			"warning":            "已钉入该节点当前呈现的 SSH 主机密钥指纹（首次信任）：请与在节点本机执行 ssh-keygen -lf /etc/ssh/ssh_host_ed25519_key.pub 的输出核对一致；此后指纹不符的连接将被拒绝，节点重装/换密钥后需勾选重置主机密钥重新测连通",
		}))
		return
	}
	response.WriteJSON(w, response.OKEmpty())
}

func (h *Handler) nodeNftablesReconcile(w http.ResponseWriter, r *http.Request) {
	nodeID, ok := h.nftablesNodeIDFromRequest(r, w)
	if !ok {
		return
	}
	if err := h.reconcileNftablesNodeByRequest(nodeID); err != nil {
		// R2-F4-01：reconcile 的仓储错已标记，先守卫泛化；定型
		// 业务错（未启用 nftables 模式）与 SSH/数据面错保留原文案。
		if respondInternalIfRepoError(w, "nodeNftablesReconcile: reconcile failed", err) {
			return
		}
		response.WriteJSON(w, response.ErrDefault(err.Error()))
		return
	}
	response.WriteJSON(w, response.OKEmpty())
}

// nftPendingDeleteList 是补充 E 的管理员可观测入口：列出所有待清理转发
// （含节点、重试次数、下次重试时间、最后失败原因）。
func (h *Handler) nftPendingDeleteList(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		response.WriteJSON(w, response.ErrDefault("请求失败"))
		return
	}
	_, roleID, err := userRoleFromRequest(r)
	if err != nil {
		response.WriteJSON(w, response.Err(401, "无效的token或token已过期"))
		return
	}
	if roleID != 0 {
		response.WriteJSON(w, response.Err(403, "无权限"))
		return
	}
	rows, err := h.repo.ListAllNftPendingDeletes()
	if err != nil {
		respondInternalError(w, "nftPendingDeleteList", err)
		return
	}
	items := make([]map[string]interface{}, 0, len(rows))
	for _, row := range rows {
		forwardName := ""
		if fr, frErr := h.repo.GetForwardRecord(row.ForwardID); frErr == nil && fr != nil {
			forwardName = fr.Name
		}
		nodeName := ""
		if n, nErr := h.getNodeRecord(row.NodeID); nErr == nil && n != nil {
			nodeName = n.Name
		}
		items = append(items, map[string]interface{}{
			"forwardId":   row.ForwardID,
			"forwardName": forwardName,
			"nodeId":      row.NodeID,
			"nodeName":    nodeName,
			"retryCount":  row.RetryCount,
			"nextRetryAt": row.NextRetryAt,
			"lastError":   row.LastError,
			"createdAt":   row.CreatedAt,
		})
	}
	response.WriteJSON(w, response.OK(items))
}

func (h *Handler) nodeNftablesClear(w http.ResponseWriter, r *http.Request) {
	nodeID, ok := h.nftablesNodeIDFromRequest(r, w)
	if !ok {
		return
	}
	usesNft, err := h.nodeUsesNftables(nodeID)
	if err != nil {
		if errors.Is(err, errNftablesNodeNotFound) {
			response.WriteJSON(w, response.ErrDefault("节点不存在"))
			return
		}
		respondInternalError(w, "nodeNftablesClear", err)
		return
	}
	if !usesNft {
		response.WriteJSON(w, response.ErrDefault("节点未启用 nftables 转发模式"))
		return
	}
	if err := h.clearNftablesNode(nodeID); err != nil {
		respondInternalError(w, "nodeNftablesClear", err)
		return
	}
	response.WriteJSON(w, response.OKEmpty())
}
