package handler

import (
	"errors"
	"fmt"
	"log"
	"os"
	"path/filepath"
	"strings"
	"time"

	"go-backend/internal/config"
	"go-backend/internal/store/model"
	"go-backend/internal/ws"
)

// R18-F1-01 (D-3): panel side of the panel-issued tunnel TLS scheme.
//
// Flow:
//  1. CA: one per-install CA, loaded (or created once) from the panel
//     data dir by config.LoadOrCreateTunnelTLSCA (cached on the
//     Handler, never silently regenerated).
//  2. Issue: the panel signs a per-node certificate (SAN
//     node-<id>.ovo.internal) from the CA.
//  3. Distribute: the certificate material rides the existing AES
//     control channel as a TunnelTLSIssue command; the agent verifies
//     it and persists it at 0600, then acks with fingerprints. Only
//     a fingerprint-matching ack marks the node Ready in
//     node_tunnel_tls.
//  4. Ensure (migration gate input): before a tunnel deploy renders
//     verified TLS, ensureNodeTunnelTLSReady confirms the agent still
//     holds the issued material (TunnelTLSStatus) and re-issues when
//     it does not. A node that was never issued certificates and
//     cannot be reached stays not-ready and its segments keep the
//     legacy (unverified) form — the running chain is never touched.
//     The one exception is fail-closed: a node that WAS issued
//     certificates before but still has none after the re-issue
//     attempt refuses the whole deploy (tunnelTLSReadyForState
//     returns an error before anything is pushed), so a verified
//     chain is never silently downgraded to unverified rendering.
//     Old agents answer "unknown command" and therefore stay
//     not-ready (legacy) until upgraded — unless they were issued
//     certificates before, in which case the deploy fails closed
//     and the operator sees why.
//
// The agent-relative render paths (tls/ca.pem etc.) must match the
// agent's tunnelTLSPathsForRender (go-gost/x/socket/tunnel_tls.go);
// the two modules do not share code, so the contract is pinned by
// the render tests in audit_r18_f1_01_d3_test.go and recorded in
// audit-out/FIX-R18-F1-01-D3.md.

// tunnelTLSAgentPaths returns the agent-relative paths the panel
// renders into gost tunnel configs.
func tunnelTLSAgentPaths() (ca, cert, key string) {
	return filepath.Join("tls", "ca.pem"),
		filepath.Join("tls", "node-cert.pem"),
		filepath.Join("tls", "node-key.pem")
}

// tunnelTLSDataDir returns the panel data directory holding the tunnel
// CA files: <DBPath 同级> for SQLite, DB_PATH's directory (or
// /app/data) for PostgreSQL — the same two branches as
// repo.defaultInitialAdminDataDir.
func (h *Handler) tunnelTLSDataDir() string {
	if h != nil && h.repo != nil {
		if p := strings.TrimSpace(h.repo.DBPath()); p != "" {
			return filepath.Dir(p)
		}
	}
	if p := strings.TrimSpace(os.Getenv("DB_PATH")); p != "" {
		return filepath.Dir(p)
	}
	return "/app/data"
}

// tunnelTLSAuthority returns the cached per-install tunnel CA,
// loading (or creating it once) on first use. A load failure is not
// cached: the next call retries, so a transient disk error does not
// wedge distribution forever.
func (h *Handler) tunnelTLSAuthority() (*config.TunnelTLSCA, error) {
	if h == nil {
		return nil, fmt.Errorf("handler 未初始化")
	}
	h.tunnelTLSMu.Lock()
	defer h.tunnelTLSMu.Unlock()
	if h.tunnelTLSCA != nil && h.tunnelTLSCA.Cert != nil &&
		time.Until(h.tunnelTLSCA.Cert.NotAfter) > config.TunnelTLSCARenewBefore {
		return h.tunnelTLSCA, nil
	}
	ca, err := config.LoadOrCreateTunnelTLSCA(h.tunnelTLSDataDir())
	if err != nil {
		return nil, err
	}
	h.tunnelTLSCA = ca
	return ca, nil
}

