package handler

import (
	"bytes"
	"encoding/json"
	"fmt"
	"log"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"go-backend/internal/kernel"
	"go-backend/internal/security"
	"go-backend/internal/store/model"
	"go-backend/internal/store/repo"
)

// C-REA1-01（复审 1）：443 端口复用面 5 处严格版批量读——节点上一行
// 入站密钥解不开，复用的查看、保存、下发全堵死，列表页整页打不开。
// 本文件钉住修复后的行为：5 处只消费 SNI/端口等明文字段，切原始行
// 后坏行不再堵死任何一面；存量 JSON 损坏的行跳过并在日志里点名。

// cRea101Fixture 是一行坏密钥入站 + 一行好入站：坏行用密钥 A 落库
// 后换密钥 B（与 cNew01Setup 同手法）；好行在密钥 B 下落库。两行
// 均为 Reality + SNI，均在 443 上，复用视图/下发本应同时路由它俩。
type cRea101Fixture struct {
	h       *Handler
	r       *repo.Repository
	nodeID  int64
	badID   int64
	goodID  int64
	badSNI  string
	goodSNI string
}

func cRea101Setup(t *testing.T) *cRea101Fixture {
	t.Helper()
	r, err := repo.Open(t.TempDir() + "/c-rea1-01.db")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = r.Close() })
	ca, err := security.NewAESCrypto("c-rea1-01-test-key-a-0123456789abcdef")
	if err != nil {
		t.Fatal(err)
	}
	r.SetInboundSecretCrypto(ca)
	h := New(r, "unit-test-secret")
	now := time.Now().UnixMilli()
	nodeID := seedRelayTargetNode(t, r, "crea101-node", "198.51.100.41")
	k := seedChainKernel(t, r, nodeID, kernel.TypeXray)
	bad := seedChainInbound(t, r, k, "crea101-bad", kernel.Inbound{
		Protocol: kernel.ProtocolVLESS, Listen: "::", Port: 443,
		Transport: kernel.Transport{Type: kernel.TransportTCP},
		Security:  kernel.Security{Type: kernel.SecurityReality, SNI: "bad.example.com"},
	}, 0)
	if err := r.SetNodeInboundMuxState(bad.ID, 45441, 1, now); err != nil {
		t.Fatal(err)
	}
	// 密钥丢失：换成另一把密钥，坏行的 reality 私钥再也解不开。
	cb, err := security.NewAESCrypto("c-rea1-01-test-key-b-9876543210fedcba")
	if err != nil {
		t.Fatal(err)
	}
	r.SetInboundSecretCrypto(cb)
	good := seedChainInbound(t, r, k, "crea101-good", kernel.Inbound{
		Protocol: kernel.ProtocolVLESS, Listen: "::", Port: 443,
		Transport: kernel.Transport{Type: kernel.TransportTCP},
		Security:  kernel.Security{Type: kernel.SecurityReality, SNI: "good.example.com"},
	}, 0)
	if err := r.SetNodeInboundMuxState(good.ID, 45442, 1, now); err != nil {
		t.Fatal(err)
	}
	if err := r.UpsertNodePortMux(&model.NodePortMux{NodeID: nodeID, Enabled: 1, Listen: "::", Port: 443, Rules: "[]", Status: kernelStatusPending, CreatedTime: now, UpdatedTime: now}); err != nil {
		t.Fatal(err)
	}
	// 前置条件：严格版批量读必须真的失败，原始行必须两行都在。
	if _, err := r.ListNodeInboundsByNode(nodeID); err == nil {
		t.Fatal("seeded row must break the decrypting list after the key swap")
	}
	raw, err := r.ListNodeInboundsByNodeRaw(nodeID)
	if err != nil || len(raw) != 2 {
		t.Fatalf("raw list must return both rows, got %d err=%v", len(raw), err)
	}
	return &cRea101Fixture{h: h, r: r, nodeID: nodeID, badID: bad.ID, goodID: good.ID,
		badSNI: "bad.example.com", goodSNI: "good.example.com"}
}

