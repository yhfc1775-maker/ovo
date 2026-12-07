package handler

import (
	"context"
	"database/sql"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	runtimenft "go-backend/internal/runtime/nftables"
	"go-backend/internal/store/model"
	"go-backend/internal/store/repo"
	"go-backend/internal/ws"
)

// Round 5 L4/L9 修复簇（FE）的回归测试：诊断真实性与覆盖面
// （L4-04/05/07；L4-06 的目标腿双协议断言已由 R7-028 改写为
// 目标腿 TCP-only）、中转创建 fail-closed（L4-02）、删节点唯一
// 入口/出口点名（L4-03）、订阅计量上限守卫（L4-08）、隧道游离段
// 口沿用与回执（L9 观察 1）、撞口回执按来源措辞（L9 观察 2）。

func openHandlerRepo(t *testing.T) *repo.Repository {
	t.Helper()
	r, err := repo.Open(filepath.Join(t.TempDir(), "r5-fe.sqlite"))
	if err != nil {
		t.Fatalf("open repo: %v", err)
	}
	t.Cleanup(func() { _ = r.Close() })
	return r
}

// ---- L4-02：createRelayForward 节点记录读失败必须 fail-closed ----

// 哨兵式回归（与 port_occupancy_sentinel_test 同传统）：该分叉是
// 内联校验循环、无可注入的读失败缝，锁定源码形态——getNodeRecord
// 出错分支必须 return 0, nil, nodeErr，不得再出现 continue 跳过校验。
// （X-R4-NEW-01：createRelayForward 改为 (int64, []int64, error)，
// 跳过集随 forwardID 回传；fail-closed 语义不变，只多一元 nil。）
func TestR5FEL4RelayForwardNodeReadFailClosedSentinel(t *testing.T) {
	src, err := os.ReadFile("kernel_relay.go")
	if err != nil {
		t.Fatalf("read kernel_relay.go: %v", err)
	}
	body := string(src)
	start := strings.Index(body, "func (h *Handler) createRelayForward")
	if start < 0 {
		t.Fatalf("createRelayForward not found")
	}
	body = body[start:]
	if end := strings.Index(body, "\nfunc "); end > 0 {
		body = body[:end]
	}
	loop := strings.Index(body, "node, nodeErr := h.getNodeRecord(nodeID)")
	if loop < 0 {
		t.Fatalf("validation loop getNodeRecord call not found")
	}
	branch := body[loop:]
	// L4-02 守卫收紧为节点读错分支本身：PortAlloc Fix C 把
	// createRelayForward 改成换口重试循环后，函数尾部合法地出现
	// continue（换口重试）——旧「全尾无 continue」是误杀重试循环的
	// 粗粒度代理。真正要守的是：节点记录读失败的分支必须 fail-closed
	// 返回，不得以 continue/break 跳过该节点的校验。括号配对抽出
	// nodeErr 分支体再判定，并补查 break（旧检查漏了它：break 同样
	// 会跳过剩余节点校验后继续落库）。先剥注释行（注释里出现
	// continue/break 一词不算代码分支；注释含括号时也不干扰配对）。
	var stripped strings.Builder
	for _, line := range strings.Split(branch, "\n") {
		if strings.HasPrefix(strings.TrimSpace(line), "//") {
			continue
		}
		stripped.WriteString(line)
		stripped.WriteString("\n")
	}
	code := stripped.String()
	cond := strings.Index(code, "if nodeErr != nil {")
	if cond < 0 {
		t.Fatalf("nodeErr branch not found")
	}
	depth := 0
	end := -1
	for i := cond; i < len(code); i++ {
		switch code[i] {
		case '{':
			depth++
		case '}':
			depth--
			if depth == 0 {
				end = i
			}
		}
		if end >= 0 {
			break
		}
	}
	if end < 0 {
		t.Fatalf("nodeErr branch brace unbalanced")
	}
	block := code[cond:end]
	if strings.Contains(block, "continue") || strings.Contains(block, "break") {
		t.Fatalf("L4-02 regression: createRelayForward skips port validation on node read failure:\n%s", block)
	}
	if !strings.Contains(block, "return 0, nil, nodeErr") {
		t.Fatalf("L4-02: createRelayForward must fail closed with return 0, nil, nodeErr, got:\n%s", block)
	}
}

