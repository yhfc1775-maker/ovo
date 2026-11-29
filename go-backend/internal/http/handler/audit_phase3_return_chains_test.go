package handler

import (
	"context"
	"errors"
	"go-backend/internal/store/model"
	"gorm.io/gorm"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

const phase3StorageMarker = "private-phase3-storage-diagnostic"

func TestAuditPhase3TunnelLookupErrorsKeepStorageIdentity(t *testing.T) {
	for _, op := range []string{"replace-preflight", "replace-execution", "resume"} {
		t.Run(op, func(t *testing.T) {
			h := openR1B3Handler(t, "lookup.db")
			id, _ := seedGostTunnelWithForward(t, h)
			const cb = "phase3_lookup"
			if err := h.repo.DB().Callback().Query().Before("gorm:query").Register(cb, func(tx *gorm.DB) {
				if tx.Statement.Table == "tunnel" {
					tx.AddError(errors.New(phase3StorageMarker))
				}
			}); err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { _ = h.repo.DB().Callback().Query().Remove(cb) })
			var err error
			switch op {
			case "replace-preflight":
				err = h.validateTunnelDeleteReplaceTargetFull(0, id)
			case "replace-execution":
				_, _, err = h.processTunnelDeleteReplaceAction(id+1, id, tunnelDeleteWithForwardsResult{})
			case "resume":
				err = h.ensureTunnelEnabledForForward(id)
			}
			if !isRepoError(err) {
				t.Fatalf("storage failure masked as validation: %v", err)
			}
		})
	}
}
func TestAuditPhase3UserTunnelRemoveRetainsRetryOnStorageFailure(t *testing.T) {
	for _, fault := range []string{"list", "delete"} {
		t.Run(fault, func(t *testing.T) {
			h := openR1B3Handler(t, "revoke.db")
			id, f := seedGostTunnelWithForward(t, h)
			ut := &model.UserTunnel{UserID: f.UserID, TunnelID: id, Num: 10, Status: 1}
			if err := h.repo.DB().Create(ut).Error; err != nil {
				t.Fatal(err)
			}
			if fault == "delete" {
				if err := h.repo.DB().Table("forward").Where("id = ?", f.ID).Update("status", 0).Error; err != nil {
					t.Fatal(err)
				}
			}
			const cb = "phase3_revoke"
			hits := 0
			inject := func(tx *gorm.DB) {
				if tx.Statement.Table == "forward" {
					hits++
					tx.AddError(errors.New(phase3StorageMarker))
				}
			}
			if fault == "list" {
				if err := h.repo.DB().Callback().Query().Before("gorm:query").Register(cb, inject); err != nil {
					t.Fatal(err)
				}
			} else {
				if err := h.repo.DB().Callback().Delete().Before("gorm:delete").Register(cb, inject); err != nil {
					t.Fatal(err)
				}
			}
			code, msg := callUserTunnelRemove(t, h, ut.ID)
			_ = h.repo.DB().Callback().Query().Remove(cb)
			_ = h.repo.DB().Callback().Delete().Remove(cb)
			if hits == 0 {
				t.Fatal("fault not reached")
			}
			if code == 0 || strings.Contains(msg, phase3StorageMarker) {
				t.Errorf("cleanup failure must be explicit/safe: %d %q", code, msg)
			}
			if !b202RowExists(t, h.repo, ut.ID) {
				t.Error("auth removed despite incomplete cleanup; retry carrier lost")
			}
			if row, err := h.repo.GetForwardRecord(f.ID); err != nil || row == nil {
				t.Fatalf("failed forward lost: %v %v", row, err)
			}
		})
	}
}
func TestAuditPhase3RemoteSyncDataErrorsAreSanitized(t *testing.T) {
	for _, fault := range []string{"guard", "delete", "tail"} {
		t.Run(fault, func(t *testing.T) {
			r, h, src, old := integrityGateSetup(t)
			const cb = "phase3_remote"
			hits, calls := 0, 0
			if err := r.DB().Callback().Query().Before("gorm:query").Register(cb, func(tx *gorm.DB) {
				if fault == "tail" && tx.Statement.Table == "node_inbound" {
					calls++
					if calls == 2 {
						hits++
						tx.AddError(errors.New(phase3StorageMarker))
					}
				}
			}); err != nil {
				t.Fatal(err)
			}
			if err := r.DB().Callback().Row().Before("gorm:row").Register(cb, func(tx *gorm.DB) {
				if fault == "guard" && tx.Statement.Table == "node_inbound_relay" {
					hits++
					tx.AddError(errors.New(phase3StorageMarker))
				}
			}); err != nil {
				t.Fatal(err)
			}
			if err := r.DB().Callback().Delete().Before("gorm:delete").Register(cb, func(tx *gorm.DB) {
				if fault == "delete" && tx.Statement.Table == "node_inbound" {
					hits++
					tx.AddError(errors.New(phase3StorageMarker))
				}
			}); err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() {
				_ = r.DB().Callback().Query().Remove(cb)
				_ = r.DB().Callback().Row().Remove(cb)
				_ = r.DB().Callback().Delete().Remove(cb)
			})
			rec := httptest.NewRecorder()
			h.respondRemoteSync(rec, context.Background(), src, integrityLinkA)
			if hits == 0 {
				t.Fatalf("%s injection not reached: %s", fault, rec.Body.String())
			}
			if strings.Contains(rec.Body.String(), phase3StorageMarker) {
				t.Fatalf("SQL diagnostic in Data: %s", rec.Body.String())
			}
			if fault == "guard" {
				if row, err := r.GetNodeInbound(old.ID); err != nil || row == nil {
					t.Fatalf("unmatched node lost: %v %v", row, err)
				}
			}
		})
	}
}
func TestAuditPhase3RollbackFieldFailureIsReportedBeforePortsAndSync(t *testing.T) {
	h := openR1B3Handler(t, "rollback.db")
	_, f := seedGostTunnelWithForward(t, h)
	ports, err := h.listForwardPorts(f.ID)
	if err != nil {
		t.Fatal(err)
	}
	if err := h.repo.DB().Table("forward").Where("id = ?", f.ID).Update("remote_addr", "203.0.113.90:443").Error; err != nil {
		t.Fatal(err)
	}
	const cb = "phase3_rollback"
	hits := 0
	if err := h.repo.DB().Callback().Update().Before("gorm:update").Register(cb, func(tx *gorm.DB) {
		if tx.Statement.Table == "forward" {
			hits++
			tx.AddError(errors.New(phase3StorageMarker))
		}
	}); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = h.repo.DB().Callback().Update().Remove(cb) })
	err = h.rollbackForwardMutation(f, ports)
	if hits != 1 {
		t.Fatalf("rollback write count=%d", hits)
	}
	if err == nil || !strings.Contains(err.Error(), "恢复转发数据失败") || strings.Contains(err.Error(), phase3StorageMarker) {
		t.Fatalf("ignored/leaked rollback failure: %v", err)
	}
}
func TestAuditPhase3CreateCompensationStorageErrorStaysOutOfReceipt(t *testing.T) {
	h := openR1B3Handler(t, "compensation.db")
	id, _ := seedGostTunnelWithForward(t, h)
	ts := httptest.NewServer(h.wsServer)
	t.Cleanup(ts.Close)
	rc := &b402Recorder{}
	connectB402Agent(t, ts, "secret", rc, true)
	waitForCondition(t, 5*time.Second, func() bool { return h.wsServer.IsNodeOnline(1) }, "mock agent online")
	const cb = "phase3_compensation"
	hits := 0
	if err := h.repo.DB().Callback().Delete().Before("gorm:delete").Register(cb, func(tx *gorm.DB) {
		if tx.Statement.Table == "forward" {
			hits++
			tx.AddError(errors.New(phase3StorageMarker))
		}
	}); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = h.repo.DB().Callback().Delete().Remove(cb) })
	rec := httptest.NewRecorder()
	h.forwardCreate(rec, newAuthenticatedJSONRequest(t, map[string]interface{}{"tunnelId": id, "name": "compensation-storage", "remoteAddr": "203.0.113.5:443", "inPort": 30005}))
	if hits == 0 || !rc.sawCommand("DeleteService") {
		t.Fatalf("compensation not reached: hits=%d body=%s", hits, rec.Body.String())
	}
	assertGenericInternalError(t, rec)
	if strings.Contains(rec.Body.String(), phase3StorageMarker) {
		t.Fatalf("SQL diagnostic leaked: %s", rec.Body.String())
	}
}
