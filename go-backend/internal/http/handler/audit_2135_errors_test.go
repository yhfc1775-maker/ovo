package handler

import (
	"encoding/json"
	"errors"
	"net/http/httptest"
	"os"
	"strings"
	"testing"
	"time"

	"go-backend/internal/kernel"
	"go-backend/internal/store/model"
	"go-backend/internal/store/repo"
	"gorm.io/gorm"
)

// Exercise the real apply/receipt chain, including the stored last_error read
// surface. Inject each repository query failure before GORM executes it; this
// avoids relying on SQLite's platform-specific error wording.
func TestAudit2135KernelStorageErrorsStayOutOfReceipts(t *testing.T) {
	for _, table := range []string{"node", "node_inbound", "vite_config", "subscription"} {
		t.Run(table, func(t *testing.T) {
			r, err := repo.Open(t.TempDir() + "/errors.db")
			if err != nil {
				t.Fatal(err)
			}
			defer r.Close()
			h := New(r, "test-secret")
			nodeID := seedRelayTargetNode(t, r, "node", "192.0.2.1")
			k := seedChainKernel(t, r, nodeID, kernel.TypeXray)
			if err := r.UpdateNodeKernelFields(k.ID, map[string]interface{}{"version": "26.10.21"}); err != nil {
				t.Fatal(err)
			}
			const marker = "private-repository-diagnostic-2135"
			if err := r.DB().Callback().Query().Before("gorm:query").Register("audit2135_fault", func(tx *gorm.DB) {
				if tx.Statement.Table == table {
					tx.AddError(errors.New(marker))
				}
			}); err != nil {
				t.Fatal(err)
			}
			defer r.DB().Callback().Query().Remove("audit2135_fault")
			env := c10CallControl(t, h, k.ID, "start")
			if env.Code == 0 || !strings.Contains(env.Msg, "已更新启停状态") || strings.Contains(env.Msg, marker) {
				t.Fatalf("storage error escaped or progress lost: %+v", env)
			}
			if table == "node" {
				env := c10CallControl(t, h, k.ID, "restart")
				if env.Code != -2 || env.Msg != "Internal error" {
					t.Fatalf("restart misreported a storage failure as an old agent: %+v", env)
				}
			}
			stored, err := r.GetNodeKernel(k.ID)
			if err != nil || stored == nil || strings.Contains(stored.LastError, marker) {
				t.Fatalf("persisted lastError leaks: row=%+v err=%v", stored, err)
			}
		})
	}
}

func TestAudit2135KernelMuxStorageErrorStaysOutOfReceipts(t *testing.T) {
	// P2-1 (PR #21 fix): GetNodePortMux in buildKernelApplyPayloadWith
	// returned a raw GORM error; dropping node_port_mux makes SQLite
	// return "no such table: node_port_mux", which used to flow verbatim
	// into the control receipt (via pushFailureMsg) and the persisted
	// last_error (via batchFailureErr). Both must stay free of the raw
	// table name after the markRepoError fix.
	r, err := repo.Open(t.TempDir() + "/mux-errors.db")
	if err != nil {
		t.Fatal(err)
	}
	defer r.Close()
	h := New(r, "test-secret")
	nodeID := seedRelayTargetNode(t, r, "node", "192.0.2.1")
	k := seedChainKernel(t, r, nodeID, kernel.TypeXray)
	if err := r.UpdateNodeKernelFields(k.ID, map[string]interface{}{"version": "26.10.21"}); err != nil {
		t.Fatal(err)
	}
	if err := r.DB().Migrator().DropTable(&model.NodePortMux{}); err != nil {
		t.Fatal(err)
	}
	env := c10CallControl(t, h, k.ID, "start")
	if env.Code == 0 || !strings.Contains(env.Msg, "已更新启停状态") || strings.Contains(env.Msg, "node_port_mux") || strings.Contains(env.Msg, "no such table") {
		t.Fatalf("mux storage error escaped into receipt: %+v", env)
	}
	stored, err := r.GetNodeKernel(k.ID)
	if err != nil || stored == nil || strings.Contains(stored.LastError, "node_port_mux") || strings.Contains(stored.LastError, "no such table") {
		t.Fatalf("persisted lastError leaks mux table: row=%+v err=%v", stored, err)
	}
}

