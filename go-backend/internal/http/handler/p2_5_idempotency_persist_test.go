package handler

import (
	"testing"
	"time"

	"go-backend/internal/store/repo"
)

// P2-5（2.1.39 终审重审）：completed 幂等回执落库回归。
//
// 修复前 idemStore 只是进程内 map：面板在 10 分钟窗口内重启后，
// 同键重试重新执行——创建类多建一条，轮换类二次轮换、让首轮刚
// 发出去的凭据立即作废。本批用“清内存、留库”模拟进程重启：
// 新 Handler 实例（同一 repo/同一库文件）对同键必须回放首轮
// 结果，不再执行。

// p25SimulateRestart 清空进程级全局内存 idemStore（新进程起
// 来时内存就是空的），库文件原样保留。只模拟重启，不动超时量。
func p25SimulateRestart() {
	idemStore.Lock()
	idemStore.entries = make(map[string]*idemEntry)
	idemStore.Unlock()
}

// 同键 10 分钟内回放首次成功结果，且重启（新实例读库）后同键
// 不再重新执行。覆盖创建类与三个轮换 scope 全集：
// forward:create、node:create（创建类代表）、inbound:regenerate、
// subscription:reset、inbound-sub-info:reset（轮换类三面）。
func TestP25_ReceiptReplayedAfterRestart(t *testing.T) {
	cases := []struct {
		scope string
		path  string
		key   string
	}{
		{"forward:create", "/api/v1/forward/create", "p25-restart-forward"},
		{"node:create", "/api/v1/node/create", "p25-restart-node"},
		{"inbound:regenerate", "/api/v1/inbound/regenerate", "p25-restart-regen"},
		{"subscription:reset", "/api/v1/subscription/reset", "p25-restart-subreset"},
		{"inbound-sub-info:reset", "/api/v1/inbound/sub/info", "p25-restart-subinfo"},
	}
	for _, tc := range cases {
		t.Run(tc.scope, func(t *testing.T) {
			p25SimulateRestart()
			t.Cleanup(p25SimulateRestart)
			r, h1 := r2b2Open(t)

			executed := 0
			first := r2b2Begin(h1, 7, tc.scope, tc.path, tc.key)
			if first.replayed {
				t.Fatal("first begin must be owner")
			}
			executed++
			_, _ = first.w.Write([]byte(r2b2OKBody))
			first.finish()

			// 回执已落库：直接读表核对 body 与过期时刻。
			rec, err := r.GetIdempotencyReceipt(7, tc.scope, "POST", tc.path, tc.key, time.Now().UnixMilli())
			if err != nil {
				t.Fatalf("GetIdempotencyReceipt: %v", err)
			}
			if rec == nil {
				t.Fatal("completed receipt was not persisted to idempotency_receipt")
			}
			if rec.Body != r2b2OKBody {
				t.Fatalf("persisted body = %q, want %q", rec.Body, r2b2OKBody)
			}
			if rec.Expires <= time.Now().UnixMilli() || rec.Expires > time.Now().Add(idempotencyTTL).UnixMilli() {
				t.Fatalf("persisted expires = %d, want within (now, now+10m]", rec.Expires)
			}

			// 模拟面板重启：内存清空，同一库文件起新 Handler。
			p25SimulateRestart()
			h2 := New(r, "test-secret")
			t.Cleanup(func() { h2.StopBackgroundJobs() })

			second := r2b2Begin(h2, 7, tc.scope, tc.path, tc.key)
			if !second.replayed {
				t.Fatal("after restart, same-key retry must replay from DB, not execute again")
			}
			if second.rec.Body.String() != r2b2OKBody {
				t.Fatalf("replayed body after restart = %q, want %q", second.rec.Body.String(), r2b2OKBody)
			}
			second.finish()
			if executed != 1 {
				t.Fatalf("executed = %d, want 1 (no second execution after restart)", executed)
			}
		})
	}
}

// 过期键重新执行：库里只有过期行时，begin 必须成为 owner（不回
// 放），且查时顺带删掉过期行（之后同键可再次正常落库）。
func TestP25_ExpiredReceiptReexecutes(t *testing.T) {
	p25SimulateRestart()
	t.Cleanup(p25SimulateRestart)
	r, h := r2b2Open(t)

	nowMs := time.Now().UnixMilli()
	if err := r.PutIdempotencyReceipt(&repo.IdempotencyReceipt{
		UserID: 7, Scope: "forward:create", Method: "POST",
		Path: "/api/v1/forward/create", Key: "p25-expired-key",
		Body: r2b2OKBody, Expires: nowMs - 1000,
	}); err != nil {
		t.Fatalf("seed expired receipt: %v", err)
	}

	first := r2b2Begin(h, 7, "forward:create", "/api/v1/forward/create", "p25-expired-key")
	if first.replayed {
		t.Fatal("expired receipt must not replay; begin must be owner")
	}
	if got, err := r.GetIdempotencyReceipt(7, "forward:create", "POST", "/api/v1/forward/create", "p25-expired-key", nowMs); err != nil || got != nil {
		t.Fatalf("expired row must be deleted on lookup: got=%+v err=%v", got, err)
	}

	// 重新执行成功后落新回执：同键再次重试回放新结果。
	_, _ = first.w.Write([]byte(r2b2OKBody2))
	first.finish()
	second := r2b2Begin(h, 7, "forward:create", "/api/v1/forward/create", "p25-expired-key")
	if !second.replayed || second.rec.Body.String() != r2b2OKBody2 {
		t.Fatalf("after re-execution, same-key retry must replay the new result: replayed=%v body=%q",
			second.replayed, second.rec.Body.String())
	}
	second.finish()
}

