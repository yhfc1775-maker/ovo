package handler

import (
	"bytes"
	"log"
	"strconv"
	"strings"
	"testing"
	"time"

	"go-backend/internal/store/model"
)

// EF-N6：日报投递成功后推进快照与 daily_last 失败不得静默吞错。
// 两次推进已合并为一次 UpsertConfigs 事务（同生同灭）；失败记日志
// 并保留 pending，下轮同小时 tick 重试——投递经 R2X-018 指纹去重
// （30 分钟窗内同文案被抑制）只重试推进，不重复送达。
func TestEFN6DailyAdvanceFailureKeepsPending(t *testing.T) {
	tg := newB10Chan(t, true)
	wh := newB10Chan(t, false)
	h, r := setupB10DualHandler(t, tg, wh)
	// 与 R2B10 日报测试同法：把 now 固定到本小时 30 分，避免 :59
	// 启动时 now.Add(1m) 跨小时、maybeDailyReport 因小时不符提前返回。
	t0 := time.Now()
	now := time.Date(t0.Year(), t0.Month(), t0.Day(), t0.Hour(), 30, 0, 0, t0.Location())
	today := now.Format("2006-01-02")
	gb := int64(1024 * 1024 * 1024)
	row := &model.NodeInbound{Name: "日报入站", Protocol: "ss", Listen: "203.0.113.9", Port: 8388,
		Enabled: 1, UploadBytes: 10 * gb, CreatedTime: now.UnixMilli(), UpdatedTime: now.UnixMilli()}
	if err := r.DB().Create(row).Error; err != nil {
		t.Fatalf("create inbound: %v", err)
	}
	if err := r.UpsertConfig(notifyConfigDailyHour, strconv.Itoa(now.Hour()), now.UnixMilli()); err != nil {
		t.Fatal(err)
	}
	if err := r.UpsertConfig(notifyConfigDailySnapshot, "0", now.UnixMilli()); err != nil {
		t.Fatal(err)
	}
	h.invalidateNotifyConfigCache()

	// 注入推进写失败：只挡日报两枚配置键的 INSERT/UPDATE，其余读写照常。
	for _, trig := range []string{
		`CREATE TRIGGER efn6_block_daily_insert BEFORE INSERT ON vite_config WHEN NEW.name IN ('notify_daily_inbound_total','notify_daily_last') BEGIN SELECT RAISE(ABORT, 'efn6 injected advance failure'); END`,
		`CREATE TRIGGER efn6_block_daily_update BEFORE UPDATE ON vite_config WHEN NEW.name IN ('notify_daily_inbound_total','notify_daily_last') BEGIN SELECT RAISE(ABORT, 'efn6 injected advance failure'); END`,
	} {
		if err := r.DB().Exec(trig).Error; err != nil {
			t.Fatalf("create trigger: %v", err)
		}
	}

	var logBuf bytes.Buffer
	oldLog := log.Writer()
	log.SetOutput(&logBuf)
	t.Cleanup(func() { log.SetOutput(oldLog) })

	// 投递本身成功（两通道各收 1 份），推进写失败。
	h.maybeDailyReport(now)
	if got := tg.count(); got != 1 {
		t.Fatalf("telegram daily deliveries = %d, want 1", got)
	}
	if got := wh.count(); got != 1 {
		t.Fatalf("webhook daily deliveries = %d, want 1", got)
	}
	// 快照与 daily_last 都不得推进（事务同生同灭）。
	if cfg, err := r.GetConfigByName(notifyConfigDailySnapshot); err != nil || cfg == nil || cfg.Value != "0" {
		t.Fatalf("snapshot advanced despite failed advance: %v, %v", cfg, err)
	}
	if cfg, err := r.GetConfigByName(notifyConfigDailyLast); err == nil && cfg != nil && cfg.Value != "" {
		t.Fatalf("daily_last advanced despite failed advance: %q", cfg.Value)
	}
	// pending 保留（下轮重试），失败记了日志。
	h.dailyMu.Lock()
	pending := h.dailyPending
	h.dailyMu.Unlock()
	if pending == nil || pending.date != today {
		t.Fatalf("pending must be kept after failed advance, got %+v", pending)
	}
	if !strings.Contains(logBuf.String(), "maybeDailyReport: daily advance failed") || !strings.Contains(logBuf.String(), "pending kept for retry") {
		t.Fatalf("advance failure must be logged, got: %q", logBuf.String())
	}

	// 撤掉注入：下轮重试只推进、不重发（指纹去重吸收同文案）。
	for _, name := range []string{"efn6_block_daily_insert", "efn6_block_daily_update"} {
		if err := r.DB().Exec("DROP TRIGGER IF EXISTS " + name).Error; err != nil {
			t.Fatalf("drop trigger %s: %v", name, err)
		}
	}
	h.maybeDailyReport(now.Add(time.Minute))
	if tg.count() != 1 || wh.count() != 1 {
		t.Fatalf("retry after failed advance must not redeliver: tg=%d wh=%d", tg.count(), wh.count())
	}
	if cfg, err := r.GetConfigByName(notifyConfigDailySnapshot); err != nil || cfg == nil || cfg.Value != strconv.FormatInt(10*gb, 10) {
		t.Fatalf("snapshot after retry = %v, %v", cfg, err)
	}
	if cfg, err := r.GetConfigByName(notifyConfigDailyLast); err != nil || cfg == nil || cfg.Value != today {
		t.Fatalf("daily_last after retry = %v, %v", cfg, err)
	}
	h.dailyMu.Lock()
	pending = h.dailyPending
	h.dailyMu.Unlock()
	if pending != nil {
		t.Fatalf("pending must be cleared after successful advance, got %+v", pending)
	}
	// 同日不再重发。
	h.maybeDailyReport(now.Add(2 * time.Minute))
	if tg.count() != 1 || wh.count() != 1 {
		t.Fatalf("daily report repeated same day: tg=%d wh=%d", tg.count(), wh.count())
	}
}
