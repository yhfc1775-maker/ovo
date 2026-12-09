// NEVER rename the flmx cryptographic domains or persisted spool prefixes: deployed values depend on them.
package handler

import (
	"context"
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"database/sql"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"go-backend/internal/envcompat"
	"log"
	"math/big"
	"net"
	"net/http"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"go-backend/internal/config"
	"go-backend/internal/http/response"
	"go-backend/internal/kernel"
	"go-backend/internal/security"
	"go-backend/internal/store/model"
	"go-backend/internal/store/repo"
	"go-backend/internal/ws"

	"gorm.io/gorm"
)

const tunnelServiceBindRetryDelay = 150 * time.Millisecond

func (h *Handler) userCreate(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		response.WriteJSON(w, response.ErrDefault("请求失败"))
		return
	}
	var req map[string]interface{}
	if err := decodeJSON(r.Body, &req); err != nil {
		response.WriteJSON(w, response.ErrDefault("请求参数错误"))
		return
	}
	// R2X-004：创建面接入 Idempotency-Key（机制见 idempotency.go）。
	{
		var finish func()
		var replayed bool
		w, finish, replayed = h.idemBegin(w, r, idemUserID(r), "user:create")
		defer finish()
		if replayed {
			return
		}
	}

	username := asString(req["user"])
	pwd := asString(req["pwd"])
	if username == "" || pwd == "" {
		response.WriteJSON(w, response.ErrDefault("用户名或密码不能为空"))
		return
	}
	// O5-002：用户名长度校验（DB 列 varchar(100)，超出会让 PG 报 500、SQLite 静默存入）
	if n := len([]rune(username)); n < 1 || n > 100 {
		response.WriteJSON(w, response.ErrDefault("用户名长度必须为 1-100 个字符"))
		return
	}
	if passwordTooShort(pwd) {
		response.WriteJSON(w, response.ErrDefault("密码至少6位"))
		return
	}

	exists, err := h.repo.UserExists(username)
	if err != nil {
		respondInternalError(w, "userCreate: UserExists failed", err)
		return
	}
	if exists {
		response.WriteJSON(w, response.ErrDefault("用户名已存在"))
		return
	}

	// B02-001（FIX2-A 同族补齐）：与 userUpdate 同口径——在场但不可
	// 解析的数值字段 fail-closed 报错、不落库。此前 create 面无此
	// 守卫：配额传 "abc" 时 asInt64 静默回 0，而配额只在 >0 时
	// 才落行，等于「传了配额却不限额」且界面显示成功。
	// C-(6)③：配额两键是小数 GB（0.01、1.5 合法），用浮点守卫；
	// 其余数值键仍只认整数。
	for _, key := range []string{"flow", "num", "expTime", "flowResetTime", "status", "maxConn"} {
		if presentNumericFieldInvalid(req, key) {
			response.WriteJSON(w, response.ErrDefault(fmt.Sprintf("%s 参数无效", key)))
			return
		}
	}
	for _, key := range []string{"dailyQuotaGB", "monthlyQuotaGB"} {
		if presentFloatFieldInvalid(req, key) {
			response.WriteJSON(w, response.ErrDefault(fmt.Sprintf("%s 参数无效", key)))
			return
		}
	}

	status := asInt(req["status"], 1)
	// O5-007：status 枚举校验（仅 0/1 有意义）
	if status != 0 && status != 1 {
		response.WriteJSON(w, response.ErrDefault("状态值无效，仅允许 0 或 1"))
		return
	}
	flow, flowMiB, flowErr := parseTrafficLimit(req, 100)
	if flowErr != nil {
		response.WriteJSON(w, response.ErrDefault(flowErr.Error()))
		return
	}
	num := asInt(req["num"], 10)
	// O5-005：num（设备数限制）拒绝负值
	if num < 0 {
		response.WriteJSON(w, response.ErrDefault("设备数限制不能小于0"))
		return
	}
	expTime := asInt64(req["expTime"], time.Now().Add(365*24*time.Hour).UnixMilli())
	flowResetTime := asInt64(req["flowResetTime"], 1)
	// O5-008：flowResetTime 有效值校验：0=不自动重置，1-31=每月几号重置
	if flowResetTime < 0 || flowResetTime > 31 {
		response.WriteJSON(w, response.ErrDefault("流量重置日无效，仅允许 0-31（0 表示不自动重置）"))
		return
	}
	dailyQuotaGB := asFloat(req["dailyQuotaGB"], 0)
	monthlyQuotaGB := asFloat(req["monthlyQuotaGB"], 0)
	if dailyQuotaGB < 0 || monthlyQuotaGB < 0 {
		response.WriteJSON(w, response.ErrDefault("配额不能小于0"))
		return
	}
	roleID := 1
	now := time.Now().UnixMilli()
	maxConn := asInt(req["maxConn"], 0)
	// O5-006：maxConn 拒绝负值
	if maxConn < 0 {
		response.WriteJSON(w, response.ErrDefault("连接数限制不能小于0"))
		return
	}

	hashedPassword, err := security.HashPassword(pwd)
	if err != nil {
		response.WriteJSON(w, response.Err(-2, err.Error()))
		return
	}

	// O5-004：CreateUser + 配额配置两步包在同一个事务里，任一步失败整体回滚。
	// 旧逻辑两步各自提交，后续失败会留下半成品账号（重试时用户名已被占用）。
	tx := h.repo.BeginTx()
	if tx == nil || tx.Error != nil {
		response.WriteJSON(w, response.Err(-2, "database unavailable"))
		return
	}
	defer func() { tx.Rollback() }()
	userID, err := h.repo.CreateUserTx(tx, username, hashedPassword, roleID, expTime, flow, flowResetTime, num, status, maxConn, now, flowMiB)
	if err != nil {
		// R2X-049：提交段复检命中同名时，与锁外预检同口径回友好文案。
		if errors.Is(err, repo.ErrUsernameExists) {
			response.WriteJSON(w, response.ErrDefault("用户名已存在"))
			return
		}
		respondInternalError(w, "userCreate: CreateUserTx failed", err)
		return
	}
	if dailyQuotaGB > 0 || monthlyQuotaGB > 0 {
		if err := h.repo.SaveUserQuotaConfigTx(tx, userID, dailyQuotaGB, monthlyQuotaGB, now); err != nil {
			respondInternalError(w, "userCreate: SaveUserQuotaConfigTx failed", err)
			return
		}
	}
	if err := tx.Commit().Error; err != nil {
		respondInternalError(w, "userCreate: commit failed", err)
		return
	}

	response.WriteJSON(w, response.OKEmpty())
}

func (h *Handler) userUpdate(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		response.WriteJSON(w, response.ErrDefault("请求失败"))
		return
	}
	var req map[string]interface{}
	if err := decodeJSON(r.Body, &req); err != nil {
		response.WriteJSON(w, response.ErrDefault("请求参数错误"))
		return
	}
	id := asInt64(req["id"], 0)
	if id <= 0 {
		response.WriteJSON(w, response.ErrDefault("用户ID不能为空"))
		return
	}
	username := asString(req["user"])
	if username == "" {
		response.WriteJSON(w, response.ErrDefault("用户名不能为空"))
		return
	}
	// O5-002：用户名长度校验（1-100），语义同 userCreate
	if n := len([]rune(username)); n < 1 || n > 100 {
		response.WriteJSON(w, response.ErrDefault("用户名长度必须为 1-100 个字符"))
		return
	}

	roleID, err := h.repo.GetUserRoleID(id)
	if err != nil {
		if err == sql.ErrNoRows {
			response.WriteJSON(w, response.ErrDefault("用户不存在"))
			return
		}
		respondInternalError(w, "userUpdate: GetUserRoleID failed", err)
		return
	}
	if roleID == 0 {
		response.WriteJSON(w, response.ErrDefault("请不要作死"))
		return
	}
	oldUser, err := h.repo.GetUserByID(id)
	if err != nil {
		respondInternalError(w, "userUpdate: GetUserByID failed", err)
		return
	}
	if oldUser == nil {
		response.WriteJSON(w, response.ErrDefault("用户不存在"))
		return
	}

	dup, err := h.repo.UserExistsExcluding(username, id)
	if err != nil {
		respondInternalError(w, "userUpdate: UserExistsExcluding failed", err)
		return
	}
	if dup {
		response.WriteJSON(w, response.ErrDefault("用户名已存在"))
		return
	}

	// FIX2-A（V2-07）：在场但不可解析的数值字段 fail-closed 报错、
	// 不落库（同族全扫：含配额两键），不再静默套硬默认/旧值。
	// C-(6)③：配额两键是小数 GB（0.01、1.5 合法），用浮点守卫；
	// 其余数值键仍只认整数。
	for _, key := range []string{"flow", "num", "expTime", "flowResetTime", "status", "maxConn"} {
		if presentNumericFieldInvalid(req, key) {
			response.WriteJSON(w, response.ErrDefault(fmt.Sprintf("%s 参数无效", key)))
			return
		}
	}
	for _, key := range []string{"dailyQuotaGB", "monthlyQuotaGB"} {
		if presentFloatFieldInvalid(req, key) {
			response.WriteJSON(w, response.ErrDefault(fmt.Sprintf("%s 参数无效", key)))
			return
		}
	}

	// A2-04（BC-06）：真部分更新——未传字段保持现值（oldUser），不再
	// 「缺省即重置」（旧口径：未传 status 把停用用户重新启用、未传
	// expTime 自动续期一年、未传 flow 改回 100GB）。与 userTunnelUpdate
	// 的 presence 语义一致；显式传值（含 0）照常生效。
	flow, flowMiB, flowErr := parseTrafficLimit(req, 100)
	if flowErr != nil {
		response.WriteJSON(w, response.ErrDefault(flowErr.Error()))
		return
	}
	// B1-1：只传 flowMiB=0（未传 flow）时视为「未提供限额」，保持现
	// 值——parseTrafficLimit 会把缺省 GB（100）当作显式值返回，
	// 原值会被静默改写成 100 GB；flowMiB>0 单独传仍按 MiB 换算 GB 生效。
	_, hasFlow := req["flow"]
	_, hasFlowMiB := req["flowMiB"]
	flowLimitSupplied := hasFlow || (hasFlowMiB && flowMiB != 0)
	if !flowLimitSupplied {
		flow, flowMiB = oldUser.Flow, oldUser.FlowMiB
	}
	if _, supplied := req["flowMiB"]; !supplied {
		if current, err := h.repo.GetUserByID(id); err == nil && current != nil && current.Flow == flow {
			flowMiB = current.FlowMiB
		}
	}
	num := oldUser.Num
	if _, ok := req["num"]; ok {
		num = asInt(req["num"], 10)
	}
	// O5-005：num 拒绝负值
	if num < 0 {
		response.WriteJSON(w, response.ErrDefault("设备数限制不能小于0"))
		return
	}
	expTime := oldUser.ExpTime
	if _, ok := req["expTime"]; ok {
		expTime = asInt64(req["expTime"], oldUser.ExpTime)
	}
	flowResetTime := oldUser.FlowResetTime
	if _, ok := req["flowResetTime"]; ok {
		flowResetTime = asInt64(req["flowResetTime"], oldUser.FlowResetTime)
	}
	// O5-008：flowResetTime 有效值校验：0=不自动重置，1-31=每月几号重置
	if flowResetTime < 0 || flowResetTime > 31 {
		response.WriteJSON(w, response.ErrDefault("流量重置日无效，仅允许 0-31（0 表示不自动重置）"))
		return
	}
	status := oldUser.Status
	if _, ok := req["status"]; ok {
		status = asInt(req["status"], oldUser.Status)
	}
	// O5-007：status 枚举校验（仅 0/1）
	if status != 0 && status != 1 {
		response.WriteJSON(w, response.ErrDefault("状态值无效，仅允许 0 或 1"))
		return
	}
	_, hasDailyQuota := req["dailyQuotaGB"]
	_, hasMonthlyQuota := req["monthlyQuotaGB"]
	now := time.Now().UnixMilli()
	maxConn := oldUser.MaxConn
	if _, ok := req["maxConn"]; ok {
		maxConn = asInt(req["maxConn"], oldUser.MaxConn)
	}
	// O5-006：maxConn 拒绝负值
	if maxConn < 0 {
		response.WriteJSON(w, response.ErrDefault("连接数限制不能小于0"))
		return
	}

	// R2X-036：配额解析在数据库事务前完成；单侧补齐在事务内完成。
	var updateDailyQuotaGB, updateMonthlyQuotaGB *float64
	if hasDailyQuota {
		value := asFloat(req["dailyQuotaGB"], 0)
		if value < 0 {
			response.WriteJSON(w, response.ErrDefault("配额不能小于0"))
			return
		}
		updateDailyQuotaGB = &value
	}
	if hasMonthlyQuota {
		value := asFloat(req["monthlyQuotaGB"], 0)
		if value < 0 {
			response.WriteJSON(w, response.ErrDefault("配额不能小于0"))
			return
		}
		updateMonthlyQuotaGB = &value
	}

	pwd := asString(req["pwd"])
	if strings.TrimSpace(pwd) != "" && passwordTooShort(pwd) {
		// B02-002：改密与 create 共用最小长度口径（≥6 位，此前 update
		// 面无此校验，可把密码改成 3 位且正常登录）。
		response.WriteJSON(w, response.ErrDefault("密码至少6位"))
		return
	}
	var hashedPassword string
	if strings.TrimSpace(pwd) != "" {
		hashed, err := security.HashPassword(pwd)
		if err != nil {
			response.WriteJSON(w, response.Err(-2, err.Error()))
			return
		}
		hashedPassword = hashed
	}

	// G-UPDATE-01：与同函数 syncUserMaxConnForwards（:415-419）同口径——
	// 隧道限额同步失败即上抛，不再只记日志回成功（否则用户行是新值、
	// 全部 user_tunnel 行仍是旧限额，且前端无任何信号）。
	// C-(6)①：只传播本次显式传入的字段——隧道授权可独立设置限额
	// （userTunnelUpdate），未传字段不得覆写隧道行的现值。旧实现
	// 每次用户编辑都把五项全量覆写，仅改 dailyQuotaGB 也会把隧道
	// flowMiB 5→0、flow 打回用户值。
	prop := repo.UserFlowPropagation{}
	if _, ok := req["flow"]; ok {
		prop.Flow = &flow
	}
	// B1-1：与上限同口径——裸 flowMiB=0 视为未提供，不向隧道行传播，
	// 否则会把用户旧 flowMiB 覆写到各隧道行的 flowMiB 上。
	if _, ok := req["flowMiB"]; ok && flowLimitSupplied {
		prop.FlowMiB = &flowMiB
	}
	if _, ok := req["num"]; ok {
		prop.Num = &num
	}
	if _, ok := req["expTime"]; ok {
		prop.ExpTime = &expTime
	}
	if _, ok := req["flowResetTime"]; ok {
		prop.FlowResetTime = &flowResetTime
	}
	if err := h.repo.ApplyUserUpdate(repo.UserUpdateMutation{
		UserID: id, Expected: oldUser, Username: username, PasswordHash: hashedPassword,
		Flow: flow, FlowMiB: flowMiB, Num: num, ExpTime: expTime,
		FlowResetTime: flowResetTime, Status: status, MaxConn: maxConn, Now: now,
		TunnelFlow: prop, DailyQuotaGB: updateDailyQuotaGB, MonthlyQuotaGB: updateMonthlyQuotaGB,
	}); err != nil {
		if errors.Is(err, repo.ErrUsernameExists) {
			response.WriteJSON(w, response.ErrDefault("用户名已存在"))
			return
		}
		if errors.Is(err, sql.ErrNoRows) {
			response.WriteJSON(w, response.ErrDefault("用户不存在"))
			return
		}
		if errors.Is(err, repo.ErrUserUpdateConflict) {
			response.WriteJSON(w, response.ErrDefault("用户信息已变化，请刷新后重试"))
			return
		}
		respondInternalError(w, fmt.Sprintf("userUpdate: atomic update failed user_id=%d", id), err)
		return
	}

	// P2-1：用户从可用变为停用/过期时，同步断掉他手里已复制出去
	// 的整订阅裸 token——暂停其订阅分配并轮换各分配订阅的 token
	// （旧 token 立即失效，含已复制出去的链接；共用订阅的其他用户
	// 从“我的订阅”页取新链接）。只在状态跃迁时做一次：重复保存
	// 已停用的用户不再轮换。反向跃迁（重新启用且未过期）则恢复
	// 分配，token 已是轮换后的新值，用户自取新链接、无须管理员干预。
	// 轮换失败不回滚用户改动（停用本身已生效、?user= 侧已拦），失败
	// 的订阅留给每分钟的轮换重试扫一遍，并进回执提醒管理员。
	wasActive := userSubscriptionAccessActive(oldUser, now)
	nowActive := userSubscriptionAccessActive(&model.User{Status: status, ExpTime: expTime}, now)
	var revokeWarnings []string
	if wasActive && !nowActive {
		rotated, failed := h.revokeUserSubscriptionAccess(id, now)
		if len(rotated) > 0 {
			revokeWarnings = append(revokeWarnings, fmt.Sprintf("该用户被停用/过期，其订阅链接已轮换失效：%s；共用这些订阅的其他用户请从“我的订阅”页取新链接", strings.Join(rotated, "、")))
		}
		if len(failed) > 0 {
			// R5-P2-4：轮换失败须点名密钥与修行前提——回执不得只说
			// "后台将自动重试"：坏行未修好前重试永不成功（删用户路
			// 更无重试载体）。吊销路本身已绕开解密预检（见
			// rotateSubscriptionCredentialsForRevocation），此处
			// 失败只剩落库/随机源等原因，但管理员仍应先查密钥。
			revokeWarnings = append(revokeWarnings, fmt.Sprintf("订阅 %s 的链接轮换失败，旧链接仍有效：请先检查并修复入站服务端密钥（入站页坏行表重录密钥），须先修好坏行，后台自动重试才能成功；若确认无坏行仍失败，请留意日志", strings.Join(failed, "、")))
		}
	} else if !wasActive && nowActive {
		if err := h.restoreUserSubscriptionAccess(id); err != nil {
			revokeWarnings = append(revokeWarnings, "恢复订阅分配失败，请检查后手动处理")
		}
	}

	if _, maxConnSupplied := req["maxConn"]; maxConnSupplied {
		warnings, maxConnSkipped, syncErr := h.syncUserMaxConnForwards(id)
		// X-R4-NEW-01：离线跳过不是静默成功——回执标 pending 并
		// 排期 30 秒重试，不计 success。排期行另存一份：硬失败
		// 分支（值真变）回错误回执时同样须带上，不得丢弃。
		maxConnPendingReason := ""
		if len(maxConnSkipped) > 0 {
			maxConnPendingReason = h.skippedNodesPendingReason(maxConnSkipped, h.scheduleSkippedNodeRetries(maxConnSkipped))
			warnings = append(warnings, maxConnPendingReason)
		}
		warnings = append(revokeWarnings, warnings...)
		if syncErr != nil {
			// R3-GEN-02③：恢复基线定型前缀——前缀已由
			// syncUserMaxConnForwards 在源头拼入 maxConnSyncError，
			// 本点以 msg 字段原样回；已标记仓储错先经守卫泛化；未
			// 定型的残余 fail-closed 泛化。此前全量泛化只剩日志可见。
			if respondInternalIfRepoError(w, "userUpdate: sync max-conn forwards failed", syncErr) {
				return
			}
			var mse *maxConnSyncError
			if errors.As(syncErr, &mse) {
				// P3：值未变时数据面同步失败不再报错——DB 事务
				// 已提交，报错会让回执与落库事实不符（前端
				// 恒传 maxConn 键，无关编辑也会误报）；失败消
				// 息并入 warnings 成功返回，前端逐条 toast
				// （同 tunnelUpdate 口径）。值真变时保持报错。
				if oldUser.MaxConn == maxConn {
					warnings = append(warnings, mse.msg)
					response.WriteJSON(w, response.OK(map[string]interface{}{"warnings": warnings}))
					return
				}
				// X-R4-NEW-01：硬失败回执同样带上 pending 行——
				// 离线跳过的节点仍待 30 秒重试收敛。
				if maxConnPendingReason != "" {
					mse.msg += "；" + maxConnPendingReason
				}
				response.WriteJSON(w, response.ErrDefault(mse.msg))
				return
			}
			respondInternalError(w, "userUpdate: sync max-conn forwards failed", syncErr)
			return
		}
		if len(warnings) > 0 {
			response.WriteJSON(w, response.OK(map[string]interface{}{"warnings": warnings}))
			return
		}
	}

	if len(revokeWarnings) > 0 {
		response.WriteJSON(w, response.OK(map[string]interface{}{"warnings": revokeWarnings}))
		return
	}
	response.WriteJSON(w, response.OKEmpty())
}

func (h *Handler) userDelete(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		response.WriteJSON(w, response.ErrDefault("请求失败"))
		return
	}
	id := idFromBody(r, w)
	if id <= 0 {
		return
	}

	roleID, err := h.repo.GetUserRoleID(id)
	if err != nil {
		if err == sql.ErrNoRows {
			// X-P3-28（L-11-3，V-12）：delete 对不存在统一幂等成功
			// （与 node/tunnel/speedLimit 对齐；删除不存在对象无副作用）。
			response.WriteJSON(w, response.OKEmpty())
			return
		}
		respondInternalError(w, "userDelete: GetUserRoleID failed", err)
		return
	}
	if roleID == 0 {
		response.WriteJSON(w, response.ErrDefault("请不要作死"))
		return
	}

	// B4/F-057: 此前删用户直接 DB 级联其全部转发，gost 服务不删、nft 不
	// 标 pending，孤儿监听继续转发。先按隧道分组逐条走与删隧道相同
	// 的数据面清理（cleanupForwardsDataPlane），全部成功后才级联删库；
	// 任一失败中止删用户（单条转发可用 force-delete 兜底）。
	userForwards, err := h.repo.ListForwardsByUser(id)
	if err != nil {
		respondInternalError(w, "userDelete: ListForwardsByUser failed", err)
		return
	}
	// R2X-008（E2-01）：级联删转发会删 relay 行，拨号节点集随之变化——
	// 必须在清理之前按 forward 收集受影响入站，删后刷新白名单（与
	// tunnelDelete 的先收集口径一致）。
	var affectedInboundIDs []int64
	for _, fwd := range userForwards {
		affectedInboundIDs = append(affectedInboundIDs, h.inboundIDsForForward(fwd.ID)...)
	}
	byTunnel := make(map[int64][]model.ForwardRecord)
	tunnelOrder := make([]int64, 0)
	for _, fwd := range userForwards {
		if _, ok := byTunnel[fwd.TunnelID]; !ok {
			tunnelOrder = append(tunnelOrder, fwd.TunnelID)
		}
		byTunnel[fwd.TunnelID] = append(byTunnel[fwd.TunnelID], fwd)
	}
	sort.Slice(tunnelOrder, func(i, j int) bool { return tunnelOrder[i] < tunnelOrder[j] })
	for _, tunnelID := range tunnelOrder {
		if _, err := h.cleanupForwardsDataPlane(tunnelID, byTunnel[tunnelID], "用户", false); err != nil {
			// R5X-004(b)：清理是逐组逐条落库的前进式操作，中止时靠前
			// 分组的转发/relay 已实际删除——失败返回前以删前收集集按
			// 现行 DB 补刷一次白名单（与成功路径同集、幂等），否则已
			// 删转发的拨号地址无限驻留 allow。T-001：补偿刷新失败时
			// 回执须点名（回执文案不变，仅失败时追加）。
			refreshNote := ""
			if failed, pending := h.refreshInboundWhitelists(affectedInboundIDs); len(failed) > 0 || len(pending) > 0 {
				refreshNote = strings.Join(whitelistRefreshNotes(failed, pending), "；")
			}
			// R2-A01：与 tunnelDelete 同口径——披露错原样回执，原错只进日志；其余失败才泛化（T-001 note 随两支一并点名）。
			respondForwardDeleteDisclosureErrorWithNote(w, "userDelete", tunnelID, err, refreshNote)
			return
		}
	}

	// P2-1：删用户前先记下他被分配的订阅——级联删除会清掉分配行，
	// 但他手里已复制出去的整订阅裸 token 不会因此失效（token 是
	// 共享凭据）。删成功后轮换这些订阅的 token，从根上废掉旧链接。
	assignedSubIDs, assignedSubErr := h.repo.ListUserSubscriptionIDs(id)
	if assignedSubErr != nil {
		log.Printf("p2-1 subscription revoke: list user subscriptions failed user_id=%d err=%v", id, assignedSubErr)
		assignedSubIDs = nil
	}

	if err := h.repo.DeleteUserCascade(id); err != nil {
		// R5X-004(b)：同上——全部转发已删、级联删用户失败时同样补刷。
		// T-001：补偿刷新失败时回执须点名（否则已删转发的拨号地址
		// 残留 allow 而回执只字不提）；成功刷新时回执保持 "Internal error" 原样。
		refreshNote := ""
		if failed, pending := h.refreshInboundWhitelists(affectedInboundIDs); len(failed) > 0 || len(pending) > 0 {
			refreshNote = strings.Join(whitelistRefreshNotes(failed, pending), "；")
		}
		respondInternalErrorWithNote(w, "userDelete: DeleteUserCascade failed", err, refreshNote)
		return
	}
	// 用户已删：轮换他曾被分配的订阅 token。轮换失败无重试载体
	// （用户行已不存在），回执须点名、请管理员手动重置——并须说
	// 清前提（R5-P2-4）：手动重置受同一解密预检约束，坏行未修好
	// 前手动重置也会被拒绝，须先修好入站服务端密钥再重置。
	var deleteWarnings []string
	if _, failed := h.revokeDeletedUserSubscriptionAccess(id, assignedSubIDs, time.Now().UnixMilli()); len(failed) > 0 {
		deleteWarnings = append(deleteWarnings, fmt.Sprintf("用户已删除，但订阅 %s 的链接轮换失败，已复制出去的旧链接仍有效：请先修复入站服务端密钥（入站页坏行表重录密钥），再手动重置这些订阅——坏行未修好前手动重置也会被拒绝", strings.Join(failed, "、")))
	}
	// T-001：刷新失败进回执 warning——删除本身已落库成功，但内核
	// 仍按旧名单放行。
	if failed, pending := h.refreshInboundWhitelists(affectedInboundIDs); len(failed) > 0 || len(pending) > 0 {
		warning := whitelistRefreshWarning(failed, pending)
		if len(deleteWarnings) > 0 {
			warning += "；" + strings.Join(deleteWarnings, "；")
		}
		response.WriteJSON(w, response.OKWithWarning(nil, warning))
		return
	}
	if len(deleteWarnings) > 0 {
		response.WriteJSON(w, response.OKWithWarning(nil, strings.Join(deleteWarnings, "；")))
		return
	}
	response.WriteJSON(w, response.OKEmpty())
}

func (h *Handler) userResetFlow(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		response.WriteJSON(w, response.ErrDefault("请求失败"))
		return
	}
	var req map[string]interface{}
	if err := decodeJSON(r.Body, &req); err != nil {
		response.WriteJSON(w, response.ErrDefault("请求参数错误"))
		return
	}
	id := asInt64(req["id"], 0)
	typeVal := asInt(req["type"], 0)
	if id <= 0 || (typeVal != 1 && typeVal != 2) {
		response.WriteJSON(w, response.ErrDefault("请求参数错误"))
		return
	}

	// R2-G-01：重置前按 type 校验存在（与 userQuotaReset 的 G-QUOTA-01
	// 同口径），不存在即报错，不再幻影回成功。type=1 查用户，
	// type=2 查 user_tunnel 行。
	if typeVal == 1 {
		u, err := h.repo.GetUserByID(id)
		if err != nil {
			respondInternalError(w, "userResetFlow: GetUserByID failed", err)
			return
		}
		if u == nil {
			response.WriteJSON(w, response.ErrDefault("用户不存在"))
			return
		}
		// B2-02：重置落库失败必须如实报错，不再恒回成功
		// （与上方存在性检查的 -2 口径一致）。
		if err := h.repo.ResetUserFlowByUser(id, time.Now().UnixMilli()); err != nil {
			respondInternalError(w, "userResetFlow: ResetUserFlowByUser failed", err)
			return
		}
	} else {
		if _, _, err := h.repo.GetUserTunnelUserAndTunnel(id); err != nil {
			if errors.Is(err, sql.ErrNoRows) {
				response.WriteJSON(w, response.ErrDefault("隧道不存在"))
			} else {
				respondInternalError(w, "userResetFlow: GetUserTunnelUserAndTunnel failed", err)
			}
			return
		}
		if err := h.repo.ResetUserFlowByUserTunnel(id); err != nil {
			respondInternalError(w, "userResetFlow: ResetUserFlowByUserTunnel failed", err)
			return
		}
	}
	response.WriteJSON(w, response.OKEmpty())
}

// PORT-CLOSURE Lane C（F-04/F-05/F-07(i)）：intake 侧“剥离 + 格式校验”。
// 全部剥离 helper 均为单次剥离（SplitHostPort 一次成功即取 host，
// 失败原样返回），双端口值 "host:port:port" 会以 too many colons
// 失败而原样穿透；IsValidNodeAddress 对该形态明确拒绝（裸 IPv6 先
// 经 ParseAddr 放行、SplitHostPort 失败且非 missing port 即拒）。
// 故 intake 在剥离后追加同一校验，非法值直接拒绝、不落库。
// 存量双端口行不改写（与 R32 F-01 存量口径一致）：未提交字段保持
// 原值；已落库的双端口值仍由消费侧既有容忍/跳过行为承接。

// stripAndValidateNodeAddress strips a single trailing :port (R25 口径
// stripShareHostPort) and rejects the result unless it is a valid bare
// host/IP or single host:port. Empty input stays empty (nullable fields).
//
// R2 B04-001：校验顺序改「先验原始值、后剥离」。旧序先用
// net.SplitHostPort 剥离再验剥离产物——SplitHostPort 不验端口数值性，
// "http://evil.com" 剥成 "http"、"example.com:abc" 剥成 "example.com"
// 后 IsValidNodeAddress 的 scheme 拒绝与端口数值/范围校验（B04-005）
// 在主写路径上不可达，残缺地址静默落库。先以原始值过同一校验器
// （host:port 合法形态本就放行），再剥离、再验剥离产物兜底。
func stripAndValidateNodeAddress(value string) (string, error) {
	trimmed := strings.TrimSpace(value)
	if trimmed == "" {
		return "", nil
	}
	if err := IsValidNodeAddress(trimmed); err != nil {
		return "", err
	}
	stripped := stripShareHostPort(trimmed)
	if strings.TrimSpace(stripped) == "" {
		return "", nil
	}
	if err := IsValidNodeAddress(stripped); err != nil {
		return "", err
	}
	return stripped, nil
}

// stripAndValidateNodeAddressList strips :port per comma-separated item
// and validates each stripped item (PORT-CLOSURE F-07 扩展：隧道显式
// in_ip 双端口收口，与 PC-04/PC-05 同款 intake 校验）。单端口逐项剥离、
// 双端口整串拒绝——单次剥离对双端口是 no-op，此前原值落库后消费侧
// 畸形。空项原样保留（与 stripShareHostPortList 形态一致）；空串
// 返回 ""（调用方仍走 buildTunnelInIP 派生）。
func stripAndValidateNodeAddressList(value string) (string, error) {
	parts := strings.Split(value, ",")
	for i, part := range parts {
		stripped, err := stripAndValidateNodeAddress(part)
		if err != nil {
			return "", err
		}
		parts[i] = stripped
	}
	return strings.Join(parts, ","), nil
}

// validateListenAddrValue strips a single trailing :port from a node
// listen address and validates the result. Unlike stripShareHostPort
// it never trims brackets, so the stored default "[::]" passes through
// unchanged (same semantics as R32-FIX-F01 stripListenAddrPort, which
// lives in kernel_share_address.go on the R32 branch; this lane is
// scoped to mutations.go, so the bracket-preserving strip is spelled
// out here — dedup with stripListenAddrPort at integration).
// Double-port values fail the single strip and are rejected by
// IsValidNodeAddress. Empty input stays empty (caller defaults it).
func validateListenAddrValue(value string) (string, error) {
	value = strings.TrimSpace(value)
	if value == "" {
		return "", nil
	}
	// R2 B04-001：同 stripAndValidateNodeAddress——先验原始值，
	// 端口段数值/范围非法（":abc"/":99999"）不得被剥离静默吞掉。
	if err := IsValidNodeAddress(value); err != nil {
		return "", err
	}
	if host, _, err := net.SplitHostPort(value); err == nil {
		value = host
	}
	if err := IsValidNodeAddress(value); err != nil {
		return "", err
	}
	return value, nil
}

// validatePanelInstallAddr validates a panel address from the site
// config (O-C-01) before it is baked into the node install command:
// an optional scheme is stripped first (normalizeNodeInstallAddr
// accepts http/https/ws/wss), then the host part must be a valid bare
// host/IP or single host:port — a double-port value is rejected.
func validatePanelInstallAddr(panelAddr string) error {
	raw := strings.TrimSpace(panelAddr)
	if raw == "" {
		return nil
	}
	if idx := strings.Index(raw, "://"); idx > 0 {
		raw = raw[idx+3:]
	}
	return IsValidNodeAddress(raw)
}

// --- 节点级会话无进展拆除阈值（保险丝，默认关）---
//
// 设计口径（用户 2026-11-09 23:04 裁定，2.1.2 热修）：2.1.0 的
// FIX-1 以写死的 300 秒窗口拆双向零字节会话，伤及心跳间隔大于
// 窗口的在用长连接。改定：默认关；按节点可调（节点编辑字段
// idleTimeoutSeconds，秒），面板是权威源，随服务配置 metadata
// 下发 agent、服务重建时生效；agent 侧开启时也只拆双向零字节
// 满窗的会话，任一方向有字节即不拆。与内核面 connIdle（Xray
// per-inbound）是两套口径，故意不共用。
const maxNodeIdleTimeoutSeconds = 86400 // 24h

// validateNodeIdleTimeoutSeconds 是写面与恢复面共用的值域门：
// 0＝关闭，1..86400 为窗口秒数。
func validateNodeIdleTimeoutSeconds(seconds int) error {
	if seconds < 0 || seconds > maxNodeIdleTimeoutSeconds {
		return fmt.Errorf("会话空闲拆除阈值须在 0–%d 秒之间（0＝关闭）", maxNodeIdleTimeoutSeconds)
	}
	return nil
}

// nodeIdleTimeoutFromReq parses the optional idleTimeoutSeconds
// field with A2-04 presence semantics: absent means "keep the
// stored value", present means "validate and store". Callers must
// have run presentNumericFieldInvalid on the key first (in-field
// but unparseable values are rejected there, fail-closed).
func nodeIdleTimeoutFromReq(req map[string]interface{}) (seconds int, present bool, err error) {
	v, ok := req["idleTimeoutSeconds"]
	if !ok {
		return 0, false, nil
	}
	seconds = asInt(v, 0)
	if err := validateNodeIdleTimeoutSeconds(seconds); err != nil {
		return 0, true, err
	}
	return seconds, true, nil
}

// --- 节点级僵尸会话根治两档（入口判死＋中途兜底，默认全关）---
//
// 与上方无进展拆除保险丝同链：面板是权威源，值随服务配置
// metadata 下发 agent（edgeIdleTimeout / backstopIdleTimeout /
// backstopTrickleBps），服务重建时生效。判据与生效面见
// doc/guide/forward.md「会话无进展拆除」——入口判死看客户端腿的
// 实际签收（TCP_INFO），中途兜底看源头沉默＋服务器滴流速率，
// 都不是「静默即拆」，故与 connIdle/无进展窗口分开成独立字段。
const minNodeReapWindowSeconds = 60

// maxNodeBackstopTrickleBps 是兜底滴流速率上限的值域顶（字节/秒）。
const maxNodeBackstopTrickleBps = 1000000

// validateNodeReapWindowSeconds 是两档窗口共用的值域门（写面与
// 恢复面共用同一口径，恢复面在 repo 层镜像）：0＝关闭，非零须
// ≥60 秒——下限保证 agent 采样器（30 秒一拍、判死需连续多拍
// 证据）的语义成立，过小的窗口没有可判的样本。
func validateNodeReapWindowSeconds(seconds int, label string) error {
	if seconds != 0 && seconds < minNodeReapWindowSeconds {
		return fmt.Errorf("%s须为 0（关闭）或不小于 %d 秒", label, minNodeReapWindowSeconds)
	}
	return nil
}

func validateNodeBackstopTrickleBps(bps int) error {
	if bps < 0 || bps > maxNodeBackstopTrickleBps {
		return fmt.Errorf("兜底滴流速率上限须在 0–%d 字节/秒之间（0＝agent 默认）", maxNodeBackstopTrickleBps)
	}
	return nil
}

// nodeReapSettings 是根治三字段在请求面的一次解析结果，逐字段
// 带 A2-04 presence 语义（absent＝保持存量），与
// nodeIdleTimeoutFromReq 同形。
type nodeReapSettings struct {
	EdgeSeconds     int
	EdgePresent     bool
	BackstopSeconds int
	BackstopPresent bool
	TrickleBps      int
	TricklePresent  bool
}

func (s nodeReapSettings) anyPresent() bool {
	return s.EdgePresent || s.BackstopPresent || s.TricklePresent
}

// merged 把已提交字段覆到存量三元组上，未提交字段保值——更新面
// 据此一次性落库与比对变更（repush 判定）。
func (s nodeReapSettings) merged(curEdge, curBackstop, curTrickle int) (int, int, int) {
	edge, backstop, trickle := curEdge, curBackstop, curTrickle
	if s.EdgePresent {
		edge = s.EdgeSeconds
	}
	if s.BackstopPresent {
		backstop = s.BackstopSeconds
	}
	if s.TricklePresent {
		trickle = s.TrickleBps
	}
	return edge, backstop, trickle
}

// nodeReapSettingsFromReq parses the optional edge/backstop
// reap fields. Callers must have run presentNumericFieldInvalid
// on the keys first (in-field but unparseable values are
// rejected there, fail-closed), same contract as
// nodeIdleTimeoutFromReq.
func nodeReapSettingsFromReq(req map[string]interface{}) (nodeReapSettings, error) {
	var out nodeReapSettings
	if v, ok := req["edgeIdleTimeoutSeconds"]; ok {
		out.EdgePresent = true
		out.EdgeSeconds = asInt(v, 0)
		if err := validateNodeReapWindowSeconds(out.EdgeSeconds, "入口判死窗口"); err != nil {
			return out, err
		}
	}
	if v, ok := req["backstopIdleTimeoutSeconds"]; ok {
		out.BackstopPresent = true
		out.BackstopSeconds = asInt(v, 0)
		if err := validateNodeReapWindowSeconds(out.BackstopSeconds, "中途兜底窗口"); err != nil {
			return out, err
		}
	}
	if v, ok := req["backstopTrickleBps"]; ok {
		out.TricklePresent = true
		out.TrickleBps = asInt(v, 0)
		if err := validateNodeBackstopTrickleBps(out.TrickleBps); err != nil {
			return out, err
		}
	}
	return out, nil
}

// --- 节点级连接日志采集开关与节点级入站白名单（默认全关）---
//
// 与上方 idle/reap 同形：请求面解析＋presence 语义（absent＝
// 保持存量／创建面默认关），落库走独立 setter，不膨胀
// UpdateNode 的全字段签名。连接日志开关是唯一的采集门控
// （总开关 AND 本开关）；白名单开关＋列表是逐入站白名单之上
// 的覆盖层（开时全部入站生效本列表，关时逐入站照旧）。

// nodeConnLogSettingsFromReq 解析可选的节点级连接日志开关
// （connLogEnabled）。Bool 面用 asBool（bool 与 "1"/"true"/
// "yes"/"0"/"false"/"no"）。
func nodeConnLogSettingsFromReq(req map[string]interface{}) (enabled int, present bool) {
	v, ok := req["connLogEnabled"]
	if !ok {
		return 0, false
	}
	if asBool(v, false) {
		return 1, true
	}
	return 0, true
}

// nodeIXSettingsFromReq 解析可选的节点 IX 专线标记（isIX，
// C-C2-01）：presence 口径，未传保持现值、传 true/false 即开关。
// 默认关——不标记为 IX 即现有行为不变。
func nodeIXSettingsFromReq(req map[string]interface{}) (enabled int, present bool) {
	v, ok := req["isIX"]
	if !ok {
		return 0, false
	}
	if asBool(v, false) {
		return 1, true
	}
	return 0, true
}

// nodeWhitelistSettingsFromReq 解析可选的节点级入站白名单开关
// ＋列表（whitelistEnabled / whitelistExtra）。列表经
// kernel.ParseAllowList 校验并归一（IP 与 CIDR、逗号分隔，非法
// 条目整单拒绝）；开关关时列表仍校验——存量坏值不许借关开关
// 悄悄落库。
func nodeWhitelistSettingsFromReq(req map[string]interface{}) (enabled int, enabledPresent bool, extra string, extraPresent bool, err error) {
	if v, ok := req["whitelistEnabled"]; ok {
		enabledPresent = true
		if asBool(v, false) {
			enabled = 1
		}
	}
	if v, ok := req["whitelistExtra"]; ok {
		extraPresent = true
		allow, perr := kernel.ParseAllowList(asString(v))
		if perr != nil {
			return 0, false, "", false, perr
		}
		extra = strings.Join(allow, ", ")
	}
	return enabled, enabledPresent, extra, extraPresent, nil
}

// reconcileFailureNote 把一次节点级同步重下发的失败列表渲染成回执
// warning（T-001 同口径）：离线/不在线类失败不算（节点重连时按
// 新值重布），只点名真失败的内核与原因；原因截断，避免 agent 的
// 长错误撑爆回执。saved 是已落库的动作（「白名单」/「连接日志
// 开关」），kind 是下发物（「白名单」/「连接日志」）。
// F2-APPLY-01 同族：确认待定不是失败——pending 的内核单独成段、
// 措辞「下发已发出，正在确认生效状态」，不得缀「下发失败」；
// 真失败与待定并存时两段都点名；全待定时不带「请检查节点内核
// 状态」尾缀。无真失败、无待定时返回 ""。
func reconcileFailureNote(failures []kernelReconcileFailure, saved, kind string) string {
	var failed, pending []string
	for _, f := range failures {
		if f.Err == nil {
			continue
		}
		if errors.Is(f.Err, ws.ErrNodeOffline) {
			continue
		}
		if errors.Is(f.Err, errApplyConfirmPending) {
			if f.KernelType == "" {
				pending = append(pending, "节点内核下发已发出，正在确认生效状态")
			} else {
				pending = append(pending, fmt.Sprintf("内核「%s」%s下发已发出，正在确认生效状态", f.KernelType, kind))
			}
			continue
		}
		if f.KernelType == "" {
			failed = append(failed, "节点内核查询失败: "+truncate(batchFailureErr(markRepoError(f.Err)).Error(), 200))
			continue
		}
		failed = append(failed, fmt.Sprintf("内核「%s」%s下发失败: %s", f.KernelType, kind, truncate(batchFailureErr(f.Err).Error(), 200)))
	}
	switch {
	case len(failed) > 0 && len(pending) > 0:
		return saved + "已保存，但部分内核下发失败（" + strings.Join(failed, "；") + "），部分内核下发已发出，正在确认生效状态（" + strings.Join(pending, "；") + "），请检查节点内核状态"
	case len(failed) > 0:
		return saved + "已保存，但部分内核下发失败（" + strings.Join(failed, "；") + "），请检查节点内核状态"
	case len(pending) > 0:
		return saved + "已保存，下发已发出，正在确认生效状态（" + strings.Join(pending, "；") + "）"
	default:
		return ""
	}
}

// whitelistReconcileFailureNote 把节点级白名单同步重下发的失败
// 渲染成回执 warning（T-001 同口径）：离线/不在线类失败不算
// （节点重连时按新值重布），只点名真失败的内核与原因；原因截
// 断，避免 agent 的长错误撑爆回执。无真失败时返回 ""。
func whitelistReconcileFailureNote(failures []kernelReconcileFailure) string {
	return reconcileFailureNote(failures, "白名单", "白名单")
}

// connlogReconcileFailureNote 把节点级连接日志开关翻转的内核重
// 下发失败渲染成回执 warning（与 whitelistReconcileFailureNote
// 同口径，B-P3-2）：离线/不在线类失败不算（节点重连时按新值重
// 布），只点名真失败的内核与原因；原因截断，避免 agent 的长错
// 误撑爆回执。无真失败时返回 ""。
func connlogReconcileFailureNote(failures []kernelReconcileFailure) string {
	return reconcileFailureNote(failures, "连接日志开关", "连接日志")
}

// normalizeNodeDisplayGroup 归一节点展示分组标签（纯展示功能，
// 用户 2026-11-09 拍板）：去首尾空白后按列宽 varchar(100) 校验，
// 与节点名称同口径；纯空白归为空（未分组）。
func normalizeNodeDisplayGroup(raw string) (string, error) {
	group := strings.TrimSpace(raw)
	if len([]rune(group)) > 100 {
		return "", fmt.Errorf("分组标签长度不能超过100个字符")
	}
	return group, nil
}

// nodeCreateResponse 是 /api/v1/node/create 的回执 data（方案 A-(a)）：
// 新建节点的 ID 与首个 secret——明文随本次回执一次性返回，关闭
// 后无法再取（库内只存哈希）；丢了须经 /node/install 显式重新签发
// 才轮换。Idempotency-Key 重放回放的是首次回执全文（含同一份
// secret），同键重试不会丢密钥、也不会建出第二个节点。
type nodeCreateResponse struct {
	ID     int64  `json:"id"`
	Secret string `json:"secret"`
}

func (h *Handler) nodeCreate(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		response.WriteJSON(w, response.ErrDefault("请求失败"))
		return
	}
	var req map[string]interface{}
	if err := decodeJSON(r.Body, &req); err != nil {
		response.WriteJSON(w, response.ErrDefault("请求参数错误"))
		return
	}
	// X-P3-27（L-11-2）：与 X-P2-17 同一 Idempotency-Key 机制（创建面）。
	{
		var finish func()
		var replayed bool
		w, finish, replayed = h.idemBegin(w, r, idemUserID(r), "node:create")
		defer finish()
		if replayed {
			return
		}
	}
	// B04-003（R3 K4）：与 nodeUpdate 同口径——在场但不可解析的数值
	// 字段 fail-closed 拒绝（FIX2-A 门此前唯独漏了创建面，expiryTime
	// 传 "abc" 被静默套 0 = 到期时间丢失且回成功）。
	for _, key := range []string{"http", "tls", "socks", "expiryTime", "idleTimeoutSeconds", "edgeIdleTimeoutSeconds", "backstopIdleTimeoutSeconds", "backstopTrickleBps"} {
		if presentNumericFieldInvalid(req, key) {
			response.WriteJSON(w, response.ErrDefault(fmt.Sprintf("%s 参数无效", key)))
			return
		}
	}
	idleTimeoutSeconds, idleTimeoutPresent, idleErr := nodeIdleTimeoutFromReq(req)
	if idleErr != nil {
		response.WriteJSON(w, response.ErrDefault(idleErr.Error()))
		return
	}
	reapSettings, reapErr := nodeReapSettingsFromReq(req)
	if reapErr != nil {
		response.WriteJSON(w, response.ErrDefault(reapErr.Error()))
		return
	}
	connLogEnabled, connLogPresent := nodeConnLogSettingsFromReq(req)
	isIX, isIXPresent := nodeIXSettingsFromReq(req)
	whitelistEnabled, whitelistEnabledPresent, whitelistExtra, whitelistExtraPresent, wlErr := nodeWhitelistSettingsFromReq(req)
	if wlErr != nil {
		response.WriteJSON(w, response.ErrDefault(wlErr.Error()))
		return
	}
	name := asString(req["name"])
	// R30-FIX-F04（写侧归一化，用户 2026-10-26 拍板）：入库前剥离
	// :port 再存。":port-only" 等退化值归一化为空后由下方的空值检查
	// 拒绝。
	// R2 B04-001：归一走 stripAndValidateNodeAddress（先验原始值后
	// 剥离）——旧序「先剥离再校验」使 IsValidNodeAddress 的端口数值
	// 校验不可达，"example.com:abc"、"http://evil.com" 被静默剥成
	// 残缺地址落库。
	serverIP, sErr := stripAndValidateNodeAddress(asString(req["serverIp"]))
	if sErr != nil {
		response.WriteJSON(w, response.ErrDefault(sErr.Error()))
		return
	}
	if name == "" || serverIP == "" {
		response.WriteJSON(w, response.ErrDefault("节点名称和地址不能为空"))
		return
	}
	// R2 K1 枚举复扫（B03-001 同族）：名称按列宽 varchar(100)、网卡名
	// 按 varchar(200) 校验——此前无门，PG 吐原始错误、SQLite 静默存入。
	if len([]rune(name)) > 100 {
		response.WriteJSON(w, response.ErrDefault("节点名称长度不能超过100个字符"))
		return
	}
	if len([]rune(asString(req["interfaceName"]))) > 200 {
		response.WriteJSON(w, response.ErrDefault("网卡名称长度不能超过200个字符"))
		return
	}
	// 展示分组标签（纯展示）：落库前归一＋校验（含保留名拒绝，与
	// 建组面同口径，S3-1），坏值整单拒绝。
	displayGroup, dgErr := validateWritableNodeDisplayGroup(asString(req["displayGroup"]))
	if dgErr != nil {
		response.WriteJSON(w, response.ErrDefault(dgErr.Error()))
		return
	}
	now := time.Now().UnixMilli()
	inx := h.repo.NextIndex("node")
	forwardMode := defaultNodeForwardMode(asString(req["forwardMode"]))
	status := 0
	if forwardMode == "nftables" {
		status = 1
	}
	nodeSecret, err := randomToken(16)
	if err != nil {
		response.WriteJSON(w, response.Err(-2, err.Error()))
		return
	}
	// PORT-CLOSURE F-07(i)：显式 V4/V6 在剥离后复用 IsValidNodeAddress，
	// 双端口即拒（此前只单次剥离、无校验）。
	serverIPV4, err := stripAndValidateNodeAddress(asString(req["serverIpV4"]))
	if err != nil {
		response.WriteJSON(w, response.ErrDefault("节点 IPv4 地址格式无效："+err.Error()))
		return
	}
	serverIPV6, err := stripAndValidateNodeAddress(asString(req["serverIpV6"]))
	if err != nil {
		response.WriteJSON(w, response.ErrDefault("节点 IPv6 地址格式无效："+err.Error()))
		return
	}
	// PORT-CLOSURE F-05：监听地址剥离后须过格式校验，双端口即拒
	// （此前原值落库、零校验；单次剥离缺口见 FIX-PLAN F-05）。
	tcpListenAddr, err := validateListenAddrValue(asString(req["tcpListenAddr"]))
	if err != nil {
		response.WriteJSON(w, response.ErrDefault("TCP 监听地址格式无效："+err.Error()))
		return
	}
	udpListenAddr, err := validateListenAddrValue(asString(req["udpListenAddr"]))
	if err != nil {
		response.WriteJSON(w, response.ErrDefault("UDP 监听地址格式无效："+err.Error()))
		return
	}
	// R2 K1 枚举复扫（B04-001 同族）：extraIPs 与 V4/V6 同口径逐项
	// 先验后剥（此前只剥离不校验，坏端口段被静默吞掉）。
	extraIPs, err := stripAndValidateNodeAddressList(asString(req["extraIPs"]))
	if err != nil {
		response.WriteJSON(w, response.ErrDefault("节点附加 IP 地址格式无效："+err.Error()))
		return
	}
	// B04-003：port 写侧按 parsePortRangeSpec 同口径校验（不可解析/
	// 越界/反序拒绝），不再原样落库。
	portSpec := defaultString(asString(req["port"]), "1000-65535")
	if err := validateNodePortSpec(portSpec); err != nil {
		response.WriteJSON(w, response.ErrDefault(err.Error()))
		return
	}
	// O1-002：直接用 CreateNode 返回的新 ID，不再按 name+serverIP 反查（并发 TOCTOU）。
	// R-078：同名同 IP 唯一性——创建面此前无任何校验，两路并发
	// nodeCreate 均 code 0 落库两行。单面板进程内以 nodeCreateMu
	// 串行化「查重＋落库」临界区，命中即点名拒绝。
	h.nodeCreateMu.Lock()
	dup, dupErr := h.repo.NodeExistsByNameAndServerIP(name, serverIP, 0)
	if dupErr != nil {
		h.nodeCreateMu.Unlock()
		respondInternalError(w, "nodeCreate", dupErr)
		return
	}
	if dup {
		h.nodeCreateMu.Unlock()
		response.WriteJSON(w, response.ErrDefault(fmt.Sprintf("已存在同名同地址的节点（名称 %q，地址 %s），请勿重复创建", name, serverIP)))
		return
	}
	nodeID, err := h.repo.CreateNode(
		name,
		nodeSecret,
		serverIP,
		// R30-FIX-F04：显式字段同口径归一化（写侧）。
		nullableText(serverIPV4),
		nullableText(serverIPV6),
		portSpec,
		nullableText(asString(req["interfaceName"])),
		nullableText(""),
		nullableText(strings.TrimSpace(asString(req["remark"]))),
		nullableUnixMilli(asInt64(req["expiryTime"], 0)),
		nullableText(normalizeNodeRenewalCycle(asString(req["renewalCycle"]))),
		asInt(req["http"], 0),
		asInt(req["tls"], 0),
		asInt(req["socks"], 0),
		now,
		status,
		// PORT-CLOSURE F-05：监听地址已在上方剥离 + 校验后落库。
		defaultString(tcpListenAddr, "[::]"),
		defaultString(udpListenAddr, "[::]"),
		inx,
		// PORT-CLOSURE B-NEW-01 + R2 K1 枚举复扫：extraIPs 已在上方
		// 逐项先验后剥（extraIPs 变量），校验口径与 V4/V6 一致。
		nullableText(extraIPs),
		forwardMode,
	)
	h.nodeCreateMu.Unlock() // R-078：临界区止于落库，后续分步落库不在其内。
	if err != nil {
		respondInternalError(w, "nodeCreate", err)
		return
	}
	if idleTimeoutPresent {
		if err := h.repo.UpdateNodeIdleTimeoutSeconds(nodeID, idleTimeoutSeconds); err != nil {
			// 同 persistNodeSSHConfig 的补偿口径：第二步失败不留
			// 与请求不一致的半成品节点。
			if _, _, delErr := h.deleteNodeByID(nodeID); delErr != nil {
				log.Printf("node create compensation delete failed node_id=%d err=%v", nodeID, delErr)
			}
			respondInternalError(w, "nodeCreate", err)
			return
		}
	}
	if reapSettings.anyPresent() {
		// 根治三字段与 idleTimeoutSeconds 同处置：整组一次落库，
		// 失败补偿删除刚建节点，不留与请求不一致的半成品。
		edge, backstop, trickle := reapSettings.merged(0, 0, 0)
		if err := h.repo.UpdateNodeReapSettings(nodeID, edge, backstop, trickle); err != nil {
			if _, _, delErr := h.deleteNodeByID(nodeID); delErr != nil {
				log.Printf("node create compensation delete failed node_id=%d err=%v", nodeID, delErr)
			}
			respondInternalError(w, "nodeCreate", err)
			return
		}
	}
	// 节点级连接日志开关与白名单随创建落库（未提交即列默认关／
	// 空，失败与上方同处置：补偿删除刚建节点）。创建时节点尚无
	// 内核与运行面，无需重推——开关随首次内核下发／服务同步生效。
	if connLogPresent {
		if err := h.repo.UpdateNodeConnLogEnabled(nodeID, connLogEnabled); err != nil {
			if _, _, delErr := h.deleteNodeByID(nodeID); delErr != nil {
				log.Printf("node create compensation delete failed node_id=%d err=%v", nodeID, delErr)
			}
			respondInternalError(w, "nodeCreate", err)
			return
		}
	}
	// IX 专线标记随创建落库（未提交即列默认关，失败与上方同处置：
	// 补偿删除刚建节点）。标记是写面/下发面的执法元数据，不进
	// agent 配置——创建时节点尚无内核与运行面，无需重推。
	if isIXPresent {
		if err := h.repo.UpdateNodeIsIX(nodeID, isIX); err != nil {
			if _, _, delErr := h.deleteNodeByID(nodeID); delErr != nil {
				log.Printf("node create compensation delete failed node_id=%d err=%v", nodeID, delErr)
			}
			respondInternalError(w, "nodeCreate", err)
			return
		}
	}
	if whitelistEnabledPresent || whitelistExtraPresent {
		if err := h.repo.UpdateNodeWhitelist(nodeID, whitelistEnabled, whitelistExtra); err != nil {
			if _, _, delErr := h.deleteNodeByID(nodeID); delErr != nil {
				log.Printf("node create compensation delete failed node_id=%d err=%v", nodeID, delErr)
			}
			respondInternalError(w, "nodeCreate", err)
			return
		}
	}
	// 展示分组标签随创建落库（空标签即列默认空串、无需写）。失败
	// 与 SSH 配置同处置：补偿删除刚建节点，不留半成品。
	if displayGroup != "" {
		if err := h.repo.UpdateNodeDisplayGroup(nodeID, displayGroup); err != nil {
			if _, _, delErr := h.deleteNodeByID(nodeID); delErr != nil {
				log.Printf("node create compensation delete failed node_id=%d err=%v", nodeID, delErr)
			}
			respondInternalError(w, "nodeCreate", err)
			return
		}
	}
	if err := h.persistNodeSSHConfig(nodeID, req, forwardMode, now, false); err != nil {
		// X-P2-15（L-09-1）：第二步失败补偿删除刚建节点行，不留无 SSH
		// 配置的半成品节点（forward/tunnel 创建均有 delete 回滚，独此
		// 路此前缺）。补偿失败只记日志：原错误仍须回给调用方。
		if _, _, delErr := h.deleteNodeByID(nodeID); delErr != nil {
			log.Printf("node create compensation delete failed node_id=%d err=%v", nodeID, delErr)
		}
		// R2-A01：与 nodeUpdate 同口径——SSH 配置校验定型失败原样回，仓储故障才泛化。
		respondNodeSSHConfigError(w, "nodeCreate", err)
		return
	}
	// 方案 A-(a)：首个 secret 随成功回执一次性返回（建节点时刚生
	// 成的明文，此前在此丢弃）；secret 值永不记日志。
	response.WriteJSON(w, response.OK(nodeCreateResponse{ID: nodeID, Secret: nodeSecret}))
}

func (h *Handler) nodeUpdate(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		response.WriteJSON(w, response.ErrDefault("请求失败"))
		return
	}
	var req map[string]interface{}
	if err := decodeJSON(r.Body, &req); err != nil {
		response.WriteJSON(w, response.ErrDefault("请求参数错误"))
		return
	}
	id := asInt64(req["id"], 0)
	if id <= 0 {
		response.WriteJSON(w, response.ErrDefault("节点ID不能为空"))
		return
	}
	// FIX2-A（V2-07）：在场但不可解析的数值字段 fail-closed，不落
	// 库（expiryTime 旧口径静默套 0 = 清空到期，http/tls/socks 同族）。
	for _, key := range []string{"http", "tls", "socks", "expiryTime", "idleTimeoutSeconds", "edgeIdleTimeoutSeconds", "backstopIdleTimeoutSeconds", "backstopTrickleBps"} {
		if presentNumericFieldInvalid(req, key) {
			response.WriteJSON(w, response.ErrDefault(fmt.Sprintf("%s 参数无效", key)))
			return
		}
	}
	idleTimeoutSeconds, idleTimeoutPresent, idleErr := nodeIdleTimeoutFromReq(req)
	if idleErr != nil {
		response.WriteJSON(w, response.ErrDefault(idleErr.Error()))
		return
	}
	reapSettings, reapErr := nodeReapSettingsFromReq(req)
	if reapErr != nil {
		response.WriteJSON(w, response.ErrDefault(reapErr.Error()))
		return
	}
	connLogEnabled, connLogPresent := nodeConnLogSettingsFromReq(req)
	isIX, isIXPresent := nodeIXSettingsFromReq(req)
	whitelistEnabled, whitelistEnabledPresent, whitelistExtra, whitelistExtraPresent, wlErr := nodeWhitelistSettingsFromReq(req)
	if wlErr != nil {
		response.WriteJSON(w, response.ErrDefault(wlErr.Error()))
		return
	}

	// R-010：编辑前必须读到节点当前行。currentNode 是后续所有 presence

	// Updates write the merged identity even when name/IP are omitted. Read
	// the snapshot under the creation guard so a stale partial update cannot
	// restore an identity that another edit has already freed and reassigned.
	h.nodeCreateMu.Lock()
	identityLocked := true
	unlockIdentity := func() {
		if identityLocked {
			identityLocked = false
			h.nodeCreateMu.Unlock()
		}
	}
	defer unlockIdentity()
	currentStatus, currentHTTP, currentTLS, currentSocks, err := h.repo.GetNodeStatusFields(id)
	if err != nil {
		if err == sql.ErrNoRows {
			response.WriteJSON(w, response.ErrDefault("节点不存在"))
			return
		}
		respondInternalError(w, "nodeUpdate", err)
		return
	}

	newHTTP := asInt(req["http"], currentHTTP)
	newTLS := asInt(req["tls"], currentTLS)
	newSocks := asInt(req["socks"], currentSocks)
	currentForwardMode, err := h.repo.GetNodeForwardMode(id)
	if err != nil {
		respondInternalError(w, "nodeUpdate", err)
		return
	}
	// A2-04（BC-06）：真部分更新——未传字段保持现值。旧口径未传
	// forwardMode 时 defaultNodeForwardMode("") 恒回 "agent"，会把
	// nftables 节点静默翻回 agent 模式；name/serverIp/port/监听地址/
	// 附加字段同理被清空或复位。currentNode 为保值来源。
	currentNode, err := h.repo.GetNodeByID(id)
	if err != nil {
		respondInternalError(w, "nodeUpdate", err)
		return
	}
	if currentNode == nil {
		response.WriteJSON(w, response.ErrDefault("节点不存在"))
		return
	}
	forwardMode := defaultNodeForwardMode(currentForwardMode)
	if _, ok := req["forwardMode"]; ok {
		forwardMode = defaultNodeForwardMode(strings.TrimSpace(asString(req["forwardMode"])))
	}
	serverIP := currentNode.ServerIP
	if _, ok := req["serverIp"]; ok {
		// R30-FIX-F04（写侧归一化）：仅提交的字段归一化；未提交
		// 的字段保持存量原值。
		// R2 B04-001：同 nodeCreate——先验原始值后剥离（下方对合并值
		// 的 IsValidNodeAddress 仍保留，覆盖未提交的存量保值路径）。
		v, vErr := stripAndValidateNodeAddress(asString(req["serverIp"]))
		if vErr != nil {
			response.WriteJSON(w, response.ErrDefault(vErr.Error()))
			return
		}
		// B04-002（R3 K4）：显式提交的 serverIp 归一后为空与
		// nodeCreate 同口径拒绝（空串按 strip 定义返回 ("", nil)，
		// 旧口径直接落库空地址、节点随即不可拨）。
		if v == "" {
			response.WriteJSON(w, response.ErrDefault("节点名称和地址不能为空"))
			return
		}
		serverIP = v
	}
	if serverIP != "" {
		if err := IsValidNodeAddress(serverIP); err != nil {
			response.WriteJSON(w, response.ErrDefault(err.Error()))
			return
		}
	}
	// R35-FIX-F01（a）：转发模式翻转不迁移任何数据面服务——由 agent
	// 翻为 nftables 时既有 gost 服务会继续监听，由 nftables 翻回
	// agent 时既有 nft 规则会继续生效；翻转后 tunnelUsesNftables
	//（ANY 语义）立即改变，暂停/删除/恢复只走 nft 分支且只处理
	// entryNodeIDs[0]，另一引擎的服务永不被触碰。任一方向的翻转在
	// 节点仍是已有转发隧道的入口节点时一律前置拒绝并点名隧道；
	// 修复路径是先删除或移出该隧道的转发（或编辑隧道去掉本节点
	// 入口），而不是翻完再补。未改变模式的部分更新不受影响。
	if forwardMode != defaultNodeForwardMode(currentForwardMode) {
		if ref, gErr := h.entryNodeTunnelWithForwards(id); gErr != nil {
			respondInternalError(w, "nodeUpdate", gErr)
			return
		} else if ref.ID > 0 {
			response.WriteJSON(w, response.ErrDefault(fmt.Sprintf("节点 %s 是隧道 %s（ID %d）的入口节点，该隧道下已有转发；请先删除或移出转发后再切换转发模式", currentNode.Name, ref.Name, ref.ID)))
			return
		}
	}
	usesNftablesRuntime := forwardMode == "nftables" || defaultNodeForwardMode(currentForwardMode) == "nftables"
	protocolChanged := newHTTP != currentHTTP || newTLS != currentTLS || newSocks != currentSocks
	// R4B03-002（裁定方案①）：协议三开关是面板权威字段——本地节点
	// 离线时旧口径跳过下发仍落库回成功，而节点重连握手会以 agent
	// 本地值无条件覆回（UpdateNodeOnline），修改无声丢失。与前端
	// 既定口径一致：本地节点不在线且三开关有变更时整单拒绝并点名，
	// 不落库；其他字段的离线修改不受此门影响。
	if protocolChanged && !usesNftablesRuntime && currentStatus != 1 {
		response.WriteJSON(w, response.ErrDefault("节点未在线，等待节点上线后再设置"))
		return
	}
	// A2-04：其余字段同理按 presence 解析（未传用现值，含 sql.Null* 直传）。
	resolveText := func(key string, current interface{}) interface{} {
		if _, ok := req[key]; ok {
			return nullableText(asString(req[key]))
		}
		return current
	}
	// R30-FIX-F04：节点地址字段的归一化版 resolve——仅提交的字段
	// 剥离 :port 后存；未提交的字段保持存量原值（存量不改写）。
	resolveNodeIP := func(key string, current interface{}) interface{} {
		if _, ok := req[key]; ok {
			return nullableText(stripShareHostPort(asString(req[key])))
		}
		return current
	}
	// PORT-CLOSURE B-NEW-01（顺手收口）：仅提交的 extraIPs 按逗号
	// 分项剥离 :port 后存；未提交的字段保持存量原值。
	// R2 K1 枚举复扫（B04-001 同族）：剥离改走先验后剥的 List 变体
	// （提交值已在下方预检报错，此处结果与其一致）。
	resolveExtraIPs := func(key string, current interface{}) interface{} {
		if _, ok := req[key]; ok {
			stripped, _ := stripAndValidateNodeAddressList(asString(req[key]))
			return nullableText(stripped)
		}
		return current
	}
	// PORT-CLOSURE F-07(i)：仅提交的 V4/V6 字段在剥离后复用
	// IsValidNodeAddress，双端口即拒（与 nodeCreate 同口径）。
	if _, ok := req["serverIpV4"]; ok {
		if _, err := stripAndValidateNodeAddress(asString(req["serverIpV4"])); err != nil {
			response.WriteJSON(w, response.ErrDefault("节点 IPv4 地址格式无效："+err.Error()))
			return
		}
	}
	if _, ok := req["serverIpV6"]; ok {
		if _, err := stripAndValidateNodeAddress(asString(req["serverIpV6"])); err != nil {
			response.WriteJSON(w, response.ErrDefault("节点 IPv6 地址格式无效："+err.Error()))
			return
		}
	}
	// R2 K1 枚举复扫（B04-001 同族）：extraIPs 仅提交时逐项先验后剥，
	// 与 nodeCreate 同口径。
	if _, ok := req["extraIPs"]; ok {
		if _, err := stripAndValidateNodeAddressList(asString(req["extraIPs"])); err != nil {
			response.WriteJSON(w, response.ErrDefault("节点附加 IP 地址格式无效："+err.Error()))
			return
		}
	}
	nodeName := currentNode.Name
	if _, ok := req["name"]; ok {
		nodeName = asString(req["name"])
		// B04-002（R3 K4）：显式提交空名称与 nodeCreate 同口径拒绝
		//（未提交时保持现值，A2-04 语义不变）。
		if nodeName == "" {
			response.WriteJSON(w, response.ErrDefault("节点名称和地址不能为空"))
			return
		}
	}
	// R2 K1 枚举复扫（B03-001 同族）：显式提交的名称/网卡名按列宽
	// 校验（presence 口径，存量值不连坐）。
	if _, ok := req["name"]; ok && len([]rune(nodeName)) > 100 {
		response.WriteJSON(w, response.ErrDefault("节点名称长度不能超过100个字符"))
		return
	}
	if _, ok := req["interfaceName"]; ok && len([]rune(asString(req["interfaceName"]))) > 200 {
		response.WriteJSON(w, response.ErrDefault("网卡名称长度不能超过200个字符"))
		return
	}
	// R-078 同族收口：改名/改地址使（名称，地址）落到另一已存节点
	// 的对子上时拒绝，不留与 nodeCreate 同形的重名行。仅对子变
	// 更时查（未变时放行，存量重名行上的无关编辑不连坐）。
	if nodeName != currentNode.Name || serverIP != currentNode.ServerIP {
		dup, dupErr := h.repo.NodeExistsByNameAndServerIP(nodeName, serverIP, id)
		if dupErr != nil {
			respondInternalError(w, "nodeUpdate", dupErr)
			return
		}
		if dup {
			response.WriteJSON(w, response.ErrDefault(fmt.Sprintf("已存在同名同地址的节点（名称 %q，地址 %s），请勿重复创建", nodeName, serverIP)))
			return
		}
	}
	// 展示分组标签（纯展示）：presence 口径——未传保持现值、显式
	// 传空＝脱组回未分组；归一与校验同 nodeCreate（含保留名拒绝，
	// S3-1），坏值整单拒绝。
	var displayGroup *string
	if _, ok := req["displayGroup"]; ok {
		g, gErr := validateWritableNodeDisplayGroup(asString(req["displayGroup"]))
		if gErr != nil {
			response.WriteJSON(w, response.ErrDefault(gErr.Error()))
			return
		}
		displayGroup = &g
	}
	nodePort := currentNode.Port
	if _, ok := req["port"]; ok {
		nodePort = defaultString(asString(req["port"]), "1000-65535")
	}
	if strings.TrimSpace(nodePort) == "" {
		nodePort = "1000-65535"
	}
	// B04-003：仅校验本次提交的 port（存量非法值做无关编辑不连坐，
	// 与 R11X-008/009 的 presence 口径一致），口径同 nodeCreate。
	if _, ok := req["port"]; ok {
		if err := validateNodePortSpec(nodePort); err != nil {
			response.WriteJSON(w, response.ErrDefault(err.Error()))
			return
		}
	}
	remarkVal := interface{}(currentNode.Remark)
	if _, ok := req["remark"]; ok {
		remarkVal = nullableText(strings.TrimSpace(asString(req["remark"])))
	}
	expiryVal := interface{}(currentNode.ExpiryTime)
	if _, ok := req["expiryTime"]; ok {
		expiryVal = nullableUnixMilli(asInt64(req["expiryTime"], 0))
	}
	renewalVal := interface{}(currentNode.RenewalCycle)
	if _, ok := req["renewalCycle"]; ok {
		renewalVal = nullableText(normalizeNodeRenewalCycle(asString(req["renewalCycle"])))
	}
	tcpAddr := currentNode.TCPListenAddr
	if _, ok := req["tcpListenAddr"]; ok {
		// PORT-CLOSURE F-05：仅提交的字段剥离 + 校验后存；未提交的
		// 字段保持存量原值（存量不改写）。
		v, err := validateListenAddrValue(asString(req["tcpListenAddr"]))
		if err != nil {
			response.WriteJSON(w, response.ErrDefault("TCP 监听地址格式无效："+err.Error()))
			return
		}
		tcpAddr = defaultString(v, "[::]")
	}
	if strings.TrimSpace(tcpAddr) == "" {
		tcpAddr = "[::]"
	}
	udpAddr := currentNode.UDPListenAddr
	if _, ok := req["udpListenAddr"]; ok {
		v, err := validateListenAddrValue(asString(req["udpListenAddr"]))
		if err != nil {
			response.WriteJSON(w, response.ErrDefault("UDP 监听地址格式无效："+err.Error()))
			return
		}
		udpAddr = defaultString(v, "[::]")
	}
	if strings.TrimSpace(udpAddr) == "" {
		udpAddr = "[::]"
	}

	now := time.Now().UnixMilli()
	// R6-21：SSH 配置的解析与校验前置到字段落库之前。旧顺序先
	// UpdateNode 落全部字段、再 persistNodeSSHConfig，其确定性
	// 校验失败（配置不完整/端口无效等）回错时字段已生效、回执
	// 却不披露，属两段写非原子。校验只依赖请求与已存 SSH 配置
	// （均可先行读取），故先 resolve 求解并校验、整单拒绝零落
	// 库；落库后 apply 只剩单次仓库写，其失败只能是仓库错误。
	// 与 kernelControl 的 B11-002 回执披露口径不同：那里的第二段
	// 是不可预检的远程下发，这里的第二段是本地确定性校验，可
	// 前置消除而非仅披露。
	sshPlan, err := h.resolveNodeSSHConfig(id, req, forwardMode, true)
	if err != nil {
		// R2-A01：SSH 配置校验定型失败原样回（TestNodeUpdateSSH），仓储故障才泛化。
		respondNodeSSHConfigError(w, "nodeUpdate", err)
		return
	}
	// Remote protocol changes are effects too: reject every deterministic
	// field/SSH validation failure before changing the live agent.
	if currentStatus == 1 && !usesNftablesRuntime && protocolChanged {
		if err := h.applyNodeProtocolChange(id, newHTTP, newTLS, newSocks); err != nil {
			response.WriteJSON(w, response.ErrDefault(err.Error()))
			return
		}
	}
	// S2-4/5（A1 同形残留）：interfaceName 与 tcpListenAddr/
	// udpListenAddr 同为生成面输入——前者进转发服务 metadata
	// "interface" 与链 hop/出口服务，后者决定生成服务的监听
	// 地址——与 idleTimeoutSeconds 同形：只落库不重推则运行中
	// agent 恒用旧值，须等下次重布/重连才生效。此处按落库口径
	// 归一后与存量比对（interfaceName 空白提交按 nullableText
	// 口径落 NULL、比对作空串；监听地址空值按写路径归一
	// "[::]"），UpdateNode 成功后值真变化才走 A1 同一条重推
	// 漏斗（见下方紧随落库的分支）。
	interfaceNameChanged := false
	if _, ok := req["interfaceName"]; ok {
		submitted := asString(req["interfaceName"])
		if strings.TrimSpace(submitted) == "" {
			submitted = ""
		}
		interfaceNameChanged = submitted != currentNode.InterfaceName.String
	}
	currentTCPListenAddr := currentNode.TCPListenAddr
	if strings.TrimSpace(currentTCPListenAddr) == "" {
		currentTCPListenAddr = "[::]"
	}
	currentUDPListenAddr := currentNode.UDPListenAddr
	if strings.TrimSpace(currentUDPListenAddr) == "" {
		currentUDPListenAddr = "[::]"
	}
	listenAddrChanged := tcpAddr != currentTCPListenAddr || udpAddr != currentUDPListenAddr
	if err := h.repo.UpdateNode(id,
		nodeName,
		serverIP,
		resolveNodeIP("serverIpV4", currentNode.ServerIPV4),
		resolveNodeIP("serverIpV6", currentNode.ServerIPV6),
		nodePort,
		resolveText("interfaceName", currentNode.InterfaceName),
		resolveExtraIPs("extraIPs", currentNode.ExtraIPs),
		remarkVal,
		expiryVal,
		renewalVal,
		forwardMode,
		newHTTP,
		newTLS,
		newSocks,
		tcpAddr,
		udpAddr,
		now,
	); err != nil {
		if currentStatus == 1 && !usesNftablesRuntime && protocolChanged {
			log.Printf("nodeUpdate: persistence failed after SetProtocol node_id=%d err=%v", id, err)
			response.WriteJSON(w, response.Err(-2, "节点协议设置已下发，但保存节点信息失败，请检查节点实际状态后重试"))
			return
		}
		respondInternalError(w, "nodeUpdate", err)
		return
	}
	unlockIdentity()
	if interfaceNameChanged || listenAddrChanged {
		// S2-4/5：值已落库，运行面重推与 idleTimeoutSeconds 走
		// 同一漏斗（repushNodeRuntimeAfterSettingChange：离线/
		// nftables 跳过，离线节点重连时 onNodeOnline 按 DB 新值
		// 重布）。
		log.Printf("node runtime inputs updated node_id=%d interface_changed=%v listen_addr_changed=%v operator_id=%d (runtime repush queued if online)",
			id, interfaceNameChanged, listenAddrChanged, idemUserID(r))
		h.repushNodeRuntimeAfterSettingChange(id)
	}
	if idleTimeoutPresent {
		// 无进展拆除阈值走独立 setter（UpdateNode 的全字段签名不
		// 为单个新字段再膨胀）；失败如实报错，不静默吞。
		if err := h.repo.UpdateNodeIdleTimeoutSeconds(id, idleTimeoutSeconds); err != nil {
			respondInternalError(w, "nodeUpdate", err)
			return
		}
		if idleTimeoutSeconds != currentNode.IdleTimeoutSeconds {
			// F-212-A：该值随生成服务 metadata 下发，只落库不重推
			// 则运行中 agent 的 gost.json 恒为旧值、旋钮永不生效。
			// 值真变化时走重连同款整节点重推漏斗（离线节点跳过，
			// 其重连时 onNodeOnline 按 DB 新值重布）。
			log.Printf("node idle timeout updated node_id=%d seconds=%d operator_id=%d (runtime repush queued if online)",
				id, idleTimeoutSeconds, idemUserID(r))
			h.repushNodeRuntimeAfterSettingChange(id)
		}
	}
	if reapSettings.anyPresent() {
		// 根治三字段走同一条独立 setter＋重推漏斗（与
		// idleTimeoutSeconds 同形）：整组按 presence 合并后一次
		// 落库，合并值与存量任一不同才重推。
		edge, backstop, trickle := reapSettings.merged(
			currentNode.EdgeIdleTimeoutSeconds,
			currentNode.BackstopIdleTimeoutSeconds,
			currentNode.BackstopTrickleBps)
		if err := h.repo.UpdateNodeReapSettings(id, edge, backstop, trickle); err != nil {
			respondInternalError(w, "nodeUpdate", err)
			return
		}
		if edge != currentNode.EdgeIdleTimeoutSeconds ||
			backstop != currentNode.BackstopIdleTimeoutSeconds ||
			trickle != currentNode.BackstopTrickleBps {
			log.Printf("node reap settings updated node_id=%d edge=%d backstop=%d trickle_bps=%d operator_id=%d (runtime repush queued if online)",
				id, edge, backstop, trickle, idemUserID(r))
			h.repushNodeRuntimeAfterSettingChange(id)
		}
	}
	// 节点级连接日志开关：落库后真变更才重推——repush 让 agent
	// 收到新开关（服务配置 metadata），内核重下发（reconcile）
	// 让日志形态与名单收敛。开关只控采集，不删历史行。重下发
	// 走 Collect 同步回执（与白名单同形，B-P3-2）：异步静默会
	// 让开关显示 ON、回执成功，而采集实际未生效——正是原始投
	// 诉“还是看不见”的同族形态。下发失败点名进回执（见尾部
	// connlogFailures）；更新本身已落库；离线节点不算失败
	// （重连时按新值重布）。
	var connlogFailures []kernelReconcileFailure
	if connLogPresent {
		if err := h.repo.UpdateNodeConnLogEnabled(id, connLogEnabled); err != nil {
			respondInternalError(w, "nodeUpdate", err)
			return
		}
		if connLogEnabled != currentNode.ConnLogEnabled {
			log.Printf("node connlog setting updated node_id=%d enabled=%d operator_id=%d (runtime repush queued if online)", id, connLogEnabled, idemUserID(r))
			h.repushNodeRuntimeAfterSettingChange(id)
			connlogFailures = h.reconcileNodeKernelsCollect(id)
		}
	}
	// IX 专线标记（C-C2-01）：只落库，不重推——标记本身不进 agent
	// 配置、不拆正在跑的服务；存量 TLS 隧道/入站只在下次编辑/
	// 重推/下发时被拦。默认关，翻开即执法，不破坏已有配置。
	if isIXPresent {
		if err := h.repo.UpdateNodeIsIX(id, isIX); err != nil {
			respondInternalError(w, "nodeUpdate", err)
			return
		}
		if isIX != currentNode.IsIX {
			log.Printf("node ix setting updated node_id=%d enabled=%d operator_id=%d", id, isIX, idemUserID(r))
		}
	}
	// 节点级入站白名单：落库后真变更才同步重下发全部内核——
	// 渲染时合并即继承：开→全部入站生效节点列表，关→逐入站照
	// 旧。下发失败点名进回执（见尾部 whitelistFailures），更
	// 新本身已落库；离线节点不算失败（重连时按新值重布）。
	var whitelistFailures []kernelReconcileFailure
	if whitelistEnabledPresent || whitelistExtraPresent {
		newWhitelistEnabled := currentNode.WhitelistEnabled
		if whitelistEnabledPresent {
			newWhitelistEnabled = whitelistEnabled
		}
		newWhitelistExtra := currentNode.WhitelistExtra
		if whitelistExtraPresent {
			newWhitelistExtra = whitelistExtra
		}
		if err := h.repo.UpdateNodeWhitelist(id, newWhitelistEnabled, newWhitelistExtra); err != nil {
			respondInternalError(w, "nodeUpdate", err)
			return
		}
		if newWhitelistEnabled != currentNode.WhitelistEnabled || newWhitelistExtra != currentNode.WhitelistExtra {
			log.Printf("node whitelist setting updated node_id=%d enabled=%d operator_id=%d", id, newWhitelistEnabled, idemUserID(r))
			whitelistFailures = h.reconcileNodeKernelsCollect(id)
		}
	}
	// 展示分组标签在主字段落库后单独落列（纯展示，不参与下方地
	// 址变更重算面）。
	if displayGroup != nil {
		if err := h.repo.UpdateNodeDisplayGroup(id, *displayGroup); err != nil {
			respondInternalError(w, "nodeUpdate", err)
			return
		}
	}
	if err := h.applyNodeSSHConfig(id, sshPlan, now); err != nil {
		respondInternalError(w, "nodeUpdate", err)
		return
	}
	if forwardMode == "nftables" && currentStatus != 1 {
		if err := h.repo.UpdateNodeStatus(id, 1); err != nil {
			respondInternalError(w, "nodeUpdate", err)
			return
		}
	}
	// R2X-008/R2X-009 子项③（E S-1）：节点地址（ServerIP/V4/V6/ExtraIPs）
	// 是物化状态的两处输入——入站白名单的拨号节点地址集与落地在本节点
	// 的中转 RemoteAddr。改址落库后：刷新经本节点拨号的全部入站白
	// 名单，并对落在本节点的 Managed 中转逐条重算 RemoteAddr。
	addrChanged := serverIP != currentNode.ServerIP
	// R30-FIX-F04：变更检测按归一化后的提交值比对——提交与存量
	// 仅差 :port 时不触发无意义的白名单/中转重算。
	if _, ok := req["serverIpV4"]; ok && stripShareHostPort(asString(req["serverIpV4"])) != currentNode.ServerIPV4.String {
		addrChanged = true
	}
	if _, ok := req["serverIpV6"]; ok && stripShareHostPort(asString(req["serverIpV6"])) != currentNode.ServerIPV6.String {
		addrChanged = true
	}
	if _, ok := req["extraIPs"]; ok && stripShareHostPortList(asString(req["extraIPs"])) != currentNode.ExtraIPs.String {
		addrChanged = true
	}
	// T-001：改址后白名单刷新失败进回执 warning——更新本身已落库
	// 成功，但相关入站仍按旧拨号地址放行。
	var refreshFailed, refreshPending []int64
	if addrChanged {
		// R3X-015：拨号入站集查询失败不得静默当空集跳过刷新——记
		// 错留痕（更新本身已落库，此面为刷新面而非删除守卫）。
		if dialedIDs, derr := h.inboundIDsDialedByNode(id); derr != nil {
			log.Printf("node update: dialed-inbound lookup failed node_id=%d err=%v (whitelist refresh skipped)", id, derr)
		} else {
			refreshFailed, refreshPending = h.refreshInboundWhitelists(dialedIDs)
		}
		// C-REA1-01（同族漏网）：此处只消费入站 ID 做中继远端地址
		// 重同步，不消费密钥——走原始行，坏行不得跳过整节刷新。
		if nodeInbounds, err := h.repo.ListNodeInboundsByNodeRaw(id); err == nil {
			for _, inbound := range nodeInbounds {
				for _, warning := range h.resyncManagedRelayRemoteAddrsForInbound(inbound.ID) {
					log.Printf("node update: relay remote addr resync node_id=%d inbound_id=%d: %s", id, inbound.ID, warning)
				}
			}
		}
		// S2-6（回头看观察项核实属实）：链式隧道上一跳的拨号地址
		// 在生成时由目标节点地址派生并嵌进上一跳节点的 chains
		// 配置（buildTunnelChainConfig → selectTunnelDialHost 按
		// 目标节点 ServerIP/V4/V6 取址），是节点地址的第三处物化
		// 状态——上述白名单与 Managed 中转 RemoteAddr 两处刷新
		// 都不覆盖此面，改址后上一跳仍拨旧址，只能等某次隧道编
		// 辑或任一参与节点重连才被动收敛。此处走与 A1 同一条整
		// 节点重推漏斗：redeployLocalNodeRuntime 按参与关系枚举
		// 本节点全部活跃隧道并整隧道重布，生成面按 DB 新址重算
		// 每一跳拨号地址、下发全部参与节点（离线/nftables 跳过
		// 口径一致，离线节点重连时 onNodeOnline 按新值重布）。
		log.Printf("node address changed node_id=%d operator_id=%d (tunnel chain repush queued if online)", id, idemUserID(r))
		h.repushNodeRuntimeAfterSettingChange(id)
	}
	// T-001：三处失败点名合并进同一回执（B-P3-1＋B-P3-2）——
	// 连接日志重下发、白名单同步重下发、改址刷新，任一失败都
	// 点名；先 return 会遮蔽后一处（白名单 note 曾遮住改址刷
	// 新失败）。无失败时回空成功。
	var notes []string
	if note := connlogReconcileFailureNote(connlogFailures); note != "" {
		notes = append(notes, note)
	}
	if note := whitelistReconcileFailureNote(whitelistFailures); note != "" {
		notes = append(notes, note)
	}
	if len(refreshFailed) > 0 {
		notes = append(notes, whitelistRefreshFailureNote(refreshFailed)+"，请检查节点内核状态")
	}
	if note := whitelistRefreshPendingNote(refreshPending); note != "" {
		notes = append(notes, note)
	}
	if len(notes) > 0 {
		response.WriteJSON(w, response.OKWithWarning(nil, strings.Join(notes, "；")))
		return
	}
	response.WriteJSON(w, response.OKEmpty())
}

// nodeSSHConfigPlan is the resolved outcome of the SSH config
// validation phase: everything persistNodeSSHConfig would write,
// computed and fully validated before anything is persisted.
// R6-21 split the function into resolve/apply because nodeUpdate
// used to persist the node fields first and only then discover a
// deterministic SSH validation failure — the update reported an
// error while the fields had already landed, with a receipt that
// disclosed neither fact. The validation depends only on the
// request and the stored SSH config (both readable up front), so
// nodeUpdate now resolves first and rejects the whole update
// before any write; apply then performs the single write, whose
// only remaining failure mode is a repository error.
type nodeSSHConfigPlan struct {
	noop  bool
	input repo.NftSSHConfigInput
}

// nodeSSHConfigError 是节点 SSH 配置校验的定型失败：文案由请求
// 与既存配置唯一确定，不含仓储原文。调用方以 errors.As 分流后
// 原样回执（msg 字段访问），仓储故障仍走通用文案。R2-A01：
// TestNodeUpdateSSH 的定型恢复（「nftables 节点 SSH 密码不能为空」）。
type nodeSSHConfigError struct {
	msg string
}

func (e *nodeSSHConfigError) Error() string { return e.msg }

// sshCredentialUndecryptableMsg 是节点 SSH 凭据解密失败的定型回执
// （P2-2）：密钥已更换/丢失时，管理员看到的不再是通用“系统错误”，
// 而是直接点名密钥问题与唯一自救动作（重新录入）。
const sshCredentialUndecryptableMsg = "凭据无法用当前密钥解密（密钥可能已更换/丢失），请重新录入"

// respondNodeSSHConfigError 是 SSH 配置校验的调用点分流：定型
// 校验失败原样回执、仓储故障走通用文案。门禁口径：msg 字段访问
// 天然沉默，与 kernelVersionGateError 的 errors.As 分流同形。
// P2-2：解密失败（ErrSSHCredentialUndecryptable）单独分流——点名
// 是密钥问题并请重新录入，不走通用“系统错误”。
func respondNodeSSHConfigError(w http.ResponseWriter, op string, err error) {
	var nse *nodeSSHConfigError
	if errors.As(err, &nse) {
		response.WriteJSON(w, response.ErrDefault(nse.msg))
		return
	}
	if errors.Is(err, repo.ErrSSHCredentialUndecryptable) {
		response.WriteJSON(w, response.ErrDefault(sshCredentialUndecryptableMsg))
		return
	}
	respondInternalError(w, op, err)
}

func (h *Handler) resolveNodeSSHConfig(nodeID int64, req map[string]interface{}, forwardMode string, preserveSecrets bool) (*nodeSSHConfigPlan, error) {
	if h == nil || h.repo == nil {
		return nil, &nodeSSHConfigError{msg: "handler not initialized"}
	}
	if nodeID <= 0 {
		return nil, &nodeSSHConfigError{msg: "节点ID不能为空"}
	}
	// R5A-01：模式切换不得静默删除 SSH 配置。切到 agent 只是让
	// 采集改走 agent 上报，配置本身仍是该节点的属性：采集枚举
	// （ListNftablesNodesForCollection）只取 forward_mode =
	// nftables 的节点，保留的行在 agent 模式下是惰性的，切回
	// nftables 即恢复采集，不会双采也不会误采。旧口径在此直接
	// 删行，而切回时更新路径 preserveSecrets=true 且模式切换请求
	// 本身不带 sshConfig 整段，V2-06 守卫直接 return nil“整段
	// 不动”——行已被删，不动就是永远删了，全程无报错无提示，
	// 节点静默脱离 SSH 采集集。删行分支自 v1.0.0（2026-10-18）
	// 就有，V2-06 守卫自 2026-10-21；最近才频繁踩到是因为
	// nftables 模式拦装内核（code -1）逼大家走“agent 装内核再
	// 切回”——即用户唯一真实的切换场景。
	if forwardMode != "nftables" {
		return &nodeSSHConfigPlan{noop: true}, nil
	}
	// V2-06：部分更新（preserveSecrets=true）未带 sshConfig 整段时
	// 整段不动——旧实现仍会用请求值重建并 upsert，其中 port 被
	// asInt(...,22) 填成 22 后保值分支（port<=0 才保值）永不触发，
	// 任何不带完整 sshConfig 的 nodeUpdate 都把非 22 端口的 nft
	// 节点 SSH 配置静默改回 22，数据面随之失联。
	if preserveSecrets {
		if _, ok := req["sshConfig"]; !ok {
			return &nodeSSHConfigPlan{noop: true}, nil
		}
	}
	cfgMap := asMap(req["sshConfig"])
	host := strings.TrimSpace(asString(cfgMap["host"]))
	if host == "" {
		// R30-FIX-F03（sweep）：serverIp 派生的 SSH host 回退可含
		// :port；下游 runner 以 JoinHostPort(host, sshPort) 拼出
		// "IP:port:22" 畸形地址致拨号失败。仅此派生分支剥离，
		// 显式填的 sshConfig.host 不动。
		host = stripShareHostPort(asString(req["serverIp"]))
	}
	// V2-06/V2-07：port 改 presence/零值语义——缺席即 0，更新路径
	// 由下方保值分支回填既有值，create 路径由既有校验（port<=0
	// 报错）明确拒绝，不再静默默认 22；在场但不可解析直接报错。
	if rawPort, ok := cfgMap["port"]; ok && asString(rawPort) != "" {
		if _, err := strconv.ParseInt(asString(rawPort), 10, 64); err != nil {
			return nil, &nodeSSHConfigError{msg: "nftables 节点 SSH 端口无效"}
		}
	}
	port := asInt(cfgMap["port"], 0)
	username := strings.TrimSpace(asString(cfgMap["username"]))
	authType := strings.TrimSpace(asString(cfgMap["authType"]))
	password := asString(cfgMap["password"])
	privateKey := asString(cfgMap["privateKey"])
	passphrase := asString(cfgMap["passphrase"])
	sudoMode := strings.TrimSpace(asString(cfgMap["sudoMode"]))

	// P2-2：旧凭据解密失败（密钥已更换/丢失）时不再整单拒绝——先以
	// 原始行取回 host/port/username 等明文字段，再要求请求自带新凭
	// 据重录；新凭据随本次更新落库覆盖坏密文，节点即自救，无须删节
	// 点重建或动数据库。请求未带够新凭据时，返回点名密钥问题的定
	// 型错误（见下方 authType 校验分支）。
	secretsUndecryptable := false
	if preserveSecrets {
		existing, err := h.repo.GetNodeSSHConfig(nodeID)
		if err != nil && !errors.Is(err, sql.ErrNoRows) {
			if errors.Is(err, repo.ErrSSHCredentialUndecryptable) {
				secretsUndecryptable = true
				if raw, rawErr := h.repo.GetNodeSSHConfigRaw(nodeID); rawErr == nil && raw != nil {
					existing = raw
				} else {
					existing = nil
				}
			} else {
				// R2-F4-01：仓储直通，标记后由调用方守卫泛化。
				return nil, markRepoError(err)
			}
		}
		if existing != nil {
			if host == "" {
				host = strings.TrimSpace(existing.Host)
			}
			if port <= 0 {
				port = existing.Port
			}
			if username == "" {
				username = strings.TrimSpace(existing.Username)
			}
			if authType == "" {
				authType = strings.TrimSpace(existing.AuthType)
			}
			// 解密失败时既存凭据是打不开的密文，绝不得回填进计划
			// （回填即把坏密文原样保留，用户还以为已修好）；只
			// 有能解密的既存凭据才参与保值。
			if !secretsUndecryptable {
				if strings.TrimSpace(password) == "" && existing.Password.Valid {
					password = existing.Password.String
				}
				if strings.TrimSpace(privateKey) == "" && existing.PrivateKey.Valid {
					privateKey = existing.PrivateKey.String
				}
				if strings.TrimSpace(passphrase) == "" && existing.Passphrase.Valid {
					passphrase = existing.Passphrase.String
				}
			}
			if sudoMode == "" {
				sudoMode = strings.TrimSpace(existing.SudoMode)
			}
		}
	}

	if host == "" || username == "" {
		return nil, &nodeSSHConfigError{msg: "nftables 节点 SSH 配置不完整"}
	}
	// 复扫 R-04：SSH host 是拨号目标主机名（runner 以
	// JoinHostPort(host, sshPort) 拼地址），显式填值此前无任何
	// 主机名校验；空标签在任何 DNS 下都不可解析，写面即拒。
	// serverIp 派生分支已由节点地址门覆盖，此处复核无害。
	if err := validateNoEmptyLabelAddr(host); err != nil {
		return nil, &nodeSSHConfigError{msg: fmt.Sprintf("nftables 节点 SSH 主机名格式无效：%s", err.Error())}
	}
	if port <= 0 || port > 65535 {
		return nil, &nodeSSHConfigError{msg: "nftables 节点 SSH 端口无效"}
	}

	authType = strings.ToLower(authType)
	switch authType {
	case "password":
		if strings.TrimSpace(password) == "" {
			// P2-2：旧凭据解不开、请求又没带新口令时，缺的不是“口
			// 令未填”而是“旧凭据已无法解密”——点名密钥问题，请重录。
			if secretsUndecryptable {
				return nil, &nodeSSHConfigError{msg: sshCredentialUndecryptableMsg}
			}
			return nil, &nodeSSHConfigError{msg: "nftables 节点 SSH 密码不能为空"}
		}
		privateKey = ""
	case "private_key", "":
		authType = "private_key"
		if strings.TrimSpace(privateKey) == "" {
			if secretsUndecryptable {
				return nil, &nodeSSHConfigError{msg: sshCredentialUndecryptableMsg}
			}
			return nil, &nodeSSHConfigError{msg: "nftables 节点 SSH 私钥不能为空"}
		}
		password = ""
	default:
		return nil, &nodeSSHConfigError{msg: "nftables 节点 SSH 认证方式无效"}
	}

	switch strings.ToLower(sudoMode) {
	case "", "none":
		sudoMode = "none"
	case "sudo", "sudo_su":
	default:
		return nil, &nodeSSHConfigError{msg: "nftables 节点 sudo 模式无效"}
	}

	return &nodeSSHConfigPlan{input: repo.NftSSHConfigInput{
		Host:       host,
		Port:       port,
		Username:   username,
		AuthType:   authType,
		Password:   password,
		PrivateKey: privateKey,
		Passphrase: passphrase,
		SudoMode:   sudoMode,
	}}, nil
}

func (h *Handler) applyNodeSSHConfig(nodeID int64, plan *nodeSSHConfigPlan, now int64) error {
	if plan == nil || plan.noop {
		return nil
	}
	return h.repo.UpsertNodeSSHConfig(nodeID, plan.input, now)
}

func (h *Handler) persistNodeSSHConfig(nodeID int64, req map[string]interface{}, forwardMode string, now int64, preserveSecrets bool) error {
	plan, err := h.resolveNodeSSHConfig(nodeID, req, forwardMode, preserveSecrets)
	if err != nil {
		return err
	}
	return h.applyNodeSSHConfig(nodeID, plan, now)
}

// nodeDeletePreview 是删节点确认框的服务端预览：返回所选节点参与
// 的全部隧道（chain_tunnel 行或 forward_port 行触及的去重 tunnel_id，
// 带名称），供确认前列出将被一并删除的隧道。只读纯计算：不拿在途
// 操作锁（collectNodeDeleteGuard 式纯收集，不调 checkNodeDeleteGuards），
// 无副作用。预览与实际删除之间状态可能变，以删除时 DB 实况为准
// （与今天 brokenReferrers 的陈旧性同口径）。
func (h *Handler) nodeDeletePreview(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		response.WriteJSON(w, response.ErrDefault("请求失败"))
		return
	}
	var req map[string]interface{}
	if err := decodeJSON(r.Body, &req); err != nil {
		response.WriteJSON(w, response.ErrDefault("请求参数错误"))
		return
	}
	var ids []int64
	if raw := asAnySlice(req["ids"]); len(raw) > 0 {
		for _, x := range raw {
			if id := asInt64(x, 0); id > 0 {
				ids = append(ids, id)
			}
		}
	} else if id := asInt64(req["id"], 0); id > 0 {
		ids = append(ids, id)
	}
	if len(ids) == 0 {
		response.WriteJSON(w, response.ErrDefault("参数错误"))
		return
	}
	sort.Slice(ids, func(i, j int) bool { return ids[i] < ids[j] })
	ids = uniqueInt64s(ids)
	if !checkBatchIDsCap(w, len(ids)) {
		return
	}
	tunnels, err := h.repo.ListNodeParticipatingTunnels(ids)
	if err != nil {
		respondInternalError(w, "nodeDeletePreview", err)
		return
	}
	if tunnels == nil {
		tunnels = []repo.DeletedTunnel{}
	}
	response.WriteJSON(w, response.OK(map[string]interface{}{
		"deletedTunnels":     tunnels,
		"deletedTunnelCount": len(tunnels),
	}))
}

func (h *Handler) nodeDelete(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		response.WriteJSON(w, response.ErrDefault("请求失败"))
		return
	}
	// 请求体在此一次解码：除 id 外还要读 uninstall 标记（旧客户端不带
	// 该字段时 asBool 回落 false，行为与此前完全一致）。
	var req map[string]interface{}
	if err := decodeJSON(r.Body, &req); err != nil {
		response.WriteJSON(w, response.ErrDefault("请求参数错误"))
		return
	}
	id := asInt64(req["id"], 0)
	if id <= 0 {
		response.WriteJSON(w, response.ErrDefault("参数错误"))
		return
	}
	// 漏斗三段：守卫校验 → 连带卸载 → 级联删除。守卫 fail-closed，
	// 必须先于卸载步：卸载含不可逆的在线自卸载下发与待卸载登记，
	// 若守卫随后中止删除，会留下「记录还在、agent 已卸载」。
	guard, guardErr := h.checkNodeDeleteGuards(id)
	if guardErr != nil {
		// R2-A01：在途占用定型文案原样回（TestR9），其余守卫失败才泛化。
		respondNodeOpInFlightError(w, "nodeDelete", guardErr)
		return
	}
	// R4-F2-02：守卫已占用的在途登记在本入口兜底释放——正常路径由
	// 级联段先行释放并清标、本 defer no-op；连带卸载步 panic 时级联
	// 段从未进入，靠本 defer 在展开期释放，避免登记泄漏至进程重启。
	defer guard.releaseUpgradeOp(h, id)
	// 连带卸载必须赶在删记录之前：记录删除后 secret 与在线会话都不
	// 复存在，既下发不了命令也登记不了待卸载。C4-G2 起卸载改为
	// 两段式：本步只发起（登记＋下发），状态非空即表示卸载流程
	// 已接管该节点——节点记录保留至 agent 终局上报，删除回执如
	// 实带状态，绝不在此级联删记录（见 node_delete_uninstall.go）。
	// 唯一例外是 nodeUninstallUnsupported（旧版拒绝/离线）：卸载
	// 已终局无望，记录不保留、继续走级联删除，回执带 uninstall=
	// "unsupported" 并点名手动卸载。
	uninstallState := ""
	var uninstallWarnings []string
	uninstallRequested := asBool(req["uninstall"], false)
	if uninstallRequested {
		uninstallState, uninstallWarnings = h.prepareNodeAgentUninstall(id)
	}
	if uninstallState != "" && uninstallState != nodeUninstallUnsupported {
		keptResp := map[string]interface{}{
			"nodeDeleted": false,
			"uninstall":   uninstallState,
		}
		if len(uninstallWarnings) > 0 {
			keptResp["uninstallWarnings"] = uninstallWarnings
		}
		switch uninstallState {
		case nodeUninstallAcked:
			keptResp["message"] = "卸载命令已被节点受理，正在执行；节点记录将在 agent 上报卸载成功后自动删除"
		case nodeUninstallSucceeded:
			keptResp["message"] = "agent 已卸载，节点记录删除正在收尾"
		case nodeUninstallFailed:
			keptResp["message"] = "卸载未完成，节点记录已保留，请按提示处置后重试，或不带「同时卸载」强制删除记录"
		default: // issued
			keptResp["message"] = "已登记待卸载，节点记录保留至卸载终局确认（agent 重连时自动补发）"
		}
		response.WriteJSON(w, response.OK(keptResp))
		return
	}
	// R2X-045：删除语义不变（尽力而为，N-05），但删除打断的跨节点引用
	// 清单随响应回传，不再静默。
	brokenEntries, soleRoleWarnings, nodeOutcome, err := h.deleteNodeByIDAfterGuardsOutcome(id, guard)
	if err != nil {
		respondInternalError(w, "nodeDelete", err)
		return
	}
	// R5-B5 D14: 节点删除时释放 per-node 锁表条目，避免长期运行后 map 增长。
	//（锁已下沉到 serializedNftManager。）
	if h.nftablesManager != nil {
		h.nftablesManager.ReleaseNode(id)
	}
	// R3X-014：内部清单是 (ID, 显示串) 结构，单删响应契约仍是
	// []string 显示串，在此投影。
	brokenReferrers := make([]string, 0, len(brokenEntries))
	for _, entry := range brokenEntries {
		brokenReferrers = append(brokenReferrers, entry.Display)
	}
	if soleRoleWarnings == nil {
		soleRoleWarnings = []string{}
	}
	deleteResp := map[string]interface{}{
		"brokenReferrers":     brokenReferrers,
		"brokenReferrerCount": len(brokenReferrers),
		// L4-03：唯一入口/出口点名（新增字段，向后兼容）。
		"soleRoleWarnings": soleRoleWarnings,
	}
	// FIX-CASCADE（E1-11）：因失去最后一个入口端口而随级联整行
	// 删除的 Forward 点名（新增字段，向后兼容；无此类转发时不
	// 出现，与既有可选字段同口径）。
	if nodeOutcome != nil && len(nodeOutcome.deletedForwardIDs) > 0 {
		deleteResp["deletedForwards"] = nodeOutcome.deletedForwardIDs
		deleteResp["deletedForwardCount"] = len(nodeOutcome.deletedForwardIDs)
	}
	// 删节点连带删除的隧道点名（用户 2026-11-30 决定：本节点参与
	// 的全部隧道；无此类隧道时不出现，向后兼容）。
	if nodeOutcome != nil && len(nodeOutcome.deletedTunnels) > 0 {
		deleteResp["deletedTunnels"] = nodeOutcome.deletedTunnels
		deleteResp["deletedTunnelCount"] = len(nodeOutcome.deletedTunnels)
	}
	// 连带卸载三态回执（新增字段，仅请求带 uninstall 时出现，向后兼容）。
	if uninstallState != "" {
		deleteResp["uninstall"] = uninstallState
	}
	if len(uninstallWarnings) > 0 {
		deleteResp["uninstallWarnings"] = uninstallWarnings
	}
	// F2-21：未带 uninstall 的删除必须在回执里明示「未卸载」——
	// 后端默认不卸载只是 API 口径，前端弹窗的默认勾选是其局部
	// 状态；绕过弹窗的调用方此前收到无提示的成功回执，删后
	// agent 残留在服务器上无人知晓。
	if !uninstallRequested {
		deleteResp["uninstall"] = "not_requested"
		warning := "节点记录已删除，但本次未卸载该服务器上的 agent：agent 将残留在服务器上（其连接会被面板拒绝），请在服务器上手动卸载，或重新添加该节点后使用「同时卸载」删除"
		// T-001：级联删后白名单刷新失败时警告须点名。
		if nodeOutcome != nil && (len(nodeOutcome.refreshFailed) > 0 || len(nodeOutcome.refreshPending) > 0) {
			warning += "；" + strings.Join(whitelistRefreshNotes(nodeOutcome.refreshFailed, nodeOutcome.refreshPending), "；")
		}
		response.WriteJSON(w, response.OKWithWarning(deleteResp, warning))
		return
	}
	// 卸载不支持（旧版 agent 拒绝/节点离线）：记录已删、agent 残
	// 留，须在回执顶层明示（与 not_requested 同口径），不可只靠
	// uninstallWarnings。
	if uninstallState == nodeUninstallUnsupported {
		warning := "节点记录已删除，但该服务器上的 agent 未卸载（agent 版本过旧或节点离线，不支持自动卸载）：如服务器还在用请在服务器上手动卸载 agent"
		if nodeOutcome != nil && (len(nodeOutcome.refreshFailed) > 0 || len(nodeOutcome.refreshPending) > 0) {
			warning += "；" + strings.Join(whitelistRefreshNotes(nodeOutcome.refreshFailed, nodeOutcome.refreshPending), "；")
		}
		response.WriteJSON(w, response.OKWithWarning(deleteResp, warning))
		return
	}
	// T-001：同上（带 uninstall 的成功出口）。
	if nodeOutcome != nil && (len(nodeOutcome.refreshFailed) > 0 || len(nodeOutcome.refreshPending) > 0) {
		response.WriteJSON(w, response.OKWithWarning(deleteResp, whitelistRefreshWarning(nodeOutcome.refreshFailed, nodeOutcome.refreshPending)))
		return
	}
	response.WriteJSON(w, response.OK(deleteResp))
}

// panelRequestScheme 推断本次管理请求所见的面板实际服务方式
// （"http"/"https"）：直接对端命中本机代理链谓词（回环/私网/
// 链路本地，见下方 isTrustedProxyIP）时采信
// X-Forwarded-Proto，其次连接自身 TLS。
//
// 信任口径明示（R2-02-01）：本面与 C4-01 起的登录限流口径
// （internal/clientip：仅回环＋OVO_TRUSTED_PROXIES 显式名单）
// 不是同一口径，是刻意保留的独立面。本谓词的唯一生产消费是
// 生成节点安装命令时为裸面板地址补 ws/wss（见本文件
// normalizeNodeInstallAddr 的调用点）并据此附明文警告——消费
// 点经管理员鉴权、产物只是链接 scheme，不参与鉴权/限流/
// Cookie 属性/联邦信任等任何安全决策；且默认 Caddy→nginx
// 拓扑下后端对端即私网前端容器，若按登录口径收窄，XFP 恒不
// 被采信、HTTPS 面板的新装命令会被误补成 ws://。
// 配套：vite-frontend/nginx.conf 已改为透传上游 X-Forwarded-Proto
// （此前被覆写为 nginx 自身 $scheme，Caddy 终止 TLS 的部署里后端
// 永远只能看到 http）。
func parseIPLiteral(raw string) net.IP {
	value := strings.Trim(strings.TrimSpace(raw), "\"")
	if value == "" {
		return nil
	}

	if ip := net.ParseIP(value); ip != nil {
		return normalizeIPAddress(ip)
	}

	host, _, err := net.SplitHostPort(value)
	if err != nil {
		return nil
	}

	host = strings.Trim(strings.TrimSpace(host), "[]")
	if host == "" {
		return nil
	}
	return normalizeIPAddress(net.ParseIP(host))
}

func normalizeIPAddress(ip net.IP) net.IP {
	if ip == nil {
		return nil
	}
	if v4 := ip.To4(); v4 != nil {
		return v4
	}
	return ip.To16()
}

// isTrustedProxyIP 是「本机代理链」谓词（回环/私网/链路
// 本地），唯一生产调用点是 panelRequestScheme
// （节点安装命令的 scheme 推断；R2-02-01 已逐点定性：该消费
// 不参与任何安全决策）。它不是 C4-01 的客户端 IP 信任模型：
// 登录限流与一切 XFF 采信走 internal/clientip（仅回环＋
// OVO_TRUSTED_PROXIES 名单）。新代码不得把
// 本谓词用于鉴权、限流或信任判定。
func isTrustedProxyIP(ip net.IP) bool {
	if ip == nil {
		return false
	}
	return ip.IsLoopback() || ip.IsPrivate() || ip.IsLinkLocalUnicast()
}

func panelRequestScheme(r *http.Request) string {
	if r != nil {
		if ip := parseIPLiteral(r.RemoteAddr); ip != nil && isTrustedProxyIP(ip) {
			proto := strings.ToLower(strings.TrimSpace(strings.Split(r.Header.Get("X-Forwarded-Proto"), ",")[0]))
			if proto == "http" || proto == "https" {
				return proto
			}
		}
		if r.TLS != nil {
			return "https"
		}
	}
	return "http"
}

// normalizeNodeInstallAddr 把站点配置的面板地址归一为带显式
// scheme 的 agent 连接地址（FIX2-C #2 / V6 §4）：
//   - 地址自带 scheme：http/ws → ws://、https/wss → wss:// 显式化；
//   - 裸地址：按面板实际服务方式（panelScheme）补 ws:// 或 wss://。
//
// 此前生成命令把地址原样写入节点 config.json，而 processServerAddress
// 还会把自带 scheme 剥掉——FIX-H 禁止 agent 自动降级后，裸地址默认
// wss，无 TLS 面板的新装节点重启即离线、只能人工改 config。归一只
// 作用于新生成的安装命令，存量节点 config 不动。
func normalizeNodeInstallAddr(panelAddr, panelScheme string) string {
	raw := strings.TrimSpace(panelAddr)
	scheme := ""
	if idx := strings.Index(raw, "://"); idx > 0 {
		switch strings.ToLower(raw[:idx]) {
		case "http", "https", "ws", "wss":
			scheme = strings.ToLower(raw[:idx])
		}
	}
	host := processServerAddress(raw)
	if host == "" {
		return raw
	}
	switch scheme {
	case "https", "wss":
		return "wss://" + host
	case "http", "ws":
		return "ws://" + host
	}
	if panelScheme == "https" {
		return "wss://" + host
	}
	return "ws://" + host
}

// nodeInstallPlaintextWarning returns the explicit operator warning
// carried in the nodeInstall response envelope when the generated
// agent address is plaintext ws:// (R7-J-01, non-BC part): the node
// secret channel would run in plaintext, and a TLS-only panel (Caddy /
// nginx terminating HTTPS) can never be reached this way — the
// 2026-10-29 incident shape, which previously surfaced nowhere. The
// generated command string itself is unchanged; only the warning is
// new. wss:// (and anything else) yields no warning.
func nodeInstallPlaintextWarning(agentAddr string) string {
	if !strings.HasPrefix(agentAddr, "ws://") {
		return ""
	}
	return "警告：本次安装命令的节点连接地址为明文 " + agentAddr + "，节点密钥将经明文通道发送，且明文地址无法连接仅提供 HTTPS 的面板（如经 Caddy/nginx 反向代理终止 TLS）。如面板经 HTTPS 对外，请先在「网站配置」把面板后端地址改为 https:// 开头的地址再重新生成安装命令；确认该面板就是明文部署时可忽略本警告。"
}

// panelMirrorPrefixFromAgentAddr 从待安装节点的 agent 连接地址
// 派生面板源候选前缀（面板源分发一期③）：normalizeNodeInstallAddr
// 的逆映射——wss → https、ws → http，再拼面板 GitHub 镜像端点
// 路径（ghMirrorPath）。agent 地址恒带显式 scheme（归一化的产
// 物）；无 scheme 或派生不出时返回空串，安装命令不带面板候选、
// 与旧形态逐字一致。派生源是生成命令时已过 validatePanelInstallAddr
// 字符集校验的面板地址，与其余候选同样以引号形式进入命令。
func panelMirrorPrefixFromAgentAddr(agentAddr string) string {
	var base string
	switch {
	case strings.HasPrefix(agentAddr, "wss://"):
		base = "https://" + strings.TrimPrefix(agentAddr, "wss://")
	case strings.HasPrefix(agentAddr, "ws://"):
		base = "http://" + strings.TrimPrefix(agentAddr, "ws://")
	default:
		return ""
	}
	return base + strings.TrimSuffix(ghMirrorPath, "/")
}

// buildNodeInstallCommand 生成节点安装命令（1.7.7 KU5 重构）。
//
// 首跳（install.sh 本体的获取）不再依赖面板的 GitHub 加速配置——
// 该设置已整体移除，且命令在节点机上执行、面板无法替节点测速：
// 选路证据只能由命令在节点机本地采集（FIX-SELROUTE / R2-P2-08
// 定案——面板侧探测测的是面板的网络位置，对节点无代表性，故
// 不采用「面板探测后把路线序写死进命令」一案）。命令内置与全
// 产品统一的候选清单（githubFetchProxyCandidates + 直连，
// github_routes.go），选路与 install.sh 的 probe 选路同形：
// 先以真实小目标（install.sh.sha256，内容须为 64 位十六进制
// 哈希——真实目标判活，防代理落地页假活）并行探测全部候选并
// 记录实测延迟，判活候选按延迟升序排成尝试序，未判活候选按
// 清单原序殿后（探测只排序不删除）；随后按尝试序逐个取
// install.sh 本体（判活候选的 .sha256 已在探测期落盘、直接
// 复用），首个两件齐备的候选即停（获胜候选记入 w），再过
// F-060 的 sha256sum 比对（第一锚）与 R7-002 的跨线路复核
// （第二锚）才 chmod 执行。旧形态（R2-P2-08 前）按静态序逐个
// 全量试取：.sha256 30s + 本体 60s 的胜负面意味着约 2.4KB/s
// 即赢，面板源恒居首跳——一条重定向快、本体涓流的塌方线路可
// 独占首跳拖满 60s 才切线，静态序本身不构成选路证据。残余形
// 态如实登记：探测延迟低但本体涓流的路线仍可能赢得本体首试，
// 其代价由本体 60s 界封顶、失败即按排名续切，与全败语义不变
// （全部候选失败则整条命令失败、ok 恒为 0、test 中止，不执行
// 任何已下载内容）。
//
// 面板源一期③：候选表最前面 prepend 面板源（由 agentAddr 派生，
// 见 panelMirrorPrefixFromAgentAddr）——新节点此刻唯一已证可达
// 的目的地就是面板本身，国内机经面板拉 install.sh 不再先撞
// GitHub 直连；面板候选与其余候选受同一套双锚校验约束，镜
// 像回源失败时端点回 502、命令自动顺延下一候选，不劣化现状。
// 注：prepend 定的是候选集与探测/殿后序，R2-P2-08 后不再定胜
// 负序——面板源凭其对节点的实测低延迟通常仍在排名中居前，但
// 赢面来自实测而非静态特权。
//
// 脚本本体内的二进制下载由 install.sh 内置测速直选负责（同候选
// 清单），命令不再注入 PROXY_ENABLED / PROXY_URL；运维显式传入
// 环境变量 PROXY_URL 时脚本仍将其作手动覆盖（见 install.sh）。
//
// F-060：生成的命令此前对将以 root 执行的 install.sh 本体零校验
// （curl -L 连 HTTP 错误都会把错误页存下来执行）。当时与全仓
// fail-closed 标准对齐：同下 release 的 install.sh.sha256（流水线
// 为每个脚本资产生成，内容为纯哈希），sha256sum 比对通过才 chmod
// 执行；任一步失败整条 && 链中止。
//
// R7-002（L8-F-02 同族残留收口）：F-060 的第一锚与被校验文件同源
// 同次取得，单个作恶候选即可给出自洽的（假脚本，假 .sha256）对
// ——这正是产品其余下载面已升级掉的旧信任模型（panel_install.sh
// 的 corroborate_download_anchor、面板自升级的
// corroborateReleaseAssetChecksum、agent 侧 corroborate 均为
// 「同源第一锚＋异路第二锚」）。生成命令内同步补第二锚，与四面
// 同语义：定版后从候选表内另一候选重取 install.sh.sha256，与落
// 盘本体的实际哈希比对——异路给出不同的合法哈希即硬中止（不
// 执行、不换路重试）；异路内容非合法哈希只废该路、继续问下一
// 路；全部异路都给不出合法校验值时按获胜候选分层（FIX-R2-9，
// 与脚本侧 R2-01-01 同律）：获胜者为直连或面板源（第一方）才
// 降级单锚继续、并在命令输出中点名「跨线路锚复核已降级」；第
// 三方代理获胜则 fail-closed——点名中止、删除已下载脚本、整
// 条命令失败（单个代理自给的自洽对不构成验证）。复核整轮共用 20s 总界、逐路
// --max-time 取剩余量与 10s 的较小者（与四面总界口径一致）。
// nodeSecretCharset 是节点 secret 的生成契约字符集（randomToken
// (16) 的 32 位小写 hex）。B3-01：备份恢复等旁路曾把任意字符串
// 写进 node.secret，而安装命令构造此前把 secret 无引号插值进
// 以 root 执行的 shell 命令——含空格/引号/命令替换的存量 secret
// 一键变命令注入。生成面双堵：nodeInstall 先以本字符集校验存
// 量 secret（非法点名拒绝，见 validateNodeSecretForInstall），
// 构造器再对全部插值走 shellQuoteForInstall 安全引用（纵深：
// 即便某值绕过校验，引用形态也保证它只是一个参数）。
var nodeSecretCharset = regexp.MustCompile(`^[0-9a-f]{32}$`)

func validateNodeSecretForInstall(secret string) error {
	if !nodeSecretCharset.MatchString(secret) {
		return fmt.Errorf("节点 secret 格式异常（应为 32 位小写十六进制），拒绝生成安装命令：该值可能经备份恢复等旁路写入，请先重置节点 secret")
	}
	return nil
}

// shellQuoteForInstall 把一个值安全地包成 POSIX sh 单引号参数：
// 内嵌单引号以 POSIX 标准序列转义，值中的空格/$/反引号/分号
// 在单引号内全部惰性化。
func shellQuoteForInstall(s string) string {
	return "'" + strings.ReplaceAll(s, "'", `'\''`) + "'"
}

// buildOneClickInstallCommand 把刚签发的 secret 以环境变量形态拼
// 在安装命令之前，拼成一条可直接粘贴执行的一键命令（方案 A-(b)）：
//
//	export OVO_NODE_SECRET='<32 位 hex>'; <现有命令>; unset OVO_NODE_SECRET
//
// 只给本次刚签发了新 secret 的回执用（nodeInstall rotated==true）；
// 查看模式（rotated==false）绝不拼装。形态取舍（实测依据）：
//   - 不用 -s：install.sh 注释（A3-07）已把 -s 定为兼容回退——密钥
//     在数分钟安装期间驻留进程 argv（ps 可见）；env 只在进程环境
//     （属主与 root 可读），且 install.sh 读入后立即 unset。
//   - 不用裸前缀 `OVO_NODE_SECRET='…' <命令>`：脚本形态虽能用（首
//     词是赋值语句 ok=0），容器形态首词是 `{ …; }` 复合命令，
//     bash 报 syntax error（实测 exit 2）；export 前缀三态通用。
//   - 末尾补 `unset OVO_NODE_SECRET`：install.sh 的 unset 只在其
//     子进程内生效，粘贴的父 shell 里变量会滞留；容器形态的写配置
//     步中途已 unset 一次，末尾再 unset 一次是无害的空操作。
//     compose 形态命令以 heredoc 结束符行收尾（末尾已是换行），
//     此时 unset 另起一行、不加前导分号（行首分号是语法错误）。
//   - 含密钥的一键命令粘贴进 bash 即写入节点机 ~/.bash_history
//     （F09 当初把 secret 移出命令文本的原因）：这是方案 A 已接受
//     的取舍，UI 上须明确标注、执行后建议清理 history，泄露时立即
//     轮换止血；`command` 字段本身仍不含 secret（F09 锁定行为不变）。
func buildOneClickInstallCommand(secret, cmd string) (string, error) {
	if err := validateNodeSecretForInstall(secret); err != nil {
		return "", err
	}
	prefix := "export OVO_NODE_SECRET=" + shellQuoteForInstall(secret) + "; "
	suffix := "; unset OVO_NODE_SECRET"
	if strings.HasSuffix(cmd, "\n") {
		suffix = "unset OVO_NODE_SECRET"
	}
	return prefix + cmd + suffix, nil
}

func buildNodeInstallCommand(version, agentAddr string) string {
	const verifyStep = ` && test "$(awk '{print $1}' ./install.sh.sha256)" = "$(sha256sum ./install.sh | awk '{print $1}')"`
	routes := make([]string, 0, len(githubFetchProxyCandidates)+2)
	panelPrefix := panelMirrorPrefixFromAgentAddr(agentAddr)
	if panelPrefix != "" {
		routes = append(routes, panelPrefix)
	}
	routes = append(routes, "")
	routes = append(routes, githubFetchProxyCandidates...)
	quoted := make([]string, 0, len(routes))
	for _, prefix := range routes {
		quoted = append(quoted, `"`+prefix+`"`)
	}
	routeList := strings.Join(quoted, " ")
	base := "https://github.com/" + githubRepo + "/releases/download/" + version
	// R2-P2-08 选路段（shell 段，语义见函数头注）：probeStep 并行
	// 探测全部候选——每候选一个子壳拉真实 .sha256（--max-time 10）
	// 并以 -w 记录实测延迟，判活者把「延迟 序号」行写入临时目录
	// 的 $i.rank；ord 为尝试序：判活序号按延迟升序（sort -n），
	// 未判活序号按序号本身（即清单原序）补齐殿后。序号→前缀的
	// 映射由 fetchStep 内的 case 在生成期展开（运行时零解析）。
	// 探测全败时 ord 退化为清单原序全集，与旧形态逐个试取等价。
	indexList := make([]string, 0, len(routes))
	caseArms := make([]string, 0, len(routes))
	for i, prefix := range routes {
		indexList = append(indexList, strconv.Itoa(i+1))
		caseArms = append(caseArms, strconv.Itoa(i+1)+`) p="`+prefix+`";;`)
	}
	probeStep := `d=$(mktemp -d); i=0; for p in ` + routeList + `; do i=$((i+1)); ( u="${p:+$p/}` + base + `"; ` +
		`t=$(curl -fsSL --connect-timeout 5 --max-time 10 -w '%{time_total}' "$u/install.sh.sha256" -o "$d/$i.sha" 2>/dev/null) && grep -Eq '^[0-9a-f]{64}' "$d/$i.sha" && { [ -n "$t" ] || t=99; printf '%s %s\n' "$t" "$i" > "$d/$i.rank"; } ) & done; wait; ` +
		`ord=$(cat "$d"/*.rank 2>/dev/null | sort -n | awk '{print $2}' | tr '\n' ' '); ` +
		`for j in ` + strings.Join(indexList, " ") + `; do case " $ord " in *" $j "*) ;; *) ord="$ord$j ";; esac; done; `
	// fetchStep 按 ord 逐个取本体：判活候选复用探测期落盘的
	// .sha256（cp 成功即跳过重取），未判活候选按旧口径现取现验
	// （30s 界）；本体界仍为 60s。获胜候选记入 w 后 break。
	fetchStep := `for j in $ord; do case $j in ` + strings.Join(caseArms, " ") + ` esac; u="${p:+$p/}` + base + `"; ` +
		`if { cp "$d/$j.sha" ./install.sh.sha256 2>/dev/null || curl -fsSL --connect-timeout 5 --max-time 30 "$u/install.sh.sha256" -o ./install.sh.sha256; } && grep -Eq '^[0-9a-f]{64}' ./install.sh.sha256 && curl -fsSL --connect-timeout 5 --max-time 60 "$u/install.sh" -o ./install.sh; then ok=1; w="$p"; break; fi; done; rm -rf "$d"; test "$ok" = 1`
	// R7-002 第二锚（shell 段，语义见函数头注）：a = 落盘本体实际
	// 哈希（第一锚已证其等于获胜候选的校验值）；anchor 三态——
	// 0=尚无异路给出合法校验值、1=异路同值复核通过、2=异路异值。
	// 组末以 [ "$anchor" != 2 ] 收口：异值令整条 && 链中止。
	// FIX-R2-9：anchor 停在 0 时按获胜候选 $w 分层——$w 为空（直
	// 连）或等于 $pp（面板源，第一方）才点名降级继续；第三方代
	// 理获胜则点名中止、删已下载脚本并置 anchor=2 断链。
	corroborateStep := ` && { a=$(sha256sum ./install.sh | awk '{print $1}'); anchor=0; dl=$(( $(date +%s) + 20 )); ` +
		`for q in ` + routeList + `; do [ "$q" = "$w" ] && continue; r=$(( dl - $(date +%s) )); [ "$r" -gt 0 ] || break; m=10; [ "$r" -lt 10 ] && m=$r; ` +
		`curl -fsSL --connect-timeout 5 --max-time "$m" "${q:+$q/}` + base + `/install.sh.sha256" -o ./install.sh.sha256.alt 2>/dev/null || continue; ` +
		`g=$(awk '{print $1}' ./install.sh.sha256.alt | tr 'A-F' 'a-f'); case "$g" in ''|*[!0-9a-f]*) continue;; esac; [ "${#g}" = 64 ] || continue; ` +
		`if [ "$g" != "$a" ]; then echo "❌ 跨线路锚复核失败：install.sh 的校验值经两条不同线路获取的结果不一致，已中止安装（R7-002 第二锚）" >&2; anchor=2; else echo "✅ 跨线路锚复核通过（第二线路: ${q:-直连}）"; anchor=1; fi; break; done; ` +
		`rm -f ./install.sh.sha256.alt; if [ "$anchor" = 0 ]; then if [ -z "$w" ] || [ "$w" = "$pp" ]; then echo "⚠️ 跨线路锚复核已降级：其他线路均未给出校验值，按单锚继续（R7-002 第二锚）"; else echo "❌ 跨线路锚复核失败：获胜线路为代理（$w）且其他线路均未给出校验值，无法复核校验锚，已中止安装并删除已下载脚本（R7-002 第二锚，FIX-R2-9 分层）" >&2; rm -f ./install.sh ./install.sh.sha256; anchor=2; fi; fi; [ "$anchor" != 2 ]; }`
	// F09：secret 不许出现在生成的命令文本里——W8-R-C4ARGV 只把
	// 它从 argv 移到了 `OVO_NODE_SECRET='<secret>'` 环境变量赋
	// 值，但粘贴进 bash 的整条命令仍原样写入 ~/.bash_history，
	// 而 secret 有效期是永久（F03 之前无轮换），history 里的任
	// 何一份都长期有效。现命令里只剩 VERSION 与 -a 地址；密钥由
	// install.sh 在安装开始时经 get_config_params 交互读入
	// （read -r -s，不回显、不进 history；-a 已给则只问密钥）。
	// 自动化场景预置 OVO_NODE_SECRET 环境变量即可（install.sh
	// 读入后立即 unset，不随后续子进程扩散；-s 保留为兼容回退）。
	return `ok=0; w=""; pp="` + panelPrefix + `"; ` +
		probeStep +
		fetchStep +
		verifyStep +
		corroborateStep +
		` && chmod +x ./install.sh && VERSION=` + version + ` ./install.sh -a ` + shellQuoteForInstall(agentAddr)
}

// ---------------------------------------------------------------------
// 节点容器安装形态（Docker / Docker Compose）
//
// 与脚本形态并列的可选安装方式：agent 镜像由发版流水线随面板镜像
// 一同构建发布（ovo-agent），安装命令把与脚本形态同格式的
// config.json 写到我方自有数据目录后，以 host 网络 + NET_ADMIN
// 拉起容器。资源命名：容器 ovo-agent、数据目录 /etc/ovo_agent、
// Compose 落位 /opt/docker/ovo-agent。与脚本形态的关系分两代：
// 对其 legacy 落位（/etc/flux_agent、flux_agent 服务）零共用；其
// 现行落位自全量改名后同以 /etc/ovo_agent 为安装目录基名（服务
// 名 ovo_agent），数据目录基名与本形态重合，两形态靠容器与系统
// 服务的运行面区分（脚本形态的存量迁移与双识别口径见 install.sh）。
// 其他面板的 agent 与本面板各形态仍互不接管、互不误删。
//
// 多面板同机时再进一步：本面板的实例键（环境变量 OVO_INSTANCE，
// 由面板安装脚本写入后端运行环境）非空时，容器名、数据目录与
// Compose 落位统一加后缀 -<实例键>（见 agentContainerName 等派生
// 函数）——否则两个面板生成的命令会同名同目录，后装的覆写先装
// 的 config 并 rm 重建其容器、把节点劫持到自己名下。实例键为空
// （单面板默认）时派生结果与本节的历史字面量逐字一致。
const (
	nodeInstallModeScript        = "script"
	nodeInstallModeDocker        = "docker"
	nodeInstallModeDockerCompose = "docker-compose"

	agentImageName = "ovo-agent"
)

// 容器形态资源基名（无实例后缀的形态）；实际资源名由下方派生
// 函数按实例键拼接。
const (
	agentContainerBaseName = "ovo-agent"
	agentDataBaseDir       = "/etc/ovo_agent"
	agentComposeBaseDir    = "/opt/docker/ovo-agent"
)

// agentContainerDataDir 是数据卷在容器内的挂载点，恒为无后缀的
// 镜像锚点：Dockerfile 的 WORKDIR、entrypoint 的 cd 目标与 ENV
// OVO_KERNEL_DIR 三处都钉在 /etc/ovo_agent，agent 的全部状态
// 根（config.json、gost.json、seq/spool、内核根、调优根、自卸载
// 锚）都由容器内工作目录与该 ENV 派生。实例后缀只落在宿主机一
// 侧：生成命令把宿主机数据目录（可带后缀）挂到这个固定锚点，
// 而不是同路径挂载——同路径挂载在后缀形态下会把卷挂到无人查看
// 的目录，agent 在镜像层的空目录里读不到 config.json 而崩溃循
// 环、状态根全落卷外（C-F2-01）。默认实例下宿主机目录与锚点
// 同值，生成命令与历史逐字一致。
const agentContainerDataDir = agentDataBaseDir

// panelInstanceEnv 是面板实例键的环境变量名：同机多面板部署时，
// 安装脚本为每个面板实例写不同的值进各自后端的运行环境。
const panelInstanceEnv = "OVO_INSTANCE"

// panelInstallIDEnv 是面板每安装唯一身份的环境变量名：安装脚本
// 在新装时生成一个 UUID 写进部署 .env（R18-C3-02），与实例键一
// 起派生 nft 表名；两套默认实例面板跨机共管同一节点时不再共用
// ovo_e3b0c442。
const panelInstallIDEnv = "OVO_INSTALL_ID"

// panelInstallID 返回本面板的每安装唯一身份。口径：首字符字母
// 数字、其后可含字母/数字/连字符/下划线、全长 ≤64（UUID 通过）。
// 未设置或不合规一律按无身份（空）处理，走实例键旧口径派生表
// 名——已部署安装平滑迁移、不丢规则；新装由安装脚本生成合法值。
func panelInstallID() string {
	id := strings.TrimSpace(envcompat.Getenv(panelInstallIDEnv))
	if !validInstallID(id) {
		return ""
	}
	return id
}

// validInstallID 是安装身份的白名单校验（与 nftables 包内同名
// 校验同口径：首字符字母数字、其后字母/数字/-/_、全长 ≤64）。
func validInstallID(id string) bool {
	if id == "" || len(id) > 64 {
		return false
	}
	for i := 0; i < len(id); i++ {
		c := id[i]
		switch {
		case c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' || c >= '0' && c <= '9':
		case (c == '-' || c == '_') && i > 0:
		default:
			return false
		}
	}
	return true
}

// panelInstanceID 返回本面板的实例键。口径：小写字母/数字开头，
// 其后可含小写字母、数字、连字符与下划线，全长 ≤32——该值将拼进
// 容器名与宿主机路径，必须先过白名单校验，杜绝路径穿越与命令
// 注入。未设置或不合规一律按默认实例（空）处理。
func panelInstanceID() string {
	id := strings.TrimSpace(envcompat.Getenv(panelInstanceEnv))
	if !validPanelInstanceID(id) {
		return ""
	}
	return id
}

// panelInstanceInvalid 返回 OVO_INSTANCE 的原始值与「已设置但
// 不合规」标记（F2-22）：panelInstanceID 本身保持纯函数口径
// （非法即默认），告警由生成面在回执里点名，不让非法值静默
// 按默认实例落进容器名/路径。
func panelInstanceInvalid() (string, bool) {
	raw := strings.TrimSpace(envcompat.Getenv(panelInstanceEnv))
	return raw, raw != "" && !validPanelInstanceID(raw)
}

func validPanelInstanceID(id string) bool {
	if id == "" || len(id) > 32 {
		return false
	}
	for i := 0; i < len(id); i++ {
		c := id[i]
		switch {
		case c >= 'a' && c <= 'z' || c >= '0' && c <= '9':
		case (c == '-' || c == '_') && i > 0:
		default:
			return false
		}
	}
	return true
}

// agentInstanceSuffix 是容器形态资源的实例后缀：默认实例为空串
// （资源名与历史逐字一致），多面板实例为 "-<实例键>"。
func agentInstanceSuffix() string {
	if id := panelInstanceID(); id != "" {
		return "-" + id
	}
	return ""
}

func agentContainerName() string { return agentContainerBaseName + agentInstanceSuffix() }
func agentDataDir() string       { return agentDataBaseDir + agentInstanceSuffix() }
func agentComposeDir() string    { return agentComposeBaseDir + agentInstanceSuffix() }

// normalizeNodeInstallMode 归一安装方式；空值按脚本形态（与历史
// 请求完全一致）。未知值返回 ok=false，handler 拒绝生成命令。
func normalizeNodeInstallMode(mode string) (string, bool) {
	switch strings.TrimSpace(mode) {
	case "", nodeInstallModeScript:
		return nodeInstallModeScript, true
	case nodeInstallModeDocker:
		return nodeInstallModeDocker, true
	case nodeInstallModeDockerCompose:
		return nodeInstallModeDockerCompose, true
	}
	return "", false
}

// agentImageRef 是容器形态使用的 agent 镜像引用：与面板镜像同仓
// （ghcr.io/<owner>/ovo-agent:<version>），owner 取自 githubRepo。
func agentImageRef(version string) string {
	return "ghcr.io/" + agentImageOwner() + "/" + agentImageName + ":" + version
}

// dockerPreflightStep 是容器形态命令首部的 docker 在位预检（F11）：
// 节点机没装 docker / 没装 compose 插件时，命令失败在 `docker:
// command not found` / 插件缺失，面板无感知。预检失败即点名退出，
// 且在写 config.json 之前——失败不留带 secret 的残留配置。
func dockerPreflightStep(compose bool) string {
	step := `{ command -v docker >/dev/null 2>&1 || { echo '❌ 本机未安装 Docker，请先安装 Docker 后再执行安装命令' >&2; exit 1; }; }`
	if compose {
		step += ` && { docker compose version >/dev/null 2>&1 || { echo '❌ Docker Compose 插件未安装（docker compose version 失败），请先安装 Docker Compose 插件后再执行安装命令' >&2; exit 1; }; }`
	}
	return step
}

// dockerLoginPullStep checks the local image before pulling the public image.
func dockerLoginPullStep(imageRef string) string {
	return `{ docker image inspect ` + imageRef + ` >/dev/null 2>&1 || docker pull ` + imageRef + ` || exit 1; }`
}

// agentConfigWriteStep 生成把 config.json 写入宿主机数据目录的命令
// 段：格式与 install.sh write_ovo_agent_config 的默认形态一致
// （addr/secret 两字段），umask 077 + chmod 600 保证 secret 不经
// 宽松权限落盘。addr 在 handler 侧已过格式校验、secret 为库内
// 取值，与脚本形态同一插值口径。
//
// F09：容器形态的密钥交互读入步。secret 不许出现在粘贴的命令
// 文本里（否则进 shell history）；写 config.json 之前先从
// /dev/tty 读入——粘贴命令块时 stdin 是粘贴流，只有 /dev/tty 才
// 指向终端。read -r -s 不回显、不进 history。已预置
// OVO_NODE_SECRET 环境变量时跳过提示、直接用环境值（自动化路
// 径）；无 TTY 又未预置时读入失败即点名中止，命令在写配置之前
// 断开，不留带空 secret 的残留配置。
//
// A-2（b）：读入后立即按 validateNodeSecretForInstall 同口径校验
// （32 位小写 hex）——无论交互手输还是预置环境值都过这一关。
// 手输含引号/反斜杠的值此前直通写配置步，会把 config.json 写成
// 非法 JSON；现在不合规即点名中止，不写配置、不删容器。
func nodeSecretReadStep() string {
	return `{ if [ -z "${OVO_NODE_SECRET:-}" ]; then printf 'OVO 节点密钥: ' >&2; read -r -s OVO_NODE_SECRET < /dev/tty || { echo '❌ 无法从终端读取节点密钥（无 TTY 时请预置 OVO_NODE_SECRET 环境变量后重新执行）' >&2; exit 1; }; echo >&2; fi; case "$OVO_NODE_SECRET" in ` + strings.Repeat("[0-9a-f]", 32) + `) ;; *) echo '❌ 节点密钥格式异常（应为 32 位小写十六进制），请重新执行并输入正确的密钥' >&2; exit 1;; esac; }`
}

// agentConfigWriteStep 生成把 config.json 写入宿主机数据目录的命令
// 步。W8-R-C4ARGV：旧形态把 addr/secret 作 printf 的 argv 参数，
// 密钥在命令执行期间驻留进程 argv（ps 可见）；现改走环境变量，
// 内层 printf 从环境取值，secret 不再出现于任何 argv 位置。
// F09：secret 连环境变量赋值的字面值都不再出现在命令文本里——
// OVO_AGENT_SECRET 只取 nodeSecretReadStep 读入的
// $OVO_NODE_SECRET（或预置的环境值），写完立即 unset，不在
// shell 里滞留。addr 赋值本身仍经 shellQuoteForInstall 转义。
//
// 同一步播种 gost.json（与 install.sh 的初始 {} 对齐）：agent 的
// 配置加载要求 gost.json 存在，缺失即 Fatal 退出——脚本形态靠
// install.sh 播种，容器形态若无人播种则新节点容器无限重启、永
// 不上线。已存在则绝不覆盖：gost.json 承载节点运行状态，而重跑
// 本命令正是升级/重装路径。镜像 entrypoint 另有缺失播种兜底，
// 两面同口径。
func agentConfigWriteStep(agentAddr string) string {
	dataDir := agentDataDir()
	addrJSON, _ := json.Marshal(agentAddr)
	addrLiteral := shellQuoteForInstall(agentAddr)
	addrFormat := `\"%s\"`
	addrArg := `\"$OVO_AGENT_ADDR\"`
	addrEnv := "OVO_AGENT_ADDR="
	if string(addrJSON) != `"`+agentAddr+`"` {
		addrLiteral = shellQuoteForInstall(string(addrJSON))
		addrFormat = `%s`
		addrArg = "$OVO_AGENT_ADDR_JSON"
		addrEnv = "OVO_AGENT_ADDR_JSON="
	}
	if addrEnv == "OVO_AGENT_ADDR=" {
		return `mkdir -p ` + dataDir +
			` && (umask 077; OVO_AGENT_ADDR=` + addrLiteral + ` OVO_AGENT_SECRET="$OVO_NODE_SECRET" sh -c 'printf "{\n  \"addr\": \"%s\",\n  \"secret\": \"%s\"\n}\n" "$OVO_AGENT_ADDR" "$OVO_AGENT_SECRET"' > ` + dataDir + `/config.json)` +
			` && chmod 600 ` + dataDir + `/config.json` +
			` && { [ -f ` + dataDir + `/gost.json ] || (umask 077; printf '{}\n' > ` + dataDir + `/gost.json); }` +
			` && unset OVO_NODE_SECRET`
	}
	return `mkdir -p ` + dataDir +
		` && (umask 077; ` + addrEnv + addrLiteral + ` OVO_AGENT_SECRET="$OVO_NODE_SECRET" sh -c 'printf "{\n  \"addr\": ` + addrFormat + `,\n  \"secret\": \"%s\"\n}\n" ` + addrArg + ` "$OVO_AGENT_SECRET"' > ` + dataDir + `/config.json)` +
		` && chmod 600 ` + dataDir + `/config.json` +
		` && { [ -f ` + dataDir + `/gost.json ] || (umask 077; printf '{}\n' > ` + dataDir + `/gost.json); }` +
		` && unset OVO_NODE_SECRET`
}

// agentConfigJSONCheckStep 生成写配置后的 JSON 可解析校验步
// （A-2（c））：config.json 落盘后、删旧容器前，先以 jq（优先）
// 或 python3 真解析一次——任一解析失败即整条 && 链中止，旧容
// 器与旧配置原样保留。两者都没有时 fail-closed：点名缺失并中
// 止，绝不在未校验配置的情况下删旧容器（装 jq 后重新执行即可）。
func agentConfigJSONCheckStep() string {
	dataDir := agentDataDir()
	return `{ if command -v jq >/dev/null 2>&1; then jq -e . ` + dataDir + `/config.json >/dev/null 2>&1 || { echo '❌ config.json 写入后校验失败（JSON 解析错误），已中止，未删除旧容器' >&2; exit 1; }; elif command -v python3 >/dev/null 2>&1; then python3 -c 'import json,sys; json.load(open(sys.argv[1]))' ` + dataDir + `/config.json || { echo '❌ config.json 写入后校验失败（JSON 解析错误），已中止，未删除旧容器' >&2; exit 1; }; else echo '❌ 未找到 jq 或 python3，无法校验 config.json，请安装 jq 后重新执行（旧容器未动）' >&2; exit 1; fi; }`
}

// buildNodeDockerInstallCommand 生成 Docker 形态安装命令：docker 预检
// → GHCR 鉴权拉取 → 交互读密钥（F09，/dev/tty，预置环境变量时
// 跳过；A-2（b）读后按 32 位小写 hex 校验）→ 写配置 → JSON 可解析
// 校验（A-2（c），失败即中止、旧容器不动）→ 移除同名旧容器（仅我方容器名，重跑即重建，
// 兼作升级/重装路径）→ docker run。privileged 时附加
// --privileged（服务器调优需要：sysctl 写入与 modprobe 在非特权容器
// 内不可用）。imageRef 由调用方传入（tag 或 pin digest 形态，见
// agentImageRef / agentImageRefWithDigest）。
func buildNodeDockerInstallCommand(imageRef, agentAddr string, privileged bool) string {
	priv := ""
	if privileged {
		priv = " --privileged"
	}
	containerName := agentContainerName()
	dataDir := agentDataDir()
	return dockerPreflightStep(false) +
		` && ` + dockerLoginPullStep(imageRef) +
		` && ` + nodeSecretReadStep() +
		` && ` + agentConfigWriteStep(agentAddr) +
		` && ` + agentConfigJSONCheckStep() +
		` && { docker rm -f ` + containerName + ` >/dev/null 2>&1 || true; }` +
		` && docker run -d --name ` + containerName +
		` --network host --cap-add NET_ADMIN` + priv +
		` --restart unless-stopped` +
		` -v ` + dataDir + `:` + agentContainerDataDir +
		` ` + imageRef
}

// buildNodeDockerComposeInstallCommand 生成 Compose 形态安装命令：
// docker 预检（含 compose 插件）→ GHCR 鉴权拉取 → 交互读密钥
// （F09，/dev/tty，预置环境变量时跳过；A-2（b）读后按 32 位小写
// hex 校验）→ 写配置 → JSON 可解析校验（A-2（c），失败即中止、
// 不写 compose 文件、不 up 容器）→ 把 compose 文件写到固定落位
// （文件内无 secret，secret 只在数据目录的
// config.json 中）→ docker compose up -d。改调优开关时重新获取
// 命令重跑即可，只重写这一个 compose 文件。imageRef 由调用方传入
// （tag 或 pin digest 形态）。
func buildNodeDockerComposeInstallCommand(imageRef, agentAddr string, privileged bool) string {
	priv := ""
	if privileged {
		priv = "\n    privileged: true"
	}
	containerName := agentContainerName()
	dataDir := agentDataDir()
	composeDir := agentComposeDir()
	compose := `services:
  ` + containerName + `:
    image: ` + imageRef + `
    container_name: ` + containerName + `
    network_mode: host
    cap_add:
      - NET_ADMIN` + priv + `
    restart: unless-stopped
    volumes:
      - ` + dataDir + `:` + agentContainerDataDir + `
`
	return dockerPreflightStep(true) +
		` && ` + dockerLoginPullStep(imageRef) +
		` && ` + nodeSecretReadStep() +
		` && ` + agentConfigWriteStep(agentAddr) +
		` && ` + agentConfigJSONCheckStep() +
		` && mkdir -p ` + composeDir +
		` && cat > ` + composeDir + `/docker-compose.yaml <<'OVO_AGENT_COMPOSE_EOF' && docker compose -f ` + composeDir + `/docker-compose.yaml up -d
` + compose + `OVO_AGENT_COMPOSE_EOF
`
}

func (h *Handler) nodeInstall(w http.ResponseWriter, r *http.Request) {
	// C059：版本发现两段链（API 60s + 重定向兜底 60s）后端界 120s，
	// 此前独缺 extendWriteDeadline 而与全局 WriteTimeout 120s 恰等，
	// 且被登记表误分类为 DB/local（class）+ discovery-prelude-legacy
	// 命名例外逃过三层对账——与 C080（/system/version）同型，现按
	// 同法收口：武装放宽、改登 strict、摘除例外。
	extendWriteDeadline(w, nodeInstallWriteDeadline)
	if r.Method != http.MethodPost {
		response.WriteJSON(w, response.ErrDefault("请求失败"))
		return
	}

	var req struct {
		ID      int64  `json:"id"`
		Channel string `json:"channel"`
		// Mode 选择安装形态：空/script 为脚本形态（历史行为不变），
		// docker / docker-compose 为容器形态；Privileged 仅容器形态
		// 消费（服务器调优需要特权容器）。
		Mode       string `json:"mode"`
		Privileged bool   `json:"privileged"`
		// Reissue 是显式重新签发（D-01）：仅 reissue=true 时轮换
		// secret 并随回执一次性返回新 secret；不带 reissue 时为
		// 查看模式——只返回安装命令、不轮换、不带 secret，正在
		// 跑的 agent 不受影响。
		Reissue bool `json:"reissue"`
	}
	if err := decodeJSON(r.Body, &req); err != nil {
		response.WriteJSON(w, response.ErrDefault("请求参数错误"))
		return
	}
	if req.ID <= 0 {
		response.WriteJSON(w, response.ErrDefault("参数错误"))
		return
	}
	mode, modeOK := normalizeNodeInstallMode(req.Mode)
	if !modeOK {
		response.WriteJSON(w, response.ErrDefault("安装方式无效"))
		return
	}
	// D-01：查看模式不轮换——未带 reissue 时只返回安装命令、不
	// 碰 secret，正在跑的 agent 不受影响；只有显式 reissue 才
	// 轮换（见下方轮换步）。旧的在线守卫（查看即拒）已随查看
	// 模式退役：查看本身无害，不应被拒；轮换的显式性由 reissue
	// 字段本身保证。

	channel := normalizeReleaseChannel(req.Channel)
	version, err := resolveLatestReleaseByChannel(channel)
	if err != nil {
		response.WriteJSON(w, response.Err(-2, fmt.Sprintf("获取最新%s失败: %v", releaseChannelLabel(channel), err)))
		return
	}

	// C-01（纵深第二道）：version 随后无引号拼入以 root 执行的安装
	// 命令（VERSION=%s），与 nodeUpgrade/nodeBatchUpgrade 同口径
	// 严格校验；第一道在 fetchLatestTagByRedirect。
	if !isValidAgentVersion(version) {
		response.WriteJSON(w, response.ErrDefault("版本号格式无效"))
		return
	}

	// F02（P1）：安装路径复用面板–agent 版本顺序门（R18-R2-D1-02，
	// 与 nodeUpgrade/nodeBatchUpgrade 同口径）：目标版本高于面板
	// 版本即拒绝生成安装命令——否则新节点装上新 agent 后 WS 在
	// 线、指标新鲜，但每条管理命令都被回 MissingInnerTimestamp，
	// 装完即不可管。门在预热/生成命令之前。
	if err := checkAgentUpgradePanelCompatibility(version); err != nil {
		response.WriteJSON(w, response.ErrDefault(err.Error()))
		return
	}

	// 面板源二期：异步预热本版本安装资产到镜像缓存（纯后台、零
	// 等待，不改变本 handler 的时间界，登记表 C059 注已登记）；
	// 命令生成与节点机执行之间隔着人工粘贴执行的时间差，预热
	// 届时已落地。失败只记日志，命令的候选回退不依赖它。
	preheatInstallReleaseAssets(version)

	// F03：节点存在性先查（轮换是破坏性操作，面板地址等前置校验
	// 失败时不得先烧掉旧 secret）；DB 故障与“不存在”分流回执，
	// 不再把 DB 故障说成节点不存在（F10 同型口径）。
	if node, err := h.repo.GetNodeByID(req.ID); err != nil {
		respondInternalError(w, "nodeInstall", err)
		return
	} else if node == nil {
		response.WriteJSON(w, response.ErrDefault("节点不存在"))
		return
	}
	panelAddr, err := h.repo.GetViteConfigValue("ip")
	if err != nil {
		if err == sql.ErrNoRows {
			response.WriteJSON(w, response.ErrDefault("请先前往网站配置中设置ip"))
			return
		}
		respondInternalError(w, "nodeInstall", err)
		return
	}
	// PORT-CLOSURE O-C-01（顺手收口）：面板地址在生成安装命令前须
	// 过格式校验——双端口值产出畸形 WS 地址、安装 loud 失败；此处
	// 直接拒绝并指向网站配置（单 host:port 为正常面板地址，放行）。
	if err := validatePanelInstallAddr(panelAddr); err != nil {
		response.WriteJSON(w, response.ErrDefault("网站配置中的面板地址格式无效："+err.Error()+"，请前往网站配置检查"))
		return
	}
	// FIX2-C #2：节点 addr 归一为显式 scheme（见 normalizeNodeInstallAddr）。
	agentAddr := normalizeNodeInstallAddr(panelAddr, panelRequestScheme(r))
	// A-(a)：脚本形态在轮换 secret 前自检 mirror 健康——轮换是
	// 破坏性操作（旧 secret 立即失效），mirror 不健康时安装命令
	// 执行即失败，须在生成前点名，而不是烧掉旧 secret 后才让运
	// 维在节点机上发现。探针失败只警告不拒绝：mirror 可能在命
	// 令执行前恢复，且运维可在节点机预置 local credential file 走 API
	// 腿兜底；容器形态不下载 install.sh，不在此列。
	mirrorWarning := ""
	if mode == nodeInstallModeScript {
		if err := mirrorInstallAssetProbe(version); err != nil {
			log.Printf("nodeInstall: mirror 健康自检失败 version=%s err=%v", version, err)
			mirrorWarning = fmt.Sprintf("面板镜像健康自检失败（%v），安装命令执行时下载可能失败，请稍后重试", err)
		}
	}
	// D-01：只有显式 reissue 才轮换 secret——生成一枚新 secret、
	// 只存哈希、随回执一次性返回（库内无明文可再取，“只显示一
	// 次”）；旧 secret 自此失效。查看模式（未带 reissue）不碰
	// secret、不返回 secret，正在跑的 agent 不受影响。轮换失败
	// 即 fail-closed，不生成命令。secret 值永不记日志。
	secret := ""
	rotated := false
	if req.Reissue {
		var err error
		secret, err = h.repo.RotateNodeSecret(req.ID)
		if err != nil {
			respondInternalError(w, "nodeInstall", err)
			return
		}
		rotated = true
		log.Printf("nodeInstall: node secret rotated node_id=%d (old secret invalidated)", req.ID)
	}
	// B3-01：新 secret 先过字符集门再进命令构造（纵深：随机源
	// 形态异常时点名拒绝，不让非法值抵达 root shell）。查看模式
	// 未签发新 secret，无值可验，跳过本门。
	if rotated {
		if err := validateNodeSecretForInstall(secret); err != nil {
			response.WriteJSON(w, response.ErrDefault(err.Error()))
			return
		}
	}
	// F11：容器形态在生成命令前锁定镜像 digest——取到即 pin
	// `image@digest`，取不到回退 tag 并在回执 warning 里点名（不阻
	// 塞生成命令）；脚本形态走 release 资产双锚 sha256，不在此列。
	imageRef := agentImageRef(version)
	digestWarning := ""
	if mode != nodeInstallModeScript {
		if digest, err := resolveAgentImageDigest(version); err == nil && digest != "" {
			imageRef = agentImageRefWithDigest(version, digest)
		} else {
			log.Printf("nodeInstall: agent image digest lookup failed version=%s err=%v (falling back to tag ref)", version, err)
			digestWarning = "未能锁定 agent 镜像 digest，已按 tag 生成安装命令：同一 tag 两次安装可能拿到不同镜像，请留意版本一致性"
		}
	}
	// F09：安装命令文本里不再带 secret——secret 只随回执一次性
	// 返回（F03），节点机上执行时再交互读入（脚本形态 install.sh
	// 提示输入；容器形态命令内 /dev/tty 读入）。方案 A-(b) 的例外
	// 只在回执的 oneClickCommand 字段里（rotated==true 时才有，
	// 见下方回执组装），command 字段本身在任何模式下都不含 secret。
	var cmd string
	switch mode {
	case nodeInstallModeDocker:
		cmd = buildNodeDockerInstallCommand(imageRef, agentAddr, req.Privileged)
	case nodeInstallModeDockerCompose:
		cmd = buildNodeDockerComposeInstallCommand(imageRef, agentAddr, req.Privileged)
	default:
		cmd = buildNodeInstallCommand(version, agentAddr)
	}
	// F2-22：容器形态生成面点名非法实例键——OVO_INSTANCE 已设
	// 置但不合规时，panelInstanceID 按默认实例处理，容器名与数
	// 据目录不带后缀；同机多面板场景下这会与默认实例撞名，必
	// 须在回执里告警而不是静默生成（脚本形态不消费实例后缀，
	// 不在此告警面内）。与下方明文警告合并为同一 warning 字段。
	warnings := nodeInstallWarnings(mode, agentAddr)
	if mirrorWarning != "" {
		warnings = append(warnings, mirrorWarning)
	}
	if digestWarning != "" {
		warnings = append(warnings, digestWarning)
	}
	// D-01：回执 data 是 command + secret + rotated——secret 仅在
	// 显式 reissue 轮换时随回执一次性返回，前端在“仅显示一次”的
	// 密钥框里展示；查看模式 secret 为空、rotated 为 false。旧版
	// 前端按字符串取 data 会取不到命令，随面板前后端同版发布（不
	// 做跨版兼容）。
	// 方案 A-(b)：oneClickCommand 仅 rotated==true 时填充——刚签
	// 发的 secret 以 OVO_NODE_SECRET 环境变量前缀拼进现有命令
	// （见 buildOneClickInstallCommand）；查看模式该字段为空
	// （omitempty，查看回执与改前同形），command 本身仍不含 secret。
	resp := nodeInstallResponse{Command: cmd, Secret: secret, Rotated: rotated}
	if rotated {
		oneClick, err := buildOneClickInstallCommand(secret, cmd)
		if err != nil {
			response.WriteJSON(w, response.ErrDefault(err.Error()))
			return
		}
		resp.OneClickCommand = oneClick
	}
	if len(warnings) > 0 {
		response.WriteJSON(w, response.OKWithWarning(resp, strings.Join(warnings, "；")))
		return
	}
	response.WriteJSON(w, response.OK(resp))
}

// nodeInstallResponse 是 /api/v1/node/install 的回执 data（D-01）：
// Command 为安装命令，Secret 为本次轮换的新 secret（仅显示一次，
// 随回执一次性返回；库内无明文，关闭弹窗后无法再取——须显式重新
// 签发才轮换）；查看模式（未带 reissue）时 Secret 为空、Rotated
// 为 false。Rotated 仅显式 reissue 时为 true。
// OneClickCommand（方案 A-(b)）是含密钥的一键命令，仅 Rotated 为
// true 时填充；查看模式为空，Command 本身在任何模式下都不含 secret。
type nodeInstallResponse struct {
	Command         string `json:"command"`
	Secret          string `json:"secret"`
	Rotated         bool   `json:"rotated"`
	OneClickCommand string `json:"oneClickCommand,omitempty"`
}

// D-01：旧的在线轮换守卫（nodeInstallRotationAllowed /
// nodeOnlineForInstall）已随查看模式退役——查看本身不轮换，轮换
// 只发生在显式 reissue 时（reissue 字段本身就是显式确认），守卫
// 再无可拦截的情形；误删轮换的防护改由“查看不轮换”这一结构保证。

// nodeInstallWarnings assembles the install-command warnings (F2-22):
// an invalid OVO_INSTANCE key (container modes only — the script
// form does not consume the instance suffix) plus the plaintext
// ws:// address warning (R7-J-01). Pure, so the merge is
// unit-testable; the HTTP end-to-end leg needs live GitHub version
// discovery and is covered by a true-machine grid instead.
func nodeInstallWarnings(mode, agentAddr string) []string {
	var warnings []string
	if mode != nodeInstallModeScript {
		if raw, invalid := panelInstanceInvalid(); invalid {
			warnings = append(warnings, fmt.Sprintf("面板实例键 OVO_INSTANCE=%q 不合规（须以小写字母/数字开头，可含连字符与下划线，全长 ≤32），已按默认实例生成命令：容器名与数据目录不带实例后缀，同机多面板部署会与默认实例撞名；请修正后端环境变量后重新生成命令", raw))
		}
	}
	// R7-J-01 (non-BC part): a plaintext ws:// result must not leave
	// silently — carry the explicit warning in the envelope. The
	// command string above is generated exactly as before.
	if warning := nodeInstallPlaintextWarning(agentAddr); warning != "" {
		warnings = append(warnings, warning)
	}
	return warnings
}

// nodeInstallMirrorProbeTimeout 是安装命令生成前 mirror 健康
// 自检的单次上限（var 以便测试收缩）；handler 写截止
// nodeInstallWriteDeadline（180s）内。
var nodeInstallMirrorProbeTimeout = 15 * time.Second

// mirrorInstallAssetProbe 同步自检本版本安装资产的 mirror 健康：
// install.sh 本体与其 .sha256 各 warm 一次（缓存命中即过，未
// 命中回源抓取）。任一失败返回首个错误——mirror 不健康时节点
// 机上的安装命令将逐条腿 下载失败，须在回
// 执警告里点名，而不是让运维粘贴执行后才发现。等待以
// nodeInstallMirrorProbeTimeout 为界，超时返回超时错；在途的
// warm 仍在后台继续（调用方不因此阻塞）。
func mirrorInstallAssetProbe(version string) error {
	type probeResult struct{ err error }
	ch := make(chan probeResult, 2)
	for _, file := range []string{"install.sh", "install.sh.sha256"} {
		go func(file string) {
			ch <- probeResult{ghMirrorWarmReleaseAsset(version, file)}
		}(file)
	}
	deadline := time.After(nodeInstallMirrorProbeTimeout)
	var firstErr error
	for i := 0; i < 2; i++ {
		select {
		case r := <-ch:
			if r.err != nil && firstErr == nil {
				firstErr = r.err
			}
		case <-deadline:
			return fmt.Errorf("mirror 健康自检超时（%s 内 install.sh 未就绪）", nodeInstallMirrorProbeTimeout)
		}
	}
	return firstErr
}

func (h *Handler) nodeUpdateOrder(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		response.WriteJSON(w, response.ErrDefault("请求失败"))
		return
	}
	var req struct {
		Nodes []struct {
			ID  int64 `json:"id"`
			Inx int   `json:"inx"`
		} `json:"nodes"`
	}
	if err := decodeJSON(r.Body, &req); err != nil {
		response.WriteJSON(w, response.ErrDefault("请求参数错误"))
		return
	}
	// C1-04：逐条 UPDATE＋逐条回执的批量面，条目数同口径计数帽
	// （见 maxBatchIDs；本面不去重，按提交条数计）。
	if !checkBatchIDsCap(w, len(req.Nodes)) {
		return
	}
	// B04-002（handler 半）：逐条聚合回执，与 nodeBatchDelete /
	// tunnelUpdateOrder 同口径。repo 的 UpdateNodeOrder 已改返回
	// (RowsAffected, error)（C04 立契约），此处消费之：0 行=节点不
	// 存在、err=写库失败，均计 failures 并带 id+原因；部分失败不再
	// 报全量成功。此前 handler 丢弃返回值恒 OKEmpty，前端只能按提交
	// 数虚报成功、排错位刷新后才暴露。
	success := 0
	fail := 0
	failures := make([]batchFailureDetail, 0)
	now := time.Now().UnixMilli()
	for _, n := range req.Nodes {
		rows, err := h.repo.UpdateNodeOrder(n.ID, n.Inx, now)
		if err != nil {
			fail++
			// F1-B1-NEW-01：仓储写失败不得把 err 原文拼进批量 Reason
			// （UpdateNodeOrder 返回未标记的 gorm 原错，须先以
			// markRepoError 标明来源，appendBatchFailure 内置的
			// batchFailureErr 才泛化为通用文案；详情记服务端日志）。
			failures = appendBatchFailure(failures, n.ID, "", batchFailureErr(markRepoError(err)))
			continue
		}
		if rows == 0 {
			fail++
			failures = appendBatchFailureReason(failures, n.ID, "", "节点不存在")
			continue
		}
		success++
	}
	response.WriteJSON(w, response.OK(batchOperationResult{SuccessCount: success, FailCount: fail, Failures: failures}))
}

func (h *Handler) nodeDismissExpiryReminder(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		response.WriteJSON(w, response.ErrDefault("请求失败"))
		return
	}
	var req struct {
		ID int64 `json:"id"`
	}
	if err := decodeJSON(r.Body, &req); err != nil {
		response.WriteJSON(w, response.ErrDefault("请求参数错误"))
		return
	}
	if req.ID <= 0 {
		response.WriteJSON(w, response.ErrDefault("节点ID不能为空"))
		return
	}
	if err := h.repo.UpdateNodeExpiryReminderDismissed(req.ID, 1); err != nil {
		// R2-C04：行不存在时 repo 回哨兵 ErrNodeNotFound（「节点不存在」），原样回执；其余仓储错才泛化。
		if errors.Is(err, repo.ErrNodeNotFound) {
			response.WriteJSON(w, response.ErrDefault("节点不存在"))
			return
		}
		respondInternalError(w, "nodeDismissExpiryReminder", err)
		return
	}
	response.WriteJSON(w, response.OKEmpty())
}

func (h *Handler) nodeBatchDelete(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		response.WriteJSON(w, response.ErrDefault("请求失败"))
		return
	}
	// 请求体在此一次解码（与 idsFromBody 同口径：ids 为空报错、过滤
	// <=0、升序），另读 uninstall 标记供连带卸载步使用。
	var batchReq map[string]interface{}
	if err := decodeJSON(r.Body, &batchReq); err != nil {
		response.WriteJSON(w, response.ErrDefault("请求参数错误"))
		return
	}
	rawIDs := asAnySlice(batchReq["ids"])
	if len(rawIDs) == 0 {
		response.WriteJSON(w, response.ErrDefault("ids不能为空"))
		return
	}
	ids := make([]int64, 0, len(rawIDs))
	for _, x := range rawIDs {
		if id := asInt64(x, 0); id > 0 {
			ids = append(ids, id)
		}
	}
	sort.Slice(ids, func(i, j int) bool { return ids[i] < ids[j] })
	// R2-040（B-node-05）：去重——同一 ID 第二次迭代时节点已删，
	// 会被记成「节点不存在」假失败，与同批成功计数自相矛盾。
	ids = uniqueInt64s(ids)
	// R10-08：本面自有解析不走 idsFromBody，去重后同口径计数帽
	// （见 maxBatchIDs）。
	if !checkBatchIDsCap(w, len(ids)) {
		return
	}
	uninstall := asBool(batchReq["uninstall"], false)
	// A2-05（=A9-04 后端半）：逐条收集成败并以 batchOperationResult
	// 回执（与 forward/tunnel/inbound 批量接口同口径）。旧实现吞掉全部
	// 错误恒 OKEmpty，前端只能按选中数虚报全成功、失败节点刷新后
	// 「复活」。响应体新增字段，向后兼容。
	success := 0
	fail := 0
	failures := make([]batchFailureDetail, 0)
	// R2X-045：批量入口与单删共用 deleteNodeByID funnel，跨节点引用
	// 清单汇总回传（同一引用方跨多个被删节点只报一次）。
	// R3X-014：合并以引用方入站 ID 为键——旧实现以显示串为键，同名
	// 同节点的两个不同引用方显示串相同会被吞掉一条。
	var brokenReferrers []string
	seenReferrer := make(map[int64]struct{})
	// T-001：各节点级联删后白名单刷新失败的入站 ID（去重后汇总
	// 进下方 batchWarnings）。
	var batchRefreshFailed, batchRefreshPending []int64
	seenRefreshFailed := make(map[int64]struct{})
	seenRefreshPending := make(map[int64]struct{})
	// L4-03：唯一入口/出口点名同 funnel 汇总（同文案只报一次）。
	var soleRoleWarnings []string
	seenSoleRole := make(map[string]struct{})
	// 连带卸载聚合（仅请求带 uninstall 时填充）。C4-G2 状态机
	// 后按登记状态分列计数，记录保留至终局的节点进 pending 明细；
	// nodeUninstallUnsupported（旧版拒绝/离线）不保留记录、继续
	// 级联删除并单列计数。
	uninstallAckedCount, uninstallIssuedCount, uninstallFailedCount, uninstallUnsupportedCount := 0, 0, 0, 0
	var uninstallWarnings []string
	var uninstallPendings []batchFailureDetail
	// FIX-CASCADE（E1-11）：零端口 Forward 整行删除聚合计数。
	deletedForwardTotal := 0
	// 删节点连带删除的隧道聚合（所选节点参与隧道的并集，按 tunnel
	// id 去重；逐节点漏斗内已按 id 升序，聚合后仍升序）。
	var deletedTunnels []repo.DeletedTunnel
	seenDeletedTunnel := make(map[int64]struct{})
	for _, id := range ids {
		nodeName := ""
		if n, nErr := h.getNodeRecord(id); nErr == nil && n != nil {
			nodeName = n.Name
		} else {
			// 节点不存在：DeleteNodeCascade 删 0 行不报错，必须在这一层
			// 如实记失败，否则回执仍会把未删项报成功。
			fail++
			failures = appendBatchFailureReason(failures, id, nodeName, "节点不存在")
			continue
		}
		// 守卫校验先行（与单删同一三段口径）：守卫失败即记失败并
		// 跳过该节点——不得先执行连带卸载、再发现删不掉。
		guard, guardErr := h.checkNodeDeleteGuards(id)
		if guardErr != nil {
			fail++
			// F2-X-NEW-01：守卫仓储错已在 collectNodeDeleteGuard 源头
			// 标记，本处只套 batchFailureErr 泛化已标记错；在途占用
			// 业务错（nodeOpInFlightError）须原样透传（与单删
			// respondNodeOpInFlightError 同口径），故不在此 markRepoError。
			failures = appendBatchFailure(failures, id, nodeName, batchFailureErr(guardErr))
			continue
		}
		// R4-F2-02：同单删入口的兜底释放（循环内 defer 安全：正常
		// 路径级联段已释放并清标、defer 恒 no-op；仅连带步 panic
		// 展开时对未清标的本节点生效）。
		defer guard.releaseUpgradeOp(h, id)
		// 连带卸载步（同单删：赶在删记录前登记/下发）。C4-G2 起
		// 状态非空即卸载流程接管该节点：记录保留至 agent 终局，
		// 本轮不级联删除——issued/acked/succeeded 计入 pending
		// 明细（非删除成功），failed 计失败并点名。唯一例外是
		// nodeUninstallUnsupported（旧版拒绝/离线）：卸载已终局
		// 无望，本轮继续级联删除并计入 UninstallUnsupportedCount。
		var uninstallState string
		if uninstall {
			state, warns := h.prepareNodeAgentUninstall(id)
			uninstallState = state
			uninstallWarnings = append(uninstallWarnings, warns...)
		}
		if uninstallState != "" && uninstallState != nodeUninstallUnsupported {
			switch uninstallState {
			case nodeUninstallFailed:
				uninstallFailedCount++
				fail++
				failures = appendBatchFailureReason(failures, id, nodeName, "远程卸载失败，节点记录已保留（详情见卸载告警）")
			case nodeUninstallAcked:
				uninstallAckedCount++
				uninstallPendings = append(uninstallPendings, batchFailureDetail{ID: id, Name: nodeName, Reason: "远程卸载已被节点受理，待 agent 上报终局后自动删除记录"})
			case nodeUninstallSucceeded:
				uninstallPendings = append(uninstallPendings, batchFailureDetail{ID: id, Name: nodeName, Reason: "agent 已卸载，节点记录删除收尾中"})
			default: // issued
				uninstallIssuedCount++
				uninstallPendings = append(uninstallPendings, batchFailureDetail{ID: id, Name: nodeName, Reason: "已登记待卸载，agent 重新连接时自动补发"})
			}
			continue
		}
		nodeReferrers, nodeSoleWarnings, nodeOutcome, delErr := h.deleteNodeByIDAfterGuardsOutcome(id, guard)
		// B4/F-056（X1-203 变体）: 批量删除此前连单删有的
		// nftablesManager.ReleaseNode 都不调，manager map 条目泄漏。
		if h.nftablesManager != nil {
			h.nftablesManager.ReleaseNode(id)
		}
		if delErr != nil {
			fail++
			// F2-X-NEW-01：DeleteNodeCascadeWithOutcome 返回未标记的 gorm
			// 原错，先 markRepoError 再进批量 Reason（与 :5553 同款）。
			failures = appendBatchFailure(failures, id, nodeName, batchFailureErr(markRepoError(delErr)))
			continue
		}
		// 卸载不支持（旧版拒绝/离线）：记录已删，计入不支持聚合
		// （前端据此点名手动卸载），不进 pending。
		if uninstallState == nodeUninstallUnsupported {
			uninstallUnsupportedCount++
		}
		for _, referrer := range nodeReferrers {
			if _, dup := seenReferrer[referrer.ID]; dup {
				continue
			}
			seenReferrer[referrer.ID] = struct{}{}
			brokenReferrers = append(brokenReferrers, referrer.Display)
		}
		for _, warning := range nodeSoleWarnings {
			if _, dup := seenSoleRole[warning]; dup {
				continue
			}
			seenSoleRole[warning] = struct{}{}
			soleRoleWarnings = append(soleRoleWarnings, warning)
		}
		// FIX-CASCADE（E1-11）：零端口整行删除的 Forward 计数在
		// 删除成功后累加（与卸载计数同口径，失败节点不计）。
		if nodeOutcome != nil {
			deletedForwardTotal += len(nodeOutcome.deletedForwardIDs)
			for _, t := range nodeOutcome.deletedTunnels {
				if _, dup := seenDeletedTunnel[t.ID]; dup {
					continue
				}
				seenDeletedTunnel[t.ID] = struct{}{}
				deletedTunnels = append(deletedTunnels, t)
			}
			// T-001：本节点级联删后白名单刷新失败的入站去重汇总。
			for _, inboundID := range nodeOutcome.refreshFailed {
				if _, dup := seenRefreshFailed[inboundID]; dup {
					continue
				}
				seenRefreshFailed[inboundID] = struct{}{}
				batchRefreshFailed = append(batchRefreshFailed, inboundID)
			}
			for _, inboundID := range nodeOutcome.refreshPending {
				if _, dup := seenRefreshPending[inboundID]; dup {
					continue
				}
				seenRefreshPending[inboundID] = struct{}{}
				batchRefreshPending = append(batchRefreshPending, inboundID)
			}
		}
		success++
	}
	// F2-21：批量同口径——未带 uninstall 时在 warnings 里明示未
	// 卸载（仅有成功删除时才有意义），不让批量调用方以为 agent
	// 已随记录一并清除。
	var batchWarnings []string
	if !uninstall && success > 0 {
		batchWarnings = append(batchWarnings, "本次批量删除未卸载节点 agent：agent 将残留在对应服务器上，请手动卸载或重新添加节点后使用「同时卸载」删除")
	}
	// T-001：级联删后白名单刷新失败进批量回执 warnings。
	batchWarnings = append(batchWarnings, whitelistRefreshNotes(batchRefreshFailed, batchRefreshPending)...)
	sort.Slice(deletedTunnels, func(i, j int) bool { return deletedTunnels[i].ID < deletedTunnels[j].ID })
	response.WriteJSON(w, response.OK(batchOperationResult{SuccessCount: success, FailCount: fail, Failures: failures, Warnings: batchWarnings, PendingCount: len(uninstallPendings), Pending: uninstallPendings, BrokenReferrers: brokenReferrers, SoleRoleWarnings: soleRoleWarnings, UninstallAckedCount: uninstallAckedCount, UninstallIssuedCount: uninstallIssuedCount, UninstallFailedCount: uninstallFailedCount, UninstallUnsupportedCount: uninstallUnsupportedCount, UninstallWarnings: uninstallWarnings, DeletedForwardCount: deletedForwardTotal, DeletedTunnels: deletedTunnels, DeletedTunnelCount: len(deletedTunnels)}))
}

func (h *Handler) nodeCheckStatus(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		response.WriteJSON(w, response.ErrDefault("请求失败"))
		return
	}
	items, err := h.repo.ListNodes()
	if err != nil {
		respondInternalError(w, "nodeCheckStatus", err)
		return
	}
	response.WriteJSON(w, response.OK(items))
}

func (h *Handler) tunnelCreate(w http.ResponseWriter, r *http.Request) {
	// R8-T-07 (T-GATE completion): same composite legs as tunnel
	// update; without relief the global 120s write cap would exactly
	// equal the frontend budget raised by batch T2.
	extendWriteDeadline(w, tunnelCreateWriteDeadline)
	if r.Method != http.MethodPost {
		response.WriteJSON(w, response.ErrDefault("请求失败"))
		return
	}
	var req map[string]interface{}
	if err := decodeJSON(r.Body, &req); err != nil {
		response.WriteJSON(w, response.ErrDefault("请求参数错误"))
		return
	}
	// R2X-004：创建面接入 Idempotency-Key（机制见 idempotency.go）。
	{
		var finish func()
		var replayed bool
		w, finish, replayed = h.idemBegin(w, r, idemUserID(r), "tunnel:create")
		defer finish()
		if replayed {
			return
		}
	}
	if err := validateTunnelConnectIPConstraints(req); err != nil {
		response.WriteJSON(w, response.ErrDefault(err.Error()))
		return
	}
	name := asString(req["name"])
	if name == "" {
		response.WriteJSON(w, response.ErrDefault("隧道名称不能为空"))
		return
	}
	// R2 K1 枚举复扫（B03-001 同族）：名称按列宽 varchar(100) 校验，
	// 与分组/限速规则同口径——此前无门，PG 吐原始错误、SQLite 静默存入。
	if len([]rune(name)) > 100 {
		response.WriteJSON(w, response.ErrDefault("隧道名称长度不能超过100个字符"))
		return
	}
	nameDup, err := h.repo.TunnelNameExists(name)
	if err != nil {
		respondInternalError(w, "tunnelCreate", err)
		return
	}
	if nameDup {
		response.WriteJSON(w, response.ErrDefault("隧道名称重复"))
		return
	}

	// FIX2-A（V2-07，与 tunnelUpdate 同形）：在场但不可解析的数值字段
	// fail-closed，不落库；须在 asInt64/asFloat 默认化之前校验，否则
	// 坏输入静默套硬默认、校验恒过（R12X-003 create 侧缺口）。
	// R13X-002：键表由 flow/trafficRatio 补齐为与 tunnelUpdate 同形的
	// 四键（type/flow/status + trafficRatio）；status 的数值域外
	// 枚举门（L4 O-3）不在本断言内，此处只拦不可解析输入。
	for _, key := range []string{"type", "flow", "status"} {
		if presentNumericFieldInvalid(req, key) {
			response.WriteJSON(w, response.ErrDefault(fmt.Sprintf("%s 参数无效", key)))
			return
		}
	}
	if presentFloatFieldInvalid(req, "trafficRatio") {
		response.WriteJSON(w, response.ErrDefault("trafficRatio 参数无效"))
		return
	}
	typeVal := asInt(req["type"], 1)
	// C-01（流量审计）：新建隧道计费缺省为双向（2）。旧缺省 1
	// 只计上传，下载全不扣配额（实测 1.49GB 下载仅涨 2697B），
	// 配额是总量上限，缺省必须按总量计；单向仍可显式选 1。
	flow := asInt64(req["flow"], 2)
	status := asInt(req["status"], 1)
	trafficRatio := asFloat(req["trafficRatio"], 1.0)
	// R11X-008/009：写入面补校验——TrafficRatio ∈ [0,100]、Flow ∈
	// {1,2}，域外值点名拒绝，不落库（合法值落库逐字不变）。
	if err := validateTunnelTrafficRatio(trafficRatio); err != nil {
		response.WriteJSON(w, response.ErrDefault(err.Error()))
		return
	}
	if err := validateTunnelFlow(flow); err != nil {
		response.WriteJSON(w, response.ErrDefault(err.Error()))
		return
	}
	// B06-001（Round 2 K9）：Type ∈ {1,2}、Status ∈ {0,1} 同口径立门
	// （此前两字段无合法集校验、域外值原样落库回吐）。
	if err := validateTunnelType(typeVal); err != nil {
		response.WriteJSON(w, response.ErrDefault(err.Error()))
		return
	}
	if err := validateTunnelStatus(status); err != nil {
		response.WriteJSON(w, response.ErrDefault(err.Error()))
		return
	}
	// R31-L1-E01：显式 inIp 与系统派生值同口径——按 , 分项复用
	// stripShareHostPort 剥离 :port 后落库（整串 strip 对含逗号串
	// 无效）。空值仍走下方 buildTunnelInIP 派生；存量不改写。
	// PORT-CLOSURE F-07 扩展：显式 inIp 须过逐项格式校验，双端口
	// 即拒（此前单次剥离对双端口为 no-op，原值落库后消费侧畸形，
	// 与 PC-04/PC-05 同机制）；单端口剥离口径不变。
	inIP, err := stripAndValidateNodeAddressList(asString(req["inIp"]))
	if err != nil {
		response.WriteJSON(w, response.ErrDefault("隧道入口 IP 格式无效："+err.Error()))
		return
	}
	ipPreference := asString(req["ipPreference"])
	probeTarget, probeTargetConfigured, err := parseTunnelProbeTargetFromRequest(req)
	if err != nil {
		response.WriteJSON(w, response.ErrDefault(err.Error()))
		return
	}
	probeTargetHost := ""
	probeTargetPort := 0
	if probeTargetConfigured {
		probeTargetHost = probeTarget.Host
		probeTargetPort = probeTarget.Port
	}
	engine, err := normalizeTunnelEngine(asString(req["engine"]))
	if err != nil {
		response.WriteJSON(w, response.ErrDefault(err.Error()))
		return
	}
	now := time.Now().UnixMilli()
	inx := h.repo.NextIndex("tunnel")

	// B4/F-012: 创建流程重排。此前整个创建共用一把「仅含出口
	// 节点的端口锁 + 一个长事务——SQLite 单连接下慢响应让全站 DB
	// 排队，且入口/链式节点根本不在锁内，违背 port_alloc_lock「锁内
	// 禁止网络调用」的自述约束。现在：1) 验证段（无锁、throwaway
	// 事务 prepare+校验后回滚）；2) 间隙（无锁无事务：SSH 能力校验
	// ＋ live 探针，其中自动段口探活命中即换口重挑）；3) 提交段（锁
	// 覆盖入/出/链全部节点，复用验证段定型的端口、事务内只做 DB 复
	// 检后建隧道+链路，提交即释锁）；
	// 4) applyTunnelRuntime 在锁外下发运行时。
	validationTx := h.repo.BeginTx()
	if validationTx.Error != nil {
		respondInternalError(w, "tunnelCreate", validationTx.Error)
		return
	}
	runtimeState, err := h.prepareTunnelCreateState(validationTx, req, typeVal, 0)
	if err != nil {
		validationTx.Rollback()
		// BOXFIX：prepare 错误走定型分流——tunnelValidationError
		// 原文回、其余泛化。此前直走 respondInternalError 全量泛
		// 化，F-015 合同三格的定型文案被吞（该覆盖此前被合同包
		// 构建失败掩盖，W2 §2.7 曾以「无测试覆盖」误记此面）。
		respondTunnelPrepareError(w, "tunnelCreate", err)
		return
	}
	runtimeState.IPPreference = ipPreference
	if strings.TrimSpace(inIP) == "" {
		inIP = buildTunnelInIP(runtimeState.InNodes, runtimeState.Nodes, ipPreference)
	}
	entryNodeIDs := make([]int64, 0, len(runtimeState.InNodes))
	for _, inNode := range runtimeState.InNodes {
		if inNode.NodeID > 0 {
			entryNodeIDs = append(entryNodeIDs, inNode.NodeID)
		}
	}
	// A3-01：验证段内只收集 nftables 入口的 SSH 配置快照（纯 DB），
	// SSH 能力校验（网络调用）在验证事务回滚后、提交段持锁前执行，
	// 与下方联邦 HTTP 的出锁口径一致。
	nftPairs, err := h.collectNftablesSSHConfigsTx(validationTx, entryNodeIDs)
	if err != nil {
		validationTx.Rollback()
		// R3-GEN-03：定型校验（nftables 节点缺少 SSH 配置、
		// sshConfigFromModel 校验）已在 helper 源头定型为
		// nftSSHConfigError，本点以 msg 字段原样回；仓储错已在
		// helper 内标记、先经守卫泛化；未定型残余 fail-closed 泛
		// 化。此前无守卫直泛化、同 helper 口径不一致。
		if respondInternalIfRepoError(w, "tunnelCreate: collectNftablesSSHConfigsTx failed", err) {
			return
		}
		var nce *nftSSHConfigError
		if errors.As(err, &nce) {
			response.WriteJSON(w, response.ErrDefault(nce.msg))
			return
		}
		respondInternalError(w, "tunnelCreate: collectNftablesSSHConfigsTx failed", err)
		return
	}
	// C-1：含 nft 入口的隧道必须 Type 1 单入口——与 tunnelUpdate
	// 同款校验，共用 repo.ValidateNftTunnelEntryGate（hasNftEntry
	// 即 nftPairs 非空）。持久化之前拒绝，混合态隧道不得落库。
	if err := repo.ValidateNftTunnelEntryGate(typeVal, entryNodeIDs, len(nftPairs) > 0); err != nil {
		validationTx.Rollback()
		response.WriteJSON(w, response.ErrDefault(err.Error()))
		return
	}
	if engine == tunnelEngineRealm {
		if err := h.validateRealmTunnelTx(validationTx, typeVal, entryNodeIDs); err != nil {
			validationTx.Rollback()
			// R3-GEN-03：同上——realm 三定型（仅支持端口转发隧道／
			// 节点不存在／nftables 不能用 realm）已在 helper 源头定
			// 型为 realmTunnelValidationError，本点以 msg 字段原样
			// 回；仓储错守卫泛化（与 tunnelUpdate 闭包分发器口径一
			// 致）；未定型残余 fail-closed 泛化。
			if respondInternalIfRepoError(w, "tunnelCreate: validateRealmTunnelTx failed", err) {
				return
			}
			var rve *realmTunnelValidationError
			if errors.As(err, &rve) {
				response.WriteJSON(w, response.ErrDefault(rve.msg))
				return
			}
			respondInternalError(w, "tunnelCreate: validateRealmTunnelTx failed", err)
			return
		}
	}
	if err := validateTunnelRuntimeBeforeApply(runtimeState); err != nil {
		validationTx.Rollback()
		response.WriteJSON(w, response.ErrDefault(err.Error()))
		return
	}

	validationTx.Rollback()

	// A3-01：SSH 能力校验在此执行（无事务、无端口锁）。提交段内只
	// 保留 validateNftablesTunnelStateTx 的 DB 侧复检（模式与配置
	// 存在性），不再重复网络校验。
	if err := h.testNftablesNodeCapabilities(nftPairs); err != nil {
		response.WriteJSON(w, response.ErrDefault(err.Error()))
		return
	}

	// F2-PORT-01 P0-2：自动段口活探针＋换口重试（创建）。验证段定型
	// 的自动段口即提交段的最终端口（提交段不再重定型，与更新面同
	// 口径），故间隙探的值到提交时仍有效；命中 live 监听时换口重挑
	// （上限 5 次），探针失败 fail-open（回落 DB，不拒单）。显式口
	// 仍由下方探针一次拦截、命中即拒。
	if err := h.probeTunnelAutoSegmentPortsLive(runtimeState, req); err != nil {
		// R3-GEN-03 同形：仓储错先守卫泛化（含选口耗尽等已标记
		// 错，与 prepare 内选口失败口径一致）；定型碰撞文案
		// （探针命中耗尽）原文回。
		if respondInternalIfRepoError(w, "tunnelCreate: probe auto segment ports failed", err) {
			return
		}
		var ve *tunnelValidationError
		if errors.As(err, &ve) {
			response.WriteJSON(w, response.ErrDefault(ve.msg))
			return
		}
		respondInternalError(w, "tunnelCreate: probe auto segment ports failed", err)
		return
	}

	// F2-PORT-01：live 探针在无锁间隙跑（验证事务已回滚、提交段未
	// 持锁）。只探显式端口（自动段口已由上方循环探过）；创建无自身
	// 可排除。探针失败 fail-open。
	if msg := h.checkLivePortsOccupied(tunnelLivePortTargetsFromRequest(req, entryNodeIDs, nil)); msg != "" {
		response.WriteJSON(w, response.ErrDefault(msg))
		return
	}

	// 提交段：复用验证段定型的 runtimeState（F2-PORT-01 P0-2，与更新面
	// 同口径：验证段定型即最终端口，提交段不再重定型——间隙 live 探针
	// 探的正是这批口，重定型会让探针值失效）。锁外窗口的并发占用由
	// 下方锁内 DB 复检（recheckTunnelCreatePortsTx：段口占用＋入口
	// inPort 三检）拦截，与更新面 finalPortNodes 复检同形；其余定型
	// 校验（策略/协议/显式口范围与占用）是 req 与验证段 DB 态的纯函
	// 数，两段结果一致，不重复跑。
	releasePortLocks := acquireSortedPortLocks(tunnelRequestNodeIDs(req))
	tx := h.repo.BeginTx()
	if tx.Error != nil {
		releasePortLocks()
		respondInternalError(w, "tunnelCreate", tx.Error)
		return
	}
	if err := h.recheckTunnelCreatePortsTx(tx, runtimeState, req); err != nil {
		tx.Rollback()
		releasePortLocks()
		// BOXFIX：同验证段口径（见上）——prepare 错误走定型分流。
		respondTunnelPrepareError(w, "tunnelCreate", err)
		return
	}
	// C-C2-01：提交段复检 IX 标记（事务内现读，堵验证段之后标
	// 记被翻开的窗口；验证段已按快照拦过一道）。
	if err := h.validateIXTunnelProtocolsTx(tx, runtimeState); err != nil {
		tx.Rollback()
		releasePortLocks()
		if respondInternalIfRepoError(w, "tunnelCreate: validate IX protocols failed", err) {
			return
		}
		response.WriteJSON(w, response.ErrDefault(err.Error()))
		return
	}
	runtimeState.IPPreference = ipPreference
	if strings.TrimSpace(inIP) == "" {
		inIP = buildTunnelInIP(runtimeState.InNodes, runtimeState.Nodes, ipPreference)
	}
	entryNodeIDs = entryNodeIDs[:0]
	for _, inNode := range runtimeState.InNodes {
		if inNode.NodeID > 0 {
			entryNodeIDs = append(entryNodeIDs, inNode.NodeID)
		}
	}
	if err := h.validateNftablesTunnelStateTx(tx, entryNodeIDs); err != nil {
		tx.Rollback()
		releasePortLocks()
		// R2-F4-01：DB 侧复检的仓储错已标记，先守卫泛化；定型
		// 业务错（缺少 SSH 配置）保留原文案。
		if respondInternalIfRepoError(w, "tunnelCreate: validateNftablesTunnelStateTx failed", err) {
			return
		}
		response.WriteJSON(w, response.ErrDefault(err.Error()))
		return
	}
	if engine == tunnelEngineRealm {
		if err := h.validateRealmTunnelTx(tx, typeVal, entryNodeIDs); err != nil {
			tx.Rollback()
			releasePortLocks()
			// R3-GEN-03：与验证段同点同口径（源头定型＋msg 字段
			// 回、守卫泛化、残余 fail-closed）。
			if respondInternalIfRepoError(w, "tunnelCreate: validateRealmTunnelTx failed", err) {
				return
			}
			var rve *realmTunnelValidationError
			if errors.As(err, &rve) {
				response.WriteJSON(w, response.ErrDefault(rve.msg))
				return
			}
			respondInternalError(w, "tunnelCreate: validateRealmTunnelTx failed", err)
			return
		}
	}
	if err := validateTunnelRuntimeBeforeApply(runtimeState); err != nil {
		tx.Rollback()
		releasePortLocks()
		response.WriteJSON(w, response.ErrDefault(err.Error()))
		return
	}

	var tunnelInIP sql.NullString
	if trimmed := strings.TrimSpace(inIP); trimmed != "" {
		tunnelInIP = sql.NullString{String: trimmed, Valid: true}
	}
	tunnelProtocol := "tls"
	if len(runtimeState.InNodes) > 0 && strings.TrimSpace(runtimeState.InNodes[0].Protocol) != "" {
		tunnelProtocol = strings.TrimSpace(runtimeState.InNodes[0].Protocol)
	}
	tunnel := model.Tunnel{
		Name:            name,
		TrafficRatio:    trafficRatio,
		Type:            typeVal,
		Protocol:        tunnelProtocol,
		Flow:            flow,
		CreatedTime:     now,
		UpdatedTime:     now,
		Status:          status,
		InIP:            tunnelInIP,
		Inx:             inx,
		IPPreference:    ipPreference,
		ProbeTargetHost: probeTargetHost,
		ProbeTargetPort: probeTargetPort,
		Engine:          engine,
	}
	// R2X-049：提交段落库走 InsertTunnelTx——事务内复检同名后才建行
	// （锁外预检与此处之间隔着联邦 HTTP，并发同名曾可双建）。
	if err := h.repo.InsertTunnelTx(tx, &tunnel); err != nil {
		tx.Rollback()
		releasePortLocks()
		if errors.Is(err, repo.ErrTunnelNameDuplicate) {
			response.WriteJSON(w, response.ErrDefault("隧道名称重复"))
			return
		}
		respondInternalError(w, "tunnelCreate", err)
		return
	}
	tunnelID := tunnel.ID
	runtimeState.TunnelID = tunnelID
	applyTunnelPortsToRequest(req, runtimeState)
	if err := h.replaceTunnelChainsTx(tx, tunnelID, req); err != nil {
		tx.Rollback()
		releasePortLocks()
		respondInternalError(w, "tunnelCreate", err)
		return
	}
	if err := tx.Commit().Error; err != nil {
		tx.Rollback()
		releasePortLocks()
		respondInternalError(w, "tunnelCreate", err)
		return
	}
	releasePortLocks()

	if typeVal == 2 {
		createdChains, createdServices, applyErr := h.applyTunnelRuntime(runtimeState)
		if applyErr != nil {
			if cleanupErr := h.rollbackTunnelRuntime(createdChains, createdServices, tunnelID, tunnelProtocol); cleanupErr != nil {
				applyErr = fmt.Errorf("%w；%v", applyErr, cleanupErr)
			}
			_ = h.deleteTunnelByID(tunnelID)
			if respondInternalIfRepoError(w, "tunnelCreate: apply runtime", applyErr) {
				return
			}
			response.WriteJSON(w, response.ErrDefault(applyErr.Error()))
			return
		}
		// R18-B4-01：apply 内被跳过的节点（离线/超时）不在
		// applyErr 里——隧道已落库成功，但这些节点缺整条链/服务。
		// 跳过须进回执警告并排期重试，不得裸成功。
		// R18-R2-F1-03：同口径——未完成证书下发的节点所涉 TLS 段
		// 以未验证方式建成，也须进回执警告，不得静默。
		warnings := h.handleTunnelRuntimeSkipped(runtimeState)
		warnings = append(warnings, h.tunnelTLSLegacyWarnings(runtimeState)...)
		if len(warnings) > 0 {
			response.WriteJSON(w, response.OKWithWarning(nil, strings.Join(warnings, "；")))
			return
		}
	}
	response.WriteJSON(w, response.OKEmpty())
}

func (h *Handler) cleanupTunnelRuntime(tunnelID int64) error {
	tunnel, err := h.getTunnelRecord(tunnelID)
	if err != nil {
		log.Printf("cleanup tunnel runtime lookup failed tunnel_id=%d: %v", tunnelID, err)
		return errors.New("读取隧道运行时失败")
	}
	if tunnel.Type != 2 {
		return nil
	}
	chainRows, err := h.listChainNodesForTunnel(tunnelID)
	if err != nil {
		log.Printf("cleanup tunnel chain lookup failed tunnel_id=%d: %v", tunnelID, err)
		return errors.New("读取隧道链节点失败")
	}

	chainName := fmt.Sprintf("chains_%d", tunnelID)
	serviceNames := tunnelRuntimeServiceNames(tunnelID)

	var failures []error
	for _, row := range chainRows {
		if row.ChainType == 1 {
			if _, err := h.sendNodeCommand(row.NodeID, "DeleteChains", map[string]interface{}{"chain": chainName}, false, true); err != nil {
				failures = append(failures, fmt.Errorf("节点 %d DeleteChains 失败: %w", row.NodeID, err))
			}
		} else if row.ChainType == 2 {
			// D-NEW-07 companion：先删服务、再删 chain，与
			// rollbackTunnelRuntime 同口径。agent 侧 deleteChain
			// 有服务引用时拒绝删除，顺序反了会在节点上留孤儿 chain。
			if _, err := h.sendNodeCommand(row.NodeID, "DeleteService", map[string]interface{}{"services": serviceNames}, false, true); err != nil {
				failures = append(failures, fmt.Errorf("节点 %d DeleteService 失败: %w", row.NodeID, err))
			}
			if _, err := h.sendNodeCommand(row.NodeID, "DeleteChains", map[string]interface{}{"chain": chainName}, false, true); err != nil {
				failures = append(failures, fmt.Errorf("节点 %d DeleteChains 失败: %w", row.NodeID, err))
			}
		} else if row.ChainType == 3 {
			if _, err := h.sendNodeCommand(row.NodeID, "DeleteService", map[string]interface{}{"services": serviceNames}, false, true); err != nil {
				failures = append(failures, fmt.Errorf("节点 %d DeleteService 失败: %w", row.NodeID, err))
			}
		}
	}
	return errors.Join(failures...)
}

func tunnelRuntimeServiceNames(tunnelID int64) []string {
	return []string{
		fmt.Sprintf("tunnel_%d", tunnelID),
		fmt.Sprintf("%d_tls", tunnelID),
		fmt.Sprintf("%d_kcp", tunnelID),
		fmt.Sprintf("%d_wss", tunnelID),
		fmt.Sprintf("%d_mtls", tunnelID),
		fmt.Sprintf("%d_mwss", tunnelID),
		fmt.Sprintf("%d_tcp", tunnelID),
		fmt.Sprintf("%d_mtcp", tunnelID),
	}
}

func tunnelRuntimeNeedsChain(row chainNodeRecord) bool {
	return row.ChainType == 1 || row.ChainType == 2
}

func tunnelRuntimeNeedsService(row chainNodeRecord) bool {
	return row.ChainType == 2 || row.ChainType == 3
}

func removedTunnelRuntimeNodeIDs(oldRows, newRows []chainNodeRecord, needsRuntime func(chainNodeRecord) bool) []int64 {
	if len(oldRows) == 0 || needsRuntime == nil {
		return nil
	}
	newRuntimeNodes := make(map[int64]struct{}, len(newRows))
	for _, row := range newRows {
		if row.NodeID <= 0 || !needsRuntime(row) {
			continue
		}
		newRuntimeNodes[row.NodeID] = struct{}{}
	}
	seen := make(map[int64]struct{}, len(oldRows))
	removed := make([]int64, 0)
	for _, row := range oldRows {
		if row.NodeID <= 0 || !needsRuntime(row) {
			continue
		}
		if _, ok := seen[row.NodeID]; ok {
			continue
		}
		seen[row.NodeID] = struct{}{}
		if _, stillNeeded := newRuntimeNodes[row.NodeID]; stillNeeded {
			continue
		}
		removed = append(removed, row.NodeID)
	}
	return removed
}

func (h *Handler) cleanupObsoleteTunnelRuntime(tunnelID int64, oldRows, newRows []chainNodeRecord) {
	if h == nil || tunnelID <= 0 || len(oldRows) == 0 {
		return
	}
	chainName := fmt.Sprintf("chains_%d", tunnelID)
	// D-NEW-07 companion：先循环删全部服务、再循环删全部 chain，与
	// rollbackTunnelRuntime 同口径。agent 侧 deleteChain 有服务引用
	// 时拒绝删除，顺序反了会在节点上留孤儿 chain。
	serviceNames := tunnelRuntimeServiceNames(tunnelID)
	for _, nodeID := range removedTunnelRuntimeNodeIDs(oldRows, newRows, tunnelRuntimeNeedsService) {
		if _, err := h.sendNodeCommand(nodeID, "DeleteService", map[string]interface{}{"services": serviceNames}, false, true); err != nil {
			log.Printf("cleanupObsoleteTunnelRuntime: delete orphaned services failed node_id=%d tunnel_id=%d services=%v err=%v", nodeID, tunnelID, serviceNames, err)
		}
	}
	for _, nodeID := range removedTunnelRuntimeNodeIDs(oldRows, newRows, tunnelRuntimeNeedsChain) {
		// W8-R-F203：删除失败不再静默丢弃——点名进日志（节点/
		// 隧道/链名），否则失势链残留无从发现、无从重对账。
		if _, err := h.sendNodeCommand(nodeID, "DeleteChains", map[string]interface{}{"chain": chainName}, false, true); err != nil {
			log.Printf("cleanupObsoleteTunnelRuntime: delete orphaned chain failed node_id=%d tunnel_id=%d chain=%s err=%v", nodeID, tunnelID, chainName, err)
		}
	}
}

func (h *Handler) tunnelGet(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		response.WriteJSON(w, response.ErrDefault("请求失败"))
		return
	}
	id := idFromBody(r, w)
	if id <= 0 {
		return
	}
	items, err := h.repo.ListTunnels()
	if err != nil {
		respondInternalError(w, "tunnelGet", err)
		return
	}
	h.attachBestExitStates(items)
	for _, it := range items {
		if asInt64(it["id"], 0) == id {
			response.WriteJSON(w, response.OK(it))
			return
		}
	}
	response.WriteJSON(w, response.ErrDefault("隧道不存在"))
}

// acquireSortedPortLocks takes the per-node port-allocation locks for
// the given node IDs in ascending order (deadlock-free) and returns the
// release function. B4/F-014.
func acquireSortedPortLocks(nodeIDs []int64) func() {
	ids := uniqueInt64s(nodeIDs)
	sort.Slice(ids, func(i, j int) bool { return ids[i] < ids[j] })
	locks := make([]*sync.Mutex, 0, len(ids))
	for _, id := range ids {
		if id > 0 {
			locks = append(locks, repo.AcquirePortAllocLock(id))
		}
	}
	return func() {
		for i := len(locks) - 1; i >= 0; i-- {
			repo.ReleasePortAllocLock(locks[i])
		}
	}
}

// tunnelRequestNodeIDs collects every node ID referenced by a tunnel
// create/update request (entry, exit, and chain hops).
func tunnelRequestNodeIDs(req map[string]interface{}) []int64 {
	ids := make([]int64, 0)
	for _, item := range asMapSlice(req["inNodeId"]) {
		if id := asInt64(item["nodeId"], 0); id > 0 {
			ids = append(ids, id)
		}
	}
	for _, item := range asMapSlice(req["outNodeId"]) {
		if id := asInt64(item["nodeId"], 0); id > 0 {
			ids = append(ids, id)
		}
	}
	for _, hopRaw := range asAnySlice(req["chainNodes"]) {
		for _, item := range asMapSlice(hopRaw) {
			if id := asInt64(item["nodeId"], 0); id > 0 {
				ids = append(ids, id)
			}
		}
	}
	return ids
}

func (h *Handler) tunnelUpdate(w http.ResponseWriter, r *http.Request) {
	// R8-T-07: same composite legs as tunnel create; the global
	// 120s write cap was an exact-equality bound here.
	extendWriteDeadline(w, tunnelUpdateWriteDeadline)
	if r.Method != http.MethodPost {
		response.WriteJSON(w, response.ErrDefault("请求失败"))
		return
	}
	var req map[string]interface{}
	if err := decodeJSON(r.Body, &req); err != nil {
		response.WriteJSON(w, response.ErrDefault("请求参数错误"))
		return
	}
	if err := validateTunnelConnectIPConstraints(req); err != nil {
		response.WriteJSON(w, response.ErrDefault(err.Error()))
		return
	}
	id := asInt64(req["id"], 0)
	if id <= 0 {
		response.WriteJSON(w, response.ErrDefault("隧道ID不能为空"))
		return
	}
	// FIX2-A（V2-07）：在场但不可解析的数值字段 fail-closed，不落
	// 库（flow 旧口径静默套硬默认 1，type/status/trafficRatio 同族）。
	for _, key := range []string{"type", "flow", "status"} {
		if presentNumericFieldInvalid(req, key) {
			response.WriteJSON(w, response.ErrDefault(fmt.Sprintf("%s 参数无效", key)))
			return
		}
	}
	if presentFloatFieldInvalid(req, "trafficRatio") {
		response.WriteJSON(w, response.ErrDefault("trafficRatio 参数无效"))
		return
	}
	// R11X-008/009：写入面补校验（与 tunnelCreate 同口径）——仅校验
	// 请求中在场且非空的字段：部分更新缺席字段回填的是存量值
	// （A2-04 / R4X-004 的 presence 口径），存量域外行做无关编辑不得
	// 被连坐拒绝；在场域外值点名拒绝、不落库。
	if raw, ok := req["flow"]; ok && asString(raw) != "" {
		if err := validateTunnelFlow(asInt64(raw, 1)); err != nil {
			response.WriteJSON(w, response.ErrDefault(err.Error()))
			return
		}
	}
	if raw, ok := req["trafficRatio"]; ok && asString(raw) != "" {
		if err := validateTunnelTrafficRatio(asFloat(raw, 1.0)); err != nil {
			response.WriteJSON(w, response.ErrDefault(err.Error()))
			return
		}
	}
	// B06-001（Round 2 K9）：Type ∈ {1,2}、Status ∈ {0,1} 同口径立门，
	// presence 语义与 flow/trafficRatio 一致（仅校验在场非空字段，
	// 缺席字段的存量回填值不连坐）。
	if raw, ok := req["type"]; ok && asString(raw) != "" {
		if err := validateTunnelType(asInt(raw, 1)); err != nil {
			response.WriteJSON(w, response.ErrDefault(err.Error()))
			return
		}
	}
	if raw, ok := req["status"]; ok && asString(raw) != "" {
		if err := validateTunnelStatus(asInt(raw, 1)); err != nil {
			response.WriteJSON(w, response.ErrDefault(err.Error()))
			return
		}
	}
	typeVal := asInt(req["type"], 1)
	_, hasType := req["type"]
	ipPreference := asString(req["ipPreference"])
	_, hasIPPreference := req["ipPreference"]
	_, hasProbeTargetHost := req["probeTargetHost"]
	_, hasProbeTargetPort := req["probeTargetPort"]
	probeTargetFieldsPresent := hasProbeTargetHost || hasProbeTargetPort
	probeTargetHost := ""
	probeTargetPort := 0
	if probeTargetFieldsPresent {
		probeTarget, probeTargetConfigured, err := parseTunnelProbeTargetFromRequest(req)
		if err != nil {
			response.WriteJSON(w, response.ErrDefault(err.Error()))
			return
		}
		if probeTargetConfigured {
			probeTargetHost = probeTarget.Host
			probeTargetPort = probeTarget.Port
		}
	}
	oldEntryNodeIDs, err := h.tunnelEntryNodeIDs(id)
	if err != nil {
		respondInternalError(w, "tunnelUpdate", err)
		return
	}
	// R4X-004：旧值是下方 presence 回填的写回源，必须走不归一化的
	// 原始读取——归一化版会把存量 traffic_ratio=0（及 flow<=0）在
	// 读取层改成 1，回填后无条件写库，零计费被静默撤销。
	oldTunnel, err := h.getTunnelRecordRaw(id)
	if err != nil || oldTunnel == nil {
		response.WriteJSON(w, response.ErrDefault("隧道不存在"))
		return
	}
	if !probeTargetFieldsPresent && oldTunnel != nil {
		probeTargetHost = oldTunnel.ProbeTargetHost
		probeTargetPort = oldTunnel.ProbeTargetPort
	}
	engine := oldTunnel.Engine
	if raw, ok := req["engine"]; ok {
		parsedEngine, pErr := normalizeTunnelEngine(asString(raw))
		if pErr != nil {
			response.WriteJSON(w, response.ErrDefault(pErr.Error()))
			return
		}
		engine = parsedEngine
	}
	oldChainRows, err := h.listChainNodesForTunnel(id)
	if err != nil {
		respondInternalError(w, "tunnelUpdate", err)
		return
	}

	// A2-04（BC-06）：真部分更新——标量字段未传保持现值，不再被硬默认
	// 覆写（旧口径：未传 name 清空、flow→1、trafficRatio→1.0、
	// status→1、type→1、ipPreference 清空）。链结构仍按请求重建
	// （inNodeId 等结构字段是本接口的全量语义，不在本条范围）。
	resolvedName := asString(req["name"])
	if _, ok := req["name"]; !ok {
		// R3-MR-01（机械复推新增点）：未提交 name 时靠存量名回填，
		// 读失败装空会让 UpdateTunnelTx 把隧道名逐字写空（repo 侧
		// 无空值守卫）且回执成功——数据损坏级，必须诚实失败。
		var nameErr error
		resolvedName, nameErr = h.repo.GetTunnelName(id)
		if nameErr != nil {
			respondInternalError(w, "tunnelUpdate", nameErr)
			return
		}
	}
	// R2 K1 枚举复扫（B03-001 同族）：显式提交的改名按列宽 100 校验
	// （presence 口径，未提交的存量名不连坐）。
	if _, ok := req["name"]; ok && len([]rune(resolvedName)) > 100 {
		response.WriteJSON(w, response.ErrDefault("隧道名称长度不能超过100个字符"))
		return
	}
	// B06-001：改名补与 create 同口径的重名校验——create 有 handler
	// 预检 + InsertTunnelTx 事务内复检，update 此前全程无校验且
	// tunnel 表无唯一索引，可改出同名隧道。仅显式提交且与现名不同
	// 才查（同名即自身不算重复）；提交段落库前再复检一次（见下方
	// 提交段），把竞态窗口收敛到与 create 同级。
	// R3-MR-01（机械复推新增点）：现名读失败装空会误判「发生了
	// 改名」、把空名喂给下方改名同步；与上方回填读同口径查错。
	currentTunnelName, curNameErr := h.repo.GetTunnelName(id)
	if curNameErr != nil {
		respondInternalError(w, "tunnelUpdate", curNameErr)
		return
	}
	_, tunnelNameSubmitted := req["name"]
	tunnelRenamed := tunnelNameSubmitted && resolvedName != currentTunnelName
	if tunnelRenamed {
		nameDup, dupErr := h.repo.TunnelNameExists(resolvedName)
		if dupErr != nil {
			respondInternalError(w, "tunnelUpdate", dupErr)
			return
		}
		if nameDup {
			response.WriteJSON(w, response.ErrDefault("隧道名称重复"))
			return
		}
	}
	resolvedFlow := asInt64(req["flow"], 1)
	if _, ok := req["flow"]; !ok {
		resolvedFlow = oldTunnel.Flow
	}
	resolvedRatio := asFloat(req["trafficRatio"], 1.0)
	if _, ok := req["trafficRatio"]; !ok {
		resolvedRatio = oldTunnel.TrafficRatio
	}
	resolvedStatus := asInt(req["status"], 1)
	if _, ok := req["status"]; !ok {
		resolvedStatus = oldTunnel.Status
	}
	if !hasType {
		typeVal = oldTunnel.Type
	}
	if !hasIPPreference {
		ipPreference = h.repo.GetTunnelIPPreference(id)
	}

	now := time.Now().UnixMilli()

	// B4/F-014: 隧道更新此前全程无 per-node 端口锁——验证事务与正式
	// 提交之间隔着联邦网络调用，与并发的转发/入站/隧道创建存在跨表
	// 「先查后写」窗口。现在按 A3 口径两段加锁：验证段持锁（旧+新全部
	// 涉及节点，排序获取），网络段锁外，提交段重新持锁并在锁内复检
	// 最终显式端口占用后再提交。errCode 复刻原各失败点的响应口径
	// （-2 = 系统错，0 = 默认业务错）。
	lockNodeIDs := append([]int64{}, oldEntryNodeIDs...)
	for _, row := range oldChainRows {
		lockNodeIDs = append(lockNodeIDs, row.NodeID)
	}
	lockNodeIDs = append(lockNodeIDs, tunnelRequestNodeIDs(req)...)

	var runtimeState *tunnelCreateState
	var inIp string
	var updateProtocol string
	var nftPairs []nftablesNodeSSHConfig
	vErr, vCode := func() (error, int) {
		release := acquireSortedPortLocks(lockNodeIDs)
		defer release()
		// Check the complete request and known database constraints before changing
		// any existing listener or remote binding.
		validationTx := h.repo.BeginTx()
		if validationTx.Error != nil {
			// R2-F4-01：-2 码道即系统错，标记后由分支守卫泛化。
			return markRepoError(validationTx.Error), -2
		}
		defer validationTx.Rollback()
		var err error
		runtimeState, err = h.prepareTunnelCreateState(validationTx, req, typeVal, id)
		if err != nil {
			return err, 0
		}
		runtimeState.TunnelID = id
		runtimeState.IPPreference = ipPreference
		entryNodeIDs := make([]int64, 0, len(runtimeState.InNodes))
		for _, inNode := range runtimeState.InNodes {
			if inNode.NodeID > 0 {
				entryNodeIDs = append(entryNodeIDs, inNode.NodeID)
			}
		}
		// A3-01：验证段持锁+持事务，只收集 SSH 配置快照（纯 DB）；
		// 能力校验（网络调用）在本段结束、锁与事务释放后执行。
		pairs, err := h.collectNftablesSSHConfigsTx(validationTx, entryNodeIDs)
		if err != nil {
			return err, 0
		}
		nftPairs = pairs
		// R35-FIX-F01（a）：任一新入口为 nftables 节点时，编辑后的
		// 入口集必须仍满足 validateNftablesForwardRequest 口径（直
		// 连隧道 + 单入口）——否则新入口写进 forward_port 后，
		// syncForwardServices 即被单入口门拒绝（此前该错误被 `_ =`
		// 吞掉），DB 与数据面分叉。realm 隧道由下方
		// validateRealmTunnelTx 另行拒绝 nft 入口。
		// C-1：内联两支改为共用门 repo.ValidateNftTunnelEntryGate
		// （与 tunnelCreate / 导入面同款，不再各自抄写）。
		if err := repo.ValidateNftTunnelEntryGate(typeVal, entryNodeIDs, len(pairs) > 0); err != nil {
			return err, 0
		}
		if engine == tunnelEngineRealm {
			if err := h.validateRealmTunnelTx(validationTx, typeVal, entryNodeIDs); err != nil {
				return err, 0
			}
		}
		// R2-F4-01：切入 realm 是 A4-004 策略门的第四写面——隧道下既有
		// 转发逐条过门，命中点名整单拒绝（本段未落库）。realm→gost 与
		// 引擎未变的编辑不查：gost 全策略可渲染；已在 realm 的转发入仓
		// 时已过其余三面。switchTunnelEngine 入口另有同谓词兜底。
		if engine == tunnelEngineRealm && oldTunnel.Engine != tunnelEngineRealm {
			switchForwards, err := h.repo.ListForwardsByTunnelTx(validationTx, id)
			if err != nil {
				// R2-F4-01：-2 码道即系统错，标记后由分支守卫泛化。
				return markRepoError(err), -2
			}
			if err := validateRealmEngineSwitchForwards(switchForwards); err != nil {
				return err, 0
			}
		}
		if err := h.validateTunnelEntryPortConflictsForNewEntriesTx(validationTx, id, oldEntryNodeIDs, entryNodeIDs); err != nil {
			return err, 0
		}
		if err := validateTunnelRuntimeBeforeApply(runtimeState); err != nil {
			return err, 0
		}
		inIp = buildTunnelInIP(runtimeState.InNodes, runtimeState.Nodes, ipPreference)
		// A9-05（BC-21）：与 create 对齐——请求显式给出 inIp 时保留自定义
		// 入口 IP，不再无条件被系统采集值覆盖（旧实现编辑即丢失自定义值，
		// 前端回填的旧值也因此恒被重算）。R31-L1-E01：显式值按 , 分项
		// 剥离 :port 后覆盖，与 buildTunnelInIP 的已剥离口径一致。
		if v := strings.TrimSpace(asString(req["inIp"])); v != "" {
			// PORT-CLOSURE F-07 扩展：显式 inIp 逐项校验，双端口即拒
			// （与 create 侧同口径；此前单次剥离对双端口为 no-op，
			// 原值覆盖 buildTunnelInIP 的已剥离结果）。
			stripped, err := stripAndValidateNodeAddressList(v)
			if err != nil {
				return fmt.Errorf("隧道入口 IP 格式无效：%s", err), 0
			}
			inIp = stripped
		}
		updateProtocol = "tls"
		if len(runtimeState.OutNodes) > 0 && strings.TrimSpace(runtimeState.OutNodes[0].Protocol) != "" {
			updateProtocol = strings.TrimSpace(runtimeState.OutNodes[0].Protocol)
		} else if len(runtimeState.InNodes) > 0 && strings.TrimSpace(runtimeState.InNodes[0].Protocol) != "" {
			updateProtocol = strings.TrimSpace(runtimeState.InNodes[0].Protocol)
		}
		if err := h.repo.UpdateTunnelTx(validationTx, id, resolvedName, typeVal,
			resolvedFlow, resolvedRatio, resolvedStatus,
			inIp, ipPreference, updateProtocol, probeTargetHost, probeTargetPort, now); err != nil {
			// R2-F4-01：-2 码道即系统错，标记后由分支守卫泛化。
			return markRepoError(err), -2
		}
		if err := h.validateTunnelChainReplacementTx(validationTx, runtimeState); err != nil {
			return err, -2
		}
		if err := validationTx.Rollback().Error; err != nil {
			// R2-F4-01：-2 码道即系统错，标记后由分支守卫泛化。
			return markRepoError(err), -2
		}
		return nil, 0
	}()
	if vErr != nil {
		// R2-F4-01：闭包内仓储错已标记（-2 码道与 0 码道中的仓储
		// 直通），先守卫泛化；定型业务错（0 码道）保留原文案。
		if respondInternalIfRepoError(w, "tunnelUpdate: validation failed", vErr) {
			return
		}
		if vCode == -2 {
			response.WriteJSON(w, response.Err(-2, vErr.Error()))
		} else {
			response.WriteJSON(w, response.ErrDefault(vErr.Error()))
		}
		return
	}
	// P01-002：验证段 prepare 若把非入口段口换掉（现口被占/越界），
	// 换口事实必须随回执显形——与 relayResyncWarnings 同通道进
	// data.warnings（前端已有逐条 toast），不再静默漂移。
	var portChangeWarnings []string
	if runtimeState != nil {
		for _, ch := range runtimeState.PortChanges {
			nodeName := ""
			if n := runtimeState.Nodes[ch.NodeID]; n != nil {
				nodeName = n.Name
			}
			segment := "出口"
			if ch.ChainType == 2 {
				segment = "链路"
			}
			if ch.RoleChanged {
				// F2-T1-02：成因是段角色变更（原段口不跨段沿用，
				// 与占用/范围无关）——按真实成因点名，不再沿用
				// 「已被占用或不在范围内」的错误后缀误导排查。
				fromSegment := "出口"
				if ch.FromChainType == 2 {
					fromSegment = "链路"
				}
				portChangeWarnings = append(portChangeWarnings, fmt.Sprintf("节点 %s 由%s段改任%s段，端口由 %d 变更为 %d（改任另一段不沿用原段口）", nodeName, fromSegment, segment, ch.OldPort, ch.NewPort))
				continue
			}
			portChangeWarnings = append(portChangeWarnings, fmt.Sprintf("节点 %s %s端口由 %d 变更为 %d（原端口已被占用或不在节点端口范围内）", nodeName, segment, ch.OldPort, ch.NewPort))
		}
	}
	// X-P2-4 ①（E-S1）：名下中转转发逐条复跑 onLanding 判定——新出口集
	// 让某个落地入站「出口为落地但非单出口」时拒绝保存（文案与
	// relayTarget 一致），否则转发继续拨回环地址静默错向。置于验证段
	// 之后、提交段之前：验证事务已回滚，此处走主句柄读 relays/inbounds
	// 不与事务锁冲突；runtimeState.OutNodes 即待提交的新出口集。
	var newExits []int64
	if typeVal == 2 && runtimeState != nil {
		newExits = make([]int64, 0, len(runtimeState.OutNodes))
		for _, outNode := range runtimeState.OutNodes {
			if outNode.NodeID > 0 {
				newExits = append(newExits, outNode.NodeID)
			}
		}
		if err := h.validateTunnelRelayExits(id, newExits); err != nil {
			// R2-A01：落地单出口定型校验原样回（TestR1B3），仓储故障才泛化。
			respondRelayValidationError(w, "tunnelUpdate", err)
			return
		}
	}
	// R2X-009：以待提交的隧道态（新类型 + 新出口集）对名下 Managed
	// relay 逐条预演 RemoteAddr 可计算性——出口集迁移（{L}↔{X}）与
	// 类型迁移（2→1）都会改变 relayTarget 口径，预演失败拒绝保存，
	// 不留「地址不变静默断流」的物化旧址。提交落库后在白名单刷新
	// 同位置以已落库态重算落库（见下方 resync）。
	if runtimeState != nil {
		prospective := &tunnelRecord{ID: id, Type: typeVal}
		if err := h.validateTunnelRelayRemoteAddrComputable(id, prospective, newExits); err != nil {
			// R2-A01：环回入站定型校验原样回（TestR2B9），仓储故障才泛化。
			respondRelayValidationError(w, "tunnelUpdate", err)
			return
		}
	}
	// A3-01：SSH 能力校验在验证段的锁与事务都释放后执行（网络调用
	// 不进临界区）；失败时尚未触碰任何运行时/DB 状态，语义与原
	// 验证段内校验一致。
	if err := h.testNftablesNodeCapabilities(nftPairs); err != nil {
		response.WriteJSON(w, response.ErrDefault(err.Error()))
		return
	}
	// F2-PORT-01：live 探针在无锁间隙跑。验证段定型的端口即最终端
	// 口（提交段不再重定型），故全量探：入口 inPort＋全部段口；
	// 本隧道已占的 (节点,端口) 跳过。forward 行读失败时入口不探
	// （无法排除自身监听器，探了会误报），段口照常探。探针失败
	// fail-open。
	ownPorts, forwardOK := h.tunnelOwnLivePorts(id, oldChainRows)
	inPort := asInt(req["inPort"], 0)
	if !forwardOK {
		inPort = 0
	}
	if msg := h.checkLivePortsOccupied(tunnelLivePortTargetsFromState(runtimeState, inPort, ownPorts)); msg != "" {
		response.WriteJSON(w, response.ErrDefault(msg))
		return
	}
	var oldRuntimeCleanupWarnings []string
	if oldTunnel.Type == 2 && typeVal != 2 {
		if err := h.cleanupTunnelRuntime(id); err != nil {
			oldRuntimeCleanupWarnings = append(oldRuntimeCleanupWarnings, "旧隧道运行时清理未确认: "+err.Error())
		}
	}

	applyTunnelPortsToRequest(req, runtimeState)

	// B4/F-014 提交段：重新持锁，锁内先复检最终显式端口（下发定型后
	// 的 runtimeState 口径）的跨表占用，再执行正式写入并提交；锁在
	// 提交/回滚后即释放，后续运行时下发（网络）不持锁。
	cErr, cCode := func() (error, int) {
		release := acquireSortedPortLocks(lockNodeIDs)
		defer release()
		tx := h.repo.BeginTx()
		if tx.Error != nil {
			// R2-F4-01：-2 码道即系统错，标记后由分支守卫泛化。
			return markRepoError(tx.Error), -2
		}
		defer func() { tx.Rollback() }()

		finalPortNodes := append([]tunnelRuntimeNode{}, runtimeState.OutNodes...)
		for _, hop := range runtimeState.ChainHops {
			finalPortNodes = append(finalPortNodes, hop...)
		}
		// L9 观察 1：type-1 游离段口不在 OutNodes/ChainHops 里，从
		// SegmentPorts 补入提交段复检（与验证段同口径，堵两段之间
		// 被并发占用的窗口；重复条目排除本隧道后恒通过，无副作用）。
		for key, port := range runtimeState.SegmentPorts {
			finalPortNodes = append(finalPortNodes, tunnelRuntimeNode{NodeID: key.nodeID, Port: port})
		}
		for _, n := range finalPortNodes {
			if n.Port <= 0 {
				continue
			}
			node := runtimeState.Nodes[n.NodeID]
			if node == nil {
				continue
			}
			occupied, err := h.repo.NodePortOccupiedForTunnelTx(tx, n.NodeID, n.Port, id)
			if err != nil {
				// R2-F4-01：-2 码道即系统错，标记后由分支守卫泛化。
				return markRepoError(err), -2
			}
			if occupied {
				return fmt.Errorf("节点 %s 端口 %d 已被占用", node.Name, n.Port), 0
			}
		}

		// P1-03（PortAlloc Fix D）：提交段复检入口 inPort（与段口
		// finalPortNodes 复检同口径，堵验证段之后被并发占用的窗口；
		// 本隧道名下转发已在谓词内排除，提交现口恒通过，无副作用）。
		if err := h.validateTunnelEntryInPortTx(tx, req, runtimeState, id); err != nil {
			if isRepoError(err) {
				// R2-F4-01：-2 码道即系统错，标记后由分支守卫泛化。
				return markRepoError(err), -2
			}
			return err, 0
		}

		// C-C2-01：提交段复检 IX 标记（事务内现读，堵验证段之后
		// 标记被翻开的窗口；验证段已按快照拦过一道）。
		if err := h.validateIXTunnelProtocolsTx(tx, runtimeState); err != nil {
			if isRepoError(err) {
				return markRepoError(err), -2
			}
			return err, 0
		}

		// B06-001：提交段复检改名重名（与 create 的 InsertTunnelTx
		// 事务内复检同形，防验证段之后并发改入同名）。F1：复检必须
		// 走本事务句柄（TunnelNameExistsTx）——池版走 r.db 另取连接，
		// SQLite 单连接下事务占住唯一连接会自死锁。
		// X01-001：与 InsertTunnelTx 同族——PG 下两并发改名事务的
		// Count 复检可双双读到 0，复检前先按目标名取事务级咨询锁
		// 串行化（LockTunnelNameTx，SQLite 下为空操作）。
		if tunnelRenamed {
			if lockErr := h.repo.LockTunnelNameTx(tx, resolvedName); lockErr != nil {
				// R2-F4-01：-2 码道即系统错，标记后由分支守卫泛化。
				return markRepoError(lockErr), -2
			}
			nameDup, dupErr := h.repo.TunnelNameExistsTx(tx, resolvedName)
			if dupErr != nil {
				// R2-F4-01：-2 码道即系统错，标记后由分支守卫泛化。
				return markRepoError(dupErr), -2
			}
			if nameDup {
				return errors.New("隧道名称重复"), 0
			}
		}

		if err := h.repo.UpdateTunnelTx(
			tx,
			id,
			resolvedName,
			typeVal,
			resolvedFlow,
			resolvedRatio,
			resolvedStatus,
			inIp,
			ipPreference,
			updateProtocol,
			probeTargetHost,
			probeTargetPort,
			now,
		); err != nil {
			// R2-F4-01：-2 码道即系统错，标记后由分支守卫泛化。
			return markRepoError(err), -2
		}
		if err := h.repo.SetTunnelEngineTx(tx, id, engine); err != nil {
			// R2-F4-01：-2 码道即系统错，标记后由分支守卫泛化。
			return markRepoError(err), -2
		}

		if err := h.repo.DeleteChainTunnelsByTunnelTx(tx, id); err != nil {
			// R2-F4-01：-2 码道即系统错，标记后由分支守卫泛化。
			return markRepoError(err), -2
		}
		if err := h.replaceTunnelChainsTx(tx, id, req); err != nil {
			return err, -2
		}
		newEntryNodeIDs := make([]int64, 0, len(runtimeState.InNodes))
		for _, in := range runtimeState.InNodes {
			if in.NodeID > 0 {
				newEntryNodeIDs = append(newEntryNodeIDs, in.NodeID)
			}
		}
		if err := h.validateTunnelEntryPortConflictsForNewEntriesTx(tx, id, oldEntryNodeIDs, newEntryNodeIDs); err != nil {
			return err, 0
		}

		if err := tx.Commit().Error; err != nil {
			// R2-F4-01：-2 码道即系统错，标记后由分支守卫泛化。
			return markRepoError(err), -2
		}
		return nil, 0
	}()
	if cErr != nil {
		// R2-F4-01：闭包内仓储错已标记（-2 码道与 0 码道中的仓储
		// 直通），先守卫泛化；定型业务错（0 码道）保留原文案。
		if respondInternalIfRepoError(w, "tunnelUpdate: commit failed", cErr) {
			return
		}
		if cCode == -2 {
			response.WriteJSON(w, response.Err(-2, cErr.Error()))
		} else {
			response.WriteJSON(w, response.ErrDefault(cErr.Error()))
		}
		return
	}

	// X-P2-3（E-02）：隧道编辑改了入口/出口后，名下中转转发的拨号节点
	// 随之变化——按「隧道名下转发 → relay → inboundID」收集受影响入站
	// 逐个刷新白名单，否则新出口 IP 不在 allow 内（中转静默断）、旧
	// 出口 IP 残留放行。提交已落库，此处刷新与后续成功分支无关。
	// T-001：刷新失败汇入下方 respondTunnelUpdateOK 的 warnings。
	refreshFailed, refreshPending := h.refreshInboundWhitelists(h.inboundIDsForTunnel(id))

	// R2X-009：与白名单刷新同位置——以已落库的隧道态对名下 Managed
	// relay 逐条重算 RemoteAddr，变更则落库 + 重下发，失败汇入
	// warnings 随成功回执带出（不静默）。
	relayResyncWarnings := h.resyncManagedRelayRemoteAddrsForTunnel(id)
	// R8-019：入口转发端口同步（下方入口集变更分支执行）的失败与
	// 其他后置失败同口径进回执 warnings，不静默。此闭包只在同步
	// 执行之后被调用，读取的是届时值。
	var entryPortSyncWarnings []string
	// B4-03：被移除入口节点的转发服务清理失败同口径进 warnings，
	// 闭包在同步执行之后调用、读取届时值（与 entryPortSyncWarnings
	// 同形态）。
	entryCleanupWarnings := append([]string{}, oldRuntimeCleanupWarnings...)
	// R18-B4-01：apply 内被跳过的节点（离线/超时）的警告与
	// entryPortSyncWarnings 同形态——闭包在 apply 执行之后调用、
	// 读取届时值；defer 分支（applyErr 可延期）同样经此闭包回执。
	var tunnelRuntimeWarnings []string
	respondTunnelUpdateOK := func() {
		warnings := append(append([]string{}, portChangeWarnings...), relayResyncWarnings...)
		warnings = append(warnings, entryPortSyncWarnings...)
		warnings = append(warnings, entryCleanupWarnings...)
		warnings = append(warnings, tunnelRuntimeWarnings...)
		// T-001：白名单刷新失败进回执 warnings（见上方 refreshFailed）。
		warnings = append(warnings, whitelistRefreshNotes(refreshFailed, refreshPending)...)
		if len(warnings) > 0 {
			response.WriteJSON(w, response.R{Code: 0, Msg: "已保存，但" + strings.Join(warnings, "；"), TS: now, Data: map[string]interface{}{"warnings": warnings}})
			return
		}
		response.WriteJSON(w, response.OKEmpty())
	}

	// R3-MR-01：入口集读失败不得装空——空集会让下方入口变更判定
	// （入口增删/name 迁移）整体误判、按空集清理与同步运行时。
	newEntryNodeIDs, entryErr := h.tunnelEntryNodeIDs(id)
	if entryErr != nil {
		respondInternalError(w, "tunnelUpdate", entryErr)
		return
	}
	if !sameInt64Set(oldEntryNodeIDs, newEntryNodeIDs) {
		entryCleanupWarnings = append(entryCleanupWarnings, h.cleanupTunnelForwardRuntimesOnRemovedEntryNodes(id, oldEntryNodeIDs, newEntryNodeIDs)...)
		entryPortSyncWarnings = h.syncTunnelForwardsEntryPorts(id, newEntryNodeIDs)
	}

	if typeVal == 2 {
		applyRuntime := h.applyTunnelRuntime
		if oldTunnel != nil && oldTunnel.Type == 2 {
			applyRuntime = h.applyTunnelRuntimeUpsert
		}
		createdChains, createdServices, applyErr := applyRuntime(runtimeState)
		// R18-B4-01：无论 applyErr 是否为空都先排空跳过集——硬失败
		// 时回执是错误（警告无处可去），但重试载体仍须排期，否则
		// 在线节点的超时分叉在失败重推前无人认领；成功/defer 分支
		// 的警告经下方 respondTunnelUpdateOK 闭包带出。
		tunnelRuntimeWarnings = h.handleTunnelRuntimeSkipped(runtimeState)
		// R18-R2-F1-03：未完成证书下发的节点所涉 TLS 段以未验证
		// 方式建成——与跳过警告同通道进回执，不得静默。
		tunnelRuntimeWarnings = append(tunnelRuntimeWarnings, h.tunnelTLSLegacyWarnings(runtimeState)...)
		if applyErr != nil {
			updateProtocol := "tls"
			if len(runtimeState.InNodes) > 0 && strings.TrimSpace(runtimeState.InNodes[0].Protocol) != "" {
				updateProtocol = strings.TrimSpace(runtimeState.InNodes[0].Protocol)
			}
			if oldTunnel == nil || oldTunnel.Type != 2 {
				if cleanupErr := h.rollbackTunnelRuntime(createdChains, createdServices, id, updateProtocol); cleanupErr != nil {
					tunnelRuntimeWarnings = append(tunnelRuntimeWarnings, cleanupErr.Error())
					applyErr = fmt.Errorf("%w；%v", applyErr, cleanupErr)
				}
			}
			if shouldDeferTunnelRuntimeApplyError(applyErr) {
				respondTunnelUpdateOK()
				return
			}
			if respondInternalIfRepoError(w, "tunnelUpdate: apply runtime", applyErr) {
				return
			}
			response.WriteJSON(w, response.ErrDefault(applyErr.Error()))
			return
		}
		// R3-MR-01：新链集读失败不得装空——空集会让
		// cleanupObsoleteTunnelRuntime 把全部旧链节点判为已移除、
		// 删链删服务且回执仍成功（同函数旧集读本就查错）。
		newChainRows, chainErr := h.listChainNodesForTunnel(id)
		if chainErr != nil {
			respondInternalError(w, "tunnelUpdate", chainErr)
			return
		}
		h.cleanupObsoleteTunnelRuntime(id, oldChainRows, newChainRows)
	}

	if engine != oldTunnel.Engine {
		// A4-003：切换的数据面硬失败必须让用户可见（与下方引擎未变分支
		// 返回 syncRealmNodes 错误的口径一致），不再恒报成功。
		engineSkipped, engineWarnings, err := h.switchTunnelEngine(id, tunnelIsRealm(oldTunnel), oldEntryNodeIDs, newEntryNodeIDs)
		// X-R4-NEW-01：无论成败，跳过的节点都排期 30 秒重试——
		// 在线超时无重连事件可收敛，全靠本载体（与 type-2 apply
		// 分支 R18-B4-01 的硬失败仍排期同口径）；pending 行进
		// tunnelRuntimeWarnings（成功路径经 respondTunnelUpdateOK
		// 可见），硬失败路径折进错误回执。
		enginePendingReason := ""
		if len(engineSkipped) > 0 {
			enginePendingReason = h.skippedNodesPendingReason(engineSkipped, h.scheduleSkippedNodeRetries(engineSkipped))
			tunnelRuntimeWarnings = append(tunnelRuntimeWarnings, enginePendingReason)
		}
		// EF-R6-NEW-03：切到 realm 时限速/最大连接数在 realm 下不
		// 生效——切换分支只调 switchTunnelEngine，不走
		// syncRealmForward 的谓词检查，此处补查一次，成功与硬失败
		// 两条回执都带提示；只提示，不改限速行为。
		var realmLimitWarnings []string
		if engine == tunnelEngineRealm {
			realmLimitWarnings = h.realmIneffectiveLimitWarnings(id)
		}
		if err != nil {
			log.Printf("tunnelUpdate: switch engine data-plane sync failed tunnel_id=%d err=%v", id, err)
			errMsg := "引擎已切换，但数据面同步失败"
			if enginePendingReason != "" {
				errMsg += "；" + enginePendingReason
			}
			// EF-R6-NEW-01：硬失败分支同样把 engineWarnings 并入回执
			// （与成功路径同口径）——switchTunnelEngine 在硬失败与
			// 警告并存时两者都回传，确认待定、限速下发失败等警告不
			// 得随错误分支一起丢掉。
			if len(engineWarnings) > 0 {
				errMsg += "；" + strings.Join(engineWarnings, "；")
			}
			// EF-R6-NEW-03：切到 realm 时限速失效提示同样进错误回执。
			if len(realmLimitWarnings) > 0 {
				errMsg += "；" + strings.Join(realmLimitWarnings, "；")
			}
			response.WriteJSON(w, response.ErrDefault(errMsg))
			return
		}
		// EF-R5-NEW-02：非跳过警告（确认待定、限速下发失败等）
		// 无条件并入回执（与 EF-R4-NEW-03 的 realm/gost 非切换
		// 分支同口径）；排期仍只在有跳过时做（见上方）。
		// EF-R6-NEW-03：切到 realm 时的限速失效提示同通道并入。
		tunnelRuntimeWarnings = append(tunnelRuntimeWarnings, engineWarnings...)
		tunnelRuntimeWarnings = append(tunnelRuntimeWarnings, realmLimitWarnings...)
		respondTunnelUpdateOK()
		return
	}
	if engine == tunnelEngineRealm {
		// realm renders whole nodes: re-render the old and new entries
		// (forward ports, tunnel status).
		realmWarnings, realmSkipped, err := h.syncRealmNodes(append(append([]int64{}, oldEntryNodeIDs...), newEntryNodeIDs...), nil)
		// EF-NEW-03：无论成败，跳过的节点都排期 30 秒重试——
		// 在线超时无重连事件可收敛，全靠本载体（与 type-2
		// apply 分支 R18-B4-01 的硬失败仍排期同口径）。
		// EF-R4-NEW-02：排期返回值须判——已耗尽（10 次上限停排）
		// 的节点按批量面口径报“需人工处理”，不得再暗示自动重试
		// 会接手（耗尽节点集见 exhaustedSkippedNodeRetries）。
		if len(realmSkipped) > 0 {
			if queued := h.scheduleSkippedNodeRetries(realmSkipped); !queued {
				if exhausted := h.exhaustedSkippedNodeRetries(realmSkipped); len(exhausted) > 0 {
					tunnelRuntimeWarnings = append(tunnelRuntimeWarnings, h.skippedNodesPendingReason(exhausted, false))
				}
			}
		}
		// EF-R6-NEW-03：与切换分支同口径——realm 非切换路径同样只
		// 调 syncRealmNodes，不走 syncRealmForward 的限速谓词检查，
		// 此处补查一次，成功与硬失败两条回执都带提示。
		realmLimitWarnings := h.realmIneffectiveLimitWarnings(id)
		if err != nil {
			// EF-R7-NEW-03：仓储错子路径回通用 500（仓储原文不得
			// 进回执是既有 raw-error 门），此前已攒的 realm 警告
			// 随之丢掉——只记日志留档，不拼进回执。
			logDroppedRealmWarnings := func() {
				if len(realmWarnings) > 0 || len(realmLimitWarnings) > 0 {
					log.Printf("tunnelUpdate: syncRealmNodes repo error dropped warnings tunnel_id=%d warnings=%q limitWarnings=%q", id, strings.Join(realmWarnings, "；"), strings.Join(realmLimitWarnings, "；"))
				}
			}
			// R3-GEN-02④：恢复基线细节回——同步失败细节（哪节点
			// realm 下发失败）已由 syncRealmNodes 在源头定型为
			// realmSyncError，本点以 msg 字段原样回；仓储源已在
			// realm.go 内标记、先经守卫泛化；未定型残余 fail-closed
			// 泛化。此前全量泛化、细节仅日志可见。
			if respondInternalIfRepoError(w, "tunnelUpdate: syncRealmNodes failed", err) {
				logDroppedRealmWarnings()
				return
			}
			var rse *realmSyncError
			if errors.As(err, &rse) {
				// EF-R6-NEW-02：硬失败分支先把 realmWarnings 并入
				// 再回执——与 gost 分支先无条件并入 fwdWarnings
				// 再判 err 同口径；多节点隧道先行节点的确认待定
				// 警告不得随错误分支丢掉。错误回执是 ErrDefault
				// 的 msg，本处直接拼进 msg（gost 分支是成功回执，
				// 经 respondTunnelUpdateOK 带出，同是回执通道）。
				msg := rse.msg
				if len(realmWarnings) > 0 {
					msg += "；" + strings.Join(realmWarnings, "；")
				}
				if len(realmLimitWarnings) > 0 {
					msg += "；" + strings.Join(realmLimitWarnings, "；")
				}
				response.WriteJSON(w, response.ErrDefault(msg))
				return
			}
			respondInternalError(w, "tunnelUpdate: syncRealmNodes failed", err)
			logDroppedRealmWarnings()
			return
		}
		// EF-NEW-03：离线跳过不得静默报成功——同步警告（含离线
		// 跳过与确认待定）经 respondTunnelUpdateOK 闭包进回执，
		// 回执仍是 code 0“已保存”，但带警告、非悄悄成功。
		// EF-R4-NEW-03：非跳过警告同样并入——只在有跳过时并入
		// 会把无跳过的确认待定警告丢掉。
		// EF-R6-NEW-03：限速失效提示同通道并入。
		tunnelRuntimeWarnings = append(tunnelRuntimeWarnings, realmWarnings...)
		tunnelRuntimeWarnings = append(tunnelRuntimeWarnings, realmLimitWarnings...)
		respondTunnelUpdateOK()
		return
	}

	oldType := 0
	if oldTunnel != nil {
		oldType = oldTunnel.Type
	}
	if tunnelForwardRuntimeNeedsSync(oldType, typeVal, oldEntryNodeIDs, newEntryNodeIDs) {
		forwards, fwdErr := h.listForwardsByTunnel(id)
		if fwdErr != nil {
			respondTunnelUpdateOK()
			return
		}
		// R35-FIX-F01：此前 `_ =` 吞掉 syncForwardServices 的错误——
		// 隧道已落库为多入口/nft 混合态而同步被单入口门拒绝时，回执
		// 仍报成功、DB 与数据面分叉。现在每条失败记日志并进回执
		// warnings（与 relayResyncWarnings 同通道），不静默。
		// EF-R4-NEW-02：多条转发耗尽的节点只报一次“需人工处理”
		//（逐条追加会重复点名同一节点），循环后统一并入。
		var fwdExhausted []int64
		for i := range forwards {
			// EF-NEW-03（同族）：跳过集不得丢——离线跳过进回执
			// warnings 并排期 30 秒重试，否则与 realm 分支同病：
			// 回执报成功、配置静默滞留。
			fwdWarnings, fwdSkipped, err := h.syncForwardServicesWithWarnings(&forwards[i], "UpdateService", true)
			// EF-R4-NEW-03：非跳过警告（确认待定、限速下发失败等）
			// 同样并入回执——只在有跳过时并入会把无跳过的警告丢掉。
			relayResyncWarnings = append(relayResyncWarnings, fwdWarnings...)
			if len(fwdSkipped) > 0 {
				// EF-R4-NEW-02：与 realm 分支同口径——耗尽按批量面
				// 报“需人工处理”，不暗示自动重试。
				if queued := h.scheduleSkippedNodeRetries(fwdSkipped); !queued {
					fwdExhausted = append(fwdExhausted, h.exhaustedSkippedNodeRetries(fwdSkipped)...)
				}
			}
			if err != nil {
				log.Printf("tunnel update: forward sync failed tunnel_id=%d forward_id=%d err=%v", id, forwards[i].ID, err)
				relayResyncWarnings = append(relayResyncWarnings, fmt.Sprintf("转发 %s 数据面同步失败：%v", forwards[i].Name, err))
			}
		}
		if len(fwdExhausted) > 0 {
			relayResyncWarnings = append(relayResyncWarnings, h.skippedNodesPendingReason(uniqueInt64s(fwdExhausted), false))
		}
	}

	respondTunnelUpdateOK()
}

func tunnelForwardRuntimeNeedsSync(oldType, newType int, oldEntryNodeIDs, newEntryNodeIDs []int64) bool {
	if oldType != newType {
		return true
	}
	return !sameInt64Set(oldEntryNodeIDs, newEntryNodeIDs)
}

func sameInt64Set(a, b []int64) bool {
	if len(a) != len(b) {
		return false
	}
	if len(a) == 0 {
		return true
	}
	m := make(map[int64]int, len(a))
	for _, v := range a {
		m[v]++
	}
	for _, v := range b {
		c, ok := m[v]
		if !ok || c <= 0 {
			return false
		}
		if c == 1 {
			delete(m, v)
			continue
		}
		m[v] = c - 1
	}
	return len(m) == 0
}

func pickForwardPortFromRecords(ports []forwardPortRecord) int {
	min := 0
	for _, fp := range ports {
		if fp.Port <= 0 {
			continue
		}
		if min == 0 || fp.Port < min {
			min = fp.Port
		}
	}
	return min
}

func forwardPortNodeIDs(ports []forwardPortRecord) []int64 {
	ids := make([]int64, 0, len(ports))
	for _, fp := range ports {
		if fp.NodeID <= 0 {
			continue
		}
		ids = append(ids, fp.NodeID)
	}
	return uniqueInt64s(ids)
}

func (h *Handler) deleteForwardServicesOnNodeBatch(forward *forwardRecord, nodeID int64) error {
	return h.deleteForwardServicesOnNodeBatchWithTimeout(forward, nodeID, defaultNodeCommandTimeout)
}

// deleteForwardServicesOnNodeBatchWithTimeout 是
// deleteForwardServicesOnNodeBatch 的超时参数化版（NDEL-02）：删
// 节点漏斗用短超时调用，陈旧会话下 DeleteService 不等满默认 6s。
// 其余调用方走原函数（默认超时）。
func (h *Handler) deleteForwardServicesOnNodeBatchWithTimeout(forward *forwardRecord, nodeID int64, timeout time.Duration) error {
	if h == nil || forward == nil || nodeID <= 0 {
		return errors.New("invalid forward service cleanup context")
	}
	// A4-006：forward 所属（换隧道/迁移前的快照）隧道为 nft 模式时，该
	// 节点上没有 gost 服务可删——旧实现径直 DeleteService 落空，旧 DNAT
	// 与 nft_rule_binding 残留并继续计费。与 S-06 同款：对该节点做一次
	// 声明式 reconcile（plan 按当前 DB 构建，已不含本转发，规则收敛移除）。
	if nftMode, _, modeErr := h.tunnelUsesNftables(forward.TunnelID); modeErr == nil && nftMode {
		return h.reconcileNftablesNodeByRequest(nodeID)
	}
	if tunnel, err := h.getTunnelRecord(forward.TunnelID); err == nil && tunnelIsRealm(tunnel) {
		// The forward left a realm tunnel: re-rendering drops it there.
		// 引擎切换（realm.go switchTunnelEngine）走纯 gost 版
		// deleteForwardServicesOnNode——切换时隧道行已落库为新引擎，
		// 在这里拦截会把 gost 服务漏删、端口被占致新引擎监听失败。
		// EF-R9-NEW-01：离线跳过时 syncRealmNodes 返回 nil error，
		// 9 处调用方只在 err != nil 时才警告/记日志，跳过会全程静默——
		// 本函数是 9 处调用方的共享漏斗，在此记日志点名（节点 +
		// 转发 + 重连后收敛）；确认待定不是跳过，不进本日志。
		_, skipped, err := h.syncRealmNodes([]int64{nodeID}, nil)
		if len(skipped) > 0 {
			log.Printf("delete forward services: realm node skipped offline forward_id=%d node_id=%d node=%s 转发已删库，节点离线跳过重渲染，残留服务待节点重连后收敛", forward.ID, nodeID, h.nodeLabel(nodeID))
		}
		return err
	}
	bases, err := h.forwardServiceBaseCandidates(forward)
	if err != nil {
		return err
	}
	if len(bases) == 0 {
		return nil
	}

	names := make([]string, 0, len(bases)*3)
	seen := make(map[string]struct{}, len(bases)*3)
	appendName := func(name string) {
		if strings.TrimSpace(name) == "" {
			return
		}
		if _, ok := seen[name]; ok {
			return
		}
		seen[name] = struct{}{}
		names = append(names, name)
	}
	for _, base := range bases {
		appendName(base + "_tcp")
		appendName(base + "_udp")
		appendName(base)
	}
	if len(names) == 0 {
		return nil
	}

	payload := map[string]interface{}{"services": names}
	_, err = h.sendNodeCommandWithTimeout(nodeID, "DeleteService", payload, timeout, false, true)
	if err != nil {
		return err
	}
	// R19-X-03：服务已删后清该转发的 rule 级 climiter（与 controlForwardServices
	// 的 DeleteService 分支同口径）。nft/realm 分支在上方已提前返回，不到这里。
	h.deleteForwardConnLimiterOnNode(forward, nodeID)
	// A1-02：同口径清该转发的流量 limiter（DeleteLimiters）。
	h.deleteForwardTrafficLimitersOnNode(forward, nodeID)
	return nil
}

func uniqueInt64s(input []int64) []int64 {
	if len(input) <= 1 {
		return input
	}
	seen := make(map[int64]struct{}, len(input))
	out := make([]int64, 0, len(input))
	for _, v := range input {
		if _, ok := seen[v]; ok {
			continue
		}
		seen[v] = struct{}{}
		out = append(out, v)
	}
	return out
}

func diffInt64s(base, subtract []int64) []int64 {
	if len(base) == 0 {
		return nil
	}
	seen := make(map[int64]struct{}, len(subtract))
	for _, v := range subtract {
		seen[v] = struct{}{}
	}
	out := make([]int64, 0, len(base))
	for _, v := range base {
		if _, ok := seen[v]; ok {
			continue
		}
		out = append(out, v)
	}
	return uniqueInt64s(out)
}

// cleanupTunnelForwardRuntimesOnRemovedEntryNodes 清理入口集变更
// 后被移除节点上的转发运行时。B4-03：此前返回 void 且逐层吞错
// ——listForwardsByTunnel 失败、nft reconcile 失败、gost 批量删
// 除失败全部静默，而 tunnelUpdate 回执恒成功，残留转发服务在
// 旧入口节点上继续监听旧端口（转发已改走新入口、无人再对账该
// 节点）。现失败逐项汇成 warnings 由调用方随回执带出（与
// syncTunnelForwardsEntryPorts 同口径）；当时清不掉的由重连对
// 账的成员判定补扫（deleteOrphanedForwardService 的 B4-03 扩
// 展：转发仍存在但节点已不在其隧道入口集时同样删除），不永久
// 残留。
func (h *Handler) cleanupTunnelForwardRuntimesOnRemovedEntryNodes(tunnelID int64, oldEntryNodeIDs, newEntryNodeIDs []int64) []string {
	if h == nil || h.repo == nil || tunnelID <= 0 {
		return nil
	}

	removedNodeIDs := diffInt64s(oldEntryNodeIDs, newEntryNodeIDs)
	if len(removedNodeIDs) == 0 {
		return nil
	}

	forwards, err := h.listForwardsByTunnel(tunnelID)
	if err != nil {
		return []string{fmt.Sprintf("入口节点变更后清理旧节点转发服务失败：读取隧道转发列表出错（%v），残留服务将在节点重连对账时清除", batchFailureErr(err))}
	}
	if len(forwards) == 0 {
		return nil
	}

	// S-06: 检查是否为 nftables 模式
	// R3-MR-01：模式判定读失败不得装非 nft——那会让 nft 隧道走
	// gost 路径误清且静默。本函数自有 warnings 通道：记一条
	// 判定失败、本轮跳过清理（节点重连对账时补扫），不走错路。
	nftMode, _, modeErr := h.tunnelUsesNftables(tunnelID)
	if modeErr != nil {
		return []string{fmt.Sprintf("隧道 %d 入口节点变更后清理旧节点转发服务失败：读取隧道模式出错（%v），本轮跳过清理，残留服务将在节点重连对账时清除", tunnelID, batchFailureErr(modeErr))}
	}

	var warnings []string
	for i := range forwards {
		f := &forwards[i]
		if f == nil {
			continue
		}
		for _, nodeID := range removedNodeIDs {
			if nftMode {
				// S-06: nftables 模式下，对旧节点做 reconcile（声明式同步会移除多余规则）
				// 若节点离线，reconcile 会返回错误：点名进回执
				// warnings（B4-03），重连后由对账补扫，不静默。
				if err := h.reconcileNftablesNodeByRequest(nodeID); err != nil {
					warnings = append(warnings, fmt.Sprintf("节点 %d 的 nftables 规则清理失败（%v），将在节点重连对账时补扫", nodeID, batchFailureErr(err)))
					continue
				}
			} else {
				// gost 模式：删除 service（离线错误由 S-04 机制在
				// 命令面处理）；realm 隧道走 Batch 变体的重渲染
				// 清理。失败点名进 warnings（B4-03）。
				if err := h.deleteForwardServicesOnNodeBatch(f, nodeID); err != nil {
					warnings = append(warnings, fmt.Sprintf("节点 %d 上转发 %d 的旧服务清理失败（%v），将在节点重连对账时补扫", nodeID, f.ID, batchFailureErr(err)))
				}
			}
		}
	}
	return warnings
}

// forwardPortConflictMessage 按统一四源谓词给出的占用来源措辞
// （L9 观察 2）：入站/链路段占用不得误报为「已被其他转发
// 占用」——归因错误会让排障找错对象。conflict 为 nil（来源不可知）
// 时退回不点名的「已被占用」。
func forwardPortConflictMessage(node *nodeRecord, port int, conflict *repo.ForwardPortConflict) string {
	if conflict != nil {
		name := strings.TrimSpace(conflict.Name)
		switch conflict.Source {
		case repo.PortSourceInbound:
			if name != "" {
				return fmt.Sprintf("节点 %s 端口 %d 已被入站 %s 占用", node.Name, port, name)
			}
			return fmt.Sprintf("节点 %s 端口 %d 已被入站占用", node.Name, port)
		case repo.PortSourceChain:
			if name != "" {
				return fmt.Sprintf("节点 %s 端口 %d 已被隧道 %s 的链路段占用", node.Name, port, name)
			}
			return fmt.Sprintf("节点 %s 端口 %d 已被隧道链路段占用", node.Name, port)
		case repo.PortSourceCompanion:
			return fmt.Sprintf("节点 %s 端口 %d 已被伴生 Clash API 占用", node.Name, port)
		}
	}
	return fmt.Sprintf("节点 %s 端口 %d 已被其他转发占用", node.Name, port)
}

func (h *Handler) validateForwardPortAvailabilityTx(tx *gorm.DB, node *nodeRecord, port int, currentForwardID int64) error {
	if h == nil || h.repo == nil || tx == nil || node == nil || port <= 0 {
		return nil
	}
	conflict, err := h.repo.FindOtherForwardOnNodePortTx(tx, node.ID, port, currentForwardID)
	if err != nil {
		// R2-F4-01：仓储直通，标记后由调用方守卫泛化。
		return markRepoError(err)
	}
	if conflict == nil {
		return nil
	}
	if conflict.Source == repo.PortSourceForward && conflict.Status == model.ForwardStatusPendingDelete {
		return fmt.Errorf("节点 %s 端口 %d 正等待节点清理（转发 %s），请稍后重试或联系管理员",
			node.Name, port, conflict.Name)
	}
	return errors.New(forwardPortConflictMessage(node, port, conflict))
}

func (h *Handler) validateTunnelEntryPortConflictsForNewEntriesTx(tx *gorm.DB, tunnelID int64, oldEntryNodeIDs, newEntryNodeIDs []int64) error {
	if h == nil || h.repo == nil || tx == nil || tunnelID <= 0 {
		return nil
	}

	addedNodeIDs := diffInt64s(newEntryNodeIDs, oldEntryNodeIDs)
	if len(addedNodeIDs) == 0 {
		return nil
	}

	forwards, err := h.repo.ListForwardsByTunnelTx(tx, tunnelID)
	if err != nil {
		// R2-F4-01：仓储直通，标记后由调用方守卫泛化。
		return markRepoError(err)
	}
	if len(forwards) == 0 {
		return nil
	}

	for i := range forwards {
		f := &forwards[i]
		if f == nil {
			continue
		}
		oldPorts, portsErr := h.repo.ListForwardPortsTx(tx, f.ID)
		if portsErr != nil {
			// R2-F4-01：仓储直通，标记后由调用方守卫泛化。
			return markRepoError(portsErr)
		}
		port := pickForwardPortFromRecords(oldPorts)
		if port <= 0 {
			continue
		}

		for _, nodeID := range addedNodeIDs {
			node, nodeErr := h.repo.GetNodeRecordTx(tx, nodeID)
			if nodeErr != nil {
				// R2-F4-01：仓储直通，标记后由调用方守卫泛化。
				return markRepoError(nodeErr)
			}

			if err := h.validateForwardPortAvailabilityTx(tx, node, port, f.ID); err != nil {
				return fmt.Errorf("转发 %s 入口端口冲突: %w", f.Name, err)
			}
		}
	}

	return nil
}

// syncTunnelForwardsEntryPorts re-syncs the tunnel's forwards onto the
// (new) entry node set after a tunnel update commits. It returns one
// warning per forward whose sync failed (R8-019): the caller folds them
// into the update receipt so a "saved" response never silently hides a
// forward that has no listener on the new entry set — the same
// non-silent rule the other post-commit steps in tunnelUpdate follow.
func (h *Handler) syncTunnelForwardsEntryPorts(tunnelID int64, entryNodeIDs []int64) []string {
	if h == nil || h.repo == nil || tunnelID <= 0 {
		return nil
	}
	entryNodeIDs = uniqueInt64s(entryNodeIDs)
	if len(entryNodeIDs) == 0 {
		return nil
	}

	forwards, err := h.listForwardsByTunnel(tunnelID)
	if err != nil {
		log.Printf("sync tunnel forwards entry ports failed tunnel_id=%d stage=list forwards err=%v", tunnelID, err)
		return []string{fmt.Sprintf("隧道名下转发入口端口同步失败：%v", batchFailureErr(err))}
	}
	if len(forwards) == 0 {
		return nil
	}
	var warnings []string

	allowInIP := len(entryNodeIDs) == 1
	for i := range forwards {
		f := &forwards[i]
		if f == nil {
			continue
		}
		oldPorts, err := h.listForwardPorts(f.ID)
		if err != nil {
			warnings = append(warnings, fmt.Sprintf("转发 %s 入口端口同步失败：%v", f.Name, batchFailureErr(err)))
			continue
		}
		referencePort := pickForwardPortFromRecords(oldPorts)
		if referencePort <= 0 {
			continue
		}

		// Build a map of existing node → port/inIP from old records.
		oldPortByNode := make(map[int64]forwardPortRecord)
		for _, fp := range oldPorts {
			if fp.NodeID > 0 {
				oldPortByNode[fp.NodeID] = fp
			}
		}

		entries := make([]forwardPortReplaceEntry, 0, len(entryNodeIDs))
		for _, nid := range entryNodeIDs {
			if existing, ok := oldPortByNode[nid]; ok && existing.Port > 0 {
				// Existing entry node: keep its current port.
				inIP := existing.InIP
				if !allowInIP {
					inIP = ""
				}
				entries = append(entries, forwardPortReplaceEntry{NodeID: nid, Port: existing.Port, InIP: inIP})
				continue
			}

			// New entry node: try to follow the reference port.
			port := h.resolvePortForNewEntryNode(nid, referencePort, f.ID)
			inIP := ""
			if allowInIP {
				// For single-entry tunnels, try to preserve inIP from old records.
				for _, fp := range oldPorts {
					if strings.TrimSpace(fp.InIP) != "" {
						inIP = fp.InIP
						break
					}
				}
			}
			entries = append(entries, forwardPortReplaceEntry{NodeID: nid, Port: port, InIP: inIP})
		}
		// B4/F-133: 此前 `_ =` 吞掉 ReplaceForwardPorts 的错误——新入口
		// 选口在锁外（resolvePortForNewEntryNode 仅建议性预检），与并发
		// 分配撞口时替换静默失败、转发留在旧入口集合上无人知晓。现在
		// ReplaceForwardPorts 已在自身锁内三表复检（F-013），失败必须
		// 留痕：记录 tunnel/forward 以便排查（本函数是提交后同步，无
		// 法再回滚隧道更新，但绝不静默）。
		// R8-019：留痕之外还要让管理员在更新回执里看见——日志加返回值
		// warnings 双通道（回执组装见 tunnelUpdate 的
		// entryPortSyncWarnings），「成功回执 ≠ 已同步」就此消除。
		if err := h.repo.ReplaceForwardPorts(f.ID, entries); err != nil {
			if !errors.Is(err, repo.ErrPortInUse) {
				err = markRepoError(err)
			}
			log.Printf("sync tunnel forwards entry ports failed tunnel_id=%d forward_id=%d err=%v", tunnelID, f.ID, err)
			warnings = append(warnings, fmt.Sprintf("转发 %s 入口端口同步失败：%v", f.Name, batchFailureErr(err)))
		}
	}
	return warnings
}

// resolvePortForNewEntryNode determines the port for a forward on a newly added
// entry node. It tries to reuse referencePort (from existing entries); if that
// port is out of range or already occupied, it picks a random available port
// for this specific node.
func (h *Handler) resolvePortForNewEntryNode(nodeID int64, referencePort int, forwardID int64) int {
	node, err := h.getNodeRecord(nodeID)
	if err != nil {
		return referencePort
	}

	// Check if referencePort is within the node's allowed range.
	if validateLocalNodePort(node, referencePort) == nil {
		// In range — check availability.
		occupied, occErr := h.repo.HasOtherForwardOnNodePort(nodeID, referencePort, forwardID)
		if occErr == nil && !occupied {
			return referencePort
		}
	}

	// referencePort doesn't work for this node; pick a random one.
	newPort := h.pickRandomPortForNode(nodeID)
	if newPort > 0 {
		return newPort
	}
	// F-074 变体：无随机可用端口时仍提交 referencePort 由下游
	// ReplaceForwardPorts 的锁内权威复检裁决（F-013/F-133 已保证失败
	// 留痕），但回退本身必须显式记日志，不再静默——referencePort 是
	// 该转发既有条目的真实端口（非虚构值），与 pickTunnelPort 此前
	// 编造 10000 的情形不同，故只记日志、不改提交语义。
	log.Printf("resolvePortForNewEntryNode: no random port available node_id=%d forward_id=%d, falling back to reference port %d for authoritative recheck", nodeID, forwardID, referencePort)
	return referencePort
}

// pickRandomPortForNode picks a random available port from a single node's
// port range, excluding ports already occupied by other forwards or chains.
func (h *Handler) pickRandomPortForNode(nodeID int64) int {
	portRange, err := h.repo.GetNodePortRange(nodeID)
	if err != nil {
		return 0
	}
	if portRange == "" {
		portRange = "1000-65535"
	}

	nodePorts, err := parsePorts(portRange)
	if err != nil || len(nodePorts) == 0 {
		return 0
	}

	used, err := h.getUsedPorts(nodeID)
	if err != nil {
		return 0
	}

	var available []int
	for _, p := range nodePorts {
		if !used[p] {
			available = append(available, p)
		}
	}

	if len(available) == 0 {
		return 0
	}

	idx, _ := rand.Int(rand.Reader, big.NewInt(int64(len(available))))
	return available[idx.Int64()]
}

// 隧道删除的两种回执口径（B06-003 口径登记，勿再当不一致立案）：
//   - 单删（本函数 tunnel/delete）：对不存在的隧道返回 code=0 幂等
//     成功——这是 X-P3-28 的既定语义（单删清单 user/forward/inbound/
//     subscription + 对齐原点 node/tunnel/speedLimit 一律如此，由
//     TestR1B8_XP328 锁定），目的是重复删除/删后重试不报错。
//   - 复合操作（delete-with-forwards、delete-preview、
//     batch-delete、batch-delete-preview）：逐条给出存在性回执
//     （不存在即报错或计入 failures），因为这类请求携带迁移/预览
//     等附加语义，调用方需要逐条对账。
//
// 两者并存是有意设计：单删只承诺「删完即无此隧道」，复合操作承诺
// 「逐条可对账」。用户侧说明见 doc/guide/relay.md「删除隧道与节点
// 离线时的语义」。
func (h *Handler) tunnelDelete(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		response.WriteJSON(w, response.ErrDefault("请求失败"))
		return
	}
	id := idFromBody(r, w)
	if id <= 0 {
		return
	}
	// O3-001：删除前收集受影响的入站 ID（隧道删除会级联删除 NodeInboundRelay）。
	// 参考中转删除时的 h.refreshInboundWhitelist(rel.InboundID) 调用。
	// F-002：收集必须在转发数据面清理之前（清理会删转发行）。
	affectedInboundIDs := h.inboundIDsForTunnel(id)
	// F-002：先逐条清理名下转发的数据面（gost DeleteService / nft
	// pending 台账），清理未完成则中止删隧道，避免孤儿监听脱离计数。
	deletedForwards, err := h.cleanupTunnelForwardsDataPlane(id)
	if err != nil {
		// R5X-004(a)：清理逐条落库、中止时已有转发/relay 实际删除——
		// 失败返回前以删前收集集按现行 DB 补刷一次白名单（幂等），
		// 否则回执称「未删除」而已删转发的拨号地址无限驻留 allow。
		// T-001：补偿刷新失败时回执须点名。
		refreshNote := ""
		if failed, pending := h.refreshInboundWhitelists(affectedInboundIDs); len(failed) > 0 || len(pending) > 0 {
			refreshNote = strings.Join(whitelistRefreshNotes(failed, pending), "；")
		}
		// R2-A01：披露错原样回执（TestR19F01 三格），原错只进日志；其余失败才泛化（T-001 note 随两支一并点名）。
		respondForwardDeleteDisclosureErrorWithNote(w, "tunnelDelete", id, err, refreshNote)
		return
	}
	var runtimeCleanupWarnings []string
	if err := h.cleanupTunnelRuntime(id); err != nil {
		runtimeCleanupWarnings = append(runtimeCleanupWarnings, "隧道运行时清理未确认: "+err.Error())
	}
	outcome, err := h.deleteTunnelByIDWithOutcome(id)
	if err != nil {
		// R5X-004(a)：转发已全删、删隧道行失败时同理补刷。
		// R19-X-01：注释自认「转发已全删」却只补刷白名单、不披露——
		// 此处补披露已删转发数与标识（deleted 清单为准），已删项
		// 不回滚。
		// T-001：补偿刷新失败时回执须点名。
		refreshNote := ""
		if failed, pending := h.refreshInboundWhitelists(affectedInboundIDs); len(failed) > 0 || len(pending) > 0 {
			refreshNote = "；" + strings.Join(whitelistRefreshNotes(failed, pending), "；")
		}
		// 原错只进日志（仓储原文不回执），披露汇总＋记录保留说明＋T-001 note 组成回执。
		log.Printf("tunnelDelete: delete tunnel row failed tunnel_id=%d err=%v", id, err)
		response.WriteJSON(w, response.Err(-2, fmt.Sprintf("隧道删除失败：%s；隧道记录仍保留%s", h.formatTunnelDeleteFailureSummary(id, deletedForwards), refreshNote)))
		return
	}
	// O3-001：删除后刷新受影响入站的白名单。
	// T-001：刷新失败进回执 warning——删除本身已落库成功，但内核
	// 仍按旧名单放行。
	var refreshFailed, refreshPending []int64
	for _, inboundID := range affectedInboundIDs {
		if err := h.refreshInboundWhitelist(inboundID); err != nil {
			if errors.Is(err, errApplyConfirmPending) {
				refreshPending = append(refreshPending, inboundID)
				continue
			}
			refreshFailed = append(refreshFailed, inboundID)
		}
	}
	warnings := append(runtimeCleanupWarnings, whitelistRefreshNotes(refreshFailed, refreshPending)...)
	// EF-R9-NEW-01：删隧道后 realm 入口离线跳过进
	// outcome.RuntimeWarnings，此前本回执未合并该通道，警告到不了用户。
	if outcome != nil {
		warnings = append(warnings, outcome.RuntimeWarnings...)
	}
	var data map[string]interface{}
	if outcome != nil && (len(outcome.FinalizedPendingForwardIDs) > 0 || len(outcome.RetainedPendingForwardIDs) > 0) {
		data = map[string]interface{}{"pendingDeleteFinalizedCount": len(outcome.FinalizedPendingForwardIDs), "pendingDeleteFinalizedIds": outcome.FinalizedPendingForwardIDs, "pendingDeleteRetainedCount": len(outcome.RetainedPendingForwardIDs), "pendingDeleteRetainedIds": outcome.RetainedPendingForwardIDs}
	}
	if len(warnings) > 0 {
		response.WriteJSON(w, response.OKWithWarning(data, strings.Join(warnings, "；")))
		return
	}
	response.WriteJSON(w, response.OK(data))
}

func (h *Handler) tunnelDiagnose(w http.ResponseWriter, r *http.Request) {
	// R8-T-05: outer write layer rises to ~150s; the 120s request
	// ctx below stays the designed work cap.
	extendWriteDeadline(w, diagnosisWriteDeadline)
	if r.Method != http.MethodPost {
		response.WriteJSON(w, response.ErrDefault("请求失败"))
		return
	}
	id := asInt64FromBodyKey(r, w, "tunnelId")
	if id <= 0 {
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), diagnosisRequestTimeout)
	defer cancel()
	result, err := h.diagnoseTunnelRuntime(ctx, id)
	if err != nil {
		if strings.Contains(err.Error(), "不存在") {
			response.WriteJSON(w, response.ErrDefault("隧道不存在"))
			return
		}
		// EF-NEW-12：配置不完整改走哨兵判型（生产处见
		// prepareTunnelDiagnosis / prepareForwardDiagnosis）。
		// 与上一分支不同：上一分支（"不存在"，EF-NEW-09 项）
		// 不属本 lane，维持原样。
		if errors.Is(err, errTunnelConfigIncomplete) {
			response.WriteJSON(w, response.ErrDefault("隧道配置不完整"))
			return
		}
		respondInternalError(w, "tunnelDiagnose", err)
		return
	}
	response.WriteJSON(w, response.OK(result))
}

func (h *Handler) tunnelUpdateOrder(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		response.WriteJSON(w, response.ErrDefault("请求失败"))
		return
	}
	var req struct {
		Tunnels []struct {
			ID  int64 `json:"id"`
			Inx int   `json:"inx"`
		} `json:"tunnels"`
	}
	if err := decodeJSON(r.Body, &req); err != nil {
		response.WriteJSON(w, response.ErrDefault("请求参数错误"))
		return
	}
	// C1-04：逐条 UPDATE＋逐条回执的批量面，条目数同口径计数帽
	// （见 maxBatchIDs；本面不去重，按提交条数计）。
	if !checkBatchIDsCap(w, len(req.Tunnels)) {
		return
	}
	// B06-004：逐条回执（batchOperationResult 口径，与 tunnel
	// batch-delete 一致）——不存在的 id（0 行更新）与真实 DB 错误
	// 计入 failures，不再无条件报全成功。repo.UpdateTunnelOrder 已
	// 改为返回受影响行数与错误，返回值不得丢弃。
	success := 0
	fail := 0
	failures := make([]batchFailureDetail, 0)
	now := time.Now().UnixMilli()
	for _, t := range req.Tunnels {
		rows, err := h.repo.UpdateTunnelOrder(t.ID, t.Inx, now)
		if err != nil {
			fail++
			name, _ := h.repo.GetTunnelName(t.ID)
			// F2-X-NEW-01：UpdateTunnelOrder 返回未标记的 gorm 原错，
			// 先 markRepoError 再进批量 Reason（与 nodeUpdateOrder
			// :3252 同款）；裸 err 会把仓储原文送进回执。
			failures = appendBatchFailure(failures, t.ID, name, batchFailureErr(markRepoError(err)))
			continue
		}
		if rows == 0 {
			fail++
			failures = appendBatchFailureReason(failures, t.ID, "", "隧道不存在")
			continue
		}
		success++
	}
	response.WriteJSON(w, response.OK(batchOperationResult{SuccessCount: success, FailCount: fail, Failures: failures}))
}

func (h *Handler) tunnelBatchDelete(w http.ResponseWriter, r *http.Request) {
	ids := idsFromBody(r, w)
	if ids == nil {
		return
	}
	// O3-003：批量删除同样收集受影响的入站 ID（与 tunnelDelete 的 O3-001 同逻辑），
	// 删除完成后统一刷新白名单，避免残留已删中转机 IP。
	seenInbound := make(map[int64]struct{})
	for _, id := range ids {
		for _, inboundID := range h.inboundIDsForTunnel(id) {
			seenInbound[inboundID] = struct{}{}
		}
	}
	var runtimeCleanupWarnings []string
	success := 0
	fail := 0
	failures := make([]batchFailureDetail, 0)
	// FIX-CASCADE（E1-01）：墓碑终局/保留计数随批量回执聚合点名。
	pendingFinalizedTotal, pendingRetainedTotal := 0, 0
	for _, id := range ids {
		tunnelName, _ := h.repo.GetTunnelName(id)
		if _, err := h.getTunnelRecord(id); err != nil {
			fail++
			failures = appendBatchFailure(failures, id, tunnelName, err)
			continue
		}
		// F-002：与单条删隧道同一口径，先清名下转发的数据面。
		deletedForwards, err := h.cleanupTunnelForwardsDataPlane(id)
		if err != nil {
			fail++
			// F2-X-NEW-01：ListForwardsByTunnel 仓储错已在
			// cleanupTunnelForwardsDataPlane 源头标记，本处只套
			// batchFailureErr；转发清理披露错（forwardDeleteDisclosureError）
			// 须原样透传（R19-X-01），故不在此 markRepoError。
			failures = appendBatchFailure(failures, id, tunnelName, batchFailureErr(err))
			continue
		}
		if err := h.cleanupTunnelRuntime(id); err != nil {
			runtimeCleanupWarnings = append(runtimeCleanupWarnings, fmt.Sprintf("隧道 %d 运行时清理未确认: %v", id, err))
		}
		outcome, err := h.deleteTunnelByIDWithOutcome(id)
		if err != nil {
			// R19-X-01：与单删同型——转发已删、删隧道行失败时失败
			// 明细须披露已删转发数与标识（deleted 清单为准），
			// 已删项不回滚。
			// F2-X-NEW-01：%w 内层先 markRepoError + batchFailureErr
			// 泛化仓储原文（DeleteTunnelCascadeWithOutcome 返回未标记
			// 的 gorm 原错），外层包装保留已删转发披露；裸 %w 会把
			// 原文送进回执。
			fail++
			failures = appendBatchFailure(failures, id, tunnelName, fmt.Errorf("隧道删除失败：%w；%s；隧道记录仍保留", batchFailureErr(markRepoError(err)), h.formatTunnelDeleteFailureSummary(id, deletedForwards)))
		} else {
			success++
			if outcome != nil {
				pendingFinalizedTotal += len(outcome.FinalizedPendingForwardIDs)
				pendingRetainedTotal += len(outcome.RetainedPendingForwardIDs)
				// EF-R9-NEW-01：删隧道后 realm 入口离线跳过进
				// outcome.RuntimeWarnings，随批量回执 warnings 点名。
				runtimeCleanupWarnings = append(runtimeCleanupWarnings, outcome.RuntimeWarnings...)
			}
		}
	}
	// O3-003：删除后刷新所有受影响入站的白名单。
	// T-001：刷新失败进批量回执 warnings——删除本身已落库成功，
	// 但内核仍按旧名单放行。
	var refreshFailed, refreshPending []int64
	for inboundID := range seenInbound {
		if err := h.refreshInboundWhitelist(inboundID); err != nil {
			if errors.Is(err, errApplyConfirmPending) {
				refreshPending = append(refreshPending, inboundID)
				continue
			}
			refreshFailed = append(refreshFailed, inboundID)
		}
	}
	batchWarnings := append([]string{}, runtimeCleanupWarnings...)
	batchWarnings = append(batchWarnings, whitelistRefreshNotes(refreshFailed, refreshPending)...)
	response.WriteJSON(w, response.OK(batchOperationResult{SuccessCount: success, FailCount: fail, Failures: failures, PendingDeleteFinalizedCount: pendingFinalizedTotal, PendingDeleteRetainedCount: pendingRetainedTotal, Warnings: batchWarnings}))
}

func (h *Handler) reconstructTunnelState(tunnelID int64) (*tunnelCreateState, error) {
	tunnel, err := h.getTunnelRecord(tunnelID)
	if err != nil {
		return nil, err
	}

	chainRows, err := h.listChainNodesForTunnel(tunnelID)
	if err != nil {
		return nil, err
	}

	ipPreference := h.repo.GetTunnelIPPreference(tunnelID)

	state := &tunnelCreateState{
		TunnelID:     tunnelID,
		Type:         tunnel.Type,
		IPPreference: ipPreference,
		InNodes:      make([]tunnelRuntimeNode, 0),
		ChainHops:    make([][]tunnelRuntimeNode, 0),
		OutNodes:     make([]tunnelRuntimeNode, 0),
		Nodes:        make(map[int64]*nodeRecord),
		NodeIDList:   make([]int64, 0),
	}

	inNodes, chainHops, outNodes := splitChainNodeGroups(chainRows)

	for _, r := range inNodes {
		state.InNodes = append(state.InNodes, tunnelRuntimeNode{
			NodeID:    r.NodeID,
			Protocol:  r.Protocol,
			Strategy:  r.Strategy,
			ChainType: 1,
		})
		state.NodeIDList = append(state.NodeIDList, r.NodeID)
	}

	for _, r := range outNodes {
		state.OutNodes = append(state.OutNodes, tunnelRuntimeNode{
			NodeID:    r.NodeID,
			Protocol:  r.Protocol,
			Strategy:  r.Strategy,
			ChainType: 3,
			Port:      r.Port,
			ConnectIP: r.ConnectIP,
		})
		state.NodeIDList = append(state.NodeIDList, r.NodeID)
	}

	for _, hop := range chainHops {
		stateHop := make([]tunnelRuntimeNode, 0)
		for _, r := range hop {
			stateHop = append(stateHop, tunnelRuntimeNode{
				NodeID:    r.NodeID,
				Protocol:  r.Protocol,
				Strategy:  r.Strategy,
				ChainType: 2,
				Inx:       int(r.Inx),
				Port:      r.Port,
				ConnectIP: r.ConnectIP,
			})
			state.NodeIDList = append(state.NodeIDList, r.NodeID)
		}
		state.ChainHops = append(state.ChainHops, stateHop)
	}

	seen := make(map[int64]struct{})
	for _, id := range state.NodeIDList {
		if _, ok := seen[id]; ok {
			continue
		}
		seen[id] = struct{}{}
		node, err := h.getNodeRecord(id)
		if err != nil {
			return nil, err
		}
		state.Nodes[id] = node
	}

	return state, nil
}

// redeployTunnelAndForwards re-pushes a tunnel's runtime and its
// forwards, returning the TLS legacy warnings of the apply
// (R18-R3-F1-03): a type-2 TLS tunnel whose never-issued nodes
// stayed offline (or on an old agent) is built unverified — the
// caller surfaces the warnings in its receipt when it has one,
// and the background callers rely on the per-node log line +
// queued repush from scheduleTunnelTLSLegacyRetry.
//
// The second return is the typed offline-skip set (EF-NEW-02):
// entry nodes skipped because they were offline/unreachable, from
// the tunnel apply and from every forward sync. A nil error with a
// non-empty skip set is NOT a successful redeploy — the config did
// not land on those nodes, so callers must not run success-path
// cleanup (stale-limiter sweep, orphan-flag clear) or clear the
// retry queue for them. Skips are returned alongside errors too,
// so a caller on the error path sees the skips that already happened.
func (h *Handler) redeployTunnelAndForwards(tunnelID int64) ([]string, []int64, error) {
	tunnel, err := h.getTunnelRecord(tunnelID)
	if err != nil {
		return nil, nil, err
	}

	var tlsWarnings []string
	var skippedOfflineNodeIDs []int64
	if tunnel.Type == 2 {
		state, err := h.reconstructTunnelState(tunnelID)
		if err != nil {
			return nil, nil, err
		}
		if err := validateTunnelRuntimeBeforeApply(state); err != nil {
			return nil, nil, err
		}
		if err := h.cleanupTunnelRuntime(tunnelID); err != nil {
			tlsWarnings = append(tlsWarnings, "隧道运行时清理未确认: "+err.Error())
		}
		_, _, applyErr := h.applyTunnelRuntime(state)
		// R18-B4-01：后台重推无回执可警告——跳过的节点只记日志
		// 并排期重试（handleTunnelRuntimeSkipped 内处理），不得静默。
		_ = h.handleTunnelRuntimeSkipped(state)
		// EF-NEW-02：apply 内跳过的节点同样进类型化跳过集——
		// 即使 apply 硬失败，调用方也能看到哪些节点未送达。
		for _, s := range state.SkippedNodes {
			skippedOfflineNodeIDs = appendSkippedOfflineNodeID(skippedOfflineNodeIDs, s.NodeID)
		}
		if applyErr != nil {
			return tlsWarnings, skippedOfflineNodeIDs, applyErr
		}
		// R18-R3-F1-03: the apply recorded the never-issued
		// nodes that stayed legacy — hand their warnings to the
		// caller (the batch receipt) and log + queue a repush
		// per node for the receipt-less callers.
		tlsWarnings = append(tlsWarnings, h.tunnelTLSLegacyWarnings(state)...)
		h.scheduleTunnelTLSLegacyRetry(state)
	}

	forwards, err := h.listForwardsByTunnel(tunnelID)
	if err != nil {
		return tlsWarnings, skippedOfflineNodeIDs, err
	}
	for i := range forwards {
		// EF-NEW-02：转发循环改走带跳过集的同步——旧薄封装
		// syncForwardServices 会把“离线跳过、nil 错误”读作成功，
		// 进而误清孤儿标记、误跑失势 limiter 清理、误清重试排队。
		// 同步警告一并上行（批量回执的 pending 警告即取自此处）。
		fwdWarnings, fwdSkipped, err := h.syncForwardServicesWithWarnings(&forwards[i], "UpdateService", true)
		tlsWarnings = append(tlsWarnings, fwdWarnings...)
		for _, nodeID := range fwdSkipped {
			skippedOfflineNodeIDs = appendSkippedOfflineNodeID(skippedOfflineNodeIDs, nodeID)
		}
		if err != nil {
			return tlsWarnings, skippedOfflineNodeIDs, err
		}
	}

	// R18-B7-01：重部署成功即证明入口节点已恢复（入口门现为
	// fail-closed），该隧道的联邦移除待办标记随之清除。
	// EF-NEW-02：只有零跳过才是真成功——任一入口被跳过时配置
	// 未完全落地，不得清标记，否则联邦移除待办永久丢失。
	if len(skippedOfflineNodeIDs) == 0 {
		h.clearOrphanTunnelFlag(tunnelID)
	}
	return tlsWarnings, skippedOfflineNodeIDs, nil
}

// scheduleTunnelTLSLegacyRetry (R18-R3-F1-03) records the TLS
// legacy nodes of a redeploy that built an unverified chain: one
// log line per node naming it (the receipt-less background callers
// have no other record) and one queued repush per node through the
// local-runtime retry carrier, so the segments flip to verified
// when the node is back online or upgraded — the same carrier the
// skipped-node path uses (handleTunnelRuntimeSkipped), with the
// same backoff/exhaustion bounds (R18-F3-02).
func (h *Handler) scheduleTunnelTLSLegacyRetry(state *tunnelCreateState) {
	if h == nil || state == nil || len(state.TLSLegacyNodes) == 0 {
		return
	}
	for _, n := range state.TLSLegacyNodes {
		cause := strings.TrimSpace(n.Cause)
		if cause == "" {
			cause = "证书下发失败"
		}
		queued := h.scheduleNodeLocalRuntimeRetry(n.NodeID)
		log.Printf("tunnel-tls: 隧道 %d 以未验证方式建成，节点 %s（%s）已排期重推 retryQueued=%v，节点恢复在线或升级 agent 后重新部署即可转为验证", state.TunnelID, nodeDisplayName(state.Nodes[n.NodeID]), cause, queued)
	}
}

type batchFailureDetail struct {
	ID     int64  `json:"id"`
	Name   string `json:"name,omitempty"`
	Reason string `json:"reason"`
}

type batchOperationResult struct {
	SuccessCount int                  `json:"successCount"`
	FailCount    int                  `json:"failCount"`
	Failures     []batchFailureDetail `json:"failures,omitempty"`
	// R5-B3 D1-001 R4: 批量删除的逐条结果含“已转 pending”（节点不可达时）。
	PendingCount int                  `json:"pendingCount,omitempty"`
	Pending      []batchFailureDetail `json:"pending,omitempty"`
	// A4-002：批量同步路径的非致命告警（如 realm 限速不生效），与单条
	// create/update 的 data.warnings 同义；仅在非空时出现，向后兼容。
	Warnings []string `json:"warnings,omitempty"`
	// R2X-045：批量删节点打断的跨节点引用清单（与单删的
	// brokenReferrers 同名字段/同口径）；仅删节点批量入口填充。
	BrokenReferrers []string `json:"brokenReferrers,omitempty"`
	// L4-03：批量删节点的「唯一入口/出口」点名清单（与单删的
	// soleRoleWarnings 同名字段/同口径）；仅删节点批量入口填充。
	SoleRoleWarnings []string `json:"soleRoleWarnings,omitempty"`
	// 删节点连带卸载 agent 的聚合计数与告警（与单删的 uninstall /
	// uninstallWarnings 同口径）；仅批量删节点入口在请求带 uninstall
	// 时填充，omitempty 向后兼容。C4-G2 状态机后计数按登记状态
	// 分列（acked 已受理/issued 已登记待补发/failed 终局失败）；
	// 旧三字段（uninstalledCount 等）是受理即 done 的旧口径，已
	// 停用、不再填充。
	UninstalledCount          int      `json:"uninstalledCount,omitempty"`
	UninstallPendingCount     int      `json:"uninstallPendingCount,omitempty"`
	UninstallUnsupportedCount int      `json:"uninstallUnsupportedCount,omitempty"`
	UninstallAckedCount       int      `json:"uninstallAckedCount,omitempty"`
	UninstallIssuedCount      int      `json:"uninstallIssuedCount,omitempty"`
	UninstallFailedCount      int      `json:"uninstallFailedCount,omitempty"`
	UninstallWarnings         []string `json:"uninstallWarnings,omitempty"`
	// FIX-CASCADE（E1-11）：批量删节点时因失去最后一个入口端口而
	// 整行删除的 Forward 总数（与单删的 deletedForwardCount 同口
	// 径）；仅删节点批量入口填充。
	DeletedForwardCount int `json:"deletedForwardCount,omitempty"`
	// 删节点连带删除的隧道（用户 2026-11-30 决定：所选节点参与的
	// 全部隧道的并集，按 tunnel id 去重、升序；与单删的
	// deletedTunnels 同口径）；仅删节点批量入口填充。
	DeletedTunnels     []repo.DeletedTunnel `json:"deletedTunnels,omitempty"`
	DeletedTunnelCount int                  `json:"deletedTunnelCount,omitempty"`
	// FIX-CASCADE（E1-01）：批量删隧道时墓碑转发的终局/保留聚合
	// 计数（与单删的 pendingDeleteFinalizedCount 同口径）；仅删
	// 隧道批量入口填充。
	PendingDeleteFinalizedCount int `json:"pendingDeleteFinalizedCount,omitempty"`
	PendingDeleteRetainedCount  int `json:"pendingDeleteRetainedCount,omitempty"`
}

func appendBatchFailure(failures []batchFailureDetail, id int64, name string, err error) []batchFailureDetail {
	reason := normalizeBatchFailureReason(errString(batchFailureErr(err)))
	if reason == "" {
		reason = "未知错误"
	}
	return append(failures, batchFailureDetail{
		ID:     id,
		Name:   strings.TrimSpace(name),
		Reason: reason,
	})
}

func appendBatchFailureReason(failures []batchFailureDetail, id int64, name, reason string) []batchFailureDetail {
	normalized := normalizeBatchFailureReason(reason)
	if normalized == "" {
		normalized = "未知错误"
	}
	return append(failures, batchFailureDetail{
		ID:     id,
		Name:   strings.TrimSpace(name),
		Reason: normalized,
	})
}

func errString(err error) string {
	if err == nil {
		return ""
	}
	return err.Error()
}

func normalizeBatchFailureReason(reason string) string {
	trimmed := strings.TrimSpace(reason)
	if trimmed == "" {
		return ""
	}
	if strings.EqualFold(trimmed, errForwardNotFound.Error()) {
		return "转发不存在"
	}
	return trimmed
}

func (h *Handler) tunnelBatchRedeploy(w http.ResponseWriter, r *http.Request) {
	ids := idsFromBody(r, w)
	if ids == nil {
		return
	}
	success := 0
	fail := 0
	failures := make([]batchFailureDetail, 0)
	pending := 0
	pendingList := make([]batchFailureDetail, 0)
	warnings := make([]string, 0)
	for _, tunnelID := range ids {
		tunnel, tunnelErr := h.getTunnelRecord(tunnelID)
		tunnelName := ""
		if tunnelErr == nil && tunnel != nil {
			tunnelName, _ = h.repo.GetTunnelName(tunnelID)
		}
		if tunnelErr != nil {
			fail++
			failures = appendBatchFailure(failures, tunnelID, tunnelName, tunnelErr)
			continue
		}
		if nftMode, entryNodeIDs, modeErr := h.tunnelUsesNftables(tunnelID); modeErr != nil {
			fail++
			failures = appendBatchFailure(failures, tunnelID, tunnelName, modeErr)
			continue
		} else if nftMode {
			if len(entryNodeIDs) == 0 {
				fail++
				failures = appendBatchFailureReason(failures, tunnelID, tunnelName, "nftables 转发缺少入口节点")
				continue
			}
			// R35-FIX-F01：遗留/竞态混合态下记失败而不是 reconcile
			// 首节点后报成功（其余入口的服务不会被重推）。
			if err := h.rejectMixedNftForwardState(tunnelID, nftMode, entryNodeIDs); err != nil {
				fail++
				failures = appendBatchFailure(failures, tunnelID, tunnelName, err)
				continue
			}
			if reconcileErr := h.reconcileNftablesNodeByRequest(entryNodeIDs[0]); reconcileErr != nil {
				// EF-NEW-03/EF-NEW-04：nft 节点离线不是失败——
				// 计 pending + 警告 + 30 秒重试排期（自动
				// reconcile 兜底收敛），不再计入 fail。
				if isNodeUnreachableError(reconcileErr) {
					skipped := []int64{entryNodeIDs[0]}
					queued := h.scheduleSkippedNodeRetries(skipped)
					reason := h.skippedNodesPendingReason(skipped, queued)
					warnings = append(warnings, reason)
					pending++
					pendingList = append(pendingList, batchFailureDetail{ID: tunnelID, Name: tunnelName, Reason: reason})
					continue
				}
				fail++
				failures = appendBatchFailure(failures, tunnelID, tunnelName, reconcileErr)
				continue
			}
			success++
			continue
		}
		// R18-R3-F1-03: a redeploy that builds an unverified chain
		// (offline / old-agent nodes) still builds, and its TLS
		// legacy warnings ride the receipt instead of staying a
		// server-side log line. EF-NEW-03: the build counts as
		// pending, not success (below) — the offline nodes'
		// segments never landed.
		tlsWarnings, skipped, err := h.redeployTunnelAndForwards(tunnelID)
		if err != nil {
			fail++
			failures = appendBatchFailure(failures, tunnelID, tunnelName, err)
			continue
		}
		warnings = append(warnings, tlsWarnings...)
		if len(skipped) > 0 {
			// EF-NEW-03：离线跳过不计 success——计 pending +
			// 警告 + 30 秒重试排期。用户点的重推不得把“未送达”
			// 报成成功；在线超时同样无重连事件，全靠本排期收敛。
			queued := h.scheduleSkippedNodeRetries(skipped)
			reason := h.skippedNodesPendingReason(skipped, queued)
			warnings = append(warnings, reason)
			pending++
			pendingList = append(pendingList, batchFailureDetail{ID: tunnelID, Name: tunnelName, Reason: reason})
			continue
		}
		success++
	}
	response.WriteJSON(w, response.OK(batchOperationResult{SuccessCount: success, FailCount: fail, Failures: failures, Warnings: warnings, PendingCount: pending, Pending: pendingList}))
}

func (h *Handler) userTunnelAssign(w http.ResponseWriter, r *http.Request) {
	if !requirePost(w, r) {
		return
	}
	var req map[string]interface{}
	if err := decodeJSON(r.Body, &req); err != nil {
		response.WriteJSON(w, response.ErrDefault("请求参数错误"))
		return
	}
	if skipped, err := h.upsertUserTunnel(req); err != nil {
		// X-R4-NEW-01：回滚重推的离线跳过须进回执——DB 已回旧值、
		// 节点仍跑新配置，排期 30 秒重试；幻影 ID 路（skipped 为空）
		// 仍走原 respondPhantomIDError 口径。
		if len(skipped) > 0 {
			reason := h.skippedNodesPendingReason(skipped, h.scheduleSkippedNodeRetries(skipped))
			respondInternalErrorWithNote(w, "userTunnelAssign", err, reason)
			return
		}
		// R2-A01：幻影 ID 定型文案原样回（TestR2F401AdminRawErrorGeneralized），仓储故障才泛化。
		respondPhantomIDError(w, "userTunnelAssign", err)
		return
	} else if len(skipped) > 0 {
		// X-R4-NEW-01：离线跳过不是静默成功——回执标 pending 并
		// 排期 30 秒重试（appendSkippedPendingWarning）。
		response.WriteJSON(w, response.OK(map[string]interface{}{"warnings": h.appendSkippedPendingWarning(nil, skipped)}))
		return
	}
	response.WriteJSON(w, response.OKEmpty())
}

func (h *Handler) userTunnelBatchAssign(w http.ResponseWriter, r *http.Request) {
	if !requirePost(w, r) {
		return
	}
	var req struct {
		UserID  int64 `json:"userId"`
		Tunnels []struct {
			TunnelID int64  `json:"tunnelId"`
			SpeedID  *int64 `json:"speedId"`
		} `json:"tunnels"`
	}
	if err := decodeJSON(r.Body, &req); err != nil || req.UserID <= 0 {
		response.WriteJSON(w, response.ErrDefault("请求参数错误"))
		return
	}
	// R10-08：本面逐条 upsert＋逐条同步（与 idsFromBody 族同为逐条
	// 工作面），条目数同口径计数帽（见 maxBatchIDs；本面不去重，
	// 按提交条数计）。
	if !checkBatchIDsCap(w, len(req.Tunnels)) {
		return
	}
	// X-P3-22：整批单事务（对齐 SetUserSubscriptions 模式）——任一条目
	// DB 失败整批回滚，不再逐条顺序提交留下半批生效。数据面同步在提交后
	// 逐条执行；同步失败时整批按 upsertUserTunnel 的补偿语义回滚 DB 变更
	//（contract: limiter dispatch 失败须回滚），再尽力把恢复后的配置重下发。
	tx := h.repo.BeginTx()
	if tx == nil || tx.Error != nil {
		response.WriteJSON(w, response.Err(-2, "database unavailable"))
		return
	}
	defer func() { tx.Rollback() }()
	outcomes := make([]*userTunnelUpsertOutcome, 0, len(req.Tunnels))
	for _, t := range req.Tunnels {
		m := map[string]interface{}{"userId": req.UserID, "tunnelId": t.TunnelID}
		if t.SpeedID != nil {
			m["speedId"] = *t.SpeedID
		}
		outcome, err := h.upsertUserTunnelDB(tx, m)
		if err != nil {
			// R2-A01：与 userTunnelAssign 同口径——幻影 ID 定型文案原样回，仓储故障才泛化。
			respondPhantomIDError(w, "userTunnelBatchAssign", err)
			return
		}
		outcomes = append(outcomes, outcome)
	}
	if err := tx.Commit().Error; err != nil {
		respondInternalError(w, "userTunnelBatchAssign commit", err)
		return
	}
	// X-R4-NEW-01：跳过集逐条收敛——离线跳过须在回执标 pending +
	// 排期 30 秒重试，不得报干净成功；LB-01 失势清理须把跳过节点
	// 排除在外（其转发仍跑旧配置，删 limiter 会直接断速）。
	var batchSkipped []int64
	for _, outcome := range outcomes {
		skipped, err := h.syncUserTunnelForwards(outcome.userID, outcome.tunnelID)
		batchSkipped = uniqueInt64s(append(batchSkipped, skipped...))
		if err != nil {
			// R2-F4-01：回滚错误是仓储原文——任一回滚失败即泛
			// 化回执、详情进日志；回滚成功时同步错误再按混合
			// 口径判（仓储直通泛化、分发失败留原原因文案）。
			var rollbackErrs []error
			for i := len(outcomes) - 1; i >= 0; i-- {
				if rbErr := h.rollbackUserTunnelUpsert(outcomes[i]); rbErr != nil {
					rollbackErrs = append(rollbackErrs, rbErr)
				}
			}
			for _, o := range outcomes {
				repushSkipped, _ := h.syncUserTunnelForwards(o.userID, o.tunnelID)
				batchSkipped = uniqueInt64s(append(batchSkipped, repushSkipped...))
			}
			// X-R4-NEW-01：回滚重推的跳过节点同样排期重试，
			// pending 行折进错误回执。
			pendingSuffix := ""
			if len(batchSkipped) > 0 {
				pendingSuffix = "；" + h.skippedNodesPendingReason(batchSkipped, h.scheduleSkippedNodeRetries(batchSkipped))
			}
			if len(rollbackErrs) > 0 {
				log.Printf("userTunnelBatchAssign: sync failed and rollback failed user_id=%d err=%v rollback=%v", req.UserID, err, rollbackErrs)
				response.WriteJSON(w, response.Err(-2, "下发失败且回滚失败，请检查面板日志"+pendingSuffix))
				return
			}
			if respondInternalIfRepoError(w, "userTunnelBatchAssign sync", err) {
				return
			}
			response.WriteJSON(w, response.Err(-2, fmt.Sprintf("下发失败，已回滚: %v", err)+pendingSuffix))
			return
		}
	}
	// LB-01：整批同步成功后逐条清失势的旧回退规则条目（口径同单条
	// 路径；回滚分支已在上方返回，不会走到这里）。
	for _, outcome := range outcomes {
		h.deleteStaleUserTunnelLimiter(outcome.userID, outcome.tunnelID, outcome.prevSpeedID, batchSkipped...)
	}
	if len(batchSkipped) > 0 {
		response.WriteJSON(w, response.OK(map[string]interface{}{"warnings": h.appendSkippedPendingWarning(nil, batchSkipped)}))
		return
	}
	response.WriteJSON(w, response.OKEmpty())
}

func (h *Handler) userTunnelRemove(w http.ResponseWriter, r *http.Request) {
	id := idFromBody(r, w)
	if id <= 0 {
		return
	}
	userID, tunnelID, lookupErr := h.repo.GetUserTunnelUserAndTunnel(id)
	if lookupErr != nil {
		// R2X-048（V-12 口径）：删除不存在的授权行幂等成功——repo 已把
		// 未找到归一为 sql.ErrNoRows；其余 lookup 错误是仓储原文，
		// R2-F4-01 泛化回执、详情进日志。
		if errors.Is(lookupErr, sql.ErrNoRows) {
			response.WriteJSON(w, response.OKEmpty())
			return
		}
		respondInternalError(w, "userTunnelRemove lookup", lookupErr)
		return
	}
	// T-001：转发清理后白名单刷新失败进回执 warning——授权已撤，
	// 但内核仍按旧名单放行。
	refreshFailed, refreshPending, cleanupWarnings, cleanupErr := h.cleanupForwardsForUserTunnelWithWarnings(userID, tunnelID)
	if cleanupErr != nil {
		respondInternalErrorWithNote(w, "userTunnelRemove cleanup", cleanupErr, "转发清理未完成，授权行保留，请重试")
		return
	}
	// R18-B2-02：转发已清、行删失败不得只报泛化 "Internal error"——
	// 删行幂等，先重试一次（瞬时锁/繁忙可自愈）；仍失败则点名部分
	// 完成（转发已清理、授权行还在），请用户重试。
	if err := h.repo.DeleteUserTunnel(id); err != nil {
		if err := h.repo.DeleteUserTunnel(id); err != nil {
			log.Printf("userTunnelRemove: auth row delete failed twice id=%d err=%v", id, err)
			message := "转发已清理，授权行删除失败，请重试"
			if len(cleanupWarnings) > 0 {
				message += "；节点侧清理未确认: " + strings.Join(cleanupWarnings, "；")
			}
			response.WriteJSON(w, response.ErrDefault(message))
			return
		}
	}
	if len(refreshFailed) > 0 || len(refreshPending) > 0 || len(cleanupWarnings) > 0 {
		response.WriteJSON(w, response.OKWithWarning(nil, strings.Join(append(cleanupWarnings, whitelistRefreshNotes(refreshFailed, refreshPending)...), "；")))
		return
	}
	response.WriteJSON(w, response.OKEmpty())
}

func (h *Handler) userTunnelUpdate(w http.ResponseWriter, r *http.Request) {
	if !requirePost(w, r) {
		return
	}
	var req map[string]interface{}
	if err := decodeJSON(r.Body, &req); err != nil {
		response.WriteJSON(w, response.ErrDefault("请求参数错误"))
		return
	}
	id := asInt64(req["id"], 0)
	if id <= 0 {
		response.WriteJSON(w, response.ErrDefault("权限ID不能为空"))
		return
	}

	speedID := asAnyToInt64Ptr(req["speedId"])
	speedID, err := h.normalizeSpeedLimitReference(speedID)
	if err != nil {
		// R2-F4-01：混合错误出口——仓储直通（normalize 内已标
		// 记）泛化；限速规则不存在/已停用的定型文案原样回。
		var sre *speedLimitReferenceError
		if errors.As(err, &sre) {
			response.WriteJSON(w, response.Err(-2, sre.msg))
			return
		}
		respondInternalError(w, "userTunnelUpdate speed limit", err)
		return
	}

	userID, tunnelID, utErr := h.repo.GetUserTunnelUserAndTunnel(id)
	if utErr != nil {
		respondInternalError(w, "userTunnelUpdate lookup", utErr)
		return
	}

	_, oldFlow, oldNum, oldExpTime, oldFlowReset, oldSpeedID, oldStatus, oldErr :=
		h.repo.GetExistingUserTunnel(userID, tunnelID)
	if oldErr != nil {
		respondInternalError(w, "userTunnelUpdate existing", oldErr)
		return
	}
	oldTunnel, oldTunnelErr := h.repo.GetUserTunnelByID(id)
	if oldTunnelErr != nil {
		respondInternalError(w, "userTunnelUpdate by id", oldTunnelErr)
		return
	}
	if oldTunnel == nil {
		response.WriteJSON(w, response.ErrDefault("隧道权限不存在"))
		return
	}
	// G3-131（BUG-A2-5）：真部分更新，与 upsertUserTunnel 同一约定——
	// 未传的字段保持原值，只有显式传入才覆盖；数值字段用 -1 哨兵区分
	// 「未传」与「传 0」，speedId 显式传 null 表示清除限速引用。
	// 旧实现对未传字段套硬编码默认值（num→0、expTime→+365 天、
	// flowResetTime→1、status→1、flow→parseTrafficLimit 缺省值），
	// 部分更新会静默重置既有配置。
	flow := oldTunnel.Flow
	flowMiB := oldTunnel.FlowMiB
	_, flowSupplied := req["flow"]
	_, flowMiBSupplied := req["flowMiB"]
	if flowSupplied || flowMiBSupplied {
		// R2 B09-001：GB 键 flow 补 FIX2-A 同族守卫——在场但不可解析
		// （"abc"/1.5）时 fail-closed 报错。parseTrafficLimit 的 GB 路径
		// 经 asInt64 解析失败静默回 0，而 flow=0 是「不限额」语义，
		// 缺守卫等于把配额无声取消且回执成功（flowMiB 键已有
		// parseTrafficLimit 内部 ParseInt 校验，不在此列）。
		if presentNumericFieldInvalid(req, "flow") {
			response.WriteJSON(w, response.ErrDefault("flow 参数无效"))
			return
		}
		var flowErr error
		flow, flowMiB, flowErr = parseTrafficLimit(req, 0)
		if flowErr != nil {
			response.WriteJSON(w, response.ErrDefault(flowErr.Error()))
			return
		}
		// B1-1：只传 flowMiB=0（未传 flow）时视为「未提供限额」，
		// 保持现值——parseTrafficLimit 会把缺省 GB（0=不限额）当作
		// 显式值返回，等于静默解除该隧道授权的流量上限。
		if !flowSupplied && flowMiB == 0 {
			flow, flowMiB = oldTunnel.Flow, oldTunnel.FlowMiB
		} else if !flowMiBSupplied && oldTunnel.Flow == flow {
			flowMiB = oldTunnel.FlowMiB
		}
	}

	num := int(oldNum)
	if v := asInt(req["num"], -1); v >= 0 {
		num = v
	}
	expTime := oldExpTime
	if v := asInt64(req["expTime"], -1); v >= 0 {
		expTime = v
	}
	flowResetTime := oldFlowReset
	if v := asInt64(req["flowResetTime"], -1); v >= 0 {
		flowResetTime = v
	}
	status := oldStatus
	if v := asInt(req["status"], -1); v >= 0 {
		status = v
	}
	// R7-G-02：status / flowResetTime 合法集校验，与 user 面同口径
	// （O5-007/O5-008，校验对象为 presence 回填后的合并值，与
	// userUpdate / groupUpdate 的既有口径一致）——越界直拒不落库，
	// 不再出现 user 面拒绝、user_tunnel 面落库的口径分裂。
	if status != 0 && status != 1 {
		response.WriteJSON(w, response.ErrDefault("状态值无效，仅允许 0 或 1"))
		return
	}
	if flowResetTime < 0 || flowResetTime > 31 {
		response.WriteJSON(w, response.ErrDefault("流量重置日无效，仅允许 0-31（0 表示不自动重置）"))
		return
	}

	effectiveSpeedID := interface{}(oldSpeedID)
	if speedID != nil {
		effectiveSpeedID = nullableInt(speedID)
	} else if _, supplied := req["speedId"]; supplied {
		effectiveSpeedID = nil
	}

	if err := h.repo.UpdateUserTunnel(id,
		flow,
		num,
		expTime,
		flowResetTime,
		effectiveSpeedID,
		status,
		flowMiB,
	); err != nil {
		respondInternalError(w, "userTunnelUpdate update", err)
		return
	}

	// X-R4-NEW-01：跳过集随 syncErr 一并收敛——离线跳过须在回执
	// 标 pending + 排期 30 秒重试，不得报干净成功；LB-01 失势
	// 清理须把跳过节点排除在外（其转发仍跑旧配置）。
	var utSkipped []int64
	if skipped, syncErr := h.syncUserTunnelForwards(userID, tunnelID); syncErr != nil {
		utSkipped = skipped
		rollbackErr := h.repo.UpdateUserTunnel(
			id,
			oldFlow,
			int(oldNum),
			oldExpTime,
			oldFlowReset,
			oldSpeedID,
			oldStatus,
			oldTunnel.FlowMiB,
		)
		// R2-F4-01（同族新发现：本函数回滚分支两 Sprintf 与批
		// 量路径同型）：回滚错误是仓储原文——回滚失败即泛化
		// 回执、详情进日志；回滚成功时同步错误再按混合口径判。
		if rollbackErr != nil {
			log.Printf("userTunnelUpdate: sync failed and rollback failed user_id=%d tunnel_id=%d err=%v rollback=%v", userID, tunnelID, syncErr, rollbackErr)
			response.WriteJSON(w, response.Err(-2, "下发失败且回滚失败，请检查面板日志"))
			return
		}

		// R4X-011：同 upsertUserTunnel 单条路径——回滚成功后按回滚
		// 后 DB 对本条 UT 的转发集尽力重下发，纠正失败点之前已按
		// 新口径下发成功的转发；失败不覆写原错误回执。
		repushSkipped, _ := h.syncUserTunnelForwards(userID, tunnelID)
		utSkipped = uniqueInt64s(append(utSkipped, repushSkipped...))
		// X-R4-NEW-01：回滚重推的跳过节点同样排期重试，pending
		// 行折进错误回执。
		pendingSuffix := ""
		if len(utSkipped) > 0 {
			pendingSuffix = "；" + h.skippedNodesPendingReason(utSkipped, h.scheduleSkippedNodeRetries(utSkipped))
		}
		if respondInternalIfRepoError(w, "userTunnelUpdate sync", syncErr) {
			return
		}
		response.WriteJSON(w, response.Err(-2, fmt.Sprintf("下发失败，已回滚: %v", syncErr)+pendingSuffix))
		return
	} else {
		utSkipped = skipped
	}

	// LB-01：同 upsert 路径——UT 限速改绑/清零成功后清失势旧条目。
	h.deleteStaleUserTunnelLimiter(userID, tunnelID, oldSpeedID, utSkipped...)
	if len(utSkipped) > 0 {
		response.WriteJSON(w, response.OK(map[string]interface{}{"warnings": h.appendSkippedPendingWarning(nil, utSkipped)}))
		return
	}
	response.WriteJSON(w, response.OKEmpty())
}

// forwardPortRetryAttempts 是转发自动选口的换口重试上限（PortAlloc
// Fix C）。P3 实测：占住 9 口后 7 次自动创建 0 次成功——选口盲区
// 撞上即死，无重试。5 次足够覆盖零星碰撞；池子真空时 pick 本身
// 先报「无公共可用端口」，不进循环。
const forwardPortRetryAttempts = 5

// createForwardWithPortRetry 是转发创建的端口相关段：选口 → DB 预检 →
// live 探针 → 落库（锁内复检）→ 取行 → 下发。撞口信号有三处，皆只
// 对自动口换口重试、显式口原样失败：
//   - DB 预检/锁内复检报占用（validateForwardEntryNodes / ErrPortInUse）；
//   - live 探针命中本机监听（DB 看不到的口，Fix B）；
//   - 下发绑口失败（isBindAddressInUseError）。
//
// 耗尽后回末次碰撞错；其余失败（配额哨兵、仓储错、取行失败、
// 非绑口下发错）立即回，不重试。错误分类沿用 forwardCreate 原口径：
// 配额哨兵与 ErrPortInUse 原样回（调用方分流 -2/默认码），其余事务
// 错与取行失败标记为仓储错（调用方判内部错误），预检/探针/下发错
// 原样回默认码。releaseQuota 在每次 CreateForwardTx 返回后调用
// （幂等），与原「落库后即放」同窗。
func (h *Handler) createForwardWithPortRetry(userID int64, userName, name string, tunnelID int64, remoteAddr, strategy string, now int64, inx int, entryNodes []int64, explicitPort int, inIp string, speedID interface{}, maxConn, ipMaxConn int, ipSpeedID interface{}, proxyProtocol, proxyProtocolReceive, proxyProtocolSend int, releaseQuota func(), targetPolicy ...string) (int64, []string, []int64, error) {
	auto := explicitPort <= 0
	tried := make(map[int]bool)
	var lastErr error
	for attempt := 0; attempt < forwardPortRetryAttempts; attempt++ {
		port := explicitPort
		if auto {
			picked, pickErr := h.pickTunnelPortExcluding(tunnelID, tried)
			if pickErr != nil {
				return 0, nil, nil, pickErr
			}
			port = picked
		}
		// DB 预检：自动口在规格内恒成立，失败即占用（或仓储错）。
		if err := h.validateForwardEntryNodes(entryNodes, port, 0); err != nil {
			if isRepoError(err) {
				return 0, nil, nil, err
			}
			lastErr = err
			if !auto {
				return 0, nil, nil, err
			}
			tried[port] = true
			continue
		}
		// live 探针：DB 看不到的本机监听在此拦截（fail-open）。只探自动
		// 口：显式口沿用既有口径（DB 预检＋下发绑口为终判），探针误报
		// 不得新增拒绝面。
		if auto {
			if msg := h.probeForwardEntryPortLive(entryNodes, port); msg != "" {
				lastErr = errors.New(msg)
				tried[port] = true
				continue
			}
		}
		forwardID, err := h.repo.CreateForwardTx(userID, userName, name, tunnelID, remoteAddr, strategy, now, inx, entryNodes, port, inIp, speedID, maxConn, ipMaxConn, ipSpeedID, proxyProtocol, proxyProtocolReceive, proxyProtocolSend, targetPolicy...)
		if releaseQuota != nil {
			releaseQuota()
		}
		if err != nil {
			// F2-05：事务内条数复检命中——与锁外预检同文案回执。
			if errors.Is(err, repo.ErrForwardNumExceeded) || errors.Is(err, repo.ErrUserTunnelForwardNumExceeded) {
				return 0, nil, nil, err
			}
			if errors.Is(err, repo.ErrPortInUse) {
				lastErr = err
				if !auto {
					return 0, nil, nil, err
				}
				tried[port] = true
				continue
			}
			// 其余事务错误（含 DB 约束原文）标记后由调用方收口为内部错误。
			return 0, nil, nil, markRepoError(err)
		}
		createdForward, err := h.getForwardRecord(forwardID)
		if err != nil {
			// E5-S1：与 sync 失败分支及孪生 createRelayForward 的取行
			// 失败分支同形——补一行补偿删除，避免「创建失败」回执下
			// 新建行残留。
			_ = h.deleteForwardByID(forwardID)
			return 0, nil, nil, markRepoError(err)
		}
		// A4-002：与 forwardUpdate 同形——同步告警（realm 限速/连接数不生效、
		// gost 绑 IP 回退、节点离线跳过）必须回传前端。
		// X-R4-NEW-01：跳过集同样回传调用方——离线跳过不是静默成功，
		// 调用方须在回执里标 pending 并排期 30 秒重试。
		createWarnings, createSkipped, err := h.syncForwardServicesWithWarnings(createdForward, "UpdateService", true)
		if err != nil {
			// R18-B4-02：同步失败的补偿须先清已下发的数据面服务再删库，
			// 否则先推成功的节点残留 live 服务；清理失败时把残留写进
			// 返回错误（调用方已按失败回执），不 `_ =` 丢弃。
			if compErr := h.compensateFailedForwardCreate(createdForward); compErr != nil {
				err = fmt.Errorf("%w；创建失败补偿清理未完成：%w", err, compErr)
			}
			if auto && isBindAddressInUseError(err) {
				lastErr = err
				tried[port] = true
				continue
			}
			return 0, nil, nil, err
		}
		return forwardID, createWarnings, createSkipped, nil
	}
	return 0, nil, nil, lastErr
}

func (h *Handler) forwardCreate(w http.ResponseWriter, r *http.Request) {
	if !requirePost(w, r) {
		return
	}
	var req map[string]interface{}
	if err := decodeJSON(r.Body, &req); err != nil {
		response.WriteJSON(w, response.ErrDefault("请求参数错误"))
		return
	}
	userID, roleID, err := userRoleFromRequest(r)
	if err != nil {
		response.WriteJSON(w, response.Err(401, "无效的token或token已过期"))
		return
	}
	// X-P2-17（BC-13）：Idempotency-Key 回放/捕获（机制见 idempotency.go）。
	{
		var finish func()
		var replayed bool
		w, finish, replayed = h.idemBegin(w, r, userID, "forward:create")
		defer finish()
		if replayed {
			return
		}
	}
	tunnelID := asInt64(req["tunnelId"], 0)
	if tunnelID <= 0 {
		response.WriteJSON(w, response.ErrDefault("隧道ID不能为空"))
		return
	}
	if err := h.ensureTunnelPermission(userID, roleID, tunnelID); err != nil {
		// RR4-C1-01：forward 族为双受众面——助手业务文案（权限/
		// 配额/校验）原样回，仓储错误（repoError 标记）收口为通用
		// 文案；本函数同族各点同口径，下文不再逐点注。
		if respondInternalIfRepoError(w, "forwardCreate: ensureTunnelPermission failed", err) {
			return
		}
		response.WriteJSON(w, response.ErrDefault(err.Error()))
		return
	}
	tunnel, err := h.getTunnelRecord(tunnelID)
	if err != nil {
		response.WriteJSON(w, response.ErrDefault("隧道不存在"))
		return
	}
	if tunnel.Status != 1 {
		response.WriteJSON(w, response.ErrDefault("隧道已禁用，无法创建转发"))
		return
	}
	// F2-05：预检→提交全程持 per-user 配额执法锁（与用户配额执
	// 法面共用同一把锁），串行化同用户的创建/恢复/执法交错；提
	// 交段另有 CreateForwardTx 事务内复检兜底（权威面）。锁在
	// CreateForwardTx 返回后立即释放（其后是数据面同步，不再
	// 涉及条数判定），defer 仅作早退兜底。
	unlockQuota := h.lockUserQuotaEnforcement(userID)
	quotaReleased := false
	releaseQuota := func() {
		if !quotaReleased {
			quotaReleased = true
			unlockQuota()
		}
	}
	defer releaseQuota()
	if err := h.ensureUserTunnelForwardAllowed(userID, tunnelID, time.Now().UnixMilli()); err != nil {
		if respondInternalIfRepoError(w, "forwardCreate: ensureUserTunnelForwardAllowed failed", err) {
			return
		}
		response.WriteJSON(w, response.ErrDefault(err.Error()))
		return
	}
	name := asString(req["name"])
	remoteAddr := asString(req["remoteAddr"])
	if name == "" || remoteAddr == "" {
		response.WriteJSON(w, response.ErrDefault("转发名称和目标地址不能为空"))
		return
	}
	// LIVE-212-01：remotePort 分离字段全仓无任何消费点，旧实现
	// 静默忽略——调用方以为端口已生效、实际落库的是无端口目标。
	// 在场即点名拒绝，引导并入 remoteAddr 的 host:port 形式。
	if v, ok := req["remotePort"]; ok && v != nil {
		response.WriteJSON(w, response.ErrDefault("不支持 remotePort 字段：端口请并入 remoteAddr（host:port 形式）"))
		return
	}
	// R2 K1 枚举复扫（B03-001 同族）：名称按列宽 varchar(100) 校验。
	if len([]rune(name)) > 100 {
		response.WriteJSON(w, response.ErrDefault("转发名称长度不能超过100个字符"))
		return
	}
	// 终审 L1-F-06：管理员面同样补语法层空标签判——只判语法、不做 DNS；
	// 不调 IsSafeRemoteAddr，避免改变管理员转发到内网地址的行为。
	if err := validateNoEmptyLabelAddr(remoteAddr); err != nil {
		response.WriteJSON(w, response.ErrDefault("转发目标地址主机名格式无效："+err.Error()))
		return
	}
	// R7-04（G-F3-01）：零有效目标（纯分隔符/纯空白，段集为空）属
	// 格式无效，与 netguard 豁免无关——不绑进下方 roleID/开关的段
	// 校验条件，管理员面与开关开启时同样在此拒绝。
	if err := validateRemoteAddrHasTargets(remoteAddr); err != nil {
		response.WriteJSON(w, response.ErrDefault(err.Error()))
		return
	}
	// R10-09（I-F2-02）：段数帽同为格式层判定，管理员面同样在此
	// 拒绝（豁免的只是下方 netguard 段校验）。
	if err := validateRemoteAddrSegmentCount(remoteAddr); err != nil {
		response.WriteJSON(w, response.ErrDefault(err.Error()))
		return
	}
	// F2-F1-02：端口格式同为格式层判定，管理员面同样在此拒绝——
	// 端口段在场却非 1–65535 数字端口的目标不得落库（判定点
	// validateRemoteAddrPorts，与消费面 parseTargetAddress 同口径）。
	if err := validateRemoteAddrPorts(remoteAddr); err != nil {
		response.WriteJSON(w, response.ErrDefault(err.Error()))
		return
	}
	// LIVE-212-01：无端口目标同为格式层判定——消费面按 host:port
	// 拨号，缺端口段落到 agent 拼出 :0 死服务且回执假成功，创建
	// 面在此拒绝（判定点 validateRemoteAddrRequiresPorts）。
	if err := validateRemoteAddrRequiresPorts(remoteAddr); err != nil {
		response.WriteJSON(w, response.ErrDefault(err.Error()))
		return
	}
	if roleID != 0 && !h.allowLocalRemoteAddr() {
		if err := IsSafeRemoteAddr(remoteAddr); err != nil {
			response.WriteJSON(w, response.Err(403, err.Error()))
			return
		}
	}
	if roleID != 0 {
		if speedIDVal, ok := req["speedId"]; ok && speedIDVal != nil {
			response.WriteJSON(w, response.Err(-1, "普通用户无法设置限速规则"))
			return
		}
	}
	speedID := asAnyToInt64Ptr(req["speedId"])
	speedID, err = h.normalizeSpeedLimitReference(speedID)
	if err != nil {
		if respondInternalIfRepoError(w, "forwardCreate: normalizeSpeedLimitReference failed", err) {
			return
		}
		response.WriteJSON(w, response.Err(-2, err.Error()))
		return
	}
	if roleID != 0 {
		if ipSpeedIDVal, ok := req["ipSpeedId"]; ok && ipSpeedIDVal != nil {
			response.WriteJSON(w, response.Err(-1, "普通用户无法设置每 IP 限速规则"))
			return
		}
	}
	ipSpeedID := asAnyToInt64Ptr(req["ipSpeedId"])
	ipSpeedID, err = h.normalizeSpeedLimitReference(ipSpeedID)
	if err != nil {
		if respondInternalIfRepoError(w, "forwardCreate: normalizeSpeedLimitReference failed", err) {
			return
		}
		response.WriteJSON(w, response.Err(-2, err.Error()))
		return
	}
	// O2-001：端口范围校验，防止 inPort=99999 等非法值绕过前端直接写入 DB。
	// 自动口（inPort<=0）在换口重试循环内由 pickTunnelPortExcluding 选出，
	// 其候选集已钳到 1-65535，不再单检。
	explicitPort := asInt(req["inPort"], 0)
	if explicitPort != 0 && (explicitPort < 1 || explicitPort > 65535) {
		response.WriteJSON(w, response.Err(-1, "端口必须在 1-65535 范围内"))
		return
	}
	// R3-MR-01：入口集读失败不得装空落库——空集会绕过下方入口
	// 数/节点校验并把无入口转发写入库。与同函数下方的
	// tunnelUsesNftables 失败同口径回内部错误。
	entryNodes, entryErr := h.tunnelEntryNodeIDs(tunnelID)
	if entryErr != nil {
		respondInternalError(w, "forwardCreate: tunnelEntryNodeIDs failed", entryErr)
		return
	}
	isNftTunnel, _, err := h.tunnelUsesNftables(tunnelID)
	if err != nil {
		respondInternalError(w, "forwardCreate: tunnelUsesNftables failed", err)
		return
	}
	// R18-C3-03：intake 的族一致性校验要提交的 inIp；此处先读，
	// 下方剥离/校验复用同一值（不再重读）。
	inIp := strings.TrimSpace(asString(req["inIp"]))
	if isNftTunnel {
		if err := h.validateNftablesForwardRequest(tunnel, remoteAddr, entryNodes, inIp); err != nil {
			response.WriteJSON(w, response.ErrDefault(err.Error()))
			return
		}
		// R10X-007（F-001）：落库前先做 DB 侧 SSH 配置存在性校验并
		// 以正本措辞点名缺失。此前缺 node_ssh_config 行时要到落库后
		// 的同步阶段才失败，且回执透传仓储层 sql.ErrNoRows 字面量
		// （「sql: no rows in result set」），调用方无从自救。此处
		// 只查 DB（collectNftablesSSHConfigsTx 无网络调用），SSH
		// 能力校验仍由落库后的同步阶段承担，口径与 tunnelCreate 的
		// validateNftablesTunnelState 前置校验一致。
		if _, err := h.collectNftablesSSHConfigsTx(nil, entryNodes); err != nil {
			if respondInternalIfRepoError(w, "forwardCreate: collectNftablesSSHConfigsTx failed", err) {
				return
			}
			response.WriteJSON(w, response.ErrDefault(err.Error()))
			return
		}
	}
	inIp = strings.TrimSpace(asString(req["inIp"]))
	// R30-FIX-F01：intake 剥离含 :port 的 inIp（与 buildTunnelInIP
	// 同口径复用 stripShareHostPort，R25 口径）。节点显式字段含
	// :port 时前端下拉会原样提交该值；不剥离则原值落库，下发层
	// “端口胜出”致 inPort 被静默丢弃、服务监听在嵌入端口上。
	// PORT-CLOSURE F-04：剥离后追加格式校验——双端口值单次剥离
	// 穿透（too many colons），此处直接拒绝并提示；一次收口同时
	// 覆盖 gost/realm/nft 三面。存量双端口 inIp 不改写。
	if inIp, err = stripAndValidateNodeAddress(inIp); err != nil {
		response.WriteJSON(w, response.ErrDefault("监听IP格式无效："+err.Error()))
		return
	}
	if inIp != "" && len(entryNodes) > 1 {
		response.WriteJSON(w, response.ErrDefault("多入口隧道的转发不支持自定义监听IP"))
		return
	}
	strategy := strings.TrimSpace(defaultString(asString(req["strategy"]), "fifo"))
	// R4-F4-02：策略合法集校验（合法集为 kernel 单点判，update/恢复
	// 面共用）；校验对修剪后的最终落库值做，存 " fifo " 一类带空白
	// 值在此归一，避免声明与 agent 解析口径错位。
	if err := validateForwardStrategy(strategy); err != nil {
		response.WriteJSON(w, response.ErrDefault(err.Error()))
		return
	}
	// A4-004（BC-26）：realm 不支持的负载策略明确拒绝，不再静默改写。
	if err := validateRealmForwardStrategy(tunnel, remoteAddr, strategy); err != nil {
		response.WriteJSON(w, response.ErrDefault(err.Error()))
		return
	}
	now := time.Now().UnixMilli()
	inx := h.repo.NextIndex("forward")
	userName := h.repo.GetUsernameByID(userID)
	if userName == "" {
		userName = "user"
	}
	maxConn := asInt(req["maxConn"], 0)
	// B09-002：maxConn 与用户面 O5-006 同口径拒绝负值（此前只钳
	// ipMaxConn，maxConn 负值原样落库、消费面 MaxConn>0 门控下静
	// 默等价无限制，与填写意图相反且无提示）。
	if maxConn < 0 {
		response.WriteJSON(w, response.ErrDefault("连接数限制不能小于0"))
		return
	}
	ipMaxConn := asInt(req["ipMaxConn"], 0)
	if ipMaxConn < 0 {
		ipMaxConn = 0
	}
	proxyProtocol := asInt(req["proxyProtocol"], 0)
	proxyProtocolReceive := asInt(req["proxyProtocolReceive"], 0)
	proxyProtocolSend := asInt(req["proxyProtocolSend"], proxyProtocol)

	// PortAlloc Fix B/C：选口＋预检＋探针＋落库＋下发走换口重试循环
	// （createForwardWithPortRetry）。显式口不重试，沿用原口径。
	_, createWarnings, createSkipped, err := h.createForwardWithPortRetry(userID, userName, name, tunnelID, remoteAddr, strategy, now, inx, entryNodes, explicitPort, inIp, nullableInt(speedID), maxConn, ipMaxConn, nullableInt(ipSpeedID), proxyProtocol, proxyProtocolReceive, proxyProtocolSend, releaseQuota, newForwardTargetPolicy(roleID, h.allowLocalRemoteAddr()))
	if err != nil {
		// F2-05：事务内条数复检命中——与锁外预检同文案回执。
		if errors.Is(err, repo.ErrForwardNumExceeded) || errors.Is(err, repo.ErrUserTunnelForwardNumExceeded) {
			response.WriteJSON(w, response.ErrDefault(err.Error()))
			return
		}
		// 端口占用冲突是仓储层已映射的友好错误（repo.ErrPortInUse），
		// 原样回；其余事务错误（含 DB 约束原文）收口。
		if errors.Is(err, repo.ErrPortInUse) {
			response.WriteJSON(w, response.Err(-2, err.Error()))
			return
		}
		if respondInternalIfRepoError(w, "forwardCreate: createForwardWithPortRetry failed", err) {
			return
		}
		response.WriteJSON(w, response.ErrDefault(err.Error()))
		return
	}
	// X-R4-NEW-01：入口离线跳过不是静默成功——回执标 pending 并排
	// 期 30 秒重试（appendSkippedPendingWarning），不计 success。
	createWarnings = h.appendSkippedPendingWarning(createWarnings, createSkipped)
	if len(createWarnings) > 0 {
		response.WriteJSON(w, response.OK(map[string]interface{}{"warnings": createWarnings}))
		return
	}
	response.WriteJSON(w, response.OKEmpty())
}

func (h *Handler) forwardUpdate(w http.ResponseWriter, r *http.Request) {
	if !requirePost(w, r) {
		return
	}
	var req map[string]interface{}
	if err := decodeJSON(r.Body, &req); err != nil {
		response.WriteJSON(w, response.ErrDefault("请求参数错误"))
		return
	}
	id := asInt64(req["id"], 0)
	if id <= 0 {
		response.WriteJSON(w, response.ErrDefault("转发ID不能为空"))
		return
	}
	forward, actorUserID, actorRole, err := h.resolveForwardAccess(r, id)
	if err != nil {
		if errors.Is(err, errForwardNotFound) {
			response.WriteJSON(w, response.ErrDefault("转发不存在"))
			return
		}
		if respondInternalIfRepoError(w, "forwardUpdate: resolveForwardAccess failed", err) {
			return
		}
		response.WriteJSON(w, response.Err(-2, err.Error()))
		return
	}
	// B1-NEW-03：过期门（前置于隧道授权校验，否则无授权行的过期
	// 用户会先被“无权限”挡住、过期口径不可观测；目标隧道的授
	// 权过期另由下方 tunnelID 门复核）。
	if err := h.ensureUserForwardWriteAllowed(forward.UserID, forward.TunnelID, actorRole, time.Now().UnixMilli()); err != nil {
		if respondInternalIfRepoError(w, "forwardUpdate: ensureUserForwardWriteAllowed failed", err) {
			return
		}
		response.WriteJSON(w, response.ErrDefault(err.Error()))
		return
	}
	oldPorts, err := h.listForwardPorts(id)
	if err != nil {
		respondInternalError(w, "forwardUpdate: listForwardPorts failed", err)
		return
	}

	tunnelID := asInt64(req["tunnelId"], forward.TunnelID)
	if tunnelID <= 0 {
		response.WriteJSON(w, response.ErrDefault("隧道ID不能为空"))
		return
	}
	if err := h.ensureTunnelPermission(actorUserID, actorRole, tunnelID); err != nil {
		if respondInternalIfRepoError(w, "forwardUpdate: ensureTunnelPermission failed", err) {
			return
		}
		response.WriteJSON(w, response.ErrDefault(err.Error()))
		return
	}
	tunnel, err := h.getTunnelRecord(tunnelID)
	if err != nil {
		response.WriteJSON(w, response.ErrDefault("隧道不存在"))
		return
	}
	if tunnel.Status != 1 {
		response.WriteJSON(w, response.ErrDefault("隧道已禁用，无法更新转发"))
		return
	}
	// B1-NEW-03：过期门——过期用户不得改既有转发（目的地址/端口
	// 等），与新建/恢复同口径。既有转发过期后本身继续跑、仅禁止
	// 改动，是刻意口径。只查停用/过期，不查配额（见
	// ensureUserForwardWriteAllowed）。
	if err := h.ensureUserForwardWriteAllowed(forward.UserID, tunnelID, actorRole, time.Now().UnixMilli()); err != nil {
		if respondInternalIfRepoError(w, "forwardUpdate: ensureUserForwardWriteAllowed failed", err) {
			return
		}
		response.WriteJSON(w, response.ErrDefault(err.Error()))
		return
	}

	name := strings.TrimSpace(asString(req["name"]))
	// R2 K1 枚举复扫（B03-001 同族）：显式提交的改名按列宽 100 校验
	// （空名回填的存量名不连坐，故须在回填前判）。
	if _, ok := req["name"]; ok && name != "" && len([]rune(name)) > 100 {
		response.WriteJSON(w, response.ErrDefault("转发名称长度不能超过100个字符"))
		return
	}
	if name == "" {
		name = forward.Name
	}
	remoteAddr := strings.TrimSpace(asString(req["remoteAddr"]))
	if remoteAddr == "" {
		remoteAddr = forward.RemoteAddr
	}
	// LIVE-212-01：同创建面——remotePort 分离字段无消费点，在场
	// 即点名拒绝，不许静默忽略（仅判提交值，不判回填值）。
	if v, ok := req["remotePort"]; ok && v != nil {
		response.WriteJSON(w, response.ErrDefault("不支持 remotePort 字段：端口请并入 remoteAddr（host:port 形式）"))
		return
	}
	// 终审 L1-F-06：与创建面同口径，管理员面同样补语法层空标签判。
	if err := validateNoEmptyLabelAddr(remoteAddr); err != nil {
		response.WriteJSON(w, response.ErrDefault("转发目标地址主机名格式无效："+err.Error()))
		return
	}
	// R7-04（G-F3-01）：与创建面同口径，零有效目标（段集为空）属
	// 格式无效、与 netguard 豁免无关，管理员面同样拒绝。此处判的
	// 是回填后的合并值：提交纯分隔符直接命中；存量若已是零目标
	// （修复前落库的坏行），任何编辑也须先补正目标。
	if err := validateRemoteAddrHasTargets(remoteAddr); err != nil {
		response.WriteJSON(w, response.ErrDefault(err.Error()))
		return
	}
	// R10-09（I-F2-02）：段数帽与创建面同口径、同为格式层判定，
	// 对回填后的合并值判定（存量超帽行任何编辑须先削减目标，
	// 与上方零目标口径一致）。
	if err := validateRemoteAddrSegmentCount(remoteAddr); err != nil {
		response.WriteJSON(w, response.ErrDefault(err.Error()))
		return
	}
	// F2-F1-02：端口格式与创建面同口径，对回填后的合并值判定
	// （存量坏端口行任何编辑须先补正端口，与上方段数帽口径一致）。
	if err := validateRemoteAddrPorts(remoteAddr); err != nil {
		response.WriteJSON(w, response.ErrDefault(err.Error()))
		return
	}
	// LIVE-212-01：无端口目标与创建面同口径，对回填后的合并值
	// 判定（存量无端口行任何编辑须先补正为 host:port 形式）。
	if err := validateRemoteAddrRequiresPorts(remoteAddr); err != nil {
		response.WriteJSON(w, response.ErrDefault(err.Error()))
		return
	}
	isNftTunnel, entryNodes, err := h.tunnelUsesNftables(tunnelID)
	if err != nil {
		respondInternalError(w, "forwardUpdate: tunnelUsesNftables failed", err)
		return
	}
	if isNftTunnel {
		// R18-C3-03：intake 按生效监听IP 校验族一致：显式提交的
		// inIp 优先，否则用存量端口行的 inIp（只改目标时不得漏检）。
		if err := h.validateNftablesForwardRequest(tunnel, remoteAddr, entryNodes, effectiveNftBindIP(req, oldPorts)); err != nil {
			response.WriteJSON(w, response.ErrDefault(err.Error()))
			return
		}
	}
	// R7-05（G-F3-02）：netguard 段校验只在目标实际变更时复检。
	// 此前对回填后的合并值无条件复检，存量内网目标规则在开关关闭
	// 后被所有者冻结编辑（仅改名亦 403），与 forward.md「已保存的
	// 规则不受开关变化影响」冲突。变更判定走 remoteAddrTargetsChanged
	// 的段集口径：缺席回填、逐字相同或仅顺序/空段差的重提均视为
	// 未变更、不复检；提交新目标（改公网/改内网）照常全检。
	if actorRole != 0 && !h.allowLocalRemoteAddr() && remoteAddrTargetsChanged(remoteAddr, forward.RemoteAddr) {
		if err := IsSafeRemoteAddr(remoteAddr); err != nil {
			response.WriteJSON(w, response.Err(403, err.Error()))
			return
		}
	}
	strategy := strings.TrimSpace(asString(req["strategy"]))
	if strategy == "" {
		strategy = strings.TrimSpace(forward.Strategy)
	}
	// R4-F4-02：策略合法集校验，对回填后的合并值无条件判定（与零
	// 目标/段数帽同口径：存量坏策略行任何编辑须先补正）。
	if err := validateForwardStrategy(strategy); err != nil {
		response.WriteJSON(w, response.ErrDefault(err.Error()))
		return
	}
	// A4-004（BC-26）：编辑路径同建——合并后的策略/目标对 realm 隧道校验。
	if err := validateRealmForwardStrategy(tunnel, remoteAddr, strategy); err != nil {
		response.WriteJSON(w, response.ErrDefault(err.Error()))
		return
	}
	rawSpeedID, hasSpeedID := req["speedId"]
	requestedSpeedID := asAnyToInt64Ptr(rawSpeedID)
	if actorRole != 0 && hasSpeedID && requestedSpeedID != nil && !sameSpeedLimitSelection(forward.SpeedID, requestedSpeedID) {
		response.WriteJSON(w, response.Err(-1, "普通用户无法修改限速规则"))
		return
	}
	speedID := requestedSpeedID
	speedID, err = h.normalizeSpeedLimitReference(speedID)
	if err != nil {
		if respondInternalIfRepoError(w, "forwardUpdate: normalizeSpeedLimitReference failed", err) {
			return
		}
		response.WriteJSON(w, response.Err(-2, err.Error()))
		return
	}
	newSpeedID := forward.SpeedID
	if speedID != nil {
		newSpeedID = sql.NullInt64{Int64: *speedID, Valid: true}
	} else if _, ok := req["speedId"]; ok {
		newSpeedID = sql.NullInt64{Valid: false}
	}
	rawIPSpeedID, hasIPSpeedID := req["ipSpeedId"]
	requestedIPSpeedID := asAnyToInt64Ptr(rawIPSpeedID)
	newIPSpeedID := forward.IPSpeedID
	if actorRole != 0 {
		if hasIPSpeedID && !sameSpeedLimitSelection(forward.IPSpeedID, requestedIPSpeedID) {
			response.WriteJSON(w, response.Err(-1, "普通用户无法修改每 IP 限速规则"))
			return
		}
	} else {
		ipSpeedID := requestedIPSpeedID
		ipSpeedID, err = h.normalizeSpeedLimitReference(ipSpeedID)
		if err != nil {
			if respondInternalIfRepoError(w, "forwardUpdate: normalizeSpeedLimitReference failed", err) {
				return
			}
			response.WriteJSON(w, response.Err(-2, err.Error()))
			return
		}
		if ipSpeedID != nil {
			newIPSpeedID = sql.NullInt64{Int64: *ipSpeedID, Valid: true}
		} else if hasIPSpeedID {
			newIPSpeedID = sql.NullInt64{Valid: false}
		}
	}

	port := asInt(req["inPort"], 0)
	if port <= 0 {
		minPort := h.repo.GetMinForwardPort(id)
		if minPort.Valid {
			port = int(minPort.Int64)
		}
		if port <= 0 {
			picked, pickErr := h.pickTunnelPort(tunnelID)
			if pickErr != nil {
				if respondInternalIfRepoError(w, "forwardUpdate: pickTunnelPort failed", pickErr) {
					return
				}
				response.WriteJSON(w, response.ErrDefault(pickErr.Error()))
				return
			}
			port = picked
		}
	}
	// O2-001：端口范围校验，防止 inPort=99999 等非法值绕过前端直接写入 DB
	if port < 1 || port > 65535 {
		response.WriteJSON(w, response.Err(-1, "端口必须在 1-65535 范围内"))
		return
	}
	// R2-005 / L4-01（2026-11-03 拍板锁死）：入口端口创建后永不换口
	// （2026-10-30 定案）。此前同隧道三条 replace 路径与切隧道分支
	// 共用同一 port 解析、显式提交的 inPort 被全量接受替换，与定案
	// 及 resolveTunnelSegmentPort 头注口径不符。
	//
	// R4-01（LEDGER4）：锁改集合语义。逐行比对下异口转发（同一
	// forward 在不同入口节点的行口不同）的任何单值至多与一行相
	// 等、其余行必然触发拒绝——前端编辑恒提交列表口，异口转发经
	// 界面完全不可编辑，且回执引用首个不一致行的端口（非提交
	// 值）。现口径：显式提交的 inPort 命中存量行口集任一成员 ⇒
	// 非变更、放行；提交值不带逐节点含义，下游落库口径与未提交
	// inPort 时一致（保留节点逐节点保口、新行用规范口），故此处
	// 把 port 归一到规范口。未命中行口集 ⇒ 真变更企图，拒绝且
	// 文案引用提交值本身。无存量行时无可变更对象，沿用提交值
	// （与旧逐行比对的 vacuous 放行一致）。未提交 inPort（回填
	// 规范口）照常放行，切隧道沿用存量口、中间/出口段在隧道更
	// 新面按既有口径换口均不受影响。
	if rawInPort, submitted := req["inPort"]; submitted {
		if explicitPort := asInt(rawInPort, 0); explicitPort > 0 && len(oldPorts) > 0 {
			inRowSet := false
			for _, fp := range oldPorts {
				if fp.Port > 0 && fp.Port == explicitPort {
					inRowSet = true
					break
				}
			}
			if !inRowSet {
				response.WriteJSON(w, response.ErrDefault(fmt.Sprintf("入口端口不可变更：转发创建后入口端口固定，提交的入口端口 %d 不是该转发任一入口节点现行端口，如需更换端口请删除该转发后重新创建", explicitPort)))
				return
			}
			if canonical := pickForwardPortFromRecords(oldPorts); canonical > 0 {
				port = canonical
			}
		}
	}
	hasInIP := false
	inIp := ""
	if rawInIP, ok := req["inIp"]; ok {
		hasInIP = true
		inIp = asString(rawInIP)
		// R30-FIX-F01：与 forwardCreate 同口径，intake 剥离含 :port
		// 的 inIp（含取自 extraIPs 的下拉值）；hasInIP 时原值进
		// replaceForwardPorts，此处一次收敛。
		// PORT-CLOSURE F-04：剥离后追加格式校验，双端口值直接拒绝
		// （与 forwardCreate 同口径；存量双端口 inIp 不改写）。
		var err error
		if inIp, err = stripAndValidateNodeAddress(inIp); err != nil {
			response.WriteJSON(w, response.ErrDefault("监听IP格式无效："+err.Error()))
			return
		}
	}
	// R3-MR-01：入口集读失败不得装空——空集同时喂下方自定义 IP
	// 校验门（多入口判定）、切隧道时的移除集计算与入口校验，
	// 失败装空等于校验旁路＋旧节点全判移除。诚实失败。
	fwdEntryNodes, fwdEntryErr := h.tunnelEntryNodeIDs(tunnelID)
	if fwdEntryErr != nil {
		respondInternalError(w, "forwardUpdate: tunnelEntryNodeIDs failed", fwdEntryErr)
		return
	}
	if hasInIP && strings.TrimSpace(inIp) != "" && len(fwdEntryNodes) > 1 {
		response.WriteJSON(w, response.ErrDefault("多入口隧道的转发不支持自定义监听IP"))
		return
	}
	// When switching tunnels, entry nodes / service base may change. We must clean up old
	// listeners on nodes that will be removed, otherwise the old ports keep listening.
	tunnelChanged := tunnelID != forward.TunnelID
	// R3X-002（E3-01）：切隧道走共用漏斗——提交前以旧隧道侧状态收集
	// 该转发的中转入站（与批量换隧道 :4288/:4345 同口径），提交后
	// 刷新并重算 RemoteAddr（见函数尾）。不切隧道不收集、不重算。
	var tunnelSwitchInboundIDs []int64
	if tunnelChanged {
		tunnelSwitchInboundIDs = h.inboundIDsForForwards([]int64{id})
	}
	oldNodeIDs := forwardPortNodeIDs(oldPorts)
	newNodeIDs := uniqueInt64s(fwdEntryNodes)
	var removedNodeIDs []int64
	var keptNodeIDs []int64
	if tunnelChanged {
		removedNodeIDs = diffInt64s(oldNodeIDs, newNodeIDs)
		keptNodeIDs = diffInt64s(oldNodeIDs, removedNodeIDs)
	}
	// C-F3-01：占用/范围校验按逐节点实际落库口径走——已有行的入口
	// 节点按其现口校验（异口转发不再被规范口的范围/占用误拒），无行
	// 的新节点按规范口 port 校验。
	oldPortByNode := forwardPortByNode(oldPorts)
	if err := h.validateForwardEntryNodesWithPortFunc(fwdEntryNodes, func(nodeID int64) int {
		return forwardEntryPort(oldPortByNode, nodeID, port)
	}, id); err != nil {
		if respondInternalIfRepoError(w, "forwardUpdate: validateForwardEntryNodes failed", err) {
			return
		}
		response.WriteJSON(w, response.ErrDefault(err.Error()))
		return
	}
	now := time.Now().UnixMilli()
	maxConn := asInt(req["maxConn"], forward.MaxConn)
	// B09-002：同 forwardCreate——maxConn 负值与 O5-006 同口径拒绝
	// （仅在本次显式提交时判定，存量负值做无关编辑不连坐）。
	if _, ok := req["maxConn"]; ok && maxConn < 0 {
		response.WriteJSON(w, response.ErrDefault("连接数限制不能小于0"))
		return
	}
	ipMaxConn := asInt(req["ipMaxConn"], forward.IPMaxConn)
	if ipMaxConn < 0 {
		ipMaxConn = 0
	}
	proxyProtocol := asInt(req["proxyProtocol"], forward.ProxyProtocol)
	proxyProtocolReceive := asInt(req["proxyProtocolReceive"], forward.ProxyProtocolReceive)
	proxyProtocolSend := asInt(req["proxyProtocolSend"], forward.ProxyProtocolSend)

	// GATE-F3（发版门项 5 观察定案）：切隧道是「先落库、后下发、失败
	// 补偿回滚」的非原子序列——落库到回滚之间 DB 处于已切换状态，
	// 而 allow 是现行 DB 的纯函数（buildKernelApplyPayload 现算），
	// 窗口内任何一次落地内核下发（漂移轮询、重连对账、其他操作触发
	// 的 applyKernel）都会把未提交口径的 allow 推给 agent；内核
	// config hash 又不涵盖 ports/allow，漂移轮询事后无法自纠。故
	// 失败回滚后须按回滚后 DB 对收集集补刷一次，与成功路径（函数尾
	// 漏斗收尾）对称。未切隧道的回滚不触发（allow 口径未变）。
	// T-001：回滚后补刷失败时回执须点名（回滚后内核仍按尝试态的
	// allow 下发）；闭包返回失败入站 ID，供三处失败返回点名。
	rollbackNote := ""
	rollbackAndRefreshWhitelist := func() (failed, pending []int64) {
		// X-R4-NEW-01：回滚重推的离线跳过须进 rollbackNote——DB 已回
		// 旧值、节点仍跑新配置，回执不得报"补偿已确认"；排期 30 秒
		// 重试，节点重连/重试后收敛。
		if skipped, err := h.rollbackForwardMutation(forward, oldPorts); err != nil {
			rollbackNote = "；补偿下发未确认: " + err.Error()
			if len(skipped) > 0 {
				rollbackNote += "；" + h.skippedNodesPendingReason(skipped, h.scheduleSkippedNodeRetries(skipped))
			}
		} else if len(skipped) > 0 {
			rollbackNote = "；" + h.skippedNodesPendingReason(skipped, h.scheduleSkippedNodeRetries(skipped))
		}
		if tunnelChanged {
			return h.refreshInboundWhitelists(tunnelSwitchInboundIDs)
		}
		return nil, nil
	}
	targetPolicy := forward.TargetPolicy
	if remoteAddrTargetsChanged(remoteAddr, forward.RemoteAddr) {
		targetPolicy = newForwardTargetPolicy(actorRole, h.allowLocalRemoteAddr())
	}
	if err := h.repo.UpdateForward(id, name, tunnelID, remoteAddr, strategy, now, newSpeedID, maxConn, ipMaxConn, newIPSpeedID, proxyProtocol, proxyProtocolReceive, proxyProtocolSend, targetPolicy); err != nil {
		respondInternalError(w, "forwardUpdate: UpdateForward failed", err)
		return
	}
	if hasInIP {
		err = h.replaceForwardPorts(id, tunnelID, port, inIp, oldPorts)
	} else if tunnelID != forward.TunnelID {
		err = h.replaceForwardPorts(id, tunnelID, port, "", oldPorts)
	} else {
		err = h.replaceForwardPortsPreservingInIP(id, tunnelID, port, oldPorts)
	}
	if err != nil {
		refreshFailed, refreshPending := rollbackAndRefreshWhitelist()
		// 与 CreateForwardTx 同口径：端口占用冲突回友好原文，
		// 其余仓储错误收口。
		if errors.Is(err, repo.ErrPortInUse) {
			refreshNote := ""
			if len(refreshFailed) > 0 || len(refreshPending) > 0 {
				refreshNote = "；" + strings.Join(whitelistRefreshNotes(refreshFailed, refreshPending), "；")
			}
			response.WriteJSON(w, response.Err(-2, err.Error()+refreshNote+rollbackNote))
			return
		}
		refreshNote := ""
		if len(refreshFailed) > 0 || len(refreshPending) > 0 {
			refreshNote = strings.Join(whitelistRefreshNotes(refreshFailed, refreshPending), "；")
		}
		respondInternalErrorWithNote(w, "forwardUpdate: replaceForwardPorts failed", err, refreshNote+rollbackNote)
		return
	}
	updatedForward, err := h.getForwardRecord(id)
	if err != nil {
		refreshFailed, refreshPending := rollbackAndRefreshWhitelist()
		refreshNote := ""
		if len(refreshFailed) > 0 || len(refreshPending) > 0 {
			refreshNote = strings.Join(whitelistRefreshNotes(refreshFailed, refreshPending), "；")
		}
		respondInternalErrorWithNote(w, "forwardUpdate: getForwardRecord failed", err, refreshNote+rollbackNote)
		return
	}
	warnings := make([]string, 0)
	if tunnelChanged && len(keptNodeIDs) > 0 {
		for _, nodeID := range keptNodeIDs {
			if delErr := h.deleteForwardServicesOnNodeBatch(forward, nodeID); delErr != nil {
				nodeLabel := fmt.Sprintf("%d", nodeID)
				if n, nErr := h.getNodeRecord(nodeID); nErr == nil && n != nil && strings.TrimSpace(n.Name) != "" {
					nodeLabel = strings.TrimSpace(n.Name)
				}
				warnings = append(warnings, fmt.Sprintf("节点 %s 清理旧转发监听失败: %v", nodeLabel, batchFailureErr(delErr)))
			}
		}
		time.Sleep(tunnelServiceBindRetryDelay)
	}

	// R20-X-01 ①：把更新前快照 forward 传给同步，让失势的 rule climiter
	// 在服务推送成功后删除。forward 自 resolveForwardAccess 取行后未
	// 被改动，仍是更新前值。
	syncWarnings, syncSkipped, err := h.syncForwardServicesWithWarnings(updatedForward, "UpdateService", true, forward)
	if err != nil {
		// T-001：回滚后补刷失败时回执须点名。
		refreshFailed, refreshPending := rollbackAndRefreshWhitelist()
		refreshNote := ""
		if len(refreshFailed) > 0 || len(refreshPending) > 0 {
			refreshNote = "；" + strings.Join(whitelistRefreshNotes(refreshFailed, refreshPending), "；")
		}
		if isRepoError(err) {
			respondInternalErrorWithNote(w, "forwardUpdate: sync services", err, refreshNote+rollbackNote)
			return
		}
		response.WriteJSON(w, response.ErrDefault(err.Error()+refreshNote+rollbackNote))
		return
	}
	// X-R4-NEW-01：入口离线跳过不是静默成功——回执标 pending 并排
	// 期 30 秒重试（appendSkippedPendingWarning），不计 success。
	warnings = append(warnings, h.appendSkippedPendingWarning(syncWarnings, syncSkipped)...)

	// Best-effort cleanup for old entry nodes after a successful tunnel switch.
	// Avoid cleaning nodes that are still used by the updated forward.
	if tunnelChanged && len(removedNodeIDs) > 0 {
		for _, nodeID := range removedNodeIDs {
			if delErr := h.deleteForwardServicesOnNodeBatch(forward, nodeID); delErr != nil {
				nodeLabel := fmt.Sprintf("%d", nodeID)
				if n, nErr := h.getNodeRecord(nodeID); nErr == nil && n != nil && strings.TrimSpace(n.Name) != "" {
					nodeLabel = strings.TrimSpace(n.Name)
				}
				warnings = append(warnings, fmt.Sprintf("节点 %s 清理旧隧道残留服务失败: %v", nodeLabel, batchFailureErr(delErr)))
			}
		}
	}
	// R3X-002（E3-01）：切隧道提交后的漏斗收尾——新旧两侧入站的
	// allow 均按现行 DB 重算（旧落地拨号地址收回、新落地加入），且
	// 该转发的 Managed relay 按新隧道口径重算 RemoteAddr（与批量
	// 换隧道的 recomputedRelayRemoteAddr 同一步骤，失败入 warnings
	// 不静默）。普通编辑（未切隧道）不触发。
	if tunnelChanged {
		// T-001：切隧道后白名单刷新失败进回执 warnings（下方漏斗）。
		if failed, pending := h.refreshInboundWhitelists(tunnelSwitchInboundIDs); len(failed) > 0 || len(pending) > 0 {
			warnings = append(warnings, whitelistRefreshNotes(failed, pending)...)
		}
		warnings = append(warnings, h.resyncManagedRelayRemoteAddrForForward(id)...)
	}
	if len(warnings) > 0 {
		response.WriteJSON(w, response.OK(map[string]interface{}{"warnings": warnings}))
		return
	}
	response.WriteJSON(w, response.OKEmpty())
}

func (h *Handler) forwardDelete(w http.ResponseWriter, r *http.Request) {
	id := idFromBody(r, w)
	if id <= 0 {
		return
	}
	forward, _, actorRole, err := h.resolveForwardAccess(r, id)
	if err != nil {
		if errors.Is(err, errForwardNotFound) {
			// X-P3-28（L-11-3，V-12）：不存在幂等成功。
			response.WriteJSON(w, response.OKEmpty())
			return
		}
		if respondInternalIfRepoError(w, "forwardDelete: resolveForwardAccess failed", err) {
			return
		}
		response.WriteJSON(w, response.Err(-2, err.Error()))
		return
	}
	// B1-NEW-03：过期门（收敛方向也与改动同口径，见
	// ensureUserForwardWriteAllowed）。
	if err := h.ensureUserForwardWriteAllowed(forward.UserID, forward.TunnelID, actorRole, time.Now().UnixMilli()); err != nil {
		if respondInternalIfRepoError(w, "forwardDelete: ensureUserForwardWriteAllowed failed", err) {
			return
		}
		response.WriteJSON(w, response.ErrDefault(err.Error()))
		return
	}
	// X-P2-3：删库前按 forwardID 反查 relay 的 InboundID，删后刷新白名单
	// （R3 批 4 起经共用漏斗 inboundIDsForForwards 收集，见
	// kernel_protect.go 的漏斗说明）。
	affectedInboundIDs := h.inboundIDsForForwards([]int64{id})
	var nftNodeID int64
	if nftMode, entryNodeIDs, modeErr := h.tunnelUsesNftables(forward.TunnelID); modeErr != nil {
		respondInternalError(w, "forwardDelete: tunnelUsesNftables failed", modeErr)
		return
	} else if nftMode {
		if len(entryNodeIDs) == 0 {
			response.WriteJSON(w, response.ErrDefault("nftables 转发缺少入口节点"))
			return
		}
		// R35-FIX-F01：遗留/竞态混合态下拒绝删除而不是报成功删库
		// （gost/realm 服务会残留监听）。
		if err := h.rejectMixedNftForwardState(forward.TunnelID, nftMode, entryNodeIDs); err != nil {
			if respondInternalIfRepoError(w, "forwardDelete: rejectMixedNftForwardState failed", err) {
				return
			}
			// C-3：混合拒绝同时建待清理台账行（重试环收敛），再回
			// 已入队回执；建行失败才回原拒绝。
			if isMixedNftForwardRejection(err) {
				if markErr := h.markMixedNftForwardPendingDelete(id, entryNodeIDs); markErr == nil {
					response.WriteJSON(w, response.Err(-2, mixedNftForwardQueuedMessage))
					return
				} else {
					log.Printf("forwardDelete: queue mixed forward failed forward_id=%d err=%v", id, markErr)
				}
			}
			response.WriteJSON(w, response.ErrDefault(err.Error()))
			return
		}
		nftNodeID = entryNodeIDs[0]
	} else if err := h.controlForwardServices(forward, "DeleteService", true); err != nil {
		if respondInternalIfRepoError(w, "forwardDelete: control services", err) {
			return
		}
		// EF-N3：离线错误转译成人话（节点名、不含 S-04、不含裸 ID），
		// 其余错误原样回。
		response.WriteJSON(w, response.ErrDefault(h.translateNodeOfflineError(err, nodeOfflineDelete).Error()))
		return
	}
	if nftNodeID > 0 {
		// R5-B3 D1-001 + D6: 数据面优先。先标记 pending（plan 构建排除该
		// 转发），再 reconcile 使规则下线；成功后删库。reconcile 失败则
		// 留在 pending，由后台 job 退避重试（D7），不删库、不硬失败。
		now := time.Now()
		if err := h.repo.MarkForwardPendingDelete(id, nftNodeID, now); err != nil {
			respondInternalError(w, "forwardDelete: MarkForwardPendingDelete failed", err)
			return
		}
		if err := h.reconcileNftablesNodeByRequest(nftNodeID); err != nil {
			response.WriteJSON(w, response.Err(-2, "节点不可达，转发已加入待清理队列，后台将自动重试"))
			return
		}
		if err := h.deleteForwardByID(id); err != nil {
			// D6: DB 写失败但数据面已变更（规则已下线）。记日志，靠下一次
			// reconcile 收敛；方向是“可用”而非“静默计费”，可接受。
			log.Printf("nftables forward delete failed op=db_delete_after_reconcile forward_id=%d err=%v", id, err)
			respondInternalError(w, "forwardDelete: deleteForwardByID failed", err)
			return
		}
		// T-001：刷新失败进回执 warning——删除本身已落库成功，但
		// 内核仍按旧名单放行。
		if failed, pending := h.refreshInboundWhitelists(affectedInboundIDs); len(failed) > 0 || len(pending) > 0 {
			response.WriteJSON(w, response.OKWithWarning(nil, whitelistRefreshWarning(failed, pending)))
			return
		}
		response.WriteJSON(w, response.OKEmpty())
		return
	}
	// gost 路径：数据面已先行（controlForwardServices），再删库；检查 DB 错误。
	if err := h.deleteForwardByID(id); err != nil {
		respondInternalError(w, "forwardDelete: deleteForwardByID failed", err)
		return
	}
	// T-001：同上。
	if failed, pending := h.refreshInboundWhitelists(affectedInboundIDs); len(failed) > 0 || len(pending) > 0 {
		response.WriteJSON(w, response.OKWithWarning(nil, whitelistRefreshWarning(failed, pending)))
		return
	}
	response.WriteJSON(w, response.OKEmpty())
}

func (h *Handler) forwardForceDelete(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		response.WriteJSON(w, response.ErrDefault("请求失败"))
		return
	}
	id := idFromBody(r, w)
	if id <= 0 {
		return
	}
	// R5-B3 D1-001 R5: force-delete 是管理员专属。
	operatorID, roleID, err := userRoleFromRequest(r)
	if err != nil {
		response.WriteJSON(w, response.Err(401, "无效的token或token已过期"))
		return
	}
	if roleID != 0 {
		response.WriteJSON(w, response.Err(403, "无权限"))
		return
	}
	// 绕过 ensureForwardAccessByActor 的 pending 过滤：force-delete 必须能
	// 找到 pending-delete 行。幂等口径见下方 X-P3-28（V-12）。
	forward, err := h.getForwardRecord(id)
	if err != nil {
		if errors.Is(err, errForwardNotFound) {
			// X-P3-28（L-11-3，V-12）：不存在幂等成功。
			response.WriteJSON(w, response.OKEmpty())
			return
		}
		respondInternalError(w, "forwardForceDelete", err)
		return
	}
	if forward == nil {
		// X-P3-28（L-11-3，V-12）：不存在幂等成功。
		response.WriteJSON(w, response.OKEmpty())
		return
	}

	// X-P2-3：删库前按 forwardID 反查 relay 的 InboundID，删后刷新白名单。
	affectedInboundIDs := h.inboundIDsForForward(id)
	// 审计所需：节点与端口（删库前采集，供残留规则人工清理）。
	residueHint := h.buildForwardResidueHint(forward)
	// R3-MR-01（机械复推新增点）：旧端口集读失败不得装空——空集
	// 会让下方 realm/gost 两路清理都打空集，而 cleanupSkipped
	// 仍为 false、回执裸 OK，与本函数 C1-01「清理未确认必须
	// warning」合同相撞。失败并入未确认判定、走既有警告通道。
	oldPorts, oldPortsErr := h.listForwardPorts(id)
	oldPortsReadFailed := oldPortsErr != nil
	if oldPortsReadFailed {
		log.Printf("force delete forward: list old ports failed forward_id=%d err=%v", id, oldPortsErr)
	}

	// DeleteForwardCascade 同步清理 forward / forward_port / nft_counter_state /
	// nft_rule_binding / nft_pending_delete（R5-B3 补充 A.3）。
	// R5-B3 D1-001 D7: 先删库（plan 不再含该转发），再 best-effort reconcile；
	// 节点不可达时规则残留，残留信息进审计日志供人工清理。
	if err := h.deleteForwardByID(id); err != nil {
		respondInternalError(w, "forwardForceDelete", err)
		return
	}
	// T-001：刷新失败进回执 warning——删除本身已落库成功，但内核
	// 仍按旧名单放行；与下方 cleanupSkipped 警告合并发出。
	var refreshFailed, refreshPending []int64
	refreshFailed, refreshPending = h.refreshInboundWhitelists(affectedInboundIDs)
	isRealm := false
	realmCleanupSkipped := false
	if tunnel, terr := h.getTunnelRecord(forward.TunnelID); terr == nil && tunnelIsRealm(tunnel) {
		// realm renders from the database: the forward drops out on the
		// next apply, now or when the node reconnects.
		// EF-R8 check: an offline-skipped node means node-side cleanup
		// is unconfirmed — route it into the C1-01 warning channel
		// below instead of silently returning bare OK. Confirm-pending
		// is not a skip and stays out of the warning.
		_, realmSkipped, _ := h.syncRealmNodes(forwardPortNodeIDs(oldPorts), nil)
		realmCleanupSkipped = len(realmSkipped) > 0
		isRealm = true
	}
	nftMode := false
	cleanupSkipped := realmCleanupSkipped
	if mode, entryNodeIDs, modeErr := h.tunnelUsesNftables(forward.TunnelID); modeErr == nil && mode {
		nftMode = true
		for _, nodeID := range entryNodeIDs {
			if err := h.reconcileNftablesNodeByRequest(nodeID); err != nil {
				cleanupSkipped = true
				log.Printf("audit op=force_delete_forward_reconcile_skipped forward_id=%d node_id=%d err=%v", id, nodeID, err)
			}
		}
	}
	if !isRealm && !nftMode {
		// R21-X-03 (F-03): gost 路径此前不发任何节点命令，服务仍监听、
		// limiter 仍被引用。与普通删转发同口径：逐节点 best-effort 下发
		// DeleteService + 按 ID 兜底的 DeleteCLimiters（经
		// deleteForwardServicesOnNodeBatch，与 R19-X-03 / R20-X-01 同漏斗）。
		// 节点离线时只记日志、不硬失败——force-delete 的语义即“强制”，
		// 残留待节点重连后面板清扫 / agent 自愈收敛。realm / nft 分支
		// 保持原样（两分支仍可同跑，本段只在两者皆否时执行）。
		for _, nodeID := range forwardPortNodeIDs(oldPorts) {
			if err := h.deleteForwardServicesOnNodeBatch(forward, nodeID); err != nil {
				cleanupSkipped = true
				log.Printf("audit op=force_delete_forward_cleanup_skipped forward_id=%d node_id=%d err=%v", id, nodeID, err)
			}
		}
	}
	log.Printf("audit op=force_delete_forward operator_id=%d forward_id=%d name=%q user_id=%d %s",
		operatorID, id, forward.Name, forward.UserID, residueHint)
	// C1-01：节点侧清理被跳过/失败时回执必须带警告——残留提示
	// 此前只进服务端日志，调用方收到裸 OKEmpty 会以为节点侧已
	// 清净；清理全数确认时维持原裸成功回执。
	// T-001：白名单刷新失败同口径合并进警告（见上方 refreshFailed）。
	if cleanupSkipped || oldPortsReadFailed || len(refreshFailed) > 0 || len(refreshPending) > 0 {
		warning := ""
		if cleanupSkipped || oldPortsReadFailed {
			warning = "转发已强制删除，但部分节点侧规则清理未确认（节点不可达或对账失败），残留规则需人工确认清理：" + residueHint
		}
		for _, note := range whitelistRefreshNotes(refreshFailed, refreshPending) {
			if warning != "" {
				warning += "；"
			}
			warning += note
		}
		response.WriteJSON(w, response.OKWithWarning(nil, warning))
		return
	}
	response.WriteJSON(w, response.OKEmpty())
}

// buildForwardResidueHint 生成 force-delete 审计中的残留规则提示：
// 节点名与端口，供节点不可达时人工清理。
func (h *Handler) buildForwardResidueHint(forward *forwardRecord) string {
	var sb strings.Builder
	if nftMode, entryNodeIDs, modeErr := h.tunnelUsesNftables(forward.TunnelID); modeErr == nil && nftMode && len(entryNodeIDs) > 0 {
		for _, nodeID := range entryNodeIDs {
			nodeLabel := fmt.Sprintf("%d", nodeID)
			if n, nErr := h.getNodeRecord(nodeID); nErr == nil && n != nil && strings.TrimSpace(n.Name) != "" {
				nodeLabel = strings.TrimSpace(n.Name)
			}
			fmt.Fprintf(&sb, "residue_node=%q ", nodeLabel)
		}
	}
	if ports, pErr := h.listForwardPorts(forward.ID); pErr == nil {
		for _, p := range ports {
			fmt.Fprintf(&sb, "residue_port=%d ", p.Port)
		}
	}
	sb.WriteString("residue_note=节点规则可能残留，需人工确认清理")
	return sb.String()
}

// translateNftSyncError 把 nft 同步失败转译成人话（EF-R5-NEW-01）：
// 节点不可达（SSH 拨号/连接被拒/超时等，见 isNodeUnreachableError）
// 时按 gost/realm 分支同口径走 translateNodeOfflineError；其他错误
// 原样硬返，不得把真实配置失败谎报成离线。
func (h *Handler) translateNftSyncError(err error, nodeID int64, action nodeOfflineAction) error {
	if err == nil {
		return nil
	}
	if !isNodeUnreachableError(err) {
		return err
	}
	return h.translateNodeOfflineError(&nodeOfflineError{nodeIDs: []int64{nodeID}}, action)
}

func (h *Handler) forwardPause(w http.ResponseWriter, r *http.Request) {
	id := idFromBody(r, w)
	if id <= 0 {
		return
	}
	forward, _, actorRole, err := h.resolveForwardAccess(r, id)
	if err != nil {
		if errors.Is(err, errForwardNotFound) {
			response.WriteJSON(w, response.ErrDefault("转发不存在"))
			return
		}
		if respondInternalIfRepoError(w, "forwardPause: resolveForwardAccess failed", err) {
			return
		}
		response.WriteJSON(w, response.Err(-2, err.Error()))
		return
	}
	// B1-NEW-03：过期门（收敛方向也与改动同口径，见
	// ensureUserForwardWriteAllowed）。
	if err := h.ensureUserForwardWriteAllowed(forward.UserID, forward.TunnelID, actorRole, time.Now().UnixMilli()); err != nil {
		if respondInternalIfRepoError(w, "forwardPause: ensureUserForwardWriteAllowed failed", err) {
			return
		}
		response.WriteJSON(w, response.ErrDefault(err.Error()))
		return
	}
	// S-05: nftables 模式下暂停必须真正使规则失效。
	// R5-B3 D1-012 + D6: 数据面优先。按“已暂停”意图生成 plan（不含该转发）
	// 先 reconcile，成功后再写 status=0；失败则 DB 保持 active。
	if nftMode, entryNodeIDs, modeErr := h.tunnelUsesNftables(forward.TunnelID); modeErr != nil {
		respondInternalError(w, "forwardPause: tunnelUsesNftables failed", modeErr)
		return
	} else if nftMode {
		if len(entryNodeIDs) == 0 {
			response.WriteJSON(w, response.ErrDefault("nftables 转发缺少入口节点"))
			return
		}
		// R35-FIX-F01：遗留/竞态混合态下拒绝暂停而不是报成功（gost/
		// realm 服务会继续监听、继续计费）。
		if err := h.rejectMixedNftForwardState(forward.TunnelID, nftMode, entryNodeIDs); err != nil {
			if respondInternalIfRepoError(w, "forwardPause: rejectMixedNftForwardState failed", err) {
				return
			}
			response.WriteJSON(w, response.ErrDefault(err.Error()))
			return
		}
		if err := h.syncNftablesNodeWithOverrides(entryNodeIDs[0], map[int64]bool{id: true}, nil); err != nil {
			if respondInternalIfRepoError(w, "forwardPause: sync nftables", err) {
				return
			}
			// EF-R5-NEW-01：nft 暂停离线时同样转译成人话（与 gost/
			// realm 分支的 translateNodeOfflineError 同口径），不
			// 得把 SSH 原文直接回给用户；非不可达错误仍原样硬返。
			response.WriteJSON(w, response.ErrDefault(h.translateNftSyncError(err, entryNodeIDs[0], nodeOfflinePause).Error()))
			return
		}
		if err := h.repo.UpdateForwardStatus(id, model.ForwardStatusPaused, time.Now().UnixMilli()); err != nil {
			// D6: DB 写失败但数据面已变更（规则已下线）。记日志，靠下一次
			// reconcile 收敛；方向是“可用”而非“静默计费”，可接受。
			log.Printf("nftables forward pause failed op=db_write_after_reconcile forward_id=%d err=%v", id, err)
			respondInternalError(w, "forwardPause: UpdateForwardStatus failed", err)
			return
		}
	} else {
		if err := h.controlForwardServices(forward, "PauseService", false); err != nil {
			if respondInternalIfRepoError(w, "forwardPause: control services", err) {
				return
			}
			// EF-N3：离线错误转译成人话（节点名、不含 S-04、不含裸 ID）。
			response.WriteJSON(w, response.ErrDefault(h.translateNodeOfflineError(err, nodeOfflinePause).Error()))
			return
		}
		if err := h.repo.UpdateForwardStatus(id, model.ForwardStatusPaused, time.Now().UnixMilli()); err != nil {
			log.Printf("forward pause failed op=db_write_after_dplane forward_id=%d err=%v", id, err)
			respondInternalError(w, "forwardPause: UpdateForwardStatus failed", err)
			return
		}
	}
	response.WriteJSON(w, response.OKEmpty())
}

func (h *Handler) forwardResetFlow(w http.ResponseWriter, r *http.Request) {
	id := idFromBody(r, w)
	if id <= 0 {
		return
	}
	forward, _, actorRole, err := h.resolveForwardAccess(r, id)
	if err != nil {
		if errors.Is(err, errForwardNotFound) {
			response.WriteJSON(w, response.ErrDefault("转发不存在"))
			return
		}
		if respondInternalIfRepoError(w, "forwardResetFlow: resolveForwardAccess failed", err) {
			return
		}
		response.WriteJSON(w, response.Err(-2, err.Error()))
		return
	}
	// B1-NEW-03：过期门（流量清零亦属写操作，与改动同口径）。
	if err := h.ensureUserForwardWriteAllowed(forward.UserID, forward.TunnelID, actorRole, time.Now().UnixMilli()); err != nil {
		if respondInternalIfRepoError(w, "forwardResetFlow: ensureUserForwardWriteAllowed failed", err) {
			return
		}
		response.WriteJSON(w, response.ErrDefault(err.Error()))
		return
	}
	if err := h.repo.ResetForwardFlow(id, time.Now().UnixMilli()); err != nil {
		respondInternalError(w, "forwardResetFlow: ResetForwardFlow failed", err)
		return
	}
	response.WriteJSON(w, response.OKEmpty())
}

// ensureTunnelEnabledForForward 是「使转发由暂停/停止转为运行」各入口
// 共用的隧道禁用门（R3 B08-001）：隧道不存在/已禁用即拒绝，与
// forwardCreate 的「隧道已禁用」同口径。此前恢复/批量恢复/批量重部署/
// 配额释放四面都漏了这道门，禁用隧道上的暂停转发可被重新激活且三引擎
// 后果分裂（gost 真下发、realm 被 override 强行恢复、nft 规则不生成但
// DB 假活）。四面共用本函数，不再各自漏检（闭合枚举见
// lanes/K6/r3/enumeration.md）。
func (h *Handler) ensureTunnelEnabledForForward(tunnelID int64) error {
	tunnel, err := h.getTunnelRecord(tunnelID)
	if err != nil {
		if isRepoError(err) {
			return err
		}
		return errTunnelNotFound
	}
	if tunnel.Status != 1 {
		return errors.New("隧道已禁用")
	}
	return nil
}

func (h *Handler) forwardResume(w http.ResponseWriter, r *http.Request) {
	id := idFromBody(r, w)
	if id <= 0 {
		return
	}
	forward, _, _, err := h.resolveForwardAccess(r, id)
	if err != nil {
		if errors.Is(err, errForwardNotFound) {
			response.WriteJSON(w, response.ErrDefault("转发不存在"))
			return
		}
		if respondInternalIfRepoError(w, "forwardResume: resolveForwardAccess failed", err) {
			return
		}
		response.WriteJSON(w, response.Err(-2, err.Error()))
		return
	}
	if err := h.ensureTunnelEnabledForForward(forward.TunnelID); err != nil {
		if respondInternalIfRepoError(w, "forwardResume tunnel lookup", err) {
			return
		}
		response.WriteJSON(w, response.ErrDefault(err.Error()))
		return
	}
	now := time.Now().UnixMilli()
	// F2-05：恢复与创建共用条数竞态面——预检与状态激活之间持
	// per-user 配额执法锁串行化（defer 至函数尾，覆盖
	// ActivateForwardIfNotPending 的落库点）。
	unlockQuota := h.lockUserQuotaEnforcement(forward.UserID)
	defer unlockQuota()
	if err := h.ensureUserTunnelForwardAllowed(forward.UserID, forward.TunnelID, now); err != nil {
		if respondInternalIfRepoError(w, "forwardResume: ensureUserTunnelForwardAllowed failed", err) {
			return
		}
		response.WriteJSON(w, response.ErrDefault(err.Error()))
		return
	}
	// S-05: nftables 模式下恢复必须真正加回规则。
	// R5-B3 D1-012 + D6: 数据面优先。按“已恢复”意图生成 plan（含该转发）
	// 先 reconcile，成功后再写 status=1；失败则 DB 保持 paused，无黑洞。
	if nftMode, entryNodeIDs, modeErr := h.tunnelUsesNftables(forward.TunnelID); modeErr != nil {
		respondInternalError(w, "forwardResume: tunnelUsesNftables failed", modeErr)
		return
	} else if nftMode {
		if len(entryNodeIDs) == 0 {
			response.WriteJSON(w, response.ErrDefault("nftables 转发缺少入口节点"))
			return
		}
		// R35-FIX-F01：遗留/竞态混合态下拒绝恢复而不是报成功（nft
		// 规则与 gost/realm 服务会双份下发）。
		if err := h.rejectMixedNftForwardState(forward.TunnelID, nftMode, entryNodeIDs); err != nil {
			if respondInternalIfRepoError(w, "forwardResume: rejectMixedNftForwardState failed", err) {
				return
			}
			response.WriteJSON(w, response.ErrDefault(err.Error()))
			return
		}
		if err := h.syncNftablesNodeWithOverrides(entryNodeIDs[0], nil, []*forwardRecord{forward}); err != nil {
			if respondInternalIfRepoError(w, "forwardResume: sync nftables", err) {
				return
			}
			// EF-R5-NEW-01：nft 恢复离线时同样转译成人话；恢复文案
			// 按转发当前状态选（EF-R4-NEW-08 同口径），非不可达
			// 错误仍原样硬返。
			resumeAction := nodeOfflineResume
			if forward.Status != model.ForwardStatusPaused {
				resumeAction = nodeOfflineResumeActive
			}
			response.WriteJSON(w, response.ErrDefault(h.translateNftSyncError(err, entryNodeIDs[0], resumeAction).Error()))
			return
		}
		if err := h.ActivateForwardIfNotPending(id, now); err != nil {
			log.Printf("nftables forward resume failed op=db_write_after_reconcile forward_id=%d err=%v", id, err)
			if respondInternalIfRepoError(w, "forwardResume: ActivateForwardIfNotPending failed", err) {
				return
			}
			response.WriteJSON(w, response.Err(-2, err.Error()))
			return
		}
	} else {
		if err := h.controlForwardServices(forward, "ResumeService", false); err != nil {
			if respondInternalIfRepoError(w, "forwardResume: control services", err) {
				return
			}
			// EF-N3：离线错误转译成人话（节点名、不含 S-04、不含裸 ID）。
			// EF-R4-NEW-08：恢复失败的文案按转发当前状态选——只有
			// 已暂停的转发才说“仍处于暂停”，从未暂停的转发不得谎称暂停。
			resumeAction := nodeOfflineResume
			if forward.Status != model.ForwardStatusPaused {
				resumeAction = nodeOfflineResumeActive
			}
			response.WriteJSON(w, response.ErrDefault(h.translateNodeOfflineError(err, resumeAction).Error()))
			return
		}
		if err := h.ActivateForwardIfNotPending(id, now); err != nil {
			log.Printf("forward resume failed op=db_write_after_dplane forward_id=%d err=%v", id, err)
			if respondInternalIfRepoError(w, "forwardResume: ActivateForwardIfNotPending failed", err) {
				return
			}
			response.WriteJSON(w, response.Err(-2, err.Error()))
			return
		}
	}
	response.WriteJSON(w, response.OKEmpty())
}

func (h *Handler) forwardDiagnose(w http.ResponseWriter, r *http.Request) {
	// R8-T-05: see tunnelDiagnose.
	extendWriteDeadline(w, diagnosisWriteDeadline)
	id := asInt64FromBodyKey(r, w, "forwardId")
	if id <= 0 {
		return
	}
	forward, _, actorRole, err := h.resolveForwardAccess(r, id)
	if err != nil {
		if errors.Is(err, errForwardNotFound) {
			response.WriteJSON(w, response.ErrDefault("转发不存在"))
			return
		}
		if respondInternalIfRepoError(w, "forwardDiagnose: resolveForwardAccess failed", err) {
			return
		}
		response.WriteJSON(w, response.Err(-2, err.Error()))
		return
	}
	// B1-NEW-03：过期门（诊断亦属写侧操作面，与改动同口径）。
	if err := h.ensureUserForwardWriteAllowed(forward.UserID, forward.TunnelID, actorRole, time.Now().UnixMilli()); err != nil {
		if respondInternalIfRepoError(w, "forwardDiagnose: ensureUserForwardWriteAllowed failed", err) {
			return
		}
		response.WriteJSON(w, response.ErrDefault(err.Error()))
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), diagnosisRequestTimeout)
	defer cancel()
	payload, err := h.diagnoseForwardRuntime(ctx, forward)
	if err != nil {
		if respondInternalIfRepoError(w, "forwardDiagnose: diagnoseForwardRuntime failed", err) {
			return
		}
		if strings.Contains(err.Error(), "不存在") || strings.Contains(err.Error(), "不能为空") || strings.Contains(err.Error(), "错误") {
			response.WriteJSON(w, response.ErrDefault(err.Error()))
			return
		}
		response.WriteJSON(w, response.Err(-2, err.Error()))
		return
	}
	response.WriteJSON(w, response.OK(payload))
}

func (h *Handler) forwardUpdateOrder(w http.ResponseWriter, r *http.Request) {
	// R5-B2 A-002: 补归属检查。此前无任何鉴权，用户 A 可改用户 B 的转发排序。
	if r.Method != http.MethodPost {
		response.WriteJSON(w, response.ErrDefault("请求失败"))
		return
	}
	actorUserID, actorRole, err := userRoleFromRequest(r)
	if err != nil {
		response.WriteJSON(w, response.Err(401, "无效的token或token已过期"))
		return
	}
	var req struct {
		Forwards []struct {
			ID  int64 `json:"id"`
			Inx int   `json:"inx"`
		} `json:"forwards"`
	}
	if err := decodeJSON(r.Body, &req); err != nil {
		response.WriteJSON(w, response.ErrDefault("请求参数错误"))
		return
	}
	// C1-04：本面两段循环逐条归属校验＋逐条 UPDATE（任意登录用户
	// 可达、工作量翻倍），条目数同口径计数帽（见 maxBatchIDs；本
	// 面不去重，按提交条数计）。
	if !checkBatchIDsCap(w, len(req.Forwards)) {
		return
	}
	// B08-002：两段式——先全量校验所有条目的归属/存在性，全部通过
	// 后才逐条落库。旧实现单循环内「校验一条、写一条」，中途某条
	// 不存在即报错返回，但排在它前面的条目排序已落库，前端按失败
	// 处理与实际状态不一致。落库阶段逐条检查 UpdateForwardOrder
	// 的返回 error（旧实现连同 repo 层一并吞错），写失败即报错；
	// 此阶段的失败只剩真实 DB 错误，不再有「不存在」形态。
	for _, f := range req.Forwards {
		forward, accessErr := h.ensureForwardAccessByActor(actorUserID, actorRole, f.ID)
		if accessErr != nil {
			if errors.Is(accessErr, errForwardNotFound) {
				response.WriteJSON(w, response.ErrDefault("转发不存在"))
			} else if respondInternalIfRepoError(w, "forwardUpdateOrder: ensureForwardAccessByActor failed", accessErr) {
				// 已按通用文案回执。
			} else {
				response.WriteJSON(w, response.Err(-2, accessErr.Error()))
			}
			return
		}
		// B1-NEW-03：过期门（排序亦属写操作，与改动同口径）。
		if err := h.ensureUserForwardWriteAllowed(forward.UserID, forward.TunnelID, actorRole, time.Now().UnixMilli()); err != nil {
			if respondInternalIfRepoError(w, "forwardUpdateOrder: ensureUserForwardWriteAllowed failed", err) {
				// 已按通用文案回执。
			} else {
				response.WriteJSON(w, response.ErrDefault(err.Error()))
			}
			return
		}
	}
	now := time.Now().UnixMilli()
	for _, f := range req.Forwards {
		if err := h.repo.UpdateForwardOrder(f.ID, f.Inx, now); err != nil {
			respondInternalError(w, "forwardUpdateOrder: UpdateForwardOrder failed", err)
			return
		}
	}
	response.WriteJSON(w, response.OKEmpty())
}

// nftDeleteOutcome 是按节点聚合的 nft 删除结果。
type nftDeleteOutcome int

const (
	nftDeleteOK nftDeleteOutcome = iota
	nftDeletePending
	nftDeleteFailed
)

// reconcileGroupedNftDeletes 按节点聚合执行 nft 删除：每节点只 reconcile 一次
// （R5-B3 D1-001）。调用方须已将 forward 标记为 pending。reconcile 成功则删库，
// 失败则整组留在 pending 由后台 job 退避重试。返回每条 forward 的结果。
func (h *Handler) reconcileGroupedNftDeletes(groups map[int64][]int64) map[int64]nftDeleteOutcome {
	outcomes := make(map[int64]nftDeleteOutcome, len(groups))
	for nodeID, groupIDs := range groups {
		if err := h.reconcileNftablesNodeByRequest(nodeID); err != nil {
			for _, id := range groupIDs {
				outcomes[id] = nftDeletePending
			}
			continue
		}
		for _, id := range groupIDs {
			if err := h.deleteForwardByID(id); err != nil {
				log.Printf("nftables forward delete failed op=db_delete_after_reconcile forward_id=%d err=%v", id, err)
				outcomes[id] = nftDeleteFailed
				continue
			}
			outcomes[id] = nftDeleteOK
		}
	}
	return outcomes
}

func (h *Handler) forwardBatchDelete(w http.ResponseWriter, r *http.Request) {
	ids, invalidIDs := idsFromBodyWithInvalid(r, w)
	if ids == nil {
		return
	}
	actorUserID, actorRole, err := userRoleFromRequest(r)
	if err != nil {
		response.WriteJSON(w, response.Err(401, "无效的token或token已过期"))
		return
	}
	s := 0
	f := 0
	failures := make([]batchFailureDetail, 0)
	pending := make([]batchFailureDetail, 0)
	// B08-003：id<=0 与不存在 id 同口径计入 failures，不再静默吞。
	for _, badID := range invalidIDs {
		f++
		failures = appendBatchFailureReason(failures, badID, "", "无效的转发ID")
	}
	// X-P2-3：删库前按 forwardID 反查 relay 的 InboundID（并集），删后刷新
	// 白名单。刷新按当前 DB 重算：仅已删转发掉出 allow，pending/失败项
	// 的行仍在库、口径不变。
	var affectedInboundIDs []int64
	for _, id := range ids {
		affectedInboundIDs = append(affectedInboundIDs, h.inboundIDsForForward(id)...)
	}
	// R5-B3 D1-001: nft 删除按节点聚合，一节点只 reconcile 一次。
	nftGroups := make(map[int64][]int64)
	nftNames := make(map[int64]string)
	for _, id := range ids {
		forward, accessErr := h.ensureForwardAccessByActor(actorUserID, actorRole, id)
		if accessErr != nil {
			f++
			failures = appendBatchFailure(failures, id, "", batchFailureErr(accessErr))
			continue
		}
		// B1-NEW-03：过期门（批量删除亦与改动同口径，逐条记失败）。
		if err := h.ensureUserForwardWriteAllowed(forward.UserID, forward.TunnelID, actorRole, time.Now().UnixMilli()); err != nil {
			f++
			failures = appendBatchFailure(failures, id, forward.Name, batchFailureErr(err))
			continue
		}
		if nftMode, entryNodeIDs, modeErr := h.tunnelUsesNftables(forward.TunnelID); modeErr != nil {
			f++
			failures = appendBatchFailure(failures, id, forward.Name, batchFailureErr(markRepoError(modeErr)))
			continue
		} else if nftMode {
			if len(entryNodeIDs) == 0 {
				f++
				failures = appendBatchFailureReason(failures, id, forward.Name, "nftables 转发缺少入口节点")
				continue
			}
			// R35-FIX-F01：遗留/竞态混合态下记失败而不是先标记 pending
			// 再报成功（gost/realm 服务会残留监听）。
			if err := h.rejectMixedNftForwardState(forward.TunnelID, nftMode, entryNodeIDs); err != nil {
				// C-3：混合拒绝同时建待清理台账行，记 pending 而不是
				// 失败（重试环收敛）；建行失败才记失败。
				if isMixedNftForwardRejection(err) {
					if markErr := h.markMixedNftForwardPendingDelete(id, entryNodeIDs); markErr == nil {
						pending = append(pending, batchFailureDetail{
							ID:     id,
							Name:   forward.Name,
							Reason: "混合态，已加入待清理队列，后台将自动重试",
						})
						continue
					} else {
						log.Printf("forwardBatchDelete: queue mixed forward failed forward_id=%d err=%v", id, markErr)
					}
				}
				f++
				failures = appendBatchFailure(failures, id, forward.Name, batchFailureErr(err))
				continue
			}
			// D6: 先标记 pending，再按节点聚合 reconcile。
			if err := h.repo.MarkForwardPendingDelete(id, entryNodeIDs[0], time.Now()); err != nil {
				f++
				failures = appendBatchFailure(failures, id, forward.Name, batchFailureErr(markRepoError(err)))
				continue
			}
			nftGroups[entryNodeIDs[0]] = append(nftGroups[entryNodeIDs[0]], id)
			nftNames[id] = forward.Name
		} else if err := h.controlForwardServices(forward, "DeleteService", true); err != nil {
			f++
			// EF-N3：离线错误进批量回执前转译成人话（节点名、不含 S-04）。
			failures = appendBatchFailure(failures, id, forward.Name, h.translateNodeOfflineError(err, nodeOfflineDelete))
			continue
		} else if err := h.deleteForwardByID(id); err != nil {
			f++
			// C1-01：删除链的仓储/基础设施失败不进回执原文；仅
			// 「删除处理中」哨兵是用户可见的业务原因。
			reasonErr := err
			if !errors.Is(err, errForwardPendingDelete) {
				reasonErr = errors.New("内部错误，请稍后重试")
			}
			failures = appendBatchFailure(failures, id, forward.Name, reasonErr)
			continue
		} else {
			s++
		}
	}
	// 每节点一次 reconcile；成功则删库，失败则整组留 pending（R4：成功项不回滚）。
	outcomes := h.reconcileGroupedNftDeletes(nftGroups)
	for _, groupIDs := range nftGroups {
		for _, id := range groupIDs {
			switch outcomes[id] {
			case nftDeleteOK:
				s++
			case nftDeletePending:
				pending = append(pending, batchFailureDetail{
					ID:     id,
					Name:   nftNames[id],
					Reason: "节点不可达，已加入待清理队列，后台将自动重试",
				})
			default:
				f++
				failures = appendBatchFailureReason(failures, id, nftNames[id], "删除数据库记录失败")
			}
		}
	}
	// T-001：刷新失败进批量回执 warnings——删除本身已落库成功，
	// 但内核仍按旧名单放行。
	var batchWarnings []string
	if failed, pending := h.refreshInboundWhitelists(affectedInboundIDs); len(failed) > 0 || len(pending) > 0 {
		batchWarnings = append(batchWarnings, whitelistRefreshNotes(failed, pending)...)
	}
	response.WriteJSON(w, response.OK(batchOperationResult{
		SuccessCount: s,
		FailCount:    f,
		Failures:     failures,
		PendingCount: len(pending),
		Pending:      pending,
		Warnings:     batchWarnings,
	}))
}

func (h *Handler) forwardBatchPause(w http.ResponseWriter, r *http.Request) {
	h.batchForwardPauseResume(w, r, "pause")
}

func (h *Handler) forwardBatchResume(w http.ResponseWriter, r *http.Request) {
	h.batchForwardPauseResume(w, r, "resume")
}

// batchForwardPauseResume 是批量暂停/恢复的统一实现（R5-B3 D1-012）。
// nft 转发按 D6 数据面优先：按节点聚合，一节点只 reconcile 一次，成功后才写 DB。
// gost 转发保持原语义（先动数据面后写库），仅补齐 DB 错误检查。
func (h *Handler) batchForwardPauseResume(w http.ResponseWriter, r *http.Request, action string) {
	ids, invalidIDs := idsFromBodyWithInvalid(r, w)
	if ids == nil {
		return
	}
	actorUserID, actorRole, err := userRoleFromRequest(r)
	if err != nil {
		response.WriteJSON(w, response.Err(401, "无效的token或token已过期"))
		return
	}
	targetStatus := model.ForwardStatusPaused
	serviceCmd := "PauseService"
	// EF-N3：批量暂停/恢复的离线转译口径与单条一致。
	offlineAction := nodeOfflinePause
	if action == "resume" {
		targetStatus = model.ForwardStatusActive
		serviceCmd = "ResumeService"
		offlineAction = nodeOfflineResume
	}
	s := 0
	f := 0
	now := time.Now().UnixMilli()
	failures := make([]batchFailureDetail, 0)
	// B08-003：id<=0 与不存在 id 同口径计入 failures，不再静默吞。
	for _, badID := range invalidIDs {
		f++
		failures = appendBatchFailureReason(failures, badID, "", "无效的转发ID")
	}
	type nftIntent struct {
		exclude map[int64]bool
		include []*forwardRecord
		names   map[int64]string
		// EF-R5-NEW-01：恢复失败文案按条选（EF-R4-NEW-08 同口径），
		// 分组 reconcile 失败时须按各转发当前 status 选 resume 文案。
		statuses map[int64]int
	}
	nftGroups := make(map[int64]*nftIntent)
	// R3 B08-002：nft 意图项的 status 写入推迟到分组 reconcile 之后，
	// 批前 DB 计数会被同批多条共享。恢复判定通过的 nft 意图项按
	// （用户）与（用户，隧道）两维度预留名额，后续条目的 Num 判定
	// 把预留计入；gost 条目即时写库、计数实时可见，不占预留。
	type numReservationKey struct{ userID, tunnelID int64 }
	reservedByUser := make(map[int64]int64)
	reservedByUserTunnel := make(map[numReservationKey]int64)
	for _, id := range ids {
		forward, accessErr := h.ensureForwardAccessByActor(actorUserID, actorRole, id)
		if accessErr != nil {
			f++
			failures = appendBatchFailure(failures, id, "", batchFailureErr(accessErr))
			continue
		}
		resKey := numReservationKey{userID: forward.UserID, tunnelID: forward.TunnelID}
		if action == "resume" {
			// R3 B08-001：与单条恢复共用隧道禁用门，逐条记失败。
			if err := h.ensureTunnelEnabledForForward(forward.TunnelID); err != nil {
				f++
				failures = appendBatchFailure(failures, id, forward.Name, err)
				continue
			}
			if err := h.ensureUserTunnelForwardAllowedWithReserved(forward.UserID, forward.TunnelID, now, reservedByUser[forward.UserID], reservedByUserTunnel[resKey]); err != nil {
				f++
				failures = appendBatchFailure(failures, id, forward.Name, batchFailureErr(err))
				continue
			}
		} else {
			// B1-NEW-03：过期门（批量暂停亦与改动同口径；恢复面
			// 已由上方 ensureUserTunnelForwardAllowedWithReserved
			// 全门覆盖，不重复判）。
			if err := h.ensureUserForwardWriteAllowed(forward.UserID, forward.TunnelID, actorRole, now); err != nil {
				f++
				failures = appendBatchFailure(failures, id, forward.Name, batchFailureErr(err))
				continue
			}
		}
		nftMode, entryNodeIDs, modeErr := h.tunnelUsesNftables(forward.TunnelID)
		if modeErr != nil {
			f++
			failures = appendBatchFailure(failures, id, forward.Name, batchFailureErr(markRepoError(modeErr)))
			continue
		}
		if nftMode {
			if len(entryNodeIDs) == 0 {
				f++
				failures = appendBatchFailureReason(failures, id, forward.Name, "nftables 转发缺少入口节点")
				continue
			}
			// R35-FIX-F01：遗留/竞态混合态下记失败而不是进 nft 分组
			// 后报成功（另一引擎的服务不会被暂停/恢复）。
			if err := h.rejectMixedNftForwardState(forward.TunnelID, nftMode, entryNodeIDs); err != nil {
				f++
				failures = appendBatchFailure(failures, id, forward.Name, batchFailureErr(err))
				continue
			}
			intent, ok := nftGroups[entryNodeIDs[0]]
			if !ok {
				intent = &nftIntent{exclude: make(map[int64]bool), names: make(map[int64]string), statuses: make(map[int64]int)}
				nftGroups[entryNodeIDs[0]] = intent
			}
			if action == "pause" {
				intent.exclude[id] = true
			} else {
				intent.include = append(intent.include, forward)
				// R3 B08-002：意图项已通过 Num 判定但尚未写库，
				// 预留名额供同批后续条目计数（见循环前注释）。
				reservedByUser[forward.UserID]++
				reservedByUserTunnel[resKey]++
			}
			intent.names[id] = forward.Name
			intent.statuses[id] = forward.Status
			continue
		}
		if err := h.controlForwardServices(forward, serviceCmd, false); err != nil {
			f++
			// EF-N3：离线错误进批量回执前转译成人话（节点名、不含 S-04）。
			// EF-R4-NEW-08：与单条恢复同口径——按转发当前状态选
			// resume 文案，未暂停的转发不得谎称“仍处于暂停”。
			offlineActionForForward := offlineAction
			if offlineAction == nodeOfflineResume && forward.Status != model.ForwardStatusPaused {
				offlineActionForForward = nodeOfflineResumeActive
			}
			failures = appendBatchFailure(failures, id, forward.Name, h.translateNodeOfflineError(err, offlineActionForForward))
			continue
		}
		var statusErr error
		if targetStatus == model.ForwardStatusActive {
			statusErr = h.ActivateForwardIfNotPending(id, now)
		} else {
			statusErr = markRepoError(h.repo.UpdateForwardStatus(id, targetStatus, now))
		}
		if statusErr != nil {
			log.Printf("forward batch %s failed op=db_write_after_dplane forward_id=%d err=%v", action, id, statusErr)
			f++
			failures = appendBatchFailure(failures, id, forward.Name, batchFailureErr(statusErr))
		} else {
			s++
		}
	}
	// nft：每节点一次 reconcile，成功后写 DB；失败则整组 DB 不动。
	for nodeID, intent := range nftGroups {
		if err := h.syncNftablesNodeWithOverrides(nodeID, intent.exclude, intent.include); err != nil {
			for id, name := range intent.names {
				f++
				// EF-R5-NEW-01：批量 nft 组离线时同样转译成人话
				// （与 gost/realm 批量分支同口径）；恢复按各转发
				// 当前 status 选文案，非不可达错误仍原样硬返。
				batchAction := offlineAction
				if batchAction == nodeOfflineResume && intent.statuses[id] != model.ForwardStatusPaused {
					batchAction = nodeOfflineResumeActive
				}
				failures = appendBatchFailureReason(failures, id, name, h.translateNftSyncError(err, nodeID, batchAction).Error())
			}
			continue
		}
		for id, name := range intent.names {
			var statusErr error
			if targetStatus == model.ForwardStatusActive {
				statusErr = h.ActivateForwardIfNotPending(id, now)
			} else {
				statusErr = markRepoError(h.repo.UpdateForwardStatus(id, targetStatus, now))
			}
			if statusErr != nil {
				log.Printf("nftables forward batch %s failed op=db_write_after_reconcile forward_id=%d err=%v", action, id, statusErr)
				f++
				failures = appendBatchFailure(failures, id, name, batchFailureErr(statusErr))
				continue
			}
			s++
		}
	}
	response.WriteJSON(w, response.OK(batchOperationResult{SuccessCount: s, FailCount: f, Failures: failures}))
}

func (h *Handler) forwardBatchRedeploy(w http.ResponseWriter, r *http.Request) {
	ids, invalidIDs := idsFromBodyWithInvalid(r, w)
	if ids == nil {
		return
	}
	actorUserID, actorRole, err := userRoleFromRequest(r)
	if err != nil {
		response.WriteJSON(w, response.Err(401, "无效的token或token已过期"))
		return
	}
	s := 0
	f := 0
	failures := make([]batchFailureDetail, 0)
	batchWarnings := make([]string, 0)
	// X-R4-NEW-01：离线跳过不计 success、不计 fail——计 pending
	// （与 tunnelBatchRedeploy 同形，见下方两分支）。
	pending := 0
	pendingList := make([]batchFailureDetail, 0)
	// B08-003：id<=0 与不存在 id 同口径计入 failures，不再静默吞。
	for _, badID := range invalidIDs {
		f++
		failures = appendBatchFailureReason(failures, badID, "", "无效的转发ID")
	}
	for _, id := range ids {
		forward, accessErr := h.ensureForwardAccessByActor(actorUserID, actorRole, id)
		if accessErr != nil {
			f++
			failures = appendBatchFailure(failures, id, "", batchFailureErr(accessErr))
			continue
		}
		// B1-NEW-03：过期门（重下发把服务重新推到节点，与恢复同
		// 属写操作面，逐条记失败）。
		if err := h.ensureUserForwardWriteAllowed(forward.UserID, forward.TunnelID, actorRole, time.Now().UnixMilli()); err != nil {
			f++
			failures = appendBatchFailure(failures, id, forward.Name, batchFailureErr(err))
			continue
		}
		// R3 B08-001：重部署会把转发服务重新下发到节点，与恢复同属
		// 「转入运行」面，同步前共用隧道禁用门，逐条记失败。
		if err := h.ensureTunnelEnabledForForward(forward.TunnelID); err != nil {
			f++
			failures = appendBatchFailure(failures, id, forward.Name, err)
			continue
		}
		if nftMode, entryNodeIDs, modeErr := h.tunnelUsesNftables(forward.TunnelID); modeErr != nil {
			f++
			failures = appendBatchFailure(failures, id, forward.Name, batchFailureErr(markRepoError(modeErr)))
			continue
		} else if nftMode {
			if len(entryNodeIDs) == 0 {
				f++
				failures = appendBatchFailureReason(failures, id, forward.Name, "nftables 转发缺少入口节点")
				continue
			}
			// R35-FIX-F01：遗留/竞态混合态下记失败而不是 reconcile
			// 首节点后报成功（其余入口的服务不会被重推）。
			if err := h.rejectMixedNftForwardState(forward.TunnelID, nftMode, entryNodeIDs); err != nil {
				f++
				failures = appendBatchFailure(failures, id, forward.Name, batchFailureErr(err))
				continue
			}
			if err := h.reconcileNftablesNodeByRequest(entryNodeIDs[0]); err != nil {
				// X-R4-NEW-01（与 tunnelBatchRedeploy nft 分支同形）：
				// nft 节点离线/不可达不是失败——计 pending + 警告 +
				// 30 秒重试排期（自动 reconcile 兜底收敛），不再计入 fail。
				if isNodeUnreachableError(err) {
					skipped := []int64{entryNodeIDs[0]}
					queued := h.scheduleSkippedNodeRetries(skipped)
					reason := h.skippedNodesPendingReason(skipped, queued)
					batchWarnings = append(batchWarnings, reason)
					pending++
					pendingList = append(pendingList, batchFailureDetail{ID: id, Name: forward.Name, Reason: reason})
					continue
				}
				f++
				failures = appendBatchFailure(failures, id, forward.Name, err)
			} else {
				s++
			}
			continue
		}
		syncWarnings, syncSkipped, err := h.syncForwardServicesWithWarnings(forward, "UpdateService", true)
		batchWarnings = append(batchWarnings, syncWarnings...)
		// X-R5-NEW-01：硬失败同回跳过集一并收口——先并集、后判 err
		// （与 retargetRelays / syncRelayProxyProtocol / 3 个 resync
		// 同口径）。err 分支丢弃 syncSkipped 会使跳过节点既无 pending
		// 行也无 30 秒重试，一直滞留到下一次手动重推。
		if len(syncSkipped) > 0 {
			// X-R4-NEW-01：离线跳过不计 success——计 pending + 警告
			// + 30 秒重试排期。在线超时同样无重连事件，全靠本排期收敛。
			queued := h.scheduleSkippedNodeRetries(syncSkipped)
			reason := h.skippedNodesPendingReason(syncSkipped, queued)
			batchWarnings = append(batchWarnings, reason)
			pending++
			pendingList = append(pendingList, batchFailureDetail{ID: id, Name: forward.Name, Reason: reason})
		}
		if err != nil {
			f++
			failures = appendBatchFailure(failures, id, forward.Name, err)
		} else if len(syncSkipped) == 0 {
			s++
		}
	}
	response.WriteJSON(w, response.OK(batchOperationResult{SuccessCount: s, FailCount: f, Failures: failures, Warnings: batchWarnings, PendingCount: pending, Pending: pendingList}))
}

func (h *Handler) forwardBatchChangeTunnel(w http.ResponseWriter, r *http.Request) {
	if !requirePost(w, r) {
		return
	}
	var req struct {
		ForwardIDs     []int64 `json:"forwardIds"`
		TargetTunnelID int64   `json:"targetTunnelId"`
	}
	if err := decodeJSON(r.Body, &req); err != nil || req.TargetTunnelID <= 0 {
		response.WriteJSON(w, response.ErrDefault("请求参数错误"))
		return
	}
	// C6-01：ForwardIDs 的 valid 条目先去重（与 idsFromBodyWithInvalid
	// 同口径）——重复 id 第二条必然命中下方「规则已在目标隧道中」
	// 记一条与实际副作用相反的假失败；invalid 条目仍逐条计失败。
	req.ForwardIDs = dedupeValidBatchIDs(req.ForwardIDs)
	// R10-08：本面自有字段不走 idsFromBody 系，去重后同口径计数
	// 帽（见 maxBatchIDs；invalid 条目逐条计失败、同属工作量，
	// 与 idsFromBodyWithInvalid 的合计口径一致）。
	if !checkBatchIDsCap(w, len(req.ForwardIDs)) {
		return
	}
	actorUserID, actorRole, err := userRoleFromRequest(r)
	if err != nil {
		response.WriteJSON(w, response.Err(401, "无效的token或token已过期"))
		return
	}
	if err := h.ensureTunnelPermission(actorUserID, actorRole, req.TargetTunnelID); err != nil {
		if respondInternalIfRepoError(w, "forwardBatchChangeTunnel: ensureTunnelPermission failed", err) {
			return
		}
		response.WriteJSON(w, response.ErrDefault(err.Error()))
		return
	}
	targetTunnel, err := h.getTunnelRecord(req.TargetTunnelID)
	if err != nil {
		response.WriteJSON(w, response.ErrDefault("目标隧道不存在"))
		return
	}
	if targetTunnel.Status != 1 {
		response.WriteJSON(w, response.ErrDefault("目标隧道已禁用"))
		return
	}
	success := 0
	fail := 0
	failures := make([]batchFailureDetail, 0)
	batchWarnings := make([]string, 0)
	// X-R4-NEW-01：离线跳过不计 success、不计 fail——计 pending
	// （与 forwardBatchRedeploy / tunnelBatchRedeploy 同形）。
	pending := 0
	pendingList := make([]batchFailureDetail, 0)
	// R2X-008（E2-01）：逐 forward 在换隧道之前以 inboundIDsForForward
	// 收集受影响入站（换隧道后拨号节点集变化），成功后统一刷新白名单。
	var changedInboundIDs []int64
	// GATE-F3：已落库后下发失败而回滚的条目同样要刷新——回滚前窗口内
	// 的并发下发可能已把未提交口径的 allow 推给 agent（与 forwardUpdate
	// 同型），其收集集单列，循环后按最终 DB 一并补刷。
	var failedInboundIDs []int64
	for _, id := range req.ForwardIDs {
		if id <= 0 {
			// B08-003：非法 id 与不存在 id 同口径计入 failures，
			// 不再静默跳过（回执须能对账）。
			fail++
			failures = appendBatchFailureReason(failures, id, "", "无效的转发ID")
			continue
		}
		forward, accessErr := h.ensureForwardAccessByActor(actorUserID, actorRole, id)
		if accessErr != nil {
			fail++
			failures = appendBatchFailure(failures, id, "", batchFailureErr(accessErr))
			continue
		}
		// B1-NEW-03：过期门——按目标隧道判（换隧道即在目标隧道
		// 上重新生效），逐条记失败。
		if err := h.ensureUserForwardWriteAllowed(forward.UserID, req.TargetTunnelID, actorRole, time.Now().UnixMilli()); err != nil {
			fail++
			failures = appendBatchFailure(failures, id, forward.Name, batchFailureErr(err))
			continue
		}
		fwdInboundIDs := h.inboundIDsForForward(id)
		if forward.TunnelID == req.TargetTunnelID {
			fail++
			failures = appendBatchFailureReason(failures, id, forward.Name, "规则已在目标隧道中")
			continue
		}
		oldPorts, listPortsErr := h.listForwardPorts(id)
		if listPortsErr != nil {
			fail++
			failures = appendBatchFailure(failures, id, forward.Name, batchFailureErr(markRepoError(listPortsErr)))
			continue
		}
		if len(oldPorts) == 0 {
			fail++
			failures = appendBatchFailureReason(failures, id, forward.Name, "转发入口端口不存在")
			continue
		}
		oldNodeIDs := forwardPortNodeIDs(oldPorts)
		// B4/F-013: 此前先 UpdateForwardTunnel 落库再验口，验不过靠回滚
		// 恢复——写后验的窗口里转发短暂归属错误隧道且回滚本身可失败。
		// 改为先定口、先验口（目标入口节点的范围 + 三表占用，排除自身），
		// 全部通过后才执行换隧道与端口替换。
		port := h.repo.GetMinForwardPort(id)
		p := 0
		if port.Valid {
			p = int(port.Int64)
		}
		if p <= 0 {
			picked, pickErr := h.pickTunnelPort(req.TargetTunnelID)
			if pickErr != nil {
				fail++
				failures = appendBatchFailure(failures, id, forward.Name, batchFailureErr(pickErr))
				continue
			}
			p = picked
		}
		// X-P3-15（L-04-1）：显式 1–65535 校验（与 create/update 的
		// O2-001 同口径）。存量非法端口在目标节点 PortRange 空规格
		// 放行时，旧实现原样写回、下发才失败；现校验环直接拒。
		if p < 1 || p > 65535 {
			fail++
			failures = appendBatchFailureReason(failures, id, forward.Name, "端口必须在 1-65535 范围内")
			continue
		}
		// X-P3-17（L-04-3）评估登记：本批不收敛为「整批单 tx」——
		// 批回执契约是逐条成败（部分成功合法且须逐条列明），且每条的
		// 运行时下发（网络调用）无法入 DB 事务，整批单 tx 只会把全部
		// 条目的端口锁与写事务拖过网络往返。收敛点落在逐条粒度：每条
		// 的 DB 写（换隧道+换端口）已是单 tx（见下方
		// ChangeForwardTunnelAndPorts），校验环即占用预取。
		// 「按用户批量建转发」同评估：仓内无此端点（forwardCreate 为
		// 单条且已经 CreateForwardTx 单 tx+锁内复检；批量分配见
		// userTunnelBatchAssign，X-P3-22 已整批单 tx），无可收敛对象。
		bctEntryNodes, bctErr := h.tunnelEntryNodeIDs(req.TargetTunnelID)
		if bctErr != nil {
			fail++
			failures = appendBatchFailure(failures, id, forward.Name, batchFailureErr(markRepoError(bctErr)))
			continue
		}
		if len(bctEntryNodes) == 0 {
			fail++
			failures = appendBatchFailureReason(failures, id, forward.Name, "目标隧道没有入口节点")
			continue
		}
		newNodeIDs := uniqueInt64s(bctEntryNodes)
		removedNodeIDs := diffInt64s(oldNodeIDs, newNodeIDs)
		keptNodeIDs := diffInt64s(oldNodeIDs, removedNodeIDs)
		// C-F3-01：保留节点（同属新旧隧道入口集）逐节点沿用现口，
		// 规范口 p 只用于真正新增的节点行；校验同样逐节点按实际
		// 落库口径走，不再以单值口对全部入口节点一刀切。
		oldPortByNode := forwardPortByNode(oldPorts)
		portRangeOk := true
		var portRangeErr error
		for _, nid := range bctEntryNodes {
			nd, ndErr := h.getNodeRecord(nid)
			if ndErr != nil {
				portRangeErr = ndErr
				portRangeOk = false
				break
			}
			nodePort := forwardEntryPort(oldPortByNode, nid, p)
			if validateErr := validateLocalNodePort(nd, nodePort); validateErr != nil {
				portRangeOk = false
				portRangeErr = validateErr
				break
			}
			if validateErr := h.validateForwardPortAvailability(nd, nodePort, id); validateErr != nil {
				portRangeOk = false
				portRangeErr = validateErr
				break
			}
		}
		if !portRangeOk {
			fail++
			failures = appendBatchFailure(failures, id, forward.Name, batchFailureErr(portRangeErr))
			continue
		}
		// X-P2-4 ②：托管中转转发按目标隧道出口集重算 RemoteAddr，不再
		// 只改端口沿用旧址；重算失败（如目标隧道出口集违反落地单出口
		// 规则）该条直接失败、不落库。
		newRemoteAddr, remoteAddrChanged, retargetErr := h.recomputedRelayRemoteAddr(forward, targetTunnel)
		if retargetErr != nil {
			fail++
			failures = appendBatchFailure(failures, id, forward.Name, batchFailureErr(retargetErr))
			continue
		}
		effectiveRemoteAddr := forward.RemoteAddr
		if remoteAddrChanged {
			effectiveRemoteAddr = newRemoteAddr
		}
		// A4-004（BC-26）：换入 realm 隧道同受策略校验（编辑路径之一）。
		if err := validateRealmForwardStrategy(targetTunnel, effectiveRemoteAddr, forward.Strategy); err != nil {
			fail++
			failures = appendBatchFailure(failures, id, forward.Name, err)
			continue
		}
		// C-1：换入含 nft 入口的隧道须先过转发 intake 门（与
		// forwardCreate 同款，经 validateNftablesForwardRequest
		// 委托给共用门）：目标隧道为混合态即整条拒绝、不落库——
		// 此前只在落库后的下发阶段才验，验不过靠回滚恢复。
		if targetNftMode, _, targetModeErr := h.tunnelUsesNftables(req.TargetTunnelID); targetModeErr != nil {
			fail++
			failures = appendBatchFailure(failures, id, forward.Name, batchFailureErr(markRepoError(targetModeErr)))
			continue
		} else if targetNftMode {
			if err := h.validateNftablesForwardRequest(targetTunnel, effectiveRemoteAddr, bctEntryNodes, ""); err != nil {
				fail++
				failures = appendBatchFailure(failures, id, forward.Name, batchFailureErr(err))
				continue
			}
		}
		// X-P3-17（L-04-3）：换隧道+换端口收敛为 repo 单 tx（锁内占用
		// 复检）；失败整条回滚、无中间态，此段不再需要补偿恢复。
		// 补偿（rollbackForwardMutation）仅保留给提交后的取行/下发失败。
		bctEntries := make([]forwardPortReplaceEntry, len(bctEntryNodes))
		for i, nid := range bctEntryNodes {
			bctEntries[i] = forwardPortReplaceEntry{NodeID: nid, Port: forwardEntryPort(oldPortByNode, nid, p), InIP: ""}
		}
		if err := h.repo.ChangeForwardTunnelAndPorts(id, req.TargetTunnelID, effectiveRemoteAddr, bctEntries, time.Now().UnixMilli()); err != nil {
			fail++
			failures = appendBatchFailure(failures, id, forward.Name, batchFailureErr(markRepoError(err)))
			continue
		}
		updatedForward, fetchErr := h.getForwardRecord(id)
		if fetchErr != nil {
			// X-R4-NEW-01：回滚重推的离线跳过同样折进错误文本——
			// DB 已回旧值、节点仍跑新配置，须标 pending + 重试，
			// 不得只报"补偿已确认"。
			if rbSkipped, rbErr := h.rollbackForwardMutation(forward, oldPorts); rbErr != nil {
				fetchErr = fmt.Errorf("%w；补偿下发未确认: %v", fetchErr, rbErr)
				if len(rbSkipped) > 0 {
					fetchErr = fmt.Errorf("%w；%s", fetchErr, h.skippedNodesPendingReason(rbSkipped, h.scheduleSkippedNodeRetries(rbSkipped)))
				}
			} else if len(rbSkipped) > 0 {
				fetchErr = fmt.Errorf("%w；%s", fetchErr, h.skippedNodesPendingReason(rbSkipped, h.scheduleSkippedNodeRetries(rbSkipped)))
			}
			failedInboundIDs = append(failedInboundIDs, fwdInboundIDs...)
			fail++
			failures = appendBatchFailure(failures, id, forward.Name, batchFailureErr(fetchErr))
			continue
		}
		if len(keptNodeIDs) > 0 {
			for _, nodeID := range keptNodeIDs {
				_ = h.deleteForwardServicesOnNodeBatch(forward, nodeID)
			}
			time.Sleep(tunnelServiceBindRetryDelay)
		}
		// R20-X-01 ①：同 forwardUpdate，传更新前快照 forward。
		syncWarnings, syncSkipped, err := h.syncForwardServicesWithWarnings(updatedForward, "UpdateService", true, forward)
		batchWarnings = append(batchWarnings, syncWarnings...)
		if err != nil {
			if rbSkipped, rbErr := h.rollbackForwardMutation(forward, oldPorts); rbErr != nil {
				err = fmt.Errorf("%w；补偿下发未确认: %v", err, rbErr)
				if len(rbSkipped) > 0 {
					err = fmt.Errorf("%w；%s", err, h.skippedNodesPendingReason(rbSkipped, h.scheduleSkippedNodeRetries(rbSkipped)))
				}
			} else if len(rbSkipped) > 0 {
				err = fmt.Errorf("%w；%s", err, h.skippedNodesPendingReason(rbSkipped, h.scheduleSkippedNodeRetries(rbSkipped)))
			}
			failedInboundIDs = append(failedInboundIDs, fwdInboundIDs...)
			fail++
			failures = appendBatchFailure(failures, id, forward.Name, err)
			continue
		}
		if len(syncSkipped) > 0 {
			// X-R4-NEW-01：换隧已落库、推送离线跳过——不计 success，
			// 计 pending + 警告 + 30 秒重试排期（在线超时同样无重连
			// 事件，全靠本排期收敛）。
			queued := h.scheduleSkippedNodeRetries(syncSkipped)
			reason := h.skippedNodesPendingReason(syncSkipped, queued)
			batchWarnings = append(batchWarnings, reason)
			pending++
			pendingList = append(pendingList, batchFailureDetail{ID: id, Name: forward.Name, Reason: reason})
			changedInboundIDs = append(changedInboundIDs, fwdInboundIDs...)
			continue
		}
		if len(removedNodeIDs) > 0 {
			for _, nodeID := range removedNodeIDs {
				_ = h.deleteForwardServicesOnNodeBatch(forward, nodeID)
			}
		}
		changedInboundIDs = append(changedInboundIDs, fwdInboundIDs...)
		success++
	}
	// T-001：刷新失败进批量回执 warnings——换隧本身已落库成功，
	// 但内核仍按旧名单放行。
	if failed, pending := h.refreshInboundWhitelists(changedInboundIDs); len(failed) > 0 || len(pending) > 0 {
		batchWarnings = append(batchWarnings, whitelistRefreshNotes(failed, pending)...)
	}
	if failed, pending := h.refreshInboundWhitelists(failedInboundIDs); len(failed) > 0 || len(pending) > 0 {
		batchWarnings = append(batchWarnings, whitelistRefreshNotes(failed, pending)...)
	}
	response.WriteJSON(w, response.OK(batchOperationResult{SuccessCount: success, FailCount: fail, Failures: failures, Warnings: batchWarnings, PendingCount: pending, Pending: pendingList}))
}

func (h *Handler) speedLimitCreate(w http.ResponseWriter, r *http.Request) {
	if !requirePost(w, r) {
		return
	}
	var req map[string]interface{}
	if err := decodeJSON(r.Body, &req); err != nil {
		response.WriteJSON(w, response.ErrDefault("请求参数错误"))
		return
	}
	// X-P3-27（L-11-2）：与 X-P2-17 同一 Idempotency-Key 机制（创建面）。
	{
		var finish func()
		var replayed bool
		w, finish, replayed = h.idemBegin(w, r, idemUserID(r), "speed-limit:create")
		defer finish()
		if replayed {
			return
		}
	}

	name := asString(req["name"])
	if name == "" {
		response.WriteJSON(w, response.ErrDefault("名称不能为空"))
		return
	}
	// R2 B09-004：名称按列宽 varchar(100) 校验（O5-002 同型），
	// 堵住 PG 下超长名吐原始落库错误、SQLite 静默存入的分裂。
	if len([]rune(name)) > 100 {
		response.WriteJSON(w, response.ErrDefault("名称长度不能超过100个字符"))
		return
	}

	// B09-001：写侧合法集校验——在场不可解析先 fail-closed（FIX2-A
	// 同族），再验 speed≥1、status∈{0,1}，非法不落库。
	for _, key := range []string{"speed", "status"} {
		if presentNumericFieldInvalid(req, key) {
			response.WriteJSON(w, response.ErrDefault(fmt.Sprintf("%s 参数无效", key)))
			return
		}
	}
	speed := asInt(req["speed"], 100)
	status := asInt(req["status"], 1)
	if err := validateSpeedLimitSpeed(speed); err != nil {
		response.WriteJSON(w, response.ErrDefault(err.Error()))
		return
	}
	if err := validateSpeedLimitStatus(status); err != nil {
		response.WriteJSON(w, response.ErrDefault(err.Error()))
		return
	}

	now := time.Now().UnixMilli()
	_, err := h.repo.CreateSpeedLimit(name, speed, now, status)
	if err != nil {
		respondInternalError(w, "speedLimitCreate", err)
		return
	}

	response.WriteJSON(w, response.OKEmpty())
}

func (h *Handler) speedLimitUpdate(w http.ResponseWriter, r *http.Request) {
	if !requirePost(w, r) {
		return
	}
	var req map[string]interface{}
	if err := decodeJSON(r.Body, &req); err != nil {
		response.WriteJSON(w, response.ErrDefault("请求参数错误"))
		return
	}

	id := asInt64(req["id"], 0)
	if id <= 0 {
		response.WriteJSON(w, response.ErrDefault("限速规则ID不能为空"))
		return
	}

	// R4X-019: presence 语义（对照 groupUpdate 正本）——先读存量行，
	// 缺席的 name/speed/status 回填旧值，不再被硬默认（speed→100、
	// status→1）静默改写；name 在场但为空仍是显式错误。创建面的
	// 100/1 是创建语义，不在此列。
	old, err := h.repo.GetSpeedLimit(id)
	if err != nil {
		respondInternalError(w, "speedLimitUpdate", err)
		return
	}
	if old == nil {
		response.WriteJSON(w, response.ErrDefault("限速规则不存在"))
		return
	}

	name := old.Name
	if _, ok := req["name"]; ok {
		name = asString(req["name"])
	}
	if name == "" {
		response.WriteJSON(w, response.ErrDefault("名称不能为空"))
		return
	}
	// R2 B09-004：同 create 按列宽 100 校验——仅验本次在场字段
	// （presence 口径，与下方 speed/status 一致，存量超长名做无关
	// 编辑不连坐）。
	if _, ok := req["name"]; ok && len([]rune(name)) > 100 {
		response.WriteJSON(w, response.ErrDefault("名称长度不能超过100个字符"))
		return
	}

	speed := asInt(req["speed"], old.Speed)
	status := asInt(req["status"], old.Status)

	// B09-001：与 create 同口径的合法集校验——仅验本次在场字段
	// （presence 口径：存量非法值做无关编辑不连坐，与 R11X-008/009
	// 一致）；在场不可解析先 fail-closed（FIX2-A 同族）。
	for _, key := range []string{"speed", "status"} {
		if presentNumericFieldInvalid(req, key) {
			response.WriteJSON(w, response.ErrDefault(fmt.Sprintf("%s 参数无效", key)))
			return
		}
	}
	if _, ok := req["speed"]; ok {
		if err := validateSpeedLimitSpeed(speed); err != nil {
			response.WriteJSON(w, response.ErrDefault(err.Error()))
			return
		}
	}
	if _, ok := req["status"]; ok {
		if err := validateSpeedLimitStatus(status); err != nil {
			response.WriteJSON(w, response.ErrDefault(err.Error()))
			return
		}
	}

	// R6X-017：引用集在写 DB 前枚举（与删除面同口径；引用关系不因
	// 本次改值/禁用而变，写后按此集重下发即按新 DB 口径现查现算）。
	affectedForwardIDs := h.speedLimitAffectedForwardIDs(id)

	// R2-03：禁用前快照引用转发的记录（IPSpeedID 归属在写后重算
	// 即不可考），与删除面 A1-02 同款，供 resync 后按名补发
	// DeleteLimiters 清理节点侧条目。
	affectedForwards := make([]*forwardRecord, 0, len(affectedForwardIDs))
	for _, forwardID := range affectedForwardIDs {
		if forward, err := h.getForwardRecord(forwardID); err == nil && forward != nil {
			affectedForwards = append(affectedForwards, forward)
		}
	}

	if err := h.repo.UpdateSpeedLimit(id, name, speed, status, time.Now().UnixMilli()); err != nil {
		respondInternalError(w, "speedLimitUpdate", err)
		return
	}

	warnings := h.resyncForwardsForSpeedLimit(id, affectedForwardIDs)

	// R2-03：禁用与删除同病——resync 只重推服务（新口径不再含已
	// 禁用规则的 limiter 名单），节点侧已落盘的 limiter 对象无人
	// 删；此前仅删除面调 deleteSpeedLimitLimitersOnNodes，禁用面
	// 在 300s 窗内零 DeleteLimiters（LIVE R2-03 实测：禁用规则 15
	// 后条目 rule_traffic_limit_96 全程在场、触发链零动作）。新
	// status==0 时同款清理：幂等、无害（重启用时 resync 重推即
	// 重建），且对存量孤儿有自愈作用（恒 0 编辑亦触发）；离线节
	// 点仍留待重连后配置上报对账（cleanNodeConfigs）兜底。
	if status == 0 {
		h.deleteSpeedLimitLimitersOnNodes(id, affectedForwards)
	}

	writeSpeedLimitResyncReceipt(w, warnings)
}

func (h *Handler) speedLimitDelete(w http.ResponseWriter, r *http.Request) {
	id := idFromBody(r, w)
	if id <= 0 {
		return
	}

	// R6X-017：删除前先枚举引用集，此集即回退重下发的对象
	// （R2-E1-03 后删除事务内会把三处引用置 NULL，枚举须在
	// 删除前完成）。
	affectedForwardIDs := h.speedLimitAffectedForwardIDs(id)

	// A1-02：删除前快照引用转发的记录（IPSpeedID 归属在删除后即
	// 不可考），供 resync 后按名补发 DeleteLimiters 清理节点侧条目。
	affectedForwards := make([]*forwardRecord, 0, len(affectedForwardIDs))
	for _, forwardID := range affectedForwardIDs {
		if forward, err := h.getForwardRecord(forwardID); err == nil && forward != nil {
			affectedForwards = append(affectedForwards, forward)
		}
	}

	if err := h.repo.DeleteSpeedLimit(id); err != nil {
		respondInternalError(w, "speedLimitDelete", err)
		return
	}

	warnings := h.resyncForwardsForSpeedLimit(id, affectedForwardIDs)

	// A1-02：服务侧引用已由 resync 摘除后，删各受影响节点上的规则
	// limiter 条目（规则总速条目＋以本规则作 IP 限速的转发的专属条目）。
	h.deleteSpeedLimitLimitersOnNodes(id, affectedForwards)

	writeSpeedLimitResyncReceipt(w, warnings)
}

// writeSpeedLimitResyncReceipt 以与 forwardUpdate 同构的回执应答
// 限速规则改/删：重下发 warnings 非空时 data={warnings:[...]}、
// 成功语义（code=0）不变；为空时维持原 OKEmpty 形态（无 BC）。
func writeSpeedLimitResyncReceipt(w http.ResponseWriter, warnings []string) {
	if len(warnings) > 0 {
		response.WriteJSON(w, response.OK(map[string]interface{}{"warnings": warnings}))
		return
	}
	response.WriteJSON(w, response.OKEmpty())
}

// speedLimitAffectedForwardIDs 枚举引用某限速规则的转发集（仓库层
// 引用集正本 SpeedLimitAffectedForwardIDs）；枚举失败只记日志、
// 返回空集——规则本体的写操作不因枚举失败而回滚（R6X-017 纪律：
// 重下发是尽力而为，失败记日志不回滚）。
func (h *Handler) speedLimitAffectedForwardIDs(id int64) []int64 {
	ids, err := h.repo.SpeedLimitAffectedForwardIDs(id)
	if err != nil {
		log.Printf("speed limit resync: enumerate referencing forwards failed speed_limit_id=%d err=%v", id, err)
		return nil
	}
	return ids
}

// resyncForwardsForSpeedLimit 按引用集逐条走既有 sync 通道
// （syncForwardServicesWithWarnings，含 gost/realm/nft 分发与暂停态
// 复位）重下发，使节点按当前 DB 口径（新值 / 禁用删除后回退 UT/隧道
// 级）现查现算 limiter。单条失败记日志续跑，不回滚已落库的规则变更。
//
// R7X-004：汇总各条转发的 warnings 回传调用方回执——nftables 隧道面
// 的「限速不生效」披露（R3X-019）此前经丢 warnings 的薄封装
// syncForwardServices 被整体丢弃、两 handler 恒 OKEmpty。相同文案
// 只保留一份（同一事实对一批转发只披露一次，防回执刷屏）；单条
// sync 失败仍只记日志（尽力而为纪律不变），其 warnings 若已产出
// （如 nft 面 reconcile 失败时随 err 返回）仍汇入回执。
func (h *Handler) resyncForwardsForSpeedLimit(speedLimitID int64, forwardIDs []int64) []string {
	var warnings []string
	seen := make(map[string]struct{})
	// X-R4-NEW-01：跳过集在函数内收口——逐条跳过的节点去重后
	// 统一标 pending + 排期 30 秒重试（appendSkippedPendingWarning），
	// 不再随各条的 warnings 静默消失。
	var skippedAll []int64
	skippedSeen := make(map[int64]struct{})
	for _, forwardID := range forwardIDs {
		forward, err := h.getForwardRecord(forwardID)
		if err != nil || forward == nil {
			log.Printf("speed limit resync: load forward failed speed_limit_id=%d forward_id=%d err=%v", speedLimitID, forwardID, err)
			continue
		}
		syncWarnings, syncSkipped, err := h.syncForwardServicesWithWarnings(forward, "UpdateService", true)
		for _, warning := range syncWarnings {
			if _, ok := seen[warning]; ok {
				continue
			}
			seen[warning] = struct{}{}
			warnings = append(warnings, warning)
		}
		for _, nodeID := range syncSkipped {
			if _, ok := skippedSeen[nodeID]; ok {
				continue
			}
			skippedSeen[nodeID] = struct{}{}
			skippedAll = append(skippedAll, nodeID)
		}
		if err != nil {
			log.Printf("speed limit resync: sync forward failed speed_limit_id=%d forward_id=%d err=%v", speedLimitID, forwardID, err)
		}
	}
	return h.appendSkippedPendingWarning(warnings, skippedAll)
}

// deleteSpeedLimitLimitersOnNodes 是 A1-02 的删规则清理，亦为
// R2-03 的禁规则清理：规则行已删（或已禁用）、引用转发的服务已
// 由 resyncForwardsForSpeedLimit 按新口径重下发（服务侧 limiter
// 引用摘除）后，尽力删除各受影响节点上的规则 limiter 条目——规
// 则总速条目（名＝规则 ID）发往每个受影响转发的全部节点；以本
// 规则作 IP 限速的转发另删其专属条目 rule_traffic_limit_<id>。
// 规则已无任何存续引用，删除无条件安全；逐节点失败只记日志（尽力
// 而为纪律同 resync），离线节点留待重连后配置上报对账
// （cleanNodeConfigs）兜底。同（节点， 名）只发一次。
func (h *Handler) deleteSpeedLimitLimitersOnNodes(ruleID int64, forwards []*forwardRecord) {
	if h == nil || ruleID <= 0 || len(forwards) == 0 {
		return
	}
	ruleName := strconv.FormatInt(ruleID, 10)
	sent := make(map[int64]map[string]struct{})
	send := func(nodeID int64, name string) {
		byName, ok := sent[nodeID]
		if !ok {
			byName = make(map[string]struct{})
			sent[nodeID] = byName
		}
		if _, dup := byName[name]; dup {
			return
		}
		byName[name] = struct{}{}
		if _, err := h.sendNodeCommand(nodeID, "DeleteLimiters", map[string]interface{}{"limiter": name}, false, true); err != nil {
			log.Printf("speed limit delete: limiter cleanup failed node_id=%d speed_limit_id=%d limiter=%s err=%v (continuing)", nodeID, ruleID, name, err)
		}
	}
	for _, forward := range forwards {
		if forward == nil {
			continue
		}
		ports, err := h.listForwardPorts(forward.ID)
		if err != nil {
			log.Printf("speed limit delete: list forward ports failed speed_limit_id=%d forward_id=%d err=%v", ruleID, forward.ID, err)
			continue
		}
		nodeSeen := make(map[int64]struct{})
		for _, fp := range ports {
			if _, ok := nodeSeen[fp.NodeID]; ok {
				continue
			}
			nodeSeen[fp.NodeID] = struct{}{}
			send(fp.NodeID, ruleName)
			if forward.IPSpeedID.Valid && forward.IPSpeedID.Int64 == ruleID {
				send(fp.NodeID, fmt.Sprintf("rule_traffic_limit_%d", forward.ID))
			}
		}
	}
}

type tunnelRuntimeNode struct {
	NodeID    int64
	Protocol  string
	Strategy  string
	Inx       int
	ChainType int
	Port      int
	ConnectIP string
}

// tunnelPortChange describes one non-entry segment port that an update
// prepare had to move. Two distinct causes, told apart by RoleChanged
// because the receipt warning must name the real one (F2-T1-02):
//   - RoleChanged=false: the persisted port was no longer usable
//     (occupied by someone else, or outside the node's current port
//     spec) and was re-picked within the same segment role;
//   - RoleChanged=true: the node kept a persisted port in this tunnel
//     but in a different segment role (FromChainType); segment ports
//     are not carried across roles, so a fresh port was picked even
//     if the old one was free and in spec.
type tunnelPortChange struct {
	NodeID        int64
	ChainType     int // 2 = chain hop, 3 = exit
	OldPort       int
	NewPort       int
	RoleChanged   bool
	FromChainType int // previous segment role; only set when RoleChanged
}

type tunnelCreateState struct {
	TunnelID     int64
	Type         int
	IPPreference string // "" = auto, "v4" = prefer IPv4, "v6" = prefer IPv6
	// TunnelProtocol 是隧道行自身协议（归一化小写），由
	// applyTunnelRuntimeWithMode 在下发前统一装配（K1-05）：段
	// 协议为空时生成面回落到它，与探针面 chainSegmentProtocol
	// 同源。"" = 未装配（非 apply 路径的零值 state），段回落退化
	// 为段行自身协议。
	TunnelProtocol string
	InNodes        []tunnelRuntimeNode
	ChainHops      [][]tunnelRuntimeNode
	OutNodes       []tunnelRuntimeNode
	Nodes          map[int64]*nodeRecord
	NodeIDList     []int64
	// PortChanges records non-entry port re-picks made during an update
	// prepare (P01-002), so tunnelUpdate can surface them in the
	// receipt's warnings instead of drifting ports silently.
	PortChanges []tunnelPortChange
	// SegmentPorts records the port prepare resolved for every
	// non-entry segment slot present in the request, keyed by
	// (chainType, inx, nodeID) — the same identity
	// replaceTunnelChainsTx persists. applyTunnelPortsToRequest
	// writes them back into the request so the persisted rows carry
	// exactly prepare's ports for every tunnel type, including
	// type-1 tunnels whose segment rows prepare builds no runtime
	// topology for (L9 观察 1).
	SegmentPorts map[tunnelChainPortKey]int
	// SkippedNodes records the nodes applyTunnelRuntimeWithMode
	// skipped because they were offline or their command timed out
	// (R18-B4-01). The tunnel row is already committed when apply
	// runs, so a skip is not an error — but it must surface in the
	// receipt and get a retry instead of silently diverging the
	// data plane. Callers drain it via handleTunnelRuntimeSkipped.
	SkippedNodes []tunnelRuntimeSkippedNode
	// TLSLegacyNodes records the nodes whose tunnel certificates
	// could not be distributed during this apply (never issued
	// before, still not ready after the ensure attempt), so their
	// TLS segments render legacy (unverified). Populated by
	// tunnelTLSReadyForState; create/update receipts surface them
	// via tunnelTLSLegacyWarnings (R18-R2-F1-03) instead of
	// silently building an unverified chain.
	TLSLegacyNodes []tunnelTLSLegacyNode
}

// tunnelRuntimeSkippedNode is one node whose tunnel runtime
// (chain and/or service) was not pushed in this apply pass.
// Reason is "offline" (node unreachable / DB status offline) or
// "timeout" (node reachable but the command timed out); Detail
// carries the underlying error text for the log line.
type tunnelRuntimeSkippedNode struct {
	NodeID int64
	Name   string
	Reason string
	Detail string
}

// tunnelChainPortKey identifies one non-entry segment slot of a tunnel
// by (chainType, inx, nodeID) — the same identity replaceTunnelChainsTx
// persists (inx = 1-based position within the segment list).
type tunnelChainPortKey struct {
	chainType int
	inx       int
	nodeID    int64
}

// tunnelChainNodePort is a tunnel's persisted non-entry port for one
// node, indexed by node alone (R3 B06-001): a node appears at most once
// among a tunnel's non-entry segments, so the node identifies its
// persisted port unambiguously even when its position (inx) moved.
type tunnelChainNodePort struct {
	chainType int
	port      int
}

// existingTunnelChainPorts loads the tunnel's persisted non-entry ports
// (chain hops + exits) for update-time reuse decisions (P01-002). It
// returns two indexes over the same rows: by exact slot
// (chainType, inx, nodeID) and by node (R3 B06-001 — position shifts
// must still find the node's own port).
func (h *Handler) existingTunnelChainPorts(tx *gorm.DB, tunnelID int64) (map[tunnelChainPortKey]int, map[int64]tunnelChainNodePort, error) {
	rows, err := h.repo.ListChainNodesForTunnelTx(tx, tunnelID)
	if err != nil {
		// R2-F4-01：仓储直通，标记后由调用方守卫泛化。
		return nil, nil, markRepoError(err)
	}
	ports := make(map[tunnelChainPortKey]int, len(rows))
	byNode := make(map[int64]tunnelChainNodePort, len(rows))
	for _, row := range rows {
		if row.Port > 0 && (row.ChainType == 2 || row.ChainType == 3) {
			ports[tunnelChainPortKey{chainType: row.ChainType, inx: int(row.Inx), nodeID: row.NodeID}] = row.Port
			byNode[row.NodeID] = tunnelChainNodePort{chainType: row.ChainType, port: row.Port}
		}
	}
	return ports, byNode, nil
}

// resolveTunnelSegmentPort decides the port for one non-entry segment
// node during prepareTunnelCreateState when the request carries no
// explicit port:
//   - create (excludeTunnelID == 0): random pick, as before;
//   - update: reuse the node's persisted port while it is still legal —
//     inside the node's port spec and unoccupied under the unified
//     four-source predicate (excluding this tunnel). A rename-only edit
//     must not silently drift ports (P01-002). Only when the old port
//     is taken, out of spec, or the node has no persisted port does it
//     re-pick — with the same random policy as create (the old update
//     path used the sequential minimum, which drifted ports on every
//     edit and piled them at the bottom of the range). A re-pick that
//     moves the port is recorded in state.PortChanges so the update
//     receipt can warn about it.
//
// R3 B06-001: reuse identity is the node, not the slot. The exact-slot
// index (chainType, inx, nodeID) is tried first; on a miss the by-node
// index (chainType, nodeID) still finds the node's own persisted port
// after position shifts (hop reorder, prepend, deleting an earlier
// segment), so a position-only edit keeps the port. Any update-time
// re-pick of a node that had a persisted port in this tunnel — whatever
// the reason — is recorded in state.PortChanges; only a genuinely new
// segment (node had no persisted port here) picks silently, as create
// does. Entry segments never pass through this function and keep their
// create-time immutability (P01 口径）.
func (h *Handler) resolveTunnelSegmentPort(tx *gorm.DB, state *tunnelCreateState, nodeID int64, chainType int, inx int, allocated map[int64]int, excludeTunnelID int64, existing map[tunnelChainPortKey]int, existingByNode map[int64]tunnelChainNodePort) (int, error) {
	if excludeTunnelID > 0 {
		if oldPort, ok := existing[tunnelChainPortKey{chainType: chainType, inx: inx, nodeID: nodeID}]; ok && oldPort > 0 {
			return h.reuseOrRepickTunnelSegmentPort(tx, state, nodeID, chainType, oldPort, allocated, excludeTunnelID)
		}
		if nodePort, ok := existingByNode[nodeID]; ok && nodePort.port > 0 {
			if nodePort.chainType == chainType {
				// Same node, same segment role, new position: the
				// persisted port is still this node's port.
				return h.reuseOrRepickTunnelSegmentPort(tx, state, nodeID, chainType, nodePort.port, allocated, excludeTunnelID)
			}
			// The node kept a persisted port in this tunnel but in a
			// different segment role: not reused, and the re-pick must
			// not be silent (P01 口径：未沿用存量口的重挑一律回执点名）。
			port, err := h.repo.PickRandomNodePortTx(tx, nodeID, allocated, excludeTunnelID)
			if err != nil {
				// R2-F4-01：仓储直通，标记后由调用方守卫泛化。
				return 0, markRepoError(err)
			}
			if port != nodePort.port {
				state.PortChanges = append(state.PortChanges, tunnelPortChange{
					NodeID: nodeID, ChainType: chainType, OldPort: nodePort.port, NewPort: port,
					RoleChanged: true, FromChainType: nodePort.chainType,
				})
			}
			return port, nil
		}
	}
	// R2-F4-01：仓储直通，标记后由调用方守卫泛化。
	port, err := h.repo.PickRandomNodePortTx(tx, nodeID, allocated, excludeTunnelID)
	if err != nil {
		return 0, markRepoError(err)
	}
	return port, nil
}

// reuseOrRepickTunnelSegmentPort keeps oldPort while it is still legal
// for the node (in spec, unoccupied under the unified four-source
// predicate excluding this tunnel); otherwise it re-picks with the
// create-time random policy and records the move in state.PortChanges
// so the update receipt warns instead of drifting silently (P01-002).
func (h *Handler) reuseOrRepickTunnelSegmentPort(tx *gorm.DB, state *tunnelCreateState, nodeID int64, chainType int, oldPort int, allocated map[int64]int, excludeTunnelID int64) (int, error) {
	reusable, err := h.repo.TunnelChainPortReusableTx(tx, nodeID, oldPort, excludeTunnelID)
	if err != nil {
		// R2-F4-01：仓储直通，标记后由调用方守卫泛化。
		return 0, markRepoError(err)
	}
	if reusable {
		allocated[nodeID] = oldPort
		return oldPort, nil
	}
	port, err := h.repo.PickRandomNodePortTx(tx, nodeID, allocated, excludeTunnelID)
	if err != nil {
		// R2-F4-01：仓储直通，标记后由调用方守卫泛化。
		return 0, markRepoError(err)
	}
	if port != oldPort {
		state.PortChanges = append(state.PortChanges, tunnelPortChange{
			NodeID: nodeID, ChainType: chainType, OldPort: oldPort, NewPort: port,
		})
	}
	return port, nil
}

// tunnelValidationError 是 prepareTunnelCreateState 及其端口校验
// 闭包产出的定型业务校验错（BOXFIX）：端口范围/规格/占用、节点
// 存在性/在线、策略与协议合法集等用户可改正的输入错误。文案存
// msg 字段——管理员面门对定型字段访问天然沉默（与 phantomIDError
// ／relayValidationError 同型）。此前 tunnelCreate 对 prepare 错
// 误整段直走 respondInternalError，定型文案被全量泛化（F-015
// 合同三格被吞——该覆盖此前被合同包构建失败掩盖，W2 §2.7 以
// 「无测试覆盖」误记此面）；基线口径是原文回执，现以定型恢复：
// respondTunnelPrepareError 仅对本型原文回，其余（仓储标记错与
// 一切未分类错误）fail-closed 泛化。
type tunnelValidationError struct{ msg string }

func (e *tunnelValidationError) Error() string { return e.msg }

func tunnelValidationErrorf(format string, args ...interface{}) *tunnelValidationError {
	return &tunnelValidationError{msg: fmt.Sprintf(format, args...)}
}

func tunnelValidationErrorMsg(msg string) *tunnelValidationError {
	return &tunnelValidationError{msg: msg}
}

// respondTunnelPrepareError 是 tunnelCreate 消费 prepare 错误的
// 分流：定型校验错以基线 ErrDefault 口径原文回；其余一律
// respondInternalError 泛化（服务端记 op＋原文）。
func respondTunnelPrepareError(w http.ResponseWriter, op string, err error) {
	var ve *tunnelValidationError
	if errors.As(err, &ve) {
		response.WriteJSON(w, response.ErrDefault(ve.msg))
		return
	}
	respondInternalError(w, op, err)
}

// detachedSegmentPortConflictError 为游离显式段口的占用拒绝生成
// 点名来源的文案（RV3-02，与 L9 观察 2 的 forwardPortConflictMessage
// 同口径：入站/链路段/联邦预留占用不得误报为「已被其他转发占用」）。
// 来源判定走统一谓词 NodePortOccupantTx，排除集与触发拒绝的
// NodePortOccupiedForTunnelTx 完全一致（本隧道链路行不算占用），
// 保证点名的来源就是触发拒绝的来源。
func (h *Handler) detachedSegmentPortConflictError(tx *gorm.DB, nodeID int64, node *nodeRecord, port int, excludeTunnelID int64) error {
	nodeName := ""
	if node != nil {
		nodeName = strings.TrimSpace(node.Name)
	}
	if nodeName == "" {
		nodeName = strconv.FormatInt(nodeID, 10)
	}
	var excl repo.PortExclusions
	if excludeTunnelID > 0 {
		excl.TunnelIDs = []int64{excludeTunnelID}
	}
	source, err := h.repo.NodePortOccupantTx(tx, nodeID, port, excl)
	if err != nil {
		// R2-F4-01：仓储直通，标记后由调用方守卫泛化。
		return markRepoError(err)
	}
	switch source {
	case repo.PortSourceInbound:
		return tunnelValidationErrorf("节点 %s 端口 %d 已被入站占用", nodeName, port)
	case repo.PortSourceChain:
		return tunnelValidationErrorf("节点 %s 端口 %d 已被隧道链路段占用", nodeName, port)
	case repo.PortSourceForward:
		return tunnelValidationErrorf("节点 %s 端口 %d 已被其他转发占用", nodeName, port)
	}
	return tunnelValidationErrorf("节点 %s 端口 %d 已被占用", nodeName, port)
}

// prepareDetachedSegmentPorts resolves ports for the non-entry
// segment rows of a non-type-2 tunnel request (L9 观察 1). These rows
// never enter the runtime topology (state.OutNodes/ChainHops stay
// empty for type 1), but replaceTunnelChainsTx persists them for
// every tunnel type — so their ports must go through the same
// discipline as type-2 segments:
//   - omitted port on update: reuse the persisted port while legal,
//     re-pick only when unusable, and record the move in
//     state.PortChanges so the receipt warns (P01-002);
//   - explicit port: range (1-65535) and four-source occupancy are
//     checked here — the same position type-2 explicit ports get
//     in validateExplicitPort (B4/F-015), minus the node-spec
//     (port pool) check. The spec check stays exempt: the pool
//     does not constrain these detached rows, and out-of-pool
//     segment ports are legitimate stock (pinned by the C001
//     latent-guard and R2B2 idempotency tests — their 29000/29001
//     requests are in-range and unoccupied, so the two restored
//     checks do not touch them). The occupancy check is the only
//     gate on the create path: tunnelUpdate re-checks occupancy
//     in its commit segment, tunnelCreate has no such recheck,
//     and replaceTunnelChainsTx persists explicit ports verbatim
//     (the chain_tunnel (node_id, port) unique index only catches
//     chain-vs-chain collisions, as a raw DB error);
//   - the resolved port lands in state.SegmentPorts so
//     applyTunnelPortsToRequest writes it back and
//     replaceTunnelChainsTx persists prepare's port instead of
//     silently re-picking its own random one.
//
// Node records are loaded best-effort (for the receipt's node
// names in port-change warnings); an unreadable record keeps the
// historical tolerance for these detached rows instead of failing
// the whole save, but an omitted port still resolves through the
// shared segment-port machinery.
func (h *Handler) prepareDetachedSegmentPorts(tx *gorm.DB, req map[string]interface{}, state *tunnelCreateState, excludeTunnelID int64) error {
	outRaw := asMapSlice(req["outNodeId"])
	chainRaw := asAnySlice(req["chainNodes"])
	if len(outRaw) == 0 && len(chainRaw) == 0 {
		return nil
	}
	existingPorts := map[tunnelChainPortKey]int{}
	existingPortsByNode := map[int64]tunnelChainNodePort{}
	if excludeTunnelID > 0 {
		var err error
		existingPorts, existingPortsByNode, err = h.existingTunnelChainPorts(tx, excludeTunnelID)
		if err != nil {
			return err
		}
	}
	allocated := map[int64]int{}
	resolve := func(item map[string]interface{}, chainType int, inx int) error {
		nodeID := asInt64(item["nodeId"], 0)
		if nodeID <= 0 {
			return nil
		}
		// R1-03-M1：游离段行的 strategy 不经 state 定型、由
		// replaceTunnelChainsTx 从 req 原文落库——在此与 type-2
		// 段同口径过链路策略合法集门（该函数落库前另有同判兜底）。
		if _, err := normalizeChainStrategy(chainType, asString(item["strategy"])); err != nil {
			return tunnelValidationErrorMsg(err.Error())
		}
		if _, ok := state.Nodes[nodeID]; !ok {
			if node, nErr := h.repo.GetNodeRecordTx(tx, nodeID); nErr == nil && node != nil {
				state.Nodes[nodeID] = node
			}
		}
		port := asInt(item["port"], 0)
		if port > 0 {
			// RV3-02：显式口恢复范围＋跨表占用两检（规格/端口池检
			// 保持豁免，见函数头注）。范围检与 validateExplicitPort
			// 同位、无条件；占用检照常执行，不重蹈「无检落库」。
			if port > 65535 {
				return tunnelValidationErrorf("端口 %d 超出有效范围 1-65535", port)
			}
			occupied, err := h.repo.NodePortOccupiedForTunnelTx(tx, nodeID, port, excludeTunnelID)
			if err != nil {
				// R2-F4-01：仓储直通，标记后由调用方守卫泛化。
				return markRepoError(err)
			}
			if occupied {
				return h.detachedSegmentPortConflictError(tx, nodeID, state.Nodes[nodeID], port, excludeTunnelID)
			}
			state.SegmentPorts[tunnelChainPortKey{chainType: chainType, inx: inx, nodeID: nodeID}] = port
			return nil
		}
		resolved, err := h.resolveTunnelSegmentPort(tx, state, nodeID, chainType, inx, allocated, excludeTunnelID, existingPorts, existingPortsByNode)
		if err != nil {
			return err
		}
		state.SegmentPorts[tunnelChainPortKey{chainType: chainType, inx: inx, nodeID: nodeID}] = resolved
		return nil
	}
	for idx, item := range outRaw {
		if err := resolve(item, 3, idx+1); err != nil {
			return err
		}
	}
	for hopIdx, hopRaw := range chainRaw {
		for _, item := range asMapSlice(hopRaw) {
			if err := resolve(item, 2, hopIdx+1); err != nil {
				return err
			}
		}
	}
	return nil
}

// validateTunnelEntryInPortTx 是隧道入口 inPort 的 DB 三检（P1-03，
// PortAlloc Fix D）：此前创建/更新只对它做 live 探针，无 DB 校验
// ——撞 DB 已占口时探针测不出（对方未必在监听），要到下发 bind 才
// 失败。口径与段口显式口一致（范围＋规格＋跨表占用）；更新时排除
// 本隧道名下转发的现口（入口监听器就是它，不排除会把现口误判为
// 占用）。未提交 inPort（0）即跳过。调用方须在事务内调（与段口
// 复检同口径），仓储错已标记。
func (h *Handler) validateTunnelEntryInPortTx(tx *gorm.DB, req map[string]interface{}, state *tunnelCreateState, excludeTunnelID int64) error {
	inPort := asInt(req["inPort"], 0)
	if inPort <= 0 {
		return nil
	}
	if inPort > 65535 {
		return tunnelValidationErrorf("端口 %d 超出有效范围 1-65535", inPort)
	}
	if state == nil || len(state.InNodes) == 0 {
		return nil
	}
	var excl repo.PortExclusions
	if excludeTunnelID > 0 {
		excl.TunnelIDs = []int64{excludeTunnelID}
		forwards, err := h.repo.ListForwardsByTunnelTx(tx, excludeTunnelID)
		if err != nil {
			// R2-F4-01：仓储直通，标记后由调用方守卫泛化。
			return markRepoError(err)
		}
		for _, f := range forwards {
			excl.ForwardIDs = append(excl.ForwardIDs, f.ID)
		}
	}
	for _, inNode := range state.InNodes {
		node := state.Nodes[inNode.NodeID]
		if node == nil {
			continue
		}
		if err := validateLocalNodePort(node, inPort); err != nil {
			return tunnelValidationErrorMsg(err.Error())
		}
		source, err := h.repo.NodePortOccupantTx(tx, inNode.NodeID, inPort, excl)
		if err != nil {
			// R2-F4-01：仓储直通，标记后由调用方守卫泛化。
			return markRepoError(err)
		}
		if source != "" {
			// L9 观察 2：按占用来源措辞（伴生 Clash API 等无行来源
			// 也须点名），不得笼统报「已被其他转发占用」。
			return tunnelValidationErrorMsg(forwardPortConflictMessage(node, inPort, &repo.ForwardPortConflict{Source: source}))
		}
	}
	return nil
}

func (h *Handler) prepareTunnelCreateState(tx *gorm.DB, req map[string]interface{}, tunnelType int, excludeTunnelID int64) (*tunnelCreateState, error) {
	state := &tunnelCreateState{
		Type:         tunnelType,
		InNodes:      make([]tunnelRuntimeNode, 0),
		ChainHops:    make([][]tunnelRuntimeNode, 0),
		OutNodes:     make([]tunnelRuntimeNode, 0),
		Nodes:        make(map[int64]*nodeRecord),
		SegmentPorts: make(map[tunnelChainPortKey]int),
	}
	nodeIDs := make([]int64, 0)

	for _, item := range asMapSlice(req["inNodeId"]) {
		nodeID := asInt64(item["nodeId"], 0)
		if nodeID <= 0 {
			continue
		}
		strategy, err := normalizeChainStrategy(1, asString(item["strategy"]))
		if err != nil {
			return nil, tunnelValidationErrorMsg(err.Error())
		}
		nodeIDs = append(nodeIDs, nodeID)
		state.InNodes = append(state.InNodes, tunnelRuntimeNode{
			NodeID:    nodeID,
			Protocol:  defaultString(asString(item["protocol"]), "tls"),
			Strategy:  strategy,
			ChainType: 1,
		})
	}
	if len(state.InNodes) == 0 {
		return nil, tunnelValidationErrorMsg("入口不能为空")
	}

	if tunnelType == 2 {
		outNodesRaw := asMapSlice(req["outNodeId"])
		if len(outNodesRaw) == 0 {
			return nil, tunnelValidationErrorMsg("出口不能为空")
		}

		// P01-002：更新时先载入本隧道现存的非入口段口，供缺省口走
		// 「沿用现口、不可用才重挑」口径（见 resolveTunnelSegmentPort）。
		existingPorts := map[tunnelChainPortKey]int{}
		existingPortsByNode := map[int64]tunnelChainNodePort{}
		if excludeTunnelID > 0 {
			var err error
			existingPorts, existingPortsByNode, err = h.existingTunnelChainPorts(tx, excludeTunnelID)
			if err != nil {
				return nil, err
			}
		}

		allocated := map[int64]int{}
		for idx, item := range outNodesRaw {
			nodeID := asInt64(item["nodeId"], 0)
			if nodeID <= 0 {
				continue
			}
			nodeIDs = append(nodeIDs, nodeID)
			strategy, err := normalizeChainStrategy(3, asString(item["strategy"]))
			if err != nil {
				return nil, tunnelValidationErrorMsg(err.Error())
			}
			port := asInt(item["port"], 0)
			if port <= 0 {
				var err error
				port, err = h.resolveTunnelSegmentPort(tx, state, nodeID, 3, idx+1, allocated, excludeTunnelID, existingPorts, existingPortsByNode)
				if err != nil {
					return nil, err
				}
			}
			if port > 0 {
				state.SegmentPorts[tunnelChainPortKey{chainType: 3, inx: idx + 1, nodeID: nodeID}] = port
			}
			state.OutNodes = append(state.OutNodes, tunnelRuntimeNode{
				NodeID:    nodeID,
				Protocol:  defaultString(asString(item["protocol"]), "tls"),
				Strategy:  strategy,
				ChainType: 3,
				Port:      port,
				ConnectIP: asString(item["connectIp"]),
			})
		}
		if len(state.OutNodes) == 0 {
			return nil, tunnelValidationErrorMsg("出口不能为空")
		}

		for hopIdx, hopRaw := range asAnySlice(req["chainNodes"]) {
			hop := make([]tunnelRuntimeNode, 0)
			for _, item := range asMapSlice(hopRaw) {
				nodeID := asInt64(item["nodeId"], 0)
				if nodeID <= 0 {
					continue
				}
				nodeIDs = append(nodeIDs, nodeID)
				strategy, err := normalizeChainStrategy(2, asString(item["strategy"]))
				if err != nil {
					return nil, tunnelValidationErrorMsg(err.Error())
				}
				port := asInt(item["port"], 0)
				if port <= 0 {
					var err error
					port, err = h.resolveTunnelSegmentPort(tx, state, nodeID, 2, hopIdx+1, allocated, excludeTunnelID, existingPorts, existingPortsByNode)
					if err != nil {
						return nil, err
					}
				}
				if port > 0 {
					state.SegmentPorts[tunnelChainPortKey{chainType: 2, inx: hopIdx + 1, nodeID: nodeID}] = port
				}
				hop = append(hop, tunnelRuntimeNode{
					NodeID:    nodeID,
					Protocol:  defaultString(asString(item["protocol"]), "tls"),
					Strategy:  strategy,
					Inx:       hopIdx + 1,
					ChainType: 2,
					Port:      port,
					ConnectIP: asString(item["connectIp"]),
				})
			}
			if len(hop) > 0 {
				state.ChainHops = append(state.ChainHops, hop)
			}
		}
	} else {
		// L9 观察 1：非 type-2 隧道的 outNodeId/chainNodes 行不进运行
		// 时拓扑，但 replaceTunnelChainsTx 照样落库。此前 prepare 不
		// 解析这些行的端口：更新时省略 port 的行在落库兜底被随机重
		// 挑（与 P01-002「缺省沿用现口、重挑必回执警示」口径不符，
		// 且无任何 PortChanges 记录）。在此解析（缺省沿用/重挑
		// ＋记录，显式口过范围＋四源占用两检、规格检豁免），
		// 结果经 SegmentPorts 回写请求后落库。
		if err := h.prepareDetachedSegmentPorts(tx, req, state, excludeTunnelID); err != nil {
			return nil, err
		}
	}

	// When updating an existing tunnel (excludeTunnelID > 0), build a set of
	// node IDs that already belong to the tunnel so we can tolerate offline
	// nodes that the user is keeping or removing, while still rejecting newly
	// added offline nodes.
	existingNodeIDs := make(map[int64]struct{})
	if excludeTunnelID > 0 {
		var existIDs []int64
		var err error
		existIDs, err = h.repo.ListTunnelChainNodeIDsTx(tx, excludeTunnelID)
		if err != nil {
			// R2-F4-01：仓储直通，标记后由调用方守卫泛化。
			return nil, markRepoError(err)
		}
		for _, eid := range existIDs {
			existingNodeIDs[eid] = struct{}{}
		}
	}

	seen := make(map[int64]struct{}, len(nodeIDs))
	for _, nodeID := range nodeIDs {
		if _, ok := seen[nodeID]; ok {
			return nil, tunnelValidationErrorMsg("节点重复")
		}
		seen[nodeID] = struct{}{}
		state.NodeIDList = append(state.NodeIDList, nodeID)
		node, err := h.repo.GetNodeRecordTx(tx, nodeID)
		if err != nil {
			if strings.Contains(err.Error(), "不存在") {
				return nil, tunnelValidationErrorMsg("节点不存在")
			}
			// R2-F4-01：仓储直通，标记后由调用方守卫泛化。
			return nil, markRepoError(err)
		}
		if node == nil {
			return nil, tunnelValidationErrorMsg("节点不存在")
		}
		if node.Status != 1 {
			// For tunnel updates, allow offline nodes that already belong to the
			// tunnel (user may be removing them). Only reject genuinely new offline nodes.
			_, isExisting := existingNodeIDs[nodeID]
			if excludeTunnelID <= 0 || !isExisting {
				return nil, tunnelValidationErrorMsg("部分节点不在线")
			}
		}
		state.Nodes[nodeID] = node
	}

	// B4/F-015: 显式指定出口/链式端口此前无写面校验
	// ——范围外、超 65535、与转发/入站/其他隧道
	// 链路撞口全部落库，运行时才 bind 失败。显式口补齐
	// 「有效范围 + 节点规格 + 跨表占用」三检（与转发 inPort 的
	// O2-001 口径一致）；自动分配的口由 Pick* 保证，不重复检。
	validateExplicitPort := func(n tunnelRuntimeNode) error {
		if n.Port <= 0 {
			return nil
		}
		if n.Port > 65535 {
			return tunnelValidationErrorf("端口 %d 超出有效范围 1-65535", n.Port)
		}
		node := state.Nodes[n.NodeID]
		if node == nil {
			return nil
		}
		if err := validateLocalNodePort(node, n.Port); err != nil {
			return tunnelValidationErrorMsg(err.Error())
		}
		occupied, err := h.repo.NodePortOccupiedForTunnelTx(tx, n.NodeID, n.Port, excludeTunnelID)
		if err != nil {
			// R2-F4-01：仓储直通，标记后由调用方守卫泛化。
			return markRepoError(err)
		}
		if occupied {
			return tunnelValidationErrorf("节点 %s 端口 %d 已被占用", node.Name, n.Port)
		}
		return nil
	}
	for _, outNode := range state.OutNodes {
		if err := validateExplicitPort(outNode); err != nil {
			return nil, err
		}
	}
	for _, hop := range state.ChainHops {
		for _, chainNode := range hop {
			if err := validateExplicitPort(chainNode); err != nil {
				return nil, err
			}
		}
	}

	// P1-03（PortAlloc Fix D）：入口 inPort 与段口同口径过 DB 三检。
	// 本函数在创建/更新的验证段各跑一次；更新的提交段另在
	// tunnelUpdate 内复检（与段口 finalPortNodes 复检同形），创建的
	// 提交段由 recheckTunnelCreatePortsTx 复检（含本三检）。
	if err := h.validateTunnelEntryInPortTx(tx, req, state, excludeTunnelID); err != nil {
		return nil, err
	}

	// F-UDP-4：段协议同时充当链服务的 listener 类型与上一跳的
	// dialer 类型，非法值会直达 agent 解析（注册表内 sshd/tun 等
	// 设计外类型可被实例化）。创建/更新共用本入口，在此按合法集
	// （tunnelTransportTypes）统一校验并小写归一。
	normalizeNodeProtocols := func(nodes []tunnelRuntimeNode) error {
		for i := range nodes {
			if !isAllowedTunnelProtocol(nodes[i].Protocol) {
				return tunnelValidationErrorf("不支持的隧道协议 %q", strings.TrimSpace(nodes[i].Protocol))
			}
			nodes[i].Protocol = normalizeTunnelProtocol(nodes[i].Protocol)
		}
		return nil
	}
	if err := normalizeNodeProtocols(state.InNodes); err != nil {
		return nil, err
	}
	if err := normalizeNodeProtocols(state.OutNodes); err != nil {
		return nil, err
	}
	for _, hop := range state.ChainHops {
		if err := normalizeNodeProtocols(hop); err != nil {
			return nil, err
		}
	}

	// C-C2-01：IX 专线禁 TLS——创建/更新共用本入口，段协议已归
	// 一，在此按 state.Nodes 的标记快照先拦一道（提交段另现读
	// 复检，堵两段之间标记被翻开的窗口）。
	if err := validateIXTunnelProtocols(state, func(nodeID int64) bool {
		node := state.Nodes[nodeID]
		return node != nil && node.IsIX == 1
	}); err != nil {
		return nil, tunnelValidationErrorMsg(err.Error())
	}

	return state, nil
}

// tunnelTransportTypes 是隧道段协议（链服务 listener 与上一跳
// dialer）的合法集，与前端 tunnel 协议枚举及 fork 注册表一致：
// tcp/udp/tls/mtls/mtcp/kcp/ws/wss/mws/mwss。
var tunnelTransportTypes = map[string]bool{
	"tcp": true, "udp": true, "tls": true, "mtls": true, "mtcp": true, "kcp": true,
	"ws": true, "wss": true, "mws": true, "mwss": true,
}

func isAllowedTunnelProtocol(protocol string) bool {
	return tunnelTransportTypes[strings.ToLower(strings.TrimSpace(protocol))]
}

func normalizeTunnelProtocol(protocol string) string {
	return strings.ToLower(strings.TrimSpace(protocol))
}

// ixForbiddenTunnelProtocols 是 IX 专线禁用的段协议（C-C2-01）：
// IX 链路只能走 VLESS 加密或 SS2022、传不了 TLS，TLS 系段协议
// （含 TLS 之上的 WS/MWS 封装）一律禁行。tcp/udp/mtcp/kcp/ws/
// mws 不做 TLS 握手，不受限。
var ixForbiddenTunnelProtocols = map[string]bool{
	"tls": true, "mtls": true, "wss": true, "mwss": true,
}

func isIXForbiddenTunnelProtocol(protocol string) bool {
	return ixForbiddenTunnelProtocols[normalizeTunnelProtocol(protocol)]
}

// tunnelSegments 列出一条隧道全部段节点（入口＋出口＋各跳），
// 与 validateTunnelRuntimeBeforeApply 的分段口径一致。
func tunnelSegments(state *tunnelCreateState) []tunnelRuntimeNode {
	segments := make([]tunnelRuntimeNode, 0, len(state.InNodes)+len(state.OutNodes))
	segments = append(segments, state.InNodes...)
	segments = append(segments, state.OutNodes...)
	for _, hop := range state.ChainHops {
		segments = append(segments, hop...)
	}
	return segments
}

// validateIXTunnelProtocols 校验一条 type-2 隧道的全部段协议：任
// 一段节点打了 IX 专线标记，则全隧道的 TLS 系段协议一律拒绝。
// 口径只看段协议的终态（prepare 已归一）；type-1 隧道无链路运
// 行时（applyTunnelRuntime 直接返回），段协议不驱动任何监听/拨
// 号，故不在此限。isIX 由调用方提供（state.Nodes 快照或提交
// 事务内的现读），以便验证段与提交段共用同一判据。
func validateIXTunnelProtocols(state *tunnelCreateState, isIX func(nodeID int64) bool) error {
	if state == nil || state.Type != 2 || isIX == nil {
		return nil
	}
	segments := tunnelSegments(state)
	var ixNodeName string
	for _, seg := range segments {
		if isIX(seg.NodeID) {
			if node := state.Nodes[seg.NodeID]; node != nil {
				ixNodeName = node.Name
			} else {
				ixNodeName = fmt.Sprintf("节点 #%d", seg.NodeID)
			}
			break
		}
	}
	if ixNodeName == "" {
		return nil
	}
	for _, seg := range segments {
		if !isIXForbiddenTunnelProtocol(seg.Protocol) {
			continue
		}
		return fmt.Errorf("节点「%s」已标记为 IX 专线，该链路不支持 TLS 加密传输（段协议 %s）：请把隧道协议改为 TCP/UDP 等非 TLS 协议，或取消该节点的 IX 专线标记", ixNodeName, normalizeTunnelProtocol(seg.Protocol))
	}
	return nil
}

// validateIXTunnelProtocolsTx 是 validateIXTunnelProtocols 的提交
// 段形态：IX 标记在提交事务内现读，堵验证段与提交段之间标记被
// 翻开的窗口；其余口径与验证段完全一致。现读失败是仓储错（标
// 记泛化），不静默放行。
func (h *Handler) validateIXTunnelProtocolsTx(tx *gorm.DB, state *tunnelCreateState) error {
	if state == nil || state.Type != 2 {
		return nil
	}
	ix := make(map[int64]bool)
	for _, seg := range tunnelSegments(state) {
		if _, ok := ix[seg.NodeID]; ok {
			continue
		}
		node, err := h.repo.GetNodeRecordTx(tx, seg.NodeID)
		if err != nil {
			return markRepoError(err)
		}
		ix[seg.NodeID] = node != nil && node.IsIX == 1
	}
	return validateIXTunnelProtocols(state, func(nodeID int64) bool { return ix[nodeID] })
}

func validateTunnelRuntimeBeforeApply(state *tunnelCreateState) error {
	if state.Type != 2 {
		return nil
	}
	// R18-B7-01：入口非空门——Type 2 隧道没有入口节点时部署/重放
	// 必须 fail-closed 点名，不能静默下发空入口（v6 联邦移除迁移
	// 删掉远端入口节点后，存量隧道正是此态；须先经编辑面修正）。
	if len(state.InNodes) == 0 {
		return errors.New("隧道缺少入口节点，请先修正隧道配置")
	}
	// C-C2-01：IX 专线禁 TLS——重推/导入重放面同样过本门
	// （redeployTunnelAndForwards 经 reconstructTunnelState 装配，
	// state.Nodes 齐全）。存量 TLS 隧道在节点被标记 IX 后的重推
	// 在此被拦，且本门在清理/下发之前，运行中服务不动。
	if err := validateIXTunnelProtocols(state, func(nodeID int64) bool {
		node := state.Nodes[nodeID]
		return node != nil && node.IsIX == 1
	}); err != nil {
		return err
	}
	// B4-01 残面：存量状态重放面补门。请求写面（create/update）
	// 的 strategy 都过 normalizeChainStrategy，但 redeploy 类路径
	// 经 reconstructTunnelState 把 chain_tunnel 存量策略原文装入
	// state、此前在本验证点零判——恢复导入等旁路写进的非法策略
	// （banana/大小写异形/跳行 best）会被原样重放下发，agent 侧
	// 静默降级轮询。现与写面同判据 fail-closed 点名：存量非法
	// 策略须先经编辑面修正， redeploy 不放行。
	strategyGroups := [][]tunnelRuntimeNode{state.InNodes, state.OutNodes}
	strategyGroups = append(strategyGroups, state.ChainHops...)
	for _, group := range strategyGroups {
		for _, n := range group {
			if !kernel.ChainStrategyLegal(n.ChainType, defaultString(strings.TrimSpace(n.Strategy), "round")) {
				return fmt.Errorf("节点 %d 的存量链路策略 %q 不合法（合法值为 %s），请先修正隧道配置后再部署",
					n.NodeID, strings.TrimSpace(n.Strategy), kernel.ChainStrategyLegalValues(n.ChainType))
			}
		}
	}
	groups := append([][]tunnelRuntimeNode{state.InNodes}, state.ChainHops...)
	groups = append(groups, state.OutNodes)
	for i := 0; i+1 < len(groups); i++ {
		for _, source := range groups[i] {
			for _, target := range groups[i+1] {
				node := state.Nodes[target.NodeID]
				if node == nil {
					return errors.New("节点不存在")
				}
				if _, err := selectTunnelDialHost(state.Nodes[source.NodeID], node, state.IPPreference, target.ConnectIP); err != nil {
					return err
				}
				if target.Port <= 0 {
					return errors.New("节点端口不能为空")
				}
			}
		}
	}
	return nil
}

// Exercise known chain write constraints inside the validation transaction.
func (h *Handler) validateTunnelChainReplacementTx(tx *gorm.DB, state *tunnelCreateState) error {
	if err := h.repo.DeleteChainTunnelsByTunnelTx(tx, state.TunnelID); err != nil {
		// R2-F4-01：仓储直通，标记后由调用方守卫泛化。
		return markRepoError(err)
	}
	groups := append([][]tunnelRuntimeNode{state.InNodes, state.OutNodes}, state.ChainHops...)
	for groupIndex, group := range groups {
		for nodeIndex, node := range group {
			inx := nodeIndex + 1
			if node.ChainType == 2 {
				inx = groupIndex - 1
			}
			port := sql.NullInt64{Int64: int64(node.Port), Valid: node.Port > 0}
			if err := h.repo.CreateChainTunnelTx(tx, state.TunnelID, strconv.Itoa(node.ChainType),
				node.NodeID, port, node.Strategy, inx, node.Protocol, node.ConnectIP); err != nil {
				// R2-F4-01：仓储直通，标记后由调用方守卫泛化。
				return markRepoError(err)
			}
		}
	}
	return nil
}

func buildTunnelInIP(inNodes []tunnelRuntimeNode, nodes map[int64]*nodeRecord, ipPreference string) string {
	set := make(map[string]struct{})
	ordered := make([]string, 0)
	preferV6 := strings.TrimSpace(ipPreference) == "v6"
	for _, inNode := range inNodes {
		node := nodes[inNode.NodeID]
		if node == nil {
			continue
		}
		v4 := strings.TrimSpace(node.ServerIPv4)
		v6 := strings.TrimSpace(node.ServerIPv6)
		var addrs []string
		// R29-FIX-F01：显式 ServerIPv4/ServerIPv6 同回退分支口径剥离
		// :port（写侧只校验 serverIp，显式字段可原值落库含端口）。
		if preferV6 {
			if v6 != "" {
				addrs = append(addrs, stripShareHostPort(v6))
			}
			if v4 != "" {
				addrs = append(addrs, stripShareHostPort(v4))
			}
		} else {
			if v4 != "" {
				addrs = append(addrs, stripShareHostPort(v4))
			}
			if v6 != "" {
				addrs = append(addrs, stripShareHostPort(v6))
			}
		}
		// R28-FIX-F01（sweep）：ServerIP 回退分支可含 :port；剥离
		// 后进 tunnel.in_ip，否则列表/前端把面板端口当入口端口。
		if len(addrs) == 0 {
			if v := strings.TrimSpace(node.ServerIP); v != "" {
				addrs = append(addrs, stripShareHostPort(v))
			}
		}
		for _, a := range addrs {
			if _, ok := set[a]; !ok {
				set[a] = struct{}{}
				ordered = append(ordered, a)
			}
		}
	}
	return strings.Join(ordered, ",")
}

func validateTunnelConnectIPConstraints(req map[string]interface{}) error {
	// PORT-CLOSURE ConnectIP（顺手收口）：自定义连接 IP 只做格式
	// 校验、不剥离——存储 chain_tunnel.connect_ip 保持原值（R30
	// F-02 口径，消费点 selectTunnelDialHost 已剥离）；双端口值
	// 单次剥离穿透，此处直接拒绝。空值放行（走节点地址 pick 口径）。
	validateConnectIP := func(v string) error {
		if strings.TrimSpace(v) == "" {
			return nil
		}
		return IsValidNodeAddress(strings.TrimSpace(v))
	}
	outNodes := asMapSlice(req["outNodeId"])
	if len(outNodes) > 1 {
		for _, item := range outNodes {
			if strings.TrimSpace(asString(item["connectIp"])) != "" {
				return fmt.Errorf("多出口隧道不支持设置自定义连接IP")
			}
		}
	}
	for _, item := range outNodes {
		if err := validateConnectIP(asString(item["connectIp"])); err != nil {
			return fmt.Errorf("自定义连接IP格式无效：%v", err)
		}
	}

	for hopIdx, hopRaw := range asAnySlice(req["chainNodes"]) {
		hopNodes := asMapSlice(hopRaw)
		if len(hopNodes) <= 1 {
			continue
		}

		for _, item := range hopNodes {
			if strings.TrimSpace(asString(item["connectIp"])) != "" {
				return fmt.Errorf("转发链第%d跳有多个节点时不支持设置自定义连接IP", hopIdx+1)
			}
		}
	}
	for _, hopRaw := range asAnySlice(req["chainNodes"]) {
		for _, item := range asMapSlice(hopRaw) {
			if err := validateConnectIP(asString(item["connectIp"])); err != nil {
				return fmt.Errorf("自定义连接IP格式无效：%v", err)
			}
		}
	}

	return nil
}

// tunnelAutoSegmentPort 是验证段定型的一个自动段口：请求未指定端口
// （port<=0）由 prepare 经 PickRandomNodePortTx 定型，落在
// state.SegmentPorts 里（type-2 经 OutNodes/ChainHops 同步一份，
// type-1 游离段只在 SegmentPorts 里）。
type tunnelAutoSegmentPort struct {
	key    tunnelChainPortKey
	nodeID int64
	port   int
}

// tunnelAutoSegmentPorts 从验证段定型态里取出全部自动段口：
// SegmentPorts 的键（chainType, inx, nodeID）与请求槽位一一对应，
// 请求槽位未指定端口的即自动口。显式口不在此列（间隙另有探针一次拦截）。
func tunnelAutoSegmentPorts(state *tunnelCreateState, req map[string]interface{}) []tunnelAutoSegmentPort {
	if state == nil || req == nil {
		return nil
	}
	var auto []tunnelAutoSegmentPort
	for idx, item := range asMapSlice(req["outNodeId"]) {
		if asInt(item["port"], 0) > 0 {
			continue
		}
		nodeID := asInt64(item["nodeId"], 0)
		if nodeID <= 0 {
			continue
		}
		key := tunnelChainPortKey{chainType: 3, inx: idx + 1, nodeID: nodeID}
		if port, ok := state.SegmentPorts[key]; ok && port > 0 {
			auto = append(auto, tunnelAutoSegmentPort{key: key, nodeID: nodeID, port: port})
		}
	}
	for hopIdx, hopRaw := range asAnySlice(req["chainNodes"]) {
		for _, item := range asMapSlice(hopRaw) {
			if asInt(item["port"], 0) > 0 {
				continue
			}
			nodeID := asInt64(item["nodeId"], 0)
			if nodeID <= 0 {
				continue
			}
			key := tunnelChainPortKey{chainType: 2, inx: hopIdx + 1, nodeID: nodeID}
			if port, ok := state.SegmentPorts[key]; ok && port > 0 {
				auto = append(auto, tunnelAutoSegmentPort{key: key, nodeID: nodeID, port: port})
			}
		}
	}
	return auto
}

// retargetTunnelSegmentPort 把定型态里 (nodeID, oldPort) 的全部段口
// 改指 newPort：SegmentPorts＋OutNodes/ChainHops 须同步（提交段
// applyTunnelPortsToRequest 与运行时装配各读一份）。同节点同口的
// 段共享一个口（prepare 的 allocated 口径），一并改指。
func retargetTunnelSegmentPort(state *tunnelCreateState, nodeID int64, oldPort, newPort int) {
	if state == nil || oldPort <= 0 || newPort <= 0 {
		return
	}
	for key, port := range state.SegmentPorts {
		if key.nodeID == nodeID && port == oldPort {
			state.SegmentPorts[key] = newPort
		}
	}
	for i := range state.OutNodes {
		if state.OutNodes[i].NodeID == nodeID && state.OutNodes[i].Port == oldPort {
			state.OutNodes[i].Port = newPort
		}
	}
	for hi := range state.ChainHops {
		for i := range state.ChainHops[hi] {
			if state.ChainHops[hi][i].NodeID == nodeID && state.ChainHops[hi][i].Port == oldPort {
				state.ChainHops[hi][i].Port = newPort
			}
		}
	}
}

// repickTunnelSegmentPort 为一个被 live 探针命中的自动段口重挑新口：
// 排除已试口（PickRandomNodePortExcludingTx），其余与创建选口同口
// 径（节点端口池＋统一四源占用）。throwaway 事务、只读即回滚。
func (h *Handler) repickTunnelSegmentPort(nodeID int64, tried map[int]bool) (int, error) {
	tx := h.repo.BeginTx()
	if tx.Error != nil {
		return 0, markRepoError(tx.Error)
	}
	defer tx.Rollback()
	port, err := h.repo.PickRandomNodePortExcludingTx(tx, nodeID, map[int64]int{}, 0, tried)
	if err != nil {
		// R2-F4-01：仓储直通，标记后由调用方守卫泛化（与
		// resolveTunnelSegmentPort 的选口失败口径一致）。
		return 0, markRepoError(err)
	}
	return port, nil
}

// probeTunnelAutoSegmentPortsLive 探验证段定型的自动段口的 live 监听态
// （F2-PORT-01 P0-2，创建面）：与转发创建的 probeForwardEntryPortLive
// 同机制（CheckPortListening 问 agent 扫节点 /proc/net），只探自动
// 口、命中即换口重试（上限 forwardPortRetryAttempts 次）。探针失败
// fail-open（离线/旧 agent/超时只记日志、沿用 DB 结论，不拒单）；
// 5 次仍撞回末次碰撞文案（tunnelValidationError，原文回）；选口
// 耗尽等仓储错已标记、由调用方守卫泛化。
func (h *Handler) probeTunnelAutoSegmentPortsLive(state *tunnelCreateState, req map[string]interface{}) error {
	auto := tunnelAutoSegmentPorts(state, req)
	if len(auto) == 0 {
		return nil
	}
	tried := make(map[int64]map[int]bool)
	var lastHit string
	for attempt := 0; attempt < forwardPortRetryAttempts; attempt++ {
		byNode := make(map[int64][]int)
		for _, seg := range auto {
			byNode[seg.nodeID] = append(byNode[seg.nodeID], seg.port)
		}
		seenHit := make(map[int64]map[int]bool)
		var hits []tunnelAutoSegmentPort
		for nodeID, ports := range byNode {
			listening, _, err := h.probeForwardPortsOnNode(nodeID, ports)
			if err != nil {
				log.Printf("F2-PORT-01 live port probe skipped node_id=%d err=%v", nodeID, err)
				continue
			}
			for _, p := range listening {
				for _, seg := range auto {
					if seg.nodeID != nodeID || seg.port != p {
						continue
					}
					if seenHit[nodeID] == nil {
						seenHit[nodeID] = make(map[int]bool)
					}
					if seenHit[nodeID][p] {
						continue
					}
					seenHit[nodeID][p] = true
					hits = append(hits, seg)
				}
			}
		}
		if len(hits) == 0 {
			return nil
		}
		for _, hit := range hits {
			lastHit = fmt.Sprintf("节点 %s 端口 %d 已被节点上其他进程占用", h.nodeLabel(hit.nodeID), hit.port)
			if tried[hit.nodeID] == nil {
				tried[hit.nodeID] = make(map[int]bool)
			}
			tried[hit.nodeID][hit.port] = true
		}
		if attempt == forwardPortRetryAttempts-1 {
			break
		}
		for _, hit := range hits {
			newPort, err := h.repickTunnelSegmentPort(hit.nodeID, tried[hit.nodeID])
			if err != nil {
				return err
			}
			retargetTunnelSegmentPort(state, hit.nodeID, hit.port, newPort)
			for i := range auto {
				if auto[i].nodeID == hit.nodeID && auto[i].port == hit.port {
					auto[i].port = newPort
				}
			}
		}
	}
	if lastHit == "" {
		return nil
	}
	return tunnelValidationErrorMsg(lastHit)
}

// recheckTunnelCreatePortsTx 是创建提交段的锁内 DB 复检（与更新面
// finalPortNodes 复检同形）：验证段定型的全部段口（OutNodes/
// ChainHops/SegmentPorts，含游离段口）逐口过跨表占用；入口 inPort
// 过 DB 三检（validateTunnelEntryInPortTx）。live 占用已在间隙探
// 过，此处只复检 DB 面，堵验证段之后被并发占用的窗口。命中回
// tunnelValidationError（原文回），仓储错已标记。
func (h *Handler) recheckTunnelCreatePortsTx(tx *gorm.DB, state *tunnelCreateState, req map[string]interface{}) error {
	if state == nil {
		return nil
	}
	finalPortNodes := append([]tunnelRuntimeNode{}, state.OutNodes...)
	for _, hop := range state.ChainHops {
		finalPortNodes = append(finalPortNodes, hop...)
	}
	for key, port := range state.SegmentPorts {
		finalPortNodes = append(finalPortNodes, tunnelRuntimeNode{NodeID: key.nodeID, Port: port})
	}
	for _, n := range finalPortNodes {
		if n.Port <= 0 {
			continue
		}
		node := state.Nodes[n.NodeID]
		if node == nil {
			continue
		}
		occupied, err := h.repo.NodePortOccupiedForTunnelTx(tx, n.NodeID, n.Port, 0)
		if err != nil {
			// R2-F4-01：仓储直通，标记后由调用方守卫泛化。
			return markRepoError(err)
		}
		if occupied {
			return tunnelValidationErrorf("节点 %s 端口 %d 已被占用", node.Name, n.Port)
		}
	}
	return h.validateTunnelEntryInPortTx(tx, req, state, 0)
}

func applyTunnelPortsToRequest(req map[string]interface{}, state *tunnelCreateState) {
	if req == nil || state == nil {
		return
	}
	outPorts := make(map[int64]int)
	for _, n := range state.OutNodes {
		outPorts[n.NodeID] = n.Port
	}
	for _, item := range asMapSlice(req["outNodeId"]) {
		nodeID := asInt64(item["nodeId"], 0)
		if port, ok := outPorts[nodeID]; ok && port > 0 {
			item["port"] = port
		}
	}

	chainPorts := make(map[int64]int)
	for _, hop := range state.ChainHops {
		for _, n := range hop {
			chainPorts[n.NodeID] = n.Port
		}
	}
	for _, hopRaw := range asAnySlice(req["chainNodes"]) {
		for _, item := range asMapSlice(hopRaw) {
			nodeID := asInt64(item["nodeId"], 0)
			if port, ok := chainPorts[nodeID]; ok && port > 0 {
				item["port"] = port
			}
		}
	}

	// L9 观察 1：按 (chainType, inx, nodeID) 精确回写 prepare 解析的
	// 全部段口。按节点回写覆盖不到 type-1 的游离段行（不在
	// state.OutNodes/ChainHops 里），省略 port 的行到
	// replaceTunnelChainsTx 时仍是 0、被随机重挑且无回执警示；
	// 精确键与落库迭代同序（outNodeId→3、chainNodes 组序→2），
	// 回写值与 prepare 定型值逐行一致。
	if len(state.SegmentPorts) > 0 {
		for idx, item := range asMapSlice(req["outNodeId"]) {
			nodeID := asInt64(item["nodeId"], 0)
			if port, ok := state.SegmentPorts[tunnelChainPortKey{chainType: 3, inx: idx + 1, nodeID: nodeID}]; ok && port > 0 {
				item["port"] = port
			}
		}
		for hopIdx, hopRaw := range asAnySlice(req["chainNodes"]) {
			for _, item := range asMapSlice(hopRaw) {
				nodeID := asInt64(item["nodeId"], 0)
				if port, ok := state.SegmentPorts[tunnelChainPortKey{chainType: 2, inx: hopIdx + 1, nodeID: nodeID}]; ok && port > 0 {
					item["port"] = port
				}
			}
		}
	}
}

func (h *Handler) applyTunnelRuntime(state *tunnelCreateState) ([]int64, []int64, error) {
	return h.applyTunnelRuntimeWithMode(state, false)
}

func (h *Handler) applyTunnelRuntimeUpsert(state *tunnelCreateState) ([]int64, []int64, error) {
	return h.applyTunnelRuntimeWithMode(state, true)
}

func (h *Handler) applyTunnelRuntimeWithMode(state *tunnelCreateState, upsert bool) ([]int64, []int64, error) {
	if h == nil || state == nil {
		return nil, nil, errors.New("invalid tunnel runtime state")
	}
	// K1-05：把隧道行协议写入 state，段协议回落（生成面）与探针
	// 面自此同源——state 各装配点（创建/更新/reconstruct）不再各
	// 自查库。隧道行协议是创建/更新面的权威字段（tunnel.protocol
	// 有 default 'tls' 且过 normalize），此处以库中现值为准。
	if tr, terr := h.getTunnelRecord(state.TunnelID); terr == nil && tr != nil {
		state.TunnelProtocol = normalizeTunnelProtocol(tr.Protocol)
	}
	createdChains := make([]int64, 0)
	createdServices := make([]int64, 0)
	if state.Type != 2 {
		return createdChains, createdServices, nil
	}
	// R18-B7-01：入口非空防御门——与 validateTunnelRuntimeBeforeApply
	// 同判据；直接调本函数的路径也不得静默下发空入口。
	if len(state.InNodes) == 0 {
		return createdChains, createdServices, errors.New("隧道缺少入口节点，请先修正隧道配置")
	}
	// R18-F1-01 (D-3): distribute tunnel certificates to every node
	// of this tunnel before rendering, then gate the render on the
	// resulting ready set. ensure() never fails the deploy for a
	// node that was never issued certificates (those segments keep
	// the legacy form); it fails the deploy fail-closed only when a
	// previously-issued node still has no certificate after the
	// re-issue attempt — nothing is pushed in that case, so the
	// running chain keeps its last-good config.
	tlsReady, err := h.tunnelTLSReadyForState(state)
	if err != nil {
		return createdChains, createdServices, err
	}

	for _, inNode := range state.InNodes {
		targets := state.OutNodes
		if len(state.ChainHops) > 0 {
			targets = state.ChainHops[0]
		} else {
			targets = h.orderBestExitTargets(state.TunnelID, inNode.NodeID, targets)
		}
		chainData, err := h.buildTunnelChainConfig(state.TunnelID, inNode.NodeID, targets, state.Nodes, state.IPPreference, tlsReady, tunnelRuntimeNodeIDs(state.InNodes), state.TunnelProtocol)
		if err != nil {
			return createdChains, createdServices, err
		}
		if err := h.applyTunnelChainOnNode(inNode.NodeID, chainData, upsert); err != nil {
			if reason, ok := deferTunnelRuntimeApplyReason(err); ok {
				noteTunnelRuntimeSkipped(state, inNode.NodeID, reason, err.Error(), "转发链")
				continue
			}
			return createdChains, createdServices, fmt.Errorf("入口节点 %s 下发转发链失败: %w", nodeDisplayName(state.Nodes[inNode.NodeID]), err)
		}
		createdChains = append(createdChains, inNode.NodeID)
	}

	for i, hop := range state.ChainHops {
		for _, chainNode := range hop {
			nextTargets := state.OutNodes
			if i+1 < len(state.ChainHops) {
				nextTargets = state.ChainHops[i+1]
			} else {
				nextTargets = h.orderBestExitTargets(state.TunnelID, chainNode.NodeID, nextTargets)
			}
			node := state.Nodes[chainNode.NodeID]
			if node != nil && node.Status != 1 {
				noteTunnelRuntimeSkipped(state, chainNode.NodeID, "offline", "节点状态为离线", "转发链/服务")
				continue
			}
			chainData, err := h.buildTunnelChainConfig(state.TunnelID, chainNode.NodeID, nextTargets, state.Nodes, state.IPPreference, tlsReady, tunnelRuntimeNodeIDs(hop), state.TunnelProtocol)
			if err != nil {
				return createdChains, createdServices, err
			}
			if err := h.applyTunnelChainOnNode(chainNode.NodeID, chainData, upsert); err != nil {
				if reason, ok := deferTunnelRuntimeApplyReason(err); ok {
					noteTunnelRuntimeSkipped(state, chainNode.NodeID, reason, err.Error(), "转发链")
					continue
				}
				return createdChains, createdServices, fmt.Errorf("转发链节点 %s 下发转发链失败: %w", nodeDisplayName(state.Nodes[chainNode.NodeID]), err)
			}
			createdChains = append(createdChains, chainNode.NodeID)

			// R18-F1-01: this listener's dialers are the entry
			// nodes (first hop) or the previous hop's nodes.
			dialerIDs := tunnelRuntimeNodeIDs(state.InNodes)
			if i > 0 {
				dialerIDs = tunnelRuntimeNodeIDs(state.ChainHops[i-1])
			}
			serviceData := h.buildTunnelChainServiceConfig(state.TunnelID, chainNode, state.Nodes[chainNode.NodeID], len(nextTargets), tlsReady, dialerIDs, state.TunnelProtocol)
			if err := h.addTunnelServiceOnNodeWithMode(chainNode.NodeID, state.TunnelID, serviceData, upsert); err != nil {
				if reason, ok := deferTunnelRuntimeApplyReason(err); ok {
					noteTunnelRuntimeSkipped(state, chainNode.NodeID, reason, err.Error(), "服务")
					continue
				}
				return createdChains, createdServices, fmt.Errorf("转发链节点 %s 下发服务失败: %w", nodeDisplayName(state.Nodes[chainNode.NodeID]), err)
			}
			createdServices = append(createdServices, chainNode.NodeID)
		}
	}

	for _, outNode := range state.OutNodes {
		node := state.Nodes[outNode.NodeID]
		if node != nil && node.Status != 1 {
			noteTunnelRuntimeSkipped(state, outNode.NodeID, "offline", "节点状态为离线", "服务")
			continue
		}
		// R18-F1-01: the exit listener's dialers are the entry
		// nodes (no middle hops) or the last hop's nodes.
		dialerIDs := tunnelRuntimeNodeIDs(state.InNodes)
		if n := len(state.ChainHops); n > 0 {
			dialerIDs = tunnelRuntimeNodeIDs(state.ChainHops[n-1])
		}
		serviceData := h.buildTunnelChainServiceConfig(state.TunnelID, outNode, state.Nodes[outNode.NodeID], 1, tlsReady, dialerIDs, state.TunnelProtocol)
		if err := h.addTunnelServiceOnNodeWithMode(outNode.NodeID, state.TunnelID, serviceData, upsert); err != nil {
			if reason, ok := deferTunnelRuntimeApplyReason(err); ok {
				noteTunnelRuntimeSkipped(state, outNode.NodeID, reason, err.Error(), "服务")
				continue
			}
			return createdChains, createdServices, fmt.Errorf("出口节点 %s 下发服务失败: %w", nodeDisplayName(state.Nodes[outNode.NodeID]), err)
		}
		createdServices = append(createdServices, outNode.NodeID)
	}

	return createdChains, createdServices, nil
}

func (h *Handler) applyTunnelChainOnNode(nodeID int64, chainData map[string]interface{}, upsert bool) error {
	if upsert {
		return h.upsertTunnelChainOnNode(nodeID, chainData)
	}
	_, err := h.sendNodeCommand(nodeID, "AddChains", chainData, true, false)
	return err
}

func (h *Handler) applyBestExitChainOrder(tunnelID, ownerNodeID int64, outNodes []chainNodeRecord, scores []bestExitCandidateScore, ipPreference string, dialerGroup []int64) error {
	if h == nil {
		log.Printf("best_exit: invalid chain update context tunnel=%d owner=%d", tunnelID, ownerNodeID)
		return errors.New("invalid best exit chain update context")
	}
	if tunnelID <= 0 || ownerNodeID <= 0 || len(outNodes) == 0 {
		log.Printf("best_exit: invalid chain update input tunnel=%d owner=%d exits=%d", tunnelID, ownerNodeID, len(outNodes))
		return fmt.Errorf("invalid best exit chain update input tunnel=%d owner=%d exits=%d", tunnelID, ownerNodeID, len(outNodes))
	}
	targets := chainRecordsToRuntimeTargets(outNodes)
	orderedIDs := make([]int64, 0, len(scores))
	for _, score := range scores {
		if score.ExitNodeID > 0 {
			orderedIDs = append(orderedIDs, score.ExitNodeID)
		}
	}
	targets = orderRuntimeTargetsByNodeID(targets, orderedIDs)
	nodes := make(map[int64]*nodeRecord, len(targets)+1)
	if owner, err := h.getNodeRecord(ownerNodeID); err == nil && owner != nil {
		nodes[ownerNodeID] = owner
	}
	for _, target := range targets {
		if node, err := h.getNodeRecord(target.NodeID); err == nil && node != nil {
			nodes[target.NodeID] = node
		}
	}
	// R18-R2-F1-01: the dialer group is the full set of nodes that
	// dial these targets — the owner's own group (the entry nodes
	// when there are no middle hops, the last hop otherwise), as
	// passed by the caller (probeBestExitOwners). It is what the
	// dialer gate in buildTunnelChainConfig reads: a verified
	// dialer flips only when it, its target, and every sibling
	// dialer are ready, mirroring the listener's flip predicate
	// exactly. Passing nil here used to re-render every reorder
	// as a legacy dialer and push it over the running verified
	// chain, while the peer listener stayed verified
	// (RequireAndVerifyClientCert) — the legacy dialer has no
	// client certificate, so the leg broke until the next full
	// redeploy. The group must therefore be known before anything
	// is pushed: a TLS-family reorder with an unknown group, an
	// unreadable ready set, or a previously-issued leg member
	// that is no longer ready is refused outright (the prober
	// records the failure and retries on a later round), so the
	// running chain keeps its last-good config.
	tunnelProtocol := h.tunnelProtocolOf(tunnelID)
	usesTLS := isVerifiedTLSTunnelProtocol(tunnelProtocol)
	if !usesTLS {
		for _, target := range targets {
			if isVerifiedTLSTunnelProtocol(effectiveSegmentProtocol(target.Protocol, tunnelProtocol)) {
				usesTLS = true
				break
			}
		}
	}
	if usesTLS && len(dialerGroup) == 0 {
		log.Printf("best_exit: refusing reorder without a dialer group tunnel=%d owner=%d (TLS tunnel, unknown group would render a legacy dialer)", tunnelID, ownerNodeID)
		return fmt.Errorf("best_exit: 隧道 %d 的拨号组未知，拒绝重排（TLS 隧道无拨号组会渲出未验证拨号端）", tunnelID)
	}
	tlsIDs := make([]int64, 0, len(targets)+len(dialerGroup)+1)
	seen := make(map[int64]bool, len(targets)+len(dialerGroup)+1)
	addTLSID := func(id int64) {
		if id > 0 && !seen[id] {
			seen[id] = true
			tlsIDs = append(tlsIDs, id)
		}
	}
	addTLSID(ownerNodeID)
	for _, t := range targets {
		addTLSID(t.NodeID)
	}
	for _, id := range dialerGroup {
		addTLSID(id)
	}
	tlsReady, err := h.tunnelTLSReadyMapErr(tlsIDs)
	if err != nil {
		log.Printf("best_exit: refusing reorder, ready set unreadable tunnel=%d owner=%d err=%v", tunnelID, ownerNodeID, err)
		return fmt.Errorf("best_exit: 隧道 %d 的证书就绪态读取失败，拒绝重排: %w", tunnelID, err)
	}
	if usesTLS && h.bestExitReorderWouldDowngrade(ownerNodeID, targets, tunnelProtocol, dialerGroup, tlsReady) {
		log.Printf("best_exit: refusing reorder that would downgrade a verified leg tunnel=%d owner=%d", tunnelID, ownerNodeID)
		return fmt.Errorf("best_exit: 隧道 %d 重排会把已验证链路降级为未验证，拒绝重排（请检查节点证书状态后重新部署）", tunnelID)
	}
	chainData, err := h.buildTunnelChainConfig(tunnelID, ownerNodeID, targets, nodes, ipPreference, tlsReady, dialerGroup)
	if err != nil {
		log.Printf("best_exit: build chain failed tunnel=%d owner=%d err=%v", tunnelID, ownerNodeID, err)
		return err
	}
	if err := h.applyTunnelChainOnNode(ownerNodeID, chainData, true); err != nil {
		log.Printf("best_exit: update chain failed tunnel=%d owner=%d err=%v", tunnelID, ownerNodeID, err)
		return err
	}
	log.Printf("best_exit: updated chain tunnel=%d owner=%d best_exit=%d", tunnelID, ownerNodeID, targets[0].NodeID)
	return nil
}

func (h *Handler) upsertTunnelChainOnNode(nodeID int64, chainData map[string]interface{}) error {
	if h == nil {
		return errors.New("invalid tunnel chain context")
	}
	chainName := asString(chainData["name"])
	if strings.TrimSpace(chainName) == "" {
		return errors.New("转发链名称不能为空")
	}
	payload := map[string]interface{}{"chain": chainName, "data": chainData}
	_, err := h.sendNodeCommand(nodeID, "UpdateChains", payload, true, false)
	return err
}

func retryTunnelServiceAddWithCleanup(add func() error, cleanup func() error, wait time.Duration) error {
	if add == nil {
		return errors.New("invalid tunnel service add callback")
	}
	err := add()
	if err == nil || !isAddressAlreadyInUseError(err) {
		return err
	}
	if cleanup == nil {
		return err
	}
	if cleanupErr := cleanup(); cleanupErr != nil {
		return cleanupErr
	}
	if wait > 0 {
		time.Sleep(wait)
	}
	return add()
}

func (h *Handler) addTunnelServiceOnNode(nodeID, tunnelID int64, serviceData []map[string]interface{}) error {
	return h.addTunnelServiceOnNodeWithMode(nodeID, tunnelID, serviceData, false)
}

func (h *Handler) addTunnelServiceOnNodeWithMode(nodeID, tunnelID int64, serviceData []map[string]interface{}, upsert bool) error {
	if h == nil {
		return errors.New("invalid tunnel service context")
	}
	serviceName := fmt.Sprintf("%d_tls", tunnelID)
	if len(serviceData) > 0 {
		if name, ok := serviceData[0]["name"].(string); ok && strings.TrimSpace(name) != "" {
			serviceName = strings.TrimSpace(name)
		}
	}
	command := "AddService"
	if upsert {
		command = "UpdateService"
	}
	return retryTunnelServiceAddWithCleanup(
		func() error {
			_, err := h.sendNodeCommand(nodeID, command, serviceData, true, false)
			return err
		},
		func() error {
			_, err := h.sendNodeCommand(nodeID, "DeleteService", map[string]interface{}{"services": []string{serviceName}}, false, true)
			return err
		},
		tunnelServiceBindRetryDelay,
	)
}

func (h *Handler) rollbackTunnelRuntime(chainNodeIDs, serviceNodeIDs []int64, tunnelID int64, protocol string) error {
	if h == nil || tunnelID <= 0 {
		return nil
	}
	if protocol == "" {
		protocol = "tls"
	}
	var failures []error
	seenServices := make(map[int64]struct{})
	serviceNames := tunnelRuntimeServiceNames(tunnelID)
	for i := len(serviceNodeIDs) - 1; i >= 0; i-- {
		nodeID := serviceNodeIDs[i]
		if _, ok := seenServices[nodeID]; ok {
			continue
		}
		seenServices[nodeID] = struct{}{}
		if _, err := h.sendNodeCommand(nodeID, "DeleteService", map[string]interface{}{"services": serviceNames}, false, true); err != nil {
			failures = append(failures, fmt.Errorf("节点 %d DeleteService 补偿清理失败: %w", nodeID, err))
		}
	}

	seenChains := make(map[int64]struct{})
	chainName := fmt.Sprintf("chains_%d", tunnelID)
	for i := len(chainNodeIDs) - 1; i >= 0; i-- {
		nodeID := chainNodeIDs[i]
		if _, ok := seenChains[nodeID]; ok {
			continue
		}
		seenChains[nodeID] = struct{}{}
		if _, err := h.sendNodeCommand(nodeID, "DeleteChains", map[string]interface{}{"chain": chainName}, false, true); err != nil {
			failures = append(failures, fmt.Errorf("节点 %d DeleteChains 补偿清理失败: %w", nodeID, err))
		}
	}
	return errors.Join(failures...)
}

func shouldDeferTunnelRuntimeApplyError(err error) bool {
	_, ok := deferTunnelRuntimeApplyReason(err)
	return ok
}

// deferTunnelRuntimeApplyReason classifies a tunnel runtime apply
// error: offline nodes and command timeouts are deferred (the
// tunnel row is already committed, so the apply must not fail the
// request — but the skip must be recorded, warned about and
// retried, see noteTunnelRuntimeSkipped /
// handleTunnelRuntimeSkipped, R18-B4-01). A node that is online
// but whose command times out lands in the same "timeout" bucket
// as an offline node here — and, unlike before, now gets the same
// 30s retry carrier instead of diverging forever. Any other error
// (agent explicitly failed, bad config) is a hard failure.
func deferTunnelRuntimeApplyReason(err error) (string, bool) {
	// Storage diagnostics can contain "timeout" too. Unknown certificate
	// state must remain a hard failure instead of becoming a success receipt.
	if err == nil || isRepoError(err) {
		return "", false
	}
	msg := strings.ToLower(strings.TrimSpace(err.Error()))
	if msg == "" {
		return "", false
	}
	// X-R4-NEW-02：离线判型走 WS 哨兵 errors.Is(err, ws.ErrNodeOffline)，
	// 不再扫 "节点不在线" 文案——哨兵字面一改，文案扫描会把离线误判
	// 成硬失败。超时臂走哨兵 errors.Is(err, ws.ErrNodeResponseTimeout)
	// （X-R5-NEW-05）；"timeout" / "超时" 通用子串保留，只覆盖传输层
	// 超时文本（net "i/o timeout" 等非 ws 超时），不覆盖 ws 超时字面。
	if errors.Is(err, ws.ErrNodeOffline) {
		return "offline", true
	}
	// EF-R4P3 集成（X × EF-R4-NEW-08）：agent 明确拒绝
	// （*ws.CommandRejectedError——SendCommandContext 把
	// success=false 的回执定型为该型）且回执文本恰为当前离线哨兵
	// 字面时，同样判离线。哨兵只覆盖“写出前即失败”（会话不存在），
	// 覆盖不到 live 会话下 agent 回“节点不在线”的 KernelApply
	// 拒绝——后者是真实的离线信号，丢了它 syncRealmNodes 会把
	// 跳过读作硬失败，controlRealmForward 的 resume 回退分支
	// （realm.go）也就进不去。类型门是关键：只有 agent 明确拒绝
	// 才看文本（与 upgrade.go 的 containerFormRejectionMessage
	// 同口径），传输错误与普通 errors.New 即使文本巧合也不命中；
	// 比对用当前哨兵字面，哨兵一改写旧文本即失配，X-R4-NEW-02
	// 的负例与哨兵改写守卫仍成立。X-R5-NEW-03：比对先经 errors.As
	// 解出拒绝原文——面板侧 %w 前缀（如 "下发失败: ..."）不得遮住
	// agent 的拒绝文本，否则包装过的拒绝会静默退化成硬失败。
	var rejected *ws.CommandRejectedError
	if errors.As(err, &rejected) && strings.TrimSpace(rejected.Message) == strings.TrimSpace(ws.ErrNodeOffline.Error()) {
		return "offline", true
	}
	// X-R5-NEW-05：ws 等回执超时走哨兵 errors.Is(err,
	// ws.ErrNodeResponseTimeout)——超时文案一改仍判 pending。
	if errors.Is(err, ws.ErrNodeResponseTimeout) {
		return "timeout", true
	}
	if strings.Contains(msg, "timeout") || strings.Contains(msg, "超时") {
		return "timeout", true
	}
	return "", false
}

// noteTunnelRuntimeSkipped records one skipped node on the apply
// state (first skip per node wins — a chain node whose chain push
// and service push both defer is one skipped node, not two) and
// logs it with tunnel/node/step, so a skip is never silent even
// on paths without a user receipt (background redeploy).
func noteTunnelRuntimeSkipped(state *tunnelCreateState, nodeID int64, reason, detail, step string) {
	if state == nil || nodeID <= 0 {
		return
	}
	for _, s := range state.SkippedNodes {
		if s.NodeID == nodeID {
			return
		}
	}
	name := nodeDisplayName(state.Nodes[nodeID])
	state.SkippedNodes = append(state.SkippedNodes, tunnelRuntimeSkippedNode{
		NodeID: nodeID,
		Name:   name,
		Reason: reason,
		Detail: detail,
	})
	log.Printf("tunnel runtime apply skipped node_id=%d node=%s tunnel_id=%d step=%s reason=%s err=%v", nodeID, name, state.TunnelID, step, reason, detail)
}

// tunnelRuntimeSkippedWarning renders one skipped node for a
// receipt: it names the node, the cause and the retry, so the
// operator can tell a deferred node from a healthy one.
// retryQueued is scheduleNodeLocalRuntimeRetry's verdict: false
// means the node already exhausted its automatic retries
// (R18-F3-02), and the receipt must say so instead of promising a
// retry. The queued branch no longer names "30 秒": with backoff
// the delay is 30s only on the first streak.
func tunnelRuntimeSkippedWarning(s tunnelRuntimeSkippedNode, retryQueued bool) string {
	cause := "不在线"
	if s.Reason == "timeout" {
		cause = "下发超时"
	}
	if !retryQueued {
		return fmt.Sprintf("节点「%s」%s，已跳过隧道运行时下发，自动重试已达上限，需人工处理", s.Name, cause)
	}
	return fmt.Sprintf("节点「%s」%s，已跳过隧道运行时下发，已排期自动重试", s.Name, cause)
}

// appendSkippedPendingWarning renders a typed offline-skip set as one
// pending receipt line and queues the shared 30s local-runtime retry
// carrier for every skipped node (X-R4-NEW-01, EF-NEW-03 同形）：
// the skip is neither silent success nor failure — the receipt names
// the nodes and the queued retry, and the carrier converges the
// online-but-timed-out case that has no reconnect event. Empty skip
// sets leave warnings untouched.
func (h *Handler) appendSkippedPendingWarning(warnings []string, skipped []int64) []string {
	if len(skipped) == 0 {
		return warnings
	}
	queued := h.scheduleSkippedNodeRetries(skipped)
	return append(warnings, h.skippedNodesPendingReason(skipped, queued))
}

// scheduleSkippedNodeRetries queues the shared 30s local-runtime
// retry carrier (scheduleNodeLocalRuntimeRetry) for every node a
// user-facing sync skipped offline, and reports whether all of them
// were queued (EF-NEW-03): a node that already exhausted its
// automatic retry streak stays unqueued and needs manual handling.
// The online-but-timed-out case has no reconnect event to converge
// on, so without this carrier the config would sit unapplied until
// the next manual change or repush. Queuing is idempotent — an
// already-queued node stays queued, it is not queued twice.
func (h *Handler) scheduleSkippedNodeRetries(skipped []int64) bool {
	if h == nil {
		return false
	}
	queued := true
	for _, nodeID := range skipped {
		if !h.scheduleNodeLocalRuntimeRetry(nodeID) {
			queued = false
		}
	}
	return queued
}

// exhaustedSkippedNodeRetries returns the subset of skipped nodes whose
// automatic retry streak is already exhausted (gave up, R18-F3-02):
// scheduleSkippedNodeRetries refuses to queue them, so the receipt must
// name them as needing manual handling instead of promising a retry
// (EF-R4-NEW-02). The bool from scheduleSkippedNodeRetries is the
// trigger; this is the precise set — a node that queued fine is never
// listed here even when a sibling in the same batch is exhausted.
func (h *Handler) exhaustedSkippedNodeRetries(skipped []int64) []int64 {
	if h == nil || len(skipped) == 0 {
		return nil
	}
	h.upgradeMu.Lock()
	defer h.upgradeMu.Unlock()
	var exhausted []int64
	for _, nodeID := range skipped {
		if st := h.nodeLocalRuntimeRetryFail[nodeID]; st != nil && st.gaveUp {
			exhausted = append(exhausted, nodeID)
		}
	}
	return exhausted
}

// skippedNodesPendingReason renders the typed offline-skip set as
// one user-facing pending line (EF-NEW-03): which nodes were
// skipped and whether a retry is queued. Built from node IDs, never
// by scanning warning text; the retryQueued branch mirrors
// tunnelRuntimeSkippedWarning's wording.
func (h *Handler) skippedNodesPendingReason(skipped []int64, retryQueued bool) string {
	names := make([]string, 0, len(skipped))
	for _, nodeID := range skipped {
		name := fmt.Sprintf("%d", nodeID)
		if node, _ := h.getNodeRecord(nodeID); node != nil && strings.TrimSpace(node.Name) != "" {
			name = strings.TrimSpace(node.Name)
		}
		names = append(names, name)
	}
	if !retryQueued {
		return fmt.Sprintf("节点 %s 不在线，已跳过下发，自动重试已达上限，需人工处理", strings.Join(names, "、"))
	}
	return fmt.Sprintf("节点 %s 不在线，已跳过下发，已排期自动重试", strings.Join(names, "、"))
}

// handleTunnelRuntimeSkipped drains the skips apply recorded on
// state: every skipped node gets the local-runtime retry carrier
// (scheduleNodeLocalRuntimeRetry — the same carrier the reconnect
// path uses, so an online node whose command timed out is
// re-pushed without waiting for a reconnect) and one warning line
// per node for the caller's receipt. Receipt-less callers
// (background redeploy) ignore the returned warnings; the log line
// from noteTunnelRuntimeSkipped is the record there. A node that
// already exhausted its retries (R18-F3-02) gets no new queue, and
// its warning says needs-manual-attention instead of promising a
// retry.
func (h *Handler) handleTunnelRuntimeSkipped(state *tunnelCreateState) []string {
	if state == nil || len(state.SkippedNodes) == 0 {
		return nil
	}
	warnings := make([]string, 0, len(state.SkippedNodes))
	for _, s := range state.SkippedNodes {
		queued := false
		if h != nil {
			queued = h.scheduleNodeLocalRuntimeRetry(s.NodeID)
		}
		warnings = append(warnings, tunnelRuntimeSkippedWarning(s, queued))
	}
	return warnings
}

// isNodeOfflineOrTimeoutError returns true when the error indicates a node
// is unreachable (offline or timed out), matching the same patterns used by
// shouldDeferTunnelRuntimeApplyError. A typed *nodeOfflineError is offline
// by construction (B-REALM-DEL: controlRealmForward now returns it for
// Delete/Resume, and its "S-04: 节点离线…" text matches neither the
// WS offline sentinel nor the timeout substrings below).
// X-R4-NEW-02: the offline arm is errors.Is(err, ws.ErrNodeOffline),
// not a "节点不在线" text scan — the sentinel's wording must be free
// to change without reclassifying offline as a hard failure.
func isNodeOfflineOrTimeoutError(err error) bool {
	if IsNodeOfflineError(err) {
		return true
	}
	return shouldDeferTunnelRuntimeApplyError(err)
}

// isNodeUnreachableError 判断错误是否属于「节点离线/不可达」类（R1 X-P1-1）：
// 结构化的 nodeOfflineError、既有离线/超时口径，以及传输层不可达特征
// （SSH 拨号失败、连接拒绝、无路由等）。节点在线但命令真实失败（ agent
// 明确回失败、远端返回业务错误等）不匹配，调用方据此区分待清理与硬失败。
func isNodeUnreachableError(err error) bool {
	if err == nil {
		return false
	}
	if IsNodeOfflineError(err) {
		return true
	}
	if isNodeOfflineOrTimeoutError(err) {
		return true
	}
	msg := strings.ToLower(strings.TrimSpace(err.Error()))
	for _, pattern := range []string{
		"节点不可达",
		"unable to connect",
		"connection refused",
		"no route to host",
		"network is unreachable",
		"connection reset",
	} {
		if strings.Contains(msg, pattern) {
			return true
		}
	}
	return false
}

// tunnelRelayMetadata 是 relay connector/handler 在给定隧道协议下的
// metadata 全集。链 builder（buildTunnelChainConfig /
// buildTunnelChainServiceConfig）共用同一构造，防止生成面参数
// 漂移——F-UDP-7：生成面曾缺 mux.maxFrameSize /
// mux.maxStreamBuffer，其中 MaxStreamBuffer 有效值 64KB（库默认）
// vs 本地 2MB，接收方时单流在途窗被压小。
func tunnelRelayMetadata(protocol string) map[string]interface{} {
	metadata := map[string]interface{}{}
	if isTCPTunnelProtocol(protocol) {
		metadata["nodelay"] = true
		metadata["mux.keepaliveInterval"] = "15s"
		metadata["mux.keepaliveTimeout"] = "45s"
		metadata["mux.maxFrameSize"] = 32768
		metadata["mux.maxStreamBuffer"] = 2097152
	}
	if isKCPTunnelProtocol(protocol) {
		metadata["connectTimeout"] = "30s"
		metadata["mux.keepaliveInterval"] = "15s"
		metadata["mux.keepaliveTimeout"] = "45s"
		metadata["mux.maxFrameSize"] = 32768
		metadata["mux.maxStreamBuffer"] = 2097152
	}
	return metadata
}

// effectiveSegmentProtocol 是段协议的生成面统一口径（K1-05 收口）：
// 段行 protocol 优先、空回落隧道协议——与质量探针面
// chainSegmentProtocol（control_plane.go，自述为统一准绳）逐字
// 同义。此前 runtime 生成面与诊断组装面多处把空段回落字面量
// "tls"，与探针面分歧：存量空 protocol 行在隧道协议为 kcp 时会
// 生成 TLS 腿、探针面却按 UDP 段记「未测」。所有生成/组装面的
// 段协议回落一律经此函数（tunnelProtocol 由调用方按隧道解析，
// 见 tunnelKCPKey 与 applyTunnelRuntime
// 的 state 装配）。
func effectiveSegmentProtocol(segmentProtocol, tunnelProtocol string) string {
	return chainSegmentProtocol(segmentProtocol, tunnelProtocol)
}

// tunnelProtocolOf 返回隧道行自身的协议（归一化小写）。优先用
// state 在 apply 入口装配的 TunnelProtocol（调用方经 state 形参
// 传入当前 state 的值），未装配时回落查库；无 Handler、无 repo
// 或读失败时返回 ""，段回落随之退化为段行自身协议——存量段行
// protocol 恒非空（F-UDP-4 后创建/更新面强制必填），只有隧道与
// 段双空的极端存量行才退化到 builder 的非 KCP 分支。
func (h *Handler) tunnelProtocolOf(tunnelID int64, stateProtocol ...string) string {
	if len(stateProtocol) > 0 && strings.TrimSpace(stateProtocol[0]) != "" {
		return normalizeTunnelProtocol(stateProtocol[0])
	}
	if h == nil || h.repo == nil || tunnelID <= 0 {
		return ""
	}
	tr, err := h.repo.GetTunnelRecord(tunnelID)
	if err != nil || tr == nil {
		return ""
	}
	return normalizeTunnelProtocol(tr.Protocol)
}

// tunnelKCPKey 派生一条本地链隧道的 KCP 段密钥（K1-01）：仅当
// 隧道协议或任一段协议为 kcp 时才需要；非 KCP 隧道返回 "" 且不
// 报错。KCP 隧道而密钥派生失败（jwtSecret 缺失等）返回错误——
// 宁可整条隧道下发失败，也不生成回落公开默认密钥的 KCP 配置。
func (h *Handler) tunnelKCPKey(tunnelID int64, tunnelProtocol string, segmentProtocols ...string) (string, error) {
	needs := isKCPTunnelProtocol(tunnelProtocol)
	for _, p := range segmentProtocols {
		if isKCPTunnelProtocol(effectiveSegmentProtocol(p, tunnelProtocol)) {
			needs = true
			break
		}
	}
	if !needs {
		return "", nil
	}
	key := KCPKeyFor(h.jwtSecret, tunnelID)
	if key == "" {
		return "", errors.New("KCP 段密钥派生失败：面板密钥不可用")
	}
	return key, nil
}

func (h *Handler) buildTunnelChainConfig(tunnelID int64, fromNodeID int64, targets []tunnelRuntimeNode, nodes map[int64]*nodeRecord, ipPreference string, tlsReady map[int64]bool, dialerGroup []int64, stateProtocol ...string) (map[string]interface{}, error) {
	fromNode := nodes[fromNodeID]
	if fromNode == nil {
		return nil, errors.New("节点不存在")
	}
	if len(targets) == 0 {
		return nil, errors.New("转发链目标不能为空")
	}
	tunnelProtocol := h.tunnelProtocolOf(tunnelID, stateProtocol...)
	protocols := make([]string, 0, len(targets))
	for _, target := range targets {
		protocols = append(protocols, target.Protocol)
	}
	kcpKey, err := h.tunnelKCPKey(tunnelID, tunnelProtocol, protocols...)
	if err != nil {
		return nil, err
	}
	// FIX-KCPMEM（P1-04）：逐节点内存档位——拨号面按发起方
	// （fromNode）档位、每个目标的监听面按目标节点档位，构造在
	// buildTunnelChainServiceConfig 侧（同 nodeID 查同一档位表）。
	kcpTiers := h.kcpTiersForNodes(fromNodeID)
	fromTier := kcpTierOrDefault(kcpTiers, fromNodeID)
	fecOff := kcpFecOff(h.kcpFecMode())
	nodeItems := make([]map[string]interface{}, 0, len(targets))
	for idx, target := range targets {
		targetNode := nodes[target.NodeID]
		if targetNode == nil {
			return nil, errors.New("节点不存在")
		}
		host, err := selectTunnelDialHost(fromNode, targetNode, ipPreference, target.ConnectIP)
		if err != nil {
			return nil, err
		}
		port := target.Port
		if port <= 0 {
			return nil, errors.New("节点端口不能为空")
		}
		protocol := effectiveSegmentProtocol(target.Protocol, tunnelProtocol)
		// R18-F1-01 (D-3) migration gate, per segment: this dialer
		// leg renders verified TLS only when the segment protocol is
		// TLS-family AND this dialer, its target, and every other
		// node that dials the same target are TLS-ready (certs
		// distributed + verified). The dialer must mirror the
		// listener's flip predicate exactly: the listener flips
		// only when it AND all its dialers are ready (a verified
		// listener requires client certificates, so one legacy
		// dialer would be rejected). Checking only both endpoints
		// would point a verified dialer at a still-legacy listener
		// — the peer presents a random self-signed certificate,
		// verification fails, and the leg breaks. dialerGroup is
		// the full set of nodes that dial these targets (the
		// siblings of fromNode, including fromNode); an empty or
		// unknown group never flips the dialer. Any other
		// combination keeps the legacy form (no "tls" key). The
		// two ends flip together, one segment at a time, so a
		// running chain never breaks mid-migration.
		var dialerTLS map[string]interface{}
		if isVerifiedTLSTunnelProtocol(protocol) && tlsReady[fromNodeID] && tlsReady[target.NodeID] && len(dialerGroup) > 0 && allTunnelTLSReady(tlsReady, dialerGroup) {
			dialerTLS = tunnelTLSDialerConfig(target.NodeID)
		}
		connector := map[string]interface{}{
			"type": "relay",
		}
		if connectorMetadata := tunnelRelayMetadata(protocol); len(connectorMetadata) > 0 {
			connector["metadata"] = connectorMetadata
		}
		nodeItems = append(nodeItems, map[string]interface{}{
			"name":      fmt.Sprintf("node_%d", idx+1),
			"addr":      processServerAddress(fmt.Sprintf("%s:%d", host, port)),
			"connector": connector,
			"dialer":    buildTunnelDialerConfig(protocol, kcpKey, fromTier, fecOff, dialerTLS),
		})
	}

	strategy := runtimeTunnelStrategy(defaultString(strings.TrimSpace(targets[0].Strategy), "round"))
	hop := map[string]interface{}{
		"name": fmt.Sprintf("hop_%d", tunnelID),
		"selector": map[string]interface{}{
			"strategy":    strategy,
			"maxFails":    1,
			"failTimeout": int64(600000000000),
		},
		"nodes": nodeItems,
	}
	if strings.TrimSpace(fromNode.InterfaceName) != "" {
		hop["interface"] = fromNode.InterfaceName
	}

	return map[string]interface{}{
		"name": fmt.Sprintf("chains_%d", tunnelID),
		"hops": []map[string]interface{}{hop},
	}, nil
}

func (h *Handler) orderBestExitTargets(tunnelID, ownerNodeID int64, targets []tunnelRuntimeNode) []tunnelRuntimeNode {
	if len(targets) <= 1 || !isBestTunnelStrategy(targets[0].Strategy) {
		return append([]tunnelRuntimeNode(nil), targets...)
	}
	if h == nil || h.bestExit == nil {
		return append([]tunnelRuntimeNode(nil), targets...)
	}
	return h.bestExit.orderTargets(bestExitOwnerKey{TunnelID: tunnelID, OwnerNodeID: ownerNodeID}, targets)
}

func runtimeStrategyForTargets(owner tunnelRuntimeNode, targets []tunnelRuntimeNode) string {
	strategy := defaultString(owner.Strategy, "round")
	if len(targets) > 0 {
		strategy = defaultString(targets[0].Strategy, strategy)
	}
	return runtimeTunnelStrategy(strategy)
}

func (h *Handler) buildTunnelChainServiceConfig(tunnelID int64, chainNode tunnelRuntimeNode, node *nodeRecord, nextHopCandidateCount int, tlsReady map[int64]bool, dialerNodeIDs []int64, stateProtocol ...string) []map[string]interface{} {
	if node == nil {
		return nil
	}
	// K1-05：段协议回落与生成/探针面统一（空→隧道协议），不再
	// 回落字面量 "tls"；K1-01：KCP 段密钥按隧道派生、与拨号面
	// 同源。密钥派生失败时产出空配置（整条服务缺席），由上层
	// apply 的服务数校验报错——绝不下发无钥 KCP 配置。
	tunnelProtocol := h.tunnelProtocolOf(tunnelID, stateProtocol...)
	protocol := effectiveSegmentProtocol(chainNode.Protocol, tunnelProtocol)
	kcpKey, err := h.tunnelKCPKey(tunnelID, tunnelProtocol, chainNode.Protocol)
	if err != nil {
		log.Printf("tunnel %d chain service config skipped: %v", tunnelID, err)
		return nil
	}
	handlerCfg := map[string]interface{}{
		"type": "relay",
	}
	handlerMetadata := tunnelRelayMetadata(protocol)
	// KU10: relay BIND 是逐跳门控、逐跳传递的命令——x 的 relay
	// handler 对 BIND 在每一跳 handler 都先查 enableBind，未开即
	// 回 "relay: BIND is disabled" 拒绝、根本不进 chain 转发
	// （Phase F 收尾复验真机定性：本地多跳链 middle 未开 bind
	// 时第一跳即 0/6，middle 日志实锤）。本 builder 产出的服务
	// 只有 ChainType 2（中段）与 ChainType 3（出口）两种，全部
	// 位于 BIND 逐跳路径上，故无条件开 bind opt-in。KU9 的
	// 终端-only 口径（有 chain 即 forward、不查开关）已被真机
	// 证伪，勿回退。
	handlerMetadata["bind"] = true
	// 僵尸会话根治角色标记：本 builder 产出的全部段服务（中段
	// ChainType 2 与出口 ChainType 3）均为中途跳——其接受连接的
	// 对端恒为上一跳 agent、看不见真实客户端的签收，agent 只在
	// 此角色上启用「中途兜底」（源头沉默＋服务器滴流才拆）。入
	// 口判死（edge）只标在客户端直连的转发服务上（见
	// buildForwardServiceConfigs）；内核入站/nftables 链头没有
	// gost 服务、不在此覆盖内。
	handlerMetadata["reapRole"] = "backstop"
	if len(handlerMetadata) > 0 {
		handlerCfg["metadata"] = handlerMetadata
	}
	if nextHopCandidateCount > 1 {
		handlerCfg["retries"] = nextHopCandidateCount - 1
	}
	service := map[string]interface{}{
		"name": fmt.Sprintf("tunnel_%d", tunnelID),
		// 监听地址用节点自身的监听地址（按协议分取，见
		// nodeListenAddrForProtocol）：chainNode.ConnectIP 是拨号
		// 语义（上一跳拨它到达本节点，见 buildTunnelChainConfig /
		// selectTunnelDialHost），不是本节点的本地地址。CNIX/NAT 线路入口
		// IP 在目标机上不可绑，拿它当监听地址 agent 必报
		// "cannot assign requested address"。
		// R32-FIX-F01：监听地址先剥离 :port 再与链端口拼接（须用
		// JoinHostPort：裸 IPv6 直拼会被 processServerAddress 误读，
		// 见 realm.go 同注释）。
		"addr":    processServerAddress(net.JoinHostPort(strings.Trim(stripListenAddrPort(nodeListenAddrForProtocol(node, protocol)), "[]"), strconv.Itoa(chainNode.Port))),
		"handler": handlerCfg,
		// FIX-KCPMEM（P1-04）：监听面按本节点（node.ID）内存档位。
		// R18-F1-01（D-3）migration gate, per listener: this
		// listener renders verified TLS only when the segment
		// protocol is TLS-family AND this node is TLS-ready AND
		// every node that dials this listener is TLS-ready. The
		// last clause is load-bearing: a verified listener
		// requires client certificates, so a single legacy dialer
		// would be rejected and its chain leg would break. The
		// caller passes the dialer set (entry nodes for the first
		// hop, previous-hop nodes otherwise); an unknown (empty)
		// dialer set never flips the listener. chainNode.NodeID
		// is the listener identity (the node the dialers target);
		// node is its record.
		"listener": buildTunnelListenerConfig(protocol, kcpKey, kcpTierOrDefault(h.kcpTiersForNodes(node.ID), node.ID), kcpFecOff(h.kcpFecMode()), tunnelTLSListenerConfigFor(tlsReady, chainNode.NodeID, dialerNodeIDs, protocol)),
	}
	if chainNode.ChainType == 2 {
		service["handler"].(map[string]interface{})["chain"] = fmt.Sprintf("chains_%d", tunnelID)
	}
	if node.IdleTimeoutSeconds > 0 {
		// 节点级无进展拆除阈值（秒）随服务 metadata 下发，agent
		// 加载配置时收敛为全节点窗口（默认关，见 doc/guide/
		// forward.md「会话无进展拆除」）。
		ensureServiceMetadata(service)["idleTimeout"] = node.IdleTimeoutSeconds
	}
	// 根治两档窗口（秒）与兜底滴流上限（字节/秒）随同一通道下
	// 发，agent 加载时收敛为全节点值（默认关）；窗口键全节点统
	// 一发布、由 handler 侧 reapRole 决定哪台机器上哪一档生效。
	if node.EdgeIdleTimeoutSeconds > 0 {
		ensureServiceMetadata(service)["edgeIdleTimeout"] = node.EdgeIdleTimeoutSeconds
	}
	if node.BackstopIdleTimeoutSeconds > 0 {
		ensureServiceMetadata(service)["backstopIdleTimeout"] = node.BackstopIdleTimeoutSeconds
	}
	if node.BackstopTrickleBps > 0 {
		ensureServiceMetadata(service)["backstopTrickleBps"] = node.BackstopTrickleBps
	}
	if chainNode.ChainType == 3 && strings.TrimSpace(node.InterfaceName) != "" {
		ensureServiceMetadata(service)["interface"] = node.InterfaceName
	}
	return []map[string]interface{}{service}
}

// selectTunnelDialHost returns the bare host a tunnel hop dials to reach
// toNode. R35-FIX-F02：返回值须为单个裸 host——单次剥离对双端口值
// 是 no-op，残值原值穿透后下游再拼端口即成 "[IP:port]:port" 畸形
// 地址；此处统一校验，畸形值直接报错（裸 IPv6 主机原值放行，
// 主机名/单端口值不受影响；空值沿旧口径由调用方处置）。
func selectTunnelDialHost(fromNode, toNode *nodeRecord, ipPreference string, connectIp string) (string, error) {
	host, err := selectTunnelDialHostRaw(fromNode, toNode, ipPreference, connectIp)
	if err != nil || host == "" {
		return host, err
	}
	if !isBareDialHost(host) {
		return "", fmt.Errorf("节点「%s」的地址不正确", nodeDisplayName(toNode))
	}
	return host, nil
}

func selectTunnelDialHostRaw(fromNode, toNode *nodeRecord, ipPreference string, connectIp string) (string, error) {
	if fromNode == nil || toNode == nil {
		return "", errors.New("节点不存在")
	}
	if strings.TrimSpace(connectIp) != "" {
		// R30-FIX-F02（sweep）：connectIp 与 forward inIp 同源（下拉
		// 取节点原始字段），可含 :port；须剥离后作拨号 host，否则
		// 下游再拼 ":port" 即产出 "[IP:port]:port" 畸形地址（链配
		// 置、联邦 RuntimeTarget、延迟/诊断探针同受）。存储
		// chain_tunnel.connect_ip 保持原值，收敛在消费点。
		return stripShareHostPort(connectIp), nil
	}
	fromV4 := nodeSupportsV4(fromNode)
	fromV6 := nodeSupportsV6(fromNode)
	toV4 := nodeSupportsV4(toNode)
	toV6 := nodeSupportsV6(toNode)

	switch strings.TrimSpace(ipPreference) {
	case "v6":
		if fromV6 && toV6 {
			if host := pickNodeAddressV6(toNode); host != "" {
				return host, nil
			}
		}
		if fromV4 && toV4 {
			if host := pickNodeAddressV4(toNode); host != "" {
				return host, nil
			}
		}
	case "v4":
		if fromV4 && toV4 {
			if host := pickNodeAddressV4(toNode); host != "" {
				return host, nil
			}
		}
		if fromV6 && toV6 {
			if host := pickNodeAddressV6(toNode); host != "" {
				return host, nil
			}
		}
	default:
		// 同版本优先
		if fromV4 && toV4 {
			if host := pickNodeAddressV4(toNode); host != "" {
				return host, nil
			}
		}
		if fromV6 && toV6 {
			if host := pickNodeAddressV6(toNode); host != "" {
				return host, nil
			}
		}
		// 跨版本支持：v6入v4出 / v4入v6出
		if fromV6 && toV4 {
			if host := pickNodeAddressV4(toNode); host != "" {
				return host, nil
			}
		}
		if fromV4 && toV6 {
			if host := pickNodeAddressV6(toNode); host != "" {
				return host, nil
			}
		}
	}
	return "", fmt.Errorf("节点链路不兼容：%s(v4=%t,v6=%t) -> %s(v4=%t,v6=%t)", nodeDisplayName(fromNode), fromV4, fromV6, nodeDisplayName(toNode), toV4, toV6)
}

func nodeDisplayName(node *nodeRecord) string {
	if node == nil {
		return "node"
	}
	if strings.TrimSpace(node.Name) != "" {
		return strings.TrimSpace(node.Name)
	}
	return fmt.Sprintf("node_%d", node.ID)
}

func isTCPTunnelProtocol(protocol string) bool {
	p := strings.ToLower(strings.TrimSpace(defaultString(protocol, "tls")))
	return p == "tls" || p == "mtls" || p == "mtcp"
}

func isKCPTunnelProtocol(protocol string) bool {
	return strings.EqualFold(strings.TrimSpace(protocol), "kcp")
}

func isTLSTunnelProtocol(protocol string) bool {
	return strings.EqualFold(strings.TrimSpace(defaultString(protocol, "tls")), "tls")
}

// isVerifiedTLSTunnelProtocol reports whether a tunnel segment
// protocol carries its traffic over TLS and therefore takes part in
// the R18-F1-01 verified-TLS scheme: tls/mtls (raw TLS) and wss/mwss
// (TLS-wrapped WebSocket). tcp/udp/kcp/ws/mws/mtcp carry no TLS and
// never get a TLS block, even on TLS-ready nodes. Note the existing
// isTLSTunnelProtocol is narrower (tls only); do not reuse it here.
func isVerifiedTLSTunnelProtocol(protocol string) bool {
	switch strings.ToLower(strings.TrimSpace(protocol)) {
	case "tls", "mtls", "wss", "mwss":
		return true
	default:
		return false
	}
}

// tunnelTLSDialerConfig returns the verified-TLS block for a dialer
// that dials targetNodeID: verify the peer against the panel CA,
// present this node's own certificate (verified listeners require a
// client certificate — gost LoadServerConfig sets
// RequireAndVerifyClientCert whenever a CA is configured), and pin
// the peer identity to the target node's stable server name
// (node-<id>.ovo.internal) instead of its possibly-changing IP.
func tunnelTLSDialerConfig(targetNodeID int64) map[string]interface{} {
	ca, cert, key := tunnelTLSAgentPaths()
	return map[string]interface{}{
		"secure":     true,
		"caFile":     ca,
		"certFile":   cert,
		"keyFile":    key,
		"serverName": config.TunnelTLSNodeServerName(targetNodeID),
	}
}

// tunnelTLSListenerConfig returns the verified-TLS block for a
// listener: serve this node's certificate and require + verify a
// client certificate against the panel CA. With this block the
// listener no longer falls back to BuildDefaultTLSConfig's random
// self-signed certificate.
func tunnelTLSListenerConfig() map[string]interface{} {
	ca, cert, key := tunnelTLSAgentPaths()
	return map[string]interface{}{
		"certFile": cert,
		"keyFile":  key,
		"caFile":   ca,
	}
}

// tunnelTLSListenerConfigFor applies the listener migration gate
// and returns the verified-TLS block, or nil for the legacy form.
// Verified rendering requires: a TLS-family segment protocol, the
// listener node TLS-ready, and every dialer of this listener
// TLS-ready. An empty dialer set means "unknown dialers" and never
// flips the listener (fail-closed toward legacy).
func tunnelTLSListenerConfigFor(tlsReady map[int64]bool, listenerNodeID int64, dialerNodeIDs []int64, protocol string) map[string]interface{} {
	if !isVerifiedTLSTunnelProtocol(protocol) {
		return nil
	}
	if listenerNodeID <= 0 || !tlsReady[listenerNodeID] {
		return nil
	}
	if len(dialerNodeIDs) == 0 || !allTunnelTLSReady(tlsReady, dialerNodeIDs) {
		return nil
	}
	return tunnelTLSListenerConfig()
}

// allTunnelTLSReady reports whether every node in ids is TLS-ready
// (nil/empty ready map reads as not ready; a zero node id is never
// ready — it has no certificate identity).
func allTunnelTLSReady(ready map[int64]bool, ids []int64) bool {
	for _, id := range ids {
		if id <= 0 || !ready[id] {
			return false
		}
	}
	return true
}

// kcpCryptAlgorithm 是 KCP 段下发的加密算法（K1-01 修复）：
// kcp-go 的 BlockCrypt 支持集里 aes-256 是最稳妥的强档——其
// pbkdf2(key, salt) 派生恰好输出 32 字节，aes/aes-128/aes-192
// 会把派生结果截断到 16/24 字节，aes-256 全量使用。
const kcpCryptAlgorithm = "aes-256"

// KCPKeyFor 按作用域派生 KCP 段的加密密钥（K1-01 修复）：与
// SSUserPSK 同构的免存储确定性派生——HMAC-SHA256(面板 jwtSecret,
// 域分隔串 + scopeID)，本地链的拨号/监听两侧用同一
// (secret, scopeID) 必然算出同一把钥匙，无需任何新增存储。
// scopeID 为隧道 ID。密钥对同一作用域恒定：隧道重下发不换钥；
// jwtSecret 轮换（或面板数据整体迁移）才会换钥，那时全网 KCP
// 腿须同批重下发。空 secret 或非法 scopeID 返回 ""，调用方必须
// 拒绝生成 KCP 配置——绝不回落到 kcp-go 的公开默认密钥（回落
// 即漏洞保留）。
func KCPKeyFor(secret string, scopeID int64) string {
	if strings.TrimSpace(secret) == "" || scopeID <= 0 {
		return ""
	}
	mac := hmac.New(sha256.New, []byte(secret))
	fmt.Fprintf(mac, "flmx-kcp-key|%d", scopeID)
	return base64.StdEncoding.EncodeToString(mac.Sum(nil))
}

// tunnelKCPMetadata 是 KCP 段 metadata 的单一真源（K1-02 收敛）：
// 此前 dialer/listener 两份逐字重复的字面量合并于此，两面共用同
// 一构造，改参只改一处。参数口径（FIX-KCPMEM，P1-04/P1-05）：
// 窗口/缓冲五值取本端节点的内存档位帽（tier，档位表与核算见
// kcp_tuning.go——large 档与本修复前逐字相同，未知内存回 small
// 保守缺省档）；FEC 两键按 fecOff 分档：default 下发 10/3（存量
// 行为不变），off 不下发两键、改下发布尔标记 kcp.fec_off=true
// 由 agent 在 metadata 解析末尾显式归零（x 的缺省 clone 带
// 10/3、不下发≠关闭，必须有标记）。两端异档/异 FEC 档均可互
// 通：窗口是逐端通告值、缓冲纯本地、FEC 编码器参数由发送方携
// 带于分片头、接收方自适应。
// kcpKey 为空时不写 kcp.key/kcp.crypt 两键（非 KCP 作用域的防御
// 分支）；KCP 作用域的调用方须先经 KCPKeyFor 校验非空再传入。
func tunnelKCPMetadata(kcpKey string, tier kcpMemTier, fecOff bool) map[string]interface{} {
	metadata := map[string]interface{}{
		"kcp.keepalive": 10,
		"kcp.tcp":       false,
		"kcp.mode":      "fast3",
		"kcp.sndwnd":    tier.sndWnd,
		"kcp.rcvwnd":    tier.rcvWnd,
		"kcp.mtu":       1350,
		"kcp.sockbuf":   tier.sockBuf,
		"kcp.smuxbuf":   tier.smuxBuf,
		"kcp.streambuf": tier.streamBuf,
		"kcp.nocomp":    true,
		"kcp.nc":        1,
	}
	if fecOff {
		metadata["kcp.fec_off"] = true
	} else {
		metadata["kcp.datashard"] = 10
		metadata["kcp.parityshard"] = 3
	}
	if strings.TrimSpace(kcpKey) != "" {
		metadata["kcp.key"] = kcpKey
		metadata["kcp.crypt"] = kcpCryptAlgorithm
	}
	return metadata
}

// buildTunnelDialerConfig renders one tunnel dialer. tlsCfg is the
// verified-TLS block (tunnelTLSDialerConfig) when this segment is
// gated to verified TLS, nil for the legacy form (no "tls" key — the
// agent then loads the dialer unverified, exactly as before this
// change). The gate lives in buildTunnelChainConfig; this builder
// only attaches what it is given.
func buildTunnelDialerConfig(protocol, kcpKey string, tier kcpMemTier, fecOff bool, tlsCfg map[string]interface{}) map[string]interface{} {
	dialer := map[string]interface{}{
		"type": protocol,
	}
	if len(tlsCfg) > 0 {
		dialer["tls"] = tlsCfg
	}
	if isKCPTunnelProtocol(protocol) {
		dialer["metadata"] = tunnelKCPMetadata(kcpKey, tier, fecOff)
	}
	return dialer
}

// buildTunnelListenerConfig renders one tunnel listener. tlsCfg is
// the verified-TLS block (tunnelTLSListenerConfig) when this listener
// is gated to verified TLS, nil for the legacy form (no "tls" key —
// the agent then falls back to its random self-signed default
// certificate, exactly as before this change). The gate lives in
// buildTunnelChainServiceConfig; this builder only attaches what it
// is given.
func buildTunnelListenerConfig(protocol, kcpKey string, tier kcpMemTier, fecOff bool, tlsCfg map[string]interface{}) map[string]interface{} {
	listener := map[string]interface{}{
		"type": protocol,
	}
	if len(tlsCfg) > 0 {
		listener["tls"] = tlsCfg
	}
	if strings.EqualFold(strings.TrimSpace(protocol), "udp") {
		// F-UDP-1: relay 是会话型协议，落在 UDP listener 上必须显式
		// keepAlive——缺省 false 时 x/listener/udp 的会话 conn 首写后
		// 自毁，后续帧被监听侧新建会话当 Request 头解析、报 bad
		// version（专项定案，自引入即不合）。与
		// buildForwardServiceConfigs 的 _udp 口径逐字一致
		// （keepAlive:true + ttl 300s）。本地链中段/出口与联邦
		// middle/exit 共用本 builder，一处收口覆盖全部会话型形态。
		listener["metadata"] = map[string]interface{}{
			"keepAlive": true,
			"ttl":       "300s",
		}
	}
	if isKCPTunnelProtocol(protocol) {
		listener["metadata"] = tunnelKCPMetadata(kcpKey, tier, fecOff)
	}
	return listener
}

func nodeSupportsV4(node *nodeRecord) bool {
	if node == nil {
		return false
	}
	if strings.TrimSpace(node.ServerIPv4) != "" {
		return true
	}
	if strings.TrimSpace(node.ServerIPv6) != "" {
		return false
	}
	// R28-FIX-F01（sweep E-04 同根）：legacy ServerIP 可含 :port；
	// 须先剥离再 ParseIP，否则 "IP:port" 解析失败、双栈误判全真，
	// "[v6]:port" 去括号后仍带 ":port" 同样误判。
	legacy := stripShareHostPort(node.ServerIP)
	if legacy == "" {
		return false
	}
	if ip := net.ParseIP(legacy); ip != nil {
		return ip.To4() != nil
	}
	return true
}

func nodeSupportsV6(node *nodeRecord) bool {
	if node == nil {
		return false
	}
	if strings.TrimSpace(node.ServerIPv6) != "" {
		return true
	}
	if strings.TrimSpace(node.ServerIPv4) != "" {
		return false
	}
	legacy := stripShareHostPort(node.ServerIP)
	if legacy == "" {
		return false
	}
	if ip := net.ParseIP(legacy); ip != nil {
		return ip.To4() == nil
	}
	return true
}

func pickNodeAddressV4(node *nodeRecord) string {
	if node == nil {
		return ""
	}
	// R28-FIX-F01（sweep E-04）：ServerIP 回退分支可含 :port；调用
	// 方再拼 "host:port" 作拨号地址，原值进即双端口。显式 v4 值
	// 同口径剥离（裸 IP 时为 no-op）。
	if v := strings.TrimSpace(node.ServerIPv4); v != "" {
		return stripShareHostPort(v)
	}
	return stripShareHostPort(node.ServerIP)
}

func pickNodeAddressV6(node *nodeRecord) string {
	if node == nil {
		return ""
	}
	if v := strings.TrimSpace(node.ServerIPv6); v != "" {
		return stripShareHostPort(v)
	}
	return stripShareHostPort(node.ServerIP)
}

func (h *Handler) replaceTunnelChainsTx(tx *gorm.DB, tunnelID int64, req map[string]interface{}) error {
	allocated := map[int64]int{}
	inNodes := asMapSlice(req["inNodeId"])
	for i, n := range inNodes {
		nodeID := asInt64(n["nodeId"], 0)
		if nodeID <= 0 {
			continue
		}
		// R1-03-M1：落库前同判兜底——prepare 已对 state 定型值
		// 过门，本函数对 req 原文（游离段行不经 state）再过一遍
		// 链路策略合法集，集外值不得原文落库。
		strategy, err := normalizeChainStrategy(1, asString(n["strategy"]))
		if err != nil {
			return err
		}
		if err := h.repo.CreateChainTunnelTx(
			tx,
			tunnelID,
			"1",
			nodeID,
			sql.NullInt64{},
			strategy,
			i+1,
			defaultString(asString(n["protocol"]), "tls"),
			"",
		); err != nil {
			// R2-F4-01：仓储直通，标记后由调用方守卫泛化。
			return markRepoError(err)
		}
	}
	for i, n := range asMapSlice(req["outNodeId"]) {
		nodeID := asInt64(n["nodeId"], 0)
		if nodeID <= 0 {
			continue
		}
		port := asInt(n["port"], 0)
		portVal := sql.NullInt64{Int64: int64(port), Valid: true}
		if port <= 0 {
			var pickErr error
			port, pickErr = h.repo.PickRandomNodePortTx(tx, nodeID, allocated, 0)
			if pickErr != nil {
				// R2-F4-01：仓储直通，标记后由调用方守卫泛化。
				return markRepoError(pickErr)
			}
			portVal = sql.NullInt64{Int64: int64(port), Valid: true}
		}
		connectIp := asString(n["connectIp"])
		strategy, serr := normalizeChainStrategy(3, asString(n["strategy"]))
		if serr != nil {
			return serr
		}
		if err := h.repo.CreateChainTunnelTx(
			tx,
			tunnelID,
			"3",
			nodeID,
			portVal,
			strategy,
			i+1,
			defaultString(asString(n["protocol"]), "tls"),
			connectIp,
		); err != nil {
			// R2-F4-01：仓储直通，标记后由调用方守卫泛化。
			return markRepoError(err)
		}
	}
	chainNodes := asAnySlice(req["chainNodes"])
	for i, grp := range chainNodes {
		for _, n := range asMapSlice(grp) {
			nodeID := asInt64(n["nodeId"], 0)
			if nodeID <= 0 {
				continue
			}
			port := asInt(n["port"], 0)
			portVal := sql.NullInt64{Int64: int64(port), Valid: true}
			if port <= 0 {
				var pickErr error
				port, pickErr = h.repo.PickRandomNodePortTx(tx, nodeID, allocated, 0)
				if pickErr != nil {
					// R2-F4-01：仓储直通，标记后由调用方守卫泛化。
					return markRepoError(pickErr)
				}
				portVal = sql.NullInt64{Int64: int64(port), Valid: true}
			}
			connectIp := asString(n["connectIp"])
			strategy, serr := normalizeChainStrategy(2, asString(n["strategy"]))
			if serr != nil {
				return serr
			}
			if err := h.repo.CreateChainTunnelTx(
				tx,
				tunnelID,
				"2",
				nodeID,
				portVal,
				strategy,
				i+1,
				defaultString(asString(n["protocol"]), "tls"),
				connectIp,
			); err != nil {
				// R2-F4-01：仓储直通，标记后由调用方守卫泛化。
				return markRepoError(err)
			}
		}
	}
	return nil
}

// deleteNodeByID removes a node. B4/F-056: 此前只有 DB 级联，注释声称
// 的「调用方 pending 流程」全仓不存在——节点上驻留的转发服务、nft 规则
// 与内核在 DB 删除后成为无人收敛的孤儿。现在删库前做数据面清理尝试：
//   - 在该节点上有入口的转发：逐条删除该节点上的服务
//     （deleteForwardServicesOnNodeBatch，覆盖隧道入口在其他节点时
//     本节点上的跨节点残留）；
//   - nftables 节点：尝试 clearNftablesNode（清节点 nft 表 + 绑定）。
//
// 与删隧道/删用户不同，这里失败只记录不中止：删除「已经死掉的节点」
// 本身就是删节点的主要场景，不能因节点不可达而永远删不掉；节点自身
// 的数据面随节点下线消亡，未清成功的残留以日志形式留痕（节点 ID +
// 转发 ID），不静默丢失。
// deleteNodeByID 的返回值是 R2X-045 的跨节点引用清单：删除前按该节点
// 全部入站汇 chainReferrers、排除同节点引用方，随删除结果回传给调用
// 方（单删/批删/创建补偿三入口共用此 funnel）。删除语义不变。
// R3X-014：清单元素为 (引用方入站 ID, 显示串) 结构，供批量入口按 ID
// 合并；单删入口在响应层投影回 []string，响应契约不变。
// L4-03：第二返回值是「唯一入口/出口」点名清单——本节点是某隧道
// 唯一入口或唯一出口时，级联删其全部链路段行会让该隧道结构残缺，
// 此前无任何回执点名（brokenReferrers 只覆盖跨节点入站引用），现
// 在删除前查明、随回执显式披露（删除语义不变，仍尽力而为）。
// 漏斗分三段：守卫校验（checkNodeDeleteGuards，fail-closed）→
// 调用方的连带动作（如连带卸载，见 nodeDelete/nodeBatchDelete）→
// 级联段（deleteNodeByIDAfterGuards）。本函数是无连带动作时的组合
// 入口（创建补偿删除用），语义与分段前一致。
func (h *Handler) deleteNodeByID(id int64) ([]nodeCrossReferrer, []string, error) {
	guard, err := h.checkNodeDeleteGuards(id)
	if err != nil {
		return nil, nil, err
	}
	defer guard.releaseUpgradeOp(h, id)
	return h.deleteNodeByIDAfterGuards(id, guard)
}

// nodeDeleteGuard 是删节点漏斗第一段（守卫校验）的产物：跨节点
// 引用清单、唯一角色点名、级联删后要刷新的受影响入站集合。
// holdsUpgradeOp 标记守卫段已在 L2-10 在途登记里以「删除」占用本
// 节点（R9-06），由级联段 deleteNodeByIDAfterGuards 收尾释放。
type nodeDeleteGuard struct {
	brokenReferrers    []nodeCrossReferrer
	soleRoleWarnings   []string
	affectedInboundIDs []int64
	holdsUpgradeOp     bool
}

// releaseUpgradeOp 释放守卫段占用的在途登记（R4-F2-02）。释放权
// 归一：级联段入口即以 defer 调用本方法收尾，三个漏斗入口在守卫
// 成功后亦各自 defer 本方法兜底——此前释放只在级联段内 defer，
// 守卫与级联段之间的连带卸载步（prepareNodeAgentUninstall）若
// panic，HTTP recover 只救请求、级联段的 defer 从未注册，登记无
// TTL 永不释放，该节点升级/回退/再删恒被误拒至面板重启。
// 本方法以 holdsUpgradeOp 为唯一所有权标记：先到者释放并清标，
// 后到者 no-op——故入口的兜底 defer 不会误放级联段释放之后由
// 其他操作新占用的同节点登记（releaseNodeUpgradeOp 本身按节点
// 无条件删除、没有身份校验，所有权必须在本层收口）。
func (g *nodeDeleteGuard) releaseUpgradeOp(h *Handler, id int64) {
	if g == nil || !g.holdsUpgradeOp {
		return
	}
	g.holdsUpgradeOp = false
	h.releaseNodeUpgradeOp(id)
}

// checkNodeDeleteGuards 是漏斗的守卫校验段：任一守卫查询失败即
// fail-closed 返回错误、整次删除中止。单删/批删入口必须先取守卫、
// 全过之后才许执行连带卸载等不可逆的附带动作（在线 agent 自卸载
// 下发、待卸载登记），最后才进 deleteNodeByIDAfterGuards 的级联
// 段——顺序颠倒时守卫中止会留下「节点记录还在、agent 已不可逆
// 自卸载」的撕裂状态。
// R3X-017（E3-03）：删节点此前从不刷新白名单——级联删前在此收集
// 受影响的他入站（经 ChainTunnel 引用本节点 + 以本节点入站为链式
// 出站目标，见 inboundIDsAffectedByNodeDelete），级联删后由
// AfterGuards 统一刷新；单删与 nodeBatchDelete 共用本漏斗同步受益。
// nodeOpInFlightError 是节点在途操作占用的定型失败：文案由在途
// 操作名（升级／回退／删除）唯一确定，不含仓储原文。调用方以
// errors.As 分流后原样回执（msg 字段访问），其余守卫失败（仓储
// 读错）仍走通用文案。R2-A01：TestR9NodeDeleteBlockedByInFlightUpgradeOp
// 的定型恢复。
type nodeOpInFlightError struct {
	msg string
}

func (e *nodeOpInFlightError) Error() string { return e.msg }

// respondNodeOpInFlightError 是在途占用守卫的调用点分流：定型
// 占用文案原样回执、其余守卫失败走通用文案。门禁口径：msg 字段
// 访问天然沉默，与 kernelVersionGateError 的 errors.As 分流同形。
func respondNodeOpInFlightError(w http.ResponseWriter, op string, err error) {
	var nie *nodeOpInFlightError
	if errors.As(err, &nie) {
		response.WriteJSON(w, response.ErrDefault(nie.msg))
		return
	}
	respondInternalError(w, op, err)
}

func (h *Handler) checkNodeDeleteGuards(id int64) (*nodeDeleteGuard, error) {
	guard, err := h.collectNodeDeleteGuard(id)
	if err != nil {
		return nil, err
	}
	// R9-06（I-F2-01）：守卫全过后、任何不可逆附带动作（连带卸载
	// 下发/待卸载登记）之前，删除漏斗接入 L2-10 同节点在途登记：
	// 升级/回退在途时删除在此被拒并点名在途操作（与升级/回滚三
	// 入口同文案），不再放行连带卸载与 agent 侧在途变更并发；同
	// 时以「删除」占用登记至级联段结束，删除进行期间升级类入口
	// 同理由登记被拒并得知在途的是删除。占用由 deleteNodeByID-
	// AfterGuards 收尾释放（三入口都必经级联段）。
	if existing, ok := h.tryAcquireNodeUpgradeOp(id, "删除"); !ok {
		return nil, &nodeOpInFlightError{msg: fmt.Sprintf("该节点已有%s操作正在进行，请等待其完成后再试", existing)}
	}
	guard.holdsUpgradeOp = true
	return guard, nil
}

// collectNodeDeleteGuard 是守卫段的纯收集部分（引用清单/受影响集
// 合/唯一角色点名）：不碰在途登记，供守卫段与级联段落库前复检
// （R9-08）共用。
func (h *Handler) collectNodeDeleteGuard(id int64) (*nodeDeleteGuard, error) {
	guard := &nodeDeleteGuard{}
	if h != nil && h.repo != nil {
		// R3X-015：跨节点引用守卫查询失败 fail-closed——清单不可信
		// 时中止删除并上抛（单删/批删/创建补偿三入口同受此约束），
		// 不得记录日志后照删。
		// X04-001：整轮守卫共用一份全表快照——旧实现跨节点守卫按
		// 目标逐个重载全表、受影响收集再按全表逐行经 chainDialer-
		// NodeIDs 重载，删一个节点即 O(目标数+全表行数) 次全表扫描。
		// R3-P2-5：守卫只消费目标行的 ID（跨节点引用清单）与名称，
		// 不读 5 个解密密钥字段，走原始行——一行坏（密钥丢失）不
		// 得堵死整节点删除，坏行随节点级联清掉。
		targets, targetErr := h.repo.ListNodeInboundsByNodeRaw(id)
		if targetErr != nil {
			// F2-X-NEW-01：ListNodeInboundsByNodeRaw 返回未标记的 gorm
			// 原错，在此源头标记——批删 :3376 守卫段只套 batchFailureErr
			// 泛化已标记错，不在汇处标记（在途业务错须透传）。
			return nil, markRepoError(fmt.Errorf("查询节点 %d 的入站失败: %w", id, targetErr))
		}
		ix, ixErr := h.loadChainRefIndex()
		if ixErr != nil {
			if len(targets) > 0 {
				// 与逐目标 chainReferrers 首败的失败形态一致。
				return nil, fmt.Errorf("查询入站 %d 的链式引用方失败: %w", targets[0].ID, ixErr)
			}
			return nil, ixErr
		}
		guard.brokenReferrers = h.nodeCrossReferrersIx(targets, id, ix)
		// 同 R3X-015 口径：受影响入站收集失败同样中止删除。
		affected, collectErr := h.inboundIDsAffectedByNodeDeleteIx(id, ix)
		if collectErr != nil {
			return nil, collectErr
		}
		guard.affectedInboundIDs = affected
		// L4-03：唯一入口/出口点名收集，同守卫口径 fail-closed。
		soleRoles, soleErr := h.repo.ListSoleSegmentTunnelsForNode(id)
		if soleErr != nil {
			// F2-X-NEW-01：同上，源头标记（ListSoleSegmentTunnelsForNode
			// 返回未标记的 gorm 原错）。
			return nil, markRepoError(soleErr)
		}
		if len(soleRoles) > 0 {
			nodeName := fmt.Sprintf("节点 %d", id)
			if n, nErr := h.repo.GetNodeRecord(id); nErr == nil && n != nil && strings.TrimSpace(n.Name) != "" {
				nodeName = "节点 " + n.Name
			}
			for _, sr := range soleRoles {
				role := "入口"
				if sr.ChainType == 3 {
					role = "出口"
				}
				tunnelName := strings.TrimSpace(sr.TunnelName)
				if tunnelName == "" {
					tunnelName = fmt.Sprintf("隧道 %d", sr.TunnelID)
				}
				guard.soleRoleWarnings = append(guard.soleRoleWarnings,
					fmt.Sprintf("隧道 %s 将失去唯一%s（%s 被删除后该隧道无%s节点）", tunnelName, role, nodeName, role))
			}
		}
	}
	return guard, nil
}

// nodeDeleteOutcome 是删节点漏斗的结果增量（FIX-CASCADE）：
// 级联内因失去最后一个入口端口而整行删除的 Forward id 集，供
// 单删/批删回执点名（E1-11）。
type nodeDeleteOutcome struct {
	deletedForwardIDs []int64
	// 删节点连带删除的隧道（用户 2026-11-30 决定：本节点参与的
	// 全部隧道），id + 名称，供单删/批删回执点名。
	deletedTunnels []repo.DeletedTunnel
	// T-001：级联删后白名单刷新失败的入站 ID。删除路径已改异步（NDEL-01），该字段不再填充（恒为空）；失败由后台重试并记汇总日志，回执以 refreshPending 为准。
	refreshFailed []int64
	// F2-APPLY-01 同族：级联删后白名单刷新确认待定的入站 ID
	//（空＝无待定）。待定不是失败，下次 poll 收敛。
	refreshPending []int64
}

// deleteNodeByIDAfterGuards 是漏斗后段：数据面尽力清理 + DB 级联
// + 收尾（端口锁表、WS 会话、白名单刷新——刷新异步，NDEL-01）。
// guard 须来自
// checkNodeDeleteGuards 且校验已全过；传 nil 时按空守卫处理（仅
// 内部兜底，正常入口不走）。
func (h *Handler) deleteNodeByIDAfterGuards(id int64, guard *nodeDeleteGuard) ([]nodeCrossReferrer, []string, error) {
	refs, warnings, outcome, err := h.deleteNodeByIDAfterGuardsOutcome(id, guard)
	// T-001：级联删后白名单刷新失败时警告随 warnings 上行。
	if err == nil && outcome != nil && (len(outcome.refreshFailed) > 0 || len(outcome.refreshPending) > 0) {
		warnings = append(warnings, whitelistRefreshNotes(outcome.refreshFailed, outcome.refreshPending)...)
	}
	return refs, warnings, err
}

// nodeOnlineForDelete 报告删节点时该节点是否有存活 agent 会话
// （NDEL-02）。wsServer 为 nil 时状态未知——按在线处理，仍尝试
// 数据面清理（旧行为），只在确认无会话时才跳过。
func (h *Handler) nodeOnlineForDelete(id int64) bool {
	if h == nil || h.wsServer == nil {
		return true
	}
	return h.wsServer.IsNodeOnline(id)
}

// nodeDeleteCleanupBudget 是删节点漏斗数据面清理段（内核移除＋
// 转发服务删除＋nft 清表）的总预算（F-03）：清理尽力而为、
// 逐项有各自的短超时，但串行累加仍可达分钟级（10 转发约
// 170~230s）。预算耗尽即记日志跳过剩余清理、继续级联删记录
// （secret 随行删除、会话踢掉是收敛面）；测试可调小。
var nodeDeleteCleanupBudget = 60 * time.Second

// cleanupNodeDataPlaneWithBudget 是删节点漏斗的数据面清理段
// （F-03）：内核移除、转发服务删除、nft 清表三组并行（各组内
// 转发/内核再限流并行），全段受 nodeDeleteCleanupBudget 约束。
// 预算耗尽即记日志跳过剩余清理、继续级联删记录——清理本就是尽
// 力而为（死节点必须能删），超时未确认的残留以日志点名；记录
// 删除后 secret 随行删除、会话被踢，是该形态的收敛面。预算外
// 仍在飞的命令各有自己的短超时（5s/6s），不会无限拖住后台。
func (h *Handler) cleanupNodeDataPlaneWithBudget(nodeID int64) {
	done := make(chan struct{})
	go func() {
		defer close(done)
		var wg sync.WaitGroup
		wg.Add(3)
		go func() {
			defer wg.Done()
			h.removeNodeKernelsFromAgent(nodeID)
		}()
		go func() {
			defer wg.Done()
			h.cleanupNodeForwardServices(nodeID)
		}()
		go func() {
			defer wg.Done()
			if usesNft, err := h.nodeUsesNftables(nodeID); err == nil && usesNft {
				if clearErr := h.clearNftablesNode(nodeID); clearErr != nil {
					log.Printf("node delete: nftables clear failed node_id=%d err=%v (continuing; node may be offline)", nodeID, clearErr)
				}
			}
		}()
		wg.Wait()
	}()
	budget := nodeDeleteCleanupBudget
	if budget <= 0 {
		budget = 60 * time.Second
	}
	select {
	case <-done:
	case <-time.After(budget):
		log.Printf("node delete: phase cleanup budget exceeded node_id=%d budget=%s (continuing with cascade; remaining data-plane cleanup skipped)", nodeID, budget)
	}
}

// cleanupNodeForwardServices 并行删除本节点全部转发的 agent 侧
// 服务（含 conn limiter 与流量 limiter，见
// deleteForwardServicesOnNodeBatchWithTimeout）：旧实现逐转发串
// 行，每转发（5+6+6×n）s，10 转发即 170~230s。上限 4 路。
func (h *Handler) cleanupNodeForwardServices(nodeID int64) {
	forwardIDs, err := h.repo.ListForwardIDsByNode(nodeID)
	if err != nil {
		log.Printf("node delete: list forwards failed node_id=%d err=%v (continuing)", nodeID, err)
		return
	}
	runParallelNodeTasks(forwardIDs, 4, func(forwardID int64) {
		fwd, err := h.repo.GetForwardRecord(forwardID)
		if err != nil || fwd == nil {
			return
		}
		if delErr := h.deleteForwardServicesOnNodeBatchWithTimeout(fwd, nodeID, nodeDeleteCommandTimeout); delErr != nil {
			log.Printf("node delete: forward service cleanup failed node_id=%d forward_id=%d err=%v (continuing; node may be offline)", nodeID, forwardID, delErr)
		}
	})
}

func (h *Handler) deleteNodeByIDAfterGuardsOutcome(id int64, guard *nodeDeleteGuard) ([]nodeCrossReferrer, []string, *nodeDeleteOutcome, error) {
	if guard == nil {
		guard = &nodeDeleteGuard{}
	}
	// R9-06：守卫段以「删除」占用的在途登记在本段收尾释放——单删/
	// 批删/创建补偿三入口都必经本段，无一遗漏。经 guard 的所有权
	// 标记释放（R4-F2-02）：本 defer 先行释放并清标，入口处兜底
	// defer 随后 no-op；仅当本段根本没被进入（连带步 panic）时才
	// 由入口兜底释放。
	defer guard.releaseUpgradeOp(h, id)
	if h != nil && h.repo != nil {
		// NDEL-03：分段计时——2.1.20 线上 2m18s 删节点卡死时无
		// 法定位时间花在清理/级联/刷新哪一段；三段各记一行。
		cleanupStart := time.Now()
		online := h.nodeOnlineForDelete(id)
		// FIX-CASCADE（E1-09 子形态 a）：级联前尽力下发本节点全部
		// 内核的移除——此前删在线节点（不带 uninstall）从不下发内
		// 核移除，agent 侧内核/监听无人收敛（secret 随行删除、连重
		// 连对账机会都没有）。与本漏斗其余数据面清理同语义：逐个
		// 尽力、失败只记日志不中止（死节点必须能删）；下发未确认
		// 的残留以日志点名（节点记录已删、无后续收敛面，这就是
		// 该形态的终局披露）。
		// NDEL-02：节点无会话即跳过全部数据面清理（内核移除/
		// 转发服务/nft 清表），只删记录——2.1.20 线上删离线节点
		// 仍逐条下发，陈旧会话上每条等满超时；在线节点用删节点
		// 短超时下发（见 nodeDeleteCommandTimeout）。
		if !online {
			log.Printf("node delete: skipping data-plane cleanup node_id=%d (node offline; deleting data only)", id)
		} else {
			h.cleanupNodeDataPlaneWithBudget(id)
		}
		log.Printf("node delete: phase cleanup node_id=%d duration=%s online=%v", id, time.Since(cleanupStart), online)
	}
	// R9-08（I-F2-03）：落库前按最终引用集复检——守卫收集与级联删
	// 除之间隔着调用方的连带卸载步（在线回执等待最长 15s），期间
	// 新保存的跨节点引用不在守卫清单内，照旧删除会静默打断它且
	// 回执不点名，与 nodes.md 承诺不符。删除语义不变（尽力而为）：
	// 新引用并入回执清单、其入站并入下方白名单刷新集、唯一角色
	// 点名同理并入。复检查询失败不中止：不可逆的连带卸载可能已
	// 执行，此刻中止只会留下「agent 已卸载、记录还在」的撕裂态，
	// 按守卫时清单继续并记日志（守卫段本身仍 fail-closed）。
	if h != nil && h.repo != nil {
		if fresh, ferr := h.collectNodeDeleteGuard(id); ferr == nil {
			mergeNodeDeleteGuard(guard, fresh)
		} else {
			log.Printf("node delete: referrer recheck failed node_id=%d err=%v (continuing with guard-time snapshot)", id, ferr)
		}
	}
	pendingUninstall, pendingReadErr := h.repo.GetNodePendingUninstall(id)
	if pendingReadErr != nil {
		logNodeUninstallRegistryReadFailure(id, "explicit-delete-audit", pendingReadErr)
	}
	// 删节点连带删隧道的数据面（新规则下整条隧道删掉，其在其他参
	// 与节点上的腿与转发服务不能残留）：先以预览口径（纯读）收集
	// 本节点参与的隧道，再按正常删隧道路径逐条尽力清理——转发数据
	// 面（cleanupTunnelForwardsDataPlane：各节点 gost DeleteService /
	// nft 待删台账，离线容忍）与隧道运行时（cleanupTunnelRuntime：
	// Type 2 的 chains_<id> 与 tunnel_<id> 等服务；Type 1 无隧道级
	// 服务，只有转发服务）。被删节点自身的服务已由上方
	// cleanupNodeDataPlaneWithBudget 覆盖，此处覆盖其他参与节点。
	// 清理失败只记日志、不中止删除（死节点必须能删；离线节点残留
	// 监听由重连对账收敛，与正常删隧道离线分支同口径）。
	// 同时物化删后收尾所需信息（realm 判定与入口节点集），级联删
	// 库后 chain 行已不在、无法再查。
	realmTunnelEntries := map[int64][]int64{}
	if h != nil && h.repo != nil {
		if tunnels, perr := h.repo.ListNodeParticipatingTunnels([]int64{id}); perr == nil {
			for _, t := range tunnels {
				if rec, rerr := h.getTunnelRecord(t.ID); rerr == nil && tunnelIsRealm(rec) {
					if entryIDs, eerr := h.tunnelEntryNodeIDs(t.ID); eerr == nil {
						realmTunnelEntries[t.ID] = entryIDs
					}
				}
			}
			tunnelCleanupStart := time.Now()
			for _, t := range tunnels {
				if _, cerr := h.cleanupTunnelForwardsDataPlane(t.ID); cerr != nil {
					log.Printf("node delete: tunnel forward data-plane cleanup failed (continuing) node_id=%d tunnel_id=%d err=%v", id, t.ID, cerr)
				}
				if cerr := h.cleanupTunnelRuntime(t.ID); cerr != nil {
					log.Printf("node delete: tunnel runtime cleanup failed (continuing) node_id=%d tunnel_id=%d err=%v", id, t.ID, cerr)
				}
			}
			log.Printf("node delete: phase tunnel-cleanup node_id=%d tunnels=%d duration=%s", id, len(tunnels), time.Since(tunnelCleanupStart))
		} else {
			log.Printf("node delete: list participating tunnels failed node_id=%d err=%v (continuing; tunnel rows will still be cascade-deleted by repo)", id, perr)
		}
	}
	cascadeStart := time.Now()
	cascadeOutcome, err := h.repo.DeleteNodeCascadeWithOutcome(id)
	log.Printf("node delete: phase cascade node_id=%d duration=%s success=%v", id, time.Since(cascadeStart), err == nil)
	if err != nil {
		return nil, nil, nil, err
	}
	// R-140：级联删行成功即取消该节点待发离线定时器与告警态
	// （forgetNode）。否则定时器到点时按 id 查库——id 被复用建新
	// 节点后存在性检查通过，会对从未离线的新节点误发幽灵“节点掉
	// 线”告警。本段是全部删节点入口的汇聚漏斗（单删/批删/创建补
	// 偿/卸载完成），在此清一次即全集覆盖，与下方 metrics.ForgetNode
	// 同口径。删除失败不走到这里：节点仍在，待发定时器必须保留。
	h.forgetNode(id)
	// C4-G2：记录删除即待卸载登记的生命周期终点（管理员不带卸
	// 载的强制删除、清扫的 succeeded 收尾都经此漏斗），同点清
	// 登记，不留孤儿行。强制删（failed/unconfirmed 登记被管理员
	// 删记录动作丢弃）须留痕：succeeded 收尾已有完成日志，此处
	// 只记 failed/unconfirmed 的丢弃，避免重复记账。
	if rec := pendingUninstall; rec != nil && (rec.State == nodeUninstallFailed || rec.State == nodeUninstallUnconfirmed) {
		log.Printf("node delete: discarding pending uninstall registry node_id=%d state=%s reason=%s (admin deleted node record without uninstall)", id, rec.State, rec.Reason)
	}
	outcome := &nodeDeleteOutcome{}
	if cascadeOutcome != nil {
		outcome.deletedForwardIDs = cascadeOutcome.DeletedForwardIDs
		outcome.deletedTunnels = cascadeOutcome.DeletedTunnels
	}
	// 连带删隧道的删后收尾（与 deleteTunnelByIDWithOutcome 同口径）：
	// 清联邦孤儿标记、忘掉 best-exit 缓存、realm 隧道让入口节点收敛
	// 到无端点。只对本次级联实际删掉的隧道做。
	for _, t := range outcome.deletedTunnels {
		h.clearOrphanTunnelFlag(t.ID)
		if h.bestExit != nil {
			h.bestExit.forgetTunnel(t.ID)
		}
		if entryIDs, ok := realmTunnelEntries[t.ID]; ok {
			// EF-R9-NEW-01：离线跳过时 syncRealmNodes 返回 nil error，
			// 此处原先 _, _, _ 全丢弃，跳过全程静默——记日志点名
			// （隧道 + 跳过的入口节点 + 重连后收敛）；残留端点随
			// 节点重连重渲染收敛。确认待定不是跳过，不进本日志。
			// EF-R10-NEW-01：entryIDs 在级联删库前物化，含被删节点
			// 自身；此时其记录已被 DeleteNodeCascadeWithOutcome 删
			// 掉，syncRealmNodes 按序遍历到它即在 getNodeRecord 报
			// “节点不存在”而中断，排在其后的存活入口节点收敛不到，
			// 且中断静默（上行 _, _, _ 丢弃）。被删节点不是收敛
			// 对象（其 agent 侧服务已由上方
			// cleanupNodeDataPlaneWithBudget 覆盖），此处先滤掉
			// 自身 id 再同步；单入口隧道滤后为空集，syncRealmNodes
			// 直接 no-op。只改本调用点，不动共享函数 syncRealmNodes
			// ——其余调用点不存在“调用时节点已被本函数删掉”的情
			// 形，“节点不存在”在那些路径上仍是硬失败。
			survivingEntryIDs := make([]int64, 0, len(entryIDs))
			for _, entryID := range entryIDs {
				if entryID != id {
					survivingEntryIDs = append(survivingEntryIDs, entryID)
				}
			}
			_, skipped, _ := h.syncRealmNodes(survivingEntryIDs, nil)
			if len(skipped) > 0 {
				log.Printf("node delete: realm tunnel convergence skipped offline node_id=%d tunnel_id=%d skipped_nodes=%v 隧道已删库，入口节点离线跳过重渲染，残留端点待节点重连后收敛", id, t.ID, skipped)
			}
		}
	}
	// port_alloc_lock 设计要求节点删除时清理锁表条目，此前无调用方。
	repo.CleanupPortAllocLock(id)
	// L3-05：删节点同时逐出 IngestionService 四张内存表
	// （lastBytes/lastBoot/lastSeen/traffic）里的残留键。本段是
	// 全部删节点入口的汇聚漏斗（单删/批删/创建补偿/卸载完成），
	// 在此清一次即全集覆盖；nil-guard 供未走 New 构造的 Handler。
	if h.metrics != nil {
		h.metrics.ForgetNode(id)
	}
	// D2-05：删节点同时踢掉其 agent 的 WS 存量会话，否则幽灵会话
	// 会无限存活、继续上报并被广播（secret 已随行删除也拦不住）。
	if h.wsServer != nil {
		h.wsServer.DisconnectNode(id)
	}
	// R3X-017：级联删后统一刷新（漏斗收尾，见守卫段收集）。
	// NDEL-01：刷新改异步——同步等他节点逐个重下内核是 2.1.20
	// 线上删节点 2m18s 卡死的直接原因；删除立即返回，受影响入
	// 站以 pending 进 outcome（各调用方按 T-001 点名回执或记
	// 日志），失败在后台重试一次并记日志（见
	// dispatchAsyncWhitelistRefresh），绝不静默丢弃。
	refreshStart := time.Now()
	outcome.refreshPending = h.dispatchAsyncWhitelistRefresh(id, guard.affectedInboundIDs)
	log.Printf("node delete: phase refresh dispatched node_id=%d duration=%s inbounds=%d", id, time.Since(refreshStart), len(outcome.refreshPending))
	return guard.brokenReferrers, guard.soleRoleWarnings, outcome, nil
}

// mergeNodeDeleteGuard 把落库前复检（R9-08）的新鲜守卫并入守卫时
// 守卫：跨节点引用按引用方入站 ID 去重并入、受影响入站并入、唯
// 一角色点名按文案去重并入。holdsUpgradeOp 不并（登记占用只属
// 守卫段那一份）。
func mergeNodeDeleteGuard(dst, fresh *nodeDeleteGuard) {
	if dst == nil || fresh == nil {
		return
	}
	seenRef := make(map[int64]struct{}, len(dst.brokenReferrers))
	for _, ref := range dst.brokenReferrers {
		seenRef[ref.ID] = struct{}{}
	}
	for _, ref := range fresh.brokenReferrers {
		if _, dup := seenRef[ref.ID]; dup {
			continue
		}
		seenRef[ref.ID] = struct{}{}
		dst.brokenReferrers = append(dst.brokenReferrers, ref)
	}
	seenInbound := make(map[int64]struct{}, len(dst.affectedInboundIDs))
	for _, inboundID := range dst.affectedInboundIDs {
		seenInbound[inboundID] = struct{}{}
	}
	for _, inboundID := range fresh.affectedInboundIDs {
		if _, dup := seenInbound[inboundID]; dup {
			continue
		}
		seenInbound[inboundID] = struct{}{}
		dst.affectedInboundIDs = append(dst.affectedInboundIDs, inboundID)
	}
	seenSole := make(map[string]struct{}, len(dst.soleRoleWarnings))
	for _, warning := range dst.soleRoleWarnings {
		seenSole[warning] = struct{}{}
	}
	for _, warning := range fresh.soleRoleWarnings {
		if _, dup := seenSole[warning]; dup {
			continue
		}
		seenSole[warning] = struct{}{}
		dst.soleRoleWarnings = append(dst.soleRoleWarnings, warning)
	}
}

func (h *Handler) deleteTunnelByID(id int64) error {
	_, err := h.deleteTunnelByIDWithOutcome(id)
	return err
}

// deleteTunnelByIDWithOutcome 是 deleteTunnelByID 的结果变体：把
// 级联的墓碑终局/保留分流带回供删隧道回执点名（FIX-CASCADE /
// E1-01）。删除成功后的收尾两件与旧实现同位：best-exit 决策条目
// 清除（E1-02，此前删除路径无任何清除调用、条目驻留至进程重
// 启）与 realm 入口收敛。
func (h *Handler) deleteTunnelByIDWithOutcome(id int64) (*repo.TunnelCascadeOutcome, error) {
	if h == nil || h.repo == nil {
		return nil, errors.New("repository not initialized")
	}

	tunnel, _ := h.repo.GetTunnelRecord(id)
	entryNodeIDs, _ := h.tunnelEntryNodeIDs(id)
	outcome, err := h.repo.DeleteTunnelCascadeWithOutcome(id)
	if err != nil {
		return nil, err
	}
	// R18-B7-01：隧道已删，其联邦移除待办标记随之清除。
	h.clearOrphanTunnelFlag(id)
	if h.bestExit != nil {
		h.bestExit.forgetTunnel(id)
	}
	if tunnelIsRealm(tunnel) {
		// 级联删除后 realm 渲染源已无此隧道：让入口节点收敛到无端点。
		// EF-R9-NEW-01：离线跳过时 syncRealmNodes 返回 nil error，
		// 此处原先 _, _, _ 全丢弃，跳过全程静默——跳过集进既有
		// outcome.RuntimeWarnings（删隧道回执通道，见
		// applyPendingOutcome / tunnelDelete / tunnelBatchDelete），
		// 并记日志点名；确认待定不是跳过，不进警告。
		_, skipped, _ := h.syncRealmNodes(entryNodeIDs, nil)
		if len(skipped) > 0 {
			log.Printf("tunnel delete: realm entry convergence skipped offline tunnel_id=%d skipped_nodes=%v 隧道已删库，入口节点离线跳过重渲染，残留端点待节点重连后收敛", id, skipped)
			if outcome != nil {
				labels := make([]string, 0, len(skipped))
				for _, nodeID := range skipped {
					labels = append(labels, h.nodeLabel(nodeID))
				}
				outcome.RuntimeWarnings = append(outcome.RuntimeWarnings, fmt.Sprintf("隧道已删除，但入口节点 %s 不在线，残留端点待节点重连后收敛", strings.Join(labels, "、")))
			}
		}
	}
	return outcome, nil
}

func (h *Handler) deleteForwardByID(id int64) error {
	return markRepoError(h.repo.DeleteForwardCascade(id))
}

func (h *Handler) batchForwardDelete(ids []int64) (int, int) {
	s := 0
	f := 0
	for _, id := range ids {
		if err := h.deleteForwardByID(id); err != nil {
			f++
		} else {
			s++
		}
	}
	return s, f
}

func (h *Handler) tunnelEntryNodeIDs(tunnelID int64) ([]int64, error) {
	// R2-F4-01：纯仓储直通，标记后由调用方守卫泛化。
	ids, err := h.repo.TunnelEntryNodeIDs(tunnelID)
	if err != nil {
		return nil, markRepoError(err)
	}
	return ids, nil
}

// pickTunnelPort 在隧道的全部入口节点上挑一个公共可用端口。
// F-074: 此前无公共可用端口（及无入口节点/查询失败）时静默回退虚构的
// 10000，下游再逐节点报"超出范围/已被占用"，掩盖真实原因、误导排障，
// 甚至在 10000 恰好可用时歪打正着。现在区分失败原因并显式返回错误，
// 由各调用方按自身上下文报错，绝不编造端口。
func (h *Handler) pickTunnelPort(tunnelID int64) (int, error) {
	return h.pickTunnelPortExcluding(tunnelID, nil)
}

// pickTunnelPortExcluding 与 pickTunnelPort 同口径，但把 exclude 里的
// 已试端口从公共可用集里剔掉——换口重试时不得把刚撞过的口再挑回来
// （PortAlloc Fix C：小规格下随机重挑会反复撞同一口）。
func (h *Handler) pickTunnelPortExcluding(tunnelID int64, exclude map[int]bool) (int, error) {
	entryNodes, err := h.tunnelEntryNodeIDs(tunnelID)
	if err != nil {
		// C1-01：本函数的其余失败均为自著业务文案或记日志跳过，唯
		// 此处是仓储直通，标记后由各调用面按内部错误收口。
		return 0, markRepoError(err)
	}
	if len(entryNodes) == 0 {
		return 0, errors.New("隧道没有入口节点")
	}

	var commonAvailable []int
	firstNode := true
	evaluated := 0

	for _, nodeID := range entryNodes {
		portRange, err := h.repo.GetNodePortRange(nodeID)
		if err != nil {
			log.Printf("pickTunnelPort: skipped entry node node_id=%d stage=port_range err=%v", nodeID, err)
			continue
		}
		if portRange == "" {
			portRange = "1000-65535"
		}

		nodePorts, err := parsePorts(portRange)
		if err != nil {
			log.Printf("pickTunnelPort: skipped entry node node_id=%d stage=parse_ports err=%v", nodeID, err)
			continue
		}

		used, err := h.getUsedPorts(nodeID)
		if err != nil {
			log.Printf("pickTunnelPort: skipped entry node node_id=%d stage=used_ports err=%v", nodeID, err)
			continue
		}
		evaluated++

		var available []int
		for _, p := range nodePorts {
			if !used[p] {
				available = append(available, p)
			}
		}

		if firstNode {
			commonAvailable = available
			firstNode = false
		} else {
			set := make(map[int]bool)
			for _, p := range available {
				set[p] = true
			}
			var newCommon []int
			for _, p := range commonAvailable {
				if set[p] {
					newCommon = append(newCommon, p)
				}
			}
			commonAvailable = newCommon
		}

		if len(commonAvailable) == 0 {
			break
		}
	}

	if evaluated == 0 {
		return 0, errors.New("无法获取入口节点的端口范围或占用情况")
	}
	// 剔掉已试端口：DB 已用集在 pick 时已扣过，exclude 只含本轮
	// 已撞过的口；剔完为空即无公共可用端口（与原口径同文案）。
	if len(exclude) > 0 {
		kept := commonAvailable[:0]
		for _, p := range commonAvailable {
			if !exclude[p] {
				kept = append(kept, p)
			}
		}
		commonAvailable = kept
	}
	if len(commonAvailable) == 0 {
		return 0, errors.New("入口节点间无公共可用端口（端口范围无交集，或交集端口已被占用）")
	}
	idx, _ := rand.Int(rand.Reader, big.NewInt(int64(len(commonAvailable))))
	return commonAvailable[idx.Int64()], nil
}

func (h *Handler) getUsedPorts(nodeID int64) (map[int]bool, error) {
	return h.repo.GetUsedPortsOnNodeAsMap(nodeID)
}

func parsePorts(portRange string) ([]int, error) {
	var ports []int
	parts := strings.Split(portRange, ",")
	for _, part := range parts {
		part = strings.TrimSpace(part)
		if part == "" {
			continue
		}
		if strings.Contains(part, "-") {
			rangeParts := strings.Split(part, "-")
			if len(rangeParts) != 2 {
				return nil, errors.New("invalid port range format")
			}
			start, err1 := strconv.Atoi(strings.TrimSpace(rangeParts[0]))
			end, err2 := strconv.Atoi(strings.TrimSpace(rangeParts[1]))
			if err1 != nil || err2 != nil || start > end {
				return nil, errors.New("invalid port range values")
			}
			// E-01（F-PORT-01 未守住）：与 parsePortRangeSpec 同口径，
			// 区间钳到 1–65535——此前 "1-99999" 会把 >65535 的端口发
			// 给 pickTunnelPort/pickRandomPortForNode，随机挑中后由
			// 调用方以“端口必须在 1-65535 范围内”挡回（窄范围 100%
			// 失败）；全段越界的段直接丢弃（不报错，调用方按空集处理）。
			if start > 65535 || end < 1 {
				continue
			}
			if start < 1 {
				start = 1
			}
			if end > 65535 {
				end = 65535
			}
			for i := start; i <= end; i++ {
				ports = append(ports, i)
			}
		} else {
			p, err := strconv.Atoi(part)
			if err != nil {
				return nil, errors.New("invalid port value")
			}
			// E-01：单值越界同样丢弃（与 parsePortRangeSpec 同口径）。
			if p < 1 || p > 65535 {
				continue
			}
			ports = append(ports, p)
		}
	}
	return ports, nil
}

type forwardPortReplaceEntry = struct {
	NodeID int64
	Port   int
	InIP   string
}

// forwardPortByNode 索引转发当前 forward_port 行的 node→port，与
// syncTunnelForwardsEntryPorts 的 oldPortByNode 同口径（同节点多行
// 时后行覆盖；行序为 ListForwardPorts 的 id ASC）。
func forwardPortByNode(oldPorts []forwardPortRecord) map[int64]int {
	byNode := make(map[int64]int, len(oldPorts))
	for _, fp := range oldPorts {
		if fp.NodeID > 0 && fp.Port > 0 {
			byNode[fp.NodeID] = fp.Port
		}
	}
	return byNode
}

// forwardEntryPort 是 C-F3-01 的逐节点定口：已有行的入口节点沿用
// 该节点现口（2026-10-30 定案「入口端口创建后永不换口」），无行的
// 新节点才用规范口 fallback（MIN 口／迁移目标口）。异口行（同
// forward 不同入口节点不同口）的产生面是隧道新增入口节点时规范
// 口超新节点规格随机落口与备份导入逐行保真——任何以规范口单值
// 重建全行集的更新路径都会把非 min 行静默改口，故全部重建面必须
// 经此函数逐节点定口。
func forwardEntryPort(portByNode map[int64]int, nodeID int64, fallbackPort int) int {
	if port, ok := portByNode[nodeID]; ok {
		return port
	}
	return fallbackPort
}

func buildForwardPortEntriesWithPreservedInIP(entryNodeIDs []int64, oldPorts []forwardPortRecord, port int) []forwardPortReplaceEntry {
	preservedByNode := make(map[int64]string)
	for _, fp := range oldPorts {
		current, exists := preservedByNode[fp.NodeID]
		if !exists {
			preservedByNode[fp.NodeID] = fp.InIP
			continue
		}
		if strings.TrimSpace(current) == "" && strings.TrimSpace(fp.InIP) != "" {
			preservedByNode[fp.NodeID] = fp.InIP
		}
	}

	portByNode := forwardPortByNode(oldPorts)
	entries := make([]forwardPortReplaceEntry, 0, len(entryNodeIDs))
	for _, nid := range entryNodeIDs {
		entries = append(entries, forwardPortReplaceEntry{
			NodeID: nid,
			Port:   forwardEntryPort(portByNode, nid, port),
			InIP:   preservedByNode[nid],
		})
	}

	return entries
}

func (h *Handler) replaceForwardPorts(forwardID, tunnelID int64, port int, inIp string, oldPorts []forwardPortRecord) error {
	entryNodes, err := h.tunnelEntryNodeIDs(tunnelID)
	if err != nil {
		return err
	}
	portByNode := forwardPortByNode(oldPorts)
	entries := make([]forwardPortReplaceEntry, len(entryNodes))
	for i, nid := range entryNodes {
		entries[i] = forwardPortReplaceEntry{NodeID: nid, Port: forwardEntryPort(portByNode, nid, port), InIP: inIp}
	}
	return h.repo.ReplaceForwardPorts(forwardID, entries)
}

func (h *Handler) replaceForwardPortsPreservingInIP(forwardID, tunnelID int64, port int, oldPorts []forwardPortRecord) error {
	entryNodes, err := h.tunnelEntryNodeIDs(tunnelID)
	if err != nil {
		return err
	}
	entries := buildForwardPortEntriesWithPreservedInIP(entryNodes, oldPorts, port)
	return h.repo.ReplaceForwardPorts(forwardID, entries)
}

func (h *Handler) replaceForwardPortsWithRecords(forwardID int64, ports []forwardPortRecord) error {
	entries := make([]forwardPortReplaceEntry, len(ports))
	for i, fp := range ports {
		entries[i] = forwardPortReplaceEntry{NodeID: fp.NodeID, Port: fp.Port, InIP: fp.InIP}
	}
	return h.repo.ReplaceForwardPorts(forwardID, entries)
}

// rollbackForwardMutation restores a forward's DB fields + ports and
// re-pushes the old config to its nodes. It returns the offline-skip set
// of the re-push alongside any hard error (X-R4-NEW-01, EF-NEW-05 同形):
// a skip means the DB is reverted but the node still runs the new config
// until the queued retry lands — callers must render the skip as pending
// (and schedule the retry), never as "补偿已确认".
func (h *Handler) rollbackForwardMutation(oldForward *forwardRecord, oldPorts []forwardPortRecord) ([]int64, error) {
	if h == nil || oldForward == nil || h.repo == nil {
		return nil, nil
	}

	if err := h.repo.RollbackForwardFields(
		oldForward.ID, oldForward.UserID, oldForward.UserName, oldForward.Name,
		oldForward.TunnelID, oldForward.RemoteAddr, oldForward.Strategy, oldForward.Status,
		oldForward.SpeedID, oldForward.MaxConn, oldForward.IPMaxConn, oldForward.IPSpeedID, oldForward.ProxyProtocol, oldForward.ProxyProtocolReceive, oldForward.ProxyProtocolSend,
		time.Now().UnixMilli(), oldForward.TargetPolicy,
	); err != nil {
		log.Printf("rollback forward fields failed forward_id=%d: %v", oldForward.ID, err)
		return nil, errors.New("恢复转发数据失败，请检查面板日志")
	}

	if err := h.replaceForwardPortsWithRecords(oldForward.ID, oldPorts); err != nil {
		log.Printf("rollback forward ports failed forward_id=%d: %v", oldForward.ID, err)
		return nil, errors.New("恢复转发端口失败，请检查面板日志")
	}

	_, skipped, err := h.syncForwardServicesWithWarnings(oldForward, "UpdateService", true)
	if err != nil {
		log.Printf("rollback forward service sync failed forward_id=%d: %v", oldForward.ID, err)
		return skipped, batchFailureErr(err)
	}
	return skipped, nil
}

// rollbackForwardMutationPendingNote runs rollbackForwardMutation and
// renders any offline-skip set of its re-push as one pending line
// (scheduling the 30s retry). Callers fold the note into their error
// text when the rollback itself produced no hard error to carry it —
// the DB is reverted but the node still runs the new config, so the
// receipt must never read as "补偿已确认".
func (h *Handler) rollbackForwardMutationPendingNote(oldForward *forwardRecord, oldPorts []forwardPortRecord) (string, error) {
	skipped, err := h.rollbackForwardMutation(oldForward, oldPorts)
	if len(skipped) == 0 {
		return "", err
	}
	return h.skippedNodesPendingReason(skipped, h.scheduleSkippedNodeRetries(skipped)), err
}

// userTunnelUpsertOutcome describes the DB-side effect of one
// upsertUserTunnelDB call so callers can run the data-plane sync (and its
// compensation) outside any transaction.
type userTunnelUpsertOutcome struct {
	userID   int64
	tunnelID int64
	inserted bool
	// Previous field values (update path only), for sync-failure rollback.
	existingID    int64
	prevSpeedID   sql.NullInt64
	prevFlow      int64
	prevFlowMiB   int64
	prevNum       int64
	prevExpTime   int64
	prevFlowReset int64
	prevStatus    int
}

// rollbackUserTunnelUpsert undoes the DB change of one upsert outcome
// (inserted rows are deleted, updated rows restored to their previous
// values) — the compensation applied when the data-plane sync fails.
func (h *Handler) rollbackUserTunnelUpsert(outcome *userTunnelUpsertOutcome) error {
	if outcome.inserted {
		insertedID, _, _, _, _, _, _, lookupErr := h.repo.GetExistingUserTunnel(outcome.userID, outcome.tunnelID)
		if lookupErr != nil {
			return fmt.Errorf("回滚查询错误: %w", lookupErr)
		}
		if err := h.repo.DeleteUserTunnel(insertedID); err != nil {
			return fmt.Errorf("回滚删除错误: %w", err)
		}
		return nil
	}
	if err := h.repo.UpdateUserTunnelFields(
		outcome.existingID,
		outcome.prevSpeedID,
		outcome.prevFlow,
		int(outcome.prevNum),
		outcome.prevExpTime,
		outcome.prevFlowReset,
		outcome.prevStatus,
		outcome.prevFlowMiB,
	); err != nil {
		return fmt.Errorf("回滚错误: %w", err)
	}
	return nil
}

func (h *Handler) upsertUserTunnel(req map[string]interface{}) ([]int64, error) {
	outcome, err := h.upsertUserTunnelDB(nil, req)
	if err != nil {
		return nil, err
	}
	// X-R4-NEW-01：跳过集随 error 一并回传调用方（EF-NEW-05 同形）——
	// 调度与回执由 userTunnelAssign 收口（本函数不排期，避免双重排期）。
	skipped, syncErr := h.syncUserTunnelForwards(outcome.userID, outcome.tunnelID)
	if syncErr != nil {
		if rollbackErr := h.rollbackUserTunnelUpsert(outcome); rollbackErr != nil {
			// R2-F4-01：回滚错误是仓储原文，标记进 %w 链、由调
			// 用方泛化；同步错误本身可能含仓储直通（已在
			// syncUserTunnelForwards 标记），同链可判。
			return skipped, fmt.Errorf("下发失败且回滚失败: %v; %w", syncErr, markRepoError(rollbackErr))
		}
		// R4X-011（verdicts §3）：逐条下发是首错返回——失败点之前
		// 的转发已按新 UT 口径下发成功，DB 回滚后必须按回滚后 DB
		// 对本条 UT 的转发集尽力重下发（与批量路径整批重跑正本
		// 逐字同形），否则这批转发在 agent 侧保持新口径、与回滚后
		// DB 分叉。重下发失败不覆写原错误回执（同批量 `_ =` 口径）。
		repushSkipped, _ := h.syncUserTunnelForwards(outcome.userID, outcome.tunnelID)
		skipped = uniqueInt64s(append(skipped, repushSkipped...))
		return skipped, fmt.Errorf("下发失败，已回滚: %w", syncErr)
	}
	// LB-01：UT 限速改绑/清零成功后，清节点上失势的旧回退规则条目
	// （helper 内按引用集正本守卫，失败只记日志不挡回执）。
	h.deleteStaleUserTunnelLimiter(outcome.userID, outcome.tunnelID, outcome.prevSpeedID, skipped...)
	return skipped, nil
}

// upsertUserTunnelDB performs only the DB portion of a user-tunnel
// assignment. With tx == nil it writes directly (single assignment); with a
// tx it participates in the caller's transaction (X-P3-22 batch assignment).
// Data-plane sync is deliberately left to the caller so it never runs
// inside a transaction.
// markUserTunnelIDsError 区分 ValidateIDsExist 的两类失败：幻影
// ID 是定型业务文案（repo.PhantomIDError，Msg 为「用户不存在:
// [id]」／「隧道不存在: [id]」，原样可回）；DB 故障是仓储原文，
// 须标记后由调用方泛化。标签口径见 repo validateKindTarget
// （repository_mutations.go）；R2-F4-01 只泛化仓储失败支、保留
// 幻影 ID 的定型文案。R2-A01：改类型判别（旧字符串前缀判别见
// 本函数历史）后门禁可静态区分，调用方以 errors.As 分流。
func markUserTunnelIDsError(err error) error {
	if err == nil {
		return nil
	}
	var pe *repo.PhantomIDError
	if errors.As(err, &pe) {
		return err
	}
	return markRepoError(err)
}

// respondPhantomIDError 是 ValidateIDsExist 幻影 ID 的调用点分流：
// 幻影（定型文案）原样回执、仓储故障走通用文案。门禁口径：Msg
// 字段访问天然沉默，与 kernelVersionGateError 的 errors.As 分流
// 同形。回执码口径：幻影支恒 -2（W3 契约，TestR2W3ValidateIDsExist
// MixedError 钉死；集成时 ErrDefault 曾把它规范为 -1、与该契约相
// 撞，BOXFIX 恢复 -2——门禁只管文案污染、不管码值）。
func respondPhantomIDError(w http.ResponseWriter, op string, err error) {
	var pe *repo.PhantomIDError
	if errors.As(err, &pe) {
		response.WriteJSON(w, response.Err(-2, pe.Msg))
		return
	}
	respondInternalError(w, op, err)
}

func (h *Handler) upsertUserTunnelDB(tx *gorm.DB, req map[string]interface{}) (*userTunnelUpsertOutcome, error) {
	userID := asInt64(req["userId"], 0)
	tunnelID := asInt64(req["tunnelId"], 0)
	if userID <= 0 || tunnelID <= 0 {
		return nil, fmt.Errorf("userId or tunnelId missing")
	}

	// R2X-012: user and tunnel must both exist — a phantom user_tunnel row
	// silently becomes a live grant the moment the referenced ID is later
	// created (sequential IDs make that a near-future event, not theory).
	if tx != nil {
		if err := h.repo.ValidateIDsExistTx(tx, "user", []int64{userID}); err != nil {
			return nil, markUserTunnelIDsError(err)
		}
		if err := h.repo.ValidateIDsExistTx(tx, "tunnel", []int64{tunnelID}); err != nil {
			return nil, markUserTunnelIDsError(err)
		}
	} else {
		if err := h.repo.ValidateIDsExist("user", []int64{userID}); err != nil {
			return nil, markUserTunnelIDsError(err)
		}
		if err := h.repo.ValidateIDsExist("tunnel", []int64{tunnelID}); err != nil {
			return nil, markUserTunnelIDsError(err)
		}
	}

	getExisting := func() (int64, int64, int64, int64, int64, sql.NullInt64, int, error) {
		if tx != nil {
			return h.repo.GetExistingUserTunnelTx(tx, userID, tunnelID)
		}
		return h.repo.GetExistingUserTunnel(userID, tunnelID)
	}
	existingID, currentFlow, currentNum, currentExpTime, currentFlowReset, currentSpeedID, currentStatus, lookupErr := getExisting()

	speedID := asAnyToInt64Ptr(req["speedId"])
	var err error
	if tx != nil {
		speedID, err = h.normalizeSpeedLimitReferenceTx(tx, speedID)
	} else {
		speedID, err = h.normalizeSpeedLimitReference(speedID)
	}
	if err != nil {
		return nil, err
	}

	// R2 B09-001：同 userTunnelUpdate——显式在场的 flow 不可解析时
	// 直拒，不得被 asInt64/parseTrafficLimit 吞成 0 绕过 -1 哨兵的
	// 用户默认回填（assign {flow:"abc", flowMiB:0} 曾静默落 0=不限额，
	// 而非用户默认上限）。
	if presentNumericFieldInvalid(req, "flow") {
		return nil, fmt.Errorf("flow 参数无效")
	}
	reqFlow := asInt64(req["flow"], -1)
	var reqFlowMiB int64
	if _, hasFlowMiB := req["flowMiB"]; hasFlowMiB {
		var flowErr error
		parsedFlow, parsedFlowMiB, flowErr := parseTrafficLimit(req, 0)
		if flowErr != nil {
			return nil, flowErr
		}
		// B1-1：只传 flowMiB=0（未传 flow）时视为「未提供限额」，
		// 保持 -1 哨兵——新建行走用户默认回填、已有行保持现值；
		// 直接采用解析值会把 0（=不限额）当作显式值落库。
		if _, hasFlow := req["flow"]; hasFlow || parsedFlowMiB != 0 {
			reqFlow, reqFlowMiB = parsedFlow, parsedFlowMiB
		}
	}
	reqNum := asInt(req["num"], -1)
	reqExpTime := asInt64(req["expTime"], -1)
	reqFlowReset := asInt64(req["flowResetTime"], -1)
	reqStatus := asInt(req["status"], -1)

	// R7-G-02：status / flowResetTime 合法集校验，与 user 面同口径
	// （O5-007/O5-008）。-1 为「未传」哨兵（走存量/用户默认回填，
	// 来源均已过门）；显式传入的越界值在此直拒，assign 与
	// batch-assign 共用本落点，一并覆盖。
	if reqStatus > 1 {
		return nil, fmt.Errorf("状态值无效，仅允许 0 或 1")
	}
	if reqFlowReset > 31 {
		return nil, fmt.Errorf("流量重置日无效，仅允许 0-31（0 表示不自动重置）")
	}

	if lookupErr == sql.ErrNoRows {
		if reqFlow < 0 || reqNum < 0 || reqExpTime < 0 || reqFlowReset < 0 {
			var uFlow, uExp, uReset int64
			var uNum int
			var uErr error
			if tx != nil {
				uFlow, uNum, uExp, uReset, uErr = h.repo.GetUserDefaultsForTunnelTx(tx, userID)
			} else {
				uFlow, uNum, uExp, uReset, uErr = h.repo.GetUserDefaultsForTunnel(userID)
			}
			// R2X-012: a defaults lookup failure is now an explicit
			// error — user existence was validated above, so a failure
			// here is a real read error, never a phantom user to paper
			// over with hard-coded defaults.
			if uErr != nil {
				return nil, markRepoError(uErr)
			}
			if reqFlow < 0 {
				reqFlow = uFlow
				var user *model.User
				var userErr error
				if tx != nil {
					user, userErr = h.repo.GetUserByIDTx(tx, userID)
				} else {
					user, userErr = h.repo.GetUserByID(userID)
				}
				if userErr == nil && user != nil {
					reqFlowMiB = user.FlowMiB
				}
			}
			if reqNum < 0 {
				reqNum = uNum
			}
			if reqExpTime < 0 {
				reqExpTime = uExp
			}
			if reqFlowReset < 0 {
				reqFlowReset = uReset
			}
		}
		if reqFlow < 0 {
			reqFlow = 0
		}
		if reqNum < 0 {
			reqNum = 0
		}
		if reqExpTime < 0 {
			reqExpTime = time.Now().Add(365 * 24 * time.Hour).UnixMilli()
		}
		if reqFlowReset < 0 {
			reqFlowReset = 1
		}
		if reqStatus < 0 {
			reqStatus = 1
		}

		if tx != nil {
			if err := h.repo.InsertUserTunnelTx(tx, userID, tunnelID, nullableInt(speedID), reqNum, reqFlow, reqFlowReset, reqExpTime, reqStatus, reqFlowMiB); err != nil {
				return nil, markRepoError(err)
			}
		} else if err := h.repo.InsertUserTunnel(userID, tunnelID, nullableInt(speedID), reqNum, reqFlow, reqFlowReset, reqExpTime, reqStatus, reqFlowMiB); err != nil {
			return nil, markRepoError(err)
		}

		return &userTunnelUpsertOutcome{userID: userID, tunnelID: tunnelID, inserted: true}, nil
	}
	if lookupErr != nil {
		return nil, markRepoError(lookupErr)
	}

	newFlow := currentFlow
	var oldTunnel *model.UserTunnel
	if tx != nil {
		oldTunnel, err = h.repo.GetUserTunnelByIDTx(tx, existingID)
	} else {
		oldTunnel, err = h.repo.GetUserTunnelByID(existingID)
	}
	if err != nil {
		return nil, markRepoError(err)
	}
	if oldTunnel == nil {
		return nil, fmt.Errorf("隧道权限不存在")
	}
	newFlowMiB := oldTunnel.FlowMiB
	if reqFlow >= 0 {
		newFlow = reqFlow
		newFlowMiB = reqFlowMiB
		if _, supplied := req["flowMiB"]; !supplied && reqFlow == currentFlow {
			newFlowMiB = oldTunnel.FlowMiB
		}
	}

	newNum := int(currentNum)
	if reqNum >= 0 {
		newNum = reqNum
	}

	newExpTime := currentExpTime
	if reqExpTime >= 0 {
		newExpTime = reqExpTime
	}

	newFlowReset := currentFlowReset
	if reqFlowReset >= 0 {
		newFlowReset = reqFlowReset
	}

	newStatus := currentStatus
	if reqStatus >= 0 {
		newStatus = reqStatus
	}

	newSpeedID := currentSpeedID
	if speedID != nil {
		newSpeedID = sql.NullInt64{Int64: *speedID, Valid: true}
	} else if _, ok := req["speedId"]; ok {
		newSpeedID = sql.NullInt64{Valid: false}
	}

	if tx != nil {
		if err := h.repo.UpdateUserTunnelFieldsTx(tx, existingID, newSpeedID, newFlow, newNum, newExpTime, newFlowReset, newStatus, newFlowMiB); err != nil {
			return nil, markRepoError(err)
		}
	} else if err := h.repo.UpdateUserTunnelFields(existingID, newSpeedID, newFlow, newNum, newExpTime, newFlowReset, newStatus, newFlowMiB); err != nil {
		return nil, markRepoError(err)
	}

	return &userTunnelUpsertOutcome{
		userID:        userID,
		tunnelID:      tunnelID,
		existingID:    existingID,
		prevSpeedID:   currentSpeedID,
		prevFlow:      currentFlow,
		prevFlowMiB:   oldTunnel.FlowMiB,
		prevNum:       currentNum,
		prevExpTime:   currentExpTime,
		prevFlowReset: currentFlowReset,
		prevStatus:    currentStatus,
	}, nil
}

func (h *Handler) syncUserTunnelForwards(userID, tunnelID int64) ([]int64, error) {
	forwards, err := h.listForwardsByTunnel(tunnelID)
	if err != nil {
		// R2-F4-01：枚举失败是仓储直通，标记后由调用方泛化；
		// 分发失败（syncForwardServices）是不带标记的分发错，
		// 调用方保留原下发原因文案。
		return nil, markRepoError(err)
	}
	// X-R4-NEW-01：跳过集随 error 一并回传调用方（EF-NEW-05 同形）——
	// 跳过即 nil 会让 userTunnelBatchAssign / userTunnelUpdate /
	// upsertUserTunnel 报成功且照跑 LB-01 失势 limiter 清理；调用方
	// 须把跳过节点排期 30 秒重试并把失势清理的跳过节点排除在外。
	var skippedAll []int64
	skippedSeen := make(map[int64]struct{})
	for i := range forwards {
		f := &forwards[i]
		if f.UserID == userID {
			_, skipped, err := h.syncForwardServicesWithWarnings(f, "UpdateService", true)
			for _, nodeID := range skipped {
				if _, ok := skippedSeen[nodeID]; ok {
					continue
				}
				skippedSeen[nodeID] = struct{}{}
				skippedAll = append(skippedAll, nodeID)
			}
			if err != nil {
				return skippedAll, err
			}
		}
	}

	return skippedAll, nil
}

// maxConnSyncError 是 syncUserMaxConnForwards 的定型回执失败
// （R3-GEN-02③）：msg 已含基线定型前缀「最大连接数下发失败: 」＋
// 同步失败原因，由 syncUserMaxConnForwards 在同步失败返回点拼
// 入；已标记仓储错不进本型。userUpdate 回执以 msg 字段原样回
// （管理员面 raw-error 门口径：可能携带仓储原文的值不经
// Sprintf/err.Error() 呈现）。
type maxConnSyncError struct{ msg string }

func (e *maxConnSyncError) Error() string { return e.msg }

func (h *Handler) syncUserMaxConnForwards(userID int64) ([]string, []int64, error) {
	// R3 B09-002（分诊 §5.2 方案 ①）：枚举该用户全部转发，不限
	// status=1。此前只重下发启用中的转发，暂停中的转发被跳过后，
	// 其节点上的 user_conn_limit 停留在旧值、恢复路径又不补下发，
	// 与 DB 永久分叉且无告警。syncForwardServicesWithWarnings 内部
	// 对 status!=1 的转发在推送后复位暂停（与限速规则/用户隧道两条
	// 重下发面同形），故全量枚举不改变暂停态语义。
	forwards, err := h.repo.ListForwardsByUser(userID)
	if err != nil {
		// R3-GEN-02③：仓储直通先标记——userUpdate 回执点恢复定型
		// 前缀后，靠守卫把仓储原文挡在回执外。
		return nil, nil, markRepoError(err)
	}
	warnings := make([]string, 0)
	// X-R4-NEW-01：跳过集随 warnings 一并回传 userUpdate——离线
	// 跳过须在回执标 pending + 排期 30 秒重试，不再随 warnings
	// 静默消失。
	var skippedAll []int64
	skippedSeen := make(map[int64]struct{})
	for i := range forwards {
		f := &forwards[i]
		if f.MaxConn > 0 {
			continue
		}
		syncWarnings, syncSkipped, syncErr := h.syncForwardServicesWithWarnings(f, "UpdateService", true)
		warnings = append(warnings, syncWarnings...)
		for _, nodeID := range syncSkipped {
			if _, ok := skippedSeen[nodeID]; ok {
				continue
			}
			skippedSeen[nodeID] = struct{}{}
			skippedAll = append(skippedAll, nodeID)
		}
		if syncErr != nil {
			// R3-GEN-02③：已标记仓储错原样上抛（回执守卫泛化）；
			// 其余同步失败（数据面/定型）在此拼入定型前缀定型。
			if isRepoError(syncErr) {
				return warnings, skippedAll, syncErr
			}
			return warnings, skippedAll, &maxConnSyncError{msg: fmt.Sprintf("最大连接数下发失败: %v", syncErr)}
		}
	}
	return warnings, skippedAll, nil
}

// cleanupForwardsForUserTunnel deletes all forwarding rules belonging to a
// specific user+tunnel pair. It notifies nodes to remove the runtime services
// first, then deletes the DB records. This is best-effort: individual failures
// do not abort the overall cleanup so that remaining forwards are still cleaned.
//
// R5-B3 D1-001 矩阵 #7 / 补充 C: pending-delete 行不硬删（已在 pending 批次中，
// 由后台 job 按节点聚合清理，不产生孤儿）；nft 模式的 active 行标记 pending 后
// 按节点聚合尝试一次清理，失败留给 job 退避重试。
// T-001：返回白名单刷新失败的入站 ID（空＝全部成功或无转发
// 可删）；运行时调用方保留授权供失败重试；已提交的备份导入以
// ImportWarnings 披露残留，测试/内部 wrapper 仍记录日志。
func (h *Handler) cleanupForwardsForUserTunnel(userID, tunnelID int64) (failed, pending []int64) {
	failed, pending, warnings, cleanupErr := h.cleanupForwardsForUserTunnelWithWarnings(userID, tunnelID)
	if cleanupErr != nil {
		log.Printf("user-tunnel forward cleanup failed user_id=%d tunnel_id=%d: %v", userID, tunnelID, cleanupErr)
	}
	for _, warning := range warnings {
		log.Printf("user-tunnel forward cleanup: %s", warning)
	}
	return failed, pending
}

// Storage failures retain the authorization and surviving forward rows for retry.
// Runtime failures may still complete with an explicit warning or durable nft
// pending-delete record; they must never turn an unknown DB state into success.
func (h *Handler) cleanupForwardsForUserTunnelWithWarnings(userID, tunnelID int64) (failed, pending []int64, warnings []string, cleanupErr error) {
	if userID <= 0 || tunnelID <= 0 {
		return nil, nil, nil, nil
	}
	forwards, err := h.repo.ListForwardsByUserAndTunnel(userID, tunnelID)
	if err != nil {
		return nil, nil, nil, markRepoError(err)
	}
	if len(forwards) == 0 {
		return nil, nil, nil, nil
	}
	var deletableIDs []int64
	for i := range forwards {
		if !isForwardPendingDelete(&forwards[i]) {
			deletableIDs = append(deletableIDs, forwards[i].ID)
		}
	}
	affectedInboundIDs := h.inboundIDsForForwards(deletableIDs)
	nftGroups := make(map[int64][]int64)
	nftCandidates := make(map[int64]bool)
	var cleanupErrors []error
	for i := range forwards {
		f := &forwards[i]
		if isForwardPendingDelete(f) {
			row, err := h.repo.GetNftPendingDelete(f.ID)
			if err != nil {
				cleanupErrors = append(cleanupErrors, markRepoError(err))
				continue
			}
			if row == nil {
				cleanupErrors = append(cleanupErrors, fmt.Errorf("转发 %d 缺少待删除登记，请检查面板日志", f.ID))
				continue
			}
			nftGroups[row.NodeID] = append(nftGroups[row.NodeID], f.ID)
			nftCandidates[f.ID] = true
			continue
		}
		if f.Status != model.ForwardStatusActive {
			if err := h.deleteForwardByID(f.ID); err != nil {
				cleanupErrors = append(cleanupErrors, err)
			}
			continue
		}
		nftMode, entryNodeIDs, modeErr := h.tunnelUsesNftables(f.TunnelID)
		if modeErr != nil {
			cleanupErrors = append(cleanupErrors, modeErr)
			continue
		}
		if nftMode {
			if err := h.rejectMixedNftForwardState(f.TunnelID, nftMode, entryNodeIDs); err != nil {
				// C-3：混合拒绝同时建待清理台账行；行由重试环收敛，
				// 下方按 nftCandidates 点名进 warnings，不记失败。
				if isMixedNftForwardRejection(err) {
					if markErr := h.markMixedNftForwardPendingDelete(f.ID, entryNodeIDs); markErr == nil {
						nftCandidates[f.ID] = true
						continue
					} else {
						log.Printf("cleanupForwardsForUserTunnel: queue mixed forward failed forward_id=%d err=%v", f.ID, markErr)
					}
				}
				cleanupErrors = append(cleanupErrors, err)
				continue
			}
			if len(entryNodeIDs) == 0 {
				cleanupErrors = append(cleanupErrors, errors.New("nftables 隧道缺少入口节点"))
				continue
			}
			if err := h.repo.MarkForwardPendingDelete(f.ID, entryNodeIDs[0], time.Now()); err != nil {
				cleanupErrors = append(cleanupErrors, markRepoError(err))
				continue
			}
			nftGroups[entryNodeIDs[0]] = append(nftGroups[entryNodeIDs[0]], f.ID)
			nftCandidates[f.ID] = true
			continue
		}
		if err := h.controlForwardServices(f, "DeleteService", true); err != nil {
			if isRepoError(err) {
				cleanupErrors = append(cleanupErrors, err)
				continue
			}
			// EF-N3：离线错误进回执 warnings 前转译成人话（节点名、不含 S-04）。
			warnings = append(warnings, fmt.Sprintf("转发 %d DeleteService 清理未确认: %v", f.ID, batchFailureErr(h.translateNodeOfflineError(err, nodeOfflineDelete))))
		}
		if err := h.deleteForwardByID(f.ID); err != nil {
			cleanupErrors = append(cleanupErrors, err)
		}
	}
	// Durable pending rows can be retried by the existing job. Name them in the
	// receipt, including rows that were pending before this call.
	_ = h.reconcileGroupedNftDeletes(nftGroups)
	for id := range nftCandidates {
		row, err := h.repo.GetNftPendingDelete(id)
		if err != nil {
			cleanupErrors = append(cleanupErrors, markRepoError(err))
			continue
		}
		if row != nil {
			warnings = append(warnings, fmt.Sprintf("转发 %d 清理已登记，待节点确认后自动重试", id))
		}
	}
	failed, pending = h.refreshInboundWhitelists(affectedInboundIDs)
	return failed, pending, warnings, errors.Join(cleanupErrors...)
}

// normalizeSpeedLimitReference validates an explicitly passed speed-limit
// reference. R35-F-05 (R35-L-02): nil stays nil (no reference requested)
// and a non-positive id is treated as no reference (not a real rule id);
// a positive id must resolve to an existing, enabled rule. A missing rule
// and a disabled rule are distinct, explicit errors — previously both were
// silently folded to nil, so editing a forward after its rule was disabled
// quietly dropped the limit (and re-enabling the rule could not restore
// it). O2-005 only requires a disabled rule not to take effect; it does
// not license silently discarding the reference. The status=1 effect
// predicate itself (speedLimitExists / GetSpeedLimitSpeed) is untouched.
func (h *Handler) normalizeSpeedLimitReference(speedID *int64) (*int64, error) {
	if speedID == nil || *speedID <= 0 {
		return nil, nil
	}
	exists, err := h.repo.SpeedLimitExists(*speedID)
	if err != nil {
		return nil, markRepoError(err)
	}
	if exists {
		return speedID, nil
	}
	return nil, h.speedLimitReferenceError(*speedID)
}

func (h *Handler) normalizeSpeedLimitReferenceTx(tx *gorm.DB, speedID *int64) (*int64, error) {
	if speedID == nil || *speedID <= 0 {
		return nil, nil
	}
	exists, err := h.repo.SpeedLimitExistsTx(tx, *speedID)
	if err != nil {
		return nil, markRepoError(err)
	}
	if exists {
		return speedID, nil
	}
	return nil, h.speedLimitReferenceErrorTx(tx, *speedID)
}

// speedLimitReferenceError distinguishes the two ways a reference can
// fail the status=1 gate: the rule does not exist at all, or it exists
// but is disabled. The row is read without the status predicate so the
// error can name the actual state (GetSpeedLimit cannot serve this — it
// filters status=1 and cannot tell the two apart).
func (h *Handler) speedLimitReferenceError(id int64) error {
	row, err := h.repo.GetSpeedLimit(id)
	if err != nil {
		return markRepoError(err)
	}
	return speedLimitReferenceErrorForRow(id, row)
}

func (h *Handler) speedLimitReferenceErrorTx(tx *gorm.DB, id int64) error {
	row, err := h.repo.GetSpeedLimitTx(tx, id)
	if err != nil {
		return markRepoError(err)
	}
	return speedLimitReferenceErrorForRow(id, row)
}

// speedLimitReferenceError 是限速规则引用的业务拒绝：规则不存在或已停用。
// 消息由规则状态＋ID 构成、不含仓储错误原文，调用方可原样回执；仓储
// 错误仍走通用出口（R2-F4-01）。
type speedLimitReferenceError struct{ msg string }

func (e *speedLimitReferenceError) Error() string { return e.msg }

func speedLimitReferenceErrorForRow(id int64, row *model.SpeedLimit) error {
	if row == nil {
		return &speedLimitReferenceError{msg: fmt.Sprintf("限速规则不存在（id=%d）", id)}
	}
	return &speedLimitReferenceError{msg: fmt.Sprintf("限速规则已停用（id=%d）", id)}
}

func sameSpeedLimitSelection(current sql.NullInt64, requested *int64) bool {
	if requested == nil {
		return !current.Valid
	}

	return current.Valid && current.Int64 == *requested
}

func asAnySlice(v interface{}) []interface{} {
	if v == nil {
		return nil
	}
	if arr, ok := v.([]interface{}); ok {
		return arr
	}
	return nil
}

func asMapSlice(v interface{}) []map[string]interface{} {
	arr := asAnySlice(v)
	if arr == nil {
		return nil
	}
	out := make([]map[string]interface{}, 0, len(arr))
	for _, it := range arr {
		if m, ok := it.(map[string]interface{}); ok {
			out = append(out, m)
		}
	}
	return out
}

func asMap(v interface{}) map[string]interface{} {
	if m, ok := v.(map[string]interface{}); ok && m != nil {
		return m
	}
	return map[string]interface{}{}
}

func asString(v interface{}) string {
	switch t := v.(type) {
	case nil:
		return ""
	case string:
		return strings.TrimSpace(t)
	case float64:
		if t == float64(int64(t)) {
			return strconv.FormatInt(int64(t), 10)
		}
		return strconv.FormatFloat(t, 'f', -1, 64)
	case int, int32, int64:
		return fmt.Sprintf("%v", t)
	default:
		b, _ := json.Marshal(t)
		return strings.Trim(string(b), "\"")
	}
}

// validateSpeedLimitSpeed / validateSpeedLimitStatus 是 B09-001 的
// 限速合法集（create/update/import 三载体同口径）：speed 必须 ≥1、
// status ∈{0,1}。speed<=0 的规则此前可创建、可被引用，但下发面以
// speed>0 为门控静默丢弃——限速实际不存在且无任何警告；写侧拒绝
// 与 parseTrafficLimit/validateTunnelTrafficRatio 同格点名字段。
func validateSpeedLimitSpeed(speed int) error {
	if speed < 1 {
		return fmt.Errorf("限速 speed 必须大于等于 1，当前 %d", speed)
	}
	return nil
}

func validateSpeedLimitStatus(status int) error {
	if status != 0 && status != 1 {
		return fmt.Errorf("限速 status 只能为 0 或 1，当前 %d", status)
	}
	return nil
}

// validateNodePortSpec 是 B04-003 的节点 port 写侧校验：接受集与
// 消费面 parsePortRangeSpec 同口径（逗号多段、单值或 start-end 区
// 间、端口 1-65535），但写侧对不可解析、越界、反序一律拒绝而非
// 静默丢弃/交换/钳制——非法值原样落库会在下游 fail-soft 后远离
// 输入处爆发。
func validateNodePortSpec(spec string) error {
	spec = strings.TrimSpace(spec)
	if spec == "" {
		return errors.New("端口范围不能为空")
	}
	for _, part := range strings.Split(spec, ",") {
		part = strings.TrimSpace(part)
		if part == "" {
			return fmt.Errorf("端口范围格式无效: %q", spec)
		}
		if strings.Contains(part, "-") {
			r := strings.SplitN(part, "-", 2)
			start, err1 := strconv.Atoi(strings.TrimSpace(r[0]))
			end, err2 := strconv.Atoi(strings.TrimSpace(r[1]))
			if err1 != nil || err2 != nil {
				return fmt.Errorf("端口范围格式无效: %q", part)
			}
			if start < 1 || start > 65535 || end < 1 || end > 65535 {
				return fmt.Errorf("端口必须在 1-65535 范围内: %q", part)
			}
			if end < start {
				return fmt.Errorf("端口范围起始不能大于结束: %q", part)
			}
			continue
		}
		p, err := strconv.Atoi(part)
		if err != nil {
			return fmt.Errorf("端口范围格式无效: %q", part)
		}
		if p < 1 || p > 65535 {
			return fmt.Errorf("端口必须在 1-65535 范围内: %q", part)
		}
	}
	return nil
}

// isUniqueConstraintErr 识别两方言的唯一约束冲突短语（与 repo
// FIX132-C 的 isUniqueConstraintViolation 同短语集），供 handler
// 把 DB 原文错误转译为人话文案，不泄漏表名/驱动错误码（B03-002）。
func isUniqueConstraintErr(err error) bool {
	if err == nil {
		return false
	}
	msg := err.Error()
	return strings.Contains(msg, "UNIQUE constraint failed") ||
		strings.Contains(msg, "duplicate key value")
}

// passwordTooShort 是 create/update 共用的密码最小长度口径
// （B02-002：此前只有 userCreate 校验 ≥6 位，userUpdate 改密无
// 下限，两面共用本 helper 防再分叉）。
func passwordTooShort(pwd string) bool {
	return len([]rune(pwd)) < 6
}

// presentNumericFieldInvalid 是 FIX2-A（V2-07）的 fail-closed 守
// 卫：部分更新中字段「在场、非空、但不可解析为整数」时返回 true，
// 调用方必须报错且不落库。旧实现对这类输入静默套用硬默认
// （userUpdate.num→10、tunnelUpdate.flow→1、nodeUpdate.expiryTime
// →0 清空到期），与「未传保旧」的部分更新口径不一致且无任何提
// 示。空值（缺失/null/空串）不算在场有值，沿用各字段既有缺省语
// 义；合法数值（含 JSON 数字、数字字符串）不受影响。
func presentNumericFieldInvalid(req map[string]interface{}, key string) bool {
	raw, ok := req[key]
	if !ok {
		return false
	}
	s := asString(raw)
	if s == "" {
		return false
	}
	_, err := strconv.ParseInt(s, 10, 64)
	return err != nil
}

// presentFloatFieldInvalid 同上，针对浮点字段（如 trafficRatio）。
func presentFloatFieldInvalid(req map[string]interface{}, key string) bool {
	raw, ok := req[key]
	if !ok {
		return false
	}
	s := asString(raw)
	if s == "" {
		return false
	}
	_, err := strconv.ParseFloat(s, 64)
	return err != nil
}

func asInt(v interface{}, def int) int {
	s := asString(v)
	if s == "" {
		return def
	}
	i, err := strconv.Atoi(s)
	if err != nil {
		return def
	}
	return i
}

func asInt64(v interface{}, def int64) int64 {
	s := asString(v)
	if s == "" {
		return def
	}
	i, err := strconv.ParseInt(s, 10, 64)
	if err != nil {
		return def
	}
	return i
}

func asFloat(v interface{}, def float64) float64 {
	s := asString(v)
	if s == "" {
		return def
	}
	f, err := strconv.ParseFloat(s, 64)
	if err != nil {
		return def
	}
	return f
}

func asAnyToInt64Ptr(v interface{}) *int64 {
	s := asString(v)
	if s == "" || strings.EqualFold(s, "null") {
		return nil
	}
	i, err := strconv.ParseInt(s, 10, 64)
	if err != nil {
		return nil
	}
	return &i
}

// requirePost 是写面的方法守卫（B03-002 同族口径）：仅接受 POST，
// 非 POST 回「请求失败」且不执行任何写操作。已守卫面多为内联同形
// 校验，本助手供新增/补守卫面单点复用；返回 false 时回执已写出，
// 调用方直接 return。
func requirePost(w http.ResponseWriter, r *http.Request) bool {
	if r.Method != http.MethodPost {
		response.WriteJSON(w, response.ErrDefault("请求失败"))
		return false
	}
	return true
}

func idFromBody(r *http.Request, w http.ResponseWriter) int64 {
	return asInt64FromBodyKey(r, w, "id")
}

func asInt64FromBodyKey(r *http.Request, w http.ResponseWriter, key string) int64 {
	if r.Method != http.MethodPost {
		response.WriteJSON(w, response.ErrDefault("请求失败"))
		return 0
	}
	var req map[string]interface{}
	if err := decodeJSON(r.Body, &req); err != nil {
		response.WriteJSON(w, response.ErrDefault("请求参数错误"))
		return 0
	}
	id := asInt64(req[key], 0)
	if id <= 0 {
		response.WriteJSON(w, response.ErrDefault("参数错误"))
		return 0
	}
	return id
}

// maxBatchIDs 是批量端点单次请求的 ID 条数上限（R10-08/I-F2-01）。
// 此前只有 node/batch-upgrade 有帽（maxBatchUpgradeNodes=50，资源
// 理由的在仓先例），其余批量路由只受 10MB 请求体兜底（约 120 万个
// 短 ID/请求），而各 handler 逐条执行真实工作（级联删除、数据面
// 清理/重部署、逐条权限校验）并逐条累积失败明细——5 万个不存在
// ID 的 forward 批删实测 58s＋2.1MB 回执，普通用户可达。帽落在
// 各解析点的去重之后（重复条目不占额度），与批量升级的 50 帽
// 并存（彼更严、先行判定、原样保留）。
const maxBatchIDs = 1000

// checkBatchIDsCap 在批量入口完成其 ID 列表归一（去重/过滤）后
// 校验条数；超限时写出点名拒绝回执并返回 false，调用方直接
// return。n 传归一后的条数（idsFromBody 系为去重后 valid 数；
// idsFromBodyWithInvalid 系为去重后 valid＋invalid 总数——invalid
// 条目同样逐条生成失败明细，计入工作量）。
func checkBatchIDsCap(w http.ResponseWriter, n int) bool {
	if n > maxBatchIDs {
		response.WriteJSON(w, response.ErrDefault(fmt.Sprintf("单次批量操作最多 %d 条，请分批提交", maxBatchIDs)))
		return false
	}
	return true
}

// parseIDsFromBody 解析批量请求体的 ids 数组（原始值，含 <=0
// 条目）；失败时已写出错误回执，ok=false，调用方直接 return。
func parseIDsFromBody(r *http.Request, w http.ResponseWriter) (ids []int64, ok bool) {
	if r.Method != http.MethodPost {
		response.WriteJSON(w, response.ErrDefault("请求失败"))
		return nil, false
	}
	var req map[string]interface{}
	if err := decodeJSON(r.Body, &req); err != nil {
		response.WriteJSON(w, response.ErrDefault("请求参数错误"))
		return nil, false
	}
	arr := asAnySlice(req["ids"])
	if len(arr) == 0 {
		response.WriteJSON(w, response.ErrDefault("ids不能为空"))
		return nil, false
	}
	ids = make([]int64, 0, len(arr))
	for _, x := range arr {
		ids = append(ids, asInt64(x, 0))
	}
	return ids, true
}

func idsFromBody(r *http.Request, w http.ResponseWriter) []int64 {
	raw, ok := parseIDsFromBody(r, w)
	if !ok {
		return nil
	}
	ids := make([]int64, 0, len(raw))
	for _, id := range raw {
		if id > 0 {
			ids = append(ids, id)
		}
	}
	sort.Slice(ids, func(i, j int) bool { return ids[i] < ids[j] })
	// R2-040：去重（与 nodeBatchUpgrade 的 uniqueInt64s 口径对齐）。
	// 全部调用面都是对 id 集合的批处理（入站批删/隧道批删/隧道批量
	// 重部署），重复 id 无语义：不去重时删除面第二次迭代必然撞上
	// 已删行、记一条虚假失败，重部署面则重复执行并重复计数。
	ids = uniqueInt64s(ids)
	// R10-08：去重后计数帽（见 maxBatchIDs）。超限时已写出拒绝
	// 回执，返回 nil 与解析失败同口径，调用方直接 return。
	if !checkBatchIDsCap(w, len(ids)) {
		return nil
	}
	return ids
}

// idsFromBodyWithInvalid 与 idsFromBody 同源解析，但把 id<=0 的条目
// 单列返回（B08-003）：forward 批量入口据此把非法 id 与不存在 id
// 同口径计入 failures 回执，而不是在计数前就静默过滤掉（旧行为
// 下 {"ids":[0]} 会得到 successCount=0/failCount=0 的全成功回执）。
// valid 保持升序（与 idsFromBody 一致）；invalid 按请求顺序保留。
// 解析失败时已写出错误回执，valid 返回 nil，调用方直接 return。
//
// C6-01：valid 段排序后同样过 uniqueInt64s（与 idsFromBody 的
// R2-040 口径一致）——重复 valid id 指向同一实体、不是两次独立
// 的客户端错误，不去重时删除面第二次迭代必然撞上已删行记虚假
// 失败、暂停/重部署面重复执行并重复计数、nft 恢复面配额预留按
// 条目重复自增挤占同批相异条目。invalid 段一字不动：B08-003 的
// 逐条计数契约只覆盖该段。
func idsFromBodyWithInvalid(r *http.Request, w http.ResponseWriter) (valid []int64, invalid []int64) {
	raw, ok := parseIDsFromBody(r, w)
	if !ok {
		return nil, nil
	}
	valid = make([]int64, 0, len(raw))
	invalid = make([]int64, 0)
	for _, id := range raw {
		if id > 0 {
			valid = append(valid, id)
		} else {
			invalid = append(invalid, id)
		}
	}
	sort.Slice(valid, func(i, j int) bool { return valid[i] < valid[j] })
	valid = uniqueInt64s(valid)
	// R10-08：计数帽（见 maxBatchIDs）——valid 去重后与 invalid
	// 合计计数（invalid 逐条生成失败明细、同属逐条工作量）。
	// 超限时已写出拒绝回执，返回 (nil, nil) 与解析失败同口径。
	if !checkBatchIDsCap(w, len(valid)+len(invalid)) {
		return nil, nil
	}
	return valid, invalid
}

// dedupeValidBatchIDs 对自有 id 列表字段的批量请求（如
// forwardBatchChangeTunnel 的 ForwardIDs）做 valid 段去重，保留
// 首次出现顺序；invalid 条目（id<=0）原样保留、仍由调用方逐条计
// 失败（B08-003）。与 idsFromBodyWithInvalid 的 C6-01 口径一致：
// 重复 valid id 不是两次独立的客户端错误。
func dedupeValidBatchIDs(ids []int64) []int64 {
	seen := make(map[int64]struct{}, len(ids))
	out := make([]int64, 0, len(ids))
	for _, id := range ids {
		if id > 0 {
			if _, ok := seen[id]; ok {
				continue
			}
			seen[id] = struct{}{}
		}
		out = append(out, id)
	}
	return out
}

func nullableText(s string) interface{} {
	if strings.TrimSpace(s) == "" {
		return nil
	}
	return s
}

func nullableUnixMilli(v int64) interface{} {
	if v <= 0 {
		return nil
	}
	return v
}

func normalizeNodeRenewalCycle(v string) string {
	switch strings.ToLower(strings.TrimSpace(v)) {
	case "month", "quarter", "year":
		return strings.ToLower(strings.TrimSpace(v))
	default:
		return ""
	}
}

func defaultNodeForwardMode(mode string) string {
	switch strings.TrimSpace(strings.ToLower(mode)) {
	case "nftables":
		return "nftables"
	default:
		return "agent"
	}
}

func nullableInt(v *int64) interface{} {
	if v == nil {
		return nil
	}
	return *v
}

func defaultString(v, def string) string {
	if strings.TrimSpace(v) == "" {
		return def
	}
	return v
}

// cryptoRandRead 是凭据随机源的测试 seam（生产恒为 crypto/rand.Read）。
var cryptoRandRead = rand.Read

// randomToken 生成 n 字节随机凭据的 hex 编码。X-P3-14（L-03-3）：
// 随机源失败 fail-closed 返回错误——旧实现降级为时间戳 hex（可
// 预测）落库为节点 secret/联邦凭据，属安全缺陷；调用方必须报错。
func randomToken(n int) (string, error) {
	buf := make([]byte, n)
	if _, err := cryptoRandRead(buf); err != nil {
		return "", fmt.Errorf("生成随机凭据失败: %w", err)
	}
	return hex.EncodeToString(buf), nil
}

// nonPositiveRawIDs 返回原始 JSON 数组中的非正整数元素（B03-001）。
// asInt64Slice 的语义是静默过滤 id<=0（只读拼装面适用）；写面在
// 过滤前须以本助手对原始值做 fail-closed 检查，否则 [-5] 会被等价
// 处理为「空集/未指定」。
func nonPositiveRawIDs(v interface{}) []int64 {
	bad := make([]int64, 0)
	for _, x := range asAnySlice(v) {
		if id := asInt64(x, 0); id <= 0 {
			bad = append(bad, id)
		}
	}
	return bad
}

func asInt64Slice(v interface{}) []int64 {
	arr := asAnySlice(v)
	if len(arr) == 0 {
		return nil
	}
	ids := make([]int64, 0, len(arr))
	for _, x := range arr {
		if id := asInt64(x, 0); id > 0 {
			ids = append(ids, id)
		}
	}
	return ids
}

func validateLocalNodePort(node *nodeRecord, port int) error {
	if node == nil || port <= 0 {
		return nil
	}
	portRange := strings.TrimSpace(node.PortRange)
	if portRange == "" {
		return nil
	}
	// B3 口径判定（W10 复审 A1）：节点端口规格是「可分配端口池」——自动
	// 分配（parsePortRangeSpec）从中取口，本函数也只被转发/中转/隧道入口
	// 路径调用；内核入站监听端口是管理员显式配置、自始只做占用冲突校验
	// （inboundPortConflict），不在此池口径内。故报错文案明示约束范围，
	// 不给入站新增拦截（存量入站多在池外，新增拦截会在编辑时误伤）。
	// B4/F-016: 端口规格是逗号多段的集合语义（与自动分配
	// parsePortRangeSpec 一致）。此前压成 min-max 区间校验，段间空隙
	// 端口被误放行——校验通过但自动分配永不选、agent 按规格不认。
	ports, err := parsePorts(portRange)
	if err != nil {
		return nil // 规格不可解析时保持既有宽松行为，不新设拒绝面
	}
	if len(ports) == 0 {
		// E-01：parsePorts 钳制后，可解析但全段越界的规格（如
		// "70000-80000"）返回空集、无错误；此前同一规格下合法端口
		// 均不在集合中而被拒，空集不能反转为放行，仍按“不在允许范围”
		// 拒绝。无数字的垃圾规格（如 ","）仍保持既有宽松行为。
		if strings.ContainsAny(portRange, "0123456789") {
			return fmt.Errorf("端口 %d 不在节点 %s 允许范围 %s 内（该范围仅约束转发/中转/隧道入口端口）", port, node.Name, portRange)
		}
		return nil
	}
	for _, p := range ports {
		if p == port {
			return nil
		}
	}
	return fmt.Errorf("端口 %d 不在节点 %s 允许范围 %s 内（该范围仅约束转发/中转/隧道入口端口）", port, node.Name, portRange)
}

// validateForwardEntryNodes 逐入口节点做转发端口校验（远程范围/
// 本地规格/占用）。X-P3-16（L-04-2，BC-14，裁定 V-11）：节点记录
// 读取失败 fail-closed 直接报错——create/update 旧实现 continue
// 跳过校验仍落库，与 batch 的整条失败口径分叉，现统一。
func (h *Handler) validateForwardEntryNodes(entryNodes []int64, port int, currentForwardID int64) error {
	return h.validateForwardEntryNodesWithPortFunc(entryNodes, func(int64) int { return port }, currentForwardID)
}

// validateForwardEntryNodesWithPortFunc 是 validateForwardEntryNodes
// 的逐节点定口变体（C-F3-01）：每个入口节点按 portForNode 给出的
// 该节点实际落库端口做远程范围/本地规格/占用校验，使异口转发的
// 保留节点按现口受检、新节点按规范口受检，不再以单值口对全节点
// 一刀切（单值口在非 min 节点越规格或被占时，未换口的编辑会被误
// 拒且无自愈路径）。
func (h *Handler) validateForwardEntryNodesWithPortFunc(entryNodes []int64, portForNode func(nodeID int64) int, currentForwardID int64) error {
	for _, nodeID := range entryNodes {
		node, nodeErr := h.getNodeRecord(nodeID)
		if nodeErr != nil {
			return nodeErr
		}
		port := portForNode(nodeID)
		if err := validateLocalNodePort(node, port); err != nil {
			return err
		}
		if err := h.validateForwardPortAvailability(node, port, currentForwardID); err != nil {
			return err
		}
	}
	return nil
}

func (h *Handler) validateForwardPortAvailability(node *nodeRecord, port int, currentForwardID int64) error {
	if h == nil || h.repo == nil || node == nil || port <= 0 {
		return nil
	}
	// R5-B3 纠正 C / 补充 B: 拿冲突行详情以区分 pending 占用；本函数在 tx 之外
	// 调用（预校验），用非 tx 版本安全。tx 内调用方必须用 Tx 版本。
	conflict, err := h.repo.FindOtherForwardOnNodePort(node.ID, port, currentForwardID)
	if err != nil {
		return markRepoError(err)
	}
	if conflict == nil {
		return nil
	}
	if conflict.Status == model.ForwardStatusPendingDelete {
		return fmt.Errorf("节点 %s 端口 %d 正等待节点清理（转发 %s），请稍后重试或联系管理员",
			node.Name, port, conflict.Name)
	}
	// L9 观察 2：按占用来源措辞，入站/链路段/联邦预留不再误报转发占用。
	return errors.New(forwardPortConflictMessage(node, port, conflict))
}

func parsePortRangeMinMax(input string) (int, int) {
	input = strings.TrimSpace(input)
	if input == "" {
		return 0, 0
	}
	minPort, maxPort := 0, 0
	parts := strings.Split(input, ",")
	for _, part := range parts {
		part = strings.TrimSpace(part)
		if part == "" {
			continue
		}
		if strings.Contains(part, "-") {
			r := strings.SplitN(part, "-", 2)
			if len(r) != 2 {
				continue
			}
			start, err1 := strconv.Atoi(strings.TrimSpace(r[0]))
			end, err2 := strconv.Atoi(strings.TrimSpace(r[1]))
			if err1 != nil || err2 != nil || start <= 0 || end <= 0 {
				continue
			}
			if end < start {
				start, end = end, start
			}
			// E-01：与 repo 的 parsePortRangeMinMax 同口径，上界钳到
			// 65535（此前孪生实现未钳制；目前零调用方，仍先钳住，
			// 防止后人接线后重蹈 E-01）。
			if start > 65535 {
				continue
			}
			if end > 65535 {
				end = 65535
			}
			if minPort == 0 || start < minPort {
				minPort = start
			}
			if maxPort == 0 || end > maxPort {
				maxPort = end
			}
			continue
		}
		p, err := strconv.Atoi(part)
		if err != nil || p <= 0 || p > 65535 {
			continue
		}
		if minPort == 0 || p < minPort {
			minPort = p
		}
		if maxPort == 0 || p > maxPort {
			maxPort = p
		}
	}
	return minPort, maxPort
}
