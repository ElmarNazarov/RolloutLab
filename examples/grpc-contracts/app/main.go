// Command orders is the example gRPC service of examples/grpc-contracts (RL-FR-15): one source,
// three wire layouts selected at build time (VERSION = v1, v2, v2-compatible), matching the proto
// files of this example. It is stateless (an order id encodes sku and quantity), so any replica of
// any version can answer any read, and it serves grpc.health.v1.
package main

import (
	"context"
	"fmt"
	"log"
	"net"
	"os"
	"strconv"
	"strings"
	"sync/atomic"

	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/encoding"
	"google.golang.org/grpc/health"
	healthpb "google.golang.org/grpc/health/grpc_health_v1"
	"google.golang.org/grpc/status"
	"google.golang.org/protobuf/encoding/protowire"
	"google.golang.org/protobuf/proto"
)

// version is set with -ldflags "-X main.version=...".
var version = "v1"

// raw is an undecoded message; codec passes it through and marshals generated messages (health).
type raw []byte

type codec struct{}

func (codec) Name() string { return "proto" }

func (codec) Marshal(v any) ([]byte, error) {
	switch m := v.(type) {
	case *raw:
		return *m, nil
	case proto.Message:
		return proto.Marshal(m)
	}
	return nil, fmt.Errorf("cannot marshal %T", v)
}

func (codec) Unmarshal(data []byte, v any) error {
	switch m := v.(type) {
	case *raw:
		*m = append((*m)[:0], data...)
		return nil
	case proto.Message:
		return proto.Unmarshal(data, m)
	}
	return fmt.Errorf("cannot unmarshal into %T", v)
}

var _ encoding.Codec = codec{}

// layout is the field numbering of shop.v1.Order per version.
type layout struct{ qty, shipping protowire.Number }

var layouts = map[string]layout{
	"v1":            {qty: 3},
	"v2":            {qty: 7, shipping: 8},
	"v2-compatible": {qty: 3, shipping: 7},
}

var seq atomic.Int64

// fields decodes the string and varint fields of a flat message.
func fields(b []byte) (map[protowire.Number]string, map[protowire.Number]uint64, error) {
	strs, ints := map[protowire.Number]string{}, map[protowire.Number]uint64{}
	for len(b) > 0 {
		num, typ, n := protowire.ConsumeTag(b)
		if n < 0 {
			return nil, nil, protowire.ParseError(n)
		}
		b = b[n:]
		switch typ {
		case protowire.BytesType:
			v, m := protowire.ConsumeString(b)
			if m < 0 {
				return nil, nil, protowire.ParseError(m)
			}
			strs[num], b = v, b[m:]
		case protowire.VarintType:
			v, m := protowire.ConsumeVarint(b)
			if m < 0 {
				return nil, nil, protowire.ParseError(m)
			}
			ints[num], b = v, b[m:]
		default:
			m := protowire.ConsumeFieldValue(num, typ, b)
			if m < 0 {
				return nil, nil, protowire.ParseError(m)
			}
			b = b[m:]
		}
	}
	return strs, ints, nil
}

func order(l layout, id, sku string, qty int32) *raw {
	var m []byte
	m = protowire.AppendTag(m, 1, protowire.BytesType)
	m = protowire.AppendString(m, id)
	m = protowire.AppendTag(m, 2, protowire.BytesType)
	m = protowire.AppendString(m, sku)
	m = protowire.AppendTag(m, l.qty, protowire.VarintType)
	m = protowire.AppendVarint(m, uint64(int64(qty)))
	m = protowire.AppendTag(m, 4, protowire.VarintType)
	m = protowire.AppendVarint(m, 1) // OPEN
	if l.shipping != 0 {
		m = protowire.AppendTag(m, l.shipping, protowire.BytesType)
		m = protowire.AppendString(m, "pending")
	}
	r := raw(m)
	return &r
}

func validSKU(s string) bool {
	if s == "" || len(s) > 64 {
		return false
	}
	for _, c := range s {
		if !(c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' || c >= '0' && c <= '9' || c == '-') {
			return false
		}
	}
	return true
}

func create(l layout) func(raw) (*raw, error) {
	return func(in raw) (*raw, error) {
		strs, ints, err := fields(in)
		if err != nil {
			return nil, status.Error(codes.InvalidArgument, err.Error())
		}
		qty := int32(ints[2])
		if !validSKU(strs[1]) || qty <= 0 {
			return nil, status.Error(codes.InvalidArgument, "sku and a positive qty are required")
		}
		id := fmt.Sprintf("%s.%d.%d", strs[1], qty, seq.Add(1))
		return order(l, id, strs[1], qty), nil
	}
}

func get(l layout) func(raw) (*raw, error) {
	return func(in raw) (*raw, error) {
		strs, _, err := fields(in)
		if err != nil {
			return nil, status.Error(codes.InvalidArgument, err.Error())
		}
		parts := strings.Split(strs[1], ".")
		if len(parts) != 3 || !validSKU(parts[0]) {
			return nil, status.Error(codes.NotFound, "no such order")
		}
		qty, err := strconv.ParseInt(parts[1], 10, 32)
		if err != nil || qty <= 0 {
			return nil, status.Error(codes.NotFound, "no such order")
		}
		return order(l, strs[1], parts[0], int32(qty)), nil
	}
}

func handler(f func(raw) (*raw, error)) grpc.MethodHandler {
	return func(_ any, _ context.Context, dec func(any) error, _ grpc.UnaryServerInterceptor) (any, error) {
		var in raw
		if err := dec(&in); err != nil {
			return nil, err
		}
		return f(in)
	}
}

func main() {
	l, ok := layouts[version]
	if !ok {
		log.Fatalf("unknown version %q", version)
	}
	methods := []grpc.MethodDesc{
		{MethodName: "CreateOrder", Handler: handler(create(l))},
		{MethodName: "GetOrder", Handler: handler(get(l))},
	}
	if version == "v2" {
		methods = append(methods, grpc.MethodDesc{MethodName: "CancelOrder", Handler: handler(get(l))})
	}
	srv := grpc.NewServer(grpc.ForceServerCodec(codec{}))
	srv.RegisterService(&grpc.ServiceDesc{ServiceName: "shop.v1.Orders", HandlerType: (*any)(nil), Methods: methods}, struct{}{})
	hs := health.NewServer()
	hs.SetServingStatus("", healthpb.HealthCheckResponse_SERVING)
	healthpb.RegisterHealthServer(srv, hs)
	addr := ":50051"
	if p := os.Getenv("PORT"); p != "" {
		addr = ":" + p
	}
	lis, err := net.Listen("tcp", addr)
	if err != nil {
		log.Fatal(err)
	}
	log.Printf("orders %s listening on %s", version, addr)
	log.Fatal(srv.Serve(lis))
}
