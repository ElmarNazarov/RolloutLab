// Warehouse orders API on MySQL 8, revision v2 (fictional sample, Apache-2.0). Uses orders.shipping_status only.
//
// RolloutBench lab reference app for the compose-mysql runtime (RL-NFR-06, RL-FR-11, RL-FR-13): the
// same domain, routes and status codes as examples/warehouse-go, on database/sql with the MySQL driver.
package main

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"net/http"
	"net/url"
	"os"
	"os/signal"
	"strconv"
	"syscall"
	"time"

	"github.com/go-sql-driver/mysql"
)

const version = "v2"

// dsn turns the lab's DATABASE_URL (mysql://user:password@host:port/db) into a driver DSN.
func dsn(raw string) (string, error) {
	u, err := url.Parse(raw)
	if err != nil {
		return "", err
	}
	if u.Scheme != "mysql" {
		return "", fmt.Errorf("DATABASE_URL scheme %q is not mysql", u.Scheme)
	}
	cfg := mysql.NewConfig()
	cfg.User = u.User.Username()
	cfg.Passwd, _ = u.User.Password()
	cfg.Net = "tcp"
	cfg.Addr = u.Host
	cfg.DBName = u.Path[min(1, len(u.Path)):]
	cfg.Timeout = 5 * time.Second
	return cfg.FormatDSN(), nil
}

var db *sql.DB

type orderIn struct {
	SKU *string `json:"sku"`
	Qty *int    `json:"qty"`
}

func writeJSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(v)
}

func fail(w http.ResponseWriter, status int, detail string) {
	writeJSON(w, status, map[string]string{"detail": detail})
}

func healthz(w http.ResponseWriter, r *http.Request) {
	if _, err := db.ExecContext(r.Context(), "SELECT 1"); err != nil {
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
	res, err := db.ExecContext(r.Context(), "INSERT INTO orders (sku, qty, shipping_status) VALUES (?, ?, 'new')", *in.SKU, *in.Qty)
	if err != nil {
		log.Printf("insert order: %v", err)
		fail(w, http.StatusInternalServerError, "insert failed")
		return
	}
	id, err := res.LastInsertId()
	if err != nil {
		log.Printf("insert order id: %v", err)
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
	var (
		sku    string
		qty    int
		status sql.NullString
	)
	err = db.QueryRowContext(r.Context(), "SELECT id, sku, qty, shipping_status FROM orders WHERE id = ?", id).Scan(&id, &sku, &qty, &status)
	if errors.Is(err, sql.ErrNoRows) {
		fail(w, http.StatusNotFound, "not found")
		return
	}
	if err != nil {
		log.Printf("read order: %v", err)
		fail(w, http.StatusInternalServerError, "read failed")
		return
	}
	var st any
	if status.Valid {
		st = status.String
	}
	writeJSON(w, http.StatusOK, map[string]any{"id": id, "sku": sku, "qty": qty, "shippingStatus": st, "version": version})
}

func main() {
	d, err := dsn(os.Getenv("DATABASE_URL"))
	if err != nil {
		log.Fatal(err)
	}
	if db, err = sql.Open("mysql", d); err != nil {
		log.Fatal(err)
	}
	// Short-lived connections: the lab restores snapshots and terminates sessions, so a pooled
	// connection must not outlive a restore.
	db.SetConnMaxLifetime(2 * time.Second)
	db.SetMaxIdleConns(2)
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
