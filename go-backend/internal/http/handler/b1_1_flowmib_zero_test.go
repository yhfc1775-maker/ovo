package handler

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"testing"

	"go-backend/internal/store/repo"
)

// B1-1（2.1.38 全量审计，P2）：只传 flowMiB=0 就静默改写流量上限——
// 三个部分更新入口把 GB 值偷换成 parseTrafficLimit 的缺省值：
// userUpdate（缺省 100 GB）、userTunnelUpdate 与 userTunnelAssign /
// upsertUserTunnelDB（缺省 0 = 不限额，等于静默解除隧道授权上限）。
// 修复口径：未传 flow 且 flowMiB==0 时视为「未提供限额」，保持现值
// （新建授权行走用户默认回填）；显式传 flow（含 0=不限额）或
// flowMiB>0 仍照常生效（R9 的 0=不限额语义不变）。

type b11Fixture struct {
	h *Handler
	r *repo.Repository
}

func seedB11Fixture(t *testing.T) *b11Fixture {
	t.Helper()
	r, err := repo.Open(filepath.Join(t.TempDir(), "b11.db"))
	if err != nil {
		t.Fatalf("open repo: %v", err)
	}
	t.Cleanup(func() { _ = r.Close() })
	stmts := []string{
		`INSERT INTO user(id, user, pwd, role_id, exp_time, flow, flow_mib, in_flow, out_flow, flow_reset_time, num, created_time, updated_time, status) VALUES(2, 'b11-user', 'pwd', 1, 0, 50, 300, 0, 0, 1, 10, 1000, 1000, 1)`,
		`INSERT INTO tunnel(id, name, traffic_ratio, type, protocol, flow, created_time, updated_time, status, in_ip, inx) VALUES(1, 'b11-t-one', 1, 1, 'tls', 1, 1000, 1000, 1, NULL, 0)`,
		`INSERT INTO tunnel(id, name, traffic_ratio, type, protocol, flow, created_time, updated_time, status, in_ip, inx) VALUES(2, 'b11-t-two', 1, 1, 'tls', 1, 1000, 1000, 1, NULL, 0)`,
		`INSERT INTO user_tunnel(id, user_id, tunnel_id, num, flow, flow_mib, in_flow, out_flow, flow_reset_time, exp_time, status) VALUES(10, 2, 1, 10, 50, 512, 0, 0, 5, 0, 1)`,
	}
	for _, s := range stmts {
		if err := r.DB().Exec(s).Error; err != nil {
			t.Fatalf("seed: %v (%s)", err, s)
		}
	}
	return &b11Fixture{h: New(r, "test-secret"), r: r}
}

func (f *b11Fixture) post(t *testing.T, fn func(http.ResponseWriter, *http.Request), body map[string]interface{}) int {
	t.Helper()
	raw, err := json.Marshal(body)
	if err != nil {
		t.Fatalf("marshal: %v", err)
	}
	req := httptest.NewRequest(http.MethodPost, "/api/v1/test", bytes.NewReader(raw))
	res := httptest.NewRecorder()
	fn(res, req)
	var payload struct {
		Code int `json:"code"`
	}
	if err := json.Unmarshal(res.Body.Bytes(), &payload); err != nil {
		t.Fatalf("decode response: %v; body=%s", err, res.Body.String())
	}
	return payload.Code
}

func (f *b11Fixture) userFlow(t *testing.T) (int64, int64) {
	t.Helper()
	u, err := f.r.GetUserByID(2)
	if err != nil || u == nil {
		t.Fatalf("get user 2: %v / %v", u, err)
	}
	return u.Flow, u.FlowMiB
}

func (f *b11Fixture) utFlow(t *testing.T, id int64) (int64, int64) {
	t.Helper()
	row, err := f.r.GetUserTunnelByID(id)
	if err != nil || row == nil {
		t.Fatalf("get user_tunnel %d: %v / %v", id, row, err)
	}
	return row.Flow, row.FlowMiB
}

