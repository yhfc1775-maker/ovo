package repo

import (
	"fmt"
	"log"
	"regexp"
	"strings"
	"time"

	"gorm.io/gorm"
	"gorm.io/gorm/clause"
)

const migrationPortMuxVersion = "port_mux_v2_protocol_unique"
const muxInboundDuplicateGroupsSQL = `SELECT COUNT(*) FROM (SELECT 1 FROM node_inbound WHERE kernel_id > 0 GROUP BY node_id, port, protocol, transport, mux_port HAVING COUNT(*) > 1) AS duplicate_groups`

// SQL is a fallback guard: protocol+transport permits disjoint TCP/UDP
// listeners, including Mieru's two transports; mux_port permits distinct
// SNI targets on one public port. Exact network overlaps are checked by the
// shared port predicate under the node allocation lock, before saving.
type muxInboundIndex struct {
	NodeID    int64  `gorm:"index:idx_node_inbound_node_port,unique,where:kernel_id > 0,priority:1"`
	Port      int    `gorm:"index:idx_node_inbound_node_port,unique,where:kernel_id > 0,priority:2"`
	Protocol  string `gorm:"index:idx_node_inbound_node_port,unique,where:kernel_id > 0,priority:3"`
	Transport string `gorm:"index:idx_node_inbound_node_port,unique,where:kernel_id > 0,priority:4"`
	MuxPort   int    `gorm:"index:idx_node_inbound_node_port,unique,where:kernel_id > 0,priority:5"`
}

func (muxInboundIndex) TableName() string { return "node_inbound" }

var muxInboundIndexKey = regexp.MustCompile(`(?i)\(\s*"?node_id"?\s*,\s*"?port"?\s*,\s*"?protocol"?\s*,\s*"?transport"?\s*,\s*"?mux_port"?\s*\)`)

func nodeInboundIndexIsMuxAware(def string) bool {
	// GORM quotes SQLite index columns with backticks and PostgreSQL
	// catalog definitions use double quotes.
	def = strings.ReplaceAll(def, "`", `"`)
	return strings.HasPrefix(strings.ToUpper(strings.TrimSpace(def)), "CREATE UNIQUE INDEX ") &&
		muxInboundIndexKey.MatchString(def) && nodeInboundIndexIsPartial(def)
}

// Preserve the existing index if the replacement or version write fails.
// Dirty databases keep all rows and remain visibly pending until repaired.
func migratePortMuxInboundUnique(db *gorm.DB) error {
	return db.Transaction(func(tx *gorm.DB) error {
		def, exists, err := nodeInboundIndexDefinition(tx)
		if err != nil {
			return fmt.Errorf("migration %s: inspect index: %w", migrationPortMuxVersion, err)
		}
		if !exists || !nodeInboundIndexIsMuxAware(def) {
			if err := invalidateMissingIndexMigration(tx, migrationPortMuxVersion); err != nil {
				return err
			}
			var duplicates int64
			if err := tx.Raw(muxInboundDuplicateGroupsSQL).Scan(&duplicates).Error; err != nil {
				return fmt.Errorf("migration %s precheck: %w", migrationPortMuxVersion, err)
			}
			if duplicates > 0 {
				log.Printf("migration %s: PRECHECK FAILED - %d duplicate (node_id, port, protocol, transport, mux_port) groups; 清理重复的内核入站后重启面板", migrationPortMuxVersion, duplicates)
				return nil
			}
			if exists {
				if err := tx.Migrator().DropIndex(&muxInboundIndex{}, nodeInboundIndexName); err != nil {
					return err
				}
			}
			if err := tx.Migrator().CreateIndex(&muxInboundIndex{}, nodeInboundIndexName); err != nil {
				return err
			}
		}
		return tx.Clauses(clause.OnConflict{DoNothing: true}).Create(&schemaMigration{
			Version: migrationPortMuxVersion, AppliedAt: time.Now().Unix(),
		}).Error
	})
}
