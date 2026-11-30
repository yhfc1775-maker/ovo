package repo

import (
	"database/sql"
	"testing"
	"time"

	"go-backend/internal/store/model"
)

// 删节点连带删其参与的全部隧道（用户 2026-11-30 决定，取代此前
// 「只删变空的隧道」规则）：本节点 chain_tunnel 行或 forward_port 行
// 触及的隧道全部随节点删除，复用 deleteTunnelCascadeTx 全套清理。

func seedNodeDeleteTunnelNode(t *testing.T, r *Repository, id int64, name string, now int64) {
	t.Helper()
	createRow(t, r, &model.Node{ID: id, Name: name, Secret: "s" + name, ServerIP: "10.0.0." + string(rune('0'+id)), Port: "10000-10100", CreatedTime: now, UpdatedTime: sql.NullInt64{Int64: now, Valid: true}})
}

func TestNodeDeleteDeletesAllParticipatingTunnels(t *testing.T) {
	r := openCascadeRepo(t, "node-delete-tunnels.db")
	now := time.Now().UnixMilli()
	seedNodeDeleteTunnelNode(t, r, 1, "n1", now)
	seedNodeDeleteTunnelNode(t, r, 2, "n2", now)
	// 隧道 5：节点 1 为入口（Type 2），带转发与附属行。
	createRow(t, r, &model.Tunnel{ID: 5, Name: "t5", Type: 2, CreatedTime: now, UpdatedTime: now})
	createRow(t, r, &model.ChainTunnel{TunnelID: 5, ChainType: "1", NodeID: 1})
	createRow(t, r, &model.ChainTunnel{TunnelID: 5, ChainType: "3", NodeID: 2})
	seedCascadeForward(t, r, 51, 7, 5, 1, now)
	createRow(t, r, &model.ForwardPort{ForwardID: 51, NodeID: 1, Port: 20001})
	createRow(t, r, &model.UserTunnel{ID: 71, UserID: 7, TunnelID: 5})
	createRow(t, r, &model.SpeedLimit{ID: 81, TunnelID: sql.NullInt64{Int64: 5, Valid: true}})
	// 隧道 6：节点 1 只为出口（Type 2），无转发。
	createRow(t, r, &model.Tunnel{ID: 6, Name: "t6", Type: 2, CreatedTime: now, UpdatedTime: now})
	createRow(t, r, &model.ChainTunnel{TunnelID: 6, ChainType: "1", NodeID: 2})
	createRow(t, r, &model.ChainTunnel{TunnelID: 6, ChainType: "3", NodeID: 1})
	// 隧道 7：历史遗留形——节点 1 只有 forward_port 行、无 chain 腿。
	createRow(t, r, &model.Tunnel{ID: 7, Name: "t7", Type: 1, CreatedTime: now, UpdatedTime: now})
	seedCascadeForward(t, r, 52, 7, 7, 1, now)
	createRow(t, r, &model.ForwardPort{ForwardID: 52, NodeID: 1, Port: 20002})
	// 隧道 8：只属于节点 2，必须保留。
	createRow(t, r, &model.Tunnel{ID: 8, Name: "t8", Type: 2, CreatedTime: now, UpdatedTime: now})
	createRow(t, r, &model.ChainTunnel{TunnelID: 8, ChainType: "1", NodeID: 2})
	createRow(t, r, &model.ChainTunnel{TunnelID: 8, ChainType: "3", NodeID: 2})

	outcome, err := r.DeleteNodeCascadeWithOutcome(1)
	if err != nil {
		t.Fatalf("DeleteNodeCascadeWithOutcome: %v", err)
	}
	want := []DeletedTunnel{{ID: 5, Name: "t5"}, {ID: 6, Name: "t6"}, {ID: 7, Name: "t7"}}
	if len(outcome.DeletedTunnels) != len(want) {
		t.Fatalf("DeletedTunnels = %v, want %v", outcome.DeletedTunnels, want)
	}
	for i := range want {
		if outcome.DeletedTunnels[i] != want[i] {
			t.Fatalf("DeletedTunnels[%d] = %v, want %v", i, outcome.DeletedTunnels[i], want[i])
		}
	}
	// 属于被删隧道的转发由隧道级联删掉，不再计入 DeletedForwardIDs。
	if len(outcome.DeletedForwardIDs) != 0 {
		t.Fatalf("DeletedForwardIDs = %v, want empty (forwards belong to deleted tunnels)", outcome.DeletedForwardIDs)
	}
	for _, tunnelID := range []int64{5, 6, 7} {
		if n := countWhere(t, r, "tunnel", "id = ?", tunnelID); n != 0 {
			t.Fatalf("tunnel %d must be deleted, left %d", tunnelID, n)
		}
		if n := countWhere(t, r, "chain_tunnel", "tunnel_id = ?", tunnelID); n != 0 {
			t.Fatalf("chain_tunnel rows for tunnel %d left %d", tunnelID, n)
		}
		if n := countWhere(t, r, "forward", "tunnel_id = ?", tunnelID); n != 0 {
			t.Fatalf("forward rows for tunnel %d left %d", tunnelID, n)
		}
	}
	// 隧道级联全套清理：user_tunnel / speed_limit 不留孤儿。
	if n := countWhere(t, r, "user_tunnel", "tunnel_id = ?", 5); n != 0 {
		t.Fatalf("user_tunnel rows for tunnel 5 left %d", n)
	}
	if n := countWhere(t, r, "speed_limit", "tunnel_id = ?", 5); n != 0 {
		t.Fatalf("speed_limit rows for tunnel 5 left %d", n)
	}
	if n := countWhere(t, r, "tunnel", "id = ?", 8); n != 1 {
		t.Fatalf("tunnel 8 (node 2 only) must survive, count=%d", n)
	}
	if n := countWhere(t, r, "chain_tunnel", "tunnel_id = ?", 8); n != 2 {
		t.Fatalf("tunnel 8 chain rows must survive, count=%d", n)
	}
	if n := countWhere(t, r, "node", "id = ?", 2); n != 1 {
		t.Fatalf("node 2 record must survive, count=%d", n)
	}
}

