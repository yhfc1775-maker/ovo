package net

import (
	"context"
	"errors"
	"fmt"
	"net"

	"github.com/go-gost/core/hosts"
	"github.com/go-gost/core/logger"
	"github.com/go-gost/core/resolver"
	ctxvalue "github.com/go-gost/x/ctx"
)

func Resolve(ctx context.Context, network, addr string, r resolver.Resolver, hosts hosts.HostMapper, log logger.Logger) (string, error) {
	if addr == "" {
		return addr, nil
	}

	host, port, _ := net.SplitHostPort(addr)
	if host == "" {
		return addr, nil
	}

	if log == nil {
		log = logger.Default()
	}
	log = log.WithFields(map[string]any{
		"sid": ctxvalue.SidFromContext(ctx),
	})

	if hosts != nil {
		if ips, _ := hosts.Lookup(ctx, network, host); len(ips) > 0 {
			log.Debugf("hit host mapper: %s -> %s", host, ips)
			return net.JoinHostPort(ips[0].String(), port), nil
		}
	}

	if ip := net.ParseIP(host); ip != nil {
		// R4-P3-02: an IP literal needs no DNS resolution. Return it
		// untouched without consulting the resolver, so a dead
		// (unregistered) resolver on a hop does not block dialing a
		// node addressed by IP literal. Hosts mapping above still
		// wins for literals that are explicitly mapped.
		return addr, nil
	}

	if r != nil {
		ips, err := r.Resolve(ctx, network, host)
		if err != nil {
			if errors.Is(err, resolver.ErrInvalid) {
				// P2-1: the resolver was configured but is gone
				// (unregistered after the hop/chain holding this
				// wrapper was built). Fail closed: returning the
				// unresolved hostname would let the dialer fall
				// back to system DNS, silently bypassing the
				// configured resolver. A nil resolver (r == nil)
				// is still the legitimate direct case and keeps
				// returning addr untouched below.
				return "", fmt.Errorf("resolver: configured resolver is no longer available: %w", resolver.ErrInvalid)
			}
			log.Error(err)
		}
		if len(ips) == 0 {
			return "", fmt.Errorf("resolver: domain %s does not exist", host)
		}
		return net.JoinHostPort(ips[0].String(), port), nil
	}
	return addr, nil
}
