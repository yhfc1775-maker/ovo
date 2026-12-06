package config

import (
	"fmt"
	"sort"
	"strings"
)

// D-NEW-07: reference scans for delete-time refusal. A chain or limiter
// is only a registry entry plus a config entry — but services capture
// the object at parse time (the service router holds a chain, the
// listener/handler hold a limiter), so unregistering the name while a
// service still references it leaves the running service either
// enforcing a deleted limiter or failing every dial. Deleting must
// therefore refuse while any service (running or paused — both are in
// the config, and a paused service breaks on resume) still names the
// object. The scan is purely over the config: that is the superset
// for every panel-managed service, because a running service was
// parsed from a config entry. (Inspecting a running service's router
// cannot work instead: the router holds a name-resolving wrapper,
// not the chain object itself.)
//
// The scanners return sorted, de-duplicated referrer names so the
// refusal receipt can name them.

// ServicesReferencingChain returns the names of the services whose
// listener or handler (single chain or chain group) names the chain.
func (c *Config) ServicesReferencingChain(name string) []string {
	if c == nil || strings.TrimSpace(name) == "" {
		return nil
	}
	name = strings.TrimSpace(name)
	seen := map[string]bool{}
	var out []string
	add := func(svcName string) {
		svcName = strings.TrimSpace(svcName)
		if svcName == "" || seen[svcName] {
			return
		}
		seen[svcName] = true
		out = append(out, svcName)
	}
	for _, sc := range c.Services {
		if sc == nil {
			continue
		}
		if sc.Listener != nil {
			if strings.TrimSpace(sc.Listener.Chain) == name || chainGroupRefers(sc.Listener.ChainGroup, name) {
				add(sc.Name)
				continue
			}
		}
		if sc.Handler != nil {
			if strings.TrimSpace(sc.Handler.Chain) == name || chainGroupRefers(sc.Handler.ChainGroup, name) {
				add(sc.Name)
			}
		}
	}
	sort.Strings(out)
	return out
}

func chainGroupRefers(group *ChainGroupConfig, name string) bool {
	if group == nil {
		return false
	}
	for _, s := range group.Chains {
		if strings.TrimSpace(s) == name {
			return true
		}
	}
	return false
}

// ResolversReferencingChain returns the names of the resolvers whose
// nameservers dial through the chain. A resolver holds the same
// name-resolving wrapper as a service router, so deleting its chain
// breaks name resolution the same way.
func (c *Config) ResolversReferencingChain(name string) []string {
	if c == nil || strings.TrimSpace(name) == "" {
		return nil
	}
	name = strings.TrimSpace(name)
	seen := map[string]bool{}
	var out []string
	for _, rc := range c.Resolvers {
		if rc == nil {
			continue
		}
		for _, ns := range rc.Nameservers {
			if ns != nil && strings.TrimSpace(ns.Chain) == name {
				if !seen[rc.Name] {
					seen[rc.Name] = true
					out = append(out, rc.Name)
				}
				break
			}
		}
	}
	sort.Strings(out)
	return out
}

// ServicesReferencingTrafficLimiter returns the names of the services
// whose listener traffic limiter (comma-separated list, same split as
// the service parser) or handler limiter names the limiter.
func (c *Config) ServicesReferencingTrafficLimiter(name string) []string {
	if c == nil || strings.TrimSpace(name) == "" {
		return nil
	}
	name = strings.TrimSpace(name)
	seen := map[string]bool{}
	var out []string
	add := func(svcName string) {
		svcName = strings.TrimSpace(svcName)
		if svcName == "" || seen[svcName] {
			return
		}
		seen[svcName] = true
		out = append(out, svcName)
	}
	for _, sc := range c.Services {
		if sc == nil {
			continue
		}
		for _, part := range splitLimiterRefs(sc.Limiter) {
			if part == name {
				add(sc.Name)
				break
			}
		}
		if sc.Handler != nil && strings.TrimSpace(sc.Handler.Limiter) == name {
			add(sc.Name)
		}
	}
	sort.Strings(out)
	return out
}

