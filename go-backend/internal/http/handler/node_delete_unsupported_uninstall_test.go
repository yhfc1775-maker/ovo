package handler

import (
	"encoding/json"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"go-backend/internal/store/model"
	"go-backend/internal/ws"
)

// 本文件钉「不支持自动卸载」终局（nodeUninstallUnsupported）的
// 删除漏斗行为：旧版 agent 明确拒绝（「未知命令」）与节点离线
// 时，卸载步不再扣留记录——单删与批量都继续级联删除，回执带
// unsupported，登记随级联清除；在线受理（acked）仍保留记录
// （回归）。旧版 agent 在线拒绝只以单元测试为准（手头没有旧版
// 在线 agent 做真机验证）。

// stubNodeAgentChannelByNode 按节点 ID 分流在线判定与命令下发结
// 果，供混合批量用例使用。
func stubNodeAgentChannelByNode(t *testing.T, online map[int64]bool, sendErr map[int64]error) {
	t.Helper()
	origOnline, origSend := nodeAgentIsOnline, nodeAgentSendCommand
	nodeAgentIsOnline = func(h *Handler, nodeID int64) bool { return online[nodeID] }
	nodeAgentSendCommand = func(h *Handler, nodeID int64, cmdType string, data map[string]interface{}, timeout time.Duration) ([]string, error) {
		if cmdType != "UninstallAgent" {
			t.Errorf("unexpected command type %q", cmdType)
		}
		return nil, sendErr[nodeID]
	}
	t.Cleanup(func() {
		nodeAgentIsOnline, nodeAgentSendCommand = origOnline, origSend
	})
}

