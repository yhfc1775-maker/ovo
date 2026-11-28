package handler

import (
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"go-backend/internal/http/response"
	"go-backend/internal/kernel"
	"go-backend/internal/store/model"
	"go-backend/internal/store/repo"
	"gorm.io/gorm"
)

func TestNodePortMuxViewFailsClosedOnInboundRead(t *testing.T) {
	r, err := repo.Open(t.TempDir() + "/mux-view.db")
	if err != nil {
		t.Fatal(err)
	}
	defer r.Close()

	nodeID := seedRelayTargetNode(t, r, "mux-view-node", "192.0.2.71")
	if err := r.UpsertNodePortMux(&model.NodePortMux{NodeID: nodeID, Enabled: 1, Listen: "::", Port: 443, Status: kernelStatusPending}); err != nil {
		t.Fatal(err)
	}
	if err := r.DB().Migrator().DropTable(&model.NodeInbound{}); err != nil {
		t.Fatal(err)
	}

	h := New(r, "test-secret")
	if _, err := h.buildNodePortMuxView(nodeID); err == nil {
		t.Fatal("expected inbound read failure")
	}
	for _, handler := range []http.HandlerFunc{h.nodePortMuxGet, h.nodePortMuxList} {
		rec := httptest.NewRecorder()
		handler(rec, httptest.NewRequest(http.MethodPost, "/", strings.NewReader(fmt.Sprintf(`{"nodeId":%d}`, nodeID))))
		var env response.R
		if err := json.Unmarshal(rec.Body.Bytes(), &env); err != nil {
			t.Fatal(err)
		}
		if env.Code != -2 || env.Msg != "Internal error" {
			t.Fatalf("read failure returned success or storage details: %s", rec.Body.String())
		}
	}
}

func TestApplyNodePortMuxDoesNotPersistRepositoryDiagnostics(t *testing.T) {
	r, err := repo.Open(t.TempDir() + "/mux-error.db")
	if err != nil {
		t.Fatal(err)
	}
	defer r.Close()

	now := time.Now().UnixMilli()
	nodeID := seedRelayTargetNode(t, r, "mux-error-node", "192.0.2.72")
	k := &model.NodeKernel{NodeID: nodeID, KernelType: kernel.TypeXray, Version: "latest", Enabled: 1, Status: kernelStatusRunning, CreatedTime: now, UpdatedTime: now}
	if err := r.CreateNodeKernel(k); err != nil {
		t.Fatal(err)
	}
	if err := r.UpsertNodePortMux(&model.NodePortMux{NodeID: nodeID, Enabled: 1, Listen: "::", Port: 443, Rules: "[]", Status: kernelStatusPending}); err != nil {
		t.Fatal(err)
	}

	const marker = "private mux repository diagnostic"
	const callbackName = "audit_mux_query_failure"
	if err := r.DB().Callback().Query().Before("gorm:query").Register(callbackName, func(tx *gorm.DB) {
		if tx.Statement.Table == "node_kernel" {
			tx.AddError(errors.New(marker))
		}
	}); err != nil {
		t.Fatal(err)
	}
	defer r.DB().Callback().Query().Remove(callbackName)
	if err := New(r, "test-secret").applyNodePortMux(nodeID); err == nil {
		t.Fatal("expected node_kernel query failure")
	}
	r.DB().Callback().Query().Remove(callbackName)

	mux, err := r.GetNodePortMux(nodeID)
	if err != nil {
		t.Fatal(err)
	}
	if mux == nil || mux.Status != kernelStatusError || mux.LastError == "" || strings.Contains(mux.LastError, marker) {
		t.Fatalf("repository diagnostic persisted in mux status: %+v", mux)
	}
}

func auditMuxFixture(t *testing.T) (*Handler, *repo.Repository, *model.NodeInbound) {
	t.Helper()
	r, err := repo.Open(t.TempDir() + "/mux.db")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { r.Close() })
	nodeID := seedRelayTargetNode(t, r, "mux-node", "192.0.2.80")
	k := seedChainKernel(t, r, nodeID, kernel.TypeXray)
	if err := r.UpdateNodeKernelFields(k.ID, map[string]interface{}{"version": "26.10.21"}); err != nil {
		t.Fatal(err)
	}
	row := seedChainInbound(t, r, k, "mux-inbound", kernel.Inbound{
		Protocol: kernel.ProtocolVLESS, Port: 443,
		Security: kernel.Security{Type: kernel.SecurityReality, SNI: "proxy.example.com"},
	}, 0)
	if err := r.SetNodeInboundMuxState(row.ID, 45443, 1, 1); err != nil {
		t.Fatal(err)
	}
	if err := r.UpsertNodePortMux(&model.NodePortMux{NodeID: nodeID, Enabled: 1, Listen: "::", Port: 443, Rules: "[]"}); err != nil {
		t.Fatal(err)
	}
	return New(r, "test-secret"), r, row
}

