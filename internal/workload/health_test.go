package workload

import (
	"context"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"
)

func h2cServer(t *testing.T, h http.HandlerFunc) *httptest.Server {
	t.Helper()
	srv := httptest.NewUnstartedServer(h)
	srv.Config.Protocols = new(http.Protocols)
	srv.Config.Protocols.SetUnencryptedHTTP2(true)
	srv.Start()
	t.Cleanup(srv.Close)
	return srv
}

func healthReply(status byte) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/grpc.health.v1.Health/Check" {
			w.Header().Set("Grpc-Status", "12")
			w.WriteHeader(http.StatusOK)
			return
		}
		w.Header().Set("Content-Type", "application/grpc")
		w.Header().Set("Trailer", "Grpc-Status")
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte{0, 0, 0, 0, 2, 0x08, status})
		w.Header().Set("Grpc-Status", "0")
	}
}

// RL-FR-15, RL-FR-11: readiness of a gRPC-only replica is grpc.health.v1 SERVING, nothing else.
func TestGRPCHealthCheck(t *testing.T) {
	hosts := &LabHosts{}
	c := NewLabGRPCClient(2*time.Second, hosts)
	check := func(srv *httptest.Server) error {
		hosts.Allow(srv.URL)
		return GRPCHealthCheck(context.Background(), c, srv.URL)
	}
	if err := check(h2cServer(t, healthReply(1))); err != nil {
		t.Fatalf("SERVING: %v", err)
	}
	if err := check(h2cServer(t, healthReply(2))); err == nil {
		t.Fatal("NOT_SERVING must not be ready")
	}
	if err := check(h2cServer(t, func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Grpc-Status", "12")
		w.WriteHeader(http.StatusOK)
	})); err == nil {
		t.Fatal("a server without the health service must not be ready")
	}
	plain := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { w.WriteHeader(http.StatusOK) }))
	defer plain.Close()
	hosts.Allow(plain.URL)
	if err := GRPCHealthCheck(context.Background(), c, plain.URL); err == nil {
		t.Fatal("an HTTP/1 server must not be ready")
	}
}
