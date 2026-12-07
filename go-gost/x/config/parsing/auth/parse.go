package auth

import (
	"crypto/tls"
	"net/url"

	"github.com/go-gost/core/auth"
	"github.com/go-gost/core/logger"
	xauth "github.com/go-gost/x/auth"
	auth_plugin "github.com/go-gost/x/auth/plugin"
	"github.com/go-gost/x/config"
	"github.com/go-gost/x/internal/loader"
	"github.com/go-gost/x/internal/plugin"
	xlogger "github.com/go-gost/x/logger"
	"github.com/go-gost/x/registry"
)

func ParseAuther(cfg *config.AutherConfig) auth.Authenticator {
	if cfg == nil {
		return nil
	}

	if cfg.Plugin != nil {
		var tlsCfg *tls.Config
		if cfg.Plugin.TLS != nil {
			tlsCfg = &tls.Config{
				ServerName:         cfg.Plugin.TLS.ServerName,
				InsecureSkipVerify: !cfg.Plugin.TLS.Secure,
			}
		}
		switch cfg.Plugin.Type {
		case "http":
			return auth_plugin.NewHTTPPlugin(
				cfg.Name, cfg.Plugin.Addr,
				plugin.TLSConfigOption(tlsCfg),
				plugin.TimeoutOption(cfg.Plugin.Timeout),
			)
		default:
			return auth_plugin.NewGRPCPlugin(
				cfg.Name, cfg.Plugin.Addr,
				plugin.TokenOption(cfg.Plugin.Token),
				plugin.TLSConfigOption(tlsCfg),
			)
		}
	}

	// logger.Default() is nil until the host process registers one
	// (gost's main does so at startup). A caller that never called
	// SetDefault must not panic here (R9-B-01): fall back to a
	// no-op logger. The logger is built before the auth loop so a
	// skipped entry can be named (D-LANE-NEW-01).
	log := logger.Default()
	if log == nil {
		log = xlogger.Nop()
	}
	log = log.WithFields(map[string]any{
		"kind":   "auther",
		"auther": cfg.Name,
	})

	m := make(map[string]string)

	for i, user := range cfg.Auths {
		if user == nil {
			// D-LANE-NEW-01: a null auth entry (on-disk JSON null
			// read back as a nil *AuthConfig) dereferenced
			// user.Username below and panicked cold-start
			// LoadLenient. StripNilConfigItems now strips nested
			// nils too and heals the persisted file, so a null
			// inside authers[].auths[] no longer reaches here
			// from disk; this guard is defence in depth for a
			// config built in memory, bypassing the heal. Skip
			// loudly, naming the index and the auther, like the
			// D42-01 nil hop.
			log.Warnf("skipping nil auth entry at index %d in auther %q (persisted null entry); auther keeps the remaining users", i, cfg.Name)
			continue
		}
		if user.Username == "" {
			// D-LANE-NEW-02: an empty entry was silently
			// dropped; name it so an admin can see the entry
			// was dropped instead of assuming the user table
			// is intact.
			log.Warnf("skipping empty auth entry at index %d in auther %q (no username); auther keeps the remaining users", i, cfg.Name)
			continue
		}
		m[user.Username] = user.Password
	}

	opts := []xauth.Option{
		xauth.AuthsOption(m),
		xauth.ReloadPeriodOption(cfg.Reload),
		xauth.LoggerOption(log),
	}
	if cfg.File != nil && cfg.File.Path != "" {
		opts = append(opts, xauth.FileLoaderOption(loader.FileLoader(cfg.File.Path)))
	}
	if cfg.Redis != nil && cfg.Redis.Addr != "" {
		opts = append(opts, xauth.RedisLoaderOption(loader.RedisHashLoader(
			cfg.Redis.Addr,
			loader.DBRedisLoaderOption(cfg.Redis.DB),
			loader.UsernameRedisLoaderOption(cfg.Redis.Username),
			loader.PasswordRedisLoaderOption(cfg.Redis.Password),
			loader.KeyRedisLoaderOption(cfg.Redis.Key),
		)))
	}
	if cfg.HTTP != nil && cfg.HTTP.URL != "" {
		opts = append(opts, xauth.HTTPLoaderOption(loader.HTTPLoader(
			cfg.HTTP.URL,
			loader.TimeoutHTTPLoaderOption(cfg.HTTP.Timeout),
		)))
	}
	return xauth.NewAuthenticator(opts...)
}

func ParseAutherFromAuth(au *config.AuthConfig) auth.Authenticator {
	if au == nil || au.Username == "" {
		return nil
	}
	// Same nil-default guard as ParseAuther above (R9-B-01).
	log := logger.Default()
	if log == nil {
		log = xlogger.Nop()
	}
	return xauth.NewAuthenticator(
		xauth.AuthsOption(
			map[string]string{
				au.Username: au.Password,
			},
		),
		xauth.LoggerOption(log.WithFields(map[string]any{
			"kind": "auther",
		})),
	)
}

func Info(cfg *config.AuthConfig) *url.Userinfo {
	if cfg == nil || cfg.Username == "" {
		return nil
	}

	if cfg.Password == "" {
		return url.User(cfg.Username)
	}
	return url.UserPassword(cfg.Username, cfg.Password)
}

func List(name string, names ...string) []auth.Authenticator {
	var authers []auth.Authenticator
	if auther := registry.AutherRegistry().Get(name); auther != nil {
		authers = append(authers, auther)
	}
	for _, s := range names {
		if auther := registry.AutherRegistry().Get(s); auther != nil {
			authers = append(authers, auther)
		}
	}
	return authers
}