// issueNodeTunnelTLSCert signs a per-node certificate from the panel
// CA. It is pure (no network, no DB write): the caller decides when
// to distribute it. It returns the PEM material plus the CA and node
// certificate fingerprints and the node server name.
func (h *Handler) issueNodeTunnelTLSCert(nodeID int64) (caPEM, certPEM, keyPEM []byte, caSHA, certSHA, serverName string, err error) {
	ca, err := h.tunnelTLSAuthority()
	if err != nil {
		return nil, nil, nil, "", "", "", err
	}
	certPEM, keyPEM, certSHA, err = ca.IssueNodeCertificate(nodeID)
	if err != nil {
		return nil, nil, nil, "", "", "", err
	}
	return ca.CertPEM, certPEM, keyPEM, ca.CASha256(), certSHA, config.TunnelTLSNodeServerName(nodeID), nil
}

// sendTunnelTLSCommand sends one tunnel-TLS command to a node. Tests
// inject tunnelTLSCommandSender; production uses sendNodeCommand
// (default 6s timeout, AES channel).
func (h *Handler) sendTunnelTLSCommand(nodeID int64, cmdType string, data interface{}) (ws.CommandResult, error) {
	if h.tunnelTLSCommandSender != nil {
		return h.tunnelTLSCommandSender(nodeID, cmdType, data, defaultNodeCommandTimeout)
	}
	return h.sendNodeCommand(nodeID, cmdType, data, false, false)
}

// distributeNodeTunnelTLS issues a node certificate and pushes it to
// the node. It marks the node Ready only after the agent acks with
// fingerprints matching exactly what the panel sent. Any failure
// (CA unavailable, node offline, old agent, agent-side verification
// failure, fingerprint mismatch) returns an error and leaves the
// node not-ready — the caller renders legacy and the running chain
// is unaffected.
func (h *Handler) distributeNodeTunnelTLS(nodeID int64) error {
	if h == nil || h.repo == nil {
		return fmt.Errorf("handler 未初始化")
	}
	if nodeID <= 0 {
		return fmt.Errorf("节点 ID 非法")
	}
	caPEM, certPEM, keyPEM, caSHA, certSHA, serverName, err := h.issueNodeTunnelTLSCert(nodeID)
	if err != nil {
		return fmt.Errorf("签发节点 %d 的隧道证书失败: %w", nodeID, err)
	}
	result, err := h.sendTunnelTLSCommand(nodeID, ws.TunnelTLSIssueCommand, map[string]interface{}{
		"nodeId":            nodeID,
		"serverName":        serverName,
		"caCertPem":         string(caPEM),
		"nodeCertPem":       string(certPEM),
		"nodePrivateKeyPem": string(keyPEM),
	})
	if err != nil {
		return fmt.Errorf("下发节点 %d 的隧道证书失败: %w", nodeID, err)
	}
	if !result.Success {
		// X-R7-NEW-01：生产上不可达——sendNodeCommand 对任何
		// !Success 回执都返回错误（带 requestId 的 agent 拒绝定
		// 型为 *ws.CommandRejectedError），只有注入的
		// tunnelTLSCommandSender 才能返回 (Success:false, nil)；
		// 测试缝模拟老 agent 须返回 CommandRejectedError，不得
		// 用此分支的纯文本冒充 agent 拒绝。
		return fmt.Errorf("节点 %d 拒绝隧道证书下发: %s", nodeID, result.Message)
	}
	ackCA, _ := result.Data["caSha256"].(string)
	ackCert, _ := result.Data["certSha256"].(string)
	if ackCA != caSHA || ackCert != certSHA {
		return fmt.Errorf("节点 %d 的隧道证书回执指纹不匹配（下发 %s/%s，回执 %s/%s），拒绝标记就绪", nodeID, caSHA, certSHA, ackCA, ackCert)
	}
	if err := h.repo.MarkNodeTunnelTLSReady(nodeID, caSHA, certSHA, serverName, time.Now().Unix()); err != nil {
		return fmt.Errorf("记录节点 %d 的隧道证书就绪态失败: %w", nodeID, markRepoError(err))
	}
	return nil
}

