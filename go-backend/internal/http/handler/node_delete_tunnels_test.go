package handler

import (
	"encoding/json"
	"net/http/httptest"
	"testing"
	"time"

	"go-backend/internal/store/model"
	"go-backend/internal/store/repo"
)

// 删节点连带删其参与的全部隧道（用户 2026-11-30 决定）：预览接口
// 列出参与隧道、单删/批量删回执点名被删隧道、DB 佐证整条隧道删除。

type nodeDeleteTunnelsEnvelope struct {
	Code int `json:"code"`
	Data struct {
		DeletedTunnels []struct {
			ID   int64  `json:"id"`
			Name string `json:"name"`
		} `json:"deletedTunnels"`
		DeletedTunnelCount int `json:"deletedTunnelCount"`
	} `json:"data"`
}

func seedDeleteTunnelsNodes(t *testing.T, r *repo.Repository) (int64, int64) {
	t.Helper()
	n1 := seedRelayTargetNode(t, r, "del-tun-n1", "198.51.100.1")
	n2 := seedRelayTargetNode(t, r, "del-tun-n2", "198.51.100.2")
	now := time.Now().UnixMilli()
	mustCreate := func(row interface{}) {
		t.Helper()
		if err := r.DB().Create(row).Error; err != nil {
			t.Fatalf("seed %T: %v", row, err)
		}
	}
	// 隧道 5：入口 n1、出口 n2（两腿两个节点）。
	mustCreate(&model.Tunnel{ID: 5, Name: "t5", Type: 2, CreatedTime: now, UpdatedTime: now})
	mustCreate(&model.ChainTunnel{TunnelID: 5, ChainType: "1", NodeID: n1})
	mustCreate(&model.ChainTunnel{TunnelID: 5, ChainType: "3", NodeID: n2})
	mustCreate(&model.Forward{ID: 51, UserID: 7, UserName: "u", Name: "f51", TunnelID: 5, RemoteAddr: "203.0.113.1:80", Status: 1, CreatedTime: now, UpdatedTime: now})
	mustCreate(&model.ForwardPort{ForwardID: 51, NodeID: n1, Port: 20001})
	mustCreate(&model.ForwardPort{ForwardID: 51, NodeID: n2, Port: 20002})
	// 隧道 6：只属于 n2。
	mustCreate(&model.Tunnel{ID: 6, Name: "t6", Type: 2, CreatedTime: now, UpdatedTime: now})
	mustCreate(&model.ChainTunnel{TunnelID: 6, ChainType: "1", NodeID: n2})
	mustCreate(&model.ChainTunnel{TunnelID: 6, ChainType: "3", NodeID: n2})
	return n1, n2
}

func TestNodeDeletePreviewListsParticipatingTunnels(t *testing.T) {
	r, err := repo.Open(t.TempDir() + "/node-delete-preview.db")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = r.Close() })
	h := New(r, "test-secret")
	n1, n2 := seedDeleteTunnelsNodes(t, r)

	call := func(body map[string]interface{}) nodeDeleteTunnelsEnvelope {
		t.Helper()
		res := httptest.NewRecorder()
		h.nodeDeletePreview(res, newAuthenticatedJSONRequest(t, body))
		var env nodeDeleteTunnelsEnvelope
		if err := json.Unmarshal(res.Body.Bytes(), &env); err != nil {
			t.Fatalf("decode preview: %v body=%s", err, res.Body.String())
		}
		if env.Code != 0 {
			t.Fatalf("preview must succeed, body=%s", res.Body.String())
		}
		return env
	}

	env := call(map[string]interface{}{"id": n1})
	if env.Data.DeletedTunnelCount != 1 || len(env.Data.DeletedTunnels) != 1 || env.Data.DeletedTunnels[0].ID != 5 || env.Data.DeletedTunnels[0].Name != "t5" {
		t.Fatalf("preview single = %+v, want [{5 t5}]", env.Data)
	}
	env = call(map[string]interface{}{"ids": []int64{n1, n2}})
	if env.Data.DeletedTunnelCount != 2 || len(env.Data.DeletedTunnels) != 2 || env.Data.DeletedTunnels[0].ID != 5 || env.Data.DeletedTunnels[1].ID != 6 {
		t.Fatalf("preview batch = %+v, want [{5 t5} {6 t6}]", env.Data)
	}
}