// 隧道两腿在两个节点上、删其一：整条隧道删掉，含另一节点的腿。
func TestNodeDeleteDeletesSharedTunnelBothLegs(t *testing.T) {
	r := openCascadeRepo(t, "node-delete-shared-tunnel.db")
	now := time.Now().UnixMilli()
	seedNodeDeleteTunnelNode(t, r, 1, "n1", now)
	seedNodeDeleteTunnelNode(t, r, 2, "n2", now)
	createRow(t, r, &model.Tunnel{ID: 5, Name: "t5", Type: 2, CreatedTime: now, UpdatedTime: now})
	createRow(t, r, &model.ChainTunnel{TunnelID: 5, ChainType: "1", NodeID: 1})
	createRow(t, r, &model.ChainTunnel{TunnelID: 5, ChainType: "3", NodeID: 2})
	seedCascadeForward(t, r, 51, 7, 5, 1, now)
	createRow(t, r, &model.ForwardPort{ForwardID: 51, NodeID: 1, Port: 20001})
	createRow(t, r, &model.ForwardPort{ForwardID: 51, NodeID: 2, Port: 20002})

	outcome, err := r.DeleteNodeCascadeWithOutcome(1)
	if err != nil {
		t.Fatalf("DeleteNodeCascadeWithOutcome: %v", err)
	}
	if len(outcome.DeletedTunnels) != 1 || outcome.DeletedTunnels[0].ID != 5 {
		t.Fatalf("DeletedTunnels = %v, want [{5 t5}]", outcome.DeletedTunnels)
	}
	if n := countWhere(t, r, "tunnel", "id = ?", 5); n != 0 {
		t.Fatalf("shared tunnel 5 must be deleted, left %d", n)
	}
	if n := countWhere(t, r, "chain_tunnel", "tunnel_id = ?", 5); n != 0 {
		t.Fatalf("node-2 leg of tunnel 5 must be deleted, left %d", n)
	}
	if n := countWhere(t, r, "forward", "id = ?", 51); n != 0 {
		t.Fatalf("forward 51 of deleted tunnel 5 must be deleted, left %d", n)
	}
	if n := countWhere(t, r, "node", "id = ?", 2); n != 1 {
		t.Fatalf("node 2 record must survive, count=%d", n)
	}
}

// 预览：单节点取其参与隧道，批量取全部所选节点的并集（去重、升序）。
func TestListNodeParticipatingTunnelsUnion(t *testing.T) {
	r := openCascadeRepo(t, "node-delete-preview.db")
	now := time.Now().UnixMilli()
	seedNodeDeleteTunnelNode(t, r, 1, "n1", now)
	seedNodeDeleteTunnelNode(t, r, 2, "n2", now)
	createRow(t, r, &model.Tunnel{ID: 5, Name: "t5", Type: 2, CreatedTime: now, UpdatedTime: now})
	createRow(t, r, &model.ChainTunnel{TunnelID: 5, ChainType: "1", NodeID: 1})
	createRow(t, r, &model.ChainTunnel{TunnelID: 5, ChainType: "3", NodeID: 2})
	createRow(t, r, &model.Tunnel{ID: 6, Name: "t6", Type: 1, CreatedTime: now, UpdatedTime: now})
	createRow(t, r, &model.ChainTunnel{TunnelID: 6, ChainType: "1", NodeID: 2})

	got, err := r.ListNodeParticipatingTunnels([]int64{1})
	if err != nil {
		t.Fatalf("preview [1]: %v", err)
	}
	if len(got) != 1 || got[0].ID != 5 || got[0].Name != "t5" {
		t.Fatalf("preview [1] = %v, want [{5 t5}]", got)
	}
	got, err = r.ListNodeParticipatingTunnels([]int64{1, 2})
	if err != nil {
		t.Fatalf("preview [1,2]: %v", err)
	}
	if len(got) != 2 || got[0].ID != 5 || got[1].ID != 6 {
		t.Fatalf("preview [1,2] = %v, want [{5 t5} {6 t6}]", got)
	}
	got, err = r.ListNodeParticipatingTunnels([]int64{999})
	if err != nil {
		t.Fatalf("preview [999]: %v", err)
	}
	if len(got) != 0 {
		t.Fatalf("preview [999] = %v, want empty", got)
	}
}