// checkNodeTunnelTLSStatus asks the agent whether the on-disk tunnel
// material is present and still verifies, and whether its
// fingerprints match the panel's record. It returns false on any
// failure (offline node, old agent, missing/expired/mismatched
// material) — the caller treats that as "re-distribute".
func (h *Handler) checkNodeTunnelTLSStatus(nodeID int64) (ready bool, caSHA, certSHA string) {
	if h == nil || h.repo == nil || nodeID <= 0 {
		return false, "", ""
	}
	result, err := h.sendTunnelTLSCommand(nodeID, ws.TunnelTLSStatusCommand, map[string]interface{}{
		"nodeId": nodeID,
	})
	if err != nil || !result.Success {
		return false, "", ""
	}
	ok, _ := result.Data["ready"].(bool)
	if !ok {
		return false, "", ""
	}
	caSHA, _ = result.Data["caSha256"].(string)
	certSHA, _ = result.Data["certSha256"].(string)
	return true, caSHA, certSHA
}

// ensureNodeTunnelTLSReady makes a best effort to get a node to the
// TLS-ready state before a tunnel deploy renders verified TLS. It
// never fails a deploy: every failure path logs and returns false,
// and the render falls back to the legacy form for the affected
// segments. A node already marked Ready is re-confirmed against the
// agent (status + fingerprints + CA generation) before it is
// trusted; a mismatch triggers a re-issue.
func (h *Handler) ensureNodeTunnelTLSReady(nodeID int64) bool {
	ready, _ := h.ensureNodeTunnelTLSReadyDetailed(nodeID)
	return ready
}

// classifyTunnelTLSIssueCause maps a certificate distribution
// failure to the short user-facing cause the create/update receipt
// shows (R18-R2-F1-03). Only the two causes the panel can tell
// apart from the error are named — an offline node (WS 哨兵
// errors.Is(err, ws.ErrNodeOffline)，X-R5-NEW-06：不再扫 "不在线"
// 子串——证书错误文案若含 "不在线" 会被误标为节点离线）和 an old
// agent (it answers the TunnelTLSIssue command with "未知命令", the
// same match the uninstall path uses). Anything else returns "" and
// the receipt falls back to the generic "证书下发失败".
// "未知命令" 只在 agent 明确拒绝的原文内比对（X-R7-NEW-01）：生产
// 路径上任何 !Success 回执都经 SendCommandContext 定型为
// *ws.CommandRejectedError，distributeNodeTunnelTLS 再以 %w 包装，
// agentRejectedMessage 用 errors.As 解出拒绝原文；任意错误文本
// 即使含该子串也不误判。agent 侧无类型化回执码，拒绝原文子串是
// 链上唯一信号（与 X-R6-NEW-02 六处同口径），属已知局限。
func classifyTunnelTLSIssueCause(err error) string {
	if err == nil {
		return ""
	}
	if errors.Is(err, ws.ErrNodeOffline) {
		return "节点离线"
	}
	if rejectedMsg, ok := agentRejectedMessage(err); ok && strings.Contains(rejectedMsg, "未知命令") {
		return "agent 版本过旧"
	}
	return ""
}

// nodeTunnelTLSMatchesCurrentCA reports whether the CA fingerprint
// the agent holds belongs to the panel's current CA generation
// (R18-R3-F1-01, option 1: bind the generation check into the
// ensure fast path). The panel CA is recreated when
// tunnel_tls_ca.* are lost while node_tunnel_tls rows survive, so
// a row/agent pair that agree with each other can still be a stale
// generation — trusting it would mix two CA generations in one TLS
// tunnel and break cross-generation legs. A CA load failure
// returns false (do not trust the fast path; the re-issue attempt
// surfaces the error). Wiping the table when a CA is created
// (option 2) was not chosen: it destroys derived state, needs the
// CA loader to report creation, and cannot catch rows reintroduced
// after the CA was created — the ensure check self-heals on the
// next deploy in all of those cases.
func (h *Handler) nodeTunnelTLSMatchesCurrentCA(agentCASHA string) bool {
	if strings.TrimSpace(agentCASHA) == "" {
		return false
	}
	ca, err := h.tunnelTLSAuthority()
	if err != nil || ca == nil {
		return false
	}
	return agentCASHA == ca.CASha256()
}

