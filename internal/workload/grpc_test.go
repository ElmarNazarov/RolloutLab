package workload

import (
	"context"
	"encoding/binary"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"google.golang.org/protobuf/encoding/protowire"

	"github.com/rolloutlab/rolloutlab/internal/grpcwire"
	"github.com/rolloutlab/rolloutlab/internal/releases"
)

func exampleContract(t *testing.T, dir string) *grpcwire.Contract {
	t.Helper()
	root := filepath.Join("../../examples/grpc-contracts/proto", dir)
	c, _, err := grpcwire.ParseProto(context.Background(), "", "shop/v1/orders.proto", func(p string) ([]byte, error) {
		return os.ReadFile(filepath.Join(root, filepath.FromSlash(p)))
	})
	if err != nil {
		t.Fatal(err)
	}
	return c
}

// fakeOrders is an h2c gRPC server shaped like the v2 contract: Order.qty is field 7.
func fakeOrders(t *testing.T) *httptest.Server {
	t.Helper()
	h := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.ProtoMajor != 2 || r.Header.Get("Content-Type") != "application/grpc" {
			http.Error(w, "not grpc", http.StatusUnsupportedMediaType)
			return
		}
		body, _ := io.ReadAll(r.Body)
		if len(body) < 5 || int(binary.BigEndian.Uint32(body[1:5])) != len(body)-5 {
			http.Error(w, "bad frame", http.StatusBadRequest)
			return
		}
		w.Header().Set("Content-Type", "application/grpc")
		trailerOnly := func(code, msg string) {
			w.Header().Set("Grpc-Status", code)
			w.Header().Set("Grpc-Message", msg)
			w.WriteHeader(http.StatusOK)
		}
		switch r.URL.Path {
		case "/shop.v1.Orders/CreateOrder", "/shop.v1.Orders/GetOrder":
			var m []byte
			m = protowire.AppendTag(m, 1, protowire.BytesType)
			m = protowire.AppendString(m, "o-1")
			m = protowire.AppendTag(m, 7, protowire.VarintType)
			m = protowire.AppendVarint(m, 3)
			frame := make([]byte, 5, 5+len(m))
			binary.BigEndian.PutUint32(frame[1:5], uint32(len(m)))
			w.Header().Set("Trailer", "Grpc-Status, Grpc-Message")
			w.WriteHeader(http.StatusOK)
			_, _ = w.Write(append(frame, m...))
			w.Header().Set("Grpc-Status", "0")
		case "/shop.v1.Orders/CancelOrder":
			trailerOnly("12", "unknown method")
		default:
			trailerOnly("13", "boom%20here")
		}
	})
	srv := httptest.NewUnstartedServer(h)
	srv.Config.Protocols = new(http.Protocols)
	srv.Config.Protocols.SetUnencryptedHTTP2(true)
	srv.Start()
	t.Cleanup(srv.Close)
	return srv
}

