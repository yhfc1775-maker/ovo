package handler

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"go-backend/internal/store/model"
	"gorm.io/gorm"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

const phase3StorageMarker = "private-phase3-storage-diagnostic"

func TestAuditPhase3TunnelLookupErrorsKeepStorageIdentity(t *testing.T) {
	for _, op := range []string{"replace-preflight", "replace-execution", "resume"} {
		t.Run(op, func(t *testing.T) {
			h := openR1B3Handler(t, "lookup.db")
			id, _ := seedGostTunnelWithForward(t, h)
			const cb = "phase3_lookup"
			if err := h.repo.DB().Callback().Query().Before("gorm:query").Register(cb, func(tx *gorm.DB) {
				if tx.Statement.Table == "tunnel" {
					tx.AddError(errors.New(phase3StorageMarker))
				}
			}); err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { _ = h.repo.DB().Callback().Query().Remove(cb) })
			var err error
			switch op {
			case "replace-preflight":
				err = h.validateTunnelDeleteReplaceTargetFull(0, id)
			case "replace-execution":
				_, _, err = h.processTunnelDeleteReplaceAction(id+1, id, tunnelDeleteWithForwardsResult{})
			case "resume":
				err = h.ensureTunnelEnabledForForward(id)
			}
			if !isRepoError(err) {
				t.Fatalf("storage failure masked as validation: %v", err)
			}
		})
	}
}
func TestAuditPhase3UserTunnelRemoveRetainsRetryOnStorageFailure(t *testing.T) {
	for _, fault := range []string{"list", "delete"} {
		t.Run(fault, func(t *testing.T) {
			h := openR1B3Handler(t, "revoke.db")
			id, f := seedGostTunnelWithForward(t, h)
			ut := &model.UserTunnel{UserID: f.UserID, TunnelID: id, Num: 10, Status: 1}
			if err := h.repo.DB().Create(ut).Error; err != nil {
				t.Fatal(err)
			}
			if fault == "delete" {
				if err := h.repo.DB().Table("forward").Where("id = ?", f.ID).Update("status", 0).Error; err != nil {
					t.Fatal(err)
				}
			}
			const cb = "phase3_revoke"
			hits := 0
			inject := func(tx *gorm.DB) {
				if tx.Statement.Table == "forward" {
					hits++
					tx.AddError(errors.New(phase3StorageMarker))
				}
			}
			if fault == "list" {
				if err := h.repo.DB().Callback().Query().Before("gorm:query").Register(cb, inject); err != nil {
					t.Fatal(err)
				}
			} else {
				if err := h.repo.DB().Callback().Delete().Before("gorm:delete").Register(cb, inject); err != nil {
					t.Fatal(err)
				}
			}
			code, msg := callUserTunnelRemove(t, h, ut.ID)
			_ = h.repo.DB().Callback().Query().Remove(cb)
			_ = h.repo.DB().Callback().Delete().Remove(cb)
			if hits == 0 {
				t.Fatal("fault not reached")
			}
			if code == 0 || strings.Contains(msg, phase3StorageMarker) {
				t.Errorf("cleanup failure must be explicit/safe: %d %q", code, msg)
			}
			if !b202RowExists(t, h.repo, ut.ID) {
				t.Error("auth removed despite incomplete cleanup; retry carrier lost")
			}
			if row, err := h.repo.GetForwardRecord(f.ID); err != nil || row == nil {
				t.Fatalf("failed forward lost: %v %v", row, err)
			}
		})
	}
}
func TestAuditPhase3RemoteSyncDataErrorsAreSanitized(t *testing.T) {
	for _, fault := range []string{"guard", "delete", "tail"} {
		t.Run(fault, func(t *testing.T) {
			r, h, src, old := integrityGateSetup(t)
			const cb = "phase3_remote"
			hits, calls := 0, 0
			if err := r.DB().Callback().Query().Before("gorm:query").Register(cb, func(tx *gorm.DB) {
				if fault == "tail" && tx.Statement.Table == "node_inbound" {
					calls++
					if calls == 2 {
						hits++
						tx.AddError(errors.New(phase3StorageMarker))
					}
				}
			}); err != nil {
				t.Fatal(err)
			}
			if err := r.DB().Callback().Row().Before("gorm:row").Register(cb, func(tx *gorm.DB) {
				if fault == "guard" && tx.Statement.Table == "node_inbound_relay" {
					hits++
					tx.AddError(errors.New(phase3StorageMarker))
				}
			}); err != nil {
				t.Fatal(err)
			}
			if err := r.DB().Callback().Delete().Before("gorm:delete").Register(cb, func(tx *gorm.DB) {
				if fault == "delete" && tx.Statement.Table == "node_inbound" {
					hits++
					tx.AddError(errors.New(phase3StorageMarker))
				}
			}); err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() {
				_ = r.DB().Callback().Query().Remove(cb)
				_ = r.DB().Callback().Row().Remove(cb)
				_ = r.DB().Callback().Delete().Remove(cb)
			})
			rec := httptest.NewRecorder()
			h.respondRemoteSync(rec, context.Background(), src, integrityLinkA)
			if hits == 0 {
				t.Fatalf("%s injection not reached: %s", fault, rec.Body.String())
			}
			if strings.Contains(rec.Body.String(), phase3StorageMarker) {
				t.Fatalf("SQL diagnostic in Data: %s", rec.Body.String())
			}
			if fault == "guard" {
				if row, err := r.GetNodeInbound(old.ID); err != nil || row == nil {
					t.Fatalf("unmatched node lost: %v %v", row, err)
				}
			}
		})
	}
}
func TestAuditPhase3RollbackFieldFailureIsReportedBeforePortsAndSync(t *testing.T) {
	h := openR1B3Handler(t, "rollback.db")
	_, f := seedGostTunnelWithForward(t, h)
	ports, err := h.listForwardPorts(f.ID)
	if err != nil {
		t.Fatal(err)
	}
	if err := h.repo.DB().Table("forward").Where("id = ?", f.ID).Update("remote_addr", "203.0.113.90:443").Error; err != nil {
		t.Fatal(err)
	}
	const cb = "phase3_rollback"
	hits := 0
	if err := h.repo.DB().Callback().Update().Before("gorm:update").Register(cb, func(tx *gorm.DB) {
		if tx.Statement.Table == "forward" {
			hits++
			tx.AddError(errors.New(phase3StorageMarker))
		}
	}); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = h.repo.DB().Callback().Update().Remove(cb) })
	_, err = h.rollbackForwardMutation(f, ports)
	if hits != 1 {
		t.Fatalf("rollback write count=%d", hits)
	}
	if err == nil || !strings.Contains(err.Error(), "恢复转发数据失败") || strings.Contains(err.Error(), phase3StorageMarker) {
		t.Fatalf("ignored/leaked rollback failure: %v", err)
	}
}
func TestAuditPhase3CreateCompensationStorageErrorStaysOutOfReceipt(t *testing.T) {
	for _, relay := range []bool{false, true} {
		t.Run(fmt.Sprint("relay=", relay), func(t *testing.T) {
			h := openR1B3Handler(t, "compensation.db")
			id, _ := seedGostTunnelWithForward(t, h)
			ts := httptest.NewServer(h.wsServer)
			t.Cleanup(ts.Close)
			rc := &b402Recorder{}
			connectB402Agent(t, ts, "secret", rc, true)
			waitForCondition(t, 5*time.Second, func() bool { return h.wsServer.IsNodeOnline(1) }, "mock agent online")
			const cb = "phase3_compensation"
			hits := 0
			if err := h.repo.DB().Callback().Delete().Before("gorm:delete").Register(cb, func(tx *gorm.DB) {
				if tx.Statement.Table == "forward" {
					hits++
					tx.AddError(errors.New(phase3StorageMarker))
				}
			}); err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { _ = h.repo.DB().Callback().Delete().Remove(cb) })
			rec := httptest.NewRecorder()
			if relay {
				tunnel, err := h.getTunnelRecord(id)
				if err != nil {
					t.Fatal(err)
				}
				_, _, err = h.createRelayForward(1, "compensation-storage", tunnel, "203.0.113.5:443", 30005, 0)
				respondRelayCreateError(rec, "phase3 relay compensation", err)
			} else {
				h.forwardCreate(rec, newAuthenticatedJSONRequest(t, map[string]interface{}{"tunnelId": id, "name": "compensation-storage", "remoteAddr": "203.0.113.5:443", "inPort": 30005}))
			}
			if hits == 0 || !rc.sawCommand("DeleteService") {
				t.Fatalf("compensation not reached: hits=%d body=%s", hits, rec.Body.String())
			}
			assertGenericInternalError(t, rec)
			if strings.Contains(rec.Body.String(), phase3StorageMarker) {
				t.Fatalf("SQL diagnostic leaked: %s", rec.Body.String())
			}
		})
	}
}