// ensureNodeTunnelTLSReadyDetailed is ensureNodeTunnelTLSReady
// plus the failure cause for the receipt: when the node ends up
// not ready, cause names why the distribution failed ("节点离线",
// "agent 版本过旧", or "" when the cause cannot be told apart).
// The cause is only meaningful for a node that was never issued
// certificates — a previously-issued node that still fails fails
// the deploy closed instead (see tunnelTLSReadyForState).
func (h *Handler) ensureNodeTunnelTLSReadyDetailed(nodeID int64) (ready bool, cause string) {
	if h == nil || h.repo == nil || nodeID <= 0 {
		return false, ""
	}
	if st, err := h.repo.GetNodeTunnelTLS(nodeID); err == nil && st != nil && st.Ready == 1 {
		if ok, caSHA, certSHA := h.checkNodeTunnelTLSStatus(nodeID); ok && caSHA == st.CASha256 && certSHA == st.CertSha256 && h.nodeTunnelTLSMatchesCurrentCA(caSHA) {
			return true, ""
		}
		log.Printf("tunnel-tls: 节点 %d 已标记就绪但 agent 回查不符（缺失/过期/指纹不匹配/CA 代际已变），重新下发", nodeID)
	}
	if err := h.distributeNodeTunnelTLS(nodeID); err != nil {
		log.Printf("tunnel-tls: 节点 %d 证书下发失败，保持旧渲染（链路不受影响）: %v", nodeID, err)
		return false, classifyTunnelTLSIssueCause(err)
	}
	return true, ""
}

// tunnelRuntimeNodeIDs returns the node IDs of a runtime node list
// (duplicates collapsed, order preserved).
func tunnelRuntimeNodeIDs(nodes []tunnelRuntimeNode) []int64 {
	seen := make(map[int64]bool, len(nodes))
	ids := make([]int64, 0, len(nodes))
	for _, n := range nodes {
		if n.NodeID > 0 && !seen[n.NodeID] {
			seen[n.NodeID] = true
			ids = append(ids, n.NodeID)
		}
	}
	return ids
}

// nodeTunnelTLSWasIssued reports whether the panel ever distributed
// tunnel certificates to this node: a node_tunnel_tls row exists.
// The row is created only by a fingerprint-matching issue ack and is
// never deleted (ClearNodeTunnelTLSReady only flips Ready to 0), so
// its presence means "distributed before". A DB read error is
// reported to the caller instead of returning false (R18-R3-F1-02):
// both callers treat "unknown" as issued — the best-exit downgrade
// guard skips no check and the deploy fail-closed gate refuses —
// so a transient read error can never silently clear the gate and
// let a legacy dialer be pushed against a verified listener. A
// never-issued node reads (nil, nil) and returns false, nil.
func (h *Handler) nodeTunnelTLSWasIssued(nodeID int64) (bool, error) {
	if h == nil || h.repo == nil || nodeID <= 0 {
		return false, nil
	}
	var st *model.NodeTunnelTLS
	var err error
	if h.nodeTunnelTLSRowReader != nil {
		st, err = h.nodeTunnelTLSRowReader(nodeID)
	} else {
		st, err = h.repo.GetNodeTunnelTLS(nodeID)
	}
	if err != nil {
		log.Printf("tunnel-tls: 读取节点 %d 的证书下发记录失败，按曾下发处理（fail-closed）: %v", nodeID, err)
		return false, markRepoError(err)
	}
	return st != nil, nil
}