func TestAudit2135KernelApplyReceiptWriteErrorStaysOutOfReceipts(t *testing.T) {
	h, r, _, _, k, _ := setupKernelNotifyRig(t)
	const marker = "private-apply-receipt-write-diagnostic"
	const callback = "audit2135_apply_receipt_write_fault"
	if err := r.DB().Callback().Update().Before("gorm:update").Register(callback, func(tx *gorm.DB) {
		if fields, ok := tx.Statement.Dest.(map[string]interface{}); ok && tx.Statement.Table == "node_kernel" {
			if _, applies := fields["applied_hash"]; applies {
				tx.AddError(errors.New(marker))
			}
		}
	}); err != nil {
		t.Fatal(err)
	}
	defer r.DB().Callback().Update().Remove(callback)
	env := c10CallControl(t, h, k.ID, "start")
	if env.Code == 0 || !strings.Contains(env.Msg, "已更新启停状态") || strings.Contains(env.Msg, marker) {
		t.Fatalf("apply receipt write exposed storage error or lost progress: %+v", env)
	}
}

func TestAudit2135ChainWarningSanitizesStorage(t *testing.T) {
	r, err := repo.Open(t.TempDir() + "/chain-errors.db")
	if err != nil {
		t.Fatal(err)
	}
	defer r.Close()
	h := New(r, "test-secret")
	if err := r.DB().Migrator().DropTable(&model.NodeInbound{}); err != nil {
		t.Fatal(err)
	}
	warnings := h.applyChainReferrers(1)
	if len(warnings) != 1 || strings.Contains(warnings[0], "no such table") || strings.Contains(warnings[0], "node_inbound") {
		t.Fatalf("chain storage diagnostic escaped: %v", warnings)
	}
}

func TestAudit2135UpgradeErrorsHidePathsAndPreserveGuidance(t *testing.T) {
	for _, operation := range []string{"读取 compose", "备份 compose", "备份 .env", "存量容器改名", "替换 compose", "更新版本配置", "创建升级前数据库快照", "写入升级状态", "启动升级助手"} {
		rr := httptest.NewRecorder()
		respondSystemUpgradeInternalError(rr, operation, &os.PathError{Op: "open", Path: "/private/deploy/secret.env", Err: os.ErrPermission})
		if strings.Contains(rr.Body.String(), "/private/") || !strings.Contains(rr.Body.String(), operation) {
			t.Fatal(rr.Body.String())
		}
	}
	rr := httptest.NewRecorder()
	respondSystemUpgradeDownloadError(rr, errors.New("private network not allowlisted: 192.168.1.10/private/path"))
	if strings.Contains(rr.Body.String(), "192.168.1.10") || !strings.Contains(rr.Body.String(), "OVO_FETCH_PRIVATE_ALLOWLIST") {
		t.Fatal(rr.Body.String())
	}
	var env struct {
		Code int `json:"code"`
	}
	if err := json.Unmarshal(rr.Body.Bytes(), &env); err != nil || env.Code != -2 {
		t.Fatalf("invalid error envelope: %v %s", err, rr.Body.String())
	}
}

func TestAudit2135NotificationsSaturateTraffic(t *testing.T) {
	h, r, sent := setupNotifyHandler(t)
	if err := r.DB().Exec(`INSERT INTO user(user,pwd,role_id,status,flow,exp_time,flow_reset_time,num,created_time,in_flow,out_flow) VALUES('large-user','x',1,1,1,0,0,10,0,?,1)`, int64(1<<63-1)).Error; err != nil {
		t.Fatal(err)
	}
	h.checkUserReminders(time.Now())
	found := false
	for _, msg := range sent() {
		if msg.Title == "用户流量已用完" {
			found = true
		}
	}
	if !found {
		t.Fatal("overflow suppressed a valid quota reminder")
	}
	if got := h.telegramBotTrafficText(); strings.Contains(got, "查询失败") || strings.Contains(got, "-8") || !strings.Contains(got, formatBytes(int64(1<<63-1))) {
		t.Fatalf("bot wrapped traffic: %s", got)
	}
}

