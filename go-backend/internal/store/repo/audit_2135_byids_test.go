package repo

import (
	"testing"

	"go-backend/internal/store/model"
)

// AUD-13/AUD-14 (2.1.35 audit): getMyInbounds and inboundList used to read
// the whole node_inbound / node_inbound_relay / node_kernel tables and
// filter in memory. The batch-by-IDs methods must return exactly the
// requested rows (and nothing else).
func TestAudit2135BatchFetchByIDs(t *testing.T) {
	r := openCascadeRepo(t, "audit2135-byids.db")

	// Seed two kernels, two inbounds (one per kernel), one relay on the
	// first inbound.
	var k1, k2 model.NodeKernel
	k1.NodeID, k1.KernelType, k1.Status = 11, "xray", "running"
	k2.NodeID, k2.KernelType, k2.Status = 12, "sing-box", "running"
	if err := r.DB().Create(&k1).Error; err != nil {
		t.Fatal(err)
	}
	if err := r.DB().Create(&k2).Error; err != nil {
		t.Fatal(err)
	}
	in1 := model.NodeInbound{KernelID: k1.ID, NodeID: 11, Name: "in-1", Protocol: "vless", Port: 443, Enabled: 1, CreatedTime: 1, UpdatedTime: 1}
	in2 := model.NodeInbound{KernelID: k2.ID, NodeID: 12, Name: "in-2", Protocol: "vmess", Port: 8443, Enabled: 1, CreatedTime: 1, UpdatedTime: 1}
	if err := r.DB().Create(&in1).Error; err != nil {
		t.Fatal(err)
	}
	if err := r.DB().Create(&in2).Error; err != nil {
		t.Fatal(err)
	}
	rel := model.NodeInboundRelay{InboundID: in1.ID, ForwardID: 0, Name: "rel-1"}
	if err := r.DB().Create(&rel).Error; err != nil {
		t.Fatal(err)
	}

	kernels, err := r.ListNodeKernelsByIDs([]int64{k2.ID})
	if err != nil {
		t.Fatal(err)
	}
	if len(kernels) != 1 || kernels[k2.ID] == nil || kernels[k2.ID].KernelType != "sing-box" {
		t.Fatalf("ListNodeKernelsByIDs returned %+v", kernels)
	}

	inbounds, err := r.ListNodeInboundsByIDs([]int64{in1.ID})
	if err != nil {
		t.Fatal(err)
	}
	if len(inbounds) != 1 || inbounds[in1.ID] == nil || inbounds[in1.ID].Name != "in-1" {
		t.Fatalf("ListNodeInboundsByIDs returned %+v", inbounds)
	}

	// ListNodeInboundRelaysByIDs is keyed by relay ID (AUD-13).
	relByID, err := r.ListNodeInboundRelaysByIDs([]int64{rel.ID})
	if err != nil {
		t.Fatal(err)
	}
	if len(relByID) != 1 || relByID[rel.ID] == nil || relByID[rel.ID].InboundID != in1.ID {
		t.Fatalf("ListNodeInboundRelaysByIDs returned %+v", relByID)
	}
	// ListInboundRelaysByInboundIDs returns the relay views for an
	// inbound (AUD-14).
	relays, err := r.ListInboundRelaysByInboundIDs([]int64{in2.ID})
	if err != nil {
		t.Fatal(err)
	}
	if len(relays) != 0 {
		t.Fatalf("ListInboundRelaysByInboundIDs for an inbound with no relay returned %+v", relays)
	}
	relays, err = r.ListInboundRelaysByInboundIDs([]int64{in1.ID})
	if err != nil {
		t.Fatal(err)
	}
	if len(relays) != 1 || relays[0].InboundID != in1.ID {
		t.Fatalf("ListInboundRelaysByInboundIDs returned %+v", relays)
	}

	// Empty ID set returns empty without a query error.
	if got, err := r.ListNodeInboundsByIDs(nil); err != nil || len(got) != 0 {
		t.Fatalf("empty IDs: got %+v err %v", got, err)
	}
}
