package repo

import (
	"database/sql"
	"strings"
	"testing"
	"time"

	"go-backend/internal/store/model"
)

// C-1 家族：nft 单入口 / Type-1 共用门（repo.ValidateNftTunnelEntryGate）
// 与备份导入面（C-2）回归。门是纯函数，创建 / 更新 / 导入三面共用。

func TestValidateNftTunnelEntryGate(t *testing.T) {
	// 无 nft 入口时任何 type/入口数都放行。
	if err := ValidateNftTunnelEntryGate(2, []int64{1, 2, 3}, false); err != nil {
		t.Fatalf("no nft entry must pass, got %v", err)
	}
	if err := ValidateNftTunnelEntryGate(1, nil, false); err != nil {
		t.Fatalf("no nft entry must pass, got %v", err)
	}
	// 含 nft 入口：仅 Type 1 单入口放行。
	if err := ValidateNftTunnelEntryGate(1, []int64{1}, true); err != nil {
		t.Fatalf("Type 1 single nft entry must pass, got %v", err)
	}
	if err := ValidateNftTunnelEntryGate(2, []int64{1}, true); err == nil || !strings.Contains(err.Error(), "直连") {
		t.Fatalf("Type 2 with nft entry must be rejected as non-direct, got %v", err)
	}
	if err := ValidateNftTunnelEntryGate(1, []int64{1, 2}, true); err == nil || !strings.Contains(err.Error(), "单入口") {
		t.Fatalf("multi-entry with nft entry must be rejected as non-single, got %v", err)
	}
	if err := ValidateNftTunnelEntryGate(1, nil, true); err == nil || !strings.Contains(err.Error(), "单入口") {
		t.Fatalf("zero entries with nft entry must be rejected as non-single, got %v", err)
	}
	// 定型哨兵可 errors.Is 识别（导入面据此区分跳过与整单中止）。
	if err := ValidateNftTunnelEntryGate(2, []int64{1}, true); err != ErrNftTunnelNotDirect {
		t.Fatalf("Type 2 rejection must be ErrNftTunnelNotDirect, got %v", err)
	}
	if err := ValidateNftTunnelEntryGate(1, []int64{1, 2}, true); err != ErrNftTunnelNotSingleEntry {
		t.Fatalf("multi-entry rejection must be ErrNftTunnelNotSingleEntry, got %v", err)
	}
}

func seedC1ImportNodes(t *testing.T, r *Repository, now int64) {
	t.Helper()
	createRow(t, r, &model.Node{ID: 1, Name: "nft-node", Secret: "s1", ServerIP: "10.0.0.1", Port: "1000-65535", ForwardMode: "nftables", CreatedTime: now, UpdatedTime: sql.NullInt64{Int64: now, Valid: true}})
	createRow(t, r, &model.Node{ID: 2, Name: "agent-node", Secret: "s2", ServerIP: "10.0.0.2", Port: "1000-65535", ForwardMode: "agent", CreatedTime: now, UpdatedTime: sql.NullInt64{Int64: now, Valid: true}})
	createRow(t, r, &model.Node{ID: 3, Name: "nft-node-2", Secret: "s3", ServerIP: "10.0.0.3", Port: "1000-65535", ForwardMode: "nftables", CreatedTime: now, UpdatedTime: sql.NullInt64{Int64: now, Valid: true}})
}

