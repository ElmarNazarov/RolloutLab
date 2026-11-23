-- +goose Up
-- Metadata schema v1 (§7). Every entity is project scoped; documents are JSONB with explicit
-- indexed columns. FKs to projects are RESTRICT: projects are never deleted implicitly.

CREATE TABLE projects (
    id          text PRIMARY KEY,
    project_id  text NOT NULL,
    status      text NOT NULL DEFAULT '',
    key         text NOT NULL DEFAULT '',
    hash        text NOT NULL DEFAULT '',
    parent      text NOT NULL DEFAULT '',
    version     bigint NOT NULL DEFAULT 1,
    created_at  timestamptz NOT NULL DEFAULT now(),
    updated_at  timestamptz NOT NULL DEFAULT now(),
    expires_at  timestamptz,
    doc         jsonb NOT NULL
);
CREATE UNIQUE INDEX projects_project_key_uq ON projects (project_id, key) WHERE key <> '';
CREATE INDEX projects_project_status_time_idx ON projects (project_id, status, created_at, id);
CREATE INDEX projects_project_parent_idx ON projects (project_id, parent) WHERE parent <> '';
CREATE INDEX projects_hash_idx ON projects (hash) WHERE hash <> '';

CREATE TABLE membership (
    id          text PRIMARY KEY,
    project_id  text NOT NULL,
    status      text NOT NULL DEFAULT '',
    key         text NOT NULL DEFAULT '',
    hash        text NOT NULL DEFAULT '',
    parent      text NOT NULL DEFAULT '',
    version     bigint NOT NULL DEFAULT 1,
    created_at  timestamptz NOT NULL DEFAULT now(),
    updated_at  timestamptz NOT NULL DEFAULT now(),
    expires_at  timestamptz,
    doc         jsonb NOT NULL
);
CREATE UNIQUE INDEX membership_project_key_uq ON membership (project_id, key) WHERE key <> '';
CREATE INDEX membership_project_status_time_idx ON membership (project_id, status, created_at, id);
CREATE INDEX membership_project_parent_idx ON membership (project_id, parent) WHERE parent <> '';
CREATE INDEX membership_hash_idx ON membership (hash) WHERE hash <> '';

CREATE TABLE service_principals (
    id          text PRIMARY KEY,
    project_id  text NOT NULL,
    status      text NOT NULL DEFAULT '',
    key         text NOT NULL DEFAULT '',
    hash        text NOT NULL DEFAULT '',
    parent      text NOT NULL DEFAULT '',
    version     bigint NOT NULL DEFAULT 1,
    created_at  timestamptz NOT NULL DEFAULT now(),
    updated_at  timestamptz NOT NULL DEFAULT now(),
    expires_at  timestamptz,
    doc         jsonb NOT NULL
);
CREATE UNIQUE INDEX service_principals_project_key_uq ON service_principals (project_id, key) WHERE key <> '';
CREATE INDEX service_principals_project_status_time_idx ON service_principals (project_id, status, created_at, id);
CREATE INDEX service_principals_project_parent_idx ON service_principals (project_id, parent) WHERE parent <> '';
CREATE INDEX service_principals_hash_idx ON service_principals (hash) WHERE hash <> '';

CREATE TABLE policies (
    id          text PRIMARY KEY,
    project_id  text NOT NULL,
    status      text NOT NULL DEFAULT '',
    key         text NOT NULL DEFAULT '',
    hash        text NOT NULL DEFAULT '',
    parent      text NOT NULL DEFAULT '',
    version     bigint NOT NULL DEFAULT 1,
    created_at  timestamptz NOT NULL DEFAULT now(),
    updated_at  timestamptz NOT NULL DEFAULT now(),
    expires_at  timestamptz,
    doc         jsonb NOT NULL
);
CREATE UNIQUE INDEX policies_project_key_uq ON policies (project_id, key) WHERE key <> '';
CREATE INDEX policies_project_status_time_idx ON policies (project_id, status, created_at, id);
CREATE INDEX policies_project_parent_idx ON policies (project_id, parent) WHERE parent <> '';
CREATE INDEX policies_hash_idx ON policies (hash) WHERE hash <> '';

