package contract_test

import (
	"go-backend/internal/store/model"
	"go-backend/internal/store/repo"
	"os"
	"reflect"
	"testing"
)

func TestAudit2135MetricAggregationDialects(t *testing.T) {
	for _, dialect := range []string{"sqlite", "postgres"} {
		t.Run(dialect, func(t *testing.T) {
			var r *repo.Repository
			if dialect == "postgres" {
				r = openCounterContractRepo(t)
			} else {
				var err error
				r, err = repo.Open(t.TempDir() + "/metric.db")
				if err != nil {
					t.Fatal(err)
				}
				t.Cleanup(func() { r.Close() })
			}
			// A two-hour query has 14400ms buckets. These two samples are in
			// the same bucket, giving exact independent expected AVG/MAX values.
			const start, end = int64(0), int64(7200000)
			rows := []*model.NodeMetric{
				{NodeID: 900, Timestamp: 144001, ConntrackCount: 80, ConntrackMax: 1000, AgentRSSBytes: 4096, MemTotalBytes: 16384, ActiveSessions: 8, BudgetRejectedTotal: 3, BudgetEvictedTotal: 2},
				{NodeID: 900, Timestamp: 144002, ConntrackCount: 100, ConntrackMax: 2000, AgentRSSBytes: 8192, MemTotalBytes: 32768, ActiveSessions: 12, BudgetRejectedTotal: 5, BudgetEvictedTotal: 4},
			}
			if e := r.InsertNodeMetricBatch(rows); e != nil {
				t.Fatal(e)
			}
			got, e := r.GetNodeMetrics(900, start, end)
			if e != nil || len(got) != 1 {
				t.Fatalf("downsample: len=%d %v", len(got), e)
			}
			want := model.NodeMetric{NodeID: 900, Timestamp: 144000, ConntrackCount: 90, ConntrackMax: 2000, AgentRSSBytes: 6144, MemTotalBytes: 32768, ActiveSessions: 10, BudgetRejectedTotal: 5, BudgetEvictedTotal: 4}
			if !reflect.DeepEqual(got[0], want) {
				t.Fatalf("aggregation differs: got %+v want %+v", got[0], want)
			}
			raw, e := r.GetNodeMetrics(900, 144000, 145000)
			if e != nil || len(raw) != 2 || raw[0].AgentRSSBytes != 4096 || raw[1].ActiveSessions != 12 {
				t.Fatalf("raw range changed: %+v %v", raw, e)
			}
			if e := r.InsertNodeMetric(&model.NodeMetric{NodeID: 901, Timestamp: 144001}); e != nil {
				t.Fatal(e)
			}
			legacy, e := r.GetNodeMetrics(901, start, end)
			if e != nil || len(legacy) != 1 || legacy[0].MemTotalBytes != 0 || legacy[0].ConntrackMax != 0 {
				t.Fatalf("legacy unavailable sentinel changed: %+v %v", legacy, e)
			}
			if e := r.CreateStatisticsFlow(900, 1<<63-1, 0, "00:00", 1); e != nil {
				t.Fatal(e)
			}
			if e := r.CreateStatisticsFlow(900, 1, 0, "00:00", 1); e != nil {
				t.Fatal(e)
			}
			if total, e := r.SumStatisticsFlowSince(1); e != nil || total != 1<<63-1 {
				t.Fatalf("SQL total overflow: %d %v", total, e)
			}
			for _, node := range []int64{1, 2} {
				value := int64(1<<63 - 1)
				if node == 2 {
					value = 1
				}
				if e := r.DB().Create(&model.TunnelMetric{TunnelID: 900, NodeID: node, Timestamp: 100, BytesIn: value, BytesOut: value, Connections: value, Errors: value, AvgLatencyMs: float64(node * 10)}).Error; e != nil {
					t.Fatal(e)
				}
			}
			tunnel, e := r.GetTunnelMetricsAggregated(900, 100, 100)
			if e != nil || len(tunnel) != 1 || tunnel[0].BytesIn != 1<<63-1 || tunnel[0].BytesOut != 1<<63-1 || tunnel[0].Connections != 1<<63-1 || tunnel[0].Errors != 1<<63-1 || tunnel[0].AvgLatencyMs != 15 {
				t.Fatalf("tunnel aggregate: %+v %v", tunnel, e)
			}
			if e := r.DB().Exec("DROP INDEX uidx_tunnel_metric_bucket").Error; e != nil {
				t.Fatal(e)
			}
			if e := r.DB().Create(&model.TunnelMetric{TunnelID: 900, NodeID: 1, Timestamp: 100, BytesIn: 1, BytesOut: 1, Connections: 1, Errors: 1, AvgLatencyMs: 30}).Error; e != nil {
				t.Fatal(e)
			}
			if e := r.DB().Exec("UPDATE schema_version SET version = 5").Error; e != nil {
				t.Fatal(e)
			}
			var reopened *repo.Repository
			if dialect == "postgres" {
				var schema string
				if e := r.DB().Raw("SELECT current_schema()").Scan(&schema).Error; e != nil {
					t.Fatal(e)
				}
				dsn, e := withSearchPath(os.Getenv("OVO_POSTGRES_TEST_DSN"), schema)
				if e != nil {
					t.Fatal(e)
				}
				reopened, e = repo.OpenPostgres(dsn)
				if e != nil {
					t.Fatal(e)
				}
			} else {
				path := r.DBPath()
				r.Close()
				reopened, e = repo.Open(path)
				if e != nil {
					t.Fatal(e)
				}
			}
			t.Cleanup(func() { reopened.Close() })
			var migrated model.TunnelMetric
			if e := reopened.DB().Where("tunnel_id = 900 AND node_id = 1").First(&migrated).Error; e != nil {
				t.Fatal(e)
			}
			if migrated.BytesIn != 1<<63-1 || migrated.BytesOut != 1<<63-1 || migrated.Connections != 1<<63-1 || migrated.Errors != 1<<63-1 || migrated.AvgLatencyMs != 20 {
				t.Fatalf("migration: %+v", migrated)
			}

		})
	}
}