// C-2：importTunnels 必须拒绝混合态隧道行（逐行跳过 + 点名），
// 合法行照常落库；被跳过行不得删其存量链路、不得改其存量值。
func TestC2ImportTunnelsRejectMixedRows(t *testing.T) {
	now := time.Now().UnixMilli()
	dest := openBackupRepo(t, "c2-tunnels.db")
	seedC1ImportNodes(t, dest, now)
	// 存量行：与被跳过行同 id——跳过不得删其链路/改其值。
	createRow(t, dest, &model.Tunnel{ID: 21, Name: "c2-pre", Flow: 1, TrafficRatio: 1, Type: 1, Status: 1, CreatedTime: now, UpdatedTime: now})
	backup := &model.BackupData{
		Version: "1.0",
		Tunnels: []model.TunnelBackup{
			{ID: 11, Name: "c2-mixed-t2", Flow: 1, TrafficRatio: 1, Type: 2, Status: 1, CreatedTime: now,
				ChainTunnels: []model.ChainTunnelBackup{{ID: 101, TunnelID: 11, ChainType: "1", NodeID: 1}}},
			{ID: 12, Name: "c2-mixed-multi", Flow: 1, TrafficRatio: 1, Type: 1, Status: 1, CreatedTime: now,
				ChainTunnels: []model.ChainTunnelBackup{
					{ID: 102, TunnelID: 12, ChainType: "1", NodeID: 1},
					{ID: 103, TunnelID: 12, ChainType: "1", NodeID: 3},
				}},
			{ID: 13, Name: "c2-ok-nft", Flow: 1, TrafficRatio: 1, Type: 1, Status: 1, CreatedTime: now,
				ChainTunnels: []model.ChainTunnelBackup{{ID: 104, TunnelID: 13, ChainType: "1", NodeID: 1}}},
			{ID: 14, Name: "c2-ok-agent-t2", Flow: 1, TrafficRatio: 1, Type: 2, Status: 1, CreatedTime: now,
				ChainTunnels: []model.ChainTunnelBackup{{ID: 105, TunnelID: 14, ChainType: "1", NodeID: 2}}},
			{ID: 21, Name: "c2-pre-clobber", Flow: 1, TrafficRatio: 1, Type: 2, Status: 1, CreatedTime: now,
				ChainTunnels: []model.ChainTunnelBackup{{ID: 106, TunnelID: 21, ChainType: "1", NodeID: 1}}},
		},
	}
	result, err := dest.Import(backup, []string{"tunnels"})
	if err != nil {
		t.Fatalf("import: %v", err)
	}
	if result.TunnelsImported != 2 {
		t.Fatalf("TunnelsImported = %d, want 2 (only the legal rows)", result.TunnelsImported)
	}
	if result.SkippedRows["tunnels"] != 3 {
		t.Fatalf("SkippedRows[tunnels] = %d, want 3, got %v", result.SkippedRows["tunnels"], result.SkippedRows)
	}
	for _, want := range []string{"c2-mixed-t2", "c2-mixed-multi", "c2-pre-clobber"} {
		found := false
		for _, w := range result.ImportWarnings {
			if strings.Contains(w, want) {
				found = true
				break
			}
		}
		if !found {
			t.Fatalf("skipped row %q must be named in warnings, got %v", want, result.ImportWarnings)
		}
	}
	if n := countRaw(t, dest, `SELECT COUNT(1) FROM tunnel WHERE id IN (11,12)`); n != 0 {
		t.Fatalf("mixed tunnel rows must not land, got %d", n)
	}
	if n := countRaw(t, dest, `SELECT COUNT(1) FROM tunnel WHERE id IN (13,14)`); n != 2 {
		t.Fatalf("legal tunnel rows must land, got %d", n)
	}
	if n := countRaw(t, dest, `SELECT COUNT(1) FROM tunnel WHERE id = 21 AND name = 'c2-pre' AND type = 1`); n != 1 {
		t.Fatalf("skipped row must not clobber the pre-existing row id=21")
	}
	// 合法 nft 隧道的链路行落库。
	if n := countRaw(t, dest, `SELECT COUNT(1) FROM chain_tunnel WHERE tunnel_id = 13 AND node_id = 1 AND chain_type = '1'`); n != 1 {
		t.Fatalf("legal nft tunnel chain row must land, got %d", n)
	}
}

// C-2：importForwards 必须拒绝所属隧道为混合态的转发行（逐行跳过 +
// 点名），合法隧道下的转发照常落库。混合隧道取目标库存量行（历史遗留），
// 不依赖本批 tunnels 段。
func TestC2ImportForwardsRejectMixedTunnel(t *testing.T) {
	now := time.Now().UnixMilli()
	dest := openBackupRepo(t, "c2-forwards.db")
	seedC1ImportNodes(t, dest, now)
	createRow(t, dest, &model.User{ID: 2, User: "u1", Pwd: "h", RoleID: 1, Status: 1, Flow: 100, CreatedTime: now, UpdatedTime: sql.NullInt64{Int64: now, Valid: true}})
	// 存量混合隧道（Type 2 + nft 入口）与合法隧道（Type 1 + nft 单入口）。
	createRow(t, dest, &model.Tunnel{ID: 21, Name: "c2-mixed-tun", Flow: 1, TrafficRatio: 1, Type: 2, Status: 1, CreatedTime: now, UpdatedTime: now})
	createRow(t, dest, &model.ChainTunnel{ID: 201, TunnelID: 21, ChainType: "1", NodeID: 1, Inx: sql.NullInt64{Int64: 1, Valid: true}})
	createRow(t, dest, &model.Tunnel{ID: 22, Name: "c2-ok-tun", Flow: 1, TrafficRatio: 1, Type: 1, Status: 1, CreatedTime: now, UpdatedTime: now})
	createRow(t, dest, &model.ChainTunnel{ID: 202, TunnelID: 22, ChainType: "1", NodeID: 1, Inx: sql.NullInt64{Int64: 1, Valid: true}})
	// 合法转发须有隧道授权，否则导入尾授权收口会删行（与门禁无关）。
	createRow(t, dest, &model.UserTunnel{UserID: 2, TunnelID: 22, Status: 1})
	ports := func(nodeID int64, port int) *[]model.ForwardPortBackup {
		return &[]model.ForwardPortBackup{{NodeID: nodeID, Port: port}}
	}
	backup := &model.BackupData{
		Version: "1.0",
		Forwards: []model.ForwardBackup{
			{ID: 31, UserID: 2, Name: "c2-fwd-mixed", TunnelID: 21, RemoteAddr: "203.0.113.9:8080", Strategy: "fifo", Status: 1, CreatedTime: now, ForwardPorts: ports(1, 21001)},
			{ID: 32, UserID: 2, Name: "c2-fwd-ok", TunnelID: 22, RemoteAddr: "203.0.113.9:8080", Strategy: "fifo", Status: 1, CreatedTime: now, ForwardPorts: ports(1, 21002)},
		},
	}
	result, err := dest.Import(backup, []string{"forwards"})
	if err != nil {
		t.Fatalf("import: %v", err)
	}
	if result.ForwardsImported != 1 {
		t.Fatalf("ForwardsImported = %d, want 1 (only the legal row)", result.ForwardsImported)
	}
	if result.SkippedRows["forwards"] != 1 {
		t.Fatalf("SkippedRows[forwards] = %d, want 1, got %v", result.SkippedRows["forwards"], result.SkippedRows)
	}
	found := false
	for _, w := range result.ImportWarnings {
		if strings.Contains(w, "c2-fwd-mixed") {
			found = true
			break
		}
	}
	if !found {
		t.Fatalf("skipped forward %q must be named in warnings, got %v", "c2-fwd-mixed", result.ImportWarnings)
	}
	if n := countRaw(t, dest, `SELECT COUNT(1) FROM forward WHERE id = 31`); n != 0 {
		t.Fatalf("mixed forward row must not land, got %d", n)
	}
	if n := countRaw(t, dest, `SELECT COUNT(1) FROM forward WHERE id = 32`); n != 1 {
		t.Fatalf("legal forward row must land, got %d", n)
	}
}