CREATE TABLE integration_refs (
    id          text PRIMARY KEY,
    project_id  text NOT NULL,
    status      text NOT NULL DEFAULT '',
    key         text NOT NULL DEFAULT '',
    hash        text NOT NULL DEFAULT '',
    parent      text NOT NULL DEFAULT '',
    version     bigint NOT NULL DEFAULT 1,
    created_at  timestamptz NOT NULL DEFAULT now(),
    updated_at  timestamptz NOT NULL DEFAULT now(),
    expires_at  timestamptz,
    doc         jsonb NOT NULL
);
CREATE UNIQUE INDEX integration_refs_project_key_uq ON integration_refs (project_id, key) WHERE key <> '';
CREATE INDEX integration_refs_project_status_time_idx ON integration_refs (project_id, status, created_at, id);
CREATE INDEX integration_refs_project_parent_idx ON integration_refs (project_id, parent) WHERE parent <> '';
CREATE INDEX integration_refs_hash_idx ON integration_refs (hash) WHERE hash <> '';

CREATE TABLE approvals (
    id          text PRIMARY KEY,
    project_id  text NOT NULL,
    status      text NOT NULL DEFAULT '',
    key         text NOT NULL DEFAULT '',
    hash        text NOT NULL DEFAULT '',
    parent      text NOT NULL DEFAULT '',
    version     bigint NOT NULL DEFAULT 1,
    created_at  timestamptz NOT NULL DEFAULT now(),
    updated_at  timestamptz NOT NULL DEFAULT now(),
    expires_at  timestamptz,
    doc         jsonb NOT NULL
);
CREATE UNIQUE INDEX approvals_project_key_uq ON approvals (project_id, key) WHERE key <> '';
CREATE INDEX approvals_project_status_time_idx ON approvals (project_id, status, created_at, id);
CREATE INDEX approvals_project_parent_idx ON approvals (project_id, parent) WHERE parent <> '';
CREATE INDEX approvals_hash_idx ON approvals (hash) WHERE hash <> '';

CREATE TABLE source_revisions (
    id          text PRIMARY KEY,
    project_id  text NOT NULL,
    status      text NOT NULL DEFAULT '',
    key         text NOT NULL DEFAULT '',
    hash        text NOT NULL DEFAULT '',
    parent      text NOT NULL DEFAULT '',
    version     bigint NOT NULL DEFAULT 1,
    created_at  timestamptz NOT NULL DEFAULT now(),
    updated_at  timestamptz NOT NULL DEFAULT now(),
    expires_at  timestamptz,
    doc         jsonb NOT NULL
);
CREATE UNIQUE INDEX source_revisions_project_key_uq ON source_revisions (project_id, key) WHERE key <> '';
CREATE INDEX source_revisions_project_status_time_idx ON source_revisions (project_id, status, created_at, id);
CREATE INDEX source_revisions_project_parent_idx ON source_revisions (project_id, parent) WHERE parent <> '';
CREATE INDEX source_revisions_hash_idx ON source_revisions (hash) WHERE hash <> '';

CREATE TABLE inventories (
    id          text PRIMARY KEY,
    project_id  text NOT NULL,
    status      text NOT NULL DEFAULT '',
    key         text NOT NULL DEFAULT '',
    hash        text NOT NULL DEFAULT '',
    parent      text NOT NULL DEFAULT '',
    version     bigint NOT NULL DEFAULT 1,
    created_at  timestamptz NOT NULL DEFAULT now(),
    updated_at  timestamptz NOT NULL DEFAULT now(),
    expires_at  timestamptz,
    doc         jsonb NOT NULL
);
CREATE UNIQUE INDEX inventories_project_key_uq ON inventories (project_id, key) WHERE key <> '';
CREATE INDEX inventories_project_status_time_idx ON inventories (project_id, status, created_at, id);
CREATE INDEX inventories_project_parent_idx ON inventories (project_id, parent) WHERE parent <> '';
CREATE INDEX inventories_hash_idx ON inventories (hash) WHERE hash <> '';