// RL-FR-15/RL-FR-12: unary gRPC calls against version-directed replicas, decoded with the caller's
// contract and classified by status code.
func TestRunnerGRPC(t *testing.T) {
	srv := fakeOrders(t)
	callers := grpcwire.Callers{Old: exampleContract(t, "v1"), New: exampleContract(t, "v2")}
	led := &Ledger{}
	w := &releases.Workload{Schedule: releases.WorkloadSchedule{PerStep: 1}}
	r := NewRunner(w, func(svc, ver string) []Target {
		return []Target{{Service: svc, Version: "new", Replica: "api-new-1", BaseURL: srv.URL}}
	}, led)
	r.GRPC = func(svc string) GRPCCodec {
		if svc == "api" {
			return callers
		}
		return nil
	}
	act := func(a releases.WorkloadAction) *releases.WorkloadAction { return &a }
	create := act(releases.WorkloadAction{ID: "create", Kind: "grpc", RPC: "shop.v1.Orders/CreateOrder",
		Ack: &releases.WorkloadAck{IDField: "id", Fields: []string{"qty"}}})
	readOld := act(releases.WorkloadAction{ID: "get-old", Kind: "grpc", RPC: "shop.v1.Orders/GetOrder", Compare: []string{"qty"}})
	readNew := act(releases.WorkloadAction{ID: "get-new", Kind: "grpc", RPC: "shop.v1.Orders/GetOrder", Caller: "new"})
	cancel := act(releases.WorkloadAction{ID: "cancel", Kind: "grpc", RPC: "shop.v1.Orders/CancelOrder", Caller: "new"})
	cancelIntentional := act(releases.WorkloadAction{ID: "cancel-int", Kind: "grpc", RPC: "shop.v1.Orders/CancelOrder", Caller: "new", IntentionalCodes: []int{12}})
	reqs := []Request{
		{Seq: 0, Kind: "grpc", RPC: create.RPC, Caller: "old", Body: map[string]any{"sku": "A", "qty": "3"}, decl: create, targetSvc: "api"},
		{Seq: 1, Kind: "grpc", RPC: readOld.RPC, Caller: "old", Body: map[string]any{"id": "o-1"}, LedgerRef: "o-1", decl: readOld, targetSvc: "api"},
		{Seq: 2, Kind: "grpc", RPC: readNew.RPC, Caller: "new", Body: map[string]any{"id": "o-1"}, decl: readNew, targetSvc: "api"},
		{Seq: 3, Kind: "grpc", RPC: cancel.RPC, Caller: "new", Body: map[string]any{"id": "o-1"}, decl: cancel, targetSvc: "api"},
		{Seq: 4, Kind: "grpc", RPC: cancelIntentional.RPC, Caller: "new", decl: cancelIntentional, targetSvc: "api"},
		{Seq: 5, Kind: "grpc", RPC: cancel.RPC, Caller: "old", decl: cancel, targetSvc: "api"},
		{Seq: 6, Kind: "grpc", RPC: "shop.v1.Orders/CreateOrder", Caller: "old", decl: create, targetSvc: "other"},
	}
	out := r.Run(context.Background(), reqs[:1])
	out = append(out, r.Run(context.Background(), reqs[1:])...)
	want := []string{OK, Mismatch, OK, Unexpected, Intentional, Unsupported, Unsupported}
	for i, o := range out {
		if o.Class != want[i] {
			t.Fatalf("request %d (%s): class %s detail %q, want %s", i, o.Action, o.Class, o.Detail, want[i])
		}
	}
	// The old caller cannot see qty (renumbered in v2): the acknowledged write reads back differently.
	if !strings.Contains(out[1].Detail, "field qty") || out[0].AckID != "o-1" || out[0].Served != "new" || *out[0].GRPCCode != 0 {
		t.Fatalf("outcomes: %+v / %+v", out[0], out[1])
	}
	if *out[3].GRPCCode != 12 || !strings.Contains(out[3].Detail, "UNIMPLEMENTED") {
		t.Fatalf("unimplemented: %+v", out[3])
	}
	if !strings.Contains(out[5].Detail, "not encodable") {
		t.Fatalf("old caller without the rpc: %+v", out[5])
	}
}

