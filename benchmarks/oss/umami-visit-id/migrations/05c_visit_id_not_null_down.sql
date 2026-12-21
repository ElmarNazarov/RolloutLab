-- Approved reverse of 05c (written for the rehearsal, not upstream): drops the constraint and the
-- indexes; no data changes. Apache-2.0 (RolloutLab).
DROP INDEX "website_event_website_id_visit_id_created_at_idx";
DROP INDEX "website_event_visit_id_idx";
ALTER TABLE "website_event" ALTER COLUMN "visit_id" DROP NOT NULL;
