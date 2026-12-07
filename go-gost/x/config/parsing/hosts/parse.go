package hosts

import (
	"crypto/tls"
	"net"
	"strings"

	"github.com/go-gost/core/hosts"
	"github.com/go-gost/core/logger"
	"github.com/go-gost/x/config"
	xhosts "github.com/go-gost/x/hosts"
	hosts_plugin "github.com/go-gost/x/hosts/plugin"
	"github.com/go-gost/x/internal/loader"
	"github.com/go-gost/x/internal/plugin"
	xlogger "github.com/go-gost/x/logger"
)

func ParseHostMapper(cfg *config.HostsConfig) hosts.HostMapper {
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
			return hosts_plugin.NewHTTPPlugin(
				cfg.Name, cfg.Plugin.Addr,
				plugin.TLSConfigOption(tlsCfg),
				plugin.TimeoutOption(cfg.Plugin.Timeout),
			)
		default:
			return hosts_plugin.NewGRPCPlugin(
				cfg.Name, cfg.Plugin.Addr,
				plugin.TokenOption(cfg.Plugin.Token),
				plugin.TLSConfigOption(tlsCfg),
			)
		}
	}

	// logger.Default() is nil until the host process registers one
	// (gost's main does so at startup). A caller that never called
	// SetDefault must not panic here (R9-B-01): fall back to a
	// no-op logger. The logger is built before the mapping loop so
	// a skipped entry can be named (D-LANE-NEW-01).
	log := logger.Default()
	if log == nil {
		log = xlogger.Nop()
	}
	log = log.WithFields(map[string]any{
		"kind":  "hosts",
		"hosts": cfg.Name,
	})

	var mappings []xhosts.Mapping
	for i, mapping := range cfg.Mappings {
		if mapping == nil {
			// D-LANE-NEW-01: a null mapping entry (on-disk JSON
			// null read back as a nil *HostMappingConfig)
			// dereferenced mapping.IP below and panicked
			// cold-start LoadLenient. StripNilConfigItems now
			// strips nested nils too and heals the persisted
			// file, so a null inside hosts[].mappings[] no longer
			// reaches here from disk; this guard is defence in
			// depth for a config built in memory, bypassing the
			// heal. Skip loudly, naming the index and the hosts
			// name, like the D42-01 nil hop.
			log.Warnf("skipping nil hosts mapping entry at index %d in hosts %q (persisted null entry); hosts keeps the remaining mappings", i, cfg.Name)
			continue
		}
		if mapping.IP == "" || mapping.Hostname == "" {
			// D-LANE-NEW-02: an empty entry was silently
			// dropped; name it so an admin can see the entry
			// was dropped instead of assuming the mapping
			// table is intact.
			log.Warnf("skipping empty hosts mapping entry at index %d in hosts %q (empty IP or hostname); hosts keeps the remaining mappings", i, cfg.Name)
			continue
		}

		ip := net.ParseIP(mapping.IP)
		if ip == nil {
			// D-LANE-NEW-02: an unparseable IP was silently
			// dropped; name it.
			log.Warnf("skipping hosts mapping entry at index %d in hosts %q (invalid IP %q for hostname %q); hosts keeps the remaining mappings", i, cfg.Name, mapping.IP, mapping.Hostname)
			continue
		}
		mappings = append(mappings, xhosts.Mapping{
			Hostname: mapping.Hostname,
			IP:       ip,
		})
	}

	opts := []xhosts.Option{
		xhosts.MappingsOption(mappings),
		xhosts.ReloadPeriodOption(cfg.Reload),
		xhosts.LoggerOption(log),
	}
	if cfg.File != nil && cfg.File.Path != "" {
		opts = append(opts, xhosts.FileLoaderOption(loader.FileLoader(cfg.File.Path)))
	}
	if cfg.Redis != nil && cfg.Redis.Addr != "" {
		switch cfg.Redis.Type {
		case "list": // redis list
			opts = append(opts, xhosts.RedisLoaderOption(loader.RedisListLoader(
				cfg.Redis.Addr,
				loader.DBRedisLoaderOption(cfg.Redis.DB),
				loader.UsernameRedisLoaderOption(cfg.Redis.Username),
				loader.PasswordRedisLoaderOption(cfg.Redis.Password),
				loader.KeyRedisLoaderOption(cfg.Redis.Key),
			)))
		default: // redis set
			opts = append(opts, xhosts.RedisLoaderOption(loader.RedisSetLoader(
				cfg.Redis.Addr,
				loader.DBRedisLoaderOption(cfg.Redis.DB),
				loader.UsernameRedisLoaderOption(cfg.Redis.Username),
				loader.PasswordRedisLoaderOption(cfg.Redis.Password),
				loader.KeyRedisLoaderOption(cfg.Redis.Key),
			)))
		}
	}
	if cfg.HTTP != nil && cfg.HTTP.URL != "" {
		opts = append(opts, xhosts.HTTPLoaderOption(loader.HTTPLoader(
			cfg.HTTP.URL,
			loader.TimeoutHTTPLoaderOption(cfg.HTTP.Timeout),
		)))
	}
	return xhosts.NewHostMapper(opts...)
}