CREATE TABLE contract_versions (
    id          text PRIMARY KEY,
    project_id  text NOT NULL,
    status      text NOT NULL DEFAULT '',
    key         text NOT NULL DEFAULT '',
    hash        text NOT NULL DEFAULT '',
    parent      text NOT NULL DEFAULT '',
    version     bigint NOT NULL DEFAULT 1,
    created_at  timestamptz NOT NULL DEFAULT now(),
    updated_at  timestamptz NOT NULL DEFAULT now(),
    expires_at  timestamptz,
    doc         jsonb NOT NULL
);
CREATE UNIQUE INDEX contract_versions_project_key_uq ON contract_versions (project_id, key) WHERE key <> '';
CREATE INDEX contract_versions_project_status_time_idx ON contract_versions (project_id, status, created_at, id);
CREATE INDEX contract_versions_project_parent_idx ON contract_versions (project_id, parent) WHERE parent <> '';
CREATE INDEX contract_versions_hash_idx ON contract_versions (hash) WHERE hash <> '';

CREATE TABLE registries (
    id          text PRIMARY KEY,
    project_id  text NOT NULL,
    status      text NOT NULL DEFAULT '',
    key         text NOT NULL DEFAULT '',
    hash        text NOT NULL DEFAULT '',
    parent      text NOT NULL DEFAULT '',
    version     bigint NOT NULL DEFAULT 1,
    created_at  timestamptz NOT NULL DEFAULT now(),
    updated_at  timestamptz NOT NULL DEFAULT now(),
    expires_at  timestamptz,
    doc         jsonb NOT NULL
);
CREATE UNIQUE INDEX registries_project_key_uq ON registries (project_id, key) WHERE key <> '';
CREATE INDEX registries_project_status_time_idx ON registries (project_id, status, created_at, id);
CREATE INDEX registries_project_parent_idx ON registries (project_id, parent) WHERE parent <> '';
CREATE INDEX registries_hash_idx ON registries (hash) WHERE hash <> '';

CREATE TABLE release_specs (
    id          text PRIMARY KEY,
    project_id  text NOT NULL,
    status      text NOT NULL DEFAULT '',
    key         text NOT NULL DEFAULT '',
    hash        text NOT NULL DEFAULT '',
    parent      text NOT NULL DEFAULT '',
    version     bigint NOT NULL DEFAULT 1,
    created_at  timestamptz NOT NULL DEFAULT now(),
    updated_at  timestamptz NOT NULL DEFAULT now(),
    expires_at  timestamptz,
    doc         jsonb NOT NULL
);
CREATE UNIQUE INDEX release_specs_project_key_uq ON release_specs (project_id, key) WHERE key <> '';
CREATE INDEX release_specs_project_status_time_idx ON release_specs (project_id, status, created_at, id);
CREATE INDEX release_specs_project_parent_idx ON release_specs (project_id, parent) WHERE parent <> '';
CREATE INDEX release_specs_hash_idx ON release_specs (hash) WHERE hash <> '';

CREATE TABLE graph_artifacts (
    id          text PRIMARY KEY,
    project_id  text NOT NULL,
    status      text NOT NULL DEFAULT '',
    key         text NOT NULL DEFAULT '',
    hash        text NOT NULL DEFAULT '',
    parent      text NOT NULL DEFAULT '',
    version     bigint NOT NULL DEFAULT 1,
    created_at  timestamptz NOT NULL DEFAULT now(),
    updated_at  timestamptz NOT NULL DEFAULT now(),
    expires_at  timestamptz,
    doc         jsonb NOT NULL
);
CREATE UNIQUE INDEX graph_artifacts_project_key_uq ON graph_artifacts (project_id, key) WHERE key <> '';
CREATE INDEX graph_artifacts_project_status_time_idx ON graph_artifacts (project_id, status, created_at, id);
CREATE INDEX graph_artifacts_project_parent_idx ON graph_artifacts (project_id, parent) WHERE parent <> '';
CREATE INDEX graph_artifacts_hash_idx ON graph_artifacts (hash) WHERE hash <> '';

