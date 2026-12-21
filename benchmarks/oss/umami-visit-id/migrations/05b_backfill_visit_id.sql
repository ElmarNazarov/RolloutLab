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