// 腿 1：userUpdate 只传 flowMiB=0 时用户上限保持 50 GB / 300 MiB，
// 不得被改写成缺省 100 GB；隧道授权行也不得被传播覆写（5→50 尚可，
// 512 必须保持——裸 0 不得把用户旧 flowMiB 覆写到隧道行）。
func TestB11UserUpdateBareFlowMiBZeroKeepsCap(t *testing.T) {
	f := seedB11Fixture(t)
	if code := f.post(t, f.h.userUpdate, map[string]interface{}{
		"id": 2, "user": "b11-user", "flowMiB": 0,
	}); code != 0 {
		t.Fatalf("userUpdate flowMiB=0 rejected, want success code 0, got %d", code)
	}
	if flow, flowMiB := f.userFlow(t); flow != 50 || flowMiB != 300 {
		t.Fatalf("user cap rewritten by bare flowMiB=0: got flow=%d flowMiB=%d, want 50/300", flow, flowMiB)
	}
	if flow, flowMiB := f.utFlow(t, 10); flow != 50 || flowMiB != 512 {
		t.Fatalf("tunnel grant rewritten by bare flowMiB=0 propagation: got flow=%d flowMiB=%d, want 50/512", flow, flowMiB)
	}
}

// 腿 1 正向对照：显式传 flow 仍生效（含 flow=0 不限额），
// flowMiB>0 单独传仍按 MiB 换算 GB。
func TestB11UserUpdateExplicitFlowStillWorks(t *testing.T) {
	f := seedB11Fixture(t)
	if code := f.post(t, f.h.userUpdate, map[string]interface{}{
		"id": 2, "user": "b11-user", "flow": 80, "flowMiB": 0,
	}); code != 0 {
		t.Fatalf("userUpdate flow=80 rejected, want success, got code %d", code)
	}
	if flow, flowMiB := f.userFlow(t); flow != 80 || flowMiB != 0 {
		t.Fatalf("explicit flow=80 not applied: got flow=%d flowMiB=%d, want 80/0", flow, flowMiB)
	}
	if code := f.post(t, f.h.userUpdate, map[string]interface{}{
		"id": 2, "user": "b11-user", "flow": 0,
	}); code != 0 {
		t.Fatalf("userUpdate flow=0 rejected, want success (0 = unlimited), got code %d", code)
	}
	if flow, _ := f.userFlow(t); flow != 0 {
		t.Fatalf("explicit flow=0 not applied: got flow=%d, want 0 (unlimited)", flow)
	}
}

func TestB11UserUpdateFlowMiBPositiveAlone(t *testing.T) {
	f := seedB11Fixture(t)
	if code := f.post(t, f.h.userUpdate, map[string]interface{}{
		"id": 2, "user": "b11-user", "flowMiB": 500,
	}); code != 0 {
		t.Fatalf("userUpdate flowMiB=500 rejected, want success, got code %d", code)
	}
	if flow, flowMiB := f.userFlow(t); flow != 1 || flowMiB != 500 {
		t.Fatalf("flowMiB=500 alone not applied: got flow=%d flowMiB=%d, want 1/500", flow, flowMiB)
	}
}

// 腿 2：userTunnelUpdate 只传 flowMiB=0 时授权上限保持 50 GB / 512 MiB，
// 不得被清成 0=不限额。
func TestB11UserTunnelUpdateBareFlowMiBZeroKeepsCap(t *testing.T) {
	f := seedB11Fixture(t)
	if code := f.post(t, f.h.userTunnelUpdate, map[string]interface{}{
		"id": 10, "flowMiB": 0,
	}); code != 0 {
		t.Fatalf("userTunnelUpdate flowMiB=0 rejected, want success code 0, got %d", code)
	}
	if flow, flowMiB := f.utFlow(t, 10); flow != 50 || flowMiB != 512 {
		t.Fatalf("tunnel cap rewritten by bare flowMiB=0: got flow=%d flowMiB=%d, want 50/512", flow, flowMiB)
	}
}