// ---- L4-04：nft applied 后果断真实探测——探测成功才报成功，数值来自探测 ----

func TestR5FEL4NftDiagnosisSuccessComesFromProbe(t *testing.T) {
	fixture := setupNftablesHandler(t)
	h := fixture.handler
	tunnelID := seedTunnelForNftables(t, h, "nft-diag-probe-tunnel", fixture.nodeID)
	forward := seedForwardForNftables(t, h, tunnelID, fixture.nodeID, "203.0.113.9:8080", 20000)
	now := time.Now().UnixMilli()
	if err := h.repo.UpsertNftRuleBinding(repo.NftRuleBindingInput{
		ForwardID: forward.ID, NodeID: fixture.nodeID, InPort: 20000,
		Protocols: "tcp,udp", TargetAddr: "203.0.113.9:8080", RuleHash: "hash-a",
		Status: runtimenft.StatusApplied,
	}, now); err != nil {
		t.Fatalf("seed nft binding: %v", err)
	}

	orig := tcpPingSend
	tcpPingSend = func(*Handler, int64, interface{}, time.Duration) (ws.CommandResult, error) {
		return ws.CommandResult{Success: true, Data: map[string]interface{}{
			"success": true, "averageTime": 12.5, "packetLoss": 0.0, "message": "连接成功",
		}}, nil
	}
	t.Cleanup(func() { tcpPingSend = orig })

	payload, err := h.diagnoseForwardRuntime(context.Background(), &forwardRecord{
		ID: forward.ID, Name: forward.Name, TunnelID: tunnelID, RemoteAddr: "203.0.113.9:8080",
	})
	if err != nil {
		t.Fatalf("diagnose forward: %v", err)
	}
	results, ok := payload["results"].([]map[string]interface{})
	if !ok || len(results) != 1 {
		t.Fatalf("expected a single TCP probe result (R7-028: target leg is TCP-only), got %#v", payload["results"])
	}
	var tcpItem map[string]interface{}
	for _, item := range results {
		if item["protocol"] == "tcp" {
			tcpItem = item
		}
	}
	if tcpItem == nil {
		t.Fatalf("tcp probe result missing: %#v", results)
	}
	if tcpItem["success"] != true {
		t.Fatalf("probe success must surface as success, got %#v", tcpItem)
	}
	if got := asFloat(tcpItem["averageTime"], -1); got != 12.5 {
		t.Fatalf("averageTime must come from the probe (12.5), got %v in %#v", got, tcpItem)
	}
	if tcpItem["nftRuleStatus"] != runtimenft.StatusApplied {
		t.Fatalf("rule status must ride along, got %#v", tcpItem)
	}
}

// ---- L4-04/L4-05：binding 缺失报失败状态项；多入口逐个覆盖 ----

