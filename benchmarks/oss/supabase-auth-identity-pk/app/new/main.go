// supabase auth v2.116.0 (d8ec8015e50f6199786a9e5f05589888fa8862be) identity statements, served by the RolloutBench
// harness (benchmarks/oss/harness).
//
// The statements are the ones gobuffalo/pop issues for the Identity model of this revision
// (_upstream/new/internal/models/identity.go): insertIdentity for tx.Create(identity) (all struct
// columns, id generated as a UUID by pop), findIdentity for
// FindIdentityByIdAndProvider (provider_id = ? AND provider = ?). The routes stand in for the
// OAuth callback that links an identity and for the identity lookup.
//
// Derived from supabase auth (MIT, Copyright (c) 2021-2025 Supabase); see ../../NOTICE.
package main

import (
	"context"
	"encoding/json"
	"net/http"
	"time"

	"rolloutlab.bench/oss/harness"
)

const version = "v2.116.0"

const (
	insertIdentity = `INSERT INTO identities (created_at, id, identity_data, last_sign_in_at, provider, provider_id, updated_at, user_id) VALUES ($1, $2, $3, $4, $5, $6, $7, $8)`
	findIdentity   = `SELECT created_at, id, identity_data, last_sign_in_at, provider, provider_id, updated_at, user_id FROM identities WHERE provider_id = $1 AND provider = $2 LIMIT 1`
)

type identityIn struct {
	UserID   string `json:"user_id"`
	Provider string `json:"provider"`
}

func link(w http.ResponseWriter, r *http.Request) {
	var in identityIn
	if !harness.Decode(w, r, &in) {
		return
	}
	if !harness.IsUUID(in.UserID) || in.Provider == "" {
		harness.Fail(w, http.StatusBadRequest, "user_id and provider are required")
		return
	}
	c, err := harness.Conn(r.Context())
	if err != nil {
		harness.DBError(w, "connect", err)
		return
	}
	defer c.Close(context.Background())
	// The provider subject ("sub" claim) comes from the identity provider; the harness makes one up.
	sub := "sub-" + harness.UUID()
	data, _ := json.Marshal(map[string]string{"sub": sub})
	now := time.Now().UTC()
	id := harness.UUID()
	if _, err := c.Exec(r.Context(), insertIdentity, now, id, data, now, in.Provider, sub, now, in.UserID); err != nil {
		harness.DBError(w, "link identity", err)
		return
	}
	// identity_id is the new primary key; id stays the provider subject for client compatibility.
	harness.JSON(w, http.StatusCreated, map[string]any{"id": sub, "identity_id": id, "provider": in.Provider, "user_id": in.UserID, "version": version})
}

func find(w http.ResponseWriter, r *http.Request) {
	c, err := harness.Conn(r.Context())
	if err != nil {
		harness.DBError(w, "connect", err)
		return
	}
	defer c.Close(context.Background())
	var createdAt, updatedAt, lastSignIn *time.Time
	var data []byte
	var provider, userID string
	var id, providerID string
	err = c.QueryRow(r.Context(), findIdentity, r.PathValue("id"), r.PathValue("provider")).Scan(&createdAt, &id, &data, &lastSignIn, &provider, &providerID, &updatedAt, &userID)
	if err != nil {
		harness.DBError(w, "find identity", err)
		return
	}
	harness.JSON(w, http.StatusOK, map[string]any{"id": providerID, "identity_id": id, "provider": provider, "user_id": userID, "version": version})
}

func main() {
	harness.Serve(version, func(mux *http.ServeMux) {
		mux.HandleFunc("POST /identities", link)
		mux.HandleFunc("GET /identities/{provider}/{id}", find)
	})
}
