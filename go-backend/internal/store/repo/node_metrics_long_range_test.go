package repo

import (
	"testing"
	"time"

	"go-backend/internal/store/model"
)

// F13 regression: downsampling must carry every resource field instead of
// silently scanning the zero value for fields added after the original query.
func TestGetNodeMetricsLongRangeKeepsResourceFields(t *testing.T) {
	r, err := Open(":memory:")
	if err != nil {
		t.Fatalf("open repo: %v", err)
	}
	defer r.Close()

	now := time.Now().UnixMilli()
	rows := []*model.NodeMetric{
		{NodeID: 1, Timestamp: now - 2*60*60*1000, ConntrackCount: 80, ConntrackMax: 4096, AgentRSSBytes: 4096, MemTotalBytes: 16384, ActiveSessions: 9, BudgetRejectedTotal: 3, BudgetEvictedTotal: 2},
		{NodeID: 1, Timestamp: now - 90*60*1000, ConntrackCount: 100, ConntrackMax: 4096, AgentRSSBytes: 8192, MemTotalBytes: 16384, ActiveSessions: 11, BudgetRejectedTotal: 5, BudgetEvictedTotal: 4},
	}
	if err := r.InsertNodeMetricBatch(rows); err != nil {
		t.Fatalf("insert metrics: %v", err)
	}

	got, err := r.GetNodeMetrics(1, now-3*60*60*1000, now+1000)
	if err != nil {
		t.Fatalf("get long-range metrics: %v", err)
	}
	if len(got) == 0 {
		t.Fatal("expected at least one downsampled metric")
	}
	seenFirst, seenSecond := false, false
	for _, m := range got {
		if m.ConntrackCount > 0 && m.AgentRSSBytes > 0 && m.ActiveSessions > 0 && m.MemTotalBytes == 16384 {
			seenFirst = true
		}
		if m.BudgetRejectedTotal == 5 && m.BudgetEvictedTotal == 4 {
			seenSecond = true
		}
	}
	if !seenFirst || !seenSecond {
		t.Fatalf("resource fields were lost during aggregation: %#v", got)
	}
}