func TestAudit2135ForwardRebindStorageErrorStaysOutOfReceipts(t *testing.T) {
	// AUD-02 (2.1.35 audit): rebindForwardServiceOnSelfOccupiedPort used to
	// return the raw GORM error from FindOtherForwardOnNodePort; dropping
	// forward_port makes SQLite return "no such table: forward_port", which
	// used to flow verbatim into the forward create/update receipt via
	// syncForwardServicesWithWarnings %w (the receipt guards only recognise
	// marked errors). After the markRepoError fix the guards must recognise
	// it as a storage error and return the generic "Internal error".
	r, err := repo.Open(t.TempDir() + "/forward-rebind-errors.db")
	if err != nil {
		t.Fatal(err)
	}
	defer r.Close()
	h := New(r, "test-secret")
	nodeID := seedRelayTargetNode(t, r, "node", "192.0.2.1")
	node := &model.NodeRecord{ID: nodeID, Name: "node"}
	if err := r.DB().Migrator().DropTable(&model.ForwardPort{}); err != nil {
		t.Fatal(err)
	}
	err = h.rebindForwardServiceOnSelfOccupiedPort(&model.ForwardRecord{ID: 1}, node, 20111, nil)
	if err == nil {
		t.Fatal("expected a storage error from the dropped forward_port table")
	}
	if !strings.Contains(err.Error(), "forward_port") {
		t.Fatalf("fault did not surface the forward_port table: %v", err)
	}
	if !isRepoError(err) {
		t.Fatalf("storage error is not marked as a repo error, it would leak into the receipt: %v", err)
	}
}

func TestAudit2135ForwardCreateStorageErrorStaysOutOfReceipt(t *testing.T) {
	// NEW-3 (2.1.35 re-audit): the ledger required the forward /
	// forward_port table drops in the fault-injection list, but the
	// kernel-control test (TestAudit2135KernelStorageErrorsStayOutOf-
	// Receipts) drives c10CallControl, which never queries either
	// forward table — a subtest there would pass vacuously. The
	// coverage belongs here, through the real forwardCreate receipt:
	// dropping forward fails CreateForwardTx, dropping forward_port
	// fails the entry-node pre-check; both must come back as the
	// generic (-2, "Internal error") with no raw table name.
	// NOTE: the rebind path itself only queries forward_port, so a
	// forward-table drop has no confirmed leak there — this test pins
	// the create receipt, not the rebind path.
	models := map[string]any{
		"forward":      &model.Forward{},
		"forward_port": &model.ForwardPort{},
	}
	for _, table := range []string{"forward", "forward_port"} {
		t.Run(table, func(t *testing.T) {
			h := openR1B3Handler(t, "forward-create-drop-"+table+".db")
			tunnelID, _ := seedGostTunnelWithForward(t, h)
			if err := h.repo.DB().Migrator().DropTable(models[table]); err != nil {
				t.Fatal(err)
			}
			const cb = "audit2135_forward_create_drop"
			hits := 0
			count := func(tx *gorm.DB) {
				if tx.Statement.Table == table {
					hits++
				}
			}
			if err := h.repo.DB().Callback().Query().Before("gorm:query").Register(cb, count); err != nil {
				t.Fatal(err)
			}
			if err := h.repo.DB().Callback().Create().Before("gorm:create").Register(cb, count); err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() {
				_ = h.repo.DB().Callback().Query().Remove(cb)
				_ = h.repo.DB().Callback().Create().Remove(cb)
			})
			rec := httptest.NewRecorder()
			h.forwardCreate(rec, newAuthenticatedJSONRequest(t, map[string]interface{}{"tunnelId": tunnelID, "name": "drop-storage", "remoteAddr": "203.0.113.5:443", "inPort": 30005}))
			if hits == 0 {
				t.Fatalf("fault not reached for dropped table %s: body=%s", table, rec.Body.String())
			}
			assertGenericInternalError(t, rec)
			if strings.Contains(rec.Body.String(), table) {
				t.Fatalf("receipt leaks dropped table name %s: %s", table, rec.Body.String())
			}
		})
	}
}

func TestAudit2135VerificationRecordWarningHidesStorageError(t *testing.T) {
	// AUD-03 (2.1.35 audit): verificationRecordWarning used to embed the
	// raw storage error with %v into the verificationWarning field of a
	// successful upgrade receipt. The fallback must now be fixed text; the
	// original error only goes to the log.
	raw := errors.New("no such table: node_upgrade_verification")
	got := verificationRecordWarning(raw)
	if strings.Contains(got, "node_upgrade_verification") || strings.Contains(got, "no such table") {
		t.Fatalf("storage error leaked into verification warning: %q", got)
	}
	if got != "升级已下发，但落地核验记录未建立，本次无自动核验与失败告警，请人工核对节点版本" {
		t.Fatalf("unexpected fallback text: %q", got)
	}
	pending := verificationRecordWarning(repo.ErrNodeUpgradeVerificationPendingExists)
	if !strings.Contains(pending, "已有在途核验记录") {
		t.Fatalf("pending-exists branch lost its specific text: %q", pending)
	}
}
