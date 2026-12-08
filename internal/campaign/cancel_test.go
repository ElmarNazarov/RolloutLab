package campaign

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/rolloutlab/rolloutlab/internal/domain"
)

// RL-NFR-10, RL-FR-34: a cancelled or expired context ends RunToCompletion with the context error
// instead of re-claiming the target campaign forever (local CLI Ctrl-C and --timeout).
func TestRunToCompletionStopsOnCancelledContext(t *testing.T) {
	e := bareEngine(t)
	rel := importWarehouse(t, e)
	c := putCampaign(t, e, &Campaign{Release: rel.ID, State: domain.StateQueued, Mode: "model"})
	for name, mk := range map[string]func() (context.Context, context.CancelFunc){
		"cancelled": func() (context.Context, context.CancelFunc) {
			ctx, cancel := context.WithCancel(context.Background())
			cancel()
			return ctx, cancel
		},
		"deadline": func() (context.Context, context.CancelFunc) {
			return context.WithTimeout(context.Background(), time.Nanosecond)
		},
	} {
		t.Run(name, func(t *testing.T) {
			ctx, cancel := mk()
			defer cancel()
			done := make(chan error, 1)
			go func() {
				got, err := e.RunToCompletion(ctx, c.Project, c.ID)
				if err == nil && got != nil {
					// A campaign that is already terminal or waiting may be returned; a running one must not.
					if !got.State.Terminal() && got.State != domain.StateWaitingApproval && got.State != domain.StateWaitingInput {
						err = errors.New("returned a non-terminal campaign without error")
					}
				}
				done <- err
			}()
			select {
			case err := <-done:
				if !errors.Is(err, context.Canceled) && !errors.Is(err, context.DeadlineExceeded) {
					t.Fatalf("want context error, got %v", err)
				}
			case <-time.After(10 * time.Second):
				t.Fatal("RunToCompletion did not return after its context ended")
			}
		})
	}
}

// RL-FR-26, RL-FR-27: the conflict for a revoked bundle carries the revocation reason as a structured
// field for every Engine.Bundle caller (REST, MCP, stored replay), not only in the message text.
func TestRevokedBundleConflictCarriesReason(t *testing.T) {
	e := bareEngine(t)
	r := testRun(t, e, importWarehouse(t, e))
	ctx := context.Background()
	r.res.Verdict = domain.VerdictTestedPass
	if err := r.packageBundle(ctx); err != nil {
		t.Fatal(err)
	}
	id := r.c.BundleID
	if id == "" {
		t.Fatal("no bundle")
	}
	if _, err := e.mutate(ctx, testProject, r.c.ID, func(x *Campaign) error { x.CancelRequested = true; return nil }); err != nil {
		t.Fatal(err)
	}
	e.afterRun(ctx, ctx, r, context.Canceled)
	_, _, err := e.Bundle(ctx, testProject, id)
	var de *domain.Error
	if !errors.As(err, &de) || de.Code != domain.CodeConflict {
		t.Fatalf("want conflict, got %v", err)
	}
	if de.Fields["revoked"] == "" {
		t.Fatalf("conflict has no fields.revoked: %+v", de)
	}
}