// ServicesReferencingConnLimiter returns the names of the services
// whose connection limiter (comma-separated list) names the limiter.
func (c *Config) ServicesReferencingConnLimiter(name string) []string {
	if c == nil || strings.TrimSpace(name) == "" {
		return nil
	}
	name = strings.TrimSpace(name)
	seen := map[string]bool{}
	var out []string
	for _, sc := range c.Services {
		if sc == nil {
			continue
		}
		for _, part := range splitLimiterRefs(sc.CLimiter) {
			if part == name {
				if !seen[sc.Name] {
					seen[sc.Name] = true
					out = append(out, sc.Name)
				}
				break
			}
		}
	}
	sort.Strings(out)
	return out
}

// ChainsReferencingHop returns the names of the chains whose hop list
// references the hop by name.
//
// D41-06: reference form only — an inline hop entry (nodes or plugin
// present) defines its own hop under that name and does not reference
// the registry hop, even though it carries the same Name field. The
// branch condition mirrors ParseChain (parsing/chain): nodes or
// plugin present means definition, otherwise reference.
func (c *Config) ChainsReferencingHop(name string) []string {
	if c == nil || strings.TrimSpace(name) == "" {
		return nil
	}
	name = strings.TrimSpace(name)
	seen := map[string]bool{}
	var out []string
	for _, cc := range c.Chains {
		if cc == nil {
			continue
		}
		for _, hc := range cc.Hops {
			if hc == nil {
				continue
			}
			if hc.Nodes == nil && hc.Plugin == nil && strings.TrimSpace(hc.Name) == name {
				if !seen[cc.Name] {
					seen[cc.Name] = true
					out = append(out, cc.Name)
				}
				break
			}
		}
	}
	sort.Strings(out)
	return out
}

// ServicesReferencingRateLimiter returns the names of the services
// whose rate limiter names the limiter. (R1-C, C-R1-01: the handler
// rate limiter has no inline spec form, so every name is a
// reference.)
func (c *Config) ServicesReferencingRateLimiter(name string) []string {
	if c == nil || strings.TrimSpace(name) == "" {
		return nil
	}
	name = strings.TrimSpace(name)
	seen := map[string]bool{}
	var out []string
	for _, sc := range c.Services {
		if sc == nil {
			continue
		}
		if strings.TrimSpace(sc.RLimiter) == name {
			if !seen[sc.Name] {
				seen[sc.Name] = true
				out = append(out, sc.Name)
			}
		}
	}
	sort.Strings(out)
	return out
}

// ServicesReferencingForwarderHop returns the names of the services
// whose forwarder names the hop. The name resolution mirrors
// parseForwarder (parsing/service): Hop wins, Name is the deprecated
// fallback; both empty means an inline forwarder that defines its
// own hop and does not reference the registry hop. (R1-C, C-R1-02.)
func (c *Config) ServicesReferencingForwarderHop(name string) []string {
	if c == nil || strings.TrimSpace(name) == "" {
		return nil
	}
	name = strings.TrimSpace(name)
	seen := map[string]bool{}
	var out []string
	for _, sc := range c.Services {
		if sc == nil || sc.Forwarder == nil {
			continue
		}
		hopName := strings.TrimSpace(sc.Forwarder.Hop)
		if hopName == "" {
			hopName = strings.TrimSpace(sc.Forwarder.Name)
		}
		if hopName == name {
			if !seen[sc.Name] {
				seen[sc.Name] = true
				out = append(out, sc.Name)
			}
		}
	}
	sort.Strings(out)
	return out
}

// HopsReferencingResolver returns the names of the top-level hops
// whose own Resolver or any node Resolver names the resolver.
// (R1-C, C-R1-03: ParseHop copies a hop-level Resolver into nodes
// that lack one, so the hop-level field is an effective reference.)
func (c *Config) HopsReferencingResolver(name string) []string {
	if c == nil || strings.TrimSpace(name) == "" {
		return nil
	}
	name = strings.TrimSpace(name)
	seen := map[string]bool{}
	var out []string
	for _, hc := range c.Hops {
		if hc == nil {
			continue
		}
		if strings.TrimSpace(hc.Resolver) == name || hopNodesReferResolver(hc.Nodes, name) {
			if !seen[hc.Name] {
				seen[hc.Name] = true
				out = append(out, hc.Name)
			}
		}
	}
	sort.Strings(out)
	return out
}

