package handler

import (
	"strings"
	"testing"
	"time"

	"go-backend/internal/store/model"
	"go-backend/internal/store/repo"
)

// FLMX-35-GATE: 2.1.35 及更早的 agent 把 /etc/flmx_agent 误判为
// 自管理安装，面板升级走 setsid 自重启分支，脚本在 mv 新二进制
// 前被 systemd 的 cgroup 清理杀掉，节点离线（2.1.35→2.1.37 生产
// 事故）。flmx 布局节点在修复版（minSafeAgentVersionForFlmxLayout）
// 之前绝不能走面板升级，只能先用 install.sh 一次性迁移布局到
// /etc/ovo_agent。门在下发之前：flmx 布局与版本低于修复版时拦截；
// 布局未知（老 agent 不报布局）与 flmx 同口径 fail-closed——
// 未知布局无法与 flmx 区分，放行就可能把一台 flmx 节点杀死，
// 只有版本已达修复版时才放行（其重启脚本已是修好的，与布局无关）。

func TestCheckAgentUpgradeFlmxLayoutSafe(t *testing.T) {
	cases := []struct {
		name    string
		layout  string
		version string
		wantErr string // 空串 = 放行
	}{
		{"flmx + 2.1.35 is refused", model.AgentLayoutFlmx, "2.1.35", "install.sh"},
		{"flmx + 2.1.35 fullVersion is refused", model.AgentLayoutFlmx, "2.1.35 (debian/amd64)", "install.sh"},
		{"flmx + 2.1.37 is refused", model.AgentLayoutFlmx, "2.1.37", "install.sh"},
		{"flmx + fixed version is allowed", model.AgentLayoutFlmx, minSafeAgentVersionForFlmxLayout, ""},
		{"flmx + newer version is allowed", model.AgentLayoutFlmx, "2.1.39", ""},
		{"ovo + 2.1.35 is allowed", model.AgentLayoutOvo, "2.1.35", ""},
		{"flux + 2.1.35 is allowed", model.AgentLayoutFlux, "2.1.35", ""},
		{"unknown layout + 2.1.35 is refused", "", "2.1.35", "install.sh"},
		{"unknown layout + 2.1.37 is refused", "", "2.1.37", "install.sh"},
		{"unknown layout + fixed version is allowed", "", minSafeAgentVersionForFlmxLayout, ""},
		{"unknown layout + newer version is allowed", "", "2.1.39", ""},
		{"unknown layout + unreported version fails closed", "", "", "install.sh"},
		{"unknown layout + unparsable version fails closed", "", "banana", "install.sh"},
		{"flmx + missing version fails closed", model.AgentLayoutFlmx, "", "install.sh"},
		{"flmx + unparsable version fails closed", model.AgentLayoutFlmx, "banana", "install.sh"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			err := checkAgentUpgradeFlmxLayoutSafe(c.layout, c.version)
			if c.wantErr == "" {
				if err != nil {
					t.Fatalf("layout %q version %q must be allowed, got %v", c.layout, c.version, err)
				}
				return
			}
			if err == nil || !strings.Contains(err.Error(), c.wantErr) {
				t.Fatalf("layout %q version %q must be refused naming the migration, got %v", c.layout, c.version, err)
			}
			if !strings.Contains(err.Error(), "/etc/ovo_agent") {
				t.Fatalf("refusal must name the /etc/ovo_agent migration target, got %v", err)
			}
		})
	}
}