// The lookup family includes quota release: a transient read failure cannot
// become a confirmed missing row and erase the durable retry ID.
func TestAuditPhase3QuotaReleaseReadFailureRetainsPending(t *testing.T) {
	h := openR1B3Handler(t, "quota-read.db")
	now := time.Now()
	userID, fid := c05SeedBlockedUser(t, h.repo, now, false)
	release, err := h.repo.ResetUserQuotaUsage(userID, "all", now)
	if err != nil {
		t.Fatal(err)
	}
	const cb = "phase3_quota_read"
	hits := 0
	if err := h.repo.DB().Callback().Query().Before("gorm:query").Register(cb, func(tx *gorm.DB) {
		if tx.Statement.Table == "forward" {
			hits++
			tx.AddError(errors.New(phase3StorageMarker))
		}
	}); err != nil {
		t.Fatal(err)
	}
	result := h.applyUserQuotaRelease(release, now.UnixMilli())
	_ = h.repo.DB().Callback().Query().Remove(cb)
	if hits == 0 {
		t.Fatal("read fault not reached")
	}
	if len(result.Dropped) != 0 || len(result.Failed) != 1 {
		t.Errorf("transient fault treated as terminal: %+v", result)
	}
	if got := c05PausedList(t, h.repo, userID); got != fmt.Sprint(fid) {
		t.Fatalf("retry carrier lost: %q", got)
	}
}
func TestAuditPhase3QuotaReleaseDetailsHideStorage(t *testing.T) {
	for _, table := range []string{"tunnel", "user"} {
		t.Run(table, func(t *testing.T) {
			h := openR1B3Handler(t, "quota-detail.db")
			now := time.Now()
			uid, _ := c05SeedBlockedUser(t, h.repo, now, false)
			release, err := h.repo.ResetUserQuotaUsage(uid, "all", now)
			if err != nil {
				t.Fatal(err)
			}
			const cb = "phase3_quota_detail"
			hits := 0
			if err := h.repo.DB().Callback().Query().Before("gorm:query").Register(cb, func(tx *gorm.DB) {
				if tx.Statement.Table == table {
					hits++
					tx.AddError(errors.New(phase3StorageMarker))
				}
			}); err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { _ = h.repo.DB().Callback().Query().Remove(cb) })
			result := h.applyUserQuotaRelease(release, now.UnixMilli())
			data, err := json.Marshal(result)
			if err != nil {
				t.Fatal(err)
			}
			if hits == 0 || len(result.Failed) != 1 {
				t.Fatalf("fault not retained: hits=%d result=%s", hits, data)
			}
			if strings.Contains(string(data), phase3StorageMarker) {
				t.Fatalf("SQL diagnostic in failure detail: %s", data)
			}
		})
	}
}

