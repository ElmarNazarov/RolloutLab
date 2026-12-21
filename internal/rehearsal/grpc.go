package rehearsal

import (
	"github.com/rolloutlab/rolloutlab/internal/grpcwire"
	"github.com/rolloutlab/rolloutlab/internal/inventory"
	"github.com/rolloutlab/rolloutlab/internal/releases"
	"github.com/rolloutlab/rolloutlab/internal/workload"
)

// grpcCallers returns the codecs of workload grpc actions (RL-FR-15): for each service whose old
// and new gRPC contracts the inventory compared, a simulated caller encodes with the old or the new
// contract. Services without both contracts get no codec, so their grpc actions are UNSUPPORTED.
func grpcCallers(reg *releases.Registry, inv *inventory.Inventory) func(service string) workload.GRPCCodec {
	codecs := map[string]grpcwire.Callers{}
	if reg != nil && inv != nil {
		for _, rc := range inv.RPC {
			o, n := reg.Contracts[rc.OldContract].GRPC, reg.Contracts[rc.NewContract].GRPC
			if o != nil && n != nil {
				codecs[rc.Service] = grpcwire.Callers{Old: o, New: n}
			}
		}
	}
	return func(service string) workload.GRPCCodec {
		c, ok := codecs[service]
		if !ok {
			return nil
		}
		return c
	}
}
