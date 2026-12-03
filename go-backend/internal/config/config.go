package config

import (
	"crypto/rand"
	"encoding/hex"
	"log"
	"os"
	"strings"
)

type Config struct {
	Addr         string
	DBType       string
	DBPath       string
	DatabaseURL  string
	JWTSecret    string
	JWTEphemeral bool // true when JWTSecret was auto-generated (sessions won't survive restart)
	// SSHCredentialKey 是节点 SSH 凭据的静态加密密钥（B1-2026-F2）：
	// 环境变量 OVO_SSH_CREDENTIAL_KEY，或 <DBPath 同级>/ssh_credential_key
	// 文件（EnsureSSHCredentialKey）。与 JWT 密钥独立成域，绝不复用。
	SSHCredentialKey string
	// SSHCredentialKeyFromEnv 记录 SSHCredentialKey 是否来自环境变量
	// OVO_SSH_CREDENTIAL_KEY（R3-P2-3）：环境变量优先于密钥文件，
	// 采纳备份密钥只写文件、重启后环境变量旧密钥又占上风。FromEnv
	// 在读到环境变量时置 true；EnsureSSHCredentialKey 在入口密钥
	// 非空（即只能来自环境变量）时同样置 true，文件/生成路径置
	// false。app.New 经此字段把来源注入仓储，采纳判定据此拒绝。
	SSHCredentialKeyFromEnv bool
	// SSHCredentialKeyGenerated 记录本次启动是否新生成了 SSH 凭据加密
	// 密钥（P2-2：新生成密钥但库里已有 enc:v1: 行时，启动必须大声
	// 告警——旧密钥丢了，存量凭据已无法解密；由 main.go 在调用
	// EnsureSSHCredentialKey 后填入，app.New 据此点名告警）。
	SSHCredentialKeyGenerated bool
}

func FromEnv() Config {
	cfg := Config{
		Addr:             getEnv("SERVER_ADDR", ":6365"),
		DBType:           getEnv("DB_TYPE", "sqlite"),
		DBPath:           getEnv("DB_PATH", "/app/data/gost.db"),
		DatabaseURL:      getEnv("DATABASE_URL", ""),
		JWTSecret:        getEnv("JWT_SECRET", ""),
		SSHCredentialKey: getEnv("OVO_SSH_CREDENTIAL_KEY", ""),
		// R3-P2-3：来源与取值同判（getEnv 只在环境变量非空时取值，
		// 空串回落 ""，故此处 TrimSpace 判空与取值口径一致）。
		SSHCredentialKeyFromEnv: strings.TrimSpace(os.Getenv("OVO_SSH_CREDENTIAL_KEY")) != "",
	}
	if cfg.JWTSecret == "" {
		// Never use an empty HMAC key: it makes JWTs and the subscription
		// ?user= sig (subURLSig) forgeable. Generate an ephemeral secret.
		var b [32]byte
		if _, err := rand.Read(b[:]); err != nil {
			log.Fatalf("config: cannot generate ephemeral JWT secret: %v", err)
		}
		cfg.JWTSecret = hex.EncodeToString(b[:])
		cfg.JWTEphemeral = true
	}

	return cfg
}

// NormalizeDBType 是 DB_TYPE 字面值的单点归一（R1-01-M2）：
// TrimSpace＋ToLower 后把别名 postgresql 折为 postgres，接受集
// {""、sqlite、postgres} 与后端启动判定、脚本面 normalize_db_type
// 逐字同集。一切 DB_TYPE 模式判定面必须先过本归一，不许各自再
// 写字面量比较——面板内升级执行器曾只认 postgres、对
// DB_TYPE=postgresql 的 PG 部署整格失去 PG 保护（卷门不启用、
// 改名误删在跑 PG 容器、快照错排），根源即判定面各写各的。
func NormalizeDBType(v string) string {
	n := strings.ToLower(strings.TrimSpace(v))
	if n == "postgresql" {
		n = "postgres"
	}
	return n
}

// DBTypeIsPostgres 判 DB_TYPE 是否选择 PostgreSQL（含别名拼写）。
func DBTypeIsPostgres(v string) bool {
	return NormalizeDBType(v) == "postgres"
}

func getEnv(key, fallback string) string {
	if v := os.Getenv(key); v != "" {
		return v
	}
	return fallback
}