func TestAuditPhase3TunnelHTTPGuardPrecedesKeywordMatching(t *testing.T) {
	for _, op := range []string{"single-replace", "batch-replace", "resume", "batch-resume", "redeploy"} {
		t.Run(op, func(t *testing.T) {
			h := openR1B3Handler(t, "lookup-http.db")
			tid, f := seedGostTunnelWithForward(t, h)
			const cb = "phase3_lookup_http"
			hits := 0
			if err := h.repo.DB().Callback().Query().Before("gorm:query").Register(cb, func(tx *gorm.DB) {
				if tx.Statement.Table == "tunnel" {
					hits++
					tx.AddError(errors.New(phase3StorageMarker + "目标隧道不存在"))
				}
			}); err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { _ = h.repo.DB().Callback().Query().Remove(cb) })
			rec := httptest.NewRecorder()
			switch op {
			case "single-replace":
				h.tunnelDeleteWithForwards(rec, newAuthenticatedJSONRequest(t, map[string]interface{}{"id": tid, "action": "replace", "targetTunnelId": tid + 1}))
			case "batch-replace":
				h.tunnelBatchDeleteWithForwards(rec, newAuthenticatedJSONRequest(t, map[string]interface{}{"ids": []int64{tid}, "action": "replace", "targetTunnelId": tid + 1}))
			case "resume":
				h.forwardResume(rec, newAuthenticatedJSONRequest(t, map[string]interface{}{"id": f.ID}))
			case "batch-resume":
				h.forwardBatchResume(rec, newAuthenticatedJSONRequest(t, map[string]interface{}{"ids": []int64{f.ID}}))
			case "redeploy":
				h.forwardBatchRedeploy(rec, newAuthenticatedJSONRequest(t, map[string]interface{}{"ids": []int64{f.ID}}))
			}
			if hits == 0 {
				t.Fatalf("query not reached: %s", rec.Body.String())
			}
			if op == "batch-resume" || op == "redeploy" {
				if strings.Contains(rec.Body.String(), phase3StorageMarker) || !strings.Contains(rec.Body.String(), "内部错误") {
					t.Fatalf("batch diagnostic not sanitized: %s", rec.Body.String())
				}
			} else {
				assertGenericInternalError(t, rec)
			}
		})
	}
}
func TestAuditPhase3TunnelMissingAndDisabledRemainDomainErrors(t *testing.T) {
	h := openR1B3Handler(t, "domain.db")
	tid, _ := seedGostTunnelWithForward(t, h)
	if err := h.validateTunnelDeleteReplaceTargetFull(0, tid+1000); err == nil || err.Error() != "目标隧道不存在" || isRepoError(err) {
		t.Fatalf("missing target changed: %v", err)
	}
	if err := h.repo.DB().Table("tunnel").Where("id = ?", tid).Update("status", 0).Error; err != nil {
		t.Fatal(err)
	}
	if err := h.validateTunnelDeleteReplaceTargetFull(0, tid); err == nil || err.Error() != "目标隧道已禁用" {
		t.Fatalf("disabled target changed: %v", err)
	}
	if err := h.ensureTunnelEnabledForForward(tid); err == nil || err.Error() != "隧道已禁用" {
		t.Fatalf("disabled resume changed: %v", err)
	}
}