CREATE TABLE candidates (
    id          text PRIMARY KEY,
    project_id  text NOT NULL,
    status      text NOT NULL DEFAULT '',
    key         text NOT NULL DEFAULT '',
    hash        text NOT NULL DEFAULT '',
    parent      text NOT NULL DEFAULT '',
    version     bigint NOT NULL DEFAULT 1,
    created_at  timestamptz NOT NULL DEFAULT now(),
    updated_at  timestamptz NOT NULL DEFAULT now(),
    expires_at  timestamptz,
    doc         jsonb NOT NULL
);
CREATE UNIQUE INDEX candidates_project_key_uq ON candidates (project_id, key) WHERE key <> '';
CREATE INDEX candidates_project_status_time_idx ON candidates (project_id, status, created_at, id);
CREATE INDEX candidates_project_parent_idx ON candidates (project_id, parent) WHERE parent <> '';
CREATE INDEX candidates_hash_idx ON candidates (hash) WHERE hash <> '';

CREATE TABLE campaigns (
    id          text PRIMARY KEY,
    project_id  text NOT NULL,
    status      text NOT NULL DEFAULT '',
    key         text NOT NULL DEFAULT '',
    hash        text NOT NULL DEFAULT '',
    parent      text NOT NULL DEFAULT '',
    version     bigint NOT NULL DEFAULT 1,
    created_at  timestamptz NOT NULL DEFAULT now(),
    updated_at  timestamptz NOT NULL DEFAULT now(),
    expires_at  timestamptz,
    doc         jsonb NOT NULL
);
CREATE UNIQUE INDEX campaigns_project_key_uq ON campaigns (project_id, key) WHERE key <> '';
CREATE INDEX campaigns_project_status_time_idx ON campaigns (project_id, status, created_at, id);
CREATE INDEX campaigns_project_parent_idx ON campaigns (project_id, parent) WHERE parent <> '';
CREATE INDEX campaigns_hash_idx ON campaigns (hash) WHERE hash <> '';

CREATE TABLE candidate_runs (
    id          text PRIMARY KEY,
    project_id  text NOT NULL,
    status      text NOT NULL DEFAULT '',
    key         text NOT NULL DEFAULT '',
    hash        text NOT NULL DEFAULT '',
    parent      text NOT NULL DEFAULT '',
    version     bigint NOT NULL DEFAULT 1,
    created_at  timestamptz NOT NULL DEFAULT now(),
    updated_at  timestamptz NOT NULL DEFAULT now(),
    expires_at  timestamptz,
    doc         jsonb NOT NULL
);
CREATE UNIQUE INDEX candidate_runs_project_key_uq ON candidate_runs (project_id, key) WHERE key <> '';
CREATE INDEX candidate_runs_project_status_time_idx ON candidate_runs (project_id, status, created_at, id);
CREATE INDEX candidate_runs_project_parent_idx ON candidate_runs (project_id, parent) WHERE parent <> '';
CREATE INDEX candidate_runs_hash_idx ON candidate_runs (hash) WHERE hash <> '';

CREATE TABLE transition_attempts (
    id          text PRIMARY KEY,
    project_id  text NOT NULL,
    status      text NOT NULL DEFAULT '',
    key         text NOT NULL DEFAULT '',
    hash        text NOT NULL DEFAULT '',
    parent      text NOT NULL DEFAULT '',
    version     bigint NOT NULL DEFAULT 1,
    created_at  timestamptz NOT NULL DEFAULT now(),
    updated_at  timestamptz NOT NULL DEFAULT now(),
    expires_at  timestamptz,
    doc         jsonb NOT NULL
);
CREATE UNIQUE INDEX transition_attempts_project_key_uq ON transition_attempts (project_id, key) WHERE key <> '';
CREATE INDEX transition_attempts_project_status_time_idx ON transition_attempts (project_id, status, created_at, id);
CREATE INDEX transition_attempts_project_parent_idx ON transition_attempts (project_id, parent) WHERE parent <> '';
CREATE INDEX transition_attempts_hash_idx ON transition_attempts (hash) WHERE hash <> '';