// 门必须接在下发之前：flmx + 2.1.35 节点点升级时，回执必须是迁
// 移原因，而不是派发失败（派发失败意味着门没拦住、节点已死）。
// 未知布局 + 2.1.35 同口径拒绝（老 agent 不报布局，无法与 flmx
// 区分）。ovo / flux + 2.1.35、flmx + 修复版、未知布局 + 修复版
// 必须走到派发（离线节点派发失败可以，但失败原因不得是这道门）。
func TestFlmxLayoutGateBeforeDispatch(t *testing.T) {
	t.Setenv("OVO_VERSION", "2.1.39")
	r, err := repo.Open(t.TempDir() + "/flmx-gate.db")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = r.Close() })
	h := New(r, "test-secret")
	now := time.Now().UnixMilli()
	insertNode := func(name, layout, version string) int64 {
		if err := r.DB().Exec(`INSERT INTO node(name, secret, server_ip, port, created_time, status, version, agent_layout) VALUES(?, 'sflmx', '198.51.100.42', '1000-2000', ?, 1, ?, ?)`, name, now, version, layout).Error; err != nil {
			t.Fatal(err)
		}
		return mustLastInsertID(t, r, "node")
	}
	flmxOld := insertNode("flmx-old", model.AgentLayoutFlmx, "2.1.35")
	flmxFixed := insertNode("flmx-fixed", model.AgentLayoutFlmx, minSafeAgentVersionForFlmxLayout)
	ovoOld := insertNode("ovo-old", model.AgentLayoutOvo, "2.1.35")
	fluxOld := insertNode("flux-old", model.AgentLayoutFlux, "2.1.35")
	unknownOld := insertNode("unknown-old", "", "2.1.35")
	unknownFixed := insertNode("unknown-fixed", "", minSafeAgentVersionForFlmxLayout)

	// flmx + 2.1.35：拒绝下发，文案点名 install.sh 迁移。
	out := decodeCode(t, postJSONToHandler(t, h.nodeUpgrade, map[string]interface{}{"id": flmxOld, "version": "2.1.39"}).Body.String())
	if out.Code == 0 || !strings.Contains(out.Msg, "install.sh") || !strings.Contains(out.Msg, "/etc/ovo_agent") {
		t.Fatalf("flmx + 2.1.35 must be refused with the migration message, got code=%d msg=%q", out.Code, out.Msg)
	}

	// 未知布局 + 2.1.35：同口径拒绝下发，文案点名 install.sh 迁移。
	out = decodeCode(t, postJSONToHandler(t, h.nodeUpgrade, map[string]interface{}{"id": unknownOld, "version": "2.1.39"}).Body.String())
	if out.Code == 0 || !strings.Contains(out.Msg, "install.sh") || !strings.Contains(out.Msg, "/etc/ovo_agent") {
		t.Fatalf("unknown layout + 2.1.35 must be refused with the migration message, got code=%d msg=%q", out.Code, out.Msg)
	}

	// 其余四者：门必须放行——离线节点派发失败可以，但失败原因
	// 不得是这道门。
	for name, id := range map[string]int64{"flmx+fixed": flmxFixed, "ovo+2.1.35": ovoOld, "flux+2.1.35": fluxOld, "unknown+fixed": unknownFixed} {
		out := decodeCode(t, postJSONToHandler(t, h.nodeUpgrade, map[string]interface{}{"id": id, "version": "2.1.39"}).Body.String())
		if strings.Contains(out.Msg, "install.sh") || strings.Contains(out.Msg, "flmx 安装布局") {
			t.Fatalf("%s must pass the flmx gate, got code=%d msg=%q", name, out.Code, out.Msg)
		}
	}

	// 批量入口同口径：flmx + 2.1.35 与未知布局 + 2.1.35 逐条跳过
	// 并点名迁移，其余照常。
	rec := postJSONToHandler(t, h.nodeBatchUpgrade, map[string]interface{}{"ids": []int64{flmxOld, unknownOld, ovoOld}, "version": "2.1.39"})
	body := rec.Body.String()
	if !strings.Contains(body, "install.sh") {
		t.Fatalf("batch upgrade must refuse the flmx + 2.1.35 and unknown layout + 2.1.35 nodes with the migration message, got body=%s", body)
	}
}