// 失败结果不落库：首请求失败后重启，同键重试必须真正执行
// （不回放失败回执、不被失败结果拦住）。
func TestP25_FailedResultNotPersistedAcrossRestart(t *testing.T) {
	p25SimulateRestart()
	t.Cleanup(p25SimulateRestart)
	r, h1 := r2b2Open(t)

	first := r2b2Begin(h1, 7, "subscription:reset", "/api/v1/subscription/reset", "p25-fail-key")
	if first.replayed {
		t.Fatal("first begin must be owner")
	}
	_, _ = first.w.Write([]byte(r2b2FailBody))
	first.finish()

	if rec, err := r.GetIdempotencyReceipt(7, "subscription:reset", "POST", "/api/v1/subscription/reset", "p25-fail-key", time.Now().UnixMilli()); err != nil || rec != nil {
		t.Fatalf("failed result must not be persisted: rec=%+v err=%v", rec, err)
	}

	p25SimulateRestart()
	h2 := New(r, "test-secret")
	t.Cleanup(func() { h2.StopBackgroundJobs() })
	second := r2b2Begin(h2, 7, "subscription:reset", "/api/v1/subscription/reset", "p25-fail-key")
	if second.replayed {
		t.Fatal("after restart, same-key retry of a failed first attempt must execute, not replay")
	}
	_, _ = second.w.Write([]byte(r2b2OKBody))
	second.finish()
}

// 过期清扫：维护轮清扫只删过期行，窗口内行不动。
func TestP25_ExpiredReceiptsSwept(t *testing.T) {
	p25SimulateRestart()
	t.Cleanup(p25SimulateRestart)
	r, h := r2b2Open(t)

	nowMs := time.Now().UnixMilli()
	expired := &repo.IdempotencyReceipt{
		UserID: 7, Scope: "forward:create", Method: "POST",
		Path: "/api/v1/forward/create", Key: "p25-sweep-expired",
		Body: r2b2OKBody, Expires: nowMs - 1000,
	}
	live := &repo.IdempotencyReceipt{
		UserID: 7, Scope: "forward:create", Method: "POST",
		Path: "/api/v1/forward/create", Key: "p25-sweep-live",
		Body: r2b2OKBody, Expires: nowMs + int64(5*time.Minute/time.Millisecond),
	}
	for _, rec := range []*repo.IdempotencyReceipt{expired, live} {
		if err := r.PutIdempotencyReceipt(rec); err != nil {
			t.Fatalf("seed receipt: %v", err)
		}
	}

	h.sweepExpiredIdempotencyReceipts(time.Now())

	if got, err := r.GetIdempotencyReceipt(7, "forward:create", "POST", "/api/v1/forward/create", "p25-sweep-expired", nowMs); err != nil || got != nil {
		t.Fatalf("expired row must be swept: got=%+v err=%v", got, err)
	}
	if got, err := r.GetIdempotencyReceipt(7, "forward:create", "POST", "/api/v1/forward/create", "p25-sweep-live", nowMs); err != nil || got == nil {
		t.Fatalf("live row must survive the sweep: got=%+v err=%v", got, err)
	}
}

// 轮换类二次执行被拦（端到端计数版）：subscription:reset 首轮
// 成功后，重启后的同键重试只回放、执行计数恒为 1——首轮刚发
// 出去的凭据不会被第二轮轮换作废。
func TestP25_RotationSecondExecutionBlockedAfterRestart(t *testing.T) {
	p25SimulateRestart()
	t.Cleanup(p25SimulateRestart)
	r, h1 := r2b2Open(t)

	executed := 0
	first := r2b2Begin(h1, 7, "subscription:reset", "/api/v1/subscription/reset", "p25-rotation-blocked")
	if first.replayed {
		t.Fatal("first begin must be owner")
	}
	executed++
	_, _ = first.w.Write([]byte(r2b2OKBody))
	first.finish()

	p25SimulateRestart()
	h2 := New(r, "test-secret")
	t.Cleanup(func() { h2.StopBackgroundJobs() })

	for i := 0; i < 3; i++ {
		retry := r2b2Begin(h2, 7, "subscription:reset", "/api/v1/subscription/reset", "p25-rotation-blocked")
		if !retry.replayed {
			t.Fatalf("retry %d after restart must replay, not execute again", i+1)
		}
		if retry.rec.Body.String() != r2b2OKBody {
			t.Fatalf("retry %d replayed body = %q, want first receipt %q", i+1, retry.rec.Body.String(), r2b2OKBody)
		}
		retry.finish()
	}
	if executed != 1 {
		t.Fatalf("executed = %d, want 1", executed)
	}
}
