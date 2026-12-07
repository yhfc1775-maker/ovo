package handler

import (
	"errors"
	"net/http/httptest"
	"strings"
	"testing"

	"go-backend/internal/store/model"
	"gorm.io/gorm"
)

// Follow rollback consumers through the replacement executor's Data.failures
// receipt, rather than stopping at the single forwardUpdate Msg branch.
func TestAuditPhase3TunnelMigrationDataHidesStorage(t *testing.T) {
	for _, batch := range []bool{false, true} {
		t.Run(map[bool]string{false: "single", true: "batch"}[batch], func(t *testing.T) {
			h := openR1B3Handler(t, "migration-receipt.db")
			source, _ := seedGostTunnelWithForward(t, h)
			target := seedTunnelForNftables(t, h, "migration-target", 1)
			const cb = "phase3_migration_storage"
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
			rec := httptest.NewRecorder()
			if batch {
				h.tunnelBatchDeleteWithForwards(rec, newAuthenticatedJSONRequest(t, map[string]interface{}{"ids": []int64{source}, "action": "replace", "targetTunnelId": target}))
			} else {
				h.tunnelDeleteWithForwards(rec, newAuthenticatedJSONRequest(t, map[string]interface{}{"id": source, "action": "replace", "targetTunnelId": target}))
			}
			if hits == 0 {
				t.Fatalf("migration write fault not reached: %s", rec.Body.String())
			}
			if strings.Contains(rec.Body.String(), phase3StorageMarker) {
				t.Fatalf("migration storage detail escaped: %s", rec.Body.String())
			}
			if !strings.Contains(rec.Body.String(), "内部错误") {
				t.Fatalf("failed migration not disclosed: %s", rec.Body.String())
			}
		})
	}
}

func TestAuditPhase3MaterializedSyncStorageWarningsStayPrivate(t *testing.T) {
	for _, operation := range []string{"relay-tunnel", "relay-forward", "relay-inbound", "proxy-relay", "entry-list", "entry-ports", "entry-write", "removed-list", "removed-mode", "relay-write"} {
		t.Run(operation, func(t *testing.T) {
			h := openR1B3Handler(t, "materialized-warning.db")
			tid, fwd := seedGostTunnelWithForward(t, h)
			const cb = "phase3_materialized_storage"
			hits := 0
			table := "forward"
			kind := "query"
			switch operation {
			case "relay-tunnel":
				table = "tunnel"
			case "relay-inbound", "proxy-relay":
				table = "node_inbound_relay"
				kind = "row"
			case "entry-ports":
				table = "forward_port"
			case "entry-write":
				table = "forward_port"
				kind = "create"
			case "removed-mode":
				table = "chain_tunnel"
			case "relay-write":
				kind = "update"
			}
			inject := func(tx *gorm.DB) {
				if tx.Statement.Table == table {
					hits++
					tx.AddError(errors.New(phase3StorageMarker))
				}
			}
			var err error
			switch kind {
			case "query":
				err = h.repo.DB().Callback().Query().Before("gorm:query").Register(cb, inject)
			case "row":
				err = h.repo.DB().Callback().Row().Before("gorm:row").Register(cb, inject)
			case "create":
				err = h.repo.DB().Callback().Create().Before("gorm:create").Register(cb, inject)
			case "update":
				err = h.repo.DB().Callback().Update().Before("gorm:update").Register(cb, inject)
			}
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() {
				_ = h.repo.DB().Callback().Query().Remove(cb)
				_ = h.repo.DB().Callback().Row().Remove(cb)
				_ = h.repo.DB().Callback().Create().Remove(cb)
				_ = h.repo.DB().Callback().Update().Remove(cb)
			})
			var warnings []string
			switch operation {
			case "relay-tunnel":
				warnings = h.resyncManagedRelayRemoteAddrsForTunnel(tid)
			case "relay-forward":
				warnings = h.resyncManagedRelayRemoteAddrForForward(fwd.ID)
			case "relay-inbound":
				warnings = h.resyncManagedRelayRemoteAddrsForInbound(1)
			case "proxy-relay":
				warnings = h.syncRelayProxyProtocol(model.NodeInbound{ID: 1})
			case "entry-list", "entry-ports", "entry-write":
				warnings = h.syncTunnelForwardsEntryPorts(tid, []int64{1})
			case "removed-list", "removed-mode":
				warnings = h.cleanupTunnelForwardRuntimesOnRemovedEntryNodes(tid, []int64{1, 2}, []int64{2})
			case "relay-write":
				_, err = h.applyRelayRemoteAddr(fwd, "203.0.113.42:443")
				if err != nil {
					warnings = []string{batchFailureErr(err).Error()}
				}
			}
			if hits == 0 {
				t.Fatalf("%s fault not reached: %v", operation, warnings)
			}
			if len(warnings) == 0 || strings.Contains(strings.Join(warnings, ";"), phase3StorageMarker) {
				t.Fatalf("storage warning escaped or disappeared: %v", warnings)
			}
		})
	}
}

func TestAuditPhase3SharedStorageSourcesStayMarked(t *testing.T) {
	for _, op := range []string{"forwards", "grant-ids", "user-grant-ids", "retarget-owner", "preview-name"} {
		t.Run(op, func(t *testing.T) {
			h := openR1B3Handler(t, "shared-source.db")
			tid, fwd := seedGostTunnelWithForward(t, h)
			table := "user_tunnel"
			if op == "forwards" {
				table = "forward"
			}
			if op == "retarget-owner" {
				table = "user"
			}
			if op == "preview-name" {
				table = "tunnel"
			}
			const cb = "phase3_shared_source"
			hits, seen := 0, 0
			if err := h.repo.DB().Callback().Query().Before("gorm:query").Register(cb, func(tx *gorm.DB) {
				if tx.Statement.Table == table {
					seen++
					if op != "preview-name" || seen == 2 {
						hits++
						tx.AddError(errors.New(phase3StorageMarker))
					}
				}
			}); err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { _ = h.repo.DB().Callback().Query().Remove(cb) })
			var err error
			switch op {
			case "forwards":
				_, err = h.listForwardsByTunnel(tid)
			case "grant-ids":
				_, err = h.listUserTunnelIDs(fwd.UserID, tid)
			case "user-grant-ids":
				_, err = h.listUserTunnelIDsByUser(fwd.UserID)
			case "retarget-owner":
				_, err = h.forwardTargetPolicyForRetarget(fwd, "203.0.113.42:443")
			case "preview-name":
				_, err = h.buildTunnelDeletePreview(tid)
			}
			if hits == 0 || !isRepoError(err) {
				t.Fatalf("storage identity lost: hits=%d err=%v", hits, err)
			}
		})
	}
}

func TestAuditPhase3ForwardUpdateGuardKeepsStorageIdentity(t *testing.T) {
	h := openR1B3Handler(t, "update-guard.db")
	_, f := seedGostTunnelWithForward(t, h)
	const cb = "phase3_update_guard"
	if err := h.repo.DB().Callback().Query().Before("gorm:query").Register(cb, func(tx *gorm.DB) {
		if tx.Statement.Table == "forward" {
			tx.AddError(errors.New(phase3StorageMarker))
		}
	}); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = h.repo.DB().Callback().Query().Remove(cb) })
	rec := httptest.NewRecorder()
	h.forwardUpdate(rec, newAuthenticatedJSONRequest(t, map[string]interface{}{"id": f.ID, "name": "renamed"}))
	assertGenericInternalError(t, rec)
}