func postNodeBatchDelete(t *testing.T, h *Handler, body string) (int, map[string]interface{}) {
	t.Helper()
	req := httptest.NewRequest("POST", "/api/v1/node/batch-delete", strings.NewReader(body))
	rec := httptest.NewRecorder()
	h.nodeBatchDelete(rec, req)
	var resp struct {
		Code int                    `json:"code"`
		Data map[string]interface{} `json:"data"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &resp); err != nil {
		t.Fatalf("decode response %q: %v", rec.Body.String(), err)
	}
	return resp.Code, resp.Data
}

func assertNodeDeleted(t *testing.T, r interface {
	GetNodeByID(id int64) (*model.Node, error)
}, id int64) {
	t.Helper()
	if node, err := r.GetNodeByID(id); err != nil || node != nil {
		t.Fatalf("node %d record must be deleted: node=%v err=%v", id, node, err)
	}
}

func assertNodeRetained(t *testing.T, r interface {
	GetNodeByID(id int64) (*model.Node, error)
}, id int64) {
	t.Helper()
	if node, err := r.GetNodeByID(id); err != nil || node == nil {
		t.Fatalf("node %d record must be retained: node=%v err=%v", id, node, err)
	}
}

// 单删：在线旧版 agent 明确拒绝「未知命令」→ 记录删除、回执
// uninstall="unsupported"、告警点名手动卸载、登记不留。
func TestNodeDeleteUnsupportedOldAgentOnline(t *testing.T) {
	r := openUninstallHandlerRepo(t)
	h := New(r, "test-secret")
	node := seedUninstallNode(t, r, "old-online", "secret-old-online")
	stubNodeAgentChannel(t, true, &ws.CommandRejectedError{Message: "未知命令类型: UninstallAgent"})

	resp := postNodeDelete(t, h, `{"id":`+nodeIDStr(node.ID)+`,"uninstall":true}`)
	if resp.Data["uninstall"] != nodeUninstallUnsupported {
		t.Fatalf("uninstall = %v, want unsupported", resp.Data["uninstall"])
	}
	if !strings.Contains(resp.Warning, "手动卸载") {
		t.Fatalf("warning = %q, want it to name manual uninstall", resp.Warning)
	}
	assertNodeDeleted(t, r, node.ID)
	if row := pendingUninstallRow(t, r, node.ID); row != nil {
		t.Fatalf("pending uninstall row must be cleared with the record: %+v", row)
	}
}

// 单删：在线 agent 明确拒绝、但不是「未知命令」→ 仍是终局失败
// failed，记录保留（回归：只有旧版特征才算不支持）。
func TestNodeDeleteRejectNotUnknownCommandKeepsRecord(t *testing.T) {
	r := openUninstallHandlerRepo(t)
	h := New(r, "test-secret")
	node := seedUninstallNode(t, r, "reject-other", "secret-reject-other")
	stubNodeAgentChannel(t, true, &ws.CommandRejectedError{Message: "下载升级包失败: fixture"})

	resp := postNodeDelete(t, h, `{"id":`+nodeIDStr(node.ID)+`,"uninstall":true}`)
	if resp.Data["uninstall"] != nodeUninstallFailed {
		t.Fatalf("uninstall = %v, want failed", resp.Data["uninstall"])
	}
	if resp.Data["nodeDeleted"] != false {
		t.Fatalf("failed delete must not claim the record deleted: %v", resp.Data)
	}
	assertNodeRetained(t, r, node.ID)
	if row := pendingUninstallRow(t, r, node.ID); row == nil || row.State != nodeUninstallFailed {
		t.Fatalf("pending uninstall row = %+v, want failed registration", row)
	}
}

// 单删：已有 issued 登记、节点随后离线 → 同样 unsupported，记录
// 删除、旧登记随级联清除（不留孤儿行）。
func TestNodeDeleteUnsupportedOfflineWithPriorRegistration(t *testing.T) {
	r := openUninstallHandlerRepo(t)
	h := New(r, "test-secret")
	node := seedUninstallNode(t, r, "offline-prior", "secret-offline-prior")
	if err := r.UpsertNodePendingUninstall(node.ID, time.Now()); err != nil {
		t.Fatalf("upsert pending uninstall: %v", err)
	}
	stubNodeAgentChannel(t, false, nil)

	resp := postNodeDelete(t, h, `{"id":`+nodeIDStr(node.ID)+`,"uninstall":true}`)
	if resp.Data["uninstall"] != nodeUninstallUnsupported {
		t.Fatalf("uninstall = %v, want unsupported", resp.Data["uninstall"])
	}
	assertNodeDeleted(t, r, node.ID)
	if row := pendingUninstallRow(t, r, node.ID); row != nil {
		t.Fatalf("prior issued registration must be cleared with the record: %+v", row)
	}
}

// 单删回归：在线受理（acked）→ 记录保留，终局未到不删。
func TestNodeDeleteAckedKeepsRecord(t *testing.T) {
	r := openUninstallHandlerRepo(t)
	h := New(r, "test-secret")
	node := seedUninstallNode(t, r, "acked-node", "secret-acked")
	stubNodeAgentChannel(t, true, nil)

	resp := postNodeDelete(t, h, `{"id":`+nodeIDStr(node.ID)+`,"uninstall":true}`)
	if resp.Data["uninstall"] != nodeUninstallAcked {
		t.Fatalf("uninstall = %v, want acked", resp.Data["uninstall"])
	}
	if resp.Data["nodeDeleted"] != false {
		t.Fatalf("acked delete must not claim the record deleted: %v", resp.Data)
	}
	assertNodeRetained(t, r, node.ID)
	if row := pendingUninstallRow(t, r, node.ID); row == nil || row.State != nodeUninstallAcked {
		t.Fatalf("pending uninstall row = %+v, want acked registration", row)
	}
}

// 批量混合：离线（unsupported）＋在线受理（acked，保留）＋在线
// 旧版拒绝（unsupported）→ success=2、pending=1、
// uninstallUnsupportedCount=2、uninstallAckedCount=1；两条
// unsupported 的记录删除且登记清除，acked 的记录与登记保留。
func TestNodeBatchDeleteUnsupportedMixed(t *testing.T) {
	r := openUninstallHandlerRepo(t)
	h := New(r, "test-secret")

	offlineNode := seedUninstallNode(t, r, "mix-offline", "secret-mix-offline")
	ackedNode := seedUninstallNode(t, r, "mix-acked", "secret-mix-acked")
	oldNode := seedUninstallNode(t, r, "mix-old", "secret-mix-old")
	stubNodeAgentChannelByNode(t,
		map[int64]bool{offlineNode.ID: false, ackedNode.ID: true, oldNode.ID: true},
		map[int64]error{
			ackedNode.ID: nil,
			oldNode.ID:   &ws.CommandRejectedError{Message: "未知命令类型: UninstallAgent"},
		})

	body := `{"ids":[` + nodeIDStr(offlineNode.ID) + `,` + nodeIDStr(ackedNode.ID) + `,` + nodeIDStr(oldNode.ID) + `],"uninstall":true}`
	code, data := postNodeBatchDelete(t, h, body)
	if code != 0 {
		t.Fatalf("batch delete failed: %v", data)
	}
	if data["successCount"] != float64(2) {
		t.Fatalf("successCount = %v, want 2", data["successCount"])
	}
	if data["pendingCount"] != float64(1) {
		t.Fatalf("pendingCount = %v, want 1 (acked only)", data["pendingCount"])
	}
	if data["uninstallUnsupportedCount"] != float64(2) {
		t.Fatalf("uninstallUnsupportedCount = %v, want 2", data["uninstallUnsupportedCount"])
	}
	if data["uninstallAckedCount"] != float64(1) {
		t.Fatalf("uninstallAckedCount = %v, want 1", data["uninstallAckedCount"])
	}
	if warns, ok := data["uninstallWarnings"].([]interface{}); !ok || len(warns) != 2 {
		t.Fatalf("uninstallWarnings = %v, want 2 unsupported warnings", data["uninstallWarnings"])
	}
	assertNodeDeleted(t, r, offlineNode.ID)
	assertNodeDeleted(t, r, oldNode.ID)
	assertNodeRetained(t, r, ackedNode.ID)
	for _, id := range []int64{offlineNode.ID, oldNode.ID} {
		if row := pendingUninstallRow(t, r, id); row != nil {
			t.Fatalf("node %d pending uninstall row must be cleared with the record: %+v", id, row)
		}
	}
	if row := pendingUninstallRow(t, r, ackedNode.ID); row == nil || row.State != nodeUninstallAcked {
		t.Fatalf("acked node pending uninstall row = %+v, want acked registration", row)
	}
}
