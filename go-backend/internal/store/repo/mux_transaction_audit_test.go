package repo

import (
	"errors"
	"testing"

	"go-backend/internal/store/model"
	"gorm.io/gorm"
)

// Saving the mux record and the inbound loopback state must be one durable
// operation.  A failure in the second write used to leave the inbound marked
// as muxed while no node_port_mux row existed to serve it.
func TestSaveNodePortMuxWithInboundsRollsBackTogether(t *testing.T) {
	r, err := Open(t.TempDir() + "/mux-transaction.db")
	if err != nil {
		t.Fatal(err)
	}
	defer r.Close()

	const nodeID int64 = 71
	row := &model.NodeInbound{
		KernelID: 1,
		NodeID:   nodeID,
		Name:     "transactional inbound",
		Protocol: "vless",
		Listen:   "::",
		Port:     443,
	}
	if err := r.DB().Create(row).Error; err != nil {
		t.Fatal(err)
	}

	const callbackName = "audit_mux_transaction_create_failure"
	if err := r.DB().Callback().Create().Before("gorm:create").Register(callbackName, func(tx *gorm.DB) {
		if tx.Statement.Table == "node_port_mux" {
			tx.AddError(errors.New("injected mux write failure"))
		}
	}); err != nil {
		t.Fatal(err)
	}
	defer r.DB().Callback().Create().Remove(callbackName)

	err = r.SaveNodePortMuxWithInbounds(&model.NodePortMux{
		NodeID:  nodeID,
		Enabled: 1,
		Listen:  "::",
		Port:    443,
		Status:  "pending",
	}, map[int64]InboundMuxState{
		row.ID: {Port: 47071, AcceptProxy: 1},
	}, 1234)
	if err == nil {
		t.Fatal("expected mux write failure")
	}

	var got model.NodeInbound
	if err := r.DB().First(&got, row.ID).Error; err != nil {
		t.Fatal(err)
	}
	if got.MuxPort != 0 || got.AcceptProxyProtocol != 0 || got.UpdatedTime != 0 {
		t.Fatalf("inbound update escaped failed transaction: %+v", got)
	}
	mux, err := r.GetNodePortMux(nodeID)
	if err != nil {
		t.Fatal(err)
	}
	if mux != nil {
		t.Fatalf("mux row escaped failed transaction: %+v", mux)
	}
}

func TestMuxIndexMigrationRollsBackDDLAndReportsDirtyData(t *testing.T) {
	r, err := Open(t.TempDir() + "/mux-migration.db")
	if err != nil {
		t.Fatal(err)
	}
	defer r.Close()
	if err := rollbackV2NodeInboundPartialUnique(r.DB()); err != nil {
		t.Fatal(err)
	}
	before, _, err := nodeInboundIndexDefinition(r.DB())
	if err != nil {
		t.Fatal(err)
	}
	const callback = "audit_mux_migration_ledger_failure"
	if err := r.DB().Callback().Create().Before("gorm:create").Register(callback, func(tx *gorm.DB) {
		if tx.Statement.Table == "schema_migration" {
			tx.AddError(errors.New("injected migration ledger failure"))
		}
	}); err != nil {
		t.Fatal(err)
	}
	defer r.DB().Callback().Create().Remove(callback)
	if err := migratePortMuxInboundUnique(r.DB()); err == nil {
		t.Fatal("expected ledger failure")
	}
	r.DB().Callback().Create().Remove(callback)
	after, exists, err := nodeInboundIndexDefinition(r.DB())
	if err != nil || !exists || after != before {
		t.Fatalf("failed migration lost old index: before=%q after=%q error=%v", before, after, err)
	}
	if err := r.DB().Migrator().DropIndex(&model.NodeInbound{}, nodeInboundIndexName); err != nil {
		t.Fatal(err)
	}
	rows := []model.NodeInbound{
		{NodeID: 91, KernelID: 1, Port: 443, Name: "a", Protocol: "vless"},
		{NodeID: 91, KernelID: 1, Port: 443, Name: "b", Protocol: "vless"},
	}
	if err := r.DB().Create(&rows).Error; err != nil {
		t.Fatal(err)
	}
	if err := migratePortMuxInboundUnique(r.DB()); err != nil {
		t.Fatal(err)
	}
	if pending := r.PendingMigrations(); len(pending) != 1 || pending[0] != migrationPortMuxVersion {
		t.Fatalf("dirty mux index did not remain pending: %v", pending)
	}
	var count int64
	if err := r.DB().Model(&model.NodeInbound{}).Count(&count).Error; err != nil || count != 2 {
		t.Fatalf("migration changed dirty data: count=%d error=%v", count, err)
	}
	if err := r.DB().Delete(&rows[1]).Error; err != nil {
		t.Fatal(err)
	}
	if err := migratePortMuxInboundUnique(r.DB()); err != nil {
		t.Fatal(err)
	}
	if pending := r.PendingMigrations(); len(pending) != 0 {
		t.Fatalf("repaired mux index remained pending: %v", pending)
	}
}
