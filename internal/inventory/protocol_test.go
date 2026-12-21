package inventory

import (
	"errors"
	"testing"
)

// RL-FR-15, RL-FR-11: gRPC-only services declare their protocol; readiness then uses grpc.health.v1.
func TestServiceProtocol(t *testing.T) {
	compose := `services:
  orders:
    image: x/orders@sha256:aaaa
    labels: {rolloutlab.io/kind: http, rolloutlab.io/protocol: grpc, rolloutlab.io/port: "50051", rolloutlab.io/owner: team}
`
	s, err := ParseCompose([]byte(compose), "c.yaml")
	if err != nil || len(s) != 1 || s[0].Protocol != "grpc" || s[0].Port != 50051 {
		t.Fatalf("compose: %+v %v", s, err)
	}
	k8s := `apiVersion: apps/v1
kind: Deployment
metadata: {name: orders, labels: {rolloutlab.io/owner: team}}
spec:
  template:
    spec:
      containers:
        - name: orders
          image: x/orders@sha256:aaaa
          readinessProbe: {grpc: {port: 50051}}
`
	s, err = ParseKubernetes([]byte(k8s), "k.yaml")
	if err != nil || len(s) != 1 || s[0].Protocol != "grpc" || s[0].Port != 50051 {
		t.Fatalf("kubernetes: %+v %v", s, err)
	}
	bad := `services:
  orders:
    image: x/orders@sha256:aaaa
    labels: {rolloutlab.io/protocol: "thrift"}
`
	var he *HostileError
	if _, err := ParseCompose([]byte(bad), "c.yaml"); !errors.As(err, &he) {
		t.Fatalf("unknown protocol must be rejected: %v", err)
	}
}
