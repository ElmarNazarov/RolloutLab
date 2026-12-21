// umami v2.11.0 (88da20ea7f9e34a3d09cf8503ae09bff63b254bc) website-event writes and reads, served
// by the RolloutBench harness (benchmarks/oss/harness).
//
// insertEvent is the statement Prisma issues for prisma.client.websiteEvent.create in
// src/queries/analytics/events/saveEvent.ts at this revision (_upstream/new/...): v2.11.0 adds
// visit_id. visitID mirrors upstream's uuid(sessionId, visitSalt()): the same session within the
// same hour gets the same visit. selectEvent is a harness read path over the same table that reads
// visit_id like the v2.11.0 analytics queries do.
//
// Derived from umami (MIT, Copyright (c) 2022 Umami Software, Inc.); see ../../NOTICE.
package main

import (
	"context"
	"crypto/sha256"
	"fmt"
	"net/http"
	"time"

	"rolloutlab.bench/oss/harness"
)

const version = "v2.11.0"

const (
	insertEvent = `INSERT INTO website_event (event_id, website_id, session_id, visit_id, url_path, event_type, event_name) VALUES ($1, $2, $3, $4, $5, $6, $7)`
	selectEvent = `SELECT event_id, website_id, session_id, visit_id, url_path FROM website_event WHERE event_id = $1`
)

type eventIn struct {
	WebsiteID string `json:"website_id"`
	SessionID string `json:"session_id"`
	URLPath   string `json:"url_path"`
}

func visitID(sessionID string, now time.Time) string {
	h := sha256.Sum256([]byte(sessionID + "|" + now.UTC().Format("2006-01-02T15")))
	h[6] = h[6]&0x0f | 0x50
	h[8] = h[8]&0x3f | 0x80
	return fmt.Sprintf("%x-%x-%x-%x-%x", h[0:4], h[4:6], h[6:8], h[8:10], h[10:16])
}

func createEvent(w http.ResponseWriter, r *http.Request) {
	var in eventIn
	if !harness.Decode(w, r, &in) {
		return
	}
	// /api/send rejects a payload without a valid website and URL with 400.
	if !harness.IsUUID(in.WebsiteID) || !harness.IsUUID(in.SessionID) || in.URLPath == "" {
		harness.Fail(w, http.StatusBadRequest, "website_id, session_id and url_path are required")
		return
	}
	c, err := harness.Conn(r.Context())
	if err != nil {
		harness.DBError(w, "connect", err)
		return
	}
	defer c.Close(context.Background())
	id, visit := harness.UUID(), visitID(in.SessionID, time.Now())
	// EVENT_TYPE.pageView = 1, eventName null for a page view.
	if _, err := c.Exec(r.Context(), insertEvent, id, in.WebsiteID, in.SessionID, visit, in.URLPath, 1, nil); err != nil {
		harness.DBError(w, "write website_event", err)
		return
	}
	harness.JSON(w, http.StatusCreated, map[string]any{"id": id, "website_id": in.WebsiteID, "session_id": in.SessionID, "visit_id": visit, "url_path": in.URLPath, "version": version})
}

func getEvent(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	if !harness.IsUUID(id) {
		harness.Fail(w, http.StatusNotFound, "not found")
		return
	}
	c, err := harness.Conn(r.Context())
	if err != nil {
		harness.DBError(w, "connect", err)
		return
	}
	defer c.Close(context.Background())
	var eventID, websiteID, sessionID, urlPath string
	var visit *string // NULL for rows written before the backfill
	if err := c.QueryRow(r.Context(), selectEvent, id).Scan(&eventID, &websiteID, &sessionID, &visit, &urlPath); err != nil {
		harness.DBError(w, "read website_event", err)
		return
	}
	harness.JSON(w, http.StatusOK, map[string]any{"id": eventID, "website_id": websiteID, "session_id": sessionID, "visit_id": visit, "url_path": urlPath, "version": version})
}

func main() {
	harness.Serve(version, func(mux *http.ServeMux) {
		mux.HandleFunc("POST /events", createEvent)
		mux.HandleFunc("GET /events/{id}", getEvent)
	})
}