func TestR5FEL4NftDiagnosisMissingBindingAndMultiEntry(t *testing.T) {
	fixture := setupNftablesHandler(t)
	h := fixture.handler
	r := h.repo
	now := time.Now().UnixMilli()

	// 第二个入口节点（同为 nftables 模式）。
	if _, err := r.CreateNode("nft-node-2", "secret", "198.51.100.11", nil, nil, "1000-65535", nil, nil, nil, nil, nil, 0, 0, 0, now, 1, "", "", 1, nil, "nftables"); err != nil {
		t.Fatalf("create node2: %v", err)
	}
	node2, err := r.GetNodeRecord(2)
	if err != nil || node2 == nil {
		t.Fatalf("get node2: %v", err)
	}

	tunnelID := seedTunnelForNftables(t, h, "nft-diag-multi", fixture.nodeID)
	// 给隧道加第二个入口行。
	tx := r.BeginTx()
	if err := r.CreateChainTunnelTx(tx, tunnelID, "1", node2.ID, sql.NullInt64{}, "", 2, "tls", ""); err != nil {
		_ = tx.Rollback()
		t.Fatalf("add entry chain row: %v", err)
	}
	if err := tx.Commit().Error; err != nil {
		t.Fatalf("commit chain row: %v", err)
	}
	forward := seedForwardForNftables(t, h, tunnelID, fixture.nodeID, "203.0.113.9:8080", 20000)
	// 仅 node2 有 applied binding；node1 无 binding。
	if err := r.UpsertNftRuleBinding(repo.NftRuleBindingInput{
		ForwardID: forward.ID, NodeID: node2.ID, InPort: 20000,
		Protocols: "tcp,udp", TargetAddr: "203.0.113.9:8080", RuleHash: "hash-b",
		Status: runtimenft.StatusApplied,
	}, now); err != nil {
		t.Fatalf("seed node2 binding: %v", err)
	}

	payload, err := h.diagnoseForwardRuntime(context.Background(), &forwardRecord{
		ID: forward.ID, Name: forward.Name, TunnelID: tunnelID, RemoteAddr: "203.0.113.9:8080",
	})
	if err != nil {
		t.Fatalf("diagnose forward: %v", err)
	}
	results, ok := payload["results"].([]map[string]interface{})
	if !ok {
		t.Fatalf("results shape: %#v", payload["results"])
	}
	byNode := map[string][]map[string]interface{}{}
	for _, item := range results {
		byNode[asString(item["nodeId"])] = append(byNode[asString(item["nodeId"])], item)
	}
	node1Items := byNode["1"]
	if len(node1Items) != 1 {
		t.Fatalf("L4-05: entry node1 must be diagnosed too, got %#v", results)
	}
	if node1Items[0]["success"] != false || node1Items[0]["nftRuleStatus"] != "missing" {
		t.Fatalf("missing binding must be a failed status item, got %#v", node1Items[0])
	}
	if !strings.Contains(asString(node1Items[0]["message"]), "未下发") {
		t.Fatalf("missing binding message must say 未下发, got %#v", node1Items[0]["message"])
	}
	node2Items := byNode["2"]
	if len(node2Items) != 1 {
		t.Fatalf("applied entry node2 must yield a single TCP probe item (R7-028), got %#v", node2Items)
	}
	for _, item := range node2Items {
		if item["protocol"] != "tcp" {
			t.Fatalf("node2 probe item must be the TCP item (R7-028), got %#v", item)
		}
		if item["nftRuleStatus"] != runtimenft.StatusApplied || item["forwardMode"] != "nftables" {
			t.Fatalf("node2 probe items must carry nft fields, got %#v", item)
		}
	}
}

// ---- R7-028（回退 L4-06）：gost 目标腿只测 TCP ----
// L4-06 曾要求目标腿 tcp+udp 双项；R7-028 起目标腿恰一项 TCP——
// agent UdpPing 只 Dial 不发包、测不了 UDP 通断，UDP 项无可信信息。