CREATE TABLE invariant_results (
    id          text PRIMARY KEY,
    project_id  text NOT NULL,
    status      text NOT NULL DEFAULT '',
    key         text NOT NULL DEFAULT '',
    hash        text NOT NULL DEFAULT '',
    parent      text NOT NULL DEFAULT '',
    version     bigint NOT NULL DEFAULT 1,
    created_at  timestamptz NOT NULL DEFAULT now(),
    updated_at  timestamptz NOT NULL DEFAULT now(),
    expires_at  timestamptz,
    doc         jsonb NOT NULL
);
CREATE UNIQUE INDEX invariant_results_project_key_uq ON invariant_results (project_id, key) WHERE key <> '';
CREATE INDEX invariant_results_project_status_time_idx ON invariant_results (project_id, status, created_at, id);
CREATE INDEX invariant_results_project_parent_idx ON invariant_results (project_id, parent) WHERE parent <> '';
CREATE INDEX invariant_results_hash_idx ON invariant_results (hash) WHERE hash <> '';

CREATE TABLE recovery_trials (
    id          text PRIMARY KEY,
    project_id  text NOT NULL,
    status      text NOT NULL DEFAULT '',
    key         text NOT NULL DEFAULT '',
    hash        text NOT NULL DEFAULT '',
    parent      text NOT NULL DEFAULT '',
    version     bigint NOT NULL DEFAULT 1,
    created_at  timestamptz NOT NULL DEFAULT now(),
    updated_at  timestamptz NOT NULL DEFAULT now(),
    expires_at  timestamptz,
    doc         jsonb NOT NULL
);
CREATE UNIQUE INDEX recovery_trials_project_key_uq ON recovery_trials (project_id, key) WHERE key <> '';
CREATE INDEX recovery_trials_project_status_time_idx ON recovery_trials (project_id, status, created_at, id);
CREATE INDEX recovery_trials_project_parent_idx ON recovery_trials (project_id, parent) WHERE parent <> '';
CREATE INDEX recovery_trials_hash_idx ON recovery_trials (hash) WHERE hash <> '';

CREATE TABLE counterexamples (
    id          text PRIMARY KEY,
    project_id  text NOT NULL,
    status      text NOT NULL DEFAULT '',
    key         text NOT NULL DEFAULT '',
    hash        text NOT NULL DEFAULT '',
    parent      text NOT NULL DEFAULT '',
    version     bigint NOT NULL DEFAULT 1,
    created_at  timestamptz NOT NULL DEFAULT now(),
    updated_at  timestamptz NOT NULL DEFAULT now(),
    expires_at  timestamptz,
    doc         jsonb NOT NULL
);
CREATE UNIQUE INDEX counterexamples_project_key_uq ON counterexamples (project_id, key) WHERE key <> '';
CREATE INDEX counterexamples_project_status_time_idx ON counterexamples (project_id, status, created_at, id);
CREATE INDEX counterexamples_project_parent_idx ON counterexamples (project_id, parent) WHERE parent <> '';
CREATE INDEX counterexamples_hash_idx ON counterexamples (hash) WHERE hash <> '';

CREATE TABLE plan_bundles (
    id          text PRIMARY KEY,
    project_id  text NOT NULL,
    status      text NOT NULL DEFAULT '',
    key         text NOT NULL DEFAULT '',
    hash        text NOT NULL DEFAULT '',
    parent      text NOT NULL DEFAULT '',
    version     bigint NOT NULL DEFAULT 1,
    created_at  timestamptz NOT NULL DEFAULT now(),
    updated_at  timestamptz NOT NULL DEFAULT now(),
    expires_at  timestamptz,
    doc         jsonb NOT NULL
);
CREATE UNIQUE INDEX plan_bundles_project_key_uq ON plan_bundles (project_id, key) WHERE key <> '';
CREATE INDEX plan_bundles_project_status_time_idx ON plan_bundles (project_id, status, created_at, id);
CREATE INDEX plan_bundles_project_parent_idx ON plan_bundles (project_id, parent) WHERE parent <> '';
CREATE INDEX plan_bundles_hash_idx ON plan_bundles (hash) WHERE hash <> '';