// ChainsReferencingResolver returns the names of the chains whose
// inline hop entries carry the resolver on the hop itself or on one
// of its nodes. A reference-form hop entry's Resolver is ignored by
// ParseChain (only Name is used), so it does not count; the hop it
// names is covered by HopsReferencingResolver instead. (R1-C,
// C-R1-03.)
func (c *Config) ChainsReferencingResolver(name string) []string {
	if c == nil || strings.TrimSpace(name) == "" {
		return nil
	}
	name = strings.TrimSpace(name)
	seen := map[string]bool{}
	var out []string
	for _, cc := range c.Chains {
		if cc == nil {
			continue
		}
		for _, hc := range cc.Hops {
			if hc == nil {
				continue
			}
			if hc.Nodes == nil && hc.Plugin == nil {
				continue
			}
			if strings.TrimSpace(hc.Resolver) == name || hopNodesReferResolver(hc.Nodes, name) {
				if !seen[cc.Name] {
					seen[cc.Name] = true
					out = append(out, cc.Name)
				}
				break
			}
		}
	}
	sort.Strings(out)
	return out
}

// hopNodesReferResolver reports whether any node in the list names
// the resolver.
func hopNodesReferResolver(nodes []*NodeConfig, name string) bool {
	for _, n := range nodes {
		if n != nil && strings.TrimSpace(n.Resolver) == name {
			return true
		}
	}
	return false
}

// ServicesReferencingResolver returns the names of the services whose
// resolver names the resolver. (D41-06.)
func (c *Config) ServicesReferencingResolver(name string) []string {
	if c == nil || strings.TrimSpace(name) == "" {
		return nil
	}
	name = strings.TrimSpace(name)
	seen := map[string]bool{}
	var out []string
	for _, sc := range c.Services {
		if sc == nil {
			continue
		}
		if strings.TrimSpace(sc.Resolver) == name {
			if !seen[sc.Name] {
				seen[sc.Name] = true
				out = append(out, sc.Name)
			}
		}
	}
	sort.Strings(out)
	return out
}

// ServicesReferencingHosts returns the names of the services whose
// hosts mapper names the hosts entry. (D41-06.)
func (c *Config) ServicesReferencingHosts(name string) []string {
	if c == nil || strings.TrimSpace(name) == "" {
		return nil
	}
	name = strings.TrimSpace(name)
	seen := map[string]bool{}
	var out []string
	for _, sc := range c.Services {
		if sc == nil {
			continue
		}
		if strings.TrimSpace(sc.Hosts) == name {
			if !seen[sc.Name] {
				seen[sc.Name] = true
				out = append(out, sc.Name)
			}
		}
	}
	sort.Strings(out)
	return out
}

// splitLimiterRefs splits a comma-separated limiter reference list
// the same way the service parser does (parsing/service
// splitLimiterNames): empty parts are dropped, the rest trimmed.
func splitLimiterRefs(names string) []string {
	var out []string
	for _, part := range strings.Split(names, ",") {
		if part = strings.TrimSpace(part); part != "" {
			out = append(out, part)
		}
	}
	return out
}

// ChainDeleteRefusal returns nil when nothing references the chain,
// otherwise an error naming every referrer. Callers refuse the
// delete with this error so the receipt says which services must go
// first instead of claiming a delete that silently breaks them.
func (c *Config) ChainDeleteRefusal(name string) error {
	services := c.ServicesReferencingChain(name)
	resolvers := c.ResolversReferencingChain(name)
	if len(services) == 0 && len(resolvers) == 0 {
		return nil
	}
	msg := fmt.Sprintf("chain %q is still in use", name)
	if len(services) > 0 {
		msg += fmt.Sprintf(" by service(s): %s", strings.Join(services, ", "))
	}
	if len(resolvers) > 0 {
		msg += fmt.Sprintf(" by resolver(s): %s", strings.Join(resolvers, ", "))
	}
	msg += "; delete the referencing service(s)/resolver(s) first"
	return fmt.Errorf("%s", msg)
}