func TestR7ForwardDiagnosisTargetLegTCPOnly(t *testing.T) {
	fixture := setupNftablesHandler(t)
	h := fixture.handler
	r := h.repo
	now := time.Now().UnixMilli()

	// type-1：入口→目标腿。
	tunnelID := seedTunnelForNftables(t, h, "diag-t1", fixture.nodeID)
	forward := seedForwardForNftables(t, h, tunnelID, fixture.nodeID, "203.0.113.9:8080", 20000)
	_, items, err := h.prepareForwardDiagnosis(forward)
	if err != nil {
		t.Fatalf("prepare type1 diagnosis: %v", err)
	}
	for _, item := range items {
		if item.protocol != "tcp" {
			t.Fatalf("R7-028: target leg must be TCP-only, got protocol %q in %#v", item.protocol, items)
		}
		if !strings.HasSuffix(item.description, "· TCP") {
			t.Fatalf("target leg description must name TCP, got %q", item.description)
		}
	}
	if len(items) != 1 {
		t.Fatalf("R7-028: type1 target leg must be exactly one TCP item, got %#v", items)
	}

	// type-2：出口→目标腿同口径。
	tx := r.BeginTx()
	tunnel2ID, err := r.CreateTunnelTx(tx, "diag-t2", 2, 1, 1, now, 1, nil, 1, "", "", 0)
	if err != nil {
		_ = tx.Rollback()
		t.Fatalf("create type2 tunnel: %v", err)
	}
	if err := r.CreateChainTunnelTx(tx, tunnel2ID, "1", fixture.nodeID, sql.NullInt64{}, "", 1, "tls", ""); err != nil {
		_ = tx.Rollback()
		t.Fatalf("chain entry: %v", err)
	}
	if err := r.CreateChainTunnelTx(tx, tunnel2ID, "3", fixture.nodeID, sql.NullInt64{Int64: 21000, Valid: true}, "", 1, "tls", ""); err != nil {
		_ = tx.Rollback()
		t.Fatalf("chain exit: %v", err)
	}
	if err := tx.Commit().Error; err != nil {
		t.Fatalf("commit type2: %v", err)
	}
	forward2 := seedForwardForNftables(t, h, tunnel2ID, fixture.nodeID, "203.0.113.9:8080", 20001)
	_, items2, err := h.prepareForwardDiagnosis(forward2)
	if err != nil {
		t.Fatalf("prepare type2 diagnosis: %v", err)
	}
	targetLegCount := 0
	for _, item := range items2 {
		if item.hasChainHop {
			continue
		}
		targetLegCount++
		if item.protocol != "tcp" {
			t.Fatalf("R7-028: type2 exit->target leg must be TCP-only, got protocol %q in %#v", item.protocol, items2)
		}
	}
	if targetLegCount != 1 {
		t.Fatalf("R7-028: type2 exit->target leg must be exactly one TCP item, got %#v", items2)
	}
}

// ---- L4-07：诊断链路腿只认真实监听口；探测面回退链维持 R3 口径 ----

func TestR5FEL4ResolveChainProbeTargetRejectsFabricatedPorts(t *testing.T) {
	from := &nodeRecord{ID: 1, Name: "from"}
	target := &nodeRecord{ID: 2, Name: "to", PortRange: "20000-29999", ServerIP: "203.0.113.5"}

	// 真实口透传（两面共用）。
	host, port, err := resolveChainProbeTarget(from, target, 23456, "", "")
	if err != nil || host != "203.0.113.5" || port != 23456 {
		t.Fatalf("real port must pass through, got host=%q port=%d err=%v", host, port, err)
	}
	// 解析器回退链是 R3 收敛的探测面统一口径（K7 钉一致性），
	// 不许单边删除：port≤0 仍回退范围首口。
	if _, port, err := resolveChainProbeTarget(from, target, 0, "", ""); err != nil || port != 20000 {
		t.Fatalf("probe-surface fallback must stay (R3/K7), got port=%d err=%v", port, err)
	}

	// 诊断呈现面守卫：链行无真实监听口时 appendChainHopDiagnosis
	// 不发起探测、直接给「未分配监听端口」的失败项，不让回退口
	// 的结果冒充该腿健康结论（L4-07 本体）。
	h := &Handler{repo: openHandlerRepo(t)}
	now := time.Now().UnixMilli()
	nodeID, err := h.repo.CreateNode("diag-hop-node", "secret", "203.0.113.5", nil, nil, "20000-29999", nil, nil, nil, nil, nil, 0, 0, 0, now, 1, "", "", 1, nil, "")
	if err != nil {
		t.Fatalf("create node: %v", err)
	}
	results := []map[string]interface{}{}
	h.appendChainHopDiagnosis(&results, map[int64]*nodeRecord{}, nodeID,
		chainNodeRecord{NodeID: nodeID, Port: 0}, "hop", map[string]interface{}{}, "", "tcp", diagnosisExecOptions{})
	if len(results) != 1 {
		t.Fatalf("portless hop must yield exactly one honest item, got %#v", results)
	}
	if results[0]["success"] != false || !strings.Contains(asString(results[0]["message"]), "未分配监听端口") {
		t.Fatalf("portless hop must be an unprobed failure item, got %#v", results[0])
	}
}

