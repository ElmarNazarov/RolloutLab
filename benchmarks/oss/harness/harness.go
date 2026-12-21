// Package harness serves the data-access statements of one upstream revision over HTTP for the
// RolloutBench OSS scenarios (RL-FR-12, RL-NFR-06). Each scenario revision
// (benchmarks/oss/<scenario>/app/<old|new>/main.go) is a main package that registers its routes;
// the SQL statements in those routes are copied from, or derived from, the pinned upstream revision
// as recorded in the scenario NOTICE. The harness itself holds no SQL besides the health probe.
//
// Part of RolloutLab, Apache-2.0.
package harness

import (
	"context"
	"crypto/rand"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"net/http"
	"os"
	"os/signal"
	"syscall"
	"time"

	"github.com/jackc/pgx/v5"
)

// Conn opens one connection per request: the lab terminates sessions when it restores snapshots,
// so a pooled connection could fail a request that a fresh one serves.
func Conn(ctx context.Context) (*pgx.Conn, error) { return pgx.Connect(ctx, os.Getenv("DATABASE_URL")) }

// JSON writes v with the given status.
func JSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(v)
}

// Fail writes an error document.
func Fail(w http.ResponseWriter, status int, detail string) {
	JSON(w, status, map[string]string{"detail": detail})
}

// Decode reads a JSON body of at most 64 KiB; on failure it answers 400 and returns false.
func Decode(w http.ResponseWriter, r *http.Request, v any) bool {
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 1<<16)).Decode(v); err != nil {
		Fail(w, http.StatusBadRequest, "invalid JSON body")
		return false
	}
	return true
}

// DBError answers 404 for no rows and 500 for anything else (logged).
func DBError(w http.ResponseWriter, what string, err error) {
	if errors.Is(err, pgx.ErrNoRows) {
		Fail(w, http.StatusNotFound, "not found")
		return
	}
	log.Printf("%s: %v", what, err)
	Fail(w, http.StatusInternalServerError, what+" failed")
}

// UUID returns a random version-4 UUID (what the upstream application generates in code).
func UUID() string {
	var b [16]byte
	_, _ = rand.Read(b[:])
	b[6] = b[6]&0x0f | 0x40
	b[8] = b[8]&0x3f | 0x80
	return fmt.Sprintf("%x-%x-%x-%x-%x", b[0:4], b[4:6], b[6:8], b[8:10], b[10:16])
}

// IsUUID reports whether s is a canonical textual UUID.
func IsUUID(s string) bool {
	if len(s) != 36 {
		return false
	}
	for i, c := range s {
		switch i {
		case 8, 13, 18, 23:
			if c != '-' {
				return false
			}
		default:
			if !(c >= '0' && c <= '9' || c >= 'a' && c <= 'f') {
				return false
			}
		}
	}
	return true
}

func healthz(version string) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		c, err := Conn(r.Context())
		if err != nil {
			Fail(w, http.StatusServiceUnavailable, "database unavailable")
			return
		}
		defer c.Close(context.Background())
		if _, err := c.Exec(r.Context(), "SELECT 1"); err != nil {
			Fail(w, http.StatusServiceUnavailable, "database unavailable")
			return
		}
		JSON(w, http.StatusOK, map[string]any{"ok": true, "version": version})
	}
}

// Serve registers /healthz plus the revision's routes and serves on :8000 until SIGTERM.
func Serve(version string, register func(mux *http.ServeMux)) {
	mux := http.NewServeMux()
	mux.HandleFunc("GET /healthz", healthz(version))
	register(mux)
	srv := &http.Server{Addr: ":8000", Handler: mux, ReadHeaderTimeout: 5 * time.Second}
	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGTERM, os.Interrupt)
	defer stop()
	go func() {
		<-ctx.Done()
		sctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		_ = srv.Shutdown(sctx)
	}()
	if err := srv.ListenAndServe(); err != nil && !errors.Is(err, http.ErrServerClosed) {
		log.Fatal(err)
	}
}
