package handler

import (
	"errors"
	"net/http/httptest"
	"strings"
	"testing"

	"go-backend/internal/store/model"
	"gorm.io/gorm"
)

// Exercise the real create/update receipt after the tunnel transaction
// commits. TLS readiness remains fail-closed while storage diagnostics stay
// in server logs, including the final batch read after successful issue ACKs.
func TestAuditTunnelTLSStorageErrorsStayOutOfReceipts(t *testing.T) {
	for _, update := range []bool{false, true} {
		for _, batch := range []bool{false, true} {
			name := "create/issued"
			if update {
				name = "update/issued"
			}
			if batch {
				name = strings.Replace(name, "issued", "ready-batch", 1)
			}
			t.Run(name, func(t *testing.T) {
				h := setupK9Handler(t)
				if update {
					seedK9Type2Tunnel(t, h, 88, "tls-error", 36008, 35009)
				}
				const marker = "private-node-tunnel-tls-storage-timeout-diagnostic"
				hits := 0
				fake := &fakeTunnelTLSSender{}
				if batch {
					h.tunnelTLSCommandSender = fake.send
					const callback = "audit_tls_ready_receipt_failure"
					if err := h.repo.DB().Callback().Query().Before("gorm:query").Register(callback, func(tx *gorm.DB) {
						if _, ok := tx.Statement.Dest.(*[]model.NodeTunnelTLS); ok {
							hits++
							tx.AddError(errors.New(marker))
						}
					}); err != nil {
						t.Fatal(err)
					}
					t.Cleanup(func() { _ = h.repo.DB().Callback().Query().Remove(callback) })
				} else {
					h.nodeTunnelTLSRowReader = func(int64) (*model.NodeTunnelTLS, error) {
						hits++
						return nil, errors.New(marker)
					}
				}
				body := map[string]interface{}{
					"name": "tls-error", "type": 2, "status": 1,
					"inNodeId":  []map[string]interface{}{{"nodeId": 10, "protocol": "tls"}},
					"outNodeId": []map[string]interface{}{{"nodeId": 11, "protocol": "tls"}},
				}
				rec := httptest.NewRecorder()
				if update {
					body["id"] = 88
					h.tunnelUpdate(rec, newAuthenticatedJSONRequest(t, body))
				} else {
					h.tunnelCreate(rec, newAuthenticatedJSONRequest(t, body))
				}
				if hits == 0 {
					t.Fatalf("fault did not reach TLS state lookup: %s", rec.Body.String())
				}
				if batch && fake.issueCalls != 2 {
					t.Fatalf("final batch failure must follow two successful issue ACKs: %d", fake.issueCalls)
				}
				if strings.Contains(rec.Body.String(), marker) {
					t.Fatalf("TLS repository diagnostic escaped: %s", rec.Body.String())
				}
				assertGenericInternalError(t, rec)
			})
		}
	}
}

// Storage diagnostics may themselves contain the words used by the legacy
// diagnosis business-error dispatch. The typed storage guard must win.
func TestAuditForwardDiagnosisStorageGuardPrecedesMessageMatching(t *testing.T) {
	for _, word := range []string{"不存在", "不能为空", "错误"} {
		t.Run(word, func(t *testing.T) {
			h, r := newPanelsecHandler(t)
			_, forward := seedGostTunnelWithForward(t, h)
			marker := "private-storage-" + word + "-diagnostic"
			hits := 0
			const callback = "audit_forward_diagnosis_storage_failure"
			if err := r.DB().Callback().Query().Before("gorm:query").Register(callback, func(tx *gorm.DB) {
				if tx.Statement.Table == "chain_tunnel" {
					hits++
					tx.AddError(errors.New(marker))
				}
			}); err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { _ = r.DB().Callback().Query().Remove(callback) })
			rec := httptest.NewRecorder()
			h.forwardDiagnose(rec, newAuthenticatedJSONRequest(t, map[string]interface{}{"forwardId": forward.ID}))
			if hits == 0 {
				t.Fatalf("diagnosis fault was not reached: %s", rec.Body.String())
			}
			assertGenericInternalError(t, rec)
		})
	}
}