// ---- L9 观察 2：撞口回执按占用来源措辞 ----

func TestR5FEL9ConflictMessageBySource(t *testing.T) {
	h := &Handler{repo: openHandlerRepo(t)}
	node := &nodeRecord{ID: 9, Name: "test-node"}
	now := time.Now().UnixMilli()
	if err := h.repo.CreateNodeInbound(&model.NodeInbound{
		KernelID: 1, NodeID: 9, Name: "vless-in", Protocol: "vless",
		Port: 23456, CreatedTime: now, UpdatedTime: now,
	}); err != nil {
		t.Fatalf("create inbound: %v", err)
	}
	err := h.validateForwardPortAvailability(node, 23456, 0)
	if err == nil {
		t.Fatalf("expected occupancy error")
	}
	if !strings.Contains(err.Error(), "已被入站") || strings.Contains(err.Error(), "其他转发") {
		t.Fatalf("L9 obs2: inbound occupancy must be attributed to the inbound, got %q", err.Error())
	}

	// 纯函数面：四源措辞逐一核对。
	cases := []struct {
		source string
		want   string
	}{
		{repo.PortSourceForward, "已被其他转发占用"},
		{repo.PortSourceInbound, "已被入站"},
		{repo.PortSourceChain, "链路段占用"},
		{repo.PortSourceCompanion, "伴生 Clash API"},
	}
	for _, c := range cases {
		msg := forwardPortConflictMessage(node, 1000, &repo.ForwardPortConflict{Source: c.source, Name: "x"})
		if !strings.Contains(msg, c.want) {
			t.Fatalf("source %s: want %q in %q", c.source, c.want, msg)
		}
	}
}

// ---- L4-03：删节点点名唯一入口/出口 ----

func TestR5FEL4DeleteNodeNamesSoleEntryExit(t *testing.T) {
	r := openHandlerRepo(t)
	h := New(r, "test-secret")
	now := time.Now().UnixMilli()
	mkNode := func(name, ip string) int64 {
		id, err := r.CreateNode(name, "secret", ip, nil, nil, "1000-65535", nil, nil, nil, nil, nil, 0, 0, 0, now, 1, "", "", 1, nil, "")
		if err != nil {
			t.Fatalf("create node %s: %v", name, err)
		}
		return id
	}
	entryNode := mkNode("entry-only", "198.51.100.21")
	exitNode := mkNode("exit-only", "198.51.100.22")

	tx := r.BeginTx()
	tunnelID, err := r.CreateTunnelTx(tx, "sole-tunnel", 2, 1, 1, now, 1, nil, 1, "", "", 0)
	if err != nil {
		_ = tx.Rollback()
		t.Fatalf("create tunnel: %v", err)
	}
	if err := r.CreateChainTunnelTx(tx, tunnelID, "1", entryNode, sql.NullInt64{}, "", 1, "tls", ""); err != nil {
		_ = tx.Rollback()
		t.Fatalf("chain entry: %v", err)
	}
	if err := r.CreateChainTunnelTx(tx, tunnelID, "3", exitNode, sql.NullInt64{Int64: 21000, Valid: true}, "", 1, "tls", ""); err != nil {
		_ = tx.Rollback()
		t.Fatalf("chain exit: %v", err)
	}
	if err := tx.Commit().Error; err != nil {
		t.Fatalf("commit tunnel: %v", err)
	}

	sole, err := r.ListSoleSegmentTunnelsForNode(entryNode)
	if err != nil || len(sole) != 1 || sole[0].TunnelID != tunnelID || sole[0].ChainType != 1 {
		t.Fatalf("entry node must be sole entry of the tunnel, got %+v err=%v", sole, err)
	}
	sole, err = r.ListSoleSegmentTunnelsForNode(exitNode)
	if err != nil || len(sole) != 1 || sole[0].ChainType != 3 {
		t.Fatalf("exit node must be sole exit of the tunnel, got %+v err=%v", sole, err)
	}

	_, warnings, err := h.deleteNodeByID(entryNode)
	if err != nil {
		t.Fatalf("deleteNodeByID: %v", err)
	}
	if len(warnings) != 1 || !strings.Contains(warnings[0], "sole-tunnel") || !strings.Contains(warnings[0], "唯一入口") {
		t.Fatalf("L4-03: delete receipt must name the orphaned tunnel and role, got %v", warnings)
	}
}

