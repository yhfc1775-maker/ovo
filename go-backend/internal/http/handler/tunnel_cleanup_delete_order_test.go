package handler

import (
	"go-backend/internal/store/repo"
	"go-backend/internal/ws"
	"testing"
)

// D-NEW-07 companion 回归：删隧道运行时必须先删服务、再删 chain，
// 与 rollbackTunnelRuntime 同口径。agent 侧 deleteChain 有服务引用
// 时拒绝删除，顺序反了会在节点上留孤儿 chains_<id>。假发送方记录
// 命令下发顺序，断言 DeleteService 在 DeleteChains 之前。
func TestTunnelCleanupDeletesServicesBeforeChains(t *testing.T) {
	r, err := repo.Open(t.TempDir() + "/cleanup-order.db")
	if err != nil {
		t.Fatal(err)
	}
	defer r.Close()
	h := New(r, "test")
	nodeChainService := seedWaveNode(t, r, "cleanup-order-both", "198.51.100.21")
	nodeChainOnly := seedWaveNode(t, r, "cleanup-order-chain", "198.51.100.22")
	nodeServiceOnly := seedWaveNode(t, r, "cleanup-order-service", "198.51.100.23")
	if err := r.DB().Exec(`INSERT INTO tunnel(id,name,type,flow,status,created_time,updated_time) VALUES(702,'cleanup-order',2,0,1,1,1)`).Error; err != nil {
		t.Fatal(err)
	}
	for _, row := range []struct {
		chainType int
		nodeID    int64
		inx       int
	}{
		{2, nodeChainService, 1},
		{1, nodeChainOnly, 2},
		{3, nodeServiceOnly, 3},
	} {
		if err := r.DB().Exec(`INSERT INTO chain_tunnel(tunnel_id,chain_type,node_id,inx) VALUES(702,?,?,?)`, row.chainType, row.nodeID, row.inx).Error; err != nil {
			t.Fatal(err)
		}
	}

	type sentCmd struct {
		nodeID int64
		cmd    string
	}
	var got []sentCmd
	h.nodeCommandSender = func(nodeID int64, commandType string, data interface{}, _, _ bool) (ws.CommandResult, error) {
		got = append(got, sentCmd{nodeID, commandType})
		return ws.CommandResult{}, nil
	}
	indexOf := func(nodeID int64, cmd string) int {
		for i, c := range got {
			if c.nodeID == nodeID && c.cmd == cmd {
				return i
			}
		}
		return -1
	}
	lastIndexOf := func(cmd string) int {
		for i := len(got) - 1; i >= 0; i-- {
			if got[i].cmd == cmd {
				return i
			}
		}
		return -1
	}
	firstIndexOf := func(cmd string) int {
		for i, c := range got {
			if c.cmd == cmd {
				return i
			}
		}
		return -1
	}

	// cleanupTunnelRuntime：ChainType 2 的节点上先 DeleteService 后 DeleteChains。
	// （ChainType 1 节点只发 DeleteChains、ChainType 3 只发 DeleteService，
	// 故按节点断言，不按全局首个命令断言。）
	if err := h.cleanupTunnelRuntime(702); err != nil {
		t.Fatalf("cleanupTunnelRuntime returned error: %v", err)
	}
	if svc, ch := indexOf(nodeChainService, "DeleteService"), indexOf(nodeChainService, "DeleteChains"); svc < 0 || ch < 0 || svc > ch {
		t.Fatalf("cleanupTunnelRuntime order wrong for chain+service node: commands=%v (want DeleteService before DeleteChains on node %d)", got, nodeChainService)
	}
	if len(got) != 4 {
		t.Fatalf("cleanupTunnelRuntime sent %d commands, want 4: %v", len(got), got)
	}

	// cleanupObsoleteTunnelRuntime：先循环删全部服务、再循环删全部 chain。
	oldRows := []chainNodeRecord{
		{ChainType: 2, NodeID: nodeChainService, Inx: 1},
		{ChainType: 1, NodeID: nodeChainOnly, Inx: 2},
		{ChainType: 3, NodeID: nodeServiceOnly, Inx: 3},
	}
	got = nil
	h.cleanupObsoleteTunnelRuntime(702, oldRows, nil)
	if svc, ch := lastIndexOf("DeleteService"), firstIndexOf("DeleteChains"); svc < 0 || ch < 0 || svc > ch {
		t.Fatalf("cleanupObsoleteTunnelRuntime order wrong: commands=%v (want all DeleteService before any DeleteChains)", got)
	}

	// rollbackTunnelRuntime 是正确口径的参照：同样先服务后 chain，锁住不回退。
	got = nil
	if err := h.rollbackTunnelRuntime([]int64{nodeChainService}, []int64{nodeChainService}, 702, "tls"); err != nil {
		t.Fatalf("rollbackTunnelRuntime returned error: %v", err)
	}
	if svc, ch := indexOf(nodeChainService, "DeleteService"), indexOf(nodeChainService, "DeleteChains"); svc < 0 || ch < 0 || svc > ch {
		t.Fatalf("rollbackTunnelRuntime order wrong: commands=%v (want DeleteService before DeleteChains)", got)
	}
}