// B1-2：回退与升级走同一 agent 自重启换版路径，执行方是当前运
// 行的 agent——2.1.35 flmx 布局节点点回退同样会被重启脚本杀死
// （2026-11-30 事故）。回退入口必须与升级同口径过
// checkAgentUpgradeFlmxLayoutSafe：flmx + 修复前版本、未知布局
// + 修复前版本、版本缺失/不可上报一律拒绝下发并点名 install.sh
// 迁移；ovo / flux 布局任意版本、flmx / 未知布局 + 修复版必须
// 走到派发（离线节点派发失败可以，但失败原因不得是这道门）。
func TestFlmxLayoutGateOnRollback(t *testing.T) {
	r, err := repo.Open(t.TempDir() + "/flmx-gate-rollback.db")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = r.Close() })
	h := New(r, "test-secret")
	now := time.Now().UnixMilli()
	insertNode := func(name, layout, version string) int64 {
		if err := r.DB().Exec(`INSERT INTO node(name, secret, server_ip, port, created_time, status, version, agent_layout) VALUES(?, 'sflmx', '198.51.100.42', '1000-2000', ?, 1, ?, ?)`, name, now, version, layout).Error; err != nil {
			t.Fatal(err)
		}
		return mustLastInsertID(t, r, "node")
	}
	insertNodeNullVersion := func(name, layout string) int64 {
		if err := r.DB().Exec(`INSERT INTO node(name, secret, server_ip, port, created_time, status, version, agent_layout) VALUES(?, 'sflmx', '198.51.100.42', '1000-2000', ?, 1, NULL, ?)`, name, now, layout).Error; err != nil {
			t.Fatal(err)
		}
		return mustLastInsertID(t, r, "node")
	}
	flmxOld := insertNode("rb-flmx-old", model.AgentLayoutFlmx, "2.1.35")
	flmxFixed := insertNode("rb-flmx-fixed", model.AgentLayoutFlmx, minSafeAgentVersionForFlmxLayout)
	flmxNoVersion := insertNode("rb-flmx-nover", model.AgentLayoutFlmx, "")
	ovoOld := insertNode("rb-ovo-old", model.AgentLayoutOvo, "2.1.35")
	fluxOld := insertNode("rb-flux-old", model.AgentLayoutFlux, "2.1.35")
	unknownOld := insertNode("rb-unknown-old", "", "2.1.35")
	unknownFixed := insertNode("rb-unknown-fixed", "", minSafeAgentVersionForFlmxLayout)
	unknownNoVersion := insertNode("rb-unknown-nover", "", "")
	unknownNullVersion := insertNodeNullVersion("rb-unknown-nullver", "")

	// 被拒腿：回执必须是迁移原因，而不是派发失败（派发失败意味
	// 着门没拦住、节点已死）。
	for name, id := range map[string]int64{
		"flmx + 2.1.35":             flmxOld,
		"flmx + missing version":    flmxNoVersion,
		"unknown + 2.1.35":          unknownOld,
		"unknown + missing version": unknownNoVersion,
		"unknown + NULL version":    unknownNullVersion,
	} {
		out := decodeCode(t, postJSONToHandler(t, h.nodeRollback, map[string]interface{}{"id": id}).Body.String())
		if out.Code == 0 || !strings.Contains(out.Msg, "install.sh") || !strings.Contains(out.Msg, "/etc/ovo_agent") {
			t.Fatalf("%s rollback must be refused with the migration message, got code=%d msg=%q", name, out.Code, out.Msg)
		}
	}

	// 放行腿：门必须放行——离线节点派发失败可以，但失败原因不
	// 得是这道门。
	for name, id := range map[string]int64{"flmx+fixed": flmxFixed, "ovo+2.1.35": ovoOld, "flux+2.1.35": fluxOld, "unknown+fixed": unknownFixed} {
		out := decodeCode(t, postJSONToHandler(t, h.nodeRollback, map[string]interface{}{"id": id}).Body.String())
		if strings.Contains(out.Msg, "install.sh") || strings.Contains(out.Msg, "flmx 安装布局") {
			t.Fatalf("%s rollback must pass the flmx gate, got code=%d msg=%q", name, out.Code, out.Msg)
		}
	}
}