func TestNodePortMuxWhitelistOverrideAndReadFailure(t *testing.T) {
	h, r, row := auditMuxFixture(t)
	row.RelayWhitelist = 1
	row.WhitelistExtra = "198.51.100.81/32"
	row.MuxPort = 45443
	row.AcceptProxyProtocol = 1
	if err := r.SaveNodeInbound(row); err != nil {
		t.Fatal(err)
	}
	for _, nodeEnabled := range []int{0, 1, 0} {
		if err := r.UpdateNodeWhitelist(row.NodeID, nodeEnabled, "203.0.113.0/24"); err != nil {
			t.Fatal(err)
		}
		payload, _, _, err := h.buildNodePortMuxPayload(row.NodeID)
		if err != nil {
			t.Fatal(err)
		}
		routes := payload["routes"].([]agentMuxRoutePayload)
		if len(routes) != 1 || !routes[0].ProxyProtocol {
			t.Fatalf("unexpected mux routes: %+v", routes)
		}
		want, excluded := "198.51.100.81/32", "203.0.113.0/24"
		if nodeEnabled == 1 {
			want, excluded = excluded, want
		}
		allowContains(t, routes[0].Allow, want)
		allowNotContains(t, routes[0].Allow, excluded)
		allowContains(t, routes[0].Allow, "127.0.0.0/8")
	}
	stored, err := r.GetNodeInbound(row.ID)
	if err != nil || stored == nil || stored.WhitelistExtra != row.WhitelistExtra {
		t.Fatalf("node override changed stored inbound: %+v %v", stored, err)
	}
	// The first inbound query loads native routes; the second loads the
	// shared chain index. Failure there must never send an unrestricted route.
	queries := 0
	const callback = "audit_mux_whitelist_read_failure"
	if err := r.DB().Callback().Query().Before("gorm:query").Register(callback, func(tx *gorm.DB) {
		if tx.Statement.Table == "node_inbound" {
			queries++
			if queries == 2 {
				tx.AddError(errors.New("private whitelist diagnostic"))
			}
		}
	}); err != nil {
		t.Fatal(err)
	}
	defer r.DB().Callback().Query().Remove(callback)
	payload, _, _, err := h.buildNodePortMuxPayload(row.NodeID)
	if payload != nil || err == nil || !isRepoError(err) || queries != 2 {
		t.Fatalf("whitelist query failure must abort payload: queries=%d payload=%v err=%v", queries, payload, err)
	}
}

