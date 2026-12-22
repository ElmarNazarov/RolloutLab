-- rolloutbench migration add_visit_id (expand, migrations/05a_add_visit_id.sql)
-- rolloutlab: statement 1 of umami db/postgresql/migrations/05_add_visit_id/migration.sql at v2.11.0
-- rolloutlab: (88da20ea7f9e34a3d09cf8503ae09bff63b254bc), copied verbatim; the upstream file runs
-- rolloutlab: statements 1-5 as one migration. MIT, Copyright (c) 2022 Umami Software, Inc.; see ../NOTICE.
-- rolloutlab-source: new db/postgresql/migrations/05_add_visit_id/migration.sql
-- AlterTable
ALTER TABLE "website_event" ADD COLUMN "visit_id" UUID NULL;
-- rolloutbench migration backfill_visit_id (backfill, migrations/05b_backfill_visit_id.sql)
-- rolloutlab: statement 2 of umami db/postgresql/migrations/05_add_visit_id/migration.sql at v2.11.0
-- rolloutlab: (88da20ea7f9e34a3d09cf8503ae09bff63b254bc), copied verbatim. MIT, Copyright (c) 2022
-- rolloutlab: Umami Software, Inc.; see ../NOTICE. Rows whose created_at is NULL get no visit_id.
-- rolloutlab-source: new db/postgresql/migrations/05_add_visit_id/migration.sql
UPDATE "website_event" we
SET visit_id = a.uuid
FROM (SELECT DISTINCT
        s.session_id,
        s.visit_time,
        gen_random_uuid() uuid
    FROM (SELECT DISTINCT session_id,
            date_trunc('hour', created_at) visit_time
        FROM "website_event") s) a
WHERE we.session_id = a.session_id 
    and date_trunc('hour', we.created_at) = a.visit_time;
-- rolloutbench migration visit_id_not_null (contract, migrations/05c_visit_id_not_null.sql)
-- rolloutlab: statements 3-5 of umami db/postgresql/migrations/05_add_visit_id/migration.sql at v2.11.0
-- rolloutlab: (88da20ea7f9e34a3d09cf8503ae09bff63b254bc), copied verbatim. MIT, Copyright (c) 2022
-- rolloutlab: Umami Software, Inc.; see ../NOTICE.
-- rolloutlab-source: new db/postgresql/migrations/05_add_visit_id/migration.sql
ALTER TABLE "website_event" ALTER COLUMN "visit_id" SET NOT NULL;

-- CreateIndex
CREATE INDEX "website_event_visit_id_idx" ON "website_event"("visit_id");

-- CreateIndex
CREATE INDEX "website_event_website_id_visit_id_created_at_idx" ON "website_event"("website_id", "visit_id", "created_at");
