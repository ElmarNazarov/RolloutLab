// Warehouse orders API, revision v2 (fictional sample, Apache-2.0). Uses orders.shipping_status only.
//
// Go net/http reference app for the RolloutLab support matrix (RL-FR-04, RL-FR-12): the same
// domain, routes and status codes as the FastAPI reference in examples/warehouse.
package main

import (
	"context"
	"encoding/json"
	"errors"
	"log"
	"net/http"
	"os"
	"os/signal"
	"strconv"
	"syscall"
	"time"

	"github.com/jackc/pgx/v5"
)

const version = "v2"

var dsn = os.Getenv("DATABASE_URL")

type orderIn struct {
	SKU *string `json:"sku"`
	Qty *int    `json:"qty"`
}

// conn opens one connection per request: the lab terminates sessions when it restores snapshots,
// so a pooled connection could fail a request that a fresh one serves.
func conn(ctx context.Context) (*pgx.Conn, error) { return pgx.Connect(ctx, dsn) }

func writeJSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(v)
}

func fail(w http.ResponseWriter, status int, detail string) {
	writeJSON(w, status, map[string]string{"detail": detail})
}

func healthz(w http.ResponseWriter, r *http.Request) {
	c, err := conn(r.Context())
	if err != nil {
		fail(w, http.StatusServiceUnavailable, "database unavailable")
		return
	}
	defer c.Close(context.Background())
	if _, err := c.Exec(r.Context(), "SELECT 1"); err != nil {
		fail(w, http.StatusServiceUnavailable, "database unavailable")
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"ok": true, "version": version})
}

func createOrder(w http.ResponseWriter, r *http.Request) {
	var in orderIn
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 1<<16)).Decode(&in); err != nil || in.SKU == nil || in.Qty == nil {
		fail(w, http.StatusUnprocessableEntity, "sku and qty are required")
		return
	}
	if *in.Qty <= 0 {
		fail(w, http.StatusUnprocessableEntity, "qty must be positive")
		return
	}
	c, err := conn(r.Context())
	if err != nil {
		fail(w, http.StatusInternalServerError, "database unavailable")
		return
	}
	defer c.Close(context.Background())
	var id int64
	err = c.QueryRow(r.Context(), "INSERT INTO orders (sku, qty, shipping_status) VALUES ($1, $2, 'new') RETURNING id", *in.SKU, *in.Qty).Scan(&id)
	if err != nil {
		log.Printf("insert order: %v", err)
		fail(w, http.StatusInternalServerError, "insert failed")
		return
	}
	writeJSON(w, http.StatusCreated, map[string]any{"id": id, "sku": *in.SKU, "qty": *in.Qty, "shippingStatus": "new", "version": version})
}

func getOrder(w http.ResponseWriter, r *http.Request) {
	id, err := strconv.ParseInt(r.PathValue("id"), 10, 64)
	if err != nil {
		fail(w, http.StatusUnprocessableEntity, "id must be an integer")
		return
	}
	c, err := conn(r.Context())
	if err != nil {
		fail(w, http.StatusInternalServerError, "database unavailable")
		return
	}
	defer c.Close(context.Background())
	var (
		sku    string
		qty    int
		status *string
	)
	err = c.QueryRow(r.Context(), "SELECT id, sku, qty, shipping_status FROM orders WHERE id = $1", id).Scan(&id, &sku, &qty, &status)
	if errors.Is(err, pgx.ErrNoRows) {
		fail(w, http.StatusNotFound, "not found")
		return
	}
	if err != nil {
		log.Printf("read order: %v", err)
		fail(w, http.StatusInternalServerError, "read failed")
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"id": id, "sku": sku, "qty": qty, "shippingStatus": status, "version": version})
}

func main() {
	mux := http.NewServeMux()
	mux.HandleFunc("GET /healthz", healthz)
	mux.HandleFunc("POST /orders", createOrder)
	mux.HandleFunc("GET /orders/{id}", getOrder)
	srv := &http.Server{Addr: ":8000", Handler: mux, ReadHeaderTimeout: 5 * time.Second}

	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGTERM, syscall.SIGINT)
	defer stop()
	go func() {
		<-ctx.Done()
		shutdown, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		_ = srv.Shutdown(shutdown)
	}()
	if err := srv.ListenAndServe(); err != nil && !errors.Is(err, http.ErrServerClosed) {
		log.Fatal(err)
	}
}
