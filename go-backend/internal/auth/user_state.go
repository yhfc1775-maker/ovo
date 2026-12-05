package auth

type UserAuthState struct {
	ID     int64
	RoleID int
	Status int
	// ExpTime 是账号到期毫秒时间戳（0 表示永不过期）。B1-NEW-03：
	// 登录与 JWT 中间件复核过期，与停用同口径；管理员（RoleID 0）
	// 豁免，调用方须先判 RoleID。
	ExpTime             int64
	PasswordChangedAt   int64
	TokensRevokedBefore int64
}

// Expired 判定账号在 nowMs 时是否已过期（ExpTime > 0 且已到）。
func (s *UserAuthState) Expired(nowMs int64) bool {
	return s != nil && s.ExpTime > 0 && s.ExpTime <= nowMs
}

// RevocationWatermark 返回该用户的吊销水位（unix 毫秒）：改密时刻
// （PasswordChangedAt）与服务端登出吊销水位（TokensRevokedBefore，
// E1-02）取大。复核侧以 IatMs <= 水位判 token 失效（与既有改密口径
// 一致），签发侧须保证新 token 的 IatMs 严格大于水位（F-068）。
func (s *UserAuthState) RevocationWatermark() int64 {
	if s == nil {
		return 0
	}
	if s.TokensRevokedBefore > s.PasswordChangedAt {
		return s.TokensRevokedBefore
	}
	return s.PasswordChangedAt
}

// TokenStale 判定签发时刻为 iatMs 的 token 是否已被吊销水位覆盖。
func (s *UserAuthState) TokenStale(iatMs int64) bool {
	return iatMs <= s.RevocationWatermark()
}
