package rehearsal

import (
	"context"
	"net"
	"strconv"
	"time"

	"github.com/rolloutlab/rolloutlab/internal/domain"
	"github.com/rolloutlab/rolloutlab/internal/grpcwire"
	"github.com/rolloutlab/rolloutlab/internal/inventory"
	"github.com/rolloutlab/rolloutlab/internal/lab"
	"github.com/rolloutlab/rolloutlab/internal/releases"
	"github.com/rolloutlab/rolloutlab/internal/workload"
)

// waitGRPCHealthy waits until a gRPC-only replica reports SERVING on grpc.health.v1 (RL-FR-15,
// RL-FR-11). Only the instance's own address is dialled (SD-05).
func (s *session) waitGRPCHealthy(ctx context.Context, in *lab.Instance) error {
	addr := net.JoinHostPort(in.Host, strconv.Itoa(in.Port))
	hosts := &workload.LabHosts{}
	hosts.Allow(addr)
	c := workload.NewLabGRPCClient(2*time.Second, hosts)
	var last error
	deadline := time.Now().Add(90 * time.Second)
	for time.Now().Before(deadline) {
		if last = workload.GRPCHealthCheck(ctx, c, "http://"+addr); last == nil {
			return nil
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(250 * time.Millisecond):
		}
	}
	logs, _ := s.env.Runtime.Logs(ctx, s.l, in)
	return &unhealthyError{domain.E(domain.CodeInconclusive, "%s did not report SERVING on grpc.health.v1 (%v): %s", in.Name, last, tailStr(logs, 400))}
}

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