// tunnelTLSReadyForState runs the certificate distribution ensure
// for every node of a tunnel deploy and returns the ready set the
// render gate reads, plus a fail-closed error. It sends no commands
// at all when the tunnel uses no TLS-family segment (non-TLS tunnels
// never need certificates). A failed ensure for a node that was
// NEVER issued certificates only keeps that node's segments legacy
// — it never fails the deploy. A failed ensure for a node that WAS
// issued certificates before (row exists) but still has none after
// the re-issue attempt returns an error: the deploy is refused
// before anything is pushed, so the running chain keeps its
// last-good (verified) config instead of being silently downgraded
// to unverified rendering — and a legacy dialer pushed while the
// node's on-disk listener is still verified would be rejected for
// lack of a client certificate, breaking the leg.
func (h *Handler) tunnelTLSReadyForState(state *tunnelCreateState) (map[int64]bool, error) {
	if h == nil || state == nil || state.Type != 2 {
		return map[int64]bool{}, nil
	}
	var ids []int64
	seen := make(map[int64]bool)
	add := func(nodes []tunnelRuntimeNode) {
		for _, id := range tunnelRuntimeNodeIDs(nodes) {
			if !seen[id] {
				seen[id] = true
				ids = append(ids, id)
			}
		}
	}
	add(state.InNodes)
	for _, hop := range state.ChainHops {
		add(hop)
	}
	add(state.OutNodes)
	usesTLS := isVerifiedTLSTunnelProtocol(state.TunnelProtocol)
	if !usesTLS {
		groups := [][]tunnelRuntimeNode{state.InNodes, state.OutNodes}
		groups = append(groups, state.ChainHops...)
		for _, group := range groups {
			for _, n := range group {
				if isVerifiedTLSTunnelProtocol(effectiveSegmentProtocol(n.Protocol, state.TunnelProtocol)) {
					usesTLS = true
					break
				}
			}
			if usesTLS {
				break
			}
		}
	}
	if !usesTLS {
		return map[int64]bool{}, nil
	}
	// R18-R2-F1-03: a node that was never issued certificates and
	// still is not ready after the ensure attempt keeps the legacy
	// rendering — record it on the state so the create/update
	// receipt can warn the operator (name, cause, impact,
	// remediation) instead of silently building an unverified
	// chain. The list is reset here so a reused state cannot carry
	// a stale warning from an earlier apply.
	state.TLSLegacyNodes = nil
	for _, id := range ids {
		ready, cause := h.ensureNodeTunnelTLSReadyDetailed(id)
		if ready {
			continue
		}
		// R18-R3-F1-02: a read error is treated as issued — the
		// deploy is refused rather than letting an offline
		// previously-issued node fall through to legacy + warning.
		issued, err := h.nodeTunnelTLSWasIssued(id)
		if err != nil {
			return map[int64]bool{}, fmt.Errorf("节点 %d 的隧道证书下发记录读取失败，无法确认是否曾下发，按曾下发处理拒绝以未验证方式建链（R18-F1-01 fail-closed）: %w", id, err)
		}
		if issued {
			return map[int64]bool{}, fmt.Errorf("节点 %d 的隧道证书曾已下发、现仍缺失且重新下发失败，拒绝以未验证方式建链（R18-F1-01 fail-closed）：请检查节点在线状态与 agent 版本后重试", id)
		}
		state.TLSLegacyNodes = append(state.TLSLegacyNodes, tunnelTLSLegacyNode{NodeID: id, Cause: cause})
	}
	ready, err := h.tunnelTLSReadyMapErr(ids)
	if err != nil {
		return map[int64]bool{}, fmt.Errorf("读取隧道证书就绪态失败，拒绝以未验证方式建链: %w", err)
	}
	return ready, nil
}

// tunnelTLSLegacyNode is one node whose tunnel certificates could
// not be distributed during an apply (never issued before, still
// not ready after the ensure attempt). Its TLS segments render
// legacy (unverified). Cause is the short classified reason from
// ensureNodeTunnelTLSReadyDetailed ("" when unclassified).
type tunnelTLSLegacyNode struct {
	NodeID int64
	Cause  string
}