func cRea101Call(t *testing.T, h *Handler, handler func(http.ResponseWriter, *http.Request), body string) (int, map[string]interface{}) {
	t.Helper()
	req := httptest.NewRequest(http.MethodPost, "/api/v1/node/port-mux/x", strings.NewReader(body))
	rec := httptest.NewRecorder()
	handler(rec, req)
	var env map[string]interface{}
	if err := json.Unmarshal(rec.Body.Bytes(), &env); err != nil {
		t.Fatalf("decode envelope: %v (body %q)", err, rec.Body.String())
	}
	code, _ := env["code"].(float64)
	return int(code), env
}

func cRea101SNIs(t *testing.T, list []interface{}) map[string]bool {
	t.Helper()
	out := make(map[string]bool)
	for _, item := range list {
		m, _ := item.(map[string]interface{})
		if sni, _ := m["sni"].(string); sni != "" {
			out[sni] = true
		}
	}
	return out
}

func TestCRea101MuxBadRowDoesNotBlock(t *testing.T) {
	fx := cRea101Setup(t)

	// 查看：buildNodePortMuxView 成功，两行 SNI 都在（坏行 SNI 是明文）。
	view, err := fx.h.buildNodePortMuxView(fx.nodeID)
	if err != nil {
		t.Fatalf("view must not fail on a bad row: %v", err)
	}
	if len(view.Inbounds) != 2 {
		t.Fatalf("view must list both inbounds, got %+v", view.Inbounds)
	}
	snis := map[string]bool{}
	for _, b := range view.Inbounds {
		snis[b.SNI] = true
	}
	if !snis[fx.badSNI] || !snis[fx.goodSNI] {
		t.Fatalf("view must carry both SNIs, got %v", snis)
	}

	// 查看端点：nodePortMuxGet 返回 code 0。
	code, env := cRea101Call(t, fx.h, fx.h.nodePortMuxGet, fmt.Sprintf(`{"nodeId": %d}`, fx.nodeID))
	if code != 0 {
		t.Fatalf("get: code=%d env=%v", code, env)
	}

	// 列表页：nodePortMuxList 返回 code 0，该节点视图里两行都在。
	code, env = cRea101Call(t, fx.h, fx.h.nodePortMuxList, "")
	if code != 0 {
		t.Fatalf("list: code=%d env=%v", code, env)
	}
	list, _ := env["data"].([]interface{})
	if len(list) != 1 {
		t.Fatalf("list: expected 1 mux row, got %d: %v", len(list), env)
	}
	row, _ := list[0].(map[string]interface{})
	if got := cRea101SNIs(t, row["inbounds"].([]interface{})); !got[fx.badSNI] || !got[fx.goodSNI] {
		t.Fatalf("list: node view must carry both SNIs, got %v", got)
	}

	// 保存：启用保存返回 code 0（内核重推因坏行密钥失败只进回执
	// warning，不堵死保存本身）；复用记录仍为启用。
	code, env = cRea101Call(t, fx.h, fx.h.nodePortMuxSave,
		fmt.Sprintf(`{"nodeId": %d, "enabled": true, "listen": "::", "port": 443, "rules": [], "fallbackTarget": "", "fallbackProxy": false}`, fx.nodeID))
	if code != 0 {
		t.Fatalf("save: code=%d env=%v", code, env)
	}
	saved, err := fx.r.GetNodePortMux(fx.nodeID)
	if err != nil || saved == nil || saved.Enabled != 1 || saved.Port != 443 {
		t.Fatalf("save: mux record not persisted enabled on 443: %+v err=%v", saved, err)
	}

	// 下发：buildNodePortMuxPayload 成功，路由含两行 SNI。
	payload, _, changed, err := fx.h.buildNodePortMuxPayload(fx.nodeID)
	if err != nil || !changed {
		t.Fatalf("payload must build with the bad row present: changed=%v err=%v", changed, err)
	}
	routes, _ := payload["routes"].([]agentMuxRoutePayload)
	got := map[string]bool{}
	for _, rt := range routes {
		got[rt.SNI] = true
	}
	if !got[fx.badSNI] || !got[fx.goodSNI] {
		t.Fatalf("payload routes must carry both SNIs, got %v", got)
	}

	// 端口分配：pickFreeMuxPort 不被坏行堵死，且避开已占端口。
	port, err := fx.h.pickFreeMuxPort(fx.nodeID, 0)
	if err != nil {
		t.Fatalf("pickFreeMuxPort must not fail on a bad row: %v", err)
	}
	if port == 443 || port == 45441 || port == 45442 {
		t.Fatalf("pickFreeMuxPort returned an occupied port: %d", port)
	}
}

