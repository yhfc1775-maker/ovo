package handler

import (
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/pem"
	"testing"
	"time"

	"go-backend/internal/store/model"
	"go-backend/internal/store/repo"
	"go-backend/internal/ws"
)

func TestRunNodeRenewalCycleJob_AdvancesOverdueAnchorTimes(t *testing.T) {
	dbPath := t.TempDir() + "/renewal-test.db"
	r, err := repo.Open(dbPath)
	if err != nil {
		t.Fatalf("open repo: %v", err)
	}
	t.Cleanup(func() {
		_ = r.Close()
	})

	now := time.Date(2026, 3, 8, 12, 0, 0, 0, time.UTC)
	nowMs := now.UnixMilli()

	nodeID := int64(101)
	err = r.DB().Exec(`
		INSERT INTO node (id, name, secret, server_ip, port, http, tls, socks, created_time, status, renewal_cycle, expiry_time)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)
	`, nodeID, "no-cycle-node", "test-secret", "192.168.1.1", "1000-65535", 1, 1, 1, nowMs, 1, "", nil).Error
	if err != nil {
		t.Fatalf("insert test node: %v", err)
	}

	quarterNodeID := int64(102)
	err = r.DB().Exec(`
		INSERT INTO node (id, name, secret, server_ip, port, http, tls, socks, created_time, status, renewal_cycle, expiry_time)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)
	`, quarterNodeID, "quarter-node", "test-secret", "192.168.1.1", "1000-65535", 1, 1, 1, nowMs, 1, "quarter", now.AddDate(0, -4, 0).UnixMilli()).Error
	if err != nil {
		t.Fatalf("insert test node: %v", err)
	}

	h := &Handler{repo: r}
	h.runNodeRenewalCycleJob(now)

	var anchor sql.NullInt64
	err = r.DB().Raw(`SELECT expiry_time FROM node WHERE id = ?`, quarterNodeID).Row().Scan(&anchor)
	if err != nil {
		t.Fatalf("query expiry_time: %v", err)
	}

	expectedAnchor := now.AddDate(0, 2, 0).UnixMilli()
	if !anchor.Valid || anchor.Int64 != expectedAnchor {
		t.Fatalf("expected anchor %d (2026-05-08), got %d", expectedAnchor, anchor.Int64)
	}
}

func TestRunTunnelTLSRenewalJobReissuesReadyCertificateOnCAMismatch(t *testing.T) {
	r, err := repo.Open(t.TempDir() + "/tunnel-tls-renewal.db")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = r.Close() })
	node := &model.Node{ID: 77, Name: "tls-renew", Secret: "tls-renew-test", ServerIP: "203.0.113.77", Status: 1}
	if err := r.DB().Create(node).Error; err != nil {
		t.Fatal(err)
	}
	oldIssued := time.Now().Unix()
	if err := r.MarkNodeTunnelTLSReady(node.ID, "old-ca", "old-cert", "node-77.ovo.internal", oldIssued); err != nil {
		t.Fatal(err)
	}
	issued := 0
	h := &Handler{
		repo: r,
		tunnelTLSCommandSender: func(_ int64, command string, data interface{}, _ time.Duration) (ws.CommandResult, error) {
			if command != ws.TunnelTLSIssueCommand {
				t.Fatalf("command = %q, want TunnelTLSIssue", command)
			}
			issued++
			payload := data.(map[string]interface{})
			fingerprint := func(name string) string {
				block, _ := pem.Decode([]byte(payload[name].(string)))
				sum := sha256.Sum256(block.Bytes)
				return hex.EncodeToString(sum[:])
			}
			return ws.CommandResult{Success: true, Data: map[string]interface{}{
				"caSha256": fingerprint("caCertPem"), "certSha256": fingerprint("nodeCertPem"),
			}}, nil
		},
	}
	h.runTunnelTLSRenewalJob(time.Now())
	state, err := r.GetNodeTunnelTLS(node.ID)
	if err != nil || state == nil || issued != 1 || state.CASha256 == "old-ca" || state.CertSha256 == "old-cert" || state.IssuedAt < oldIssued {
		t.Fatalf("renewal state=%+v issued=%d err=%v", state, issued, err)
	}
}