func TestNodePortMuxListQueryBudget(t *testing.T) {
	r, err := repo.Open(t.TempDir() + "/mux-list.db")
	if err != nil {
		t.Fatal(err)
	}
	defer r.Close()
	h := New(r, "test-secret")
	var want []nodePortMuxView
	for i := 0; i < 24; i++ {
		nodeID := seedRelayTargetNode(t, r, fmt.Sprintf("mux-%d", i), "192.0.2.1")
		k := seedChainKernel(t, r, nodeID, kernel.TypeXray)
		seedChainInbound(t, r, k, "proxy", kernel.Inbound{Protocol: kernel.ProtocolVLESS, Port: 443,
			Security: kernel.Security{Type: kernel.SecurityReality, SNI: "proxy.example.com"}}, 0)
		if err := r.UpsertNodePortMux(&model.NodePortMux{NodeID: nodeID, Enabled: 1, Port: 443, Rules: "[]"}); err != nil {
			t.Fatal(err)
		}
		view, err := h.buildNodePortMuxView(nodeID)
		if err != nil {
			t.Fatal(err)
		}
		want = append(want, view)
	}
	queries := 0
	const callback = "audit_mux_list_queries"
	if err := r.DB().Callback().Query().After("gorm:query").Register(callback, func(tx *gorm.DB) {
		if !tx.DryRun {
			queries++
		}
	}); err != nil {
		t.Fatal(err)
	}
	defer r.DB().Callback().Query().Remove(callback)
	rec := httptest.NewRecorder()
	h.nodePortMuxList(rec, httptest.NewRequest(http.MethodPost, "/api/v1/node/port-mux/list", nil))
	var env struct {
		Code int               `json:"code"`
		Data []nodePortMuxView `json:"data"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &env); err != nil {
		t.Fatal(err)
	}
	if env.Code != 0 || !reflect.DeepEqual(env.Data, want) || queries != 3 {
		t.Fatalf("mux list changed or exceeded query budget: code=%d rows=%d queries=%d", env.Code, len(env.Data), queries)
	}
}

func TestInboundMuxUpdateRejectsRelayReadFailure(t *testing.T) {
	h, r, row := auditMuxFixture(t)
	if err := r.DB().Migrator().RenameTable("forward", "unavailable_forward"); err != nil {
		t.Fatal(err)
	}
	env := callInboundSave(t, h, true, fmt.Sprintf(`{"id":%d,"name":"renamed","protocol":"vless"}`, row.ID))
	if env.Code != -2 || env.Msg != "Internal error" {
		t.Fatalf("relay read failure was accepted or exposed: %+v", env)
	}
	stored, err := r.GetNodeInbound(row.ID)
	if err != nil || stored == nil || stored.Name != row.Name {
		t.Fatalf("inbound changed after failed guard: %+v %v", stored, err)
	}
	// An early error must release the port allocation lock.
	done := make(chan struct{})
	go func() {
		mu := repo.AcquirePortAllocLock(row.NodeID)
		repo.ReleasePortAllocLock(mu)
		close(done)
	}()
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Fatal("relay read failure left port allocation locked")
	}
}

func TestInboundMuxCreateIgnoresUnrelatedManagedRelays(t *testing.T) {
	h, r, existing := auditMuxFixture(t)
	fwd := &model.Forward{UserID: 1, UserName: "admin", Name: "existing relay", RemoteAddr: "192.0.2.90:443"}
	if err := r.DB().Create(fwd).Error; err != nil {
		t.Fatal(err)
	}
	if err := r.CreateInboundRelay(&model.NodeInboundRelay{InboundID: existing.ID, ForwardID: fwd.ID, Managed: 1}); err != nil {
		t.Fatal(err)
	}
	// ListInboundRelays(0) is the all-inbounds query, not an empty result
	// for a not-yet-created inbound. This new route has no managed relay.
	request := fmt.Sprintf(`{"nodeId":%d,"kernelType":"xray","name":"new-mux","protocol":"vless","port":443,"security":{"type":"reality","sni":"new.example.com"}}`, existing.NodeID)
	env := callInboundSave(t, h, false, request)
	if env.Code != 0 {
		t.Fatalf("unrelated managed relay blocked new mux inbound: %+v", env)
	}
	rows, err := r.ListNodeInboundsByNode(existing.NodeID)
	if err != nil {
		t.Fatal(err)
	}
	for _, row := range rows {
		if row.Name == "new-mux" {
			if row.MuxPort <= 0 || row.MuxPort == 45443 || row.AcceptProxyProtocol != 1 {
				t.Fatalf("new inbound has invalid mux state: %+v", row)
			}
			return
		}
	}
	t.Fatal("new mux inbound was not saved")
}

func TestInboundMuxUpdatePersistsListenerTransitions(t *testing.T) {
	h, r, row := auditMuxFixture(t)
	for _, port := range []int{443, 8443, 443} {
		env := callInboundSave(t, h, true, fmt.Sprintf(`{"id":%d,"name":"proxy-renamed","protocol":"vless","port":%d}`, row.ID, port))
		if env.Code != 0 {
			t.Fatalf("move inbound to port %d: %+v", port, env)
		}
		stored, err := r.GetNodeInbound(row.ID)
		if err != nil || stored == nil {
			t.Fatalf("read saved inbound: %+v %v", stored, err)
		}
		if stored.Port != port || stored.RelayOnly != 0 {
			t.Fatalf("mux-generated PROXY receiver changed user intent: %+v", stored)
		}
		if port == 443 {
			if stored.MuxPort <= 0 || stored.AcceptProxyProtocol != 1 {
				t.Fatalf("mux assignment was not saved: %+v", stored)
			}
		} else if stored.MuxPort != 0 || stored.AcceptProxyProtocol != 0 {
			t.Fatalf("direct listener kept mux-generated state: %+v", stored)
		}
	}
}

func TestNodeMuxApplyLockSerializesAndReclaims(t *testing.T) {
	const nodeID int64 = 987654321
	var wg sync.WaitGroup
	var active, overlap atomic.Int32
	for i := 0; i < 16; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for j := 0; j < 100; j++ {
				unlock := lockNodeMuxApply(nodeID)
				if active.Add(1) != 1 {
					overlap.Add(1)
				}
				active.Add(-1)
				unlock()
				unlock() // Release is idempotent.
			}
		}()
	}
	wg.Wait()
	if overlap.Load() != 0 {
		t.Fatal("mux applies overlapped for one node")
	}
	if _, ok := nodeMuxApplyLocks.Load(nodeID); ok {
		t.Fatal("idle mux apply lock was retained")
	}
}