func TestAuditPhase3BatchFailureSanitizesMarkedSecondaryCause(t *testing.T) {
	err := fmt.Errorf("agent rejected; compensation: %w", markRepoError(errors.New(phase3StorageMarker)))
	failures := appendBatchFailure(nil, 1, "rule", err)
	if len(failures) != 1 || strings.Contains(failures[0].Reason, phase3StorageMarker) || !strings.Contains(failures[0].Reason, "内部错误") {
		t.Fatalf("batch error escaped: %+v", failures)
	}
	domain := appendBatchFailure(nil, 2, "other", errors.New("端口已被使用"))
	if len(domain) != 1 || domain[0].Reason != "端口已被使用" {
		t.Fatalf("domain message changed: %+v", domain)
	}
}

// F3-X-NEW-01：批量删隧道时，转发级联删除披露错的生产形态（cause
// 为 deleteForwardByID 返回的已标记仓储错）经批量汇点须原样保留
// msg，与单删分流 respondForwardDeleteDisclosureErrorWithNote 同
// 口径；未标记 cause 对照组亦保留；普通已标记仓储错仍泛化；
// batchFailureErr 返回的是断掉 Unwrap 链的 plain 错（下游无法再
// 循 cause 认出仓储标记、亦无原错可泄漏）。
func TestF3XNew01BatchDisclosureMarkedCauseRetained(t *testing.T) {
	msg := "转发 X 数据库删除失败，隧道未删除；已删除 2 条转发：X(#1)；该转发数据面服务已清理、数据库记录仍保留"
	prodCause := markRepoError(errors.New("SQL logic error: no such table: forwards"))
	disc := &forwardDeleteDisclosureError{msg: msg, cause: prodCause}

	// 批量汇点：生产形态披露原样保留 msg，且不泄漏仓储原文。
	batchReason := appendBatchFailure(nil, 7, "X", batchFailureErr(disc))[0].Reason
	if batchReason != msg {
		t.Fatalf("batch marked-cause disclosure: got %q, want disclosure msg %q", batchReason, msg)
	}
	if strings.Contains(batchReason, "SQL logic error") {
		t.Fatalf("batch marked-cause disclosure: reason leaks repo text: %q", batchReason)
	}

	// 对照组：未标记 cause 的同一披露，批量汇点同样原样保留。
	unmarked := &forwardDeleteDisclosureError{msg: msg, cause: errors.New("SQL logic error: no such table: forwards")}
	if got := appendBatchFailure(nil, 7, "X", batchFailureErr(unmarked))[0].Reason; got != msg {
		t.Fatalf("batch unmarked-cause disclosure: got %q, want %q", got, msg)
	}

	// %w 包装形态：与单删分流的 errors.As 认型同口径，仍保留 msg。
	wrapped := fmt.Errorf("隧道删除失败：%w", disc)
	if got := appendBatchFailure(nil, 7, "X", batchFailureErr(wrapped))[0].Reason; got != msg {
		t.Fatalf("batch wrapped disclosure: got %q, want %q", got, msg)
	}

	// 批量汇点直传（不经外层 batchFailureErr）：appendBatchFailure
	// 内置 batchFailureErr 兜底，披露同样保留。
	if got := appendBatchFailure(nil, 7, "X", disc)[0].Reason; got != msg {
		t.Fatalf("batch direct disclosure: got %q, want %q", got, msg)
	}

	// 单删汇点：同一生产形态披露原文保留、无泄漏（批量与单删同口径）。
	rec := httptest.NewRecorder()
	respondForwardDeleteDisclosureErrorWithNote(rec, "tunnelDelete", 7, disc, "")
	body := rec.Body.String()
	if !strings.Contains(body, msg) {
		t.Fatalf("single marked-cause disclosure: body %q does not contain disclosure msg %q", body, msg)
	}
	if strings.Contains(body, "SQL logic error") {
		t.Fatalf("single marked-cause disclosure: body leaks repo text: %q", body)
	}

	// 护栏：普通已标记仓储错仍泛化，修复未放宽其余泛化口径。
	plain := batchFailureErr(markRepoError(errors.New("SQL logic error: no such table: tunnels")))
	if plain == nil || plain.Error() != "内部错误，请稍后重试" {
		t.Fatalf("batch plain marked repo error: got %v, want generic text", plain)
	}
	// 护栏：返回错已断 Unwrap 链，下游认不出披露型、也认不出仓储标记。
	var de *forwardDeleteDisclosureError
	if errors.As(plain, &de) {
		t.Fatalf("batch plain marked repo error must not carry disclosure type: %v", plain)
	}
	retained := batchFailureErr(disc)
	var de2 *forwardDeleteDisclosureError
	if errors.As(retained, &de2) {
		t.Fatalf("batchFailureErr disclosure return must not carry disclosure type: %v", retained)
	}
	if isRepoError(retained) {
		t.Fatalf("batchFailureErr disclosure return must not be repo-marked: %v", retained)
	}
}

func TestAuditPhase3BackupRevocationCleanupFailureIsDisclosed(t *testing.T) {
	h := openR1B3Handler(t, "backup-cleanup.db")
	tid, f := seedGostTunnelWithForward(t, h)
	const cb = "phase3_backup_cleanup"
	hits := 0
	if err := h.repo.DB().Callback().Query().Before("gorm:query").Register(cb, func(tx *gorm.DB) {
		if tx.Statement.Table == "forward" {
			hits++
			tx.AddError(errors.New(phase3StorageMarker))
		}
	}); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = h.repo.DB().Callback().Query().Remove(cb) })
	result := &model.ImportResult{RevokedUserTunnels: []model.RevokedImportPair{{UserID: f.UserID, TunnelID: tid}}}
	h.runBackupImportTailHooks(result, &model.BackupData{}, nil)
	data, err := json.Marshal(result)
	if err != nil {
		t.Fatal(err)
	}
	if hits == 0 || !strings.Contains(string(data), "已撤权但转发清理未完成") {
		t.Fatalf("post-commit cleanup gap not disclosed: hits=%d result=%s", hits, data)
	}
	if strings.Contains(string(data), phase3StorageMarker) {
		t.Fatalf("SQL detail leaked: %s", data)
	}
}