func TestNodeDeleteHTTPListsDeletedTunnels(t *testing.T) {
	r := openUninstallHandlerRepo(t)
	h := New(r, "test-secret")
	stubNodeAgentChannel(t, false, nil)
	n1, n2 := seedDeleteTunnelsNodes(t, r)

	resp := postNodeDelete(t, h, `{"id":`+nodeIDStr(n1)+`}`)
	raw, ok := resp.Data["deletedTunnels"]
	if !ok {
		t.Fatalf("single delete receipt must carry deletedTunnels: %v", resp.Data)
	}
	items, ok := raw.([]interface{})
	if !ok || len(items) != 1 {
		t.Fatalf("deletedTunnels = %v, want one entry", raw)
	}
	entry, ok := items[0].(map[string]interface{})
	if !ok || int64(entry["id"].(float64)) != 5 || entry["name"] != "t5" {
		t.Fatalf("deletedTunnels[0] = %v, want {id:5 name:t5}", items[0])
	}
	if resp.Data["deletedTunnelCount"] != float64(1) {
		t.Fatalf("deletedTunnelCount = %v, want 1", resp.Data["deletedTunnelCount"])
	}
	var n int64
	if err := r.DB().Table("tunnel").Where("id = ?", 5).Count(&n).Error; err != nil || n != 0 {
		t.Fatalf("shared tunnel 5 must be deleted, count=%d err=%v", n, err)
	}
	if err := r.DB().Table("chain_tunnel").Where("tunnel_id = ?", 5).Count(&n).Error; err != nil || n != 0 {
		t.Fatalf("node-2 leg of tunnel 5 must be deleted, left=%d err=%v", n, err)
	}
	if err := r.DB().Table("node").Where("id = ?", n2).Count(&n).Error; err != nil || n != 1 {
		t.Fatalf("node 2 record must survive, count=%d err=%v", n, err)
	}
	// 隧道 6 只属于节点 2，必须保留。
	if err := r.DB().Table("tunnel").Where("id = ?", 6).Count(&n).Error; err != nil || n != 1 {
		t.Fatalf("tunnel 6 (node 2 only) must survive, count=%d err=%v", n, err)
	}
}

func TestNodeBatchDeleteAggregatesDeletedTunnels(t *testing.T) {
	r, err := repo.Open(t.TempDir() + "/node-batch-delete-tunnels.db")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = r.Close() })
	h := New(r, "test-secret")
	n1, n2 := seedDeleteTunnelsNodes(t, r)

	res := httptest.NewRecorder()
	h.nodeBatchDelete(res, newAuthenticatedJSONRequest(t, map[string]interface{}{"ids": []int64{n1, n2}}))
	// 批量信封另含 successCount/failCount，此处只断言隧道聚合字段。
	var batchEnv struct {
		Code int `json:"code"`
		Data struct {
			SuccessCount       int `json:"successCount"`
			FailCount          int `json:"failCount"`
			DeletedTunnelCount int `json:"deletedTunnelCount"`
			DeletedTunnels     []struct {
				ID   int64  `json:"id"`
				Name string `json:"name"`
			} `json:"deletedTunnels"`
		} `json:"data"`
	}
	if err := json.Unmarshal(res.Body.Bytes(), &batchEnv); err != nil {
		t.Fatalf("decode batch delete: %v body=%s", err, res.Body.String())
	}
	if batchEnv.Code != 0 || batchEnv.Data.SuccessCount != 2 || batchEnv.Data.FailCount != 0 {
		t.Fatalf("batch delete must succeed x2, body=%s", res.Body.String())
	}
	if batchEnv.Data.DeletedTunnelCount != 2 || len(batchEnv.Data.DeletedTunnels) != 2 ||
		batchEnv.Data.DeletedTunnels[0].ID != 5 || batchEnv.Data.DeletedTunnels[1].ID != 6 {
		t.Fatalf("batch deletedTunnels = %+v, want [{5 t5} {6 t6}]", batchEnv.Data)
	}
	var n int64
	if err := r.DB().Table("tunnel").Where("id IN ?", []int64{5, 6}).Count(&n).Error; err != nil || n != 0 {
		t.Fatalf("both tunnels must be deleted, left=%d err=%v", n, err)
	}
}