CREATE TABLE artifact_refs (
    id          text PRIMARY KEY,
    project_id  text NOT NULL,
    status      text NOT NULL DEFAULT '',
    key         text NOT NULL DEFAULT '',
    hash        text NOT NULL DEFAULT '',
    parent      text NOT NULL DEFAULT '',
    version     bigint NOT NULL DEFAULT 1,
    created_at  timestamptz NOT NULL DEFAULT now(),
    updated_at  timestamptz NOT NULL DEFAULT now(),
    expires_at  timestamptz,
    doc         jsonb NOT NULL
);
CREATE UNIQUE INDEX artifact_refs_project_key_uq ON artifact_refs (project_id, key) WHERE key <> '';
CREATE INDEX artifact_refs_project_status_time_idx ON artifact_refs (project_id, status, created_at, id);
CREATE INDEX artifact_refs_project_parent_idx ON artifact_refs (project_id, parent) WHERE parent <> '';
CREATE INDEX artifact_refs_hash_idx ON artifact_refs (hash) WHERE hash <> '';

CREATE TABLE worker_leases (
    id          text PRIMARY KEY,
    project_id  text NOT NULL,
    status      text NOT NULL DEFAULT '',
    key         text NOT NULL DEFAULT '',
    hash        text NOT NULL DEFAULT '',
    parent      text NOT NULL DEFAULT '',
    version     bigint NOT NULL DEFAULT 1,
    created_at  timestamptz NOT NULL DEFAULT now(),
    updated_at  timestamptz NOT NULL DEFAULT now(),
    expires_at  timestamptz,
    doc         jsonb NOT NULL
);
CREATE UNIQUE INDEX worker_leases_project_key_uq ON worker_leases (project_id, key) WHERE key <> '';
CREATE INDEX worker_leases_project_status_time_idx ON worker_leases (project_id, status, created_at, id);
CREATE INDEX worker_leases_project_parent_idx ON worker_leases (project_id, parent) WHERE parent <> '';
CREATE INDEX worker_leases_hash_idx ON worker_leases (hash) WHERE hash <> '';

CREATE TABLE quota_usage (
    id          text PRIMARY KEY,
    project_id  text NOT NULL,
    status      text NOT NULL DEFAULT '',
    key         text NOT NULL DEFAULT '',
    hash        text NOT NULL DEFAULT '',
    parent      text NOT NULL DEFAULT '',
    version     bigint NOT NULL DEFAULT 1,
    created_at  timestamptz NOT NULL DEFAULT now(),
    updated_at  timestamptz NOT NULL DEFAULT now(),
    expires_at  timestamptz,
    doc         jsonb NOT NULL
);
CREATE UNIQUE INDEX quota_usage_project_key_uq ON quota_usage (project_id, key) WHERE key <> '';
CREATE INDEX quota_usage_project_status_time_idx ON quota_usage (project_id, status, created_at, id);
CREATE INDEX quota_usage_project_parent_idx ON quota_usage (project_id, parent) WHERE parent <> '';
CREATE INDEX quota_usage_hash_idx ON quota_usage (hash) WHERE hash <> '';

CREATE TABLE outbox (
    id          text PRIMARY KEY,
    project_id  text NOT NULL,
    status      text NOT NULL DEFAULT '',
    key         text NOT NULL DEFAULT '',
    hash        text NOT NULL DEFAULT '',
    parent      text NOT NULL DEFAULT '',
    version     bigint NOT NULL DEFAULT 1,
    created_at  timestamptz NOT NULL DEFAULT now(),
    updated_at  timestamptz NOT NULL DEFAULT now(),
    expires_at  timestamptz,
    doc         jsonb NOT NULL
);
CREATE UNIQUE INDEX outbox_project_key_uq ON outbox (project_id, key) WHERE key <> '';
CREATE INDEX outbox_project_status_time_idx ON outbox (project_id, status, created_at, id);
CREATE INDEX outbox_project_parent_idx ON outbox (project_id, parent) WHERE parent <> '';
CREATE INDEX outbox_hash_idx ON outbox (hash) WHERE hash <> '';

