package chain

import (
	"fmt"
	"strings"

	"github.com/go-gost/core/chain"
	"github.com/go-gost/core/hop"
	"github.com/go-gost/core/logger"
	"github.com/go-gost/core/metadata"
	xchain "github.com/go-gost/x/chain"
	"github.com/go-gost/x/config"
	hop_parser "github.com/go-gost/x/config/parsing/hop"
	mdx "github.com/go-gost/x/metadata"
	"github.com/go-gost/x/registry"
)

// HopNotFoundError is returned by ParseChain when a chain references a
// hop (by name, no inline nodes) that is not registered. ParseService
// reuses it for a service forwarder that references a missing hop.
//
// D41-05: same shape as ChainNotFoundError (D-NEW-07) in
// parsing/service. The registry's Get returns a lazy wrapper that is
// never nil for a non-empty name, so without this check a missing hop
// only surfaced later as a nil Select on every dial, with the chain
// left in place but unable to route. Failing here makes the chain
// fail to parse (and the loader skip it loudly) instead of silently
// degrading. An inline hop (nodes or plugin present) is a definition,
// not a reference, and is unaffected.
//
// Kind names the referencing shape so the message says what actually
// failed: "chain" (ParseChain) or "forwarder" (parseForwarder). Empty
// means "chain", the original wording.
type HopNotFoundError struct {
	Hop  string
	Kind string
}

func (e *HopNotFoundError) Error() string {
	// B-R2-01: the forwarder path reuses this type, but the old
	// message always said "chain", misleading anyone reading the
	// log into thinking a chain was broken when it was a service
	// forwarder that could not find its hop.
	if e.Kind == "forwarder" {
		return fmt.Sprintf("hop %q not found (deleted or never created); refusing to build the forwarder without its hop", e.Hop)
	}
	return fmt.Sprintf("hop %q not found (deleted or never created); refusing to build the chain without its hop", e.Hop)
}

func ParseChain(cfg *config.ChainConfig, log logger.Logger) (chain.Chainer, error) {
	if cfg == nil {
		return nil, nil
	}

	chainLogger := log.WithFields(map[string]any{
		"kind":  "chain",
		"chain": cfg.Name,
	})

	var md metadata.Metadata
	if cfg.Metadata != nil {
		md = mdx.NewMetadata(cfg.Metadata)
	}

	c := xchain.NewChain(cfg.Name,
		xchain.MetadataChainOption(md),
		xchain.LoggerChainOption(chainLogger),
	)
	ownedByCaller := false
	defer func() {
		if !ownedByCaller {
			_ = c.Close()
		}
	}()

	for i, ch := range cfg.Hops {
		if ch == nil {
			// D42-01: a null hop entry (on-disk JSON null read back
			// as a nil *HopConfig) is skipped loudly, never a bare
			// error. StripNilConfigItems now strips nested nils
			// too and heals the persisted file, so a null inside
			// chains[].hops[] no longer reaches here from disk;
			// this guard is defence in depth for a config built
			// in memory, bypassing the heal. (Before the heal,
			// the bare error failed the whole Load, Fatal-looping
			// the agent on every boot with the panel unreachable
			// and all forwarding stopped.) Same skip-loudly shape
			// as P2-2 (nil nameserver).
			chainLogger.Warnf("skipping nil hop entry at index %d in chain %q (persisted null entry); chain keeps the remaining hops", i, cfg.Name)
			continue
		}
		var hop hop.Hop
		var err error
		owned := false

		if ch.Nodes != nil || ch.Plugin != nil {
			if hop, err = hop_parser.ParseHop(ch, log); err != nil {
				return nil, err
			}
			owned = true
		} else {
			// D41-05: a reference to a hop that is not registered
			// is an error, not a lazy wrapper whose Select returns
			// nil (see HopNotFoundError).
			// B2-NEW-06: an empty hop entry ({} or {"name": ""} in
			// chains[].hops[]) carries no routable information, so
			// it is skipped like the nil hop above (D42-01) — but
			// loudly, with the same Warn naming the hop index and
			// the chain name, so an admin can see the entry was
			// dropped instead of assuming the hop table is intact.
			if strings.TrimSpace(ch.Name) == "" {
				chainLogger.Warnf("skipping empty hop entry at index %d in chain %q (no name, nodes or plugin); chain keeps the remaining hops", i, cfg.Name)
				continue
			}
			if !registry.HopRegistry().IsRegistered(ch.Name) {
				return nil, &HopNotFoundError{Hop: ch.Name, Kind: "chain"}
			}
			hop = registry.HopRegistry().Get(ch.Name)
		}
		if hop != nil {
			c.AddHop(hop, owned)
		}
	}

	ownedByCaller = true
	return c, nil
}
