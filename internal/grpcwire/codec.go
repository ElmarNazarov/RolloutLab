package grpcwire

import (
	"bytes"
	"encoding/json"
	"fmt"
	"strings"

	"google.golang.org/protobuf/encoding/protojson"
	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/reflect/protodesc"
	"google.golang.org/protobuf/reflect/protoreflect"
	"google.golang.org/protobuf/types/descriptorpb"
	"google.golang.org/protobuf/types/dynamicpb"
)

// DescriptorSet returns the resolved descriptors as a binary FileDescriptorSet (all imports
// included, sorted by path), the form a protoset source holds.
func (c *Contract) DescriptorSet() ([]byte, error) {
	if c == nil || c.files == nil {
		return nil, fmt.Errorf("contract descriptors are not available")
	}
	set := &descriptorpb.FileDescriptorSet{}
	for _, p := range c.Files {
		f, err := c.files.FindFileByPath(p)
		if err != nil {
			return nil, err
		}
		set.File = append(set.File, protodesc.ToFileDescriptorProto(f))
	}
	return proto.MarshalOptions{Deterministic: true}.Marshal(set)
}

// unary resolves "pkg.Service/Method" to a unary method of the contract.
func (c *Contract) unary(rpc string) (protoreflect.MethodDescriptor, error) {
	if c == nil || c.files == nil {
		return nil, fmt.Errorf("contract descriptors are not available")
	}
	svc, m, ok := strings.Cut(rpc, "/")
	if !ok || svc == "" || m == "" {
		return nil, fmt.Errorf("rpc %q is not <package.Service>/<Method>", rpc)
	}
	d, err := c.files.FindDescriptorByName(protoreflect.FullName(svc))
	if err != nil {
		return nil, fmt.Errorf("service %s is not in the contract", svc)
	}
	sd, ok := d.(protoreflect.ServiceDescriptor)
	if !ok {
		return nil, fmt.Errorf("%s is not a service", svc)
	}
	md := sd.Methods().ByName(protoreflect.Name(m))
	if md == nil {
		return nil, fmt.Errorf("rpc %s is not in the contract", rpc)
	}
	if md.IsStreamingClient() || md.IsStreamingServer() {
		return nil, fmt.Errorf("rpc %s is streaming: only unary calls are supported", rpc)
	}
	return md, nil
}

// EncodeRequest encodes a JSON-shaped request body (proto or JSON field names) as the request
// message of rpc. Unknown fields are refused.
func (c *Contract) EncodeRequest(rpc string, body map[string]any) ([]byte, error) {
	md, err := c.unary(rpc)
	if err != nil {
		return nil, err
	}
	if body == nil {
		body = map[string]any{}
	}
	js, err := json.Marshal(body)
	if err != nil {
		return nil, err
	}
	msg := dynamicpb.NewMessage(md.Input())
	if err := (protojson.UnmarshalOptions{RecursionLimit: 32}).Unmarshal(js, msg); err != nil {
		return nil, fmt.Errorf("request body does not fit %s: %v", md.Input().FullName(), err)
	}
	return proto.MarshalOptions{Deterministic: true}.Marshal(msg)
}

// DecodeResponse decodes a response message of rpc into a JSON-shaped document with proto field
// names. Fields the contract does not know are ignored, as a real caller of that contract would.
func (c *Contract) DecodeResponse(rpc string, b []byte) (map[string]any, error) {
	md, err := c.unary(rpc)
	if err != nil {
		return nil, err
	}
	msg := dynamicpb.NewMessage(md.Output())
	if err := (proto.UnmarshalOptions{RecursionLimit: 32, DiscardUnknown: true}).Unmarshal(b, msg); err != nil {
		return nil, fmt.Errorf("response is not a valid %s: %v", md.Output().FullName(), err)
	}
	js, err := protojson.MarshalOptions{UseProtoNames: true}.Marshal(msg)
	if err != nil {
		return nil, err
	}
	doc := map[string]any{}
	dec := json.NewDecoder(bytes.NewReader(js))
	dec.UseNumber()
	if err := dec.Decode(&doc); err != nil {
		return nil, err
	}
	return doc, nil
}

// Callers are the contracts a lab caller may be built against: "old" (callers deployed before the
// release) and "new" (callers built against the new contract). It implements workload.GRPCCodec.
type Callers struct {
	Old, New *Contract
}

func (p Callers) pick(caller string) (*Contract, error) {
	switch caller {
	case "", "old":
		if p.Old != nil {
			return p.Old, nil
		}
	case "new":
		if p.New != nil {
			return p.New, nil
		}
	default:
		return nil, fmt.Errorf("caller %q is not old or new", caller)
	}
	return nil, fmt.Errorf("no %s grpc contract with descriptors", caller)
}

func (p Callers) EncodeRequest(caller, rpc string, body map[string]any) ([]byte, error) {
	c, err := p.pick(caller)
	if err != nil {
		return nil, err
	}
	return c.EncodeRequest(rpc, body)
}

func (p Callers) DecodeResponse(caller, rpc string, b []byte) (map[string]any, error) {
	c, err := p.pick(caller)
	if err != nil {
		return nil, err
	}
	return c.DecodeResponse(rpc, b)
}