// ---- L9 观察 1：type-1 游离出口段口——缺省沿用、被占重挑＋记录、显式撞口拒绝 ----

func seedType1TunnelWithExit(t *testing.T, h *Handler, nodeID int64, exitPort int) int64 {
	t.Helper()
	r := h.repo
	now := time.Now().UnixMilli()
	tx := r.BeginTx()
	tunnelID, err := r.CreateTunnelTx(tx, "t1-detached", 1, 1, 1, now, 1, nil, 1, "", "", 0)
	if err != nil {
		_ = tx.Rollback()
		t.Fatalf("create tunnel: %v", err)
	}
	if err := r.CreateChainTunnelTx(tx, tunnelID, "1", nodeID, sql.NullInt64{}, "", 1, "tls", ""); err != nil {
		_ = tx.Rollback()
		t.Fatalf("chain entry: %v", err)
	}
	if err := r.CreateChainTunnelTx(tx, tunnelID, "3", nodeID, sql.NullInt64{Int64: int64(exitPort), Valid: true}, "", 1, "tls", ""); err != nil {
		_ = tx.Rollback()
		t.Fatalf("chain exit: %v", err)
	}
	if err := tx.Commit().Error; err != nil {
		t.Fatalf("commit tunnel: %v", err)
	}
	return tunnelID
}

