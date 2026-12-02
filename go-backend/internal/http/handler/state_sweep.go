package handler

import (
	"log"
	"time"

	"go-backend/internal/store/repo"
)

// R2-038（B-traffic B-T-03 实例①② ＋ BD-02）：事件型状态只挂在
// 删除/复用事件上回收、无周期收敛——存活节点的孤儿状态行与
// 节点封禁集残留单调累积。本文件是维护轮里的周期对账清扫：
//   ① traffic_stream_cursor 孤儿行按 updated_time 保留期删除
//      （repo.DeleteStaleTrafficStreamCursors）；
//   ② ovo_quota 封禁集中已删转发的残留端口，按节点当前转发
//      全集对账移除（nft_blocked_sweep.go）；
//   ③ flow_legacy_batch_dedupe 过期登记按 24h 保留窗全局删除
//      （repo.DeleteStaleFlowLegacyBatchDedupe；FIX-CASCADE /
//      R2-E3-F01——删节点级联已补按 node_id 删除，本项覆盖节点
//      升级为带 seq 上报后 legacy 领取永不再触发的残留）。
//   ④ idempotency_receipt 过期回执按 10 分钟 TTL 全局删除
//      （repo.DeleteExpiredIdempotencyReceipts；P2-5——查时命中
//      过期行已顺带删除，本项覆盖再无同键请求到达的残留行）。
//
// 与 R2-019 的口径区别（同为错误处理、方向相反且都正确）：入账
// 面的 fail-soft 会把 DB 错误转成「已确认的空入账」、静默丢数，
// 必须 fail-closed；清扫是卫生面，单点失败的后果只是残留多留
// 一轮、下轮再清，故此处 fail-soft 是对的——逐项记日志、互不
// 拖累、绝不阻塞维护轮其余环节。清扫幂等：无残留时零写操作。

// trafficStreamCursorRetention 是游标行保留期：活跃 stream 每批
// 入账都刷新 updated_time，7 天无入账的 stream 视为已弃（删除
// 安全性见 repo.DeleteStaleTrafficStreamCursors 的注释）。
const trafficStreamCursorRetention = 7 * 24 * time.Hour

// eventStateSweepInterval 是清扫的最低间隔：维护轮每分钟跑一
// 轮，清扫本身小时级足够（残留增速为每节点每次 stream 重置一
// 行、每删一条暂停转发至多一个端口）。
var eventStateSweepInterval = time.Hour

// sweepEventStates 是维护轮的清扫入口（小时级门，标记先行：
// 本轮清扫失败也不在下一分钟立刻重试）。
func (h *Handler) sweepEventStates(now time.Time) {
	if h == nil || h.repo == nil {
		return
	}
	h.stateSweepMu.Lock()
	if !h.stateSweepLast.IsZero() && now.Sub(h.stateSweepLast) < eventStateSweepInterval {
		h.stateSweepMu.Unlock()
		return
	}
	h.stateSweepLast = now
	h.stateSweepMu.Unlock()

	h.sweepStaleTrafficStreamCursors(now)
	h.sweepStaleFlowLegacyBatchDedupe(now)
	h.sweepExpiredIdempotencyReceipts(now)
	h.sweepOrphanedBlockedPorts()
}

func (h *Handler) sweepStaleTrafficStreamCursors(now time.Time) {
	cutoffMs := now.Add(-trafficStreamCursorRetention).UnixMilli()
	deleted, err := h.repo.DeleteStaleTrafficStreamCursors(cutoffMs)
	if err != nil {
		log.Printf("traffic stream cursor sweep failed err=%v", err)
		return
	}
	if deleted > 0 {
		log.Printf("traffic stream cursor sweep deleted=%d cutoff_ms=%d", deleted, cutoffMs)
	}
}

// sweepExpiredIdempotencyReceipts 全局清扫 TTL 窗口外的幂等回执
// （P2-5）：判据与 GetIdempotencyReceipt 的查时清理同一口径
// （expires_at <= now）；窗口内行不动（仍是重启后回放的判据）。
// 清扫是卫生面：失败只记日志、下轮再清，不阻塞维护轮其余环节。
func (h *Handler) sweepExpiredIdempotencyReceipts(now time.Time) {
	deleted, err := h.repo.DeleteExpiredIdempotencyReceipts(now.UnixMilli())
	if err != nil {
		log.Printf("idempotency receipt sweep failed err=%v", err)
		return
	}
	if deleted > 0 {
		log.Printf("idempotency receipt sweep deleted=%d cutoff_ms=%d", deleted, now.UnixMilli())
	}
}

// sweepStaleFlowLegacyBatchDedupe 全局清扫 24h 保留窗外的 legacy
// 批次去重登记（FIX-CASCADE / R2-E3-F01）：判据与领取路径的顺带
// 清理同一常量（repo.FlowLegacyBatchDedupeRetention）。
func (h *Handler) sweepStaleFlowLegacyBatchDedupe(now time.Time) {
	cutoffMs := now.UnixMilli() - repo.FlowLegacyBatchDedupeRetention
	deleted, err := h.repo.DeleteStaleFlowLegacyBatchDedupe(cutoffMs)
	if err != nil {
		log.Printf("flow legacy batch dedupe sweep failed err=%v", err)
		return
	}
	if deleted > 0 {
		log.Printf("flow legacy batch dedupe sweep deleted=%d cutoff_ms=%d", deleted, cutoffMs)
	}
}