func TestRunnerGRPCServerErrorAndTransport(t *testing.T) {
	w := &releases.Workload{Schedule: releases.WorkloadSchedule{PerStep: 1}}
	base := ""
	r := NewRunner(w, func(svc, ver string) []Target { return []Target{{Service: svc, Version: "old", BaseURL: base}} }, &Ledger{})
	c := exampleContract(t, "v2")
	r.GRPC = func(string) GRPCCodec { return grpcwire.Callers{Old: c} }
	a := &releases.WorkloadAction{ID: "x", Kind: "grpc", RPC: "shop.v1.Orders/CancelOrder"}
	srvErr := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/grpc")
		w.Header().Set("Grpc-Status", "13")
		w.Header().Set("Grpc-Message", "boom%20here")
		w.WriteHeader(http.StatusOK)
	}))
	srvErr.Config.Protocols = new(http.Protocols)
	srvErr.Config.Protocols.SetUnencryptedHTTP2(true)
	srvErr.Start()
	defer srvErr.Close()
	base = srvErr.URL
	o := r.Run(context.Background(), []Request{{Kind: "grpc", RPC: a.RPC, Caller: "old", decl: a, targetSvc: "api"}})[0]
	if o.Class != ServerError || o.Detail != "INTERNAL: boom here" {
		t.Fatalf("server error: %+v", o)
	}
	// A plain HTTP/1 server is not a gRPC replica.
	plain := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { w.WriteHeader(http.StatusOK) }))
	defer plain.Close()
	base = plain.URL
	o = r.Run(context.Background(), []Request{{Kind: "grpc", RPC: a.RPC, Caller: "old", decl: a, targetSvc: "api"}})[0]
	if o.Class != Transport && o.Class != Unexpected {
		t.Fatalf("http/1 server: %+v", o)
	}
	// No GRPC codecs at all: unsupported, never a pass.
	r.GRPC = nil
	if o = r.Run(context.Background(), []Request{{Kind: "grpc", RPC: a.RPC, decl: a, targetSvc: "api"}})[0]; o.Class != Unsupported {
		t.Fatalf("no codec: %+v", o)
	}
	// Only lab instances are dialled (SD-05): a target outside the allowed set is refused.
	r.GRPC = func(string) GRPCCodec { return grpcwire.Callers{Old: c} }
	r.hosts = &LabHosts{}
	r.GRPCClient = NewLabGRPCClient(0, &LabHosts{})
	if o = r.Run(context.Background(), []Request{{Kind: "grpc", RPC: a.RPC, Caller: "old", decl: a, targetSvc: "api"}})[0]; o.Class != Transport || !strings.Contains(o.Detail, "not a lab instance") {
		t.Fatalf("dial guard: %+v", o)
	}
}

// RL-FR-15, RL-FR-20: a planned grpc read takes its acknowledged id from the body ($ledger.id), so it
// carries the ledger reference and is compared: an old caller reading an order from a replica that
// renumbered Order.qty sees a different value than it wrote (read mismatch), never OK.
func TestPlannedGRPCReadComparesAgainstLedger(t *testing.T) {
	srv := fakeOrders(t) // v2 layout: Order.qty is field 7
	callers := grpcwire.Callers{Old: exampleContract(t, "v1"), New: exampleContract(t, "v2")}
	w := &releases.Workload{Seed: 3, Schedule: releases.WorkloadSchedule{PerStep: 1}, Actors: []releases.WorkloadActor{{
		ID: "client", Target: "api", Actions: []releases.WorkloadAction{
			{ID: "get-old", Kind: "grpc", RPC: "shop.v1.Orders/GetOrder", Body: map[string]string{"id": "$ledger.id"}, Compare: []string{"qty"}},
		},
	}}}
	led := &Ledger{}
	led.Add(Ack{ID: "o-1", Fields: map[string]any{"qty": 3}, Version: "old", Step: 0, Seq: 0})
	reqs := Plan(w, 3, 1, PhaseMixed, nil, led.Snapshot(), 0)
	if len(reqs) != 1 || reqs[0].LedgerRef != "o-1" || reqs[0].Body["id"] != "o-1" {
		t.Fatalf("planned grpc read must reference the acknowledged id: %+v", reqs)
	}
	r := NewRunner(w, func(svc, ver string) []Target {
		return []Target{{Service: svc, Version: "new", Replica: "api-new-1", BaseURL: srv.URL}}
	}, led)
	r.GRPC = func(string) GRPCCodec { return callers }
	o := r.Run(context.Background(), reqs)[0]
	if o.Class != Mismatch || !strings.Contains(o.Detail, "field qty") || o.AckStep != 0 {
		t.Fatalf("old caller on a renumbering replica: %+v", o)
	}
}

func TestPlanGRPCAction(t *testing.T) {
	w := &releases.Workload{Seed: 1, Schedule: releases.WorkloadSchedule{PerStep: 2}, Actors: []releases.WorkloadActor{{
		ID: "client", Target: "api", Actions: []releases.WorkloadAction{{ID: "get", Kind: "grpc", RPC: "shop.v1.Orders/GetOrder", Body: map[string]string{"id": "$pick:a|b"}}},
	}}}
	reqs := Plan(w, 1, 0, PhaseMixed, nil, nil, 0)
	if len(reqs) != 2 || reqs[0].RPC != "shop.v1.Orders/GetOrder" || reqs[0].Caller != "old" || reqs[0].Body["id"] == nil {
		t.Fatalf("plan: %+v", reqs)
	}
}
