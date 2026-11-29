package repo

import (
	"go-backend/internal/store/model"
	"math"
	"math/big"
	"testing"
)

func TestAudit2135SaturatingSubMatchesExactArithmetic(t *testing.T) {
	for _, a := range []int64{math.MinInt64, -1, 0, 1, math.MaxInt64} {
		for _, b := range []int64{math.MinInt64, -1, 0, 1, math.MaxInt64} {
			exact := new(big.Int).Sub(big.NewInt(a), big.NewInt(b))
			want := exact.Int64()
			if exact.Cmp(big.NewInt(math.MaxInt64)) > 0 {
				want = math.MaxInt64
			}
			if exact.Cmp(big.NewInt(math.MinInt64)) < 0 {
				want = math.MinInt64
			}
			if got := SaturatingSubInt64(a, b); got != want {
				t.Fatalf("%d-%d = %d want %d", a, b, got, want)
			}
		}
	}
}
func TestAudit2135StatisticsAggregatesSaturate(t *testing.T) {
	r, err := Open(t.TempDir() + "/aggregate.db")
	if err != nil {
		t.Fatal(err)
	}
	defer r.Close()
	for _, sum := range []func(int64) (int64, error){r.SumStatisticsFlowsSince, r.SumStatisticsFlowSince} {
		if got, e := sum(100); e != nil || got != 0 {
			t.Fatalf("empty = %d %v", got, e)
		}
	}
	for _, flow := range []int64{math.MaxInt64, 1} {
		if err := r.CreateStatisticsFlow(1, flow, flow, "12:00", 100); err != nil {
			t.Fatal(err)
		}
	}
	for _, sum := range []func(int64) (int64, error){r.SumStatisticsFlowsSince, r.SumStatisticsFlowSince} {
		if got, e := sum(100); e != nil || got != math.MaxInt64 {
			t.Fatalf("large sum = %d %v", got, e)
		}
		if got, e := sum(101); e != nil || got != 0 {
			t.Fatalf("range filter = %d %v", got, e)
		}
	}
	if err := r.DB().Create(&model.NodeInbound{NodeID: 1, KernelID: 1, Port: 12345, UploadBytes: math.MaxInt64, DownloadBytes: 1}).Error; err != nil {
		t.Fatal(err)
	}
	if got, e := r.SumInboundTraffic(); e != nil || got != math.MaxInt64 {
		t.Fatalf("inbound sum = %d %v", got, e)
	}
}

func TestAudit2135TunnelMetricReadAndMigrationSaturate(t *testing.T) {
	r, err := Open(t.TempDir() + "/tunnel-sum.db")
	if err != nil {
		t.Fatal(err)
	}
	defer r.Close()
	for _, node := range []int64{1, 2} {
		value := int64(math.MaxInt64)
		if node == 2 {
			value = 1
		}
		if err := r.DB().Create(&model.TunnelMetric{TunnelID: 1, NodeID: node, Timestamp: 100, BytesIn: value, BytesOut: value, Connections: value, Errors: value, AvgLatencyMs: float64(node * 10)}).Error; err != nil {
			t.Fatal(err)
		}
	}
	got, err := r.GetTunnelMetricsAggregated(1, 100, 100)
	if err != nil || len(got) != 1 || got[0].BytesIn != math.MaxInt64 || got[0].BytesOut != math.MaxInt64 || got[0].Connections != math.MaxInt64 || got[0].Errors != math.MaxInt64 || got[0].AvgLatencyMs != 15 {
		t.Fatalf("read: %+v %v", got, err)
	}
	if err := r.DB().Exec("DROP INDEX uidx_tunnel_metric_bucket").Error; err != nil {
		t.Fatal(err)
	}
	if err := r.DB().Create(&model.TunnelMetric{TunnelID: 1, NodeID: 1, Timestamp: 100, BytesIn: 1, BytesOut: 1, Connections: 1, Errors: 1, AvgLatencyMs: 30}).Error; err != nil {
		t.Fatal(err)
	}
	if err := migrateTunnelMetricBucketUniqueIndex(r.DB()); err != nil {
		t.Fatal(err)
	}
	var row model.TunnelMetric
	if err := r.DB().Where("node_id = 1").First(&row).Error; err != nil {
		t.Fatal(err)
	}
	if row.BytesIn != math.MaxInt64 || row.BytesOut != math.MaxInt64 || row.Connections != math.MaxInt64 || row.Errors != math.MaxInt64 || row.AvgLatencyMs != 20 {
		t.Fatalf("migration: %+v", row)
	}
	var count int64
	r.DB().Model(&model.TunnelMetric{}).Count(&count)
	if count != 2 {
		t.Fatalf("dedupe kept %d rows", count)
	}
	if err := migrateTunnelMetricBucketUniqueIndex(r.DB()); err != nil {
		t.Fatalf("idempotency: %v", err)
	}
}
