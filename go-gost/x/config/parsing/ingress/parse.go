package ingress

import (
	"crypto/tls"
	"strings"

	"github.com/go-gost/core/ingress"
	"github.com/go-gost/core/logger"
	"github.com/go-gost/x/config"
	xingress "github.com/go-gost/x/ingress"
	ingress_plugin "github.com/go-gost/x/ingress/plugin"
	"github.com/go-gost/x/internal/loader"
	"github.com/go-gost/x/internal/plugin"
	xlogger "github.com/go-gost/x/logger"
)

func ParseIngress(cfg *config.IngressConfig) ingress.Ingress {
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
		switch strings.ToLower(cfg.Plugin.Type) {
		case "http":
			return ingress_plugin.NewHTTPPlugin(
				cfg.Name, cfg.Plugin.Addr,
				plugin.TLSConfigOption(tlsCfg),
				plugin.TimeoutOption(cfg.Plugin.Timeout),
			)
		default:
			return ingress_plugin.NewGRPCPlugin(
				cfg.Name, cfg.Plugin.Addr,
				plugin.TokenOption(cfg.Plugin.Token),
				plugin.TLSConfigOption(tlsCfg),
			)
		}
	}

	// logger.Default() is nil until the host process registers one
	// (gost's main does so at startup). A caller that never called
	// SetDefault must not panic here (R9-B-01): fall back to a
	// no-op logger. The logger is built before the rule loop so a
	// skipped entry can be named (D-LANE-NEW-01).
	log := logger.Default()
	if log == nil {
		log = xlogger.Nop()
	}
	log = log.WithFields(map[string]any{
		"kind":    "ingress",
		"ingress": cfg.Name,
	})

	var rules []*ingress.Rule
	for i, rule := range cfg.Rules {
		if rule == nil {
			// D-LANE-NEW-01: a null rule entry (on-disk JSON null
			// read back as a nil *IngressRuleConfig)
			// dereferenced rule.Hostname below and panicked
			// cold-start LoadLenient. StripNilConfigItems now
			// strips nested nils too and heals the persisted
			// file, so a null inside ingresses[].rules[] no
			// longer reaches here from disk; this guard is
			// defence in depth for a config built in memory,
			// bypassing the heal. Skip loudly, naming the index
			// and the ingress name, like the D42-01 nil hop.
			log.Warnf("skipping nil ingress rule entry at index %d in ingress %q (persisted null entry); ingress keeps the remaining rules", i, cfg.Name)
			continue
		}
		if rule.Hostname == "" || rule.Endpoint == "" {
			// D-LANE-NEW-02: an empty entry was silently
			// dropped; name it so an admin can see the entry
			// was dropped instead of assuming the rule table
			// is intact.
			log.Warnf("skipping empty ingress rule entry at index %d in ingress %q (empty hostname or endpoint); ingress keeps the remaining rules", i, cfg.Name)
			continue
		}

		rules = append(rules, &ingress.Rule{
			Hostname: rule.Hostname,
			Endpoint: rule.Endpoint,
		})
	}

	opts := []xingress.Option{
		xingress.RulesOption(rules),
		xingress.ReloadPeriodOption(cfg.Reload),
		xingress.LoggerOption(log),
	}
	if cfg.File != nil && cfg.File.Path != "" {
		opts = append(opts, xingress.FileLoaderOption(loader.FileLoader(cfg.File.Path)))
	}
	if cfg.Redis != nil && cfg.Redis.Addr != "" {
		switch cfg.Redis.Type {
		case "set": // redis set
			opts = append(opts, xingress.RedisLoaderOption(loader.RedisSetLoader(
				cfg.Redis.Addr,
				loader.DBRedisLoaderOption(cfg.Redis.DB),
				loader.UsernameRedisLoaderOption(cfg.Redis.Username),
				loader.PasswordRedisLoaderOption(cfg.Redis.Password),
				loader.KeyRedisLoaderOption(cfg.Redis.Key),
			)))
		default: // redis hash
			opts = append(opts, xingress.RedisLoaderOption(loader.RedisHashLoader(
				cfg.Redis.Addr,
				loader.DBRedisLoaderOption(cfg.Redis.DB),
				loader.UsernameRedisLoaderOption(cfg.Redis.Username),
				loader.PasswordRedisLoaderOption(cfg.Redis.Password),
				loader.KeyRedisLoaderOption(cfg.Redis.Key),
			)))
		}
	}
	if cfg.HTTP != nil && cfg.HTTP.URL != "" {
		opts = append(opts, xingress.HTTPLoaderOption(loader.HTTPLoader(
			cfg.HTTP.URL,
			loader.TimeoutHTTPLoaderOption(cfg.HTTP.Timeout),
		)))
	}
	return xingress.NewIngress(opts...)
}
