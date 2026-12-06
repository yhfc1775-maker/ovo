// R4-P3-03: a resolver whose nameservers are all nil must not be
// built as an empty resolver and registered as healthy — its
// Resolve returns (nil, nil) while every lookup silently fails.
// ParseResolver must refuse with a named *NoUsableNameserverError
// instead (same fail-closed shape as ChainNotFoundError, C-R1-04).
// The boundary is deliberate: a resolver with no nameservers
// configured at all (empty list) keeps the existing behaviour and
// still builds; only "entries were configured but none survived
// the P2-2 nil skip" fails.
package resolver

import (
	"encoding/json"
	"errors"
	"testing"

	"github.com/go-gost/x/config"
)

func TestR4P303ParseResolverAllNilJSONNull(t *testing.T) {
	// The exact on-disk trigger: a nameservers array of JSON
	// nulls, as a hand-edited or old-version gost.json may hold.
	raw := `{"name":"r4p3-03-json","nameservers":[null,null]}`
	var cfg config.ResolverConfig
	if err := json.Unmarshal([]byte(raw), &cfg); err != nil {
		t.Fatalf("unmarshal resolver config with JSON null nameservers: %v", err)
	}
	r, err := ParseResolver(&cfg)
	if r != nil {
		t.Fatalf("ParseResolver with all-null nameservers returned a resolver; want none: %v", r)
	}
	if err == nil {
		t.Fatal("ParseResolver with all-null nameservers returned nil error; want *NoUsableNameserverError")
	}
	var noUsable *NoUsableNameserverError
	if !errors.As(err, &noUsable) {
		t.Fatalf("expected *NoUsableNameserverError, got %T %v", err, err)
	}
	if noUsable.Resolver != "r4p3-03-json" || noUsable.Entries != 2 {
		t.Fatalf("expected error naming resolver r4p3-03-json with 2 entries, got %+v", noUsable)
	}
}

func TestR4P303ParseResolverSingleNilNameserver(t *testing.T) {
	cfg := &config.ResolverConfig{
		Name:        "r4p3-03-single-nil",
		Nameservers: []*config.NameserverConfig{nil},
	}
	r, err := ParseResolver(cfg)
	if r != nil {
		t.Fatalf("ParseResolver with a single nil nameserver returned a resolver; want none: %v", r)
	}
	var noUsable *NoUsableNameserverError
	if !errors.As(err, &noUsable) {
		t.Fatalf("expected *NoUsableNameserverError, got %T %v", err, err)
	}
	if noUsable.Resolver != "r4p3-03-single-nil" || noUsable.Entries != 1 {
		t.Fatalf("expected error naming resolver r4p3-03-single-nil with 1 entry, got %+v", noUsable)
	}
}

func TestR4P303ParseResolverEmptyNameserverListStillBuilds(t *testing.T) {
	// Boundary: no nameservers configured at all (empty list) is
	// the existing behaviour and must NOT fail — only "configured
	// but none usable" is refused.
	for _, nameservers := range [][]*config.NameserverConfig{nil, {}} {
		cfg := &config.ResolverConfig{
			Name:        "r4p3-03-empty",
			Nameservers: nameservers,
		}
		r, err := ParseResolver(cfg)
		if err != nil {
			t.Fatalf("ParseResolver with an empty nameserver list returned error: %v", err)
		}
		if r == nil {
			t.Fatal("ParseResolver with an empty nameserver list returned nil resolver")
		}
	}
}
