// Package grpcwire is the built-in gRPC contract adapter (RL-FR-15, RL-FR-04, RL-FR-05): it parses
// .proto sources or FileDescriptorSets into a normalised wire model and computes the wire
// compatibility between an old and a new contract. Nothing is executed and nothing is fetched:
// imports resolve only through the reader the caller supplies.
package grpcwire

import "google.golang.org/protobuf/reflect/protoregistry"

// Contract is the normalised wire model of one gRPC contract version. Names are fully qualified
// protobuf names without the leading dot. Slices are sorted by name (fields by number).
type Contract struct {
	Files    []string  `json:"files"`
	Services []Service `json:"services"`
	Messages []Message `json:"messages"`
	Enums    []Enum    `json:"enums"`
	// files keeps the resolved descriptors for the lab codec (workload grpc actions); it is not
	// part of the contract digest and is absent after a JSON round trip.
	files *protoregistry.Files
}

type Service struct {
	Name    string   `json:"name"`
	Methods []Method `json:"methods"`
}

type Method struct {
	Name            string `json:"name"`
	Input           string `json:"input"`
	Output          string `json:"output"`
	ClientStreaming bool   `json:"clientStreaming,omitempty"`
	ServerStreaming bool   `json:"serverStreaming,omitempty"`
}

// Field is one message field. Type is the protobuf kind (int32, string, message, enum, group, ...);
// TypeName names the message or enum for message, group and enum kinds. Label is optional,
// repeated or required. Oneof names a real (non-synthetic) oneof.
type Field struct {
	Name     string `json:"name"`
	Number   int32  `json:"number"`
	Type     string `json:"type"`
	TypeName string `json:"typeName,omitempty"`
	Label    string `json:"label"`
	Oneof    string `json:"oneof,omitempty"`
}

// Range is an inclusive range of reserved numbers.
type Range struct {
	Start int32 `json:"start"`
	End   int32 `json:"end"`
}

type Message struct {
	Name          string   `json:"name"`
	Fields        []Field  `json:"fields"`
	Reserved      []Range  `json:"reserved,omitempty"`
	ReservedNames []string `json:"reservedNames,omitempty"`
}

type EnumValue struct {
	Name   string `json:"name"`
	Number int32  `json:"number"`
}

// Enum is one enum; Closed marks proto2 (closed) semantics: unknown numbers are not kept.
type Enum struct {
	Name          string      `json:"name"`
	Values        []EnumValue `json:"values"`
	Reserved      []Range     `json:"reserved,omitempty"`
	ReservedNames []string    `json:"reservedNames,omitempty"`
	Closed        bool        `json:"closed,omitempty"`
}

func (c *Contract) message(name string) *Message {
	for i := range c.Messages {
		if c.Messages[i].Name == name {
			return &c.Messages[i]
		}
	}
	return nil
}

func (c *Contract) enum(name string) *Enum {
	for i := range c.Enums {
		if c.Enums[i].Name == name {
			return &c.Enums[i]
		}
	}
	return nil
}

func reserved(rs []Range, n int32) bool {
	for _, r := range rs {
		if n >= r.Start && n <= r.End {
			return true
		}
	}
	return false
}