// tunnelTLSLegacyWarnings renders one receipt warning per node in
// state.TLSLegacyNodes (R18-R2-F1-03): the tunnel is built, but
// the segments touching that node render legacy (unverified TLS —
// no mutual certificate authentication). Each line names the node,
// the cause when known, the impact, and the remediation (bring the
// node online or upgrade the agent, then redeploy to flip the
// segments to verified). Non-TLS tunnels and fully-ready tunnels
// record no legacy nodes, so no warning is produced.
func (h *Handler) tunnelTLSLegacyWarnings(state *tunnelCreateState) []string {
	if state == nil || len(state.TLSLegacyNodes) == 0 {
		return nil
	}
	warnings := make([]string, 0, len(state.TLSLegacyNodes))
	for _, n := range state.TLSLegacyNodes {
		cause := n.Cause
		if strings.TrimSpace(cause) == "" {
			cause = "证书下发失败"
		}
		warnings = append(warnings, fmt.Sprintf("节点 %s %s：与该节点相关的 TLS 段以未验证方式建成（无双向证书认证），节点恢复在线或升级 agent 后重新部署即可转为验证", nodeDisplayName(state.Nodes[n.NodeID]), cause))
	}
	return warnings
}

// tunnelTLSReadyMapErr reads the ready set for a batch of nodes in
// one query. Unlike tunnelTLSReadyMap it reports a DB error to the
// caller instead of failing open to an empty set: a caller that is
// about to push a re-rendered chain (best-exit reorder) must be
// able to tell "no node is ready" apart from "the read failed" —
// the latter must refuse the push, or a DB blip would downgrade a
// verified leg to a legacy dialer against a verified listener.
func (h *Handler) tunnelTLSReadyMapErr(nodeIDs []int64) (map[int64]bool, error) {
	if h == nil || h.repo == nil || len(nodeIDs) == 0 {
		return map[int64]bool{}, nil
	}
	ready, err := h.repo.ListNodeTunnelTLSReady(nodeIDs)
	return ready, markRepoError(err)
}

// tunnelTLSReadyMap reads the ready set for a batch of nodes in one
// query. On a DB error it returns an empty map (fail-open to legacy
// rendering) and logs — a DB blip must never flip a segment to
// verified, and must never break a deploy.
func (h *Handler) tunnelTLSReadyMap(nodeIDs []int64) map[int64]bool {
	ready, err := h.tunnelTLSReadyMapErr(nodeIDs)
	if err != nil {
		log.Printf("tunnel-tls: 读取节点证书就绪态失败，保持旧渲染: %v", err)
		return map[int64]bool{}
	}
	return ready
}

// bestExitReorderWouldDowngrade reports whether rendering a
// best-exit reorder with the current ready set could downgrade a
// leg that is currently verified. A leg owner→target is currently
// verified only if, at deploy time, the owner, the target, and
// every sibling dialer of that target were all ready — which
// implies every one of them was issued certificates (a Ready=1 row
// exists only after an issue ack). So a leg is at risk exactly
// when all of its gate dependencies were previously issued but any
// of them is not ready now: the re-render would come out legacy
// while the peer listener is still verified, and the legacy dialer
// would be rejected for lack of a client certificate. A leg with a
// never-issued member was legacy at deploy (its listener never
// flipped), so rendering it legacy again is consistent and safe.
func (h *Handler) bestExitReorderWouldDowngrade(ownerNodeID int64, targets []tunnelRuntimeNode, tunnelProtocol string, dialerGroup []int64, tlsReady map[int64]bool) bool {
	if h == nil || len(targets) == 0 {
		return false
	}
	for _, target := range targets {
		if !isVerifiedTLSTunnelProtocol(effectiveSegmentProtocol(target.Protocol, tunnelProtocol)) {
			continue
		}
		deps := make([]int64, 0, len(dialerGroup)+2)
		deps = append(deps, ownerNodeID, target.NodeID)
		deps = append(deps, dialerGroup...)
		allIssued := true
		for _, id := range deps {
			issued, err := h.nodeTunnelTLSWasIssued(id)
			if err != nil {
				// R18-R3-F1-02: a read error must not clear the
				// gate — "unknown" counts as issued, so a
				// not-ready member still trips the downgrade
				// check below instead of skipping it.
				continue
			}
			if !issued {
				allIssued = false
				break
			}
		}
		if !allIssued {
			continue
		}
		for _, id := range deps {
			if !tlsReady[id] {
				return true
			}
		}
	}
	return false
}
