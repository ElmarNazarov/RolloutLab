-- rolloutlab: statements 3-5 of umami db/postgresql/migrations/05_add_visit_id/migration.sql at v2.11.0
-- rolloutlab: (88da20ea7f9e34a3d09cf8503ae09bff63b254bc), copied verbatim. MIT, Copyright (c) 2022
-- rolloutlab: Umami Software, Inc.; see ../NOTICE.
-- rolloutlab-source: new db/postgresql/migrations/05_add_visit_id/migration.sql
ALTER TABLE "website_event" ALTER COLUMN "visit_id" SET NOT NULL;

-- CreateIndex
CREATE INDEX "website_event_visit_id_idx" ON "website_event"("visit_id");

-- CreateIndex
CREATE INDEX "website_event_website_id_visit_id_created_at_idx" ON "website_event"("website_id", "visit_id", "created_at");
