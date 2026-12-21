// miniflux 329307189a02fcdf33f33bead0a406a857f425a7 API-key statements, served by the RolloutBench harness
// (benchmarks/oss/harness).
//
// apiKeyExists, listAPIKeys and createAPIKey are copied verbatim from internal/storage/api_key.go at
// this revision (_upstream/old/internal/storage/api_key.go: APIKeyExists, APIKeys, CreateAPIKey).
// selectAPIKey is a harness read path (miniflux lists keys per user) with the column list of APIKeys.
// The routes stand in for the key form and list of the web UI (internal/ui/api_key_*.go).
//
// Derived from miniflux (Apache-2.0, Copyright The Miniflux Authors); see ../../NOTICE.
package main

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"net/http"
	"strconv"
	"time"

	"rolloutlab.bench/oss/harness"
)

const version = "329307189a02"

const (
	apiKeyExists = `SELECT true FROM api_keys WHERE user_id=$1 AND lower(description)=lower($2) LIMIT 1`
	listAPIKeys  = `
		SELECT
			id, user_id, token, description, last_used_at, created_at
		FROM
			api_keys
		WHERE
			user_id=$1
		ORDER BY description ASC
	`
	createAPIKey = `
		INSERT INTO api_keys
			(user_id, token, description)
		VALUES
			($1, $2, $3)
		RETURNING
			id, user_id, token, description, last_used_at, created_at
	`
	selectAPIKey = `SELECT id, user_id, token, description, last_used_at, created_at FROM api_keys WHERE id=$1`
)

type apiKey struct {
	ID          int64      `json:"id"`
	UserID      int64      `json:"user_id"`
	Token       string     `json:"token"`
	Description string     `json:"description"`
	LastUsedAt  *time.Time `json:"last_used_at"`
	CreatedAt   time.Time  `json:"created_at"`
}

// randomHex mirrors crypto.GenerateRandomStringHex.
func randomHex(n int) string {
	b := make([]byte, n)
	_, _ = rand.Read(b)
	return hex.EncodeToString(b)
}

func createKey(w http.ResponseWriter, r *http.Request) {
	var in struct {
		UserID      json.Number `json:"user_id"`
		Description json.Number `json:"description"`
	}
	if !harness.Decode(w, r, &in) {
		return
	}
	userID, err := in.UserID.Int64()
	if err != nil || in.Description == "" {
		harness.Fail(w, http.StatusBadRequest, "user_id and description are required")
		return
	}
	description := in.Description.String()
	c, err := harness.Conn(r.Context())
	if err != nil {
		harness.DBError(w, "connect", err)
		return
	}
	defer c.Close(context.Background())
	var exists bool
	_ = c.QueryRow(r.Context(), apiKeyExists, userID, description).Scan(&exists)
	if exists {
		harness.Fail(w, http.StatusBadRequest, "this API Key already exists")
		return
	}
	k := apiKey{}
	err = c.QueryRow(r.Context(), createAPIKey, userID, randomHex(32), description).Scan(&k.ID, &k.UserID, &k.Token, &k.Description, &k.LastUsedAt, &k.CreatedAt)
	if err != nil {
		harness.DBError(w, "create API key", err)
		return
	}
	harness.JSON(w, http.StatusCreated, map[string]any{"id": k.ID, "user_id": k.UserID, "description": k.Description, "token": k.Token, "version": version})
}

func getKey(w http.ResponseWriter, r *http.Request) {
	id, err := strconv.ParseInt(r.PathValue("id"), 10, 64)
	if err != nil {
		harness.Fail(w, http.StatusNotFound, "not found")
		return
	}
	c, err := harness.Conn(r.Context())
	if err != nil {
		harness.DBError(w, "connect", err)
		return
	}
	defer c.Close(context.Background())
	k := apiKey{}
	if err := c.QueryRow(r.Context(), selectAPIKey, id).Scan(&k.ID, &k.UserID, &k.Token, &k.Description, &k.LastUsedAt, &k.CreatedAt); err != nil {
		harness.DBError(w, "read API key", err)
		return
	}
	harness.JSON(w, http.StatusOK, map[string]any{"id": k.ID, "user_id": k.UserID, "description": k.Description, "token": k.Token, "version": version})
}

func listKeys(w http.ResponseWriter, r *http.Request) {
	userID, err := strconv.ParseInt(r.PathValue("user_id"), 10, 64)
	if err != nil {
		harness.Fail(w, http.StatusNotFound, "not found")
		return
	}
	c, err := harness.Conn(r.Context())
	if err != nil {
		harness.DBError(w, "connect", err)
		return
	}
	defer c.Close(context.Background())
	rows, err := c.Query(r.Context(), listAPIKeys, userID)
	if err != nil {
		harness.DBError(w, "list API keys", err)
		return
	}
	defer rows.Close()
	keys := []apiKey{}
	for rows.Next() {
		k := apiKey{}
		if err := rows.Scan(&k.ID, &k.UserID, &k.Token, &k.Description, &k.LastUsedAt, &k.CreatedAt); err != nil {
			harness.DBError(w, "list API keys", err)
			return
		}
		keys = append(keys, k)
	}
	if err := rows.Err(); err != nil {
		harness.DBError(w, "list API keys", err)
		return
	}
	harness.JSON(w, http.StatusOK, map[string]any{"keys": keys, "version": version})
}

func main() {
	harness.Serve(version, func(mux *http.ServeMux) {
		mux.HandleFunc("POST /keys", createKey)
		mux.HandleFunc("GET /keys/{id}", getKey)
		mux.HandleFunc("GET /users/{user_id}/keys", listKeys)
	})
}