// P2-1：importNftBindIPError 与渲染层 ValidatePlan 同口径——主机名
// InIP 与 BindIP/目标族混用拒绝；空（通配）与同族 IP 放行；多目标
// /主机名目标无法判定族时只校验 BindIP 本身（族混用由构建器兜底）。
// 入参为剥离后的 BindIP（stripIngressHostPort 已去 :port）。
func TestP21ImportNftBindIPError(t *testing.T) {
	for _, tc := range []struct {
		bindIP string
		target string
		wantOK bool
	}{
		{"", "203.0.113.9:8080", true},
		{"203.0.113.5", "203.0.113.9:8080", true},
		{"example.com", "203.0.113.9:8080", false},
		{"2001:db8::1", "203.0.113.9:8080", false},
		{"203.0.113.5", "[2001:db8::9]:8080", false},
		{"2001:db8::1", "[2001:db8::9]:8080", true},
		{"[2001:db8::1]", "[2001:db8::9]:8080", true},
		{"::", "203.0.113.9:8080", false},
		{"example.com", "203.0.113.9:8080,203.0.113.10:8080", false},
		{"2001:db8::1", "203.0.113.9:8080,203.0.113.10:8080", true},
	} {
		err := importNftBindIPError(tc.bindIP, tc.target)
		if tc.wantOK && err != nil {
			t.Errorf("importNftBindIPError(%q, %q) = %v, want nil", tc.bindIP, tc.target, err)
		}
		if !tc.wantOK && err == nil {
			t.Errorf("importNftBindIPError(%q, %q) = nil, want error", tc.bindIP, tc.target)
		}
	}
}

