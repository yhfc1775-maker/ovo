package app

import (
	"context"
	"fmt"
	"log"
	"net/http"
	"net/url"
	"path/filepath"
	"strings"
	"time"

	"go-backend/internal/config"
	httpserver "go-backend/internal/http"
	"go-backend/internal/http/handler"
	"go-backend/internal/security"
	"go-backend/internal/store/repo"
)

type App struct {
	cfg    config.Config
	server *http.Server
	repo   *repo.Repository
	h      *handler.Handler
}

// validatePostgresPassword rejects empty or well-known default PostgreSQL
// passwords before the connection is opened (W1/F-121). The check lives in
// this assembly layer, not in repo.OpenPostgres, so library callers and
// tests that open repositories directly are unaffected.
//
// Only the postgres/postgresql DB types are checked: SQLite (and an empty
// DB_TYPE, which selects SQLite) returns nil unconditionally. An empty DSN
// also returns nil — repo.OpenPostgres already reports "empty postgres dsn"
// for it, and that error must not be masked or duplicated here.
func validatePostgresPassword(dbType, dsn string) error {
	if !config.DBTypeIsPostgres(dbType) {
		return nil
	}
	if strings.TrimSpace(dsn) == "" {
		return nil
	}
	password := postgresDSNPassword(dsn)
	// 占位符拒绝集只加不删：flux_panel_change_me 是改名前 compose
	// 模板的占位值（存量 .env 可能仍在用），ovo_panel_change_me 是
	// 改名后模板的占位值，两者都不得作为真实口令启动。
	if password == "" || password == "flux_panel_change_me" || password == "flmx_panel_change_me" || password == "ovo_panel_change_me" || password == "postgres" {
		return fmt.Errorf("PostgreSQL 密码未设置或仍为默认值，拒绝启动。请在 .env 中设置强密码 POSTGRES_PASSWORD，并确保 DATABASE_URL 中的密码与之一致。")
	}
	return nil
}

// postgresDSNPassword extracts the password from a PostgreSQL DSN. The
// canonical form is a URL (postgres://user:pass@host/db), parsed with
// net/url so percent-escapes are decoded correctly; the keyword form
// (host=... password=...) is handled as a fallback. A DSN whose password
// cannot be determined yields "", which the caller treats as unset.
func postgresDSNPassword(dsn string) string {
	if u, err := url.Parse(dsn); err == nil && u.User != nil {
		password, _ := u.User.Password()
		return password
	}
	// Keyword form: space-separated key=value pairs, values may be
	// single-quoted; "password = value" with spaced "=" is also valid.
	fields := strings.Fields(dsn)
	for i, f := range fields {
		if f == "password" && i+2 < len(fields) && fields[i+1] == "=" {
			return strings.Trim(fields[i+2], "'")
		}
		if strings.HasPrefix(f, "password=") {
			return strings.Trim(strings.TrimPrefix(f, "password="), "'")
		}
	}
	return ""
}

func New(cfg config.Config) (*App, error) {
	var (
		r   *repo.Repository
		err error
	)

	switch config.NormalizeDBType(cfg.DBType) {
	case "", "sqlite":
		r, err = repo.Open(cfg.DBPath)
		if err != nil {
			return nil, fmt.Errorf("open sqlite: %w", err)
		}
	case "postgres":
		if err := validatePostgresPassword(cfg.DBType, cfg.DatabaseURL); err != nil {
			return nil, err
		}
		r, err = repo.OpenPostgres(cfg.DatabaseURL)
		if err != nil {
			return nil, fmt.Errorf("open postgres: %w", err)
		}
	default:
		return nil, fmt.Errorf("unsupported DB_TYPE %q", cfg.DBType)
	}

	h := handler.New(r, cfg.JWTSecret)
	// B1-2026-F2：节点 SSH 凭据静态加密——密钥就绪时注入仓储（落库
	// 加密、读出解密、导出只出密文），随后把存量明文行一次性迁移
	// 为密文。密钥缺失时仓储保持明文兼容（导出仍脱敏、绝不出明文），
	// 迁移不做任何事。
	if cfg.SSHCredentialKey != "" {
		if c, err := security.NewAESCrypto(cfg.SSHCredentialKey); err == nil {
			r.SetSSHCredentialCrypto(c)
		} else {
			log.Printf("warning: 节点 SSH 凭据加密密钥无效 (%v)，凭据将以明文落库", err)
		}
	}
	// P2-2：密钥原文与文件目录一并注入仓储——备份导出含加密凭据时
	// 原文随备份写出（自洽可恢复），备份导入采纳备份密钥时落盘到
	// 此目录。原文只存内存，绝不落库、不进日志。
	r.SetSSHCredentialKeySecret(cfg.SSHCredentialKey)
	r.SetSSHCredentialKeyDir(filepath.Dir(cfg.DBPath))
	// R3-P2-3：密钥来源一并注入——环境变量来源时备份导入拒绝采
	// 纳备份密钥（采纳只写文件、重启后环境变量旧密钥又占上风）。
	r.SetSSHCredentialKeyFromEnv(cfg.SSHCredentialKeyFromEnv)
	if migrated, err := r.MigrateNodeSSHCredentials(); err != nil {
		log.Printf("warning: 节点 SSH 凭据加密迁移失败 (%v)，存量明文行仍可读、导出时加密", err)
	} else if migrated > 0 {
		log.Printf("节点 SSH 凭据加密迁移完成：%d 行已加密", migrated)
	}
	// P2-3：入站服务端密钥（ACME DNS 密钥、VLESS 加密服务端密钥、
	// Reality 服务端私钥、TLS 自签私钥）与节点 SSH 凭据共用同一把
	// 静态加密密钥（ssh_credential_key）——落库加密、读出解密、导
	// 出只出密文，存量明文行一次性迁移。密钥无效时 SSH 块已告警，
	// 此处不再重复；密钥缺失时仓储保持明文兼容（导出仍脱敏、绝不
	// 出明文），迁移不做任何事。
	if cfg.SSHCredentialKey != "" {
		if c, err := security.NewAESCrypto(cfg.SSHCredentialKey); err == nil {
			r.SetInboundSecretCrypto(c)
		}
	}
	if migrated, err := r.MigrateInboundSecrets(); err != nil {
		log.Printf("warning: 入站服务端密钥加密迁移失败 (%v)，存量明文行仍可读、导出时加密", err)
	} else if migrated > 0 {
		log.Printf("入站服务端密钥加密迁移完成：%d 行已加密", migrated)
	}
	// P2-2 / R2-P2-2：密钥丢失启动告警——库里已有加密凭据、但当前
	// 密钥解不开时大声告警，不再让“静默生成新密钥 + 凭据全报废”
	// 悄悄发生。须放在入站加密器注入之后：状态统计现含入站行，注
	// 入前统计会把本可解密的入站密文误判为不可解密。
	logSSHCredentialKeyLoss(r, cfg.SSHCredentialKeyGenerated, cfg.DBPath)
	// SEC-01 BC-01 (b)：导入前自动备份快照落盘目录与 DB 同级
	//（与 jwt_secret 同惯例；默认 /app/data/import-auto-backup.json）。
	h.SetImportAutoBackupDir(filepath.Dir(cfg.DBPath))
	router := httpserver.NewRouter(h, cfg.JWTSecret)

	s := &http.Server{
		Addr:              cfg.Addr,
		Handler:           router,
		ReadTimeout:       30 * time.Second,
		ReadHeaderTimeout: 5 * time.Second,
		WriteTimeout:      2 * time.Minute,
		IdleTimeout:       60 * time.Second,
	}

	return &App{cfg: cfg, server: s, repo: r, h: h}, nil
}

