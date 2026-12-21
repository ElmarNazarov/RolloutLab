// umami v2.10.2 (a2245efa2defba71990fac3ece78e048e79729a0) website-event writes and reads, served
// by the RolloutBench harness (benchmarks/oss/harness).
//
// insertEvent is the statement Prisma issues for prisma.client.websiteEvent.create in
// src/queries/analytics/events/saveEvent.ts at this revision (_upstream/old/...): the columns of the
// fields set there; urlQuery, referrer* and pageTitle are omitted because the harness sends none of
// them (Prisma leaves undefined fields out). selectEvent is a harness read path over the same table
// (umami reads events through its analytics queries); it reads only columns of this revision.
//
// Derived from umami (MIT, Copyright (c) 2022 Umami Software, Inc.); see ../../NOTICE.
package main

import (
	"context"
	"net/http"

	"rolloutlab.bench/oss/harness"
)

const version = "v2.10.2"

const (
	insertEvent = `INSERT INTO website_event (event_id, website_id, session_id, url_path, event_type, event_name) VALUES ($1, $2, $3, $4, $5, $6)`
	selectEvent = `SELECT event_id, website_id, session_id, url_path FROM website_event WHERE event_id = $1`
)

type eventIn struct {
	WebsiteID string `json:"website_id"`
	SessionID string `json:"session_id"`
	URLPath   string `json:"url_path"`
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
	id := harness.UUID()
	// EVENT_TYPE.pageView = 1, eventName null for a page view.
	if _, err := c.Exec(r.Context(), insertEvent, id, in.WebsiteID, in.SessionID, in.URLPath, 1, nil); err != nil {
		harness.DBError(w, "write website_event", err)
		return
	}
	harness.JSON(w, http.StatusCreated, map[string]any{"id": id, "website_id": in.WebsiteID, "session_id": in.SessionID, "url_path": in.URLPath, "version": version})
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
	if err := c.QueryRow(r.Context(), selectEvent, id).Scan(&eventID, &websiteID, &sessionID, &urlPath); err != nil {
		harness.DBError(w, "read website_event", err)
		return
	}
	harness.JSON(w, http.StatusOK, map[string]any{"id": eventID, "website_id": websiteID, "session_id": sessionID, "url_path": urlPath, "version": version})
}

func main() {
	harness.Serve(version, func(mux *http.ServeMux) {
		mux.HandleFunc("POST /events", createEvent)
		mux.HandleFunc("GET /events/{id}", getEvent)
	})
}
