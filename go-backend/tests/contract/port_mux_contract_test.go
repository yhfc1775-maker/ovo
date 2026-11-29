package contract_test

import (
	"os"
	"testing"

	"go-backend/internal/kernel"
	"go-backend/internal/store/model"
	"go-backend/internal/store/repo"
)

func TestPortMuxStorageDialects(t *testing.T) {
	for _, dialect := range []string{"sqlite", "postgres"} {
		t.Run(dialect, func(t *testing.T) {
			var r *repo.Repository
			if dialect == "postgres" {
				r = openCounterContractRepo(t)
			} else {
				var err error
				r, err = repo.Open(t.TempDir() + "/mux.db")
				if err != nil {
					t.Fatal(err)
				}
				t.Cleanup(func() { r.Close() })
			}
			const nodeID int64 = 81
			k := &model.NodeKernel{NodeID: nodeID, KernelType: kernel.TypeXray, Version: "26.10.21"}
			if err := r.CreateNodeKernel(k); err != nil {
				t.Fatal(err)
			}
			row := &model.NodeInbound{KernelID: k.ID, NodeID: nodeID, Name: "proxy", Protocol: kernel.ProtocolVLESS, Port: 443}
			if err := r.CreateNodeInbound(row); err != nil {
				t.Fatal(err)
			}
			other := &model.NodeInbound{KernelID: k.ID, NodeID: nodeID + 1, Name: "other node", Protocol: kernel.ProtocolVLESS, Port: 8443}
			if err := r.CreateNodeInbound(other); err != nil {
				t.Fatal(err)
			}
			// Emulate the old installation and exercise the real startup upgrade.
			if err := r.DB().Exec("DROP INDEX idx_node_inbound_node_port").Error; err != nil {
				t.Fatal(err)
			}
			if err := r.DB().Exec("CREATE UNIQUE INDEX idx_node_inbound_node_port ON node_inbound (node_id, port) WHERE kernel_id > 0").Error; err != nil {
				t.Fatal(err)
			}
			reopen := func() {
				t.Helper()
				var opened *repo.Repository
				var err error
				if dialect == "postgres" {
					var schema string
					if err := r.DB().Raw("SELECT current_schema()").Scan(&schema).Error; err != nil {
						t.Fatal(err)
					}
					dsn, buildErr := withSearchPath(os.Getenv("OVO_POSTGRES_TEST_DSN"), schema)
					if buildErr != nil {
						t.Fatal(buildErr)
					}
					opened, err = repo.OpenPostgres(dsn)
				} else {
					path := r.DBPath()
					r.Close()
					opened, err = repo.Open(path)
				}
				if err != nil {
					t.Fatal(err)
				}
				t.Cleanup(func() { opened.Close() })
				r = opened
			}
			reopen()
			// Also upgrade the earlier mux-only schema with its ledger
			// already present: catalog checks must detect the missing keys.
			if err := r.DB().Exec("DROP INDEX idx_node_inbound_node_port").Error; err != nil {
				t.Fatal(err)
			}
			if err := r.DB().Exec("CREATE UNIQUE INDEX idx_node_inbound_node_port ON node_inbound (node_id, port, mux_port) WHERE kernel_id > 0").Error; err != nil {
				t.Fatal(err)
			}
			reopen()
			mux := &model.NodePortMux{NodeID: nodeID, Enabled: 1, Port: 443, Rules: "[]", CreatedTime: 10}
			if err := r.SaveNodePortMuxWithInbounds(mux, map[int64]repo.InboundMuxState{row.ID: {Port: 45081, AcceptProxy: 1}}, 20); err != nil {
				t.Fatal(err)
			}
			got, err := r.GetNodeInbound(row.ID)
			if err != nil || got == nil || got.MuxPort != 45081 || got.AcceptProxyProtocol != 1 || got.UpdatedTime != 20 {
				t.Fatalf("mux enable did not commit inbound: %+v %v", got, err)
			}
			kernels, inbounds, err := r.ListNodePortMuxBindings()
			if err != nil || len(kernels) != 1 || len(inbounds) != 1 || inbounds[0].ID != row.ID {
				t.Fatalf("mux bindings leaked other nodes or lost a binding: kernels=%+v inbounds=%+v err=%v", kernels, inbounds, err)
			}
			second := &model.NodeInbound{KernelID: k.ID, NodeID: nodeID, Name: "second shared port", Protocol: row.Protocol, Port: 443, MuxPort: 45082, AcceptProxyProtocol: 1}
			if err := r.CreateNodeInbound(second); err != nil {
				t.Fatalf("same-protocol shared port rejected: %v", err)
			}
			// UDP can coexist with the TCP mux, and Mieru's persisted
			// transport selects TCP or UDP even though protocol is equal.
			for _, listener := range []model.NodeInbound{
				{KernelID: k.ID, NodeID: nodeID, Name: "UDP on mux port", Protocol: kernel.ProtocolHysteria2, Port: 443},
				{KernelID: k.ID, NodeID: nodeID, Name: "Mieru TCP", Protocol: kernel.ProtocolMieru, Transport: "tcp", Port: 9443},
				{KernelID: k.ID, NodeID: nodeID, Name: "Mieru UDP", Protocol: kernel.ProtocolMieru, Transport: "udp", Port: 9443},
			} {
				if err := r.CreateNodeInbound(&listener); err != nil {
					t.Fatalf("disjoint listener rejected: %+v: %v", listener, err)
				}
				listener.ID = 0
				if err := r.CreateNodeInbound(&listener); err == nil {
					t.Fatalf("duplicate listener accepted: %+v", listener)
				}
			}
			reopen()
			if pending := r.GetPendingMigrationStatus(); pending.Required {
				t.Fatalf("legal mux listeners blocked startup migration: %+v", pending)
			}

			// A stale or cross-node inbound ID must roll back earlier writes
			// and preserve the enabled mux configuration.
			for _, invalidID := range []int64{other.ID, other.ID + 1000} {
				mux.Enabled = 0
				mux.Port = 8443
				err := r.SaveNodePortMuxWithInbounds(mux, map[int64]repo.InboundMuxState{
					row.ID: {}, invalidID: {},
				}, 30)
				if err == nil {
					t.Fatalf("invalid inbound %d accepted", invalidID)
				}
				got, err = r.GetNodeInbound(row.ID)
				if err != nil || got == nil || got.MuxPort != 45081 || got.AcceptProxyProtocol != 1 || got.UpdatedTime != 20 {
					t.Fatalf("invalid inbound left partial state: %+v %v", got, err)
				}
				stored, err := r.GetNodePortMux(nodeID)
				if err != nil || stored == nil || stored.Enabled != 1 || stored.Port != 443 {
					t.Fatalf("invalid inbound changed mux: %+v %v", stored, err)
				}
			}

			mux.Port = 443
			states := map[int64]repo.InboundMuxState{row.ID: {}, second.ID: {}}
			if err := r.SaveNodePortMuxWithInbounds(mux, states, 40); err == nil {
				t.Fatal("duplicate direct listeners were accepted")
			}
			if saved, err := r.GetNodePortMux(nodeID); err != nil || saved == nil || saved.Enabled != 1 {
				t.Fatalf("failed disable changed mux: %+v %v", saved, err)
			}
			second.Port = 8443
			if err := r.SaveNodeInbound(second); err != nil {
				t.Fatal(err)
			}
			if err := r.SaveNodePortMuxWithInbounds(mux, states, 40); err != nil {
				t.Fatal(err)
			}
			got, err = r.GetNodeInbound(row.ID)
			if err != nil || got == nil || got.MuxPort != 0 || got.AcceptProxyProtocol != 0 || got.UpdatedTime != 40 {
				t.Fatalf("mux disable did not clear inbound: %+v %v", got, err)
			}
			stored, err := r.GetNodePortMux(nodeID)
			if err != nil || stored == nil || stored.Enabled != 0 || stored.CreatedTime != 10 {
				t.Fatalf("mux disable did not preserve creation time: %+v %v", stored, err)
			}
		})
	}
}