CREATE TABLE webhook_receipts (
    id          text PRIMARY KEY,
    project_id  text NOT NULL,
    status      text NOT NULL DEFAULT '',
    key         text NOT NULL DEFAULT '',
    hash        text NOT NULL DEFAULT '',
    parent      text NOT NULL DEFAULT '',
    version     bigint NOT NULL DEFAULT 1,
    created_at  timestamptz NOT NULL DEFAULT now(),
    updated_at  timestamptz NOT NULL DEFAULT now(),
    expires_at  timestamptz,
    doc         jsonb NOT NULL
);
CREATE UNIQUE INDEX webhook_receipts_project_key_uq ON webhook_receipts (project_id, key) WHERE key <> '';
CREATE INDEX webhook_receipts_project_status_time_idx ON webhook_receipts (project_id, status, created_at, id);
CREATE INDEX webhook_receipts_project_parent_idx ON webhook_receipts (project_id, parent) WHERE parent <> '';
CREATE INDEX webhook_receipts_hash_idx ON webhook_receipts (hash) WHERE hash <> '';

CREATE TABLE audit_events (
    id          text PRIMARY KEY,
    project_id  text NOT NULL,
    status      text NOT NULL DEFAULT '',
    key         text NOT NULL DEFAULT '',
    hash        text NOT NULL DEFAULT '',
    parent      text NOT NULL DEFAULT '',
    version     bigint NOT NULL DEFAULT 1,
    created_at  timestamptz NOT NULL DEFAULT now(),
    updated_at  timestamptz NOT NULL DEFAULT now(),
    expires_at  timestamptz,
    doc         jsonb NOT NULL
);
CREATE UNIQUE INDEX audit_events_project_key_uq ON audit_events (project_id, key) WHERE key <> '';
CREATE INDEX audit_events_project_status_time_idx ON audit_events (project_id, status, created_at, id);
CREATE INDEX audit_events_project_parent_idx ON audit_events (project_id, parent) WHERE parent <> '';
CREATE INDEX audit_events_hash_idx ON audit_events (hash) WHERE hash <> '';

CREATE TABLE plugins (
    id          text PRIMARY KEY,
    project_id  text NOT NULL,
    status      text NOT NULL DEFAULT '',
    key         text NOT NULL DEFAULT '',
    hash        text NOT NULL DEFAULT '',
    parent      text NOT NULL DEFAULT '',
    version     bigint NOT NULL DEFAULT 1,
    created_at  timestamptz NOT NULL DEFAULT now(),
    updated_at  timestamptz NOT NULL DEFAULT now(),
    expires_at  timestamptz,
    doc         jsonb NOT NULL
);
CREATE UNIQUE INDEX plugins_project_key_uq ON plugins (project_id, key) WHERE key <> '';
CREATE INDEX plugins_project_status_time_idx ON plugins (project_id, status, created_at, id);
CREATE INDEX plugins_project_parent_idx ON plugins (project_id, parent) WHERE parent <> '';
CREATE INDEX plugins_hash_idx ON plugins (hash) WHERE hash <> '';

CREATE TABLE campaign_events (
    campaign_id text NOT NULL,
    project_id  text NOT NULL,
    seq         bigint NOT NULL,
    type        text NOT NULL,
    data        jsonb NOT NULL,
    at          timestamptz NOT NULL DEFAULT now(),
    PRIMARY KEY (campaign_id, seq)
);
CREATE INDEX campaign_events_project_idx ON campaign_events (project_id, campaign_id, seq);

-- +goose Down
DROP TABLE campaign_events;
DROP TABLE plugins;
DROP TABLE audit_events;
DROP TABLE webhook_receipts;
DROP TABLE outbox;
DROP TABLE quota_usage;
DROP TABLE worker_leases;
DROP TABLE artifact_refs;
DROP TABLE plan_bundles;
DROP TABLE counterexamples;
DROP TABLE recovery_trials;
DROP TABLE invariant_results;
DROP TABLE transition_attempts;
DROP TABLE candidate_runs;
DROP TABLE campaigns;
DROP TABLE candidates;
DROP TABLE graph_artifacts;
DROP TABLE release_specs;
DROP TABLE registries;
DROP TABLE contract_versions;
DROP TABLE inventories;
DROP TABLE source_revisions;
DROP TABLE approvals;
DROP TABLE integration_refs;
DROP TABLE policies;
DROP TABLE service_principals;
DROP TABLE membership;
DROP TABLE projects;