// P2-1：importForwards 的端口行 InIP 在 nft 节点上改走 nft 口径——
// 主机名 InIP / 族混用端口行逐行跳过 + warning，转发本体照常恢复；
// gost 节点端口行保持原口径（主机名 InIP 照常落库）；同族 IP 与
// 剥离后的 :port 形态照常落库。
func TestP21ImportRejectsBadNftBindIP(t *testing.T) {
	now := time.Now().UnixMilli()
	dest := openBackupRepo(t, "p21-import-bindip.db")
	seedC1ImportNodes(t, dest, now)
	createRow(t, dest, &model.User{ID: 2, User: "u1", Pwd: "h", RoleID: 1, Status: 1, Flow: 100, CreatedTime: now, UpdatedTime: sql.NullInt64{Int64: now, Valid: true}})
	// 合法隧道：22 为 Type 1 + nft 单入口；23 为 Type 2 + agent 入口。
	createRow(t, dest, &model.Tunnel{ID: 22, Name: "p21-nft-tun", Flow: 1, TrafficRatio: 1, Type: 1, Status: 1, CreatedTime: now, UpdatedTime: now})
	createRow(t, dest, &model.ChainTunnel{ID: 202, TunnelID: 22, ChainType: "1", NodeID: 1, Inx: sql.NullInt64{Int64: 1, Valid: true}})
	createRow(t, dest, &model.Tunnel{ID: 23, Name: "p21-agent-tun", Flow: 1, TrafficRatio: 1, Type: 2, Status: 1, CreatedTime: now, UpdatedTime: now})
	createRow(t, dest, &model.ChainTunnel{ID: 203, TunnelID: 23, ChainType: "1", NodeID: 2, Inx: sql.NullInt64{Int64: 1, Valid: true}})
	createRow(t, dest, &model.UserTunnel{UserID: 2, TunnelID: 22, Status: 1})
	createRow(t, dest, &model.UserTunnel{UserID: 2, TunnelID: 23, Status: 1})
	ports := func(nodeID int64, port int, inIP string) *[]model.ForwardPortBackup {
		return &[]model.ForwardPortBackup{{NodeID: nodeID, Port: port, InIP: inIP}}
	}
	backup := &model.BackupData{
		Version: "1.0",
		Forwards: []model.ForwardBackup{
			{ID: 41, UserID: 2, Name: "p21-imp-host", TunnelID: 22, RemoteAddr: "203.0.113.9:8080", Strategy: "fifo", Status: 1, CreatedTime: now, ForwardPorts: ports(1, 21011, "example.com")},
			{ID: 42, UserID: 2, Name: "p21-imp-v6", TunnelID: 22, RemoteAddr: "203.0.113.9:8080", Strategy: "fifo", Status: 1, CreatedTime: now, ForwardPorts: ports(1, 21012, "2001:db8::1")},
			{ID: 43, UserID: 2, Name: "p21-imp-ok", TunnelID: 22, RemoteAddr: "203.0.113.9:8080", Strategy: "fifo", Status: 1, CreatedTime: now, ForwardPorts: ports(1, 21013, "203.0.113.5")},
			{ID: 44, UserID: 2, Name: "p21-imp-gost-host", TunnelID: 23, RemoteAddr: "203.0.113.9:8080", Strategy: "fifo", Status: 1, CreatedTime: now, ForwardPorts: ports(2, 21014, "example.com")},
			{ID: 45, UserID: 2, Name: "p21-imp-v6ok", TunnelID: 22, RemoteAddr: "[2001:db8::9]:8080", Strategy: "fifo", Status: 1, CreatedTime: now, ForwardPorts: ports(1, 21015, "2001:db8::1")},
			{ID: 46, UserID: 2, Name: "p21-imp-strip", TunnelID: 22, RemoteAddr: "203.0.113.9:8080", Strategy: "fifo", Status: 1, CreatedTime: now, ForwardPorts: ports(1, 21016, "203.0.113.5:9999")},
		},
	}
	result, err := dest.Import(backup, []string{"forwards"})
	if err != nil {
		t.Fatalf("import: %v", err)
	}
	// 转发本体全部恢复——只跳端口行，不丢转发。
	if result.ForwardsImported != 6 {
		t.Fatalf("ForwardsImported = %d, want 6 (only port rows are skipped)", result.ForwardsImported)
	}
	if result.SkippedRows["forwardPorts"] != 2 {
		t.Fatalf("SkippedRows[forwardPorts] = %d, want 2, got %v", result.SkippedRows["forwardPorts"], result.SkippedRows)
	}
	for _, want := range []string{"p21-imp-host", "p21-imp-v6"} {
		found := false
		for _, w := range result.ImportWarnings {
			if strings.Contains(w, want) {
				found = true
				break
			}
		}
		if !found {
			t.Fatalf("skipped port row %q must be named in warnings, got %v", want, result.ImportWarnings)
		}
	}
	portRows := func(forwardID int64) int64 {
		return countRaw(t, dest, `SELECT COUNT(1) FROM forward_port WHERE forward_id = ?`, forwardID)
	}
	if n := portRows(41); n != 0 {
		t.Fatalf("hostname-InIP port on nft node must not land, got %d", n)
	}
	if n := portRows(42); n != 0 {
		t.Fatalf("family-mismatched port on nft node must not land, got %d", n)
	}
	for _, okID := range []int64{43, 44, 45, 46} {
		if n := portRows(okID); n != 1 {
			t.Fatalf("legal port row for forward %d must land, got %d", okID, n)
		}
	}
	// gost 节点主机名 InIP 原样保留；:port 形态剥离后落库。
	if n := countRaw(t, dest, `SELECT COUNT(1) FROM forward_port WHERE forward_id = 44 AND in_ip = 'example.com'`); n != 1 {
		t.Fatalf("hostname InIP on agent node must land unchanged, got %d", n)
	}
	if n := countRaw(t, dest, `SELECT COUNT(1) FROM forward_port WHERE forward_id = 46 AND in_ip = '203.0.113.5'`); n != 1 {
		t.Fatalf("stripped InIP must land as bare IP, got %d", n)
	}
}
