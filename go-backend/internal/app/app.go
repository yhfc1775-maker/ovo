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
	if migrated, err := r.MigrateNodeSSHCredentials(); err != nil {
		log.Printf("warning: 节点 SSH 凭据加密迁移失败 (%v)，存量明文行仍可读、导出时加密", err)
	} else if migrated > 0 {
		log.Printf("节点 SSH 凭据加密迁移完成：%d 行已加密", migrated)
	}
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
