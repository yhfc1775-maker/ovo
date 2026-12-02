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

// EF-N1: a node whose expiry is still in the future must NOT be
// pushed forward by the renewal job; an overdue node in the same run
// still advances by exactly one cycle. Repro: monthly node expiring
// 2026-12-12 was pushed to 2027-01-12 by a 2026-12-02 run, while the
// overdue 2026-11-22 node correctly moved to 2026-12-22.
func TestRunNodeRenewalCycleJob_LeavesNotDueAnchorUnchanged(t *testing.T) {
	dbPath := t.TempDir() + "/renewal-notdue-test.db"
	r, err := repo.Open(dbPath)
	if err != nil {
		t.Fatalf("open repo: %v", err)
	}
	t.Cleanup(func() {
		_ = r.Close()
	})

	now := time.Date(2026, 12, 2, 12, 0, 0, 0, time.UTC)
	nowMs := now.UnixMilli()
	insertNode := func(id int64, name, cycle string, expiry time.Time) {
		t.Helper()
		if err := r.DB().Exec(`
			INSERT INTO node (id, name, secret, server_ip, port, http, tls, socks, created_time, status, renewal_cycle, expiry_time)
			VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)
		`, id, name, "test-secret", "192.168.1.1", "1000-65535", 1, 1, 1, nowMs, 1, cycle, expiry.UnixMilli()).Error; err != nil {
			t.Fatalf("insert test node %s: %v", name, err)
		}
	}
	notDueID := int64(201)
	notDueExpiry := time.Date(2026, 12, 12, 12, 0, 0, 0, time.UTC)
	insertNode(notDueID, "not-due-node", "month", notDueExpiry)
	overdueID := int64(202)
	overdueExpiry := time.Date(2026, 11, 22, 12, 0, 0, 0, time.UTC)
	insertNode(overdueID, "overdue-node", "month", overdueExpiry)

	h := &Handler{repo: r}
	h.runNodeRenewalCycleJob(now)

	queryExpiry := func(id int64) int64 {
		t.Helper()
		var anchor sql.NullInt64
		if err := r.DB().Raw(`SELECT expiry_time FROM node WHERE id = ?`, id).Row().Scan(&anchor); err != nil {
			t.Fatalf("query expiry_time node %d: %v", id, err)
		}
		if !anchor.Valid {
			t.Fatalf("node %d expiry_time is NULL", id)
		}
		return anchor.Int64
	}
	if got := queryExpiry(notDueID); got != notDueExpiry.UnixMilli() {
		t.Fatalf("not-due node expiry moved: got %d (%s), want %d (2026-12-12 unchanged)",
			got, time.UnixMilli(got).UTC().Format(time.RFC3339), notDueExpiry.UnixMilli())
	}
	wantOverdue := time.Date(2026, 12, 22, 12, 0, 0, 0, time.UTC).UnixMilli()
	if got := queryExpiry(overdueID); got != wantOverdue {
		t.Fatalf("overdue node expiry = %d, want %d (2026-12-22)", got, wantOverdue)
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
