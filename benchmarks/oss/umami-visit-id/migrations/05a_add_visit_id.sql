-- rolloutlab: statement 1 of umami db/postgresql/migrations/05_add_visit_id/migration.sql at v2.11.0
-- rolloutlab: (88da20ea7f9e34a3d09cf8503ae09bff63b254bc), copied verbatim; the upstream file runs
-- rolloutlab: statements 1-5 as one migration. MIT, Copyright (c) 2022 Umami Software, Inc.; see ../NOTICE.
-- rolloutlab-source: new db/postgresql/migrations/05_add_visit_id/migration.sql
-- AlterTable
ALTER TABLE "website_event" ADD COLUMN "visit_id" UUID NULL;