// TestCRea101MuxCorruptRowSkippedAndNamed 钉住跳过口径：存量 JSON
// 损坏的行（连 inboundFromModel 都过不了）在视图与下发里跳过并在
// 日志里点名，好行不受影响，整面不失败。
func TestCRea101MuxCorruptRowSkippedAndNamed(t *testing.T) {
	r, err := repo.Open(t.TempDir() + "/c-rea1-01-corrupt.db")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = r.Close() })
	h := New(r, "unit-test-secret")
	now := time.Now().UnixMilli()
	nodeID := seedRelayTargetNode(t, r, "crea101-corrupt-node", "198.51.100.42")
	k := seedChainKernel(t, r, nodeID, kernel.TypeXray)
	good := seedChainInbound(t, r, k, "crea101-corrupt-good", kernel.Inbound{
		Protocol: kernel.ProtocolVLESS, Listen: "::", Port: 443,
		Transport: kernel.Transport{Type: kernel.TransportTCP},
		Security:  kernel.Security{Type: kernel.SecurityReality, SNI: "good.example.com"},
	}, 0)
	if err := r.SetNodeInboundMuxState(good.ID, 45442, 1, now); err != nil {
		t.Fatal(err)
	}
	corrupt := seedChainInbound(t, r, k, "crea101-corrupt-bad", kernel.Inbound{
		Protocol: kernel.ProtocolVLESS, Listen: "::", Port: 443,
		Transport: kernel.Transport{Type: kernel.TransportTCP},
		Security:  kernel.Security{Type: kernel.SecurityReality, SNI: "corrupt.example.com"},
	}, 0)
	if err := r.SetNodeInboundMuxState(corrupt.ID, 45443, 1, now); err != nil {
		t.Fatal(err)
	}
	// 直接写坏 security JSON（不走加密写面，与密钥无关）。
	if err := r.DB().Model(&model.NodeInbound{}).Where("id = ?", corrupt.ID).Update("security", "{broken").Error; err != nil {
		t.Fatal(err)
	}
	if err := r.UpsertNodePortMux(&model.NodePortMux{NodeID: nodeID, Enabled: 1, Listen: "::", Port: 443, Rules: "[]", Status: kernelStatusPending, CreatedTime: now, UpdatedTime: now}); err != nil {
		t.Fatal(err)
	}

	var buf bytes.Buffer
	saved := log.Writer()
	log.SetOutput(&buf)
	t.Cleanup(func() { log.SetOutput(saved) })

	view, err := h.buildNodePortMuxView(nodeID)
	if err != nil {
		t.Fatalf("view must not fail on a corrupt row: %v", err)
	}
	if len(view.Inbounds) != 1 || view.Inbounds[0].SNI != "good.example.com" {
		t.Fatalf("view must skip the corrupt row and keep the good one, got %+v", view.Inbounds)
	}
	payload, _, changed, err := h.buildNodePortMuxPayload(nodeID)
	if err != nil || !changed {
		t.Fatalf("payload must build with the corrupt row present: changed=%v err=%v", changed, err)
	}
	routes, _ := payload["routes"].([]agentMuxRoutePayload)
	if len(routes) != 1 || routes[0].SNI != "good.example.com" {
		t.Fatalf("payload must skip the corrupt row, got %+v", routes)
	}
	if _, err := h.pickFreeMuxPort(nodeID, 0); err != nil {
		t.Fatalf("pickFreeMuxPort must not fail on a corrupt row: %v", err)
	}
	if !strings.Contains(buf.String(), fmt.Sprintf("inbound %d", corrupt.ID)) {
		t.Fatalf("skipped row must be named in the log, got %q", buf.String())
	}
}