// TrafficLimiterDeleteRefusal is ChainDeleteRefusal for traffic limiters.
func (c *Config) TrafficLimiterDeleteRefusal(name string) error {
	services := c.ServicesReferencingTrafficLimiter(name)
	if len(services) == 0 {
		return nil
	}
	return fmt.Errorf("limiter %q is still in use by service(s): %s; delete the service(s) first", name, strings.Join(services, ", "))
}

// ConnLimiterDeleteRefusal is ChainDeleteRefusal for conn limiters.
func (c *Config) ConnLimiterDeleteRefusal(name string) error {
	services := c.ServicesReferencingConnLimiter(name)
	if len(services) == 0 {
		return nil
	}
	return fmt.Errorf("conn limiter %q is still in use by service(s): %s; delete the service(s) first", name, strings.Join(services, ", "))
}

// RateLimiterDeleteRefusal is ChainDeleteRefusal for rate limiters.
// (R1-C, C-R1-01.)
func (c *Config) RateLimiterDeleteRefusal(name string) error {
	services := c.ServicesReferencingRateLimiter(name)
	if len(services) == 0 {
		return nil
	}
	return fmt.Errorf("rate limiter %q is still in use by service(s): %s; delete the service(s) first", name, strings.Join(services, ", "))
}

// HopDeleteRefusal is ChainDeleteRefusal for hops: refuse while any
// chain still references the hop by name, or any service still
// forwards through it. (D41-06; R1-C, C-R1-02 adds the forwarder
// services.)
func (c *Config) HopDeleteRefusal(name string) error {
	chains := c.ChainsReferencingHop(name)
	services := c.ServicesReferencingForwarderHop(name)
	if len(chains) == 0 && len(services) == 0 {
		return nil
	}
	msg := fmt.Sprintf("hop %q is still in use", name)
	if len(chains) > 0 {
		msg += fmt.Sprintf(" by chain(s): %s", strings.Join(chains, ", "))
	}
	if len(services) > 0 {
		msg += fmt.Sprintf(" by service(s): %s", strings.Join(services, ", "))
	}
	msg += "; delete the referencing chain(s)/service(s) first"
	return fmt.Errorf("%s", msg)
}

// ResolverDeleteRefusal is ChainDeleteRefusal for resolvers: refuse
// while any service still names the resolver, or any hop or chain
// still resolves through it. (D41-06; R1-C, C-R1-03 adds the hop and
// chain referrers.)
func (c *Config) ResolverDeleteRefusal(name string) error {
	services := c.ServicesReferencingResolver(name)
	hops := c.HopsReferencingResolver(name)
	chains := c.ChainsReferencingResolver(name)
	if len(services) == 0 && len(hops) == 0 && len(chains) == 0 {
		return nil
	}
	msg := fmt.Sprintf("resolver %q is still in use", name)
	if len(services) > 0 {
		msg += fmt.Sprintf(" by service(s): %s", strings.Join(services, ", "))
	}
	if len(hops) > 0 {
		msg += fmt.Sprintf(" by hop(s): %s", strings.Join(hops, ", "))
	}
	if len(chains) > 0 {
		msg += fmt.Sprintf(" by chain(s): %s", strings.Join(chains, ", "))
	}
	msg += "; delete the referencing service(s)/hop(s)/chain(s) first"
	return fmt.Errorf("%s", msg)
}

// HostsDeleteRefusal is ChainDeleteRefusal for hosts mappings: refuse
// while any service still names the hosts entry. (D41-06.)
func (c *Config) HostsDeleteRefusal(name string) error {
	services := c.ServicesReferencingHosts(name)
	if len(services) == 0 {
		return nil
	}
	return fmt.Errorf("hosts %q is still in use by service(s): %s; delete the service(s) first", name, strings.Join(services, ", "))
}