// 腿 2 正向对照：显式传 flow=0 仍是合法的「不限额」，flow=7 照常落库。
func TestB11UserTunnelUpdateExplicitFlowStillWorks(t *testing.T) {
	f := seedB11Fixture(t)
	if code := f.post(t, f.h.userTunnelUpdate, map[string]interface{}{
		"id": 10, "flow": 0,
	}); code != 0 {
		t.Fatalf("userTunnelUpdate flow=0 rejected, want success (0 = unlimited), got code %d", code)
	}
	if flow, _ := f.utFlow(t, 10); flow != 0 {
		t.Fatalf("explicit flow=0 not applied: got flow=%d, want 0 (unlimited)", flow)
	}
	if code := f.post(t, f.h.userTunnelUpdate, map[string]interface{}{
		"id": 10, "flow": 7,
	}); code != 0 {
		t.Fatalf("userTunnelUpdate flow=7 rejected, want success, got code %d", code)
	}
	if flow, _ := f.utFlow(t, 10); flow != 7 {
		t.Fatalf("explicit flow=7 not applied: got flow=%d, want 7", flow)
	}
}

// 腿 3a：userTunnelAssign 新建行只传 flowMiB=0 时走用户默认回填
// （50 GB / 300 MiB），不得直接落 0=不限额。
func TestB11UserTunnelAssignBareFlowMiBZeroUsesUserDefault(t *testing.T) {
	f := seedB11Fixture(t)
	if code := f.post(t, f.h.userTunnelAssign, map[string]interface{}{
		"userId": 2, "tunnelId": 2, "flowMiB": 0,
	}); code != 0 {
		t.Fatalf("userTunnelAssign flowMiB=0 rejected, want success code 0, got %d", code)
	}
	var flow, flowMiB int64
	if err := f.r.DB().Raw(`SELECT flow, flow_mib FROM user_tunnel WHERE user_id = 2 AND tunnel_id = 2`).Row().Scan(&flow, &flowMiB); err != nil {
		t.Fatalf("read assigned row: %v", err)
	}
	if flow != 50 || flowMiB != 300 {
		t.Fatalf("new grant from bare flowMiB=0: got flow=%d flowMiB=%d, want user default 50/300", flow, flowMiB)
	}
}

// 腿 3b：userTunnelAssign 已有行只传 flowMiB=0 时保持现值 50/512，
// 不得被清成 0=不限额。
func TestB11UserTunnelAssignBareFlowMiBZeroKeepsExisting(t *testing.T) {
	f := seedB11Fixture(t)
	if code := f.post(t, f.h.userTunnelAssign, map[string]interface{}{
		"userId": 2, "tunnelId": 1, "flowMiB": 0,
	}); code != 0 {
		t.Fatalf("userTunnelAssign flowMiB=0 rejected, want success code 0, got %d", code)
	}
	if flow, flowMiB := f.utFlow(t, 10); flow != 50 || flowMiB != 512 {
		t.Fatalf("existing grant rewritten by bare flowMiB=0: got flow=%d flowMiB=%d, want 50/512", flow, flowMiB)
	}
}

// 腿 3 正向对照：显式传 flow=0 的新建授权仍是合法的「不限额」。
func TestB11UserTunnelAssignExplicitFlowZeroStillUnlimited(t *testing.T) {
	f := seedB11Fixture(t)
	if code := f.post(t, f.h.userTunnelAssign, map[string]interface{}{
		"userId": 2, "tunnelId": 2, "flow": 0,
	}); code != 0 {
		t.Fatalf("userTunnelAssign flow=0 rejected, want success (0 = unlimited), got code %d", code)
	}
	var flow int64
	if err := f.r.DB().Raw(`SELECT flow FROM user_tunnel WHERE user_id = 2 AND tunnel_id = 2`).Row().Scan(&flow); err != nil {
		t.Fatalf("read assigned row: %v", err)
	}
	if flow != 0 {
		t.Fatalf("explicit flow=0 not applied: got flow=%d, want 0 (unlimited)", flow)
	}
}
