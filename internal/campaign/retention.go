package campaign

import (
	"context"
	"fmt"
	"slices"
	"time"

	"github.com/rolloutlab/rolloutlab/internal/domain"
	"github.com/rolloutlab/rolloutlab/internal/storage"
)

// DefaultEvidenceDays is the evidence retention when the policy sets none (Master §17: 30 days of
// sanitized evidence).
const DefaultEvidenceDays = 30

// evidenceKinds are the per-campaign records derived from lab runs. Artifact deletion removes them;
// the campaign record itself, its candidates, plan and audit trail stay (RL-FR-34).
var evidenceKinds = []storage.Kind{storage.KindCandidateRun, storage.KindTransition, storage.KindInvariantResult,
	storage.KindRecoveryTrial, storage.KindCounterexample}

// SetLegalHold places or releases a legal hold on a finished campaign's artifacts (RL-FR-34). A
// hold blocks DeleteArtifacts and the retention sweep. It is audited.
func (e *Engine) SetLegalHold(ctx context.Context, project, id string, hold bool, by, reason string) (*Campaign, error) {
	c, err := e.mutate(ctx, project, id, func(c *Campaign) error {
		if c.ArtifactsDeleted != nil {
			return domain.E(domain.CodeConflict, "artifacts of campaign %s were already deleted", c.ID)
		}
		if hold {
			c.LegalHold = &Hold{By: by, Reason: reason, At: domain.Now()}
		} else {
			c.LegalHold = nil
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	action := "artifacts.legal-hold.release"
	if hold {
		action = "artifacts.legal-hold.set"
	}
	_ = e.audit(ctx, project, by, action, c.ID+" "+reason)
	return c, nil
}

// DeleteArtifacts deletes the evidence of a finished campaign (RL-FR-34): the result document, lab
// traces and bundle archives in CAS, the per-campaign evidence records, and the data of its events.
// Its bundles are revoked. State, verdict, summary, history and the audit trail stay. It is refused
// while the campaign runs or is under legal hold, and is idempotent: a repeated call retries any CAS
// blob that could not be removed. Release inputs and the plan are not touched.
func (e *Engine) DeleteArtifacts(ctx context.Context, project, id, by, reason string) (*Campaign, error) {
	c, _, err := e.Get(ctx, project, id)
	if err != nil {
		return nil, err
	}
	if c.ArtifactsDeleted == nil {
		if !c.State.Terminal() {
			return nil, domain.E(domain.CodeConflict, "campaign %s is %s; cancel it before deleting its artifacts", c.ID, c.State)
		}
		if c.LegalHold != nil {
			return nil, domain.E(domain.CodePolicyDenied, "campaign %s is under legal hold (%s)", c.ID, c.LegalHold.Reason)
		}
		blobs, err := e.evidenceBlobs(ctx, c)
		if err != nil {
			return nil, err
		}
		// Unlink first, delete after: a crash in between leaves orphan blobs listed as pending,
		// never a campaign that points at deleted evidence.
		c, err = e.mutate(ctx, project, id, func(x *Campaign) error {
			if x.ArtifactsDeleted != nil {
				return nil
			}
			if x.LegalHold != nil {
				return domain.E(domain.CodePolicyDenied, "campaign %s is under legal hold (%s)", x.ID, x.LegalHold.Reason)
			}
			x.ArtifactsDeleted = &ArtifactDeletion{By: by, Reason: reason, At: domain.Now(), Pending: blobs}
			x.ResultDigest, x.BundleID = "", ""
			return nil
		})
		if err != nil {
			return nil, err
		}
		_ = e.audit(ctx, project, by, "artifacts.delete", fmt.Sprintf("%s %s (%d blobs)", c.ID, reason, len(blobs)))
	}
	return e.finishDeletion(ctx, c)
}

// finishDeletion revokes the campaign's bundles, removes its evidence records, redacts its events
// and deletes the pending blobs, then records what is still pending.
func (e *Engine) finishDeletion(ctx context.Context, c *Campaign) (*Campaign, error) {
	bundles, err := e.listAll(ctx, storage.KindBundle, c.Project, c.ID)
	if err != nil {
		return nil, err
	}
	for _, rec := range bundles {
		if err := e.revokeBundle(ctx, c.Project, rec.ID, "the artifacts of campaign "+c.ID+" were deleted"); err != nil && !storage.IsNotFound(err) {
			return nil, err
		}
	}
	for _, k := range evidenceKinds {
		recs, err := e.listAll(ctx, k, c.Project, c.ID)
		if err != nil {
			return nil, err
		}
		for _, rec := range recs {
			if err := e.Store.Delete(ctx, k, c.Project, rec.ID); err != nil && !storage.IsNotFound(err) {
				return nil, err
			}
		}
	}
	if _, err := e.Store.RedactEvents(ctx, c.Project, c.ID); err != nil {
		return nil, err
	}
	var left []string
	for _, d := range c.ArtifactsDeleted.Pending {
		if shared, err := e.blobShared(ctx, c, d); err != nil || shared {
			if err != nil {
				left = append(left, d)
			}
			continue
		}
		if err := e.CAS.Delete(ctx, d); err != nil && !storage.IsNotFound(err) {
			left = append(left, d)
		}
	}
	if slices.Equal(left, c.ArtifactsDeleted.Pending) {
		return c, nil
	}
	return e.mutate(ctx, c.Project, c.ID, func(x *Campaign) error {
		if x.ArtifactsDeleted != nil {
			x.ArtifactsDeleted.Pending = left
		}
		return nil
	})
}

// evidenceBlobs lists the CAS digests that hold the campaign's evidence: its result, the lab traces
// the result references, and the archives of its bundles.
func (e *Engine) evidenceBlobs(ctx context.Context, c *Campaign) ([]string, error) {
	set := map[string]bool{}
	if c.ResultDigest != "" {
		set[c.ResultDigest] = true
		res, err := e.Result(ctx, c)
		if err != nil && !storage.IsNotFound(err) {
			return nil, err
		}
		if res != nil {
			for _, cr := range res.Candidates {
				for _, r := range cr.Runs {
					if storage.ValidDigest(r.TraceRef) {
						set[r.TraceRef] = true
					}
				}
			}
		}
	}
	bundles, err := e.listAll(ctx, storage.KindBundle, c.Project, c.ID)
	if err != nil {
		return nil, err
	}
	for _, rec := range bundles {
		var br BundleRecord
		if err := rec.Decode(&br); err == nil && storage.ValidDigest(br.Digest) {
			set[br.Digest] = true
		}
	}
	out := make([]string, 0, len(set))
	for d := range set {
		out = append(out, d)
	}
	slices.Sort(out)
	return out, nil
}

// blobShared reports whether another campaign's bundle record still names the digest. Results and
// traces carry campaign and lab ids, so only an identical bundle archive could be shared.
func (e *Engine) blobShared(ctx context.Context, c *Campaign, d string) (bool, error) {
	recs, _, err := e.Store.List(ctx, storage.KindBundle, c.Project, storage.ListQuery{Hash: d, Limit: 10})
	if err != nil {
		return false, err
	}
	for _, r := range recs {
		if r.Parent != c.ID {
			return true, nil
		}
	}
	return false, nil
}

// listAll pages through the records of a kind with the given parent.
func (e *Engine) listAll(ctx context.Context, kind storage.Kind, project, parent string) ([]storage.Record, error) {
	var out []storage.Record
	cursor := ""
	for {
		recs, next, err := e.Store.List(ctx, kind, project, storage.ListQuery{Parent: parent, Cursor: cursor, Limit: 200})
		if err != nil {
			return nil, err
		}
		out = append(out, recs...)
		if next == "" || len(recs) == 0 {
			return out, nil
		}
		cursor = next
	}
}

// retainUntil is when a finished campaign's evidence expires.
func retainUntil(c *Campaign) time.Time {
	if !c.RetainUntil.IsZero() {
		return c.RetainUntil
	}
	return c.UpdatedAt.Add(DefaultEvidenceDays * 24 * time.Hour)
}

// SweepRetention deletes the evidence of finished campaigns whose retention expired at now, in all
// projects, skipping campaigns under legal hold; it also retries pending blob deletions. It returns
// the number of campaigns whose artifacts it deleted (RL-FR-34).
func (e *Engine) SweepRetention(ctx context.Context, now time.Time) (int, error) {
	projects, err := e.Store.ListAllProjects(ctx)
	if err != nil {
		return 0, err
	}
	n := 0
	var firstErr error
	for _, p := range projects {
		cursor := ""
		for {
			recs, next, err := e.Store.List(ctx, storage.KindCampaign, p.ID, storage.ListQuery{Cursor: cursor, Limit: 200})
			if err != nil {
				return n, err
			}
			for _, rec := range recs {
				var c Campaign
				if rec.Decode(&c) != nil || !c.State.Terminal() || c.LegalHold != nil {
					continue
				}
				if c.ArtifactsDeleted != nil {
					if len(c.ArtifactsDeleted.Pending) > 0 {
						_, _ = e.finishDeletion(ctx, &c)
					}
					continue
				}
				if c.ResultDigest == "" || now.Before(retainUntil(&c)) {
					continue
				}
				if _, err := e.DeleteArtifacts(ctx, c.Project, c.ID, "system:retention", fmt.Sprintf("retention expired %s", retainUntil(&c).Format(time.RFC3339))); err != nil {
					if firstErr == nil {
						firstErr = err
					}
					continue
				}
				n++
			}
			if next == "" || len(recs) == 0 {
				break
			}
			cursor = next
		}
	}
	return n, firstErr
}