func TestR5FEL9Type1DetachedExitPortLifecycle(t *testing.T) {
	r := openHandlerRepo(t)
	h := New(r, "test-secret")
	now := time.Now().UnixMilli()
	nodeID, err := r.CreateNode("t1-node", "secret", "198.51.100.31", nil, nil, "1000-65535", nil, nil, nil, nil, nil, 0, 0, 0, now, 1, "", "", 1, nil, "")
	if err != nil {
		t.Fatalf("create node: %v", err)
	}
	tunnelID := seedType1TunnelWithExit(t, h, nodeID, 20282)

	newReq := func() map[string]interface{} {
		return map[string]interface{}{
			"inNodeId":  []interface{}{map[string]interface{}{"nodeId": nodeID}},
			"outNodeId": []interface{}{map[string]interface{}{"nodeId": nodeID}},
		}
	}
	prepareE := func(req map[string]interface{}, excludeID int64) (*tunnelCreateState, error) {
		tx := r.BeginTx()
		defer func() { _ = tx.Rollback() }()
		return h.prepareTunnelCreateState(tx, req, 1, excludeID)
	}
	prepare := func(req map[string]interface{}) *tunnelCreateState {
		state, err := prepareE(req, tunnelID)
		if err != nil {
			t.Fatalf("prepare: %v", err)
		}
		return state
	}

	// ① 省略 port：沿用现口 20282，无 PortChanges（旧行为在落库兜底
	// 随机重挑且无记录）。
	req := newReq()
	state := prepare(req)
	key := tunnelChainPortKey{chainType: 3, inx: 1, nodeID: nodeID}
	if got := state.SegmentPorts[key]; got != 20282 {
		t.Fatalf("omitted port must reuse persisted 20282, got %d (SegmentPorts=%v)", got, state.SegmentPorts)
	}
	if len(state.PortChanges) != 0 {
		t.Fatalf("clean reuse must not record port changes, got %+v", state.PortChanges)
	}
	applyTunnelPortsToRequest(req, state)
	outItems := asMapSlice(req["outNodeId"])
	if len(outItems) != 1 || asInt(outItems[0]["port"], 0) != 20282 {
		t.Fatalf("resolved port must be written back into the request, got %v", req["outNodeId"])
	}

	// ①b 创建路（excludeTunnelID=0）显式口撞已播种隧道的链路出口
	// 行 20282：创建路没有 tunnelUpdate 那种提交段复检，prepare
	// 的四源占用检是唯一闸门（RV3-02）——拒绝并点名链路段来源。
	reqCreate := newReq()
	asMapSlice(reqCreate["outNodeId"])[0]["port"] = 20282
	if _, err := prepareE(reqCreate, 0); err == nil || !strings.Contains(err.Error(), "链路段") {
		t.Fatalf("create-path explicit detached port colliding with a chain segment must be rejected naming the source, got err=%v", err)
	}

	// ② 现口被入站占用：重挑＋PortChanges 点名旧口。
	if err := r.CreateNodeInbound(&model.NodeInbound{
		KernelID: 1, NodeID: nodeID, Name: "squatter", Protocol: "vless",
		Port: 20282, CreatedTime: now, UpdatedTime: now,
	}); err != nil {
		t.Fatalf("create squatter inbound: %v", err)
	}
	state = prepare(newReq())
	if got := state.SegmentPorts[key]; got == 20282 || got <= 0 {
		t.Fatalf("occupied port must be re-picked, got %d", got)
	}
	if len(state.PortChanges) != 1 || state.PortChanges[0].OldPort != 20282 {
		t.Fatalf("re-pick must be recorded for the receipt warning, got %+v", state.PortChanges)
	}

	// ③ 显式口恢复范围＋四源占用两检、规格（端口池）检保持豁免
	// （RV3-02；afa3d05d 曾以「type-2 在 prepare 无校验」为据整体
	// 撤销三检，该依据不成立——validateExplicitPort 对 type-2
	// 显式口本有三检、提交段复检又只有 tunnelUpdate 有）：
	// (a) 更新路：20282 已被入站 squatter 占用（本隧道自有链路行
	// 经 excludeTunnelID 排除、不算占用）——拒绝并点名入站来源。
	req = newReq()
	asMapSlice(req["outNodeId"])[0]["port"] = 20282
	if _, err := prepareE(req, tunnelID); err == nil || !strings.Contains(err.Error(), "入站") {
		t.Fatalf("explicit detached port occupied by an inbound must be rejected naming the source, got err=%v", err)
	}
	// (b) 范围外：>65535 创建/更新两路皆拒。
	req = newReq()
	asMapSlice(req["outNodeId"])[0]["port"] = 70000
	if _, err := prepareE(req, tunnelID); err == nil || !strings.Contains(err.Error(), "超出有效范围") {
		t.Fatalf("explicit detached port >65535 must be rejected, got err=%v", err)
	}
	// (c) 合法未占用口原样登记进 SegmentPorts（不登记则落库兜底
	// 会把它换掉）；出池形态的规格豁免由 C001 latent-guard 与
	// R2B2 幂等两钉守护（其 29000/29001 在 10000-20000 池外、
	// 在范围内且未占用，两检不误伤）。
	req = newReq()
	asMapSlice(req["outNodeId"])[0]["port"] = 29000
	state = prepare(req)
	if got := state.SegmentPorts[key]; got != 29000 {
		t.Fatalf("explicit out-of-pool detached port must be kept as-is, got %d", got)
	}
}

// ---- L4-08：计量上限守卫——视图点名＋边界 ----

func TestR5FEL4MeteringCapacityGuard(t *testing.T) {
	r := openHandlerRepo(t)
	h := New(r, "test-secret")
	now := time.Now()

	over := &model.Subscription{ID: 70000, Name: "over-cap", Kind: model.SubscriptionShare, Enabled: 1}
	if view := h.subscriptionView(over, nil, now, ""); !view.MeteringUnsupported {
		t.Fatalf("L4-08: subscription id 70000 must be flagged meteringUnsupported")
	}
	under := &model.Subscription{ID: 100, Name: "under-cap", Kind: model.SubscriptionShare, Enabled: 1}
	if view := h.subscriptionView(under, nil, now, ""); view.MeteringUnsupported {
		t.Fatalf("subscription id 100 must stay countable")
	}
	// 警示去重不得 panic、重复调用无副作用。
	warnUncountableSubscription(over)
	warnUncountableSubscription(over)
	warnUncountableSubscription(under)
}