// logSSHCredentialKeyLoss 是 P2-2 的启动告警：库里已有 enc:v1: 加密凭
// 据、但当前密钥解不开其中任何一行时，大声告警（日志），并点名补救
// 路径——密钥文件丢失/未随库迁移是头号嫌疑。密钥刚生成时措辞更直
// 接：新密钥解不开旧密文是必然的，不是“可能”。管理员可见状态由
// /api/v1/system/version 的 sshCredentialKeyStatus 字段同步披露
// （见 handler.systemVersion）。R2-P2-2：入站行与 SSH 行同口径计
// 入——只有入站密文、无 SSH 行的面板丢了密钥时同样要响，否则管
// 理员直到打开入站列表报错才发现。
func logSSHCredentialKeyLoss(r *repo.Repository, generated bool, dbPath string) {
	if r == nil {
		return
	}
	st, err := r.SSHCredentialKeyStatus()
	if err != nil {
		log.Printf("warning: 节点 SSH 凭据密钥状态检查失败 (%v)，无法确认存量加密凭据是否可解密", err)
		return
	}
	totalUndecryptable := st.UndecryptableRows + st.InboundUndecryptableRows
	if totalUndecryptable == 0 {
		return
	}
	var parts []string
	if st.UndecryptableRows > 0 {
		parts = append(parts, fmt.Sprintf("节点 SSH %d 行", st.UndecryptableRows))
	}
	if st.InboundUndecryptableRows > 0 {
		parts = append(parts, fmt.Sprintf("入站 %d 行", st.InboundUndecryptableRows))
	}
	keyPath := config.SSHCredentialKeyFilePath(dbPath)
	if generated {
		log.Printf("WARN SSH_CREDENTIAL_KEY_LOST: 本次启动新生成了节点 SSH 凭据加密密钥，但库里已有 %d 行加密凭据（%s）无法用新密钥解密——旧 ssh_credential_key 文件很可能已丢失或未随库文件迁移。受影响节点的 SSH 采集/下发与入站服务端密钥将失败。请恢复旧密钥文件到 %s 后重启；或从含 sshCredentialKey 的备份重新导入；或在节点设置中逐节点重新录入 SSH 凭据。", totalUndecryptable, strings.Join(parts, "、"), keyPath)
		return
	}
	log.Printf("WARN SSH_CREDENTIAL_KEY_LOST: 库里有 %d 行加密凭据（%s）无法用当前密钥解密（密钥可能已更换/丢失），受影响节点的 SSH 采集/下发与入站服务端密钥将失败。请恢复正确的 ssh_credential_key 文件到 %s 后重启；或从含 sshCredentialKey 的备份重新导入；或在节点设置中逐节点重新录入 SSH 凭据。", totalUndecryptable, strings.Join(parts, "、"), keyPath)
}

func (a *App) Run() error {
	if a.h != nil {
		a.h.StartBackgroundJobs()
	}
	return a.server.ListenAndServe()
}

func (a *App) Shutdown(ctx context.Context) error {
	if a.h != nil {
		a.h.StopBackgroundJobs()
	}
	shutdownErr := a.server.Shutdown(ctx)
	closeErr := a.repo.Close()
	if shutdownErr != nil {
		return shutdownErr
	}
	return closeErr
}
