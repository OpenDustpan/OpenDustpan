-- minimum-binary-version: v0.1.0
-- The baseline of the postgres store. It replaced every migration
-- before it. No binary opens a database or restores a backup from before it.
-- Until the first tag, a change to the schema edits this file in place and
-- adds no numbered migration. The server refuses a database that another
-- version of this file made. make regenerate-baseline writes it again from
-- the numbered migrations of a Git ref.
-- pg_dump major version: 18

CREATE TABLE IF NOT EXISTS schema_migrations (
    version BIGINT NOT NULL PRIMARY KEY,
    name    TEXT   NOT NULL
);

ALTER TABLE schema_migrations ADD COLUMN min_binary_version TEXT NOT NULL DEFAULT '';

ALTER TABLE schema_migrations ADD COLUMN sha256 TEXT NOT NULL DEFAULT '';

CREATE TABLE access_token_policy (
    id bigint NOT NULL,
    max_lifetime_ms bigint NOT NULL,
    inactivity_ms bigint NOT NULL,
    disable_tokens boolean NOT NULL,
    disable_accounts boolean NOT NULL,
    disable_break_glass boolean NOT NULL,
    updated_at_ms bigint NOT NULL,
    exchange_lifetime_ms bigint DEFAULT 3600000 NOT NULL,
    CONSTRAINT access_token_policy_id_check CHECK ((id = 1))
);

CREATE TABLE access_tokens (
    id text NOT NULL,
    ip_allowlist text DEFAULT ''::text NOT NULL,
    principal_id text NOT NULL,
    name text NOT NULL,
    kind text NOT NULL,
    digest text NOT NULL,
    created_at_ms bigint NOT NULL,
    expires_at_ms bigint NOT NULL,
    last_used_at_ms bigint,
    revoked_at_ms bigint,
    replaced_by text,
    created_by text DEFAULT ''::text NOT NULL,
    maker_id text DEFAULT ''::text NOT NULL,
    disabled_at_ms bigint
);

CREATE TABLE agent_record (
    principal_id text NOT NULL,
    fallback_group_id text DEFAULT ''::text NOT NULL,
    creator_id text NOT NULL,
    created_at_ms bigint NOT NULL
);

CREATE TABLE agent_sponsor (
    principal_id text NOT NULL,
    sponsor_id text NOT NULL,
    added_by text NOT NULL,
    added_at_ms bigint NOT NULL
);

CREATE TABLE audit_chain_check (
    id smallint NOT NULL,
    checked_at_ms bigint NOT NULL,
    invalid bigint NOT NULL,
    CONSTRAINT audit_chain_check_id_check CHECK ((id = 1)),
    CONSTRAINT audit_chain_check_invalid_check CHECK ((invalid >= 0))
);

CREATE TABLE audit_chain_mark (
    scope text NOT NULL,
    epoch bigint NOT NULL,
    sequence bigint NOT NULL,
    marked_at_ms bigint NOT NULL,
    CONSTRAINT audit_chain_mark_epoch_check CHECK ((epoch >= 0)),
    CONSTRAINT audit_chain_mark_scope_check CHECK ((scope <> ''::text)),
    CONSTRAINT audit_chain_mark_sequence_check CHECK ((sequence >= 0))
);

CREATE TABLE audit_chain_state (
    id smallint NOT NULL,
    state text NOT NULL,
    changed_at_ms bigint NOT NULL,
    changed_by text NOT NULL,
    pending boolean DEFAULT false NOT NULL,
    entered_maintenance boolean DEFAULT false NOT NULL,
    log_replaced boolean DEFAULT false NOT NULL,
    migrating_at_ms bigint DEFAULT 0 NOT NULL,
    CONSTRAINT audit_chain_state_id_check CHECK ((id = 1)),
    CONSTRAINT audit_chain_state_state_check CHECK ((state = ANY (ARRAY['on'::text, 'off'::text])))
);

CREATE TABLE audit_entries (
    namespace text NOT NULL,
    sequence bigint NOT NULL,
    subject text NOT NULL,
    idp_subject text DEFAULT ''::text NOT NULL,
    token_id text DEFAULT ''::text NOT NULL,
    action text NOT NULL,
    object text NOT NULL,
    version text DEFAULT ''::text NOT NULL,
    value_path text DEFAULT ''::text NOT NULL,
    at_ms bigint NOT NULL,
    source_ip text DEFAULT ''::text NOT NULL,
    user_agent text DEFAULT ''::text NOT NULL,
    channel text NOT NULL,
    agent_run text DEFAULT ''::text NOT NULL,
    agent_session text DEFAULT ''::text NOT NULL,
    args_digest text DEFAULT ''::text NOT NULL,
    break_glass boolean DEFAULT false NOT NULL,
    delegation_id text DEFAULT ''::text NOT NULL,
    secret_stage text DEFAULT ''::text NOT NULL,
    tool text DEFAULT ''::text NOT NULL,
    kind text NOT NULL,
    outcome text NOT NULL,
    request_id text DEFAULT ''::text NOT NULL,
    prev_hash text DEFAULT ''::text NOT NULL,
    hash text NOT NULL,
    value_count bigint,
    changes text,
    object_id text DEFAULT ''::text NOT NULL,
    fence_version bigint DEFAULT 0 NOT NULL,
    reason text DEFAULT ''::text NOT NULL,
    principal_kind text DEFAULT ''::text NOT NULL,
    job_id text DEFAULT ''::text NOT NULL,
    subject_name text DEFAULT ''::text NOT NULL,
    subject_namespace text DEFAULT ''::text NOT NULL
);

CREATE TABLE audit_sink_cursors (
    sink text NOT NULL,
    namespace text NOT NULL,
    sequence bigint NOT NULL,
    updated_at_ms bigint NOT NULL
);

CREATE TABLE audit_sink_leases (
    sink text NOT NULL,
    holder text NOT NULL,
    expires_at_ms bigint NOT NULL
);

CREATE TABLE blob_delete_leases (
    holder text NOT NULL,
    expires_at_ms bigint NOT NULL
);

CREATE TABLE blob_purges (
    tool text NOT NULL,
    unit_id text NOT NULL,
    purged_at_ms bigint NOT NULL,
    namespace_id text NOT NULL
);

CREATE TABLE break_glass_reviews (
    id text NOT NULL,
    use_kind text NOT NULL,
    use_ref text NOT NULL,
    use_scope text NOT NULL,
    use_object text NOT NULL,
    use_subject text NOT NULL,
    use_people text NOT NULL,
    use_reason text NOT NULL,
    use_at_ms bigint NOT NULL,
    use_until_ms bigint NOT NULL,
    state text NOT NULL,
    created_at_ms bigint NOT NULL,
    due_at_ms bigint NOT NULL,
    calendar text NOT NULL,
    calendar_from_namespace text NOT NULL,
    calendar_from_group text NOT NULL,
    step bigint NOT NULL,
    next_notice_at_ms bigint NOT NULL,
    verdict_reviewer text NOT NULL,
    verdict_note text NOT NULL,
    verdict_auth text NOT NULL,
    verdict_auth_at_ms bigint NOT NULL,
    verdict_reviewed_at_ms bigint NOT NULL,
    verdict_act_as text NOT NULL,
    version bigint NOT NULL,
    CONSTRAINT break_glass_reviews_state_check CHECK ((state = ANY (ARRAY['pending'::text, 'accepted'::text, 'disputed'::text]))),
    CONSTRAINT break_glass_reviews_use_kind_check CHECK ((use_kind = ANY (ARRAY['freeze-break'::text, 'account-session'::text, 'temp-admin'::text])))
);

-- change_holds has one row for each phase in which a step that changes resources
-- began. It has no foreign key: the row survives the job, its claims and a
-- restore that does not hold the unit.
CREATE TABLE change_holds (
    unit_id       TEXT    NOT NULL CHECK (unit_id <> ''),
    cause         TEXT    NOT NULL CHECK (cause IN ('end-not-confirmed')),
    job_id        TEXT    NOT NULL CHECK (job_id <> ''),
    phase         BIGINT NOT NULL CHECK (phase >= 0),
    namespace_id  TEXT    NOT NULL,
    tool          TEXT    NOT NULL,
    operation_id  TEXT    NOT NULL CHECK (operation_id <> ''),
    claim_token   BIGINT NOT NULL CHECK (claim_token >= 1),
    started_at_ms BIGINT NOT NULL,
    opened_at_ms  BIGINT,
    open_code     TEXT    NOT NULL DEFAULT '',
    ended_at_ms   BIGINT,
    end_kind      TEXT    NOT NULL DEFAULT '' CHECK (end_kind IN ('', 'confirmed', 'released')),
    ended_by      TEXT    NOT NULL DEFAULT '',
    end_reason    TEXT    NOT NULL DEFAULT '',
    state_stored  BOOLEAN NOT NULL DEFAULT FALSE,
    state_refused BOOLEAN NOT NULL DEFAULT FALSE,
    base_state_version_id TEXT NOT NULL DEFAULT '',
    accepted_outcome TEXT NOT NULL DEFAULT '' CHECK (accepted_outcome IN ('', 'succeeded', 'failed')),
    CHECK (accepted_outcome = '' OR opened_at_ms IS NOT NULL),
    PRIMARY KEY (unit_id, cause, job_id, phase),
    CHECK ((opened_at_ms IS NULL) = (open_code = '')),
    CHECK ((ended_at_ms IS NULL) = (end_kind = '')),
    CHECK (end_kind <> 'confirmed' OR (opened_at_ms IS NULL AND ended_by = '' AND end_reason = '')),
    CHECK (end_kind <> 'released' OR (opened_at_ms IS NOT NULL AND ended_by <> '' AND end_reason <> ''))
);

CREATE INDEX change_holds_unopened ON change_holds (unit_id, cause, job_id, phase)
    WHERE ended_at_ms IS NULL AND opened_at_ms IS NULL;
CREATE INDEX change_holds_job ON change_holds (job_id);
CREATE INDEX change_holds_not_ended ON change_holds (unit_id) WHERE ended_at_ms IS NULL;

CREATE TABLE change_order_units (
    change_order_id text NOT NULL,
    revision bigint NOT NULL,
    unit_id text NOT NULL,
    tool text NOT NULL,
    name text NOT NULL,
    "position" bigint NOT NULL
);

CREATE TABLE change_orders (
    id text NOT NULL,
    namespace_id text NOT NULL,
    title text NOT NULL,
    description text NOT NULL,
    creator_id text NOT NULL,
    creator_subject text NOT NULL,
    creator_kind text NOT NULL,
    state text NOT NULL,
    version bigint NOT NULL,
    revision bigint NOT NULL,
    closed_by_id text DEFAULT ''::text NOT NULL,
    closed_by_subject text DEFAULT ''::text NOT NULL,
    closed_by_kind text DEFAULT ''::text NOT NULL,
    close_reason text DEFAULT ''::text NOT NULL,
    closed_at_ms bigint,
    created_at_ms bigint NOT NULL,
    updated_at_ms bigint NOT NULL,
    CONSTRAINT change_orders_close_reason_check CHECK (((closed_at_ms IS NULL) OR (length(btrim(close_reason)) > 0))),
    CONSTRAINT change_orders_description_check CHECK ((octet_length(description) <= 16384)),
    CONSTRAINT change_orders_revision_check CHECK (((revision >= 1) AND (revision <= 100))),
    CONSTRAINT change_orders_state_check CHECK ((state = ANY (ARRAY['planning'::text, 'plan-failed'::text, 'in-review'::text, 'approved'::text, 'applying'::text, 'partially-applied'::text, 'applied'::text, 'closed'::text, 'expired'::text]))),
    CONSTRAINT change_orders_title_check CHECK (((char_length(title) >= 1) AND (char_length(title) <= 200))),
    CONSTRAINT change_orders_version_check CHECK ((version >= 1))
);

CREATE TABLE checkpoints (
    update_id text NOT NULL,
    lease_digest bytea NOT NULL,
    schema_version bigint NOT NULL,
    sequence bigint NOT NULL,
    digest bytea NOT NULL,
    invalid boolean NOT NULL,
    features jsonb NOT NULL,
    saved_at_ms bigint NOT NULL,
    stack_id text NOT NULL,
    blob_key text NOT NULL,
    size bigint,
    blob_size bigint,
    blob_md5 bytea,
    CONSTRAINT checkpoints_blob_key_check CHECK ((blob_key <> ''::text))
);

CREATE TABLE checkpoint_supersedes (
    blob_key text NOT NULL,
    stack_id text NOT NULL,
    update_id text NOT NULL,
    size bigint NOT NULL,
    superseded_at_ms bigint NOT NULL
);

CREATE TABLE collection_defaults (
    collection_id text NOT NULL,
    apply_timing text NOT NULL,
    forbid_timing_override boolean NOT NULL,
    version bigint NOT NULL,
    updated_at_ms bigint NOT NULL,
    CONSTRAINT collection_defaults_version_check CHECK ((version >= 1))
);

CREATE TABLE collection_members (
    unit_id text NOT NULL,
    namespace text NOT NULL,
    collection_key text NOT NULL,
    assigned_at_ms bigint NOT NULL
);

CREATE TABLE collections (
    id text NOT NULL,
    namespace text NOT NULL,
    name_key text NOT NULL,
    name text NOT NULL,
    created_at_ms bigint NOT NULL
);

CREATE TABLE configuration_versions (
    id text NOT NULL,
    workspace_id text NOT NULL,
    created_by text NOT NULL,
    created_at_ms bigint NOT NULL,
    speculative boolean NOT NULL,
    state text NOT NULL,
    upload_digest bytea NOT NULL,
    upload_expires_at_ms bigint NOT NULL,
    uploaded_at_ms bigint DEFAULT 0 NOT NULL,
    body_mac bytea DEFAULT '\x'::bytea NOT NULL,
    file_set text DEFAULT ''::text NOT NULL,
    reason text DEFAULT ''::text NOT NULL,
    CONSTRAINT configuration_versions_body_check CHECK ((octet_length(body_mac) = ANY (ARRAY[0, 32]))),
    CONSTRAINT configuration_versions_created_by_check CHECK ((created_by <> ''::text)),
    CONSTRAINT configuration_versions_expiry_check CHECK (((upload_expires_at_ms = 0) OR (((upload_expires_at_ms - created_at_ms) >= 1) AND ((upload_expires_at_ms - created_at_ms) <= 900000)))),
    CONSTRAINT configuration_versions_file_set_check CHECK (((state = 'uploaded'::text) = (file_set <> ''::text))),
    CONSTRAINT configuration_versions_id_check CHECK ((id <> ''::text)),
    CONSTRAINT configuration_versions_pending_check CHECK (((state = 'pending'::text) = (octet_length(body_mac) = 0))),
    CONSTRAINT configuration_versions_reason_check CHECK (((state = 'errored'::text) = (reason <> ''::text))),
    CONSTRAINT configuration_versions_state_check CHECK ((state = ANY (ARRAY['pending'::text, 'uploaded'::text, 'errored'::text]))),
    CONSTRAINT configuration_versions_upload_digest_check CHECK ((octet_length(upload_digest) = 32))
);

CREATE TABLE drift_results (
    unit_id text NOT NULL,
    namespace_id text NOT NULL,
    tool text NOT NULL,
    job_id text NOT NULL,
    status text NOT NULL,
    checked_at_ms bigint NOT NULL,
    truncated boolean NOT NULL,
    resources_json text NOT NULL,
    CONSTRAINT drift_results_status_check CHECK ((status = ANY (ARRAY['drifted'::text, 'in-sync'::text])))
);

CREATE TABLE durable_expiries (
    operation_id text NOT NULL,
    claim_token bigint NOT NULL,
    owner text NOT NULL,
    expired_at_ms bigint NOT NULL
);

CREATE TABLE durable_heartbeats (
    owner text NOT NULL,
    at_ms bigint NOT NULL,
    lease_ms bigint DEFAULT 0 NOT NULL
);

CREATE TABLE durable_operations (
    id text NOT NULL,
    start_key text NOT NULL,
    kind text NOT NULL,
    input bytea NOT NULL,
    version bigint NOT NULL,
    state text NOT NULL,
    attempt bigint NOT NULL,
    expiries bigint DEFAULT 0 NOT NULL,
    living_expiries bigint DEFAULT 0 NOT NULL,
    deadline_releases bigint DEFAULT 0 NOT NULL,
    failures bigint DEFAULT 0 NOT NULL,
    last_error text NOT NULL,
    claim_owner text,
    claim_token bigint NOT NULL,
    claim_expires_at_ms bigint,
    cancel_requested boolean NOT NULL,
    cancel_requested_at_ms bigint DEFAULT 0 NOT NULL,
    not_before_ms bigint NOT NULL,
    created_at_ms bigint NOT NULL,
    updated_at_ms bigint NOT NULL,
    required_labels text DEFAULT '{}'::text NOT NULL,
    avoid_owners text DEFAULT '[]'::text NOT NULL,
    avoid_until_ms bigint DEFAULT 0 NOT NULL,
    CONSTRAINT durable_operations_avoid_owners_check CHECK ((jsonb_typeof((avoid_owners)::jsonb) = 'array'::text)),
    CONSTRAINT durable_operations_required_labels_check CHECK ((jsonb_typeof((required_labels)::jsonb) = 'object'::text)),
    CONSTRAINT durable_operations_state_check CHECK ((state = ANY (ARRAY['pending'::text, 'running'::text, 'succeeded'::text, 'failed'::text, 'canceled'::text])))
);

CREATE TABLE durable_schedules (
    name text NOT NULL,
    interval_ms bigint NOT NULL,
    next_run_at_ms bigint NOT NULL,
    last_claimed_at_ms bigint,
    CONSTRAINT durable_schedules_interval_ms_check CHECK ((interval_ms > 0))
);

CREATE TABLE durable_steps (
    operation_id text NOT NULL,
    name text NOT NULL,
    seq bigint NOT NULL,
    result bytea NOT NULL,
    done_at_ms bigint NOT NULL
);

CREATE TABLE external_principals (
    principal_id text NOT NULL,
    username text NOT NULL,
    classification_rule_id text NOT NULL,
    classified_at_ms bigint NOT NULL,
    classified_by text NOT NULL,
    owner_id text NOT NULL,
    CONSTRAINT external_principals_classification_check CHECK ((((classification_rule_id = ''::text) = (classified_at_ms = 0)) AND ((classification_rule_id = ''::text) = (classified_by = ''::text)))),
    CONSTRAINT external_principals_username_check CHECK ((username <> ''::text))
);

CREATE TABLE file_sets (
    namespace_id text NOT NULL,
    tool text NOT NULL,
    unit_id text NOT NULL,
    item text NOT NULL,
    manifest bytea NOT NULL,
    tar_size bigint NOT NULL,
    item_key_id text NOT NULL,
    created_by text NOT NULL,
    created_at_ms bigint NOT NULL,
    tar_blob text DEFAULT ''::text NOT NULL,
    stored_size bigint DEFAULT 0 NOT NULL,
    stored_md5 bytea DEFAULT '\x'::bytea NOT NULL,
    redacted_at_ms bigint DEFAULT 0 NOT NULL,
    CONSTRAINT file_sets_created_by_check CHECK ((created_by <> ''::text)),
    CONSTRAINT file_sets_item_check CHECK ((item ~ '^[0-9a-f]{64}$'::text)),
    CONSTRAINT file_sets_item_key_id_check CHECK ((item_key_id <> ''::text)),
    CONSTRAINT file_sets_manifest_check CHECK (((octet_length(manifest) >= 1) AND (octet_length(manifest) <= 16777216))),
    CONSTRAINT file_sets_redacted_at_ms_check CHECK (((redacted_at_ms >= 0) AND ((tar_blob <> ''::text) OR (redacted_at_ms = 0)))),
    CONSTRAINT file_sets_stored_md5_check CHECK ((octet_length(stored_md5) = CASE WHEN (tar_blob = ''::text) THEN 0 ELSE 16 END)),
    CONSTRAINT file_sets_stored_size_check CHECK (((tar_blob = ''::text) = (stored_size = 0))),
    CONSTRAINT file_sets_tar_size_check CHECK ((tar_size >= 1)),
    CONSTRAINT file_sets_tool_check CHECK ((tool <> ''::text)),
    CONSTRAINT file_sets_unit_id_check CHECK ((unit_id <> ''::text))
);

CREATE TABLE first_administrator (
    id integer NOT NULL,
    principal_id text NOT NULL,
    grant_id text NOT NULL,
    session_id text NOT NULL,
    created_by text NOT NULL,
    made_at_ms bigint NOT NULL,
    CONSTRAINT first_administrator_created_by_check CHECK ((created_by <> ''::text)),
    CONSTRAINT first_administrator_grant_id_check CHECK ((grant_id <> ''::text)),
    CONSTRAINT first_administrator_id_check CHECK ((id = 1)),
    CONSTRAINT first_administrator_principal_id_check CHECK ((principal_id <> ''::text)),
    CONSTRAINT first_administrator_session_id_check CHECK ((session_id <> ''::text))
);

CREATE TABLE first_administrator_codes (
    id integer NOT NULL,
    principal_id text NOT NULL,
    digest text NOT NULL,
    created_by text NOT NULL,
    reason text NOT NULL,
    created_at_ms bigint NOT NULL,
    expires_at_ms bigint NOT NULL,
    CONSTRAINT first_administrator_codes_check CHECK (((expires_at_ms - created_at_ms) = 600000)),
    CONSTRAINT first_administrator_codes_created_by_check CHECK ((created_by <> ''::text)),
    CONSTRAINT first_administrator_codes_digest_check CHECK ((digest ~ '^[0-9a-f]{64}$'::text)),
    CONSTRAINT first_administrator_codes_id_check CHECK ((id = 1)),
    CONSTRAINT first_administrator_codes_principal_id_check CHECK ((principal_id <> ''::text)),
    CONSTRAINT first_administrator_codes_reason_check CHECK ((reason <> ''::text))
);

-- A corrupt follower must not block publication. Check only fields the
-- server supplies, never the IDs copied from the trigger.
CREATE TABLE follows_deliveries (
    namespace_id       TEXT NOT NULL,
    trigger_id         TEXT NOT NULL,
    source_unit_id     TEXT NOT NULL,
    version_id         TEXT NOT NULL,
    target_unit_id     TEXT NOT NULL,
    run_as_id          TEXT NOT NULL,
    outcome            TEXT NOT NULL,
    reason             TEXT NOT NULL,
    limit_name         TEXT NOT NULL,
    limit_value        BIGINT NOT NULL,
    job_id             TEXT NOT NULL,
    started_by         TEXT NOT NULL,
    newer_version_id   TEXT NOT NULL,
    published_at_ms    BIGINT NOT NULL,
    ended_at_ms        BIGINT NOT NULL,
    attempt_count      BIGINT NOT NULL,
    next_attempt_ms    BIGINT NOT NULL,
    claim_id           TEXT NOT NULL,
    outage_since_ms    BIGINT NOT NULL,
    notified_at_ms     BIGINT NOT NULL,
    PRIMARY KEY (namespace_id, trigger_id, version_id),
    CHECK (outcome IN ('pending', 'started', 'refused', 'canceled', 'superseded', 'expired')),
    CHECK ((outcome = 'started') = (job_id <> '')),
    CHECK ((outcome = 'superseded') = (newer_version_id <> ''))
);

CREATE TABLE forge_account_links (
    kind text NOT NULL,
    host text NOT NULL,
    account_id text NOT NULL,
    login text NOT NULL,
    principal_id text NOT NULL,
    linked_at_ms bigint NOT NULL,
    CONSTRAINT forge_account_links_kind_check CHECK ((kind = ANY (ARRAY['github'::text, 'gitlab'::text])))
);

CREATE TABLE forge_link_requests (
    token_sha256 text NOT NULL,
    principal_id text NOT NULL,
    created_at_ms bigint NOT NULL,
    expires_at_ms bigint NOT NULL,
    proved_kind text NOT NULL,
    proved_host text NOT NULL,
    proved_account_id text NOT NULL,
    proved_login text NOT NULL,
    proved_delivery_id text NOT NULL,
    proved_at_ms bigint NOT NULL,
    used_at_ms bigint NOT NULL,
    CONSTRAINT forge_link_requests_check CHECK (((expires_at_ms > created_at_ms) AND (proved_at_ms >= 0) AND (used_at_ms >= 0))),
    CONSTRAINT forge_link_requests_token_sha256_check CHECK ((length(token_sha256) = 64))
);

CREATE TABLE gate_break_glass_passes (
    id text NOT NULL,
    namespace_id text NOT NULL,
    holder text NOT NULL,
    unit_id text NOT NULL,
    operation_kind text NOT NULL,
    record_id text NOT NULL,
    reason text NOT NULL,
    issued_at_ms bigint NOT NULL,
    expires_at_ms bigint NOT NULL,
    used_at_ms bigint DEFAULT 0 NOT NULL,
    used_record_id text DEFAULT ''::text NOT NULL,
    final_gates boolean NOT NULL,
    unanswered_gates boolean NOT NULL,
    CONSTRAINT gate_break_glass_passes_check CHECK (((expires_at_ms - issued_at_ms) = 900000)),
    CONSTRAINT gate_break_glass_passes_check1 CHECK (((used_at_ms = 0) = (used_record_id = ''::text))),
    CONSTRAINT gate_break_glass_passes_id_check CHECK ((id ~ '^bgp-[a-z0-9]{20}$'::text))
);

CREATE TABLE gate_objects (
    namespace_id text NOT NULL,
    scope_key text NOT NULL,
    kind text NOT NULL,
    id text NOT NULL,
    level text NOT NULL,
    unit_id text NOT NULL,
    version bigint NOT NULL,
    body text NOT NULL,
    updated_at_ms bigint NOT NULL,
    CONSTRAINT gate_objects_check CHECK (((level = 'unit'::text) = (unit_id <> ''::text))),
    CONSTRAINT gate_objects_check1 CHECK (((level <> 'unit'::text) OR (scope_key = ('unit/'::text || unit_id)))),
    CONSTRAINT gate_objects_kind_check CHECK ((kind = ANY (ARRAY['gate'::text, 'access-limit'::text, 'approval-rule'::text, 'ownership-rule'::text, 'path-set'::text, 'approval-default'::text, 'carry-over'::text]))),
    CONSTRAINT gate_objects_level_check CHECK ((level = ANY (ARRAY['installation'::text, 'namespace'::text, 'collection'::text, 'unit'::text]))),
    CONSTRAINT gate_objects_version_check CHECK ((version >= 1))
);

CREATE TABLE gate_records (
    id text NOT NULL,
    namespace_id text NOT NULL,
    point text NOT NULL,
    change_kind text NOT NULL,
    change_id text NOT NULL,
    at_ms bigint NOT NULL,
    last_at_ms bigint NOT NULL,
    count bigint NOT NULL,
    refusal_key text NOT NULL,
    body text NOT NULL
);

CREATE TABLE gate_references (
    ref_kind text NOT NULL,
    ref_id text NOT NULL,
    namespace_id text NOT NULL,
    scope_key text NOT NULL,
    owner_kind text NOT NULL,
    owner_id text NOT NULL,
    CONSTRAINT gate_references_ref_kind_check CHECK ((ref_kind = ANY (ARRAY['approval-rule'::text, 'path-set'::text])))
);

CREATE TABLE git_host_app_registrations (
    kind text NOT NULL,
    app_id text NOT NULL,
    base_url text NOT NULL,
    hook_id text NOT NULL,
    sealed_key bytea NOT NULL,
    key_set_id text NOT NULL,
    key_created_at_ms bigint NOT NULL,
    sealed_event_secret bytea NOT NULL,
    event_secret_set_id text NOT NULL,
    event_secret_created_at_ms bigint NOT NULL,
    address_digest text NOT NULL,
    version bigint NOT NULL,
    created_at_ms bigint NOT NULL,
    updated_at_ms bigint NOT NULL,
    old_event_secret_ends_at_ms bigint,
    old_event_secret_set_id text,
    old_sealed_event_secret bytea,
    CONSTRAINT git_host_app_registrations_old_event_secret_check CHECK ((((old_event_secret_ends_at_ms IS NULL) = (old_event_secret_set_id IS NULL)) AND ((old_event_secret_set_id IS NULL) = (old_sealed_event_secret IS NULL)))),
    CONSTRAINT git_host_app_registrations_version_check CHECK ((version >= 1))
);

CREATE TABLE git_host_connections (
    namespace_id text NOT NULL,
    id text NOT NULL,
    kind text NOT NULL,
    auth text NOT NULL,
    app_scope text NOT NULL,
    installation_id text NOT NULL,
    push boolean NOT NULL,
    is_default boolean NOT NULL,
    version bigint NOT NULL,
    created_at_ms bigint NOT NULL,
    updated_at_ms bigint NOT NULL,
    CONSTRAINT git_host_connections_version_check CHECK ((version >= 1))
);

CREATE TABLE git_host_event_receipt_count (
    id boolean NOT NULL,
    receipts bigint NOT NULL,
    max_receipts bigint NOT NULL,
    CONSTRAINT git_host_event_receipt_count_id_check CHECK (id),
    CONSTRAINT git_host_event_receipt_count_receipts_check CHECK ((receipts >= 0))
);

CREATE TABLE git_host_event_receipts (
    kind text NOT NULL,
    delivery_id text NOT NULL,
    body_digest text NOT NULL,
    installation_id text NOT NULL,
    event_kind text NOT NULL,
    repo text NOT NULL,
    review_id text NOT NULL,
    received_at_ms bigint NOT NULL
);

CREATE TABLE git_host_installations (
    installation_id text NOT NULL,
    namespace_id text NOT NULL,
    version bigint NOT NULL,
    created_at_ms bigint NOT NULL,
    updated_at_ms bigint NOT NULL,
    CONSTRAINT git_host_installations_version_check CHECK ((version >= 1))
);

CREATE TABLE grants (
    id text NOT NULL,
    subject text NOT NULL COLLATE pg_catalog."C",
    subject_kind text NOT NULL,
    subject_id text NOT NULL,
    role text NOT NULL COLLATE pg_catalog."C",
    object text NOT NULL COLLATE pg_catalog."C",
    target text NOT NULL COLLATE pg_catalog."C",
    object_kind text NOT NULL,
    namespace text DEFAULT ''::text NOT NULL,
    condition text,
    created_at_ms bigint NOT NULL,
    created_by text DEFAULT ''::text NOT NULL,
    revoked_at_ms bigint,
    revoked_by text DEFAULT ''::text NOT NULL,
    expires_at_ms bigint,
    CONSTRAINT grants_id_check CHECK ((id ~ '^grt-[A-Za-z0-9_.-]{1,60}$'::text))
);

CREATE TABLE group_mappings (
    source text NOT NULL,
    source_id text NOT NULL,
    claim_value text NOT NULL,
    group_id text NOT NULL,
    created_by text NOT NULL,
    created_at_ms bigint NOT NULL
);

CREATE TABLE group_members (
    group_id text NOT NULL,
    principal_id text NOT NULL,
    added_at_ms bigint NOT NULL,
    removed_at_ms bigint,
    source text DEFAULT 'local'::text NOT NULL,
    source_id text DEFAULT ''::text NOT NULL,
    state text DEFAULT 'active'::text NOT NULL,
    suspended_at_ms bigint DEFAULT 0 NOT NULL,
    pinned boolean DEFAULT false NOT NULL
);

CREATE TABLE idempotency_records (
    principal text NOT NULL,
    method text NOT NULL,
    path text NOT NULL,
    idem_key text NOT NULL,
    fingerprint bytea NOT NULL,
    token text NOT NULL,
    status bigint NOT NULL,
    headers text NOT NULL,
    body bytea NOT NULL,
    created_at_ms bigint NOT NULL,
    CONSTRAINT idempotency_records_status_check CHECK (((status = 0) OR ((status >= 200) AND (status <= 499))))
);

CREATE TABLE idempotency_server_key (
    id bigint NOT NULL,
    wrapped_key bytea NOT NULL,
    wrapper_id text NOT NULL,
    CONSTRAINT idempotency_server_key_id_check CHECK ((id = 1))
);

CREATE TABLE import_ledger (
    namespace_id text NOT NULL,
    import_id text NOT NULL,
    import_unit_id text NOT NULL,
    version text NOT NULL,
    source_sha256 text NOT NULL,
    stored_sha256 text NOT NULL,
    item_tool text NOT NULL,
    item_unit_id text NOT NULL,
    item_kind text NOT NULL,
    item_id text NOT NULL,
    committed_at_ms bigint NOT NULL
);

CREATE TABLE import_units (
    namespace_id text NOT NULL,
    import_id text NOT NULL,
    id text NOT NULL,
    "position" bigint NOT NULL,
    source_tool text NOT NULL,
    source_name text NOT NULL,
    target_name text NOT NULL,
    target_tool text NOT NULL,
    target_unit_id text NOT NULL,
    state text NOT NULL,
    error_code text NOT NULL,
    versions bigint NOT NULL,
    committed bigint NOT NULL,
    bytes bigint NOT NULL,
    encryption text NOT NULL,
    findings text NOT NULL,
    CONSTRAINT import_units_state_check CHECK ((state = ANY (ARRAY['planned'::text, 'skipped'::text, 'running'::text, 'paused'::text, 'imported'::text, 'failed'::text, 'canceled'::text])))
);

CREATE TABLE import_upload_commits (
    namespace_id text NOT NULL,
    import_id text NOT NULL,
    unit_dir text NOT NULL,
    sequence bigint NOT NULL,
    facts text NOT NULL,
    committed_at_ms bigint NOT NULL,
    CONSTRAINT import_upload_commits_sequence_check CHECK ((sequence >= 1))
);

CREATE TABLE imports (
    namespace_id text NOT NULL,
    id text NOT NULL,
    kind text NOT NULL,
    address text NOT NULL,
    selection text NOT NULL,
    credential text NOT NULL,
    profile text NOT NULL,
    profile_path text NOT NULL,
    options text NOT NULL,
    state text NOT NULL,
    reason text NOT NULL,
    created_by text NOT NULL,
    created_at_ms bigint NOT NULL,
    plan text NOT NULL,
    ended_at_ms bigint NOT NULL,
    CONSTRAINT imports_credential_check CHECK ((credential = ANY (ARRAY['profile'::text, 'ephemeral'::text, 'none'::text]))),
    CONSTRAINT imports_state_check CHECK ((state = ANY (ARRAY['planning'::text, 'planned'::text, 'running'::text, 'paused'::text, 'holding'::text, 'released'::text, 'failed'::text, 'canceled'::text])))
);

CREATE TABLE imports_purged (
    namespace_id text NOT NULL,
    id text NOT NULL,
    purged_at_ms bigint NOT NULL
);

CREATE TABLE agent_connection_current (
    ref           text NOT NULL PRIMARY KEY CHECK (ref = 'cur-1'),
    document      bytea NOT NULL,
    version       bigint NOT NULL,
    created_at_ms bigint NOT NULL,
    changed_at_ms bigint NOT NULL
);

CREATE TABLE agent_connection_pending (
    probe_id      text NOT NULL PRIMARY KEY,
    document      bytea NOT NULL,
    version       bigint NOT NULL,
    created_at_ms bigint NOT NULL
);

CREATE TABLE agent_egress_allowlist (
    id            integer NOT NULL PRIMARY KEY CHECK (id = 1),
    updated_at_ms bigint NOT NULL
);

CREATE TABLE agent_egress_allowlist_hosts (
    id    integer NOT NULL PRIMARY KEY,
    host  text NOT NULL
);

CREATE TABLE agent_egress_allowlist_rules (
    id    integer NOT NULL PRIMARY KEY,
    cidr  text NOT NULL,
    port  integer NOT NULL,
    http  integer NOT NULL DEFAULT 0
);

CREATE TABLE agent_hmac_key (
    ref        TEXT NOT NULL PRIMARY KEY CHECK (ref = 'agent-hmac-key'),
    ciphertext BYTEA NOT NULL CHECK (length(ciphertext) > 0)
);

-- Usage survives a restore that discards probe state.
CREATE TABLE agent_probe_usage (
    probe_id            TEXT NOT NULL,
    check_name          TEXT NOT NULL CHECK (check_name IN ('auth', 'tools', 'tool-result', 'reasoning', 'cache')),
    attempt             BIGINT NOT NULL CHECK (attempt = 1 OR (attempt = 2 AND check_name IN ('tools', 'cache'))),
    origin              TEXT NOT NULL CHECK (origin = 'probe'),
    model               TEXT NOT NULL CHECK (length(model) BETWEEN 1 AND 1024),
    provider_request_id TEXT NOT NULL CHECK (length(provider_request_id) <= 128),
    input_tokens        BIGINT NOT NULL CHECK (input_tokens BETWEEN 0 AND 329406144173384850),
    output_tokens       BIGINT NOT NULL CHECK (output_tokens BETWEEN 0 AND 329406144173384850),
    cache_read_tokens   BIGINT NOT NULL CHECK (cache_read_tokens BETWEEN 0 AND 329406144173384850),
    cache_write_tokens  BIGINT NOT NULL CHECK (cache_write_tokens BETWEEN 0 AND 329406144173384850),
    recorded_at_ms      BIGINT NOT NULL CHECK (recorded_at_ms > 0),
    PRIMARY KEY (probe_id, check_name, attempt)
);

CREATE TABLE agent_probes (
    probe_id      TEXT NOT NULL PRIMARY KEY,
    started_at_ms BIGINT NOT NULL CHECK (started_at_ms > 0),
    document_hash TEXT NOT NULL CHECK (length(document_hash) IN (0, 64)),
    state         TEXT NOT NULL CHECK (state IN ('pending', 'canceled'))
);

CREATE INDEX agent_probes_started ON agent_probes (started_at_ms);

CREATE TABLE agent_secret_items (
    ref           text NOT NULL PRIMARY KEY,
    name          text NOT NULL,
    ciphertext    bytea NOT NULL,
    created_at_ms bigint NOT NULL,
    changed_at_ms bigint NOT NULL,
    last_used_at_ms bigint NOT NULL DEFAULT 0
);

CREATE TABLE agent_secret_refs (
    ref    text NOT NULL,
    secret text NOT NULL REFERENCES agent_secret_items (ref),
    PRIMARY KEY (ref, secret)
);

CREATE TABLE installation_secret_keys (
    scope_id text NOT NULL,
    wrapper_id text NOT NULL,
    ciphertext bytea NOT NULL,
    created_at_ms bigint NOT NULL
);

CREATE TABLE inventory (
    namespace text NOT NULL,
    tool text NOT NULL,
    name text NOT NULL,
    unit_id text NOT NULL,
    display_name text NOT NULL,
    last_changed_ms bigint NOT NULL,
    status text DEFAULT ''::text NOT NULL,
    resource_count bigint,
    lock_holder text,
    lock_since_ms bigint,
    lock_operation text,
    last_release_lock_id text DEFAULT ''::text NOT NULL,
    last_release_holder text DEFAULT ''::text NOT NULL,
    last_release_by text DEFAULT ''::text NOT NULL,
    last_release_kind text DEFAULT ''::text NOT NULL,
    last_release_at_ms bigint DEFAULT 0 NOT NULL,
    CONSTRAINT inventory_last_release_kind_check CHECK ((last_release_kind = ANY (ARRAY[''::text, 'normal'::text, 'forced'::text])))
);

CREATE TABLE inventory_change_heads (
    namespace_id text NOT NULL,
    last_seq bigint NOT NULL
);

CREATE TABLE inventory_changes (
    namespace_id text NOT NULL,
    seq bigint NOT NULL,
    at_ms bigint NOT NULL,
    tool text NOT NULL,
    unit_id text NOT NULL,
    name text NOT NULL,
    display_name text NOT NULL,
    status text NOT NULL,
    collection text NOT NULL,
    kind text NOT NULL,
    resource_count bigint
);

CREATE TABLE inventory_deleted (
    namespace text NOT NULL,
    tool text NOT NULL,
    unit_id text NOT NULL,
    name text NOT NULL,
    deleted_at_ms bigint NOT NULL,
    purge_after_ms bigint NOT NULL
);

CREATE TABLE inventory_labels (
    namespace text NOT NULL,
    unit_id text NOT NULL,
    label_key text NOT NULL,
    label_value text NOT NULL
);

CREATE TABLE issuer_keys (
    namespace_id text NOT NULL,
    id text NOT NULL,
    state text NOT NULL,
    public_key bytea NOT NULL,
    sealed bytea NOT NULL,
    created_at_ms bigint NOT NULL,
    activated_at_ms bigint NOT NULL,
    retired_at_ms bigint NOT NULL,
    deleted_at_ms bigint NOT NULL,
    CONSTRAINT issuer_keys_check CHECK (((state = ANY (ARRAY['next'::text, 'active'::text])) = (length(sealed) > 0))),
    CONSTRAINT issuer_keys_state_check CHECK ((state = ANY (ARRAY['next'::text, 'active'::text, 'retired'::text, 'deleted'::text])))
);

CREATE TABLE issuer_settings (
    namespace_id text NOT NULL,
    issuer_url text NOT NULL,
    subject_template text NOT NULL,
    allow_block_subjects boolean NOT NULL,
    include_actor_name boolean NOT NULL,
    version bigint NOT NULL,
    updated_at_ms bigint NOT NULL,
    updated_by text NOT NULL,
    copy_check text NOT NULL,
    CONSTRAINT issuer_settings_version_check CHECK ((version >= 0))
);

CREATE TABLE item_keys (
    id text NOT NULL,
    namespace_id text NOT NULL,
    scope_id text NOT NULL,
    kind text NOT NULL,
    item text NOT NULL,
    wrapper_id text NOT NULL,
    created_at_ms bigint NOT NULL,
    shredded_at_ms bigint NOT NULL,
    blob_version bigint NOT NULL,
    blob_size bigint NOT NULL,
    blob_md5 bytea NOT NULL,
    blob_attempt text NOT NULL,
    CONSTRAINT item_keys_blob_attempt_check CHECK ((blob_attempt ~ '^[a-z0-9]{20}$'::text)),
    CONSTRAINT item_keys_blob_md5_check CHECK ((length(blob_md5) = 16)),
    CONSTRAINT item_keys_blob_size_check CHECK ((blob_size >= 1)),
    CONSTRAINT item_keys_blob_version_check CHECK ((blob_version >= 1)),
    CONSTRAINT item_keys_kind_check CHECK ((kind = ANY (ARRAY['state'::text, 'plan'::text, 'job-log'::text, 'file-set'::text, 'unstored-state'::text]))),
    CONSTRAINT item_keys_shredded_at_ms_check CHECK ((shredded_at_ms >= 0))
);

CREATE TABLE job_artifact_sweep_cursor (
    id integer NOT NULL,
    after_job_id text NOT NULL,
    updated_at_ms bigint NOT NULL,
    CONSTRAINT job_artifact_sweep_cursor_id_check CHECK ((id = 1))
);

CREATE TABLE job_freezes (
    id text NOT NULL,
    namespace_id text NOT NULL,
    reason text NOT NULL,
    starts_at_ms bigint NOT NULL,
    ends_at_ms bigint NOT NULL,
    created_by text NOT NULL,
    ended_by text NOT NULL
);

CREATE TABLE job_log_chunks (
    log_id text NOT NULL,
    seq bigint NOT NULL,
    namespace_id text NOT NULL,
    sha256 text NOT NULL,
    size bigint NOT NULL,
    confirmed bigint NOT NULL,
    stored_size bigint DEFAULT 0 NOT NULL,
    stored_md5 bytea DEFAULT '\x'::bytea NOT NULL,
    blob_key text DEFAULT ''::text NOT NULL,
    CONSTRAINT job_log_chunks_blob_key_check CHECK ((length(blob_key) <= 512)),
    CONSTRAINT job_log_chunks_confirmed_check CHECK ((confirmed = ANY (ARRAY[(0)::bigint, (1)::bigint]))),
    CONSTRAINT job_log_chunks_seq_check CHECK ((seq >= 0)),
    CONSTRAINT job_log_chunks_size_check CHECK ((size >= 0)),
    CONSTRAINT job_log_chunks_stored_md5_check CHECK ((octet_length(stored_md5) = ANY (ARRAY[0, 16]))),
    CONSTRAINT job_log_chunks_stored_size_check CHECK ((stored_size >= 0))
);

CREATE TABLE job_logs (
    id text NOT NULL,
    namespace_id text NOT NULL,
    job_id text NOT NULL,
    phase bigint NOT NULL,
    step text NOT NULL,
    token bigint NOT NULL,
    created_at_ms bigint NOT NULL,
    -- The end of the retention period, or 0 for a version that is reserved or
    -- redacted: the retention sweep has nothing to redact then.
    expires_at_ms bigint NOT NULL,
    CONSTRAINT job_logs_expires_at_ms_check CHECK ((expires_at_ms >= 0)),
    CONSTRAINT job_logs_phase_check CHECK ((phase >= 0))
);

CREATE TABLE job_plans (
    id text NOT NULL,
    namespace_id text NOT NULL,
    job_id text NOT NULL,
    body text NOT NULL,
    created_at_ms bigint NOT NULL,
    -- The end of the retention period, or 0 for a plan that is reserved or
    -- redacted: the retention sweep has nothing to redact then.
    expires_at_ms bigint NOT NULL,
    CONSTRAINT job_plans_expires_at_ms_check CHECK ((expires_at_ms >= 0))
);

CREATE TABLE job_tokens (
    digest text NOT NULL,
    namespace_id text NOT NULL,
    starter_id text NOT NULL,
    job_id text NOT NULL,
    unit_tool text NOT NULL,
    unit_id text NOT NULL,
    claim_operation text NOT NULL,
    claim_token bigint NOT NULL,
    expires_at_ms bigint NOT NULL,
    created_at_ms bigint NOT NULL,
    CONSTRAINT job_tokens_claim_operation_check CHECK ((claim_operation <> ''::text)),
    CONSTRAINT job_tokens_claim_token_check CHECK ((claim_token > 0)),
    CONSTRAINT job_tokens_digest_check CHECK ((digest ~ '^[0-9a-f]{64}$'::text)),
    CONSTRAINT job_tokens_job_id_check CHECK ((job_id <> ''::text)),
    CONSTRAINT job_tokens_starter_id_check CHECK ((starter_id <> ''::text)),
    CONSTRAINT job_tokens_unit_id_check CHECK ((unit_id <> ''::text)),
    CONSTRAINT job_tokens_unit_tool_check CHECK ((unit_tool <> ''::text))
);

CREATE TABLE job_unstored_states (
    namespace_id text NOT NULL,
    job_id text NOT NULL,
    attempt_id text NOT NULL,
    invocation_id text NOT NULL,
    workspace_id text NOT NULL,
    session_id text NOT NULL,
    step text NOT NULL,
    claim_id text NOT NULL,
    timing text NOT NULL,
    result text NOT NULL,
    reason text DEFAULT ''::text NOT NULL,
    item_key text DEFAULT ''::text NOT NULL,
    blob_key text DEFAULT ''::text NOT NULL,
    stored_md5 text DEFAULT ''::text NOT NULL,
    stored_size bigint,
    sha256 text DEFAULT ''::text NOT NULL,
    size bigint,
    received_at_ms bigint NOT NULL,
    stored_at_ms bigint,
    expires_at_ms bigint,
    reconciled_at_ms bigint,
    stored_version_id text DEFAULT ''::text NOT NULL,
    stored_by text DEFAULT ''::text NOT NULL,
    CONSTRAINT job_unstored_states_pkey PRIMARY KEY (namespace_id, job_id, attempt_id, invocation_id),
    CONSTRAINT job_unstored_states_job_id_check CHECK ((job_id <> ''::text)),
    CONSTRAINT job_unstored_states_attempt_id_check CHECK ((attempt_id <> ''::text)),
    CONSTRAINT job_unstored_states_invocation_id_check CHECK ((invocation_id <> ''::text)),
    CONSTRAINT job_unstored_states_workspace_id_check CHECK ((workspace_id <> ''::text)),
    CONSTRAINT job_unstored_states_session_id_check CHECK ((session_id <> ''::text)),
    CONSTRAINT job_unstored_states_step_check CHECK ((step <> ''::text)),
    CONSTRAINT job_unstored_states_claim_id_check CHECK ((claim_id <> ''::text)),
    CONSTRAINT job_unstored_states_timing_check CHECK ((timing = ANY (ARRAY['timely'::text, 'late'::text]))),
    CONSTRAINT job_unstored_states_result_check CHECK ((result = ANY (ARRAY['kept'::text, 'lost'::text]))),
    CONSTRAINT job_unstored_states_reason_check CHECK ((reason = ANY (ARRAY[''::text, 'too-large'::text, 'not-readable'::text, 'not-accepted'::text]))),
    CONSTRAINT job_unstored_states_shape_check CHECK (
        (result = 'kept'::text AND reason = ''::text AND item_key <> ''::text AND blob_key <> ''::text
            AND stored_md5 <> ''::text AND stored_size IS NOT NULL AND stored_at_ms IS NOT NULL)
        OR (result = 'lost'::text AND reason <> ''::text AND item_key = ''::text AND blob_key = ''::text
            AND stored_md5 = ''::text AND stored_size IS NULL AND stored_at_ms IS NULL)),
    CONSTRAINT job_unstored_states_stored_check CHECK ((stored_version_id = ''::text) = (stored_by = ''::text)),
    CONSTRAINT job_unstored_states_size_check CHECK ((size IS NULL OR size >= 0)),
    CONSTRAINT job_unstored_states_stored_pair_check CHECK ((stored_size IS NULL) = (stored_at_ms IS NULL)),
    CONSTRAINT job_unstored_states_blob_key_check CHECK ((length(blob_key) <= 512)),
    CONSTRAINT job_unstored_states_sha256_check CHECK ((sha256 = ''::text OR (length(sha256) = 64 AND sha256 ~ '^[0-9a-f]{64}$'::text)))
);

CREATE INDEX job_unstored_states_expiry ON job_unstored_states USING btree (expires_at_ms) WHERE (expires_at_ms > 0);

CREATE INDEX job_unstored_states_job ON job_unstored_states USING btree (job_id);

CREATE TABLE jobs (
    id text NOT NULL,
    namespace_id text NOT NULL,
    unit_id text NOT NULL,
    seq bigint NOT NULL,
    state text NOT NULL,
    wait text NOT NULL,
    current_phase bigint NOT NULL,
    current_changes boolean NOT NULL,
    current_operation text NOT NULL,
    idempotency_key text NOT NULL,
    version bigint NOT NULL,
    body text NOT NULL,
    created_at_ms bigint NOT NULL,
    updated_at_ms bigint NOT NULL,
    state_changed_at_ms bigint DEFAULT 0 NOT NULL
);

CREATE TABLE local_user_resets (
    id text NOT NULL,
    user_id text NOT NULL,
    principal_id text NOT NULL,
    digest text NOT NULL,
    purpose text NOT NULL,
    created_by text NOT NULL,
    reason text DEFAULT ''::text NOT NULL,
    revoke_access_tokens boolean DEFAULT false NOT NULL,
    created_at_ms bigint NOT NULL,
    expires_at_ms bigint NOT NULL,
    CONSTRAINT local_user_resets_check CHECK ((expires_at_ms > created_at_ms)),
    CONSTRAINT local_user_resets_digest_check CHECK ((digest ~ '^[0-9a-f]{64}$'::text)),
    CONSTRAINT local_user_resets_purpose_check CHECK ((purpose = ANY (ARRAY['set-up'::text, 'reset'::text])))
);

CREATE TABLE local_users (
    id text NOT NULL,
    principal_id text NOT NULL,
    user_name text NOT NULL,
    password_hash text DEFAULT ''::text NOT NULL,
    password_set_at_ms bigint DEFAULT 0 NOT NULL,
    change_required boolean DEFAULT false NOT NULL,
    demo boolean DEFAULT false NOT NULL,
    created_by text NOT NULL,
    created_at_ms bigint NOT NULL,
    CONSTRAINT local_users_check CHECK (((password_hash <> ''::text) OR ((NOT change_required) AND (password_set_at_ms = 0)))),
    CONSTRAINT local_users_password_hash_check CHECK (((password_hash = ''::text) OR ((length(password_hash) <= 256) AND ("left"(password_hash, 15) = '$argon2id$v=19$'::text)))),
    CONSTRAINT local_users_user_name_check CHECK ((user_name ~ '^[a-z0-9][a-z0-9._-]{0,63}$'::text))
);

CREATE TABLE manual_locks (
    kind text NOT NULL,
    object_id text NOT NULL,
    namespace text NOT NULL,
    holder text NOT NULL,
    reason text NOT NULL,
    since_ms bigint NOT NULL,
    CONSTRAINT manual_locks_holder_check CHECK ((holder <> ''::text)),
    CONSTRAINT manual_locks_kind_check CHECK ((kind = ANY (ARRAY['unit'::text, 'collection'::text, 'namespace'::text]))),
    CONSTRAINT manual_locks_reason_check CHECK (((reason <> ''::text) AND (char_length(reason) <= 500)))
);

CREATE TABLE member_removal_alerts (
    source_kind text NOT NULL,
    source_id text NOT NULL,
    alerted_at_ms bigint NOT NULL,
    CONSTRAINT member_removal_alerts_alerted_at_ms_check CHECK ((alerted_at_ms > 0)),
    CONSTRAINT member_removal_alerts_source_id_check CHECK ((source_id <> ''::text)),
    CONSTRAINT member_removal_alerts_source_kind_check CHECK ((source_kind = ANY (ARRAY['identity-provider'::text, 'scim-token'::text])))
);

CREATE TABLE member_removals (
    id text NOT NULL,
    source_kind text NOT NULL,
    source_id text NOT NULL,
    group_id text NOT NULL,
    removed bigint NOT NULL,
    members_before bigint NOT NULL,
    at_ms bigint NOT NULL,
    CONSTRAINT member_removals_at_ms_check CHECK ((at_ms > 0)),
    CONSTRAINT member_removals_group_id_check CHECK ((group_id <> ''::text)),
    CONSTRAINT member_removals_members_before_check CHECK ((members_before >= removed)),
    CONSTRAINT member_removals_removed_check CHECK ((removed >= 1)),
    CONSTRAINT member_removals_source_id_check CHECK ((source_id <> ''::text)),
    CONSTRAINT member_removals_source_kind_check CHECK ((source_kind = ANY (ARRAY['identity-provider'::text, 'scim-token'::text])))
);

CREATE TABLE mfa_enrollment_codes (
    id text NOT NULL,
    person_id text NOT NULL,
    digest text NOT NULL,
    created_by text NOT NULL,
    reason text NOT NULL,
    created_at_ms bigint NOT NULL,
    expires_at_ms bigint NOT NULL,
    CONSTRAINT mfa_enrollment_codes_check CHECK ((((expires_at_ms - created_at_ms) >= 600000) AND ((expires_at_ms - created_at_ms) <= 604800000))),
    CONSTRAINT mfa_enrollment_codes_created_by_check CHECK (((length(created_by) >= 1) AND (length(created_by) <= 128) AND (created_by <> person_id))),
    CONSTRAINT mfa_enrollment_codes_digest_check CHECK ((digest ~ '^[0-9a-f]{64}$'::text)),
    CONSTRAINT mfa_enrollment_codes_id_check CHECK ((("left"(id, 4) = 'enc-'::text) AND (length(id) <= 128))),
    CONSTRAINT mfa_enrollment_codes_reason_check CHECK (((length(reason) >= 1) AND (length(reason) <= 500)))
);

CREATE TABLE mfa_pending_sign_ins (
    digest text NOT NULL,
    id text NOT NULL,
    person_id text NOT NULL,
    method text NOT NULL,
    source_ip text DEFAULT ''::text NOT NULL,
    user_agent text DEFAULT ''::text NOT NULL,
    failures bigint DEFAULT 0 NOT NULL,
    enrolls_only boolean DEFAULT false NOT NULL,
    created_at_ms bigint NOT NULL,
    first_at_ms bigint NOT NULL,
    expires_at_ms bigint NOT NULL,
    CONSTRAINT mfa_pending_sign_ins_check CHECK (((expires_at_ms > created_at_ms) AND ((expires_at_ms - created_at_ms) <= 300000))),
    CONSTRAINT mfa_pending_sign_ins_digest_check CHECK ((digest ~ '^[0-9a-f]{64}$'::text)),
    CONSTRAINT mfa_pending_sign_ins_failures_check CHECK (((failures >= 0) AND (failures <= 5))),
    CONSTRAINT mfa_pending_sign_ins_id_check CHECK ((("left"(id, 4) = 'psi-'::text) AND (length(id) <= 128))),
    CONSTRAINT mfa_pending_sign_ins_method_check CHECK ((method = ANY (ARRAY['password'::text, 'ldap'::text]))),
    CONSTRAINT mfa_pending_sign_ins_source_ip_check CHECK ((octet_length(source_ip) <= 64)),
    CONSTRAINT mfa_pending_sign_ins_user_agent_check CHECK ((octet_length(user_agent) <= 512))
);

CREATE TABLE mfa_recovery_codes (
    person_id text NOT NULL,
    digest text NOT NULL,
    CONSTRAINT mfa_recovery_codes_digest_check CHECK ((digest ~ '^[0-9a-f]{64}$'::text))
);

CREATE TABLE mfa_totp_attempts (
    id text NOT NULL,
    person_id text NOT NULL,
    totp_id text NOT NULL,
    count bigint NOT NULL,
    at_ms bigint NOT NULL,
    expires_at_ms bigint NOT NULL,
    consumed_at_ms bigint,
    CONSTRAINT mfa_totp_attempts_check CHECK ((expires_at_ms > at_ms)),
    CONSTRAINT mfa_totp_attempts_count_check CHECK ((count >= 0)),
    CONSTRAINT mfa_totp_attempts_id_check CHECK ((("left"(id, 4) = 'tra-'::text) AND (length(id) <= 128)))
);

CREATE TABLE mfa_totp_factors (
    id text NOT NULL,
    person_id text NOT NULL,
    sealed bytea NOT NULL,
    pending boolean NOT NULL,
    pending_until_ms bigint DEFAULT 0 NOT NULL,
    last_step bigint DEFAULT 0 NOT NULL,
    failures bigint DEFAULT 0 NOT NULL,
    locked_until_ms bigint DEFAULT 0 NOT NULL,
    disabled boolean DEFAULT false NOT NULL,
    sign_in_failures bigint DEFAULT 0 NOT NULL,
    sign_in_locked_until_ms bigint DEFAULT 0 NOT NULL,
    CONSTRAINT mfa_totp_factors_failures_check CHECK ((failures >= 0)),
    CONSTRAINT mfa_totp_factors_id_check CHECK ((("left"(id, 4) = 'tot-'::text) AND (length(id) <= 128))),
    CONSTRAINT mfa_totp_factors_last_step_check CHECK (((last_step >= 0) AND (last_step <= 8446743359::bigint))),
    CONSTRAINT mfa_totp_factors_locked_until_ms_check CHECK (((locked_until_ms >= 0) AND (locked_until_ms <= 253402300799999::bigint))),
    CONSTRAINT mfa_totp_factors_pending_until_ms_check CHECK (((pending_until_ms >= 0) AND (pending_until_ms <= 253402300799999::bigint))),
    CONSTRAINT mfa_totp_factors_sealed_check CHECK (((length(sealed) >= 1) AND (length(sealed) <= 4096))),
    CONSTRAINT mfa_totp_factors_sign_in_failures_check CHECK ((sign_in_failures >= 0)),
    CONSTRAINT mfa_totp_factors_sign_in_locked_until_ms_check CHECK (((sign_in_locked_until_ms >= 0) AND (sign_in_locked_until_ms <= 253402300799999::bigint)))
);

CREATE TABLE name_lock_key (
    id integer NOT NULL,
    key bytea NOT NULL,
    CONSTRAINT name_lock_key_id_check CHECK ((id = 1)),
    CONSTRAINT name_lock_key_key_check CHECK ((length(key) = 32))
);

CREATE TABLE name_locks (
    scope text NOT NULL,
    name text NOT NULL,
    sub text DEFAULT ''::text NOT NULL,
    failures bigint DEFAULT 0 NOT NULL,
    locked_until_ms bigint DEFAULT 0 NOT NULL,
    level bigint DEFAULT 0 NOT NULL,
    last_failure_ms bigint DEFAULT 0 NOT NULL,
    last_lock_end_ms bigint DEFAULT 0 NOT NULL,
    reset_after_ms bigint DEFAULT 0 NOT NULL,
    CONSTRAINT name_locks_failures_check CHECK ((failures >= 0)),
    CONSTRAINT name_locks_last_failure_ms_check CHECK ((last_failure_ms >= 0)),
    CONSTRAINT name_locks_last_lock_end_ms_check CHECK ((last_lock_end_ms >= 0)),
    CONSTRAINT name_locks_level_check CHECK (((level >= 0) AND (level <= 64))),
    CONSTRAINT name_locks_locked_until_ms_check CHECK ((locked_until_ms >= 0)),
    CONSTRAINT name_locks_name_check CHECK (((length(name) >= 1) AND (length(name) <= 256))),
    CONSTRAINT name_locks_reset_after_ms_check CHECK ((reset_after_ms >= 0)),
    CONSTRAINT name_locks_scope_check CHECK ((scope ~ '^[a-z]{1,32}$'::text)),
    CONSTRAINT name_locks_sub_check CHECK ((length(sub) <= 256))
);

CREATE TABLE namespaces (
    name text NOT NULL,
    primary_installation text CONSTRAINT namespaces_home_region_not_null NOT NULL,
    failover_version bigint NOT NULL,
    created_at_ms bigint NOT NULL,
    allow_forced_writes boolean DEFAULT false NOT NULL,
    allow_unlocked_writes boolean DEFAULT false NOT NULL,
    id text NOT NULL,
    output_sharing_default text DEFAULT 'nobody'::text NOT NULL,
    source_filter text DEFAULT ''::text NOT NULL,
    CONSTRAINT namespaces_id_format CHECK ((id ~~ 'ns-_%'::text)),
    CONSTRAINT namespaces_output_sharing_default_check CHECK ((output_sharing_default = ANY (ARRAY['nobody'::text, 'namespace'::text]))),
    CONSTRAINT namespaces_source_filter_check CHECK (((octet_length(source_filter) <= 1048576) AND ((source_filter = ''::text) OR pg_input_is_valid(source_filter, 'jsonb'::text))))
);

CREATE TABLE notification_cursors (
    name text NOT NULL,
    scope text NOT NULL,
    sequence bigint NOT NULL
);

CREATE TABLE notification_deliveries (
    id text NOT NULL,
    scope text NOT NULL,
    notification_id text NOT NULL,
    subscription_id text NOT NULL,
    sink_id text NOT NULL,
    contact text NOT NULL,
    principal text NOT NULL,
    state text NOT NULL,
    attempts bigint NOT NULL,
    created_at_ms bigint NOT NULL,
    redeliveries bigint NOT NULL CHECK (redeliveries >= 0),
    next_at_ms bigint NOT NULL,
    last_error text NOT NULL,
    delivered_at_ms bigint NOT NULL,
    owner text NOT NULL,
    lease_until_ms bigint NOT NULL,
    version bigint NOT NULL
);

CREATE TABLE notification_sequences (
    scope text NOT NULL,
    last_sequence bigint NOT NULL
);

CREATE TABLE notification_sink_refs (
    scope text NOT NULL,
    ref text NOT NULL
);

CREATE TABLE notification_sink_secrets (
    scope text NOT NULL,
    ref text NOT NULL,
    sink_id text NOT NULL,
    "position" bigint NOT NULL,
    ciphertext bytea NOT NULL
);

CREATE TABLE notification_sinks (
    id text NOT NULL,
    scope text NOT NULL,
    kind text NOT NULL,
    name text NOT NULL,
    platform text NOT NULL,
    target text NOT NULL,
    created_by text NOT NULL,
    version bigint NOT NULL
);

CREATE TABLE notification_subscriptions (
    id text NOT NULL,
    scope text NOT NULL,
    sink_id text NOT NULL,
    types text NOT NULL,
    objects text NOT NULL,
    tools text NOT NULL,
    min_severity bigint NOT NULL,
    state text NOT NULL,
    reason text NOT NULL,
    created_by text NOT NULL,
    version bigint NOT NULL
);

CREATE TABLE notifications (
    scope text NOT NULL,
    sequence bigint NOT NULL,
    id text NOT NULL,
    type text NOT NULL,
    object text NOT NULL,
    object_id text NOT NULL,
    subject text NOT NULL,
    agent text NOT NULL,
    severity bigint NOT NULL,
    summary text NOT NULL,
    links text NOT NULL,
    attributes text NOT NULL,
    recipients text NOT NULL,
    dedupe_key text NOT NULL,
    at_ms bigint NOT NULL
);

CREATE TABLE object_context (
    namespace_id text NOT NULL,
    object_kind text NOT NULL,
    object_id text NOT NULL,
    tool text NOT NULL,
    resource_key text NOT NULL,
    source text NOT NULL,
    fields text NOT NULL,
    warning text NOT NULL,
    item_id text NOT NULL,
    item_seq bigint NOT NULL,
    resource_deleted_at_ms bigint,
    marks_seq bigint NOT NULL,
    updated_at_ms bigint NOT NULL,
    updated_by text NOT NULL,
    CONSTRAINT object_context_object_kind_check CHECK ((object_kind = ANY (ARRAY['namespace'::text, 'collection'::text, 'unit'::text, 'resource'::text, 'blueprint'::text]))),
    CONSTRAINT object_context_source_check CHECK ((source = ANY (ARRAY['api'::text, 'output'::text])))
);

CREATE TABLE object_context_owners (
    namespace_id text NOT NULL,
    owner text NOT NULL,
    object_kind text NOT NULL,
    object_id text NOT NULL,
    resource_key text NOT NULL,
    source text NOT NULL
);

CREATE TABLE oidc_providers (
    provider_id text NOT NULL,
    issuer text NOT NULL,
    created_at_ms bigint NOT NULL
);

CREATE TABLE output_sharing_rule_outputs (
    namespace text NOT NULL,
    rule_id text NOT NULL,
    name text NOT NULL,
    secret boolean NOT NULL,
    CONSTRAINT output_sharing_rule_outputs_name_check CHECK (((octet_length(name) >= 1) AND (octet_length(name) <= 256)))
);

CREATE TABLE output_sharing_rules (
    namespace text NOT NULL,
    id text NOT NULL,
    producer_kind text NOT NULL,
    producer_id text DEFAULT ''::text NOT NULL,
    consumer_kind text NOT NULL,
    consumer_namespace text NOT NULL,
    consumer_id text DEFAULT ''::text NOT NULL,
    created_by text NOT NULL,
    created_at_ms bigint NOT NULL,
    shares_each_plain boolean NOT NULL,
    version bigint NOT NULL,
    CONSTRAINT output_sharing_rules_namespace_check CHECK ((consumer_namespace = namespace)),
    CONSTRAINT output_sharing_rules_consumer_check CHECK ((((consumer_kind = 'namespace'::text) AND (consumer_id = ''::text)) OR ((consumer_kind = ANY (ARRAY['unit'::text, 'collection'::text])) AND (consumer_id <> ''::text)))),
    CONSTRAINT output_sharing_rules_created_at_ms_check CHECK ((created_at_ms >= 0)),
    CONSTRAINT output_sharing_rules_created_by_check CHECK ((created_by <> ''::text)),
    CONSTRAINT output_sharing_rules_id_check CHECK (((length(id) >= 1) AND (length(id) <= 64) AND (id ~ '^[a-z0-9_-]+$'::text))),
    CONSTRAINT output_sharing_rules_producer_check CHECK (((producer_kind = 'namespace'::text) = (producer_id = ''::text))),
    CONSTRAINT output_sharing_rules_producer_kind_check CHECK ((producer_kind = ANY (ARRAY['unit'::text, 'collection'::text, 'namespace'::text]))),
    CONSTRAINT output_sharing_rules_version_check CHECK ((version >= 1))
);

CREATE TABLE passkey_challenges (
    digest text NOT NULL,
    kind text NOT NULL,
    principal_id text NOT NULL,
    pending_id text DEFAULT ''::text NOT NULL,
    session_id text DEFAULT ''::text NOT NULL,
    created_at_ms bigint NOT NULL,
    expires_at_ms bigint NOT NULL,
    CONSTRAINT passkey_challenges_check CHECK (((expires_at_ms > created_at_ms) AND ((expires_at_ms - created_at_ms) <= 300000))),
    CONSTRAINT passkey_challenges_digest_check CHECK ((digest ~ '^[0-9a-f]{64}$'::text)),
    CONSTRAINT passkey_challenges_kind_check CHECK ((kind = ANY (ARRAY['register'::text, 'second-factor'::text, 'fresh'::text]))),
    CONSTRAINT passkey_challenges_pending_id_check CHECK ((length(pending_id) <= 128)),
    CONSTRAINT passkey_challenges_principal_id_check CHECK (((length(principal_id) >= 1) AND (length(principal_id) <= 128))),
    CONSTRAINT passkey_challenges_session_id_check CHECK ((length(session_id) <= 128))
);

CREATE TABLE passkeys (
    id text NOT NULL,
    principal_id text NOT NULL,
    name text NOT NULL,
    credential_id bytea NOT NULL,
    public_key bytea NOT NULL,
    transports text DEFAULT ''::text NOT NULL,
    aaguid bytea NOT NULL,
    sign_count bigint DEFAULT 0 NOT NULL,
    backup_eligible boolean DEFAULT false NOT NULL,
    created_at_ms bigint NOT NULL,
    last_used_at_ms bigint DEFAULT 0 NOT NULL,
    suspended_at_ms bigint DEFAULT 0 NOT NULL,
    CONSTRAINT passkeys_aaguid_check CHECK ((length(aaguid) = 16)),
    CONSTRAINT passkeys_credential_id_check CHECK (((length(credential_id) >= 1) AND (length(credential_id) <= 1023))),
    CONSTRAINT passkeys_id_check CHECK ((("left"(id, 4) = 'pky-'::text) AND (length(id) <= 128))),
    CONSTRAINT passkeys_last_used_at_ms_check CHECK ((last_used_at_ms >= 0)),
    CONSTRAINT passkeys_name_check CHECK (((char_length(name) >= 1) AND (char_length(name) <= 100))),
    CONSTRAINT passkeys_public_key_check CHECK (((length(public_key) >= 1) AND (length(public_key) <= 4096))),
    CONSTRAINT passkeys_sign_count_check CHECK (((sign_count >= 0) AND (sign_count <= '4294967295'::bigint))),
    CONSTRAINT passkeys_suspended_at_ms_check CHECK ((suspended_at_ms >= 0)),
    CONSTRAINT passkeys_transports_check CHECK (((length(transports) <= 64) AND (transports ~ '^[a-z,-]*$'::text)))
);

CREATE TABLE person_preferences (
    principal_id text NOT NULL,
    document text NOT NULL,
    updated_at_ms bigint NOT NULL,
    CONSTRAINT person_preferences_document_check CHECK (((char_length(document) <= 4096) AND (jsonb_typeof((document)::jsonb) = 'object'::text)))
);

CREATE TABLE placement_rules (
    id text NOT NULL,
    namespace text NOT NULL,
    "position" integer NOT NULL,
    tool text NOT NULL,
    project text NOT NULL,
    stack text NOT NULL,
    collection_id text NOT NULL,
    created_by text NOT NULL,
    created_at_ms bigint NOT NULL,
    CONSTRAINT placement_rules_position_check CHECK (("position" >= 1))
);

CREATE TABLE plan_upload_attempts (
    attempt_id   TEXT NOT NULL PRIMARY KEY,
    namespace_id TEXT NOT NULL,
    workspace_id TEXT NOT NULL,
    display_key  TEXT NOT NULL UNIQUE,
    apply_key    TEXT NOT NULL UNIQUE,
    created_at_ms BIGINT NOT NULL CHECK (created_at_ms > 0)
);

CREATE TABLE preview_exemptions (
    id             TEXT NOT NULL PRIMARY KEY,
    namespace_id   TEXT NOT NULL,
    unit_id        TEXT NOT NULL,
    rule_id        TEXT NOT NULL,
    revision       TEXT NOT NULL,
    class_id       TEXT NOT NULL,
    principal_id   TEXT NOT NULL,
    creator_id     TEXT NOT NULL,
    reason         TEXT NOT NULL,
    created_at_ms  BIGINT NOT NULL,
    expiry         TEXT NOT NULL,
    end_ms         BIGINT NOT NULL,
    revoked_at_ms  BIGINT NOT NULL
);

CREATE UNIQUE INDEX preview_exemptions_current ON preview_exemptions
    (namespace_id, unit_id, rule_id, revision, class_id, principal_id)
    WHERE revoked_at_ms = 0;

CREATE TABLE principal_groups (
    id text NOT NULL,
    name text NOT NULL,
    name_key text NOT NULL,
    description text DEFAULT ''::text NOT NULL,
    source text DEFAULT 'local'::text NOT NULL,
    created_at_ms bigint NOT NULL,
    updated_at_ms bigint NOT NULL,
    deleted_at_ms bigint,
    closed_to_identity_provider boolean DEFAULT false NOT NULL,
    trusted_by text DEFAULT ''::text NOT NULL,
    trusted_at_ms bigint,
    CONSTRAINT principal_groups_trust_check CHECK (((trusted_at_ms IS NULL) = (trusted_by = ''::text)))
);

CREATE TABLE principal_session_generations (
    principal_id text NOT NULL,
    generation bigint NOT NULL,
    CONSTRAINT principal_session_generations_generation_check CHECK ((generation >= 2))
);

CREATE TABLE principals (
    id text NOT NULL,
    subject text NOT NULL,
    display_name text DEFAULT ''::text NOT NULL,
    kind text NOT NULL,
    source text DEFAULT 'local'::text NOT NULL,
    created_at_ms bigint NOT NULL,
    updated_at_ms bigint NOT NULL,
    deleted_at_ms bigint,
    disabled_at_ms bigint,
    last_active_at_ms bigint DEFAULT 0 NOT NULL,
    last_sign_in_at_ms bigint,
    namespace_id text,
    break_glass boolean DEFAULT false NOT NULL,
    name text,
    CONSTRAINT principals_name CHECK (CASE
        WHEN kind = 'service' AND namespace_id IS NOT NULL
            THEN name IS NOT NULL AND name ~ '^[A-Za-z0-9][A-Za-z0-9._@+-]{0,127}$' AND subject = 'namespace-principal:' || id
        ELSE name IS NULL AND lower(substr(subject, 1, 20) COLLATE "C") <> 'namespace-principal:'
    END)
);

CREATE TABLE profile_attachments (
    namespace_id text NOT NULL,
    id text NOT NULL,
    profile_id text NOT NULL,
    object_kind text NOT NULL,
    object_id text NOT NULL,
    tag text NOT NULL,
    "position" bigint NOT NULL,
    authority_id text NOT NULL,
    created_by text NOT NULL,
    created_at_ms bigint NOT NULL,
    version bigint NOT NULL,
    CONSTRAINT profile_attachments_authority_check CHECK (((authority_id <> ''::text) AND (created_by <> ''::text))),
    CONSTRAINT profile_attachments_id_check CHECK ((id ~ '^pat-[a-z0-9-]{1,63}$'::text)),
    CONSTRAINT profile_attachments_object_check CHECK ((((object_kind = 'namespace'::text) AND (object_id = ''::text)) OR ((object_kind = ANY (ARRAY['collection'::text, 'unit'::text])) AND (object_id <> ''::text)))),
    CONSTRAINT profile_attachments_position_check CHECK ((("position" >= 1) AND ("position" <= 100))),
    CONSTRAINT profile_attachments_tag_check CHECK (((length(tag) >= 1) AND (length(tag) <= 63))),
    CONSTRAINT profile_attachments_version_check CHECK ((version >= 1))
);

CREATE TABLE profile_open_sessions (
    namespace_id text NOT NULL,
    id text NOT NULL,
    root_profile_id text NOT NULL,
    owner_kind text NOT NULL,
    owner_id text NOT NULL,
    consumer text NOT NULL,
    paths text NOT NULL,
    sealed bytea NOT NULL,
    created_at_ms bigint NOT NULL,
    expires_at_ms bigint NOT NULL,
    CONSTRAINT profile_open_sessions_check CHECK ((expires_at_ms > created_at_ms)),
    CONSTRAINT profile_open_sessions_consumer_check CHECK ((consumer = ANY (ARRAY['api'::text, 'console'::text, 'pulumi'::text]))),
    CONSTRAINT profile_open_sessions_id_check CHECK (((id ~~ 'pos-%'::text) AND (length(id) > 4))),
    CONSTRAINT profile_open_sessions_owner_id_check CHECK ((owner_id <> ''::text)),
    CONSTRAINT profile_open_sessions_owner_kind_check CHECK ((owner_kind = 'principal'::text)),
    CONSTRAINT profile_open_sessions_paths_check CHECK ((jsonb_typeof((paths)::jsonb) = 'array'::text)),
    CONSTRAINT profile_open_sessions_sealed_check CHECK ((length(sealed) > 0))
);

CREATE TABLE profile_labels (
    namespace_id text NOT NULL,
    profile_id text NOT NULL,
    label_key text NOT NULL,
    label_value text NOT NULL,
    CONSTRAINT profile_labels_check CHECK (((length(label_key) >= 1) AND (length(label_key) <= 128) AND (length(label_value) <= 256)))
);

CREATE TABLE profile_references (
    namespace_id text NOT NULL,
    profile_id text NOT NULL,
    number bigint NOT NULL,
    target_id text NOT NULL,
    CONSTRAINT profile_references_check CHECK ((target_id <> profile_id))
);

CREATE TABLE profile_retractions (
    namespace_id text NOT NULL,
    profile_id text NOT NULL,
    number bigint NOT NULL,
    replacement bigint,
    reason text NOT NULL,
    retracted_by text NOT NULL,
    retracted_at_ms bigint NOT NULL,
    CONSTRAINT profile_retractions_check CHECK (((replacement <> number) AND (reason <> ''::text) AND (retracted_by <> ''::text)))
);

CREATE TABLE profile_revision_units (
    namespace_id text NOT NULL,
    profile_id text NOT NULL,
    number bigint NOT NULL,
    block text NOT NULL,
    unit_key text NOT NULL,
    tool text NOT NULL,
    unit_id text NOT NULL,
    unit_name text NOT NULL,
    CONSTRAINT profile_revision_units_check CHECK (((block <> ''::text) AND (unit_key <> ''::text) AND (tool <> ''::text) AND (unit_id <> ''::text) AND (unit_name <> ''::text)))
);

CREATE TABLE profile_revisions (
    namespace_id text NOT NULL,
    profile_id text NOT NULL,
    number bigint NOT NULL,
    document text NOT NULL,
    document_sha256 text NOT NULL,
    author text NOT NULL,
    created_at_ms bigint NOT NULL,
    reason text NOT NULL,
    CONSTRAINT profile_revisions_number_check CHECK ((number >= 1))
);

CREATE TABLE profile_tags (
    namespace_id text NOT NULL,
    profile_id text NOT NULL,
    name text NOT NULL,
    number bigint NOT NULL,
    updated_by text NOT NULL,
    updated_at_ms bigint NOT NULL,
    CONSTRAINT profile_tags_name_check CHECK (((name <> 'latest'::text) AND (length(name) >= 1) AND (length(name) <= 63))),
    CONSTRAINT profile_tags_updated_by_check CHECK ((updated_by <> ''::text))
);

CREATE TABLE profiles (
    namespace_id text NOT NULL,
    id text NOT NULL,
    name text NOT NULL,
    latest bigint NOT NULL,
    created_by text NOT NULL,
    created_at_ms bigint NOT NULL,
    updated_at_ms bigint NOT NULL,
    deleted_at_ms bigint NOT NULL,
    purge_after_ms bigint NOT NULL,
    deletion_protection boolean NOT NULL,
    CONSTRAINT profiles_latest_check CHECK ((latest >= 1)),
    CONSTRAINT profiles_purge_after_check CHECK ((((deleted_at_ms = 0) AND (purge_after_ms = 0)) OR ((deleted_at_ms <> 0) AND (purge_after_ms > deleted_at_ms))))
);

CREATE TABLE proxy_rule_sets (
    namespace_id text NOT NULL,
    scope_kind text NOT NULL,
    unit_id text NOT NULL,
    document text NOT NULL,
    digest text NOT NULL,
    version bigint NOT NULL,
    updated_at_ms bigint NOT NULL,
    CONSTRAINT proxy_rule_sets_check CHECK ((((scope_kind = 'namespace'::text) AND (unit_id = ''::text)) OR ((scope_kind = 'unit'::text) AND (unit_id <> ''::text)))),
    CONSTRAINT proxy_rule_sets_scope_kind_check CHECK ((scope_kind = ANY (ARRAY['namespace'::text, 'unit'::text]))),
    CONSTRAINT proxy_rule_sets_version_check CHECK ((version >= 1))
);

CREATE TABLE quota_keys (
    namespace_id text NOT NULL,
    blueprint text NOT NULL,
    kind text NOT NULL,
    scope text NOT NULL,
    settled_count bigint DEFAULT 0 NOT NULL,
    CONSTRAINT quota_keys_kind_check CHECK ((kind = ANY (ARRAY['units'::text, 'requests'::text, 'expr'::text]))),
    CONSTRAINT quota_keys_settled_count_check CHECK ((settled_count >= 0))
);

CREATE TABLE quota_requests (
    id text NOT NULL,
    namespace_id text NOT NULL,
    blueprint text NOT NULL,
    kind text NOT NULL,
    scope text NOT NULL,
    at_ms bigint NOT NULL,
    CONSTRAINT quota_requests_kind_check CHECK ((kind = 'requests'::text))
);

CREATE TABLE quota_reservation_keys (
    namespace_id text NOT NULL,
    reservation_id text NOT NULL,
    blueprint text NOT NULL,
    kind text NOT NULL,
    scope text NOT NULL,
    CONSTRAINT quota_reservation_keys_kind_check CHECK ((kind = 'units'::text))
);

CREATE TABLE quota_reservations (
    namespace_id text NOT NULL,
    id text NOT NULL,
    state text NOT NULL,
    at_ms bigint NOT NULL,
    ends_at_ms bigint NOT NULL,
    CONSTRAINT quota_reservations_check CHECK ((ends_at_ms > at_ms)),
    CONSTRAINT quota_reservations_state_check CHECK ((state = ANY (ARRAY['open'::text, 'settled'::text, 'released'::text])))
);

CREATE TABLE redactions (
    id text NOT NULL PRIMARY KEY,
    namespace_id text NOT NULL,
    tool text NOT NULL,
    unit_id text NOT NULL,
    kind text NOT NULL,
    item_id text NOT NULL,
    cause text NOT NULL,
    reason text NOT NULL,
    actor_subject text NOT NULL,
    actor_token_id text NOT NULL,
    actor_job_id text NOT NULL,
    item_key_id text NOT NULL,
    audit_hash text NOT NULL,
    blob_keys text DEFAULT '[]'::text NOT NULL,
    key_blobs text DEFAULT '[]'::text NOT NULL,
    redacted_at_ms bigint NOT NULL,
    CONSTRAINT redactions_id_check CHECK ((substr(id, 1, 4) = 'rdx-'::text AND length(id) BETWEEN 5 AND 100)),
    CONSTRAINT redactions_tool_check CHECK ((tool <> ''::text)),
    CONSTRAINT redactions_unit_id_check CHECK ((unit_id <> ''::text)),
    CONSTRAINT redactions_kind_check CHECK ((kind = ANY (ARRAY['state'::text, 'plan'::text, 'job-log'::text, 'file-set'::text, 'unstored-state'::text]))),
    CONSTRAINT redactions_item_id_check CHECK ((item_id <> ''::text)),
    CONSTRAINT redactions_cause_check CHECK ((cause = ANY (ARRAY['request'::text, 'retention'::text, 'restore'::text]))),
    CONSTRAINT redactions_actor_subject_check CHECK ((actor_subject <> ''::text)),
    CONSTRAINT redactions_item_key_id_check CHECK ((item_key_id <> ''::text)),
    CONSTRAINT redactions_item_key UNIQUE (namespace_id, tool, unit_id, kind, item_id)
);

CREATE INDEX mfa_enrollment_codes_expiry ON mfa_enrollment_codes USING btree (expires_at_ms);

CREATE INDEX mfa_pending_sign_ins_expiry ON mfa_pending_sign_ins USING btree (expires_at_ms);

CREATE INDEX mfa_totp_attempts_totp ON mfa_totp_attempts USING btree (totp_id);

CREATE UNIQUE INDEX mfa_totp_factors_active ON mfa_totp_factors USING btree (person_id) WHERE (NOT pending);

CREATE UNIQUE INDEX mfa_totp_factors_pending ON mfa_totp_factors USING btree (person_id) WHERE pending;

CREATE INDEX redactions_unit_time ON redactions USING btree (namespace_id, tool, unit_id, redacted_at_ms, id);

CREATE TABLE redaction_targets (
    redaction_id text NOT NULL,
    ordinal bigint NOT NULL,
    kind text NOT NULL,
    ref text NOT NULL,
    state text NOT NULL,
    done_at_ms bigint DEFAULT 0 NOT NULL,
    attempts bigint DEFAULT 0 NOT NULL,
    last_try_at_ms bigint DEFAULT 0 NOT NULL,
    next_try_at_ms bigint DEFAULT 0 NOT NULL,
    reason text DEFAULT ''::text NOT NULL,
    failures bigint DEFAULT 0 NOT NULL,
    erased_count bigint DEFAULT 0 NOT NULL,
    try_id text DEFAULT ''::text NOT NULL,
    CONSTRAINT redaction_targets_pkey PRIMARY KEY (redaction_id, ordinal),
    CONSTRAINT redaction_targets_ref_key UNIQUE (redaction_id, ref),
    CONSTRAINT redaction_targets_ordinal_check CHECK ((ordinal >= 0)),
    CONSTRAINT redaction_targets_kind_check CHECK ((kind = ANY (ARRAY['live'::text, 'backup'::text]))),
    CONSTRAINT redaction_targets_ref_check CHECK ((ref <> ''::text)),
    CONSTRAINT redaction_targets_state_check CHECK ((state = ANY (ARRAY['pending'::text, 'done'::text]))),
    CONSTRAINT redaction_targets_done_at_ms_check CHECK ((done_at_ms >= 0)),
    CONSTRAINT redaction_targets_attempts_check CHECK ((attempts >= 0)),
    CONSTRAINT redaction_targets_last_try_at_ms_check CHECK ((last_try_at_ms >= 0)),
    CONSTRAINT redaction_targets_next_try_at_ms_check CHECK ((next_try_at_ms >= 0)),
    CONSTRAINT redaction_targets_reason_check CHECK ((reason = ANY (ARRAY[''::text, 'invalid-record'::text, 'no-keys'::text, 'no-erase'::text, 'delete-refused'::text, 'old-versions-remain'::text, 'still-used'::text, 'not-allowed'::text, 'unreachable'::text, 'backup-running'::text, 'restore-running'::text, 'time-limit'::text, 'upload-window'::text]))),
    CONSTRAINT redaction_targets_failures_check CHECK ((failures >= 0)),
    CONSTRAINT redaction_targets_erased_count_check CHECK ((erased_count >= 0)),
    CONSTRAINT redaction_targets_live_check CHECK (((kind = 'live'::text) = (ref = '@live'::text)))
);

CREATE INDEX redaction_targets_due ON redaction_targets USING btree (ref, state, next_try_at_ms, redaction_id);

CREATE TABLE registry_blob_holds (
    namespace_id text NOT NULL,
    sha256 text NOT NULL,
    holder text NOT NULL,
    purpose text NOT NULL,
    expires_at_ms bigint NOT NULL,
    CONSTRAINT registry_blob_holds_purpose_check CHECK ((purpose = ANY (ARRAY['publish'::text, 'delete'::text])))
);

CREATE TABLE registry_keys (
    namespace_id text NOT NULL,
    fingerprint text NOT NULL,
    armored_key text NOT NULL,
    added_by text NOT NULL,
    added_at_ms bigint NOT NULL
);

CREATE TABLE registry_releases (
    namespace_id text NOT NULL,
    kind text NOT NULL,
    name text NOT NULL,
    system text NOT NULL,
    version text NOT NULL,
    sums_file text NOT NULL,
    sums_sha256 text NOT NULL,
    signature_file text NOT NULL,
    signature_sha256 text NOT NULL,
    key_fingerprint text NOT NULL,
    protocols text NOT NULL,
    published_by text NOT NULL,
    archives_json text NOT NULL,
    published_at_ms bigint NOT NULL,
    stored_files_json text DEFAULT ''::text NOT NULL,
    corrupt_files TEXT NOT NULL DEFAULT '{}',
    release_state TEXT NOT NULL DEFAULT 'published' CHECK (release_state IN ('published', 'deprecated', 'retracted', 'revoked')),
    CONSTRAINT registry_releases_corrupt_files_check CHECK (((octet_length(corrupt_files) <= 8192) AND CASE WHEN pg_input_is_valid(corrupt_files, 'jsonb'::text) THEN (jsonb_typeof((corrupt_files)::jsonb) = 'object'::text) ELSE false END)),
    CONSTRAINT registry_releases_stored_files_check CHECK (((octet_length(stored_files_json) <= 1048576) AND ((stored_files_json = ''::text) OR pg_input_is_valid(stored_files_json, 'jsonb'::text))))
);

CREATE TABLE registry_sweep_cursor (
    id bigint NOT NULL,
    after_key text NOT NULL,
    updated_at_ms bigint NOT NULL,
    CONSTRAINT registry_sweep_cursor_id_check CHECK ((id = 1))
);

CREATE TABLE remote_runs (
    id text NOT NULL,
    workspace_id text NOT NULL,
    configuration_version_id text NOT NULL,
    created_by text NOT NULL,
    created_at_ms bigint NOT NULL,
    message text NOT NULL,
    end_state text DEFAULT ''::text NOT NULL,
    reason text DEFAULT ''::text NOT NULL,
    ended_at_ms bigint DEFAULT 0 NOT NULL,
    CONSTRAINT remote_runs_created_by_check CHECK ((created_by <> ''::text)),
    CONSTRAINT remote_runs_end_state_check CHECK ((end_state = ANY (ARRAY[''::text, 'errored'::text, 'canceled'::text]))),
    CONSTRAINT remote_runs_ended_at_ms_check CHECK (((end_state = ''::text) = (ended_at_ms = 0))),
    CONSTRAINT remote_runs_id_check CHECK ((id <> ''::text)),
    CONSTRAINT remote_runs_reason_check CHECK (((end_state = ''::text) = (reason = ''::text)))
);

CREATE TABLE roles (
    id text NOT NULL,
    name text NOT NULL,
    name_key text NOT NULL,
    description text DEFAULT ''::text NOT NULL,
    actions text NOT NULL,
    created_at_ms bigint NOT NULL,
    updated_at_ms bigint NOT NULL,
    deleted_at_ms bigint
);

CREATE TABLE runner_claims (
    operation_id text NOT NULL,
    token bigint NOT NULL,
    claimed_at_ms bigint NOT NULL,
    job_id text DEFAULT ''::text NOT NULL,
    phase bigint DEFAULT 0 NOT NULL
);

CREATE TABLE runner_handoff_tokens (
    sha256 text NOT NULL,
    operation_id text NOT NULL,
    token bigint NOT NULL,
    runner_id text NOT NULL,
    kind text NOT NULL,
    issued_at_ms bigint NOT NULL,
    expires_at_ms bigint NOT NULL,
    used_at_ms bigint NOT NULL,
    CONSTRAINT runner_handoff_tokens_kind_check CHECK ((kind = ANY (ARRAY['launcher'::text, 'proxy'::text])))
);

CREATE TABLE runner_join_tokens (
    id text NOT NULL,
    namespace_id text NOT NULL,
    pool_id text NOT NULL,
    sha256 text NOT NULL,
    created_by text NOT NULL,
    created_at_ms bigint NOT NULL,
    expires_at_ms bigint NOT NULL,
    used_at_ms bigint NOT NULL,
    used_by text NOT NULL,
    revoked_at_ms bigint NOT NULL
);

CREATE TABLE runner_nonces (
    subject text NOT NULL,
    nonce text NOT NULL,
    expires_at_ms bigint NOT NULL
);

CREATE TABLE runner_pool_proxy_settings (
    pool_id text NOT NULL,
    allowed_ranges text NOT NULL,
    upstream_url text NOT NULL,
    credential bytea NOT NULL,
    version bigint NOT NULL,
    updated_by text NOT NULL,
    updated_at_ms bigint NOT NULL,
    CONSTRAINT runner_pool_proxy_settings_version_check CHECK ((version >= 1))
);

CREATE TABLE runner_pools (
    id text NOT NULL,
    namespace_id text NOT NULL,
    name text NOT NULL,
    purpose text NOT NULL,
    lease_ms bigint NOT NULL,
    concurrency bigint NOT NULL,
    isolation text NOT NULL,
    git_mode text NOT NULL,
    git_helper text NOT NULL,
    pod_check text DEFAULT 'designed'::text NOT NULL,
    created_at_ms bigint NOT NULL,
    updated_at_ms bigint NOT NULL,
    CONSTRAINT runner_pools_pod_check_check CHECK ((pod_check = ANY (ARRAY['designed'::text, 'strict'::text]))),
    CONSTRAINT runner_pools_purpose_check CHECK ((purpose = ANY (ARRAY['jobs'::text, 'sweeps'::text])))
);

CREATE TABLE runner_sessions (
    id text NOT NULL,
    operation_id text NOT NULL,
    token bigint NOT NULL,
    runner_id text NOT NULL,
    kind text NOT NULL,
    key_public bytea NOT NULL,
    key_created_at_ms bigint NOT NULL,
    created_at_ms bigint NOT NULL,
    step_uid bigint,
    step_gid bigint,
    CONSTRAINT runner_sessions_kind_check CHECK ((kind = ANY (ARRAY['launcher'::text, 'proxy'::text]))),
    CONSTRAINT runner_sessions_step_user_check CHECK ((((step_uid IS NULL) AND (step_gid IS NULL)) OR ((kind = 'launcher'::text) AND ((step_uid >= 1) AND (step_uid <= 4294967294)) AND ((step_gid >= 1) AND (step_gid <= 4294967294)))))
);

CREATE TABLE runners (
    id text NOT NULL,
    namespace_id text NOT NULL,
    pool_id text NOT NULL,
    name text NOT NULL,
    kind text NOT NULL,
    isolation text NOT NULL,
    labels text NOT NULL,
    release text NOT NULL,
    key_public bytea NOT NULL,
    key_created_at_ms bigint NOT NULL,
    previous_key_public bytea NOT NULL,
    previous_key_created_at_ms bigint NOT NULL,
    rotated_at_ms bigint NOT NULL,
    joined_with text NOT NULL,
    draining boolean NOT NULL,
    retired_at_ms bigint NOT NULL,
    last_seen_at_ms bigint NOT NULL,
    joined_at_ms bigint NOT NULL,
    CONSTRAINT runners_kind_check CHECK ((kind = ANY (ARRAY['kubernetes'::text, 'machine'::text])))
);

CREATE TABLE saved_views (
    id text NOT NULL,
    namespace_id text NOT NULL,
    owner text NOT NULL,
    name text NOT NULL,
    query_json text NOT NULL,
    created_at_ms bigint NOT NULL
);

CREATE TABLE secret_keys (
    namespace text NOT NULL,
    stack_id text NOT NULL,
    wrapper_id text NOT NULL,
    ciphertext bytea NOT NULL,
    created_at_ms bigint NOT NULL
);

CREATE TABLE self_service_blueprint_versions (
    namespace_id text NOT NULL,
    name text NOT NULL,
    number bigint NOT NULL,
    draft_version bigint NOT NULL,
    document_json text NOT NULL,
    expr_version text NOT NULL,
    published_by text NOT NULL,
    published_at_ms bigint NOT NULL,
    retired bigint NOT NULL,
    CONSTRAINT self_service_blueprint_versions_draft_version_check CHECK ((draft_version >= 1)),
    CONSTRAINT self_service_blueprint_versions_number_check CHECK ((number >= 1)),
    CONSTRAINT self_service_blueprint_versions_retired_check CHECK ((retired = ANY (ARRAY[(0)::bigint, (1)::bigint])))
);

CREATE TABLE self_service_blueprints (
    namespace_id text NOT NULL,
    name text NOT NULL,
    draft_version bigint NOT NULL,
    draft_json text NOT NULL,
    draft_updated_at_ms bigint NOT NULL,
    CONSTRAINT self_service_blueprints_draft_version_check CHECK ((draft_version >= 1))
);

CREATE TABLE self_service_requests (
    id text NOT NULL,
    namespace_id text NOT NULL,
    blueprint text NOT NULL,
    name text NOT NULL,
    home_json text NOT NULL,
    ensure text NOT NULL,
    unit_name text NOT NULL,
    unit_tool text NOT NULL,
    unit_id text NOT NULL,
    unit_revision bigint NOT NULL,
    quota_scopes_json text NOT NULL,
    last_revision bigint NOT NULL,
    applied_revision bigint NOT NULL,
    version bigint NOT NULL,
    created_at_ms bigint NOT NULL,
    updated_at_ms bigint NOT NULL,
    CONSTRAINT self_service_requests_applied_revision_check CHECK (((applied_revision >= 0) AND (applied_revision <= last_revision))),
    CONSTRAINT self_service_requests_ensure_check CHECK ((ensure = ANY (ARRAY[''::text, 'present'::text, 'absent'::text]))),
    CONSTRAINT self_service_requests_last_revision_check CHECK ((last_revision >= 1)),
    CONSTRAINT self_service_requests_unit_check CHECK ((((unit_tool = ''::text) = (unit_id = ''::text)) AND ((unit_id = ''::text) = (unit_revision = 0)))),
    CONSTRAINT self_service_requests_unit_revision_check CHECK (((unit_revision >= 0) AND (unit_revision <= last_revision))),
    CONSTRAINT self_service_requests_version_check CHECK ((version >= 1))
);

CREATE TABLE self_service_revisions (
    request_id text NOT NULL,
    number bigint NOT NULL,
    origin text NOT NULL,
    state text NOT NULL,
    operation text NOT NULL,
    blueprint_version bigint NOT NULL,
    git_commit text NOT NULL,
    job_id text NOT NULL,
    job_version bigint NOT NULL,
    submitted_by text NOT NULL,
    agent text NOT NULL,
    reason text NOT NULL,
    reservation_id text NOT NULL,
    key_id text NOT NULL,
    deadline_at_ms bigint NOT NULL,
    document_json text NOT NULL,
    record_json text NOT NULL,
    created_at_ms bigint NOT NULL,
    updated_at_ms bigint NOT NULL,
    CONSTRAINT self_service_revisions_blueprint_version_check CHECK ((blueprint_version >= 1)),
    CONSTRAINT self_service_revisions_job_version_check CHECK ((job_version >= 0)),
    CONSTRAINT self_service_revisions_key_id_check CHECK ((key_id <> ''::text)),
    CONSTRAINT self_service_revisions_number_check CHECK ((number >= 1)),
    CONSTRAINT self_service_revisions_operation_check CHECK ((operation = ANY (ARRAY['create'::text, 'update'::text, 'destroy'::text, 'none'::text]))),
    CONSTRAINT self_service_revisions_origin_check CHECK ((origin = ANY (ARRAY['api'::text, 'git'::text]))),
    CONSTRAINT self_service_revisions_state_check CHECK ((state = ANY (ARRAY['accepted'::text, 'queued'::text, 'awaiting-approval'::text, 'running'::text, 'awaiting-merge'::text, 'awaiting-state'::text, 'applied'::text, 'failed'::text, 'rejected'::text, 'canceled'::text, 'expired'::text, 'superseded'::text])))
);

CREATE TABLE service_classification_rules (
    id text NOT NULL,
    glob text NOT NULL,
    existing_principals text NOT NULL,
    owner_id text NOT NULL,
    created_by text NOT NULL,
    created_at_ms bigint NOT NULL,
    updated_at_ms bigint NOT NULL,
    revision bigint NOT NULL,
    CONSTRAINT service_classification_rules_existing_principals_check CHECK ((existing_principals = ANY (ARRAY['refuse'::text, 'skip'::text]))),
    CONSTRAINT service_classification_rules_id_check CHECK ((id ~ '^scr-[A-Za-z0-9_.-]{1,60}$'::text)),
    CONSTRAINT service_classification_rules_revision_check CHECK ((revision >= 1))
);

CREATE TABLE session_keys (
    id text NOT NULL,
    wrapper_id text NOT NULL,
    ciphertext bytea NOT NULL,
    created_at_ms bigint NOT NULL,
    seals_from_ms bigint NOT NULL,
    seals_until_ms bigint,
    retired_at_ms bigint,
    CONSTRAINT session_keys_check CHECK ((seals_from_ms >= created_at_ms))
);

CREATE TABLE session_policy (
    id bigint NOT NULL,
    idle_ms bigint NOT NULL,
    max_length_ms bigint NOT NULL,
    updated_at_ms bigint NOT NULL,
    token_freshness_ms bigint,
    CONSTRAINT session_policy_id_check CHECK ((id = 1))
);

CREATE TABLE sessions (
    id text NOT NULL,
    principal_id text NOT NULL,
    digest text NOT NULL,
    provider text NOT NULL,
    created_at_ms bigint NOT NULL,
    last_seen_at_ms bigint NOT NULL,
    auth_time_ms bigint NOT NULL,
    ended_at_ms bigint,
    end_reason text DEFAULT ''::text NOT NULL,
    sign_in_reason text DEFAULT ''::text NOT NULL,
    source_ip text DEFAULT ''::text NOT NULL,
    user_agent text DEFAULT ''::text NOT NULL,
    generation bigint DEFAULT 0 NOT NULL,
    CONSTRAINT sessions_generation_check CHECK ((generation >= 0)),
    CONSTRAINT sessions_sign_in_reason_check CHECK ((char_length(sign_in_reason) <= 500))
);

CREATE TABLE settings (
    scope_id text NOT NULL,
    key text NOT NULL,
    value text NOT NULL,
    updated_at_ms bigint NOT NULL,
    CONSTRAINT settings_key_check CHECK (((char_length(key) >= 1) AND (char_length(key) <= 64))),
    CONSTRAINT settings_value_check CHECK ((CASE WHEN (key = ANY (ARRAY['ipAllowlist.installation'::text, 'ipAllowlist.namespace'::text])) THEN octet_length(value) <= 4096 ELSE octet_length(value) <= 1024 END))
);

CREATE TABLE settings_state (
    scope_id text NOT NULL,
    revision bigint NOT NULL,
    static_digest text NOT NULL,
    CONSTRAINT settings_state_revision_check CHECK ((revision >= 0))
);

CREATE TABLE sign_in_failures (
    source text NOT NULL,
    window_end_ms bigint NOT NULL,
    count bigint NOT NULL
);

CREATE TABLE sign_in_providers (
    provider_id text NOT NULL,
    issuer text NOT NULL,
    display_name text NOT NULL,
    client_id text NOT NULL,
    client_secret bytea NOT NULL,
    scopes text NOT NULL,
    auto_create boolean NOT NULL,
    enabled boolean NOT NULL,
    created_at_ms bigint NOT NULL,
    updated_at_ms bigint NOT NULL,
    version bigint NOT NULL,
    mode text DEFAULT 'oidc'::text NOT NULL,
    authorization_url text DEFAULT ''::text NOT NULL,
    token_url text DEFAULT ''::text NOT NULL,
    userinfo_url text DEFAULT ''::text NOT NULL,
    name_claim text DEFAULT ''::text NOT NULL,
    username_claim text DEFAULT ''::text NOT NULL,
    email_claim text DEFAULT ''::text NOT NULL,
    cas_server_url text DEFAULT ''::text NOT NULL,
    cas_subject_attribute text DEFAULT ''::text NOT NULL,
    header_preset text DEFAULT ''::text NOT NULL,
    header_name text DEFAULT ''::text NOT NULL,
    header_issuer text DEFAULT ''::text NOT NULL,
    header_audience text DEFAULT ''::text NOT NULL,
    header_key_url text DEFAULT ''::text NOT NULL,
    header_signer_arn text DEFAULT ''::text NOT NULL,
    header_client_id text DEFAULT ''::text NOT NULL,
    header_trusted_proxies text DEFAULT '[]'::text NOT NULL,
    directory_url text DEFAULT ''::text NOT NULL,
    directory_settings text DEFAULT ''::text NOT NULL,
    CONSTRAINT sign_in_providers_directory CHECK ((((mode = 'ldap'::text) = (directory_url <> ''::text)) AND ((mode = 'ldap'::text) = (directory_settings <> ''::text)))),
    CONSTRAINT sign_in_providers_mode_check CHECK ((mode = ANY (ARRAY['oidc'::text, 'oauth'::text, 'cas'::text, 'header'::text, 'ldap'::text]))),
    CONSTRAINT sign_in_providers_reserved_id CHECK (provider_id NOT IN ('housekeeping', 'identity-provider', 'local', 'namespace-principal', 'scim-token', 'sign-in', 'system', 'token'))
);

CREATE TABLE source_snapshot_jobs (
    snapshot_id text NOT NULL,
    job_id text NOT NULL,
    linked_at_ms bigint NOT NULL,
    CONSTRAINT source_snapshot_jobs_job_id_check CHECK ((job_id <> ''::text))
);

CREATE TABLE source_snapshots (
    id text NOT NULL,
    namespace_id text NOT NULL,
    snapshot_key text NOT NULL,
    request text NOT NULL,
    state text NOT NULL,
    pack_blob text NOT NULL,
    pack_sha256 text NOT NULL,
    pack_size bigint NOT NULL,
    reason text NOT NULL,
    created_at_ms bigint NOT NULL,
    ended_at_ms bigint NOT NULL,
    CONSTRAINT source_snapshots_empty_pack_check CHECK (((state = 'ready'::text) OR ((pack_blob = ''::text) AND (pack_sha256 = ''::text) AND (pack_size = 0)))),
    CONSTRAINT source_snapshots_id_check CHECK ((id ~ '^src-.'::text)),
    CONSTRAINT source_snapshots_pack_check CHECK (((state = 'ready'::text) = ((pack_blob <> ''::text) AND (length(pack_sha256) = 64) AND (pack_size > 0)))),
    CONSTRAINT source_snapshots_reason_check CHECK ((((state = 'failed'::text) = (reason <> ''::text)) AND (octet_length(reason) <= 1024))),
    CONSTRAINT source_snapshots_request_check CHECK (((request IS JSON) AND (octet_length(request) <= 2097152))),
    CONSTRAINT source_snapshots_snapshot_key_check CHECK ((snapshot_key ~ '^[0-9a-f]{64}$'::text)),
    CONSTRAINT source_snapshots_state_check CHECK ((state = ANY (ARRAY['fetching'::text, 'ready'::text, 'failed'::text, 'deleting'::text])))
);

CREATE TABLE stack_tags (
    stack_id text NOT NULL,
    name text NOT NULL,
    value text NOT NULL
);

CREATE TABLE stacks (
    namespace text NOT NULL,
    project text NOT NULL,
    name text NOT NULL,
    version bigint NOT NULL,
    created_at_ms bigint NOT NULL,
    updated_at_ms bigint NOT NULL,
    id text NOT NULL,
    deleted_at_ms bigint,
    deleted_name text
);

CREATE TABLE state_versions (
    id text NOT NULL,
    workspace_id text NOT NULL,
    status text NOT NULL,
    serial bigint NOT NULL,
    lineage text NOT NULL,
    md5 bytea NOT NULL,
    size bigint NOT NULL,
    content_key text DEFAULT ''::text NOT NULL,
    outputs bytea,
    force boolean DEFAULT false NOT NULL,
    upload_digest bytea NOT NULL,
    upload_expires_at_ms bigint NOT NULL,
    holder text DEFAULT ''::text NOT NULL,
    lock_id text DEFAULT ''::text NOT NULL,
    created_at_ms bigint NOT NULL,
    finalized_at_ms bigint DEFAULT 0 NOT NULL,
    restored_from text DEFAULT ''::text NOT NULL,
    sealed boolean DEFAULT false NOT NULL,
    sensitive_marks bytea,
    fenced_by text DEFAULT ''::text NOT NULL,
    unlocked_write boolean DEFAULT false NOT NULL,
    origin_job text DEFAULT ''::text NOT NULL,
    client_encrypted boolean,
    received_md5 bytea DEFAULT '\x'::bytea NOT NULL,
    received_size bigint DEFAULT 0 NOT NULL,
    CONSTRAINT state_versions_received_md5_check CHECK ((octet_length(received_md5) = ANY (ARRAY[0, 16]))),
    parent_version_id TEXT NOT NULL DEFAULT '',
    base_version_id TEXT NOT NULL DEFAULT '',
    claim_id TEXT NOT NULL DEFAULT '',
    origin_attempt text NOT NULL DEFAULT '',
    CONSTRAINT state_versions_received_size_check CHECK ((received_size >= 0))
);

CREATE TABLE temp_admins (
    principal_id text NOT NULL,
    subject text NOT NULL,
    expires_at_ms bigint NOT NULL,
    created_at_ms bigint NOT NULL,
    created_by text NOT NULL,
    reason text NOT NULL,
    ended_at_ms bigint,
    review_opened_at_ms bigint
);

CREATE TABLE tombstone_targets (
    tombstone_id text NOT NULL,
    ordinal bigint NOT NULL,
    kind text NOT NULL,
    ref text NOT NULL,
    state text NOT NULL,
    done_at_ms bigint DEFAULT 0 NOT NULL,
    attempts bigint DEFAULT 0 NOT NULL,
    last_try_at_ms bigint DEFAULT 0 NOT NULL,
    last_error text DEFAULT ''::text NOT NULL,
    CONSTRAINT tombstone_targets_pkey PRIMARY KEY (tombstone_id, ordinal),
    CONSTRAINT tombstone_targets_ref_key UNIQUE (tombstone_id, ref),
    CONSTRAINT tombstone_targets_ordinal_check CHECK ((ordinal >= 0)),
    CONSTRAINT tombstone_targets_kind_check CHECK ((kind = ANY (ARRAY['live'::text, 'backup'::text]))),
    CONSTRAINT tombstone_targets_ref_check CHECK ((ref <> ''::text)),
    CONSTRAINT tombstone_targets_state_check CHECK ((state = ANY (ARRAY['pending'::text, 'done'::text]))),
    CONSTRAINT tombstone_targets_done_at_ms_check CHECK ((done_at_ms >= 0)),
    CONSTRAINT tombstone_targets_attempts_check CHECK ((attempts >= 0)),
    CONSTRAINT tombstone_targets_last_try_at_ms_check CHECK ((last_try_at_ms >= 0)),
    CONSTRAINT tombstone_targets_live_check CHECK (((kind = 'live'::text) = (ref = '@live'::text)))
);

CREATE TABLE tombstones (
    id text NOT NULL PRIMARY KEY,
    namespace_id text NOT NULL,
    namespace_name text NOT NULL,
    owner_kind text NOT NULL,
    tool text NOT NULL,
    unit_id text NOT NULL,
    actor_subject text NOT NULL,
    actor_token_id text NOT NULL,
    actor_job_id text NOT NULL,
    audit_hash text NOT NULL,
    item_key_ids text DEFAULT '[]'::text NOT NULL,
    prefixes text NOT NULL,
    purged_at_ms bigint NOT NULL,
    CONSTRAINT tombstones_id_check CHECK ((substr(id, 1, 4) = 'tmb-'::text AND length(id) BETWEEN 5 AND 100)),
    CONSTRAINT tombstones_namespace_id_check CHECK ((namespace_id <> ''::text)),
    CONSTRAINT tombstones_namespace_name_check CHECK ((namespace_name <> ''::text)),
    CONSTRAINT tombstones_tool_check CHECK (((owner_kind <> 'unit'::text) OR (tool <> ''::text))),
    CONSTRAINT tombstones_unit_id_check CHECK ((unit_id <> ''::text)),
    CONSTRAINT tombstones_actor_subject_check CHECK ((actor_subject <> ''::text)),
    CONSTRAINT tombstones_owner_key UNIQUE (namespace_id, owner_kind, tool, unit_id)
);

CREATE TABLE triggers (
    namespace_id text NOT NULL,
    id text NOT NULL,
    unit_tool text NOT NULL,
    unit_id text NOT NULL,
    kind text NOT NULL,
    preset text NOT NULL,
    cron text NOT NULL,
    source_namespace text NOT NULL,
    source_tool text NOT NULL,
    source_unit_id text NOT NULL,
    paths text NOT NULL,
    enabled bigint NOT NULL,
    last_saver_subject text NOT NULL,
    last_saver_id text NOT NULL,
    run_as_id TEXT NOT NULL DEFAULT '',
    created_at_ms bigint NOT NULL,
    updated_at_ms bigint NOT NULL,
    next_slot_ms bigint DEFAULT 0 NOT NULL,
    CONSTRAINT triggers_check CHECK (((next_slot_ms >= 0) AND ((kind <> 'schedule'::text) OR (enabled = 0) OR (next_slot_ms > 0)))),
    CONSTRAINT triggers_enabled_check CHECK ((enabled = ANY (ARRAY[(0)::bigint, (1)::bigint]))),
    CONSTRAINT triggers_kind_check CHECK ((kind = ANY (ARRAY['review-request-push'::text, 'schedule'::text, 'follows'::text])))
);

CREATE TABLE trust_bundle_versions (
    bundle_id text NOT NULL,
    version bigint NOT NULL,
    pem text NOT NULL,
    created_at_ms bigint NOT NULL,
    overlap_ends_at_ms bigint NOT NULL,
    CONSTRAINT trust_bundle_versions_overlap_ends_at_ms_check CHECK ((overlap_ends_at_ms >= 0)),
    CONSTRAINT trust_bundle_versions_version_check CHECK ((version >= 1))
);

CREATE TABLE trust_bundles (
    id text NOT NULL,
    namespace text NOT NULL,
    active_version bigint NOT NULL,
    revision bigint NOT NULL,
    created_at_ms bigint NOT NULL,
    CONSTRAINT trust_bundles_active_version_check CHECK ((active_version >= 1)),
    CONSTRAINT trust_bundles_revision_check CHECK ((revision >= 1))
);

CREATE TABLE trust_rules (
    id text NOT NULL,
    namespace text NOT NULL,
    name text NOT NULL,
    issuer text NOT NULL,
    audience text NOT NULL,
    key_source text NOT NULL,
    static_keys text NOT NULL,
    conditions_json text NOT NULL,
    principal_id text NOT NULL,
    created_by text NOT NULL,
    created_at_ms bigint NOT NULL,
    revision bigint NOT NULL,
    spiffe_id_pattern text NOT NULL,
    bundle_id text,
    CONSTRAINT trust_rules_key_source_check CHECK ((key_source = ANY (ARRAY['discovery'::text, 'static'::text]))),
    CONSTRAINT trust_rules_revision_check CHECK ((revision >= 1))
);

CREATE TABLE unit_defaults (
    namespace_id text NOT NULL,
    pool text NOT NULL,
    apply_timing text NOT NULL,
    forbid_timing_override boolean NOT NULL,
    version bigint NOT NULL,
    updated_at_ms bigint NOT NULL,
    CONSTRAINT unit_defaults_version_check CHECK ((version >= 1))
);

CREATE TABLE unit_settings (
    unit_id text NOT NULL,
    namespace_id text NOT NULL,
    version bigint NOT NULL,
    body text NOT NULL,
    updated_at_ms bigint NOT NULL,
    approved_connection text NOT NULL,
    approved_repository text NOT NULL,
    CONSTRAINT unit_settings_version_check CHECK ((version >= 1))
);

CREATE TABLE unit_state (
    unit_id text NOT NULL,
    namespace_id text NOT NULL,
    version_id text NOT NULL DEFAULT '',
    restored_version_id text NOT NULL DEFAULT '',
    final_version_id text NOT NULL DEFAULT '',
    final_commit text NOT NULL DEFAULT '',
    final_job text NOT NULL DEFAULT '',
    final_at_ms bigint NOT NULL DEFAULT 0
);

CREATE TABLE unmanaged_scans (
    id text NOT NULL,
    namespace_id text NOT NULL,
    seq bigint NOT NULL,
    target text NOT NULL,
    target_id text NOT NULL,
    kind text NOT NULL,
    status text NOT NULL,
    started_by text NOT NULL,
    reason text NOT NULL,
    scopes_json text NOT NULL,
    counts_json text NOT NULL,
    report_key text DEFAULT ''::text NOT NULL,
    created_at_ms bigint NOT NULL,
    ended_at_ms bigint NOT NULL,
    CONSTRAINT unmanaged_scans_kind_check CHECK ((kind = ANY (ARRAY['cloud'::text, 'state'::text]))),
    CONSTRAINT unmanaged_scans_seq_check CHECK ((seq >= 1)),
    CONSTRAINT unmanaged_scans_status_check CHECK ((status = ANY (ARRAY['queued'::text, 'dispatched'::text, 'running'::text, 'matching'::text, 'succeeded'::text, 'failed'::text, 'canceled'::text, 'expired'::text])))
);

CREATE TABLE unmanaged_targets (
    id text NOT NULL,
    namespace_id text NOT NULL,
    name text NOT NULL,
    pool_id text NOT NULL,
    scopes_json text NOT NULL,
    command_json text NOT NULL,
    every_ms bigint NOT NULL,
    timeout_ms bigint NOT NULL,
    enabled boolean NOT NULL,
    CONSTRAINT unmanaged_targets_every_ms_check CHECK ((every_ms >= 0)),
    CONSTRAINT unmanaged_targets_timeout_ms_check CHECK ((timeout_ms >= 0))
);

CREATE TABLE update_events (
    update_id text NOT NULL,
    sequence bigint NOT NULL,
    timestamp_ms bigint NOT NULL,
    payload bytea NOT NULL,
    stack_id text NOT NULL
);

CREATE TABLE update_journal (
    stack_id text NOT NULL,
    update_id text NOT NULL,
    arrival bigint NOT NULL,
    blob_key text NOT NULL,
    sha256 bytea NOT NULL,
    size bigint NOT NULL,
    lowest_sequence bigint NOT NULL,
    sequence_ids text NOT NULL,
    operation_ids text NOT NULL,
    md5 bytea NOT NULL
);

CREATE TABLE update_journal_refusals (
    stack_id text NOT NULL,
    update_id text NOT NULL,
    arrival bigint NOT NULL,
    sequence_ids text NOT NULL,
    status bigint NOT NULL,
    reason text NOT NULL
);

CREATE TABLE update_journal_sequences (
    stack_id text NOT NULL,
    update_id text NOT NULL,
    sequence bigint NOT NULL,
    arrival bigint NOT NULL,
    sha256 bytea NOT NULL
);

CREATE TABLE updates (
    id text NOT NULL,
    kind text NOT NULL,
    dry_run boolean NOT NULL,
    status text NOT NULL,
    version bigint NOT NULL,
    revision bigint NOT NULL,
    lease_digest bytea NOT NULL,
    lease_expires_at_ms bigint NOT NULL,
    created_at_ms bigint NOT NULL,
    started_at_ms bigint NOT NULL,
    ended_at_ms bigint NOT NULL,
    stack_id text NOT NULL,
    created_by text DEFAULT ''::text NOT NULL,
    created_by_principal_id text DEFAULT ''::text NOT NULL,
    restored_from bigint DEFAULT 0 NOT NULL,
    journal_version bigint DEFAULT 0 NOT NULL,
    journal_closed boolean DEFAULT false NOT NULL,
    token_id text DEFAULT ''::text NOT NULL,
    journal_records_changed boolean DEFAULT false NOT NULL,
    job_id text DEFAULT ''::text NOT NULL,
    job_operation text DEFAULT ''::text NOT NULL,
    job_claim bigint DEFAULT 0 NOT NULL,
    job_fence bigint DEFAULT 0 NOT NULL,
    git_head text DEFAULT ''::text NOT NULL,
    cli_version text DEFAULT ''::text NOT NULL,
    gate_basis text DEFAULT ''::text NOT NULL,
    end_reason text DEFAULT ''::text NOT NULL
);

CREATE TABLE used_assertions (
    provider_id text NOT NULL,
    assertion_digest text NOT NULL,
    until_ms bigint NOT NULL,
    CONSTRAINT used_assertions_provider_id_check CHECK (((length(provider_id) >= 1) AND (length(provider_id) <= 256))),
    CONSTRAINT used_assertions_assertion_digest_check CHECK ((assertion_digest ~ '^[0-9a-f]{64}$'::text)),
    CONSTRAINT used_assertions_until_ms_check CHECK ((until_ms > 0))
);

CREATE TABLE used_tickets (
    provider_id text NOT NULL,
    ticket_digest text NOT NULL,
    until_ms bigint NOT NULL,
    CONSTRAINT used_tickets_provider_id_check CHECK (((length(provider_id) >= 1) AND (length(provider_id) <= 256))),
    CONSTRAINT used_tickets_ticket_digest_check CHECK ((ticket_digest ~ '^[0-9a-f]{64}$'::text)),
    CONSTRAINT used_tickets_until_ms_check CHECK ((until_ms > 0))
);

CREATE TABLE workspace_blame_cursors (
    workspace_id text NOT NULL,
    ordinal bigint NOT NULL,
    CONSTRAINT workspace_blame_cursors_ordinal_check CHECK ((ordinal >= 1))
);

CREATE TABLE workspace_blame_items (
    workspace_id text NOT NULL,
    state_version_id text NOT NULL,
    ordinal bigint NOT NULL,
    opaque boolean NOT NULL,
    lineage_changed boolean NOT NULL,
    resource_count bigint NOT NULL,
    CONSTRAINT workspace_blame_items_ordinal_check CHECK ((ordinal >= 1)),
    CONSTRAINT workspace_blame_items_resource_count_check CHECK ((resource_count >= 0))
);

CREATE TABLE workspace_claim_touches (
    workspace_id text NOT NULL,
    seq bigint NOT NULL,
    version_id text NOT NULL,
    addresses text NOT NULL,
    finalized_at_ms bigint NOT NULL,
    all_addresses boolean NOT NULL,
    CONSTRAINT workspace_claim_touches_finalized_at_ms_check CHECK ((finalized_at_ms > 0)),
    CONSTRAINT workspace_claim_touches_seq_check CHECK ((seq >= 1)),
    CONSTRAINT workspace_claim_touches_version_id_check CHECK ((version_id <> ''::text))
);

CREATE TABLE workspace_claim_waits (
    workspace_id text NOT NULL,
    seq bigint NOT NULL CHECK (seq >= 1),
    namespace_id text NOT NULL CHECK (namespace_id <> ''),
    job_id text NOT NULL CHECK (job_id <> ''),
    claim_id text NOT NULL,
    plan_id text NOT NULL,
    holder_id text NOT NULL,
    principal text NOT NULL CHECK (principal <> ''),
    trigger_name text NOT NULL,
    strict_case text NOT NULL,
    holder_case text NOT NULL,
    successor_id text NOT NULL,
    PRIMARY KEY (workspace_id, seq),
    UNIQUE (workspace_id, job_id)
);

CREATE UNIQUE INDEX workspace_claim_waits_successor ON workspace_claim_waits (workspace_id, successor_id)
    WHERE successor_id <> '';

CREATE TABLE workspace_claims (
    id text NOT NULL,
    workspace_id text NOT NULL,
    seq bigint NOT NULL,
    base text NOT NULL,
    addresses text NOT NULL,
    principal text NOT NULL,
    job_id text DEFAULT ''::text NOT NULL,
    trigger_name text DEFAULT ''::text NOT NULL,
    state text NOT NULL,
    started_at_ms bigint NOT NULL,
    ended_at_ms bigint DEFAULT 0 NOT NULL,
    lease_ends_at_ms bigint DEFAULT 0 NOT NULL,
    renewed_at_ms bigint DEFAULT 0 NOT NULL,
    blocker_id text DEFAULT ''::text NOT NULL,
    overlap_address text DEFAULT ''::text NOT NULL,
    last_client_serial bigint DEFAULT '-1'::integer NOT NULL,
    strict_case text DEFAULT ''::text NOT NULL,
    refusal_case text DEFAULT ''::text NOT NULL,
    plan_id text DEFAULT ''::text NOT NULL,
    no_state boolean DEFAULT false NOT NULL,
    CONSTRAINT workspace_claims_addresses_check CHECK (((addresses = '[]'::text) = (strict_case = 'whole-workspace'::text))),
    CONSTRAINT workspace_claims_base_check CHECK (((base = ''::text) = no_state)),
    CONSTRAINT workspace_claims_blocker_check CHECK (((state = 'refused'::text) = (blocker_id <> ''::text))),
    CONSTRAINT workspace_claims_id_check CHECK ((id <> ''::text)),
    CONSTRAINT workspace_claims_last_client_serial_check CHECK ((last_client_serial >= '-1'::integer)),
    CONSTRAINT workspace_claims_lease_ends_at_ms_check CHECK ((lease_ends_at_ms >= 0)),
    CONSTRAINT workspace_claims_lease_job_check CHECK (((job_id = ''::text) = (lease_ends_at_ms > 0))),
    CONSTRAINT workspace_claims_no_state_check CHECK (((NOT no_state) OR (strict_case = 'whole-workspace'::text))),
    CONSTRAINT workspace_claims_one_refusal_check CHECK (((overlap_address = ''::text) OR (refusal_case = ''::text))),
    CONSTRAINT workspace_claims_overlap_check CHECK (((blocker_id = ''::text) = ((overlap_address = ''::text) AND (refusal_case = ''::text)))),
    CONSTRAINT workspace_claims_plan_check CHECK (((job_id = ''::text) OR (plan_id <> ''::text) OR (strict_case = ANY (ARRAY['data-source-unproven'::text, 'whole-workspace'::text])))),
    CONSTRAINT workspace_claims_principal_check CHECK ((principal <> ''::text)),
    CONSTRAINT workspace_claims_refusal_case_check CHECK ((refusal_case = ANY (ARRAY[''::text, 'data-source'::text, 'data-source-unproven'::text, 'whole-workspace'::text]))),
    CONSTRAINT workspace_claims_refused_job_check CHECK (((state <> 'refused'::text) OR (job_id <> ''::text))),
    CONSTRAINT workspace_claims_renewed_at_ms_check CHECK ((renewed_at_ms >= 0)),
    CONSTRAINT workspace_claims_seq_check CHECK ((seq >= 1)),
    CONSTRAINT workspace_claims_state_check CHECK ((state = ANY (ARRAY['accepted'::text, 'ended'::text, 'refused'::text]))),
    CONSTRAINT workspace_claims_strict_case_check CHECK ((strict_case = ANY (ARRAY[''::text, 'data-source'::text, 'data-source-unproven'::text, 'whole-workspace'::text]))),
    CONSTRAINT workspace_claims_strict_job_check CHECK (((job_id <> ''::text) OR ((strict_case = ''::text) AND (plan_id = ''::text))))
);

CREATE TABLE workspace_resource_changes (
    workspace_id text NOT NULL,
    state_version_id text NOT NULL,
    address text NOT NULL,
    ordinal bigint NOT NULL,
    kind text NOT NULL,
    at_ms bigint NOT NULL,
    by_subject text NOT NULL,
    by_token_id text NOT NULL,
    by_job_id text NOT NULL,
    changed_paths bigint NOT NULL,
    restored boolean NOT NULL,
    forced boolean NOT NULL,
    lineage_changed boolean NOT NULL,
    CONSTRAINT workspace_resource_changes_changed_paths_check CHECK ((changed_paths >= 0)),
    CONSTRAINT workspace_resource_changes_kind_check CHECK ((kind = ANY (ARRAY['created'::text, 'updated'::text, 'replaced'::text, 'deleted'::text])))
);

CREATE TABLE workspaces (
    id text NOT NULL,
    namespace text NOT NULL,
    name text NOT NULL,
    revision bigint NOT NULL,
    lock_id text DEFAULT ''::text NOT NULL,
    lock_holder text DEFAULT ''::text NOT NULL,
    lock_reason text DEFAULT ''::text NOT NULL,
    lock_token_id text DEFAULT ''::text NOT NULL,
    lock_job_id text DEFAULT ''::text NOT NULL,
    locked_at_ms bigint DEFAULT 0 NOT NULL,
    current_state_version_id text DEFAULT ''::text NOT NULL,
    state_generation bigint NOT NULL DEFAULT 0 CHECK (
        (current_state_version_id = '' AND state_generation = 0) OR
        (current_state_version_id <> '' AND state_generation > 0)
    ),
    created_at_ms bigint NOT NULL,
    updated_at_ms bigint NOT NULL,
    allow_forced_writes boolean DEFAULT false NOT NULL,
    allow_unlocked_writes boolean DEFAULT false NOT NULL,
    deleted_at_ms bigint,
    deleted_name text,
    last_release_lock_id text DEFAULT ''::text NOT NULL,
    last_release_holder text DEFAULT ''::text NOT NULL,
    last_release_by text DEFAULT ''::text NOT NULL,
    last_release_kind text DEFAULT ''::text NOT NULL,
    last_release_at_ms bigint DEFAULT 0 NOT NULL,
    CONSTRAINT workspaces_last_release_kind_check CHECK ((last_release_kind = ANY (ARRAY[''::text, 'normal'::text, 'forced'::text])))
);

INSERT INTO access_token_policy (id, max_lifetime_ms, inactivity_ms, disable_tokens, disable_accounts, disable_break_glass, updated_at_ms, exchange_lifetime_ms) VALUES (1, 31536000000, 7776000000, true, true, false, 0, 3600000);

INSERT INTO audit_chain_state (id, state, changed_at_ms, changed_by, pending, entered_maintenance, log_replaced, migrating_at_ms) VALUES (1, 'on', 0, '', false, false, false, 0);

INSERT INTO session_policy (id, idle_ms, max_length_ms, updated_at_ms, token_freshness_ms) VALUES (1, 900000, 43200000, 0, NULL);

-- The install writes the housekeeping principals. The install step writes
-- the grants on the installation for the purposes that act on the
-- installation, with the install time and one audit entry for each grant.
INSERT INTO principals (id, subject, display_name, kind, source, created_at_ms, updated_at_ms) VALUES
    ('prn-housekeeping-agent-reaper', 'housekeeping:agent-reaper', 'housekeeping:agent-reaper', 'service', 'builtin', 0, 0),
    ('prn-housekeeping-artifact-sweep', 'housekeeping:artifact-sweep', 'housekeeping:artifact-sweep', 'service', 'builtin', 0, 0),
    ('prn-housekeeping-blob-sweep', 'housekeeping:blob-sweep', 'housekeeping:blob-sweep', 'service', 'builtin', 0, 0),
    ('prn-housekeeping-changeorder-expiry', 'housekeeping:changeorder-expiry', 'housekeeping:changeorder-expiry', 'service', 'builtin', 0, 0),
    ('prn-housekeeping-checkpoint-sweep', 'housekeeping:checkpoint-sweep', 'housekeeping:checkpoint-sweep', 'service', 'builtin', 0, 0),
    ('prn-housekeeping-grant-expiry', 'housekeeping:grant-expiry', 'housekeeping:grant-expiry', 'service', 'builtin', 0, 0),
    ('prn-housekeeping-history-retention', 'housekeeping:history-retention', 'housekeeping:history-retention', 'service', 'builtin', 0, 0),
    ('prn-housekeeping-issuer-rotation', 'housekeeping:issuer-rotation', 'housekeeping:issuer-rotation', 'service', 'builtin', 0, 0),
    ('prn-housekeeping-item-key-cleanup', 'housekeeping:item-key-cleanup', 'housekeeping:item-key-cleanup', 'service', 'builtin', 0, 0),
    ('prn-housekeeping-job-reconcile', 'housekeeping:job-reconcile', 'housekeeping:job-reconcile', 'service', 'builtin', 0, 0),
    ('prn-housekeeping-name-lock-prune', 'housekeeping:name-lock-prune', 'housekeeping:name-lock-prune', 'service', 'builtin', 0, 0),
    ('prn-housekeeping-profile-purge', 'housekeeping:profile-purge', 'housekeeping:profile-purge', 'service', 'builtin', 0, 0),
    ('prn-housekeeping-registry-sweep', 'housekeeping:registry-sweep', 'housekeeping:registry-sweep', 'service', 'builtin', 0, 0),
    ('prn-housekeeping-saved-view-cleanup', 'housekeeping:saved-view-cleanup', 'housekeeping:saved-view-cleanup', 'service', 'builtin', 0, 0),
    ('prn-housekeeping-source-sweep', 'housekeeping:source-sweep', 'housekeeping:source-sweep', 'service', 'builtin', 0, 0),
    ('prn-housekeeping-temp-admin-expiry', 'housekeeping:temp-admin-expiry', 'housekeeping:temp-admin-expiry', 'service', 'builtin', 0, 0),
    ('prn-housekeeping-token-sweep', 'housekeeping:token-sweep', 'housekeeping:token-sweep', 'service', 'builtin', 0, 0),
    ('prn-housekeeping-write-back-cleanup', 'housekeeping:write-back-cleanup', 'housekeeping:write-back-cleanup', 'service', 'builtin', 0, 0);

ALTER TABLE ONLY access_token_policy
    ADD CONSTRAINT access_token_policy_pkey PRIMARY KEY (id);

ALTER TABLE ONLY access_tokens
    ADD CONSTRAINT access_tokens_pkey PRIMARY KEY (id);

ALTER TABLE ONLY agent_record
    ADD CONSTRAINT agent_record_pkey PRIMARY KEY (principal_id);

ALTER TABLE ONLY agent_sponsor
    ADD CONSTRAINT agent_sponsor_pkey PRIMARY KEY (principal_id, sponsor_id);

ALTER TABLE ONLY audit_chain_check
    ADD CONSTRAINT audit_chain_check_pkey PRIMARY KEY (id);

ALTER TABLE ONLY audit_chain_mark
    ADD CONSTRAINT audit_chain_mark_pkey PRIMARY KEY (scope);

ALTER TABLE ONLY audit_chain_state
    ADD CONSTRAINT audit_chain_state_pkey PRIMARY KEY (id);

ALTER TABLE ONLY audit_entries
    ADD CONSTRAINT audit_entries_pkey PRIMARY KEY (namespace, sequence);

ALTER TABLE ONLY audit_sink_cursors
    ADD CONSTRAINT audit_sink_cursors_pkey PRIMARY KEY (sink, namespace);

ALTER TABLE ONLY audit_sink_leases
    ADD CONSTRAINT audit_sink_leases_pkey PRIMARY KEY (sink);

ALTER TABLE ONLY blob_delete_leases
    ADD CONSTRAINT blob_delete_leases_pkey PRIMARY KEY (holder);

ALTER TABLE ONLY blob_purges
    ADD CONSTRAINT blob_purges_pkey PRIMARY KEY (tool, unit_id);

ALTER TABLE ONLY break_glass_reviews
    ADD CONSTRAINT break_glass_reviews_pkey PRIMARY KEY (id);

ALTER TABLE ONLY change_order_units
    ADD CONSTRAINT change_order_units_pkey PRIMARY KEY (change_order_id, revision, unit_id);

ALTER TABLE ONLY change_orders
    ADD CONSTRAINT change_orders_pkey PRIMARY KEY (id);

ALTER TABLE ONLY checkpoints
    ADD CONSTRAINT checkpoints_pkey PRIMARY KEY (stack_id, update_id);

ALTER TABLE ONLY checkpoint_supersedes
    ADD CONSTRAINT checkpoint_supersedes_pkey PRIMARY KEY (blob_key);

ALTER TABLE ONLY collection_defaults
    ADD CONSTRAINT collection_defaults_pkey PRIMARY KEY (collection_id);

ALTER TABLE ONLY collection_members
    ADD CONSTRAINT collection_members_pkey PRIMARY KEY (unit_id);

ALTER TABLE ONLY collections
    ADD CONSTRAINT collections_id_key UNIQUE (id);

ALTER TABLE ONLY collections
    ADD CONSTRAINT collections_namespace_id_key UNIQUE (namespace, id);

ALTER TABLE ONLY collections
    ADD CONSTRAINT collections_pkey PRIMARY KEY (namespace, name_key);

ALTER TABLE ONLY configuration_versions
    ADD CONSTRAINT configuration_versions_id_workspace_id_key UNIQUE (id, workspace_id);

ALTER TABLE ONLY configuration_versions
    ADD CONSTRAINT configuration_versions_pkey PRIMARY KEY (id);

ALTER TABLE ONLY drift_results
    ADD CONSTRAINT drift_results_pkey PRIMARY KEY (unit_id);

ALTER TABLE ONLY durable_expiries
    ADD CONSTRAINT durable_expiries_pkey PRIMARY KEY (operation_id, claim_token);

ALTER TABLE ONLY durable_heartbeats
    ADD CONSTRAINT durable_heartbeats_pkey PRIMARY KEY (owner);

ALTER TABLE ONLY durable_operations
    ADD CONSTRAINT durable_operations_pkey PRIMARY KEY (id);

ALTER TABLE ONLY durable_operations
    ADD CONSTRAINT durable_operations_start_key_key UNIQUE (start_key);

ALTER TABLE ONLY durable_schedules
    ADD CONSTRAINT durable_schedules_pkey PRIMARY KEY (name);

ALTER TABLE ONLY durable_steps
    ADD CONSTRAINT durable_steps_operation_id_seq_key UNIQUE (operation_id, seq);

ALTER TABLE ONLY durable_steps
    ADD CONSTRAINT durable_steps_pkey PRIMARY KEY (operation_id, name);

ALTER TABLE ONLY external_principals
    ADD CONSTRAINT external_principals_pkey PRIMARY KEY (principal_id);

ALTER TABLE ONLY file_sets
    ADD CONSTRAINT file_sets_pkey PRIMARY KEY (namespace_id, tool, unit_id, item);

ALTER TABLE ONLY first_administrator_codes
    ADD CONSTRAINT first_administrator_codes_pkey PRIMARY KEY (id);

ALTER TABLE ONLY first_administrator
    ADD CONSTRAINT first_administrator_pkey PRIMARY KEY (id);

ALTER TABLE ONLY forge_account_links
    ADD CONSTRAINT forge_account_links_pkey PRIMARY KEY (kind, host, account_id);

ALTER TABLE ONLY forge_link_requests
    ADD CONSTRAINT forge_link_requests_pkey PRIMARY KEY (token_sha256);

ALTER TABLE ONLY gate_break_glass_passes
    ADD CONSTRAINT gate_break_glass_passes_pkey PRIMARY KEY (id);

ALTER TABLE ONLY gate_objects
    ADD CONSTRAINT gate_objects_pkey PRIMARY KEY (namespace_id, scope_key, kind, id);

ALTER TABLE ONLY gate_records
    ADD CONSTRAINT gate_records_pkey PRIMARY KEY (id);

ALTER TABLE ONLY gate_references
    ADD CONSTRAINT gate_references_pkey PRIMARY KEY (ref_kind, ref_id, namespace_id, scope_key, owner_kind, owner_id);

ALTER TABLE ONLY git_host_app_registrations
    ADD CONSTRAINT git_host_app_registrations_hook_id_key UNIQUE (hook_id);

ALTER TABLE ONLY git_host_app_registrations
    ADD CONSTRAINT git_host_app_registrations_pkey PRIMARY KEY (kind);

ALTER TABLE ONLY git_host_connections
    ADD CONSTRAINT git_host_connections_pkey PRIMARY KEY (namespace_id, id);

ALTER TABLE ONLY git_host_event_receipt_count
    ADD CONSTRAINT git_host_event_receipt_count_pkey PRIMARY KEY (id);

ALTER TABLE ONLY git_host_event_receipts
    ADD CONSTRAINT git_host_event_receipts_kind_body_digest_key UNIQUE (kind, body_digest);

ALTER TABLE ONLY git_host_event_receipts
    ADD CONSTRAINT git_host_event_receipts_pkey PRIMARY KEY (kind, delivery_id);

ALTER TABLE ONLY git_host_installations
    ADD CONSTRAINT git_host_installations_pkey PRIMARY KEY (installation_id);

ALTER TABLE ONLY grants
    ADD CONSTRAINT grants_pkey PRIMARY KEY (id);

ALTER TABLE ONLY group_mappings
    ADD CONSTRAINT group_mappings_pkey PRIMARY KEY (source, source_id, claim_value, group_id);

ALTER TABLE ONLY group_members
    ADD CONSTRAINT group_members_pkey PRIMARY KEY (group_id, principal_id, added_at_ms);

ALTER TABLE ONLY idempotency_records
    ADD CONSTRAINT idempotency_records_pkey PRIMARY KEY (principal, method, path, idem_key);

ALTER TABLE ONLY idempotency_server_key
    ADD CONSTRAINT idempotency_server_key_pkey PRIMARY KEY (id);

ALTER TABLE ONLY import_ledger
    ADD CONSTRAINT import_ledger_pkey PRIMARY KEY (namespace_id, import_id, import_unit_id, version);

ALTER TABLE ONLY import_units
    ADD CONSTRAINT import_units_pkey PRIMARY KEY (namespace_id, import_id, id);

ALTER TABLE ONLY import_upload_commits
    ADD CONSTRAINT import_upload_commits_pkey PRIMARY KEY (namespace_id, import_id, unit_dir, sequence);

ALTER TABLE ONLY imports
    ADD CONSTRAINT imports_pkey PRIMARY KEY (namespace_id, id);

ALTER TABLE ONLY imports_purged
    ADD CONSTRAINT imports_purged_pkey PRIMARY KEY (namespace_id, id);

ALTER TABLE ONLY installation_secret_keys
    ADD CONSTRAINT installation_secret_keys_pkey PRIMARY KEY (scope_id);

ALTER TABLE ONLY inventory_change_heads
    ADD CONSTRAINT inventory_change_heads_pkey PRIMARY KEY (namespace_id);

ALTER TABLE ONLY inventory_changes
    ADD CONSTRAINT inventory_changes_pkey PRIMARY KEY (namespace_id, seq);

ALTER TABLE ONLY inventory_deleted
    ADD CONSTRAINT inventory_deleted_pkey PRIMARY KEY (tool, unit_id);

ALTER TABLE ONLY inventory_labels
    ADD CONSTRAINT inventory_labels_pkey PRIMARY KEY (unit_id, label_key);

ALTER TABLE ONLY inventory
    ADD CONSTRAINT inventory_pkey PRIMARY KEY (namespace, tool, name);

ALTER TABLE ONLY issuer_keys
    ADD CONSTRAINT issuer_keys_pkey PRIMARY KEY (namespace_id, id);

ALTER TABLE ONLY issuer_settings
    ADD CONSTRAINT issuer_settings_pkey PRIMARY KEY (namespace_id);

ALTER TABLE ONLY item_keys
    ADD CONSTRAINT item_keys_pkey PRIMARY KEY (id);

ALTER TABLE ONLY job_artifact_sweep_cursor
    ADD CONSTRAINT job_artifact_sweep_cursor_pkey PRIMARY KEY (id);

ALTER TABLE ONLY job_freezes
    ADD CONSTRAINT job_freezes_pkey PRIMARY KEY (id);

ALTER TABLE ONLY job_log_chunks
    ADD CONSTRAINT job_log_chunks_pkey PRIMARY KEY (log_id, seq);

ALTER TABLE ONLY job_logs
    ADD CONSTRAINT job_logs_pkey PRIMARY KEY (id);

ALTER TABLE ONLY job_plans
    ADD CONSTRAINT job_plans_pkey PRIMARY KEY (id);

ALTER TABLE ONLY job_tokens
    ADD CONSTRAINT job_tokens_pkey PRIMARY KEY (digest);

ALTER TABLE ONLY jobs
    ADD CONSTRAINT jobs_pkey PRIMARY KEY (id);

ALTER TABLE ONLY local_user_resets
    ADD CONSTRAINT local_user_resets_digest_key UNIQUE (digest);

ALTER TABLE ONLY local_user_resets
    ADD CONSTRAINT local_user_resets_pkey PRIMARY KEY (id);

ALTER TABLE ONLY local_user_resets
    ADD CONSTRAINT local_user_resets_user_id_key UNIQUE (user_id);

ALTER TABLE ONLY local_users
    ADD CONSTRAINT local_users_id_principal_id_key UNIQUE (id, principal_id);

ALTER TABLE ONLY local_users
    ADD CONSTRAINT local_users_pkey PRIMARY KEY (id);

ALTER TABLE ONLY local_users
    ADD CONSTRAINT local_users_principal_id_key UNIQUE (principal_id);

ALTER TABLE ONLY local_users
    ADD CONSTRAINT local_users_user_name_key UNIQUE (user_name);

ALTER TABLE ONLY manual_locks
    ADD CONSTRAINT manual_locks_pkey PRIMARY KEY (kind, object_id);

ALTER TABLE ONLY member_removal_alerts
    ADD CONSTRAINT member_removal_alerts_pkey PRIMARY KEY (source_kind, source_id);

ALTER TABLE ONLY member_removals
    ADD CONSTRAINT member_removals_pkey PRIMARY KEY (id);

ALTER TABLE ONLY mfa_enrollment_codes
    ADD CONSTRAINT mfa_enrollment_codes_digest_key UNIQUE (digest);

ALTER TABLE ONLY mfa_enrollment_codes
    ADD CONSTRAINT mfa_enrollment_codes_person_id_key UNIQUE (person_id);

ALTER TABLE ONLY mfa_enrollment_codes
    ADD CONSTRAINT mfa_enrollment_codes_pkey PRIMARY KEY (id);

ALTER TABLE ONLY mfa_pending_sign_ins
    ADD CONSTRAINT mfa_pending_sign_ins_id_key UNIQUE (id);

ALTER TABLE ONLY mfa_pending_sign_ins
    ADD CONSTRAINT mfa_pending_sign_ins_pkey PRIMARY KEY (digest);

ALTER TABLE ONLY mfa_recovery_codes
    ADD CONSTRAINT mfa_recovery_codes_pkey PRIMARY KEY (person_id, digest);

ALTER TABLE ONLY mfa_totp_attempts
    ADD CONSTRAINT mfa_totp_attempts_pkey PRIMARY KEY (id);

ALTER TABLE ONLY mfa_totp_factors
    ADD CONSTRAINT mfa_totp_factors_pkey PRIMARY KEY (id);

ALTER TABLE ONLY name_lock_key
    ADD CONSTRAINT name_lock_key_pkey PRIMARY KEY (id);

ALTER TABLE ONLY name_locks
    ADD CONSTRAINT name_locks_pkey PRIMARY KEY (scope, name, sub);

ALTER TABLE ONLY namespaces
    ADD CONSTRAINT namespaces_pkey PRIMARY KEY (name);

ALTER TABLE ONLY notification_cursors
    ADD CONSTRAINT notification_cursors_pkey PRIMARY KEY (name, scope);

ALTER TABLE ONLY notification_deliveries
    ADD CONSTRAINT notification_deliveries_pkey PRIMARY KEY (id);

ALTER TABLE ONLY notification_deliveries
    ADD CONSTRAINT notification_deliveries_scope_notification_id_subscription__key UNIQUE (scope, notification_id, subscription_id, contact);

ALTER TABLE ONLY notification_sequences
    ADD CONSTRAINT notification_sequences_pkey PRIMARY KEY (scope);

ALTER TABLE ONLY notification_sink_refs
    ADD CONSTRAINT notification_sink_refs_pkey PRIMARY KEY (scope, ref);

ALTER TABLE ONLY notification_sink_secrets
    ADD CONSTRAINT notification_sink_secrets_pkey PRIMARY KEY (scope, ref);

ALTER TABLE ONLY notification_sinks
    ADD CONSTRAINT notification_sinks_pkey PRIMARY KEY (id);

ALTER TABLE ONLY notification_subscriptions
    ADD CONSTRAINT notification_subscriptions_pkey PRIMARY KEY (id);

ALTER TABLE ONLY notifications
    ADD CONSTRAINT notifications_id_key UNIQUE (id);

ALTER TABLE ONLY notifications
    ADD CONSTRAINT notifications_pkey PRIMARY KEY (scope, sequence);

ALTER TABLE ONLY notifications
    ADD CONSTRAINT notifications_scope_dedupe_key_key UNIQUE (scope, dedupe_key);

ALTER TABLE ONLY object_context_owners
    ADD CONSTRAINT object_context_owners_pkey PRIMARY KEY (namespace_id, owner, object_kind, object_id, resource_key, source);

ALTER TABLE ONLY object_context
    ADD CONSTRAINT object_context_pkey PRIMARY KEY (namespace_id, object_kind, object_id, resource_key, source);

ALTER TABLE ONLY oidc_providers
    ADD CONSTRAINT oidc_providers_pkey PRIMARY KEY (provider_id);

ALTER TABLE ONLY output_sharing_rule_outputs
    ADD CONSTRAINT output_sharing_rule_outputs_pkey PRIMARY KEY (namespace, rule_id, name);

ALTER TABLE ONLY output_sharing_rules
    ADD CONSTRAINT output_sharing_rules_pkey PRIMARY KEY (namespace, id);

ALTER TABLE ONLY passkey_challenges
    ADD CONSTRAINT passkey_challenges_pkey PRIMARY KEY (digest);

ALTER TABLE ONLY passkeys
    ADD CONSTRAINT passkeys_credential_id_key UNIQUE (credential_id);

ALTER TABLE ONLY passkeys
    ADD CONSTRAINT passkeys_pkey PRIMARY KEY (id);

ALTER TABLE ONLY person_preferences
    ADD CONSTRAINT person_preferences_pkey PRIMARY KEY (principal_id);

ALTER TABLE ONLY placement_rules
    ADD CONSTRAINT placement_rules_pkey PRIMARY KEY (id);

ALTER TABLE ONLY principal_groups
    ADD CONSTRAINT principal_groups_pkey PRIMARY KEY (id);

ALTER TABLE ONLY principal_session_generations
    ADD CONSTRAINT principal_session_generations_pkey PRIMARY KEY (principal_id);

ALTER TABLE ONLY principals
    ADD CONSTRAINT principals_pkey PRIMARY KEY (id);

ALTER TABLE ONLY profile_attachments
    ADD CONSTRAINT profile_attachments_pkey PRIMARY KEY (namespace_id, id);

ALTER TABLE ONLY profile_attachments
    ADD CONSTRAINT profile_attachments_position_key UNIQUE (namespace_id, object_kind, object_id, "position");

ALTER TABLE ONLY profile_attachments
    ADD CONSTRAINT profile_attachments_profile_key UNIQUE (namespace_id, object_kind, object_id, profile_id);

ALTER TABLE ONLY profile_open_sessions
    ADD CONSTRAINT profile_open_sessions_pkey PRIMARY KEY (namespace_id, id);

ALTER TABLE ONLY profile_labels
    ADD CONSTRAINT profile_labels_pkey PRIMARY KEY (namespace_id, profile_id, label_key);

ALTER TABLE ONLY profile_references
    ADD CONSTRAINT profile_references_pkey PRIMARY KEY (namespace_id, profile_id, number, target_id);

ALTER TABLE ONLY profile_retractions
    ADD CONSTRAINT profile_retractions_pkey PRIMARY KEY (namespace_id, profile_id, number);

ALTER TABLE ONLY profile_revision_units
    ADD CONSTRAINT profile_revision_units_pkey PRIMARY KEY (namespace_id, profile_id, number, block, unit_key);

ALTER TABLE ONLY profile_revisions
    ADD CONSTRAINT profile_revisions_pkey PRIMARY KEY (namespace_id, profile_id, number);

ALTER TABLE ONLY profile_tags
    ADD CONSTRAINT profile_tags_pkey PRIMARY KEY (namespace_id, profile_id, name);

ALTER TABLE ONLY profiles
    ADD CONSTRAINT profiles_pkey PRIMARY KEY (namespace_id, id);

ALTER TABLE ONLY proxy_rule_sets
    ADD CONSTRAINT proxy_rule_sets_pkey PRIMARY KEY (namespace_id, scope_kind, unit_id);

ALTER TABLE ONLY quota_keys
    ADD CONSTRAINT quota_keys_pkey PRIMARY KEY (namespace_id, blueprint, kind, scope);

ALTER TABLE ONLY quota_requests
    ADD CONSTRAINT quota_requests_pkey PRIMARY KEY (id);

ALTER TABLE ONLY quota_reservation_keys
    ADD CONSTRAINT quota_reservation_keys_pkey PRIMARY KEY (namespace_id, reservation_id, blueprint, kind, scope);

ALTER TABLE ONLY quota_reservations
    ADD CONSTRAINT quota_reservations_pkey PRIMARY KEY (namespace_id, id);

ALTER TABLE ONLY registry_blob_holds
    ADD CONSTRAINT registry_blob_holds_pkey PRIMARY KEY (namespace_id, sha256, holder);

ALTER TABLE ONLY registry_keys
    ADD CONSTRAINT registry_keys_pkey PRIMARY KEY (namespace_id, fingerprint);

ALTER TABLE ONLY registry_releases
    ADD CONSTRAINT registry_releases_pkey PRIMARY KEY (namespace_id, kind, name, system, version);

ALTER TABLE ONLY registry_sweep_cursor
    ADD CONSTRAINT registry_sweep_cursor_pkey PRIMARY KEY (id);

ALTER TABLE ONLY remote_runs
    ADD CONSTRAINT remote_runs_pkey PRIMARY KEY (id);

ALTER TABLE ONLY roles
    ADD CONSTRAINT roles_pkey PRIMARY KEY (id);

ALTER TABLE ONLY runner_claims
    ADD CONSTRAINT runner_claims_pkey PRIMARY KEY (operation_id, token);

ALTER TABLE ONLY runner_handoff_tokens
    ADD CONSTRAINT runner_handoff_tokens_operation_id_token_kind_key UNIQUE (operation_id, token, kind);

ALTER TABLE ONLY runner_handoff_tokens
    ADD CONSTRAINT runner_handoff_tokens_pkey PRIMARY KEY (sha256);

ALTER TABLE ONLY runner_join_tokens
    ADD CONSTRAINT runner_join_tokens_pkey PRIMARY KEY (id);

ALTER TABLE ONLY runner_join_tokens
    ADD CONSTRAINT runner_join_tokens_sha256_key UNIQUE (sha256);

ALTER TABLE ONLY runner_nonces
    ADD CONSTRAINT runner_nonces_pkey PRIMARY KEY (subject, nonce);

ALTER TABLE ONLY runner_pool_proxy_settings
    ADD CONSTRAINT runner_pool_proxy_settings_pkey PRIMARY KEY (pool_id);

ALTER TABLE ONLY runner_pools
    ADD CONSTRAINT runner_pools_namespace_id_name_key UNIQUE (namespace_id, name);

ALTER TABLE ONLY runner_pools
    ADD CONSTRAINT runner_pools_pkey PRIMARY KEY (id);

ALTER TABLE ONLY runner_sessions
    ADD CONSTRAINT runner_sessions_operation_id_token_kind_key UNIQUE (operation_id, token, kind);

ALTER TABLE ONLY runner_sessions
    ADD CONSTRAINT runner_sessions_pkey PRIMARY KEY (id);

ALTER TABLE ONLY runners
    ADD CONSTRAINT runners_pkey PRIMARY KEY (id);

ALTER TABLE ONLY saved_views
    ADD CONSTRAINT saved_views_pkey PRIMARY KEY (id);

ALTER TABLE ONLY secret_keys
    ADD CONSTRAINT secret_keys_pkey PRIMARY KEY (namespace, stack_id);

ALTER TABLE ONLY self_service_blueprint_versions
    ADD CONSTRAINT self_service_blueprint_versions_pkey PRIMARY KEY (namespace_id, name, number);

ALTER TABLE ONLY self_service_blueprints
    ADD CONSTRAINT self_service_blueprints_pkey PRIMARY KEY (namespace_id, name);

ALTER TABLE ONLY self_service_requests
    ADD CONSTRAINT self_service_requests_namespace_id_blueprint_name_key UNIQUE (namespace_id, blueprint, name);

ALTER TABLE ONLY self_service_requests
    ADD CONSTRAINT self_service_requests_pkey PRIMARY KEY (id);

ALTER TABLE ONLY self_service_revisions
    ADD CONSTRAINT self_service_revisions_pkey PRIMARY KEY (request_id, number);

ALTER TABLE ONLY service_classification_rules
    ADD CONSTRAINT service_classification_rules_pkey PRIMARY KEY (id);

ALTER TABLE ONLY session_keys
    ADD CONSTRAINT session_keys_pkey PRIMARY KEY (id);

ALTER TABLE ONLY session_policy
    ADD CONSTRAINT session_policy_pkey PRIMARY KEY (id);

ALTER TABLE ONLY sessions
    ADD CONSTRAINT sessions_pkey PRIMARY KEY (id);

ALTER TABLE ONLY settings
    ADD CONSTRAINT settings_pkey PRIMARY KEY (scope_id, key);

ALTER TABLE ONLY settings_state
    ADD CONSTRAINT settings_state_pkey PRIMARY KEY (scope_id);

ALTER TABLE ONLY sign_in_failures
    ADD CONSTRAINT sign_in_failures_pkey PRIMARY KEY (source, window_end_ms);

ALTER TABLE ONLY sign_in_providers
    ADD CONSTRAINT sign_in_providers_pkey PRIMARY KEY (provider_id);

ALTER TABLE ONLY source_snapshot_jobs
    ADD CONSTRAINT source_snapshot_jobs_pkey PRIMARY KEY (snapshot_id, job_id);

ALTER TABLE ONLY source_snapshots
    ADD CONSTRAINT source_snapshots_pkey PRIMARY KEY (id);

ALTER TABLE ONLY stack_tags
    ADD CONSTRAINT stack_tags_pkey PRIMARY KEY (stack_id, name);

ALTER TABLE ONLY stacks
    ADD CONSTRAINT stacks_pkey PRIMARY KEY (namespace, project, name);

ALTER TABLE ONLY state_versions
    ADD CONSTRAINT state_versions_pkey PRIMARY KEY (id);

ALTER TABLE ONLY temp_admins
    ADD CONSTRAINT temp_admins_pkey PRIMARY KEY (principal_id);

ALTER TABLE ONLY tombstone_targets
    ADD CONSTRAINT tombstone_targets_tombstone_id_fkey FOREIGN KEY (tombstone_id) REFERENCES tombstones(id);

ALTER TABLE ONLY triggers
    ADD CONSTRAINT triggers_pkey PRIMARY KEY (namespace_id, id);

ALTER TABLE ONLY trust_bundle_versions
    ADD CONSTRAINT trust_bundle_versions_pkey PRIMARY KEY (bundle_id, version);

ALTER TABLE ONLY trust_bundles
    ADD CONSTRAINT trust_bundles_namespace_key UNIQUE (namespace);

ALTER TABLE ONLY trust_bundles
    ADD CONSTRAINT trust_bundles_namespace_id_key UNIQUE (namespace, id);

ALTER TABLE ONLY trust_bundles
    ADD CONSTRAINT trust_bundles_pkey PRIMARY KEY (id);

ALTER TABLE ONLY trust_rules
    ADD CONSTRAINT trust_rules_pkey PRIMARY KEY (id);

ALTER TABLE ONLY unit_defaults
    ADD CONSTRAINT unit_defaults_pkey PRIMARY KEY (namespace_id);

ALTER TABLE ONLY unit_settings
    ADD CONSTRAINT unit_settings_pkey PRIMARY KEY (unit_id);

ALTER TABLE ONLY unit_state
    ADD CONSTRAINT unit_state_pkey PRIMARY KEY (unit_id);

ALTER TABLE ONLY unmanaged_scans
    ADD CONSTRAINT unmanaged_scans_pkey PRIMARY KEY (id);

ALTER TABLE ONLY unmanaged_scans
    ADD CONSTRAINT unmanaged_scans_namespace_id_seq_key UNIQUE (namespace_id, seq);

ALTER TABLE ONLY unmanaged_targets
    ADD CONSTRAINT unmanaged_targets_id_key UNIQUE (id);

ALTER TABLE ONLY unmanaged_targets
    ADD CONSTRAINT unmanaged_targets_pkey PRIMARY KEY (namespace_id, name);

ALTER TABLE ONLY update_events
    ADD CONSTRAINT update_events_pkey PRIMARY KEY (stack_id, update_id, sequence);

ALTER TABLE ONLY update_journal
    ADD CONSTRAINT update_journal_pkey PRIMARY KEY (stack_id, update_id, arrival);

ALTER TABLE ONLY update_journal_refusals
    ADD CONSTRAINT update_journal_refusals_pkey PRIMARY KEY (stack_id, update_id, arrival);

ALTER TABLE ONLY update_journal_sequences
    ADD CONSTRAINT update_journal_sequences_pkey PRIMARY KEY (stack_id, update_id, sequence);

ALTER TABLE ONLY updates
    ADD CONSTRAINT updates_pkey PRIMARY KEY (stack_id, id);

ALTER TABLE ONLY used_assertions
    ADD CONSTRAINT used_assertions_pkey PRIMARY KEY (provider_id, assertion_digest);

ALTER TABLE ONLY used_tickets
    ADD CONSTRAINT used_tickets_pkey PRIMARY KEY (provider_id, ticket_digest);

ALTER TABLE ONLY workspace_blame_cursors
    ADD CONSTRAINT workspace_blame_cursors_pkey PRIMARY KEY (workspace_id);

ALTER TABLE ONLY workspace_blame_items
    ADD CONSTRAINT workspace_blame_items_pkey PRIMARY KEY (workspace_id, state_version_id);

ALTER TABLE ONLY workspace_blame_items
    ADD CONSTRAINT workspace_blame_items_workspace_id_ordinal_key UNIQUE (workspace_id, ordinal);

ALTER TABLE ONLY workspace_claim_touches
    ADD CONSTRAINT workspace_claim_touches_pkey PRIMARY KEY (workspace_id, seq);

ALTER TABLE ONLY workspace_claims
    ADD CONSTRAINT workspace_claims_pkey PRIMARY KEY (id);

ALTER TABLE ONLY workspace_claims
    ADD CONSTRAINT workspace_claims_workspace_id_seq_key UNIQUE (workspace_id, seq);

ALTER TABLE ONLY workspace_resource_changes
    ADD CONSTRAINT workspace_resource_changes_pkey PRIMARY KEY (workspace_id, state_version_id, address);

ALTER TABLE ONLY workspaces
    ADD CONSTRAINT workspaces_namespace_name_key UNIQUE (namespace, name);

ALTER TABLE ONLY workspaces
    ADD CONSTRAINT workspaces_pkey PRIMARY KEY (id);

CREATE INDEX access_tokens_created ON access_tokens USING btree (created_at_ms DESC, id COLLATE "C" DESC);

CREATE UNIQUE INDEX access_tokens_digest ON access_tokens USING btree (digest);

CREATE INDEX access_tokens_principal ON access_tokens USING btree (principal_id, created_at_ms DESC, id COLLATE "C" DESC);

CREATE INDEX agent_sponsor_sponsor ON agent_sponsor USING btree (sponsor_id);

CREATE INDEX audit_entries_ns_object ON audit_entries USING btree (namespace, object_id, sequence DESC);

CREATE INDEX audit_entries_ns_time ON audit_entries USING btree (namespace, at_ms DESC, sequence DESC);

CREATE INDEX blob_purges_age ON blob_purges USING btree (purged_at_ms, tool COLLATE "C", unit_id COLLATE "C");

CREATE INDEX break_glass_reviews_due ON break_glass_reviews USING btree (state, next_notice_at_ms);

CREATE UNIQUE INDEX break_glass_reviews_use ON break_glass_reviews USING btree (use_kind, use_ref);

CREATE INDEX change_order_units_unit ON change_order_units USING btree (unit_id);

CREATE INDEX change_orders_namespace_state ON change_orders USING btree (namespace_id, state);

CREATE INDEX checkpoint_supersedes_age ON checkpoint_supersedes USING btree (stack_id, superseded_at_ms);

CREATE INDEX collection_members_collection ON collection_members USING btree (namespace, collection_key);

CREATE UNIQUE INDEX drift_results_job ON drift_results USING btree (job_id);

CREATE INDEX configuration_versions_workspace ON configuration_versions USING btree (workspace_id, state);

CREATE INDEX drift_results_namespace ON drift_results USING btree (namespace_id);

CREATE INDEX durable_heartbeats_at ON durable_heartbeats USING btree (at_ms);

CREATE INDEX durable_operations_created ON durable_operations USING btree (created_at_ms, id);

CREATE INDEX durable_operations_open ON durable_operations USING btree (created_at_ms, id) WHERE (state = ANY (ARRAY['pending'::text, 'running'::text]));

CREATE INDEX durable_operations_open_kind ON durable_operations USING btree (kind, created_at_ms, id) WHERE (state = ANY (ARRAY['pending'::text, 'running'::text]));

CREATE INDEX follows_deliveries_due ON follows_deliveries (namespace_id, next_attempt_ms) WHERE outcome = 'pending';

CREATE INDEX follows_deliveries_ended ON follows_deliveries (namespace_id, ended_at_ms)
    WHERE outcome IN ('refused', 'canceled', 'superseded', 'expired');

CREATE INDEX follows_deliveries_latest ON follows_deliveries
    (namespace_id, trigger_id, published_at_ms DESC, version_id COLLATE "C" DESC);

CREATE INDEX follows_deliveries_source ON follows_deliveries (namespace_id, source_unit_id) WHERE outcome = 'pending';

CREATE INDEX forge_account_links_principal ON forge_account_links USING btree (principal_id);

CREATE INDEX forge_link_requests_principal ON forge_link_requests USING btree (principal_id, expires_at_ms);

CREATE UNIQUE INDEX gate_break_glass_passes_record ON gate_break_glass_passes USING btree (namespace_id, record_id);

CREATE INDEX gate_objects_kind_id ON gate_objects USING btree (kind, id);

CREATE INDEX gate_objects_namespace ON gate_objects USING btree (namespace_id, level);

CREATE INDEX gate_objects_unit ON gate_objects USING btree (namespace_id, unit_id);

CREATE INDEX gate_records_change ON gate_records USING btree (namespace_id, change_kind, change_id, at_ms, id);

CREATE INDEX gate_records_point ON gate_records USING btree (namespace_id, point, at_ms, id);

CREATE INDEX gate_records_refusal ON gate_records USING btree (namespace_id, refusal_key, last_at_ms) WHERE (refusal_key <> ''::text);

CREATE INDEX gate_references_owner ON gate_references USING btree (namespace_id, scope_key, owner_kind, owner_id);

CREATE UNIQUE INDEX git_host_connections_default ON git_host_connections USING btree (namespace_id) WHERE is_default;

CREATE UNIQUE INDEX git_host_connections_installation ON git_host_connections USING btree (namespace_id, kind, installation_id);

CREATE INDEX git_host_event_receipts_received ON git_host_event_receipts USING btree (received_at_ms);

CREATE INDEX git_host_installations_namespace ON git_host_installations USING btree (namespace_id);

CREATE UNIQUE INDEX grants_current ON grants USING btree (subject, role, target) WHERE (revoked_at_ms IS NULL);

CREATE INDEX grants_holder ON grants USING btree (subject_kind, subject_id) WHERE (revoked_at_ms IS NULL);

CREATE INDEX grants_role ON grants USING btree (role) WHERE (revoked_at_ms IS NULL);

CREATE INDEX grants_target ON grants USING btree (target, subject, role) WHERE (revoked_at_ms IS NULL);

CREATE UNIQUE INDEX group_members_current ON group_members USING btree (group_id, principal_id) WHERE (removed_at_ms IS NULL);

CREATE INDEX group_members_principal ON group_members USING btree (principal_id) WHERE (removed_at_ms IS NULL);

CREATE INDEX idempotency_records_created ON idempotency_records USING btree (created_at_ms);

CREATE INDEX import_ledger_order ON import_ledger USING btree (namespace_id, import_id, import_unit_id, committed_at_ms, version);

CREATE INDEX imports_created ON imports USING btree (namespace_id, created_at_ms, id);

CREATE INDEX inventory_changes_unit ON inventory_changes USING btree (namespace_id, tool, unit_id, seq) INCLUDE (at_ms);

CREATE INDEX inventory_deleted_namespace ON inventory_deleted USING btree (namespace, tool, name);

CREATE INDEX inventory_deleted_namespace_unit_id ON inventory_deleted USING btree (namespace, unit_id);

CREATE INDEX inventory_deleted_purge_after ON inventory_deleted USING btree (purge_after_ms, tool COLLATE "C", unit_id COLLATE "C");

CREATE INDEX inventory_labels_namespace ON inventory_labels USING btree (namespace, unit_id);

CREATE INDEX inventory_labels_value ON inventory_labels USING btree (namespace, label_key, label_value, unit_id COLLATE "C");

-- The units that a lock holds, in the order of the unit list. The locked filter
-- of the unit list reads this index first, so the cost follows the count of
-- locked units and not the count of units. The predicate is the lock test of
-- the filter.
CREATE INDEX inventory_locked ON inventory USING btree (namespace, unit_id COLLATE "C") WHERE (COALESCE(lock_holder, '') <> '' OR lock_since_ms IS NOT NULL OR COALESCE(lock_operation, '') <> '');

CREATE INDEX inventory_namespace_unit_id ON inventory USING btree (namespace, unit_id COLLATE "C");

CREATE INDEX inventory_unit_id ON inventory USING btree (unit_id);

CREATE UNIQUE INDEX issuer_keys_one_active ON issuer_keys USING btree (namespace_id) WHERE (state = 'active'::text);

CREATE UNIQUE INDEX issuer_keys_one_next ON issuer_keys USING btree (namespace_id) WHERE (state = 'next'::text);

CREATE UNIQUE INDEX item_keys_item ON item_keys USING btree (namespace_id, scope_id, kind, item);

CREATE INDEX item_keys_scope ON item_keys USING btree (namespace_id, scope_id, id);

CREATE INDEX item_keys_wrapper ON item_keys USING btree (wrapper_id) WHERE (shredded_at_ms = 0);

CREATE INDEX job_freezes_namespace ON job_freezes USING btree (namespace_id, starts_at_ms);

CREATE UNIQUE INDEX job_freezes_one_open ON job_freezes USING btree (namespace_id) WHERE (ends_at_ms = 0);

CREATE INDEX job_logs_expiry ON job_logs USING btree (namespace_id, expires_at_ms, id) WHERE (expires_at_ms > 0);

CREATE INDEX job_logs_job ON job_logs USING btree (job_id);

CREATE INDEX job_plans_expiry ON job_plans USING btree (namespace_id, expires_at_ms, id) WHERE (expires_at_ms > 0);

CREATE INDEX job_plans_job ON job_plans USING btree (job_id);

CREATE UNIQUE INDEX jobs_key ON jobs USING btree (namespace_id, idempotency_key) WHERE (idempotency_key <> ''::text);

CREATE UNIQUE INDEX jobs_list ON jobs USING btree (namespace_id, seq);

CREATE UNIQUE INDEX jobs_one_change ON jobs USING btree (unit_id) WHERE (current_changes AND (state = ANY (ARRAY['dispatched'::text, 'running'::text, 'canceling'::text])));

CREATE INDEX jobs_open ON jobs USING btree (namespace_id, state) WHERE (state <> ALL (ARRAY['succeeded'::text, 'failed'::text, 'canceled'::text, 'rejected'::text, 'expired'::text, 'blocked'::text]));

CREATE INDEX jobs_unit ON jobs USING btree (unit_id, seq);

CREATE INDEX local_user_resets_expiry ON local_user_resets USING btree (expires_at_ms);

CREATE INDEX manual_locks_namespace ON manual_locks USING btree (namespace);

CREATE INDEX member_removals_source ON member_removals USING btree (source_kind, source_id, at_ms);

CREATE UNIQUE INDEX namespaces_id ON namespaces USING btree (id);

CREATE INDEX notification_deliveries_due ON notification_deliveries USING btree (scope, next_at_ms, id) WHERE (state = 'pending'::text);

CREATE INDEX notification_deliveries_subscription ON notification_deliveries USING btree (scope, subscription_id, created_at_ms DESC, id COLLATE "C" DESC);

CREATE INDEX notification_sink_secrets_sink ON notification_sink_secrets USING btree (scope, sink_id, "position");

CREATE INDEX notification_sinks_scope ON notification_sinks USING btree (scope, id);

CREATE INDEX notification_subscriptions_scope ON notification_subscriptions USING btree (scope, id);

CREATE INDEX notification_subscriptions_sink ON notification_subscriptions USING btree (scope, sink_id);

CREATE INDEX object_context_owners_entry ON object_context_owners USING btree (namespace_id, object_kind, object_id, resource_key, source);

CREATE INDEX output_sharing_rules_consumer ON output_sharing_rules USING btree (consumer_namespace, consumer_id) WHERE (consumer_id <> ''::text);

CREATE UNIQUE INDEX output_sharing_rules_pair ON output_sharing_rules USING btree (namespace, producer_kind, producer_id, consumer_kind, consumer_namespace, consumer_id);

CREATE INDEX passkey_challenges_expiry ON passkey_challenges USING btree (expires_at_ms);

CREATE INDEX passkeys_principal ON passkeys USING btree (principal_id, created_at_ms, id COLLATE "C");

CREATE INDEX placement_rules_order ON placement_rules USING btree (namespace, "position");

CREATE UNIQUE INDEX principal_groups_name_key ON principal_groups USING btree (name_key COLLATE "C") WHERE (deleted_at_ms IS NULL);

CREATE INDEX principals_namespace ON principals USING btree (namespace_id, subject COLLATE "C") WHERE (deleted_at_ms IS NULL);
CREATE UNIQUE INDEX principals_namespace_name ON principals USING btree (namespace_id, COALESCE(name, subject) COLLATE "C") WHERE ((deleted_at_ms IS NULL) AND (namespace_id IS NOT NULL));

CREATE UNIQUE INDEX principals_subject ON principals USING btree (subject COLLATE "C") WHERE (deleted_at_ms IS NULL);

CREATE INDEX profile_attachments_profile ON profile_attachments USING btree (namespace_id, profile_id);

CREATE INDEX profile_labels_key ON profile_labels USING btree (namespace_id, label_key, label_value);

CREATE INDEX profile_open_sessions_expiry ON profile_open_sessions USING btree (expires_at_ms);

CREATE INDEX profile_references_target ON profile_references USING btree (namespace_id, target_id);

CREATE UNIQUE INDEX profiles_live_name ON profiles USING btree (namespace_id, name) WHERE (deleted_at_ms = 0);

CREATE INDEX profiles_purge_after ON profiles USING btree (purge_after_ms) WHERE (deleted_at_ms <> 0);

CREATE INDEX quota_requests_window ON quota_requests USING btree (namespace_id, blueprint, kind, scope, at_ms);

CREATE INDEX quota_reservation_keys_key ON quota_reservation_keys USING btree (namespace_id, blueprint, kind, scope);

CREATE UNIQUE INDEX roles_name_key ON roles USING btree (name_key COLLATE "C") WHERE (deleted_at_ms IS NULL);

CREATE INDEX runner_join_tokens_pool ON runner_join_tokens USING btree (pool_id, created_at_ms, id);

CREATE INDEX runner_nonces_expiry ON runner_nonces USING btree (expires_at_ms);

CREATE UNIQUE INDEX runners_name ON runners USING btree (pool_id, name) WHERE (retired_at_ms = 0);

CREATE INDEX saved_views_owner ON saved_views USING btree (owner);

CREATE UNIQUE INDEX saved_views_owner_name ON saved_views USING btree (namespace_id, owner, name);

CREATE UNIQUE INDEX self_service_blueprint_versions_draft ON self_service_blueprint_versions USING btree (namespace_id, name, draft_version);

CREATE INDEX self_service_requests_namespace_id ON self_service_requests USING btree (namespace_id, id COLLATE "C");

CREATE UNIQUE INDEX self_service_requests_unit ON self_service_requests USING btree (unit_id) WHERE (unit_id <> '');

CREATE UNIQUE INDEX self_service_revisions_in_flight ON self_service_revisions USING btree (request_id) WHERE (state IN ('accepted', 'queued', 'awaiting-approval', 'running', 'awaiting-merge', 'awaiting-state'));

CREATE INDEX self_service_revisions_reservation ON self_service_revisions USING btree (reservation_id) WHERE (reservation_id <> '');

CREATE INDEX session_keys_open ON session_keys USING btree (created_at_ms DESC, id COLLATE "C" DESC) WHERE (retired_at_ms IS NULL);

CREATE UNIQUE INDEX sessions_digest ON sessions USING btree (digest);

CREATE INDEX sessions_principal ON sessions USING btree (principal_id, created_at_ms DESC, id COLLATE "C" DESC);

CREATE INDEX sign_in_failures_window_end ON sign_in_failures USING btree (window_end_ms);

CREATE UNIQUE INDEX sign_in_providers_directory_url ON sign_in_providers USING btree (directory_url) WHERE (directory_url <> ''::text);

CREATE INDEX source_snapshot_jobs_job ON source_snapshot_jobs USING btree (job_id);

CREATE UNIQUE INDEX source_snapshots_live ON source_snapshots USING btree (namespace_id, snapshot_key) WHERE (state = ANY (ARRAY['fetching'::text, 'ready'::text]));

CREATE INDEX stack_tags_name_value ON stack_tags USING btree (name, value, stack_id);

CREATE UNIQUE INDEX stacks_id ON stacks USING btree (id);

CREATE INDEX remote_runs_workspace ON remote_runs USING btree (workspace_id, created_at_ms DESC, id DESC);

CREATE INDEX state_versions_workspace_finalized ON state_versions USING btree (workspace_id, finalized_at_ms DESC);

CREATE INDEX state_versions_workspace_id ON state_versions USING btree (workspace_id);

CREATE INDEX triggers_source ON triggers USING btree (namespace_id, source_tool, source_unit_id) WHERE ((kind = 'follows'::text) AND (enabled = 1));

CREATE INDEX triggers_unit ON triggers USING btree (namespace_id, unit_tool, unit_id);

CREATE UNIQUE INDEX trust_rules_name ON trust_rules USING btree (namespace, name);

CREATE INDEX trust_rules_principal ON trust_rules USING btree (principal_id);

CREATE INDEX trust_rules_spiffe ON trust_rules USING btree (namespace, bundle_id, spiffe_id_pattern);

CREATE INDEX unit_settings_namespace ON unit_settings USING btree (namespace_id);

CREATE INDEX unmanaged_scans_target ON unmanaged_scans USING btree (namespace_id, target_id, seq DESC);

CREATE INDEX updates_history ON updates USING btree (stack_id, version) WHERE ((status <> 'not started'::text) AND (NOT dry_run) AND (kind <> 'preview'::text));

CREATE UNIQUE INDEX updates_one_running ON updates USING btree (stack_id) WHERE ((status = 'running'::text) AND (NOT dry_run) AND (kind <> 'preview'::text));

CREATE INDEX used_assertions_until ON used_assertions USING btree (until_ms);

CREATE INDEX used_tickets_until ON used_tickets USING btree (until_ms);

CREATE INDEX workspace_claims_job ON workspace_claims USING btree (job_id) WHERE (state = 'accepted'::text);

CREATE INDEX workspace_claims_lease ON workspace_claims USING btree (lease_ends_at_ms) WHERE ((state = 'accepted'::text) AND (lease_ends_at_ms > 0));

CREATE INDEX workspace_resource_changes_address ON workspace_resource_changes USING btree (workspace_id, address, ordinal DESC);

-- The partial index holds the live rows alone (deleted_at_ms IS NULL), so the
-- deleted workspaces are not in it. A list of the live workspaces of a
-- namespace walks the index in name order, and the offset pagination of the
-- list skips index entries and reads no deleted row. The unique constraint on
-- (namespace, name) has no predicate, so it covers the deleted rows too. A
-- soft delete moves the name to deleted_name and sets name to "deleted:" plus
-- the ID, so the deleted row keeps an entry in that index. That index holds
-- the deleted entries with the live ones, so a walk of it reads the deleted
-- rows to skip them. It cannot give the same live-only walk.
CREATE INDEX workspaces_live_name ON workspaces USING btree (namespace, name) WHERE (deleted_at_ms IS NULL);

ALTER TABLE ONLY access_tokens
    ADD CONSTRAINT access_tokens_principal_id_fkey FOREIGN KEY (principal_id) REFERENCES principals(id);

ALTER TABLE ONLY agent_record
    ADD CONSTRAINT agent_record_creator_id_fkey FOREIGN KEY (creator_id) REFERENCES principals(id);

ALTER TABLE ONLY agent_record
    ADD CONSTRAINT agent_record_principal_id_fkey FOREIGN KEY (principal_id) REFERENCES principals(id);

ALTER TABLE ONLY agent_sponsor
    ADD CONSTRAINT agent_sponsor_added_by_fkey FOREIGN KEY (added_by) REFERENCES principals(id);

ALTER TABLE ONLY agent_sponsor
    ADD CONSTRAINT agent_sponsor_principal_id_fkey FOREIGN KEY (principal_id) REFERENCES agent_record(principal_id);

ALTER TABLE ONLY agent_sponsor
    ADD CONSTRAINT agent_sponsor_sponsor_id_fkey FOREIGN KEY (sponsor_id) REFERENCES principals(id);

ALTER TABLE ONLY change_order_units
    ADD CONSTRAINT change_order_units_change_order_id_fkey FOREIGN KEY (change_order_id) REFERENCES change_orders(id) ON DELETE CASCADE;

ALTER TABLE ONLY change_orders
    ADD CONSTRAINT change_orders_namespace_id_fkey FOREIGN KEY (namespace_id) REFERENCES namespaces(id);

ALTER TABLE ONLY checkpoints
    ADD CONSTRAINT checkpoints_stack_id_fkey FOREIGN KEY (stack_id) REFERENCES stacks(id) ON DELETE CASCADE;

ALTER TABLE ONLY checkpoints
    ADD CONSTRAINT checkpoints_update_fkey FOREIGN KEY (stack_id, update_id) REFERENCES updates(stack_id, id) ON DELETE CASCADE;

ALTER TABLE ONLY checkpoint_supersedes
    ADD CONSTRAINT checkpoint_supersedes_stack_id_fkey FOREIGN KEY (stack_id) REFERENCES stacks(id) ON DELETE CASCADE;

ALTER TABLE ONLY checkpoint_supersedes
    ADD CONSTRAINT checkpoint_supersedes_update_fkey FOREIGN KEY (stack_id, update_id) REFERENCES updates(stack_id, id) ON DELETE CASCADE;

ALTER TABLE ONLY collection_defaults
    ADD CONSTRAINT collection_defaults_collection_id_fkey FOREIGN KEY (collection_id) REFERENCES collections(id);

ALTER TABLE ONLY collection_members
    ADD CONSTRAINT collection_members_namespace_collection_key_fkey FOREIGN KEY (namespace, collection_key) REFERENCES collections(namespace, name_key);

ALTER TABLE ONLY collections
    ADD CONSTRAINT collections_namespace_fkey FOREIGN KEY (namespace) REFERENCES namespaces(name);

ALTER TABLE ONLY configuration_versions
    ADD CONSTRAINT configuration_versions_workspace_id_fkey FOREIGN KEY (workspace_id) REFERENCES workspaces(id);

ALTER TABLE ONLY drift_results
    ADD CONSTRAINT drift_results_namespace_id_fkey FOREIGN KEY (namespace_id) REFERENCES namespaces(id);

ALTER TABLE ONLY durable_expiries
    ADD CONSTRAINT durable_expiries_operation_id_fkey FOREIGN KEY (operation_id) REFERENCES durable_operations(id) ON DELETE CASCADE;

ALTER TABLE ONLY durable_steps
    ADD CONSTRAINT durable_steps_operation_id_fkey FOREIGN KEY (operation_id) REFERENCES durable_operations(id) ON DELETE CASCADE;

ALTER TABLE ONLY external_principals
    ADD CONSTRAINT external_principals_principal_id_fkey FOREIGN KEY (principal_id) REFERENCES principals(id);

ALTER TABLE ONLY file_sets
    ADD CONSTRAINT file_sets_namespace_id_fkey FOREIGN KEY (namespace_id) REFERENCES namespaces(id);

ALTER TABLE ONLY forge_account_links
    ADD CONSTRAINT forge_account_links_principal_id_fkey FOREIGN KEY (principal_id) REFERENCES principals(id);

ALTER TABLE ONLY forge_link_requests
    ADD CONSTRAINT forge_link_requests_principal_id_fkey FOREIGN KEY (principal_id) REFERENCES principals(id);

ALTER TABLE ONLY gate_references
    ADD CONSTRAINT gate_references_namespace_id_scope_key_owner_kind_owner_id_fkey FOREIGN KEY (namespace_id, scope_key, owner_kind, owner_id) REFERENCES gate_objects(namespace_id, scope_key, kind, id) ON DELETE CASCADE;

ALTER TABLE ONLY git_host_connections
    ADD CONSTRAINT git_host_connections_namespace_id_fkey FOREIGN KEY (namespace_id) REFERENCES namespaces(id);

ALTER TABLE ONLY git_host_installations
    ADD CONSTRAINT git_host_installations_namespace_id_fkey FOREIGN KEY (namespace_id) REFERENCES namespaces(id);

ALTER TABLE ONLY group_mappings
    ADD CONSTRAINT group_mappings_group_id_fkey FOREIGN KEY (group_id) REFERENCES principal_groups(id);

ALTER TABLE ONLY group_members
    ADD CONSTRAINT group_members_group_id_fkey FOREIGN KEY (group_id) REFERENCES principal_groups(id);

ALTER TABLE ONLY group_members
    ADD CONSTRAINT group_members_principal_id_fkey FOREIGN KEY (principal_id) REFERENCES principals(id);

ALTER TABLE ONLY import_units
    ADD CONSTRAINT import_units_namespace_id_import_id_fkey FOREIGN KEY (namespace_id, import_id) REFERENCES imports(namespace_id, id);

ALTER TABLE ONLY inventory_deleted
    ADD CONSTRAINT inventory_deleted_namespace_fkey FOREIGN KEY (namespace) REFERENCES namespaces(name);

ALTER TABLE ONLY inventory_labels
    ADD CONSTRAINT inventory_labels_namespace_fkey FOREIGN KEY (namespace) REFERENCES namespaces(name);

ALTER TABLE ONLY inventory
    ADD CONSTRAINT inventory_namespace_fkey FOREIGN KEY (namespace) REFERENCES namespaces(name);

ALTER TABLE ONLY item_keys
    ADD CONSTRAINT item_keys_namespace_id_fkey FOREIGN KEY (namespace_id) REFERENCES namespaces(id);

ALTER TABLE ONLY job_freezes
    ADD CONSTRAINT job_freezes_namespace_id_fkey FOREIGN KEY (namespace_id) REFERENCES namespaces(id);

ALTER TABLE ONLY job_log_chunks
    ADD CONSTRAINT job_log_chunks_namespace_id_fkey FOREIGN KEY (namespace_id) REFERENCES namespaces(id);

ALTER TABLE ONLY job_logs
    ADD CONSTRAINT job_logs_namespace_id_fkey FOREIGN KEY (namespace_id) REFERENCES namespaces(id);

ALTER TABLE ONLY job_plans
    ADD CONSTRAINT job_plans_namespace_id_fkey FOREIGN KEY (namespace_id) REFERENCES namespaces(id);

ALTER TABLE ONLY job_tokens
    ADD CONSTRAINT job_tokens_namespace_id_fkey FOREIGN KEY (namespace_id) REFERENCES namespaces(id);

ALTER TABLE ONLY job_tokens
    ADD CONSTRAINT job_tokens_starter_id_fkey FOREIGN KEY (starter_id) REFERENCES principals(id);

ALTER TABLE ONLY jobs
    ADD CONSTRAINT jobs_namespace_id_fkey FOREIGN KEY (namespace_id) REFERENCES namespaces(id);

ALTER TABLE ONLY local_user_resets
    ADD CONSTRAINT local_user_resets_user_id_principal_id_fkey FOREIGN KEY (user_id, principal_id) REFERENCES local_users(id, principal_id) ON DELETE CASCADE;

ALTER TABLE ONLY local_users
    ADD CONSTRAINT local_users_principal_id_fkey FOREIGN KEY (principal_id) REFERENCES principals(id);

ALTER TABLE ONLY manual_locks
    ADD CONSTRAINT manual_locks_namespace_fkey FOREIGN KEY (namespace) REFERENCES namespaces(name);

ALTER TABLE ONLY mfa_enrollment_codes
    ADD CONSTRAINT mfa_enrollment_codes_person_id_fkey FOREIGN KEY (person_id) REFERENCES principals(id);

ALTER TABLE ONLY mfa_pending_sign_ins
    ADD CONSTRAINT mfa_pending_sign_ins_person_id_fkey FOREIGN KEY (person_id) REFERENCES principals(id);

ALTER TABLE ONLY mfa_recovery_codes
    ADD CONSTRAINT mfa_recovery_codes_person_id_fkey FOREIGN KEY (person_id) REFERENCES principals(id);

ALTER TABLE ONLY mfa_totp_attempts
    ADD CONSTRAINT mfa_totp_attempts_person_id_fkey FOREIGN KEY (person_id) REFERENCES principals(id);

ALTER TABLE ONLY mfa_totp_attempts
    ADD CONSTRAINT mfa_totp_attempts_totp_id_fkey FOREIGN KEY (totp_id) REFERENCES mfa_totp_factors(id) ON DELETE CASCADE;

ALTER TABLE ONLY mfa_totp_factors
    ADD CONSTRAINT mfa_totp_factors_person_id_fkey FOREIGN KEY (person_id) REFERENCES principals(id);

ALTER TABLE ONLY object_context
    ADD CONSTRAINT object_context_namespace_id_fkey FOREIGN KEY (namespace_id) REFERENCES namespaces(id);

ALTER TABLE ONLY object_context_owners
    ADD CONSTRAINT object_context_owners_namespace_id_object_kind_object_id_r_fkey FOREIGN KEY (namespace_id, object_kind, object_id, resource_key, source) REFERENCES object_context(namespace_id, object_kind, object_id, resource_key, source) ON DELETE CASCADE;

ALTER TABLE ONLY passkeys
    ADD CONSTRAINT passkeys_principal_id_fkey FOREIGN KEY (principal_id) REFERENCES principals(id);

ALTER TABLE ONLY output_sharing_rule_outputs
    ADD CONSTRAINT output_sharing_rule_outputs_rule_fkey FOREIGN KEY (namespace, rule_id) REFERENCES output_sharing_rules(namespace, id) ON DELETE CASCADE;

ALTER TABLE ONLY output_sharing_rules
    ADD CONSTRAINT output_sharing_rules_namespace_fkey FOREIGN KEY (namespace) REFERENCES namespaces(name);

ALTER TABLE ONLY person_preferences
    ADD CONSTRAINT person_preferences_principal_id_fkey FOREIGN KEY (principal_id) REFERENCES principals(id);

ALTER TABLE ONLY placement_rules
    ADD CONSTRAINT placement_rules_namespace_collection_id_fkey FOREIGN KEY (namespace, collection_id) REFERENCES collections(namespace, id);

ALTER TABLE ONLY placement_rules
    ADD CONSTRAINT placement_rules_namespace_fkey FOREIGN KEY (namespace) REFERENCES namespaces(name);

ALTER TABLE ONLY principal_session_generations
    ADD CONSTRAINT principal_session_generations_principal_id_fkey FOREIGN KEY (principal_id) REFERENCES principals(id);

ALTER TABLE ONLY principals
    ADD CONSTRAINT principals_namespace_id_fkey FOREIGN KEY (namespace_id) REFERENCES namespaces(id);

ALTER TABLE ONLY profile_attachments
    ADD CONSTRAINT profile_attachments_namespace_id_profile_id_fkey FOREIGN KEY (namespace_id, profile_id) REFERENCES profiles(namespace_id, id);

ALTER TABLE ONLY profile_open_sessions
    ADD CONSTRAINT profile_open_sessions_namespace_id_fkey FOREIGN KEY (namespace_id) REFERENCES namespaces(id);

ALTER TABLE ONLY profile_open_sessions
    ADD CONSTRAINT profile_open_sessions_namespace_id_root_profile_id_fkey FOREIGN KEY (namespace_id, root_profile_id) REFERENCES profiles(namespace_id, id);

ALTER TABLE ONLY profile_labels
    ADD CONSTRAINT profile_labels_namespace_id_profile_id_fkey FOREIGN KEY (namespace_id, profile_id) REFERENCES profiles(namespace_id, id);

ALTER TABLE ONLY profile_references
    ADD CONSTRAINT profile_references_namespace_id_profile_id_number_fkey FOREIGN KEY (namespace_id, profile_id, number) REFERENCES profile_revisions(namespace_id, profile_id, number);

ALTER TABLE ONLY profile_references
    ADD CONSTRAINT profile_references_namespace_id_target_id_fkey FOREIGN KEY (namespace_id, target_id) REFERENCES profiles(namespace_id, id);

ALTER TABLE ONLY profile_retractions
    ADD CONSTRAINT profile_retractions_namespace_id_profile_id_number_fkey FOREIGN KEY (namespace_id, profile_id, number) REFERENCES profile_revisions(namespace_id, profile_id, number);

ALTER TABLE ONLY profile_retractions
    ADD CONSTRAINT profile_retractions_namespace_id_profile_id_replacement_fkey FOREIGN KEY (namespace_id, profile_id, replacement) REFERENCES profile_revisions(namespace_id, profile_id, number);

ALTER TABLE ONLY profile_revision_units
    ADD CONSTRAINT profile_revision_units_namespace_id_profile_id_number_fkey FOREIGN KEY (namespace_id, profile_id, number) REFERENCES profile_revisions(namespace_id, profile_id, number);

ALTER TABLE ONLY profile_revisions
    ADD CONSTRAINT profile_revisions_namespace_id_profile_id_fkey FOREIGN KEY (namespace_id, profile_id) REFERENCES profiles(namespace_id, id);

ALTER TABLE ONLY profile_tags
    ADD CONSTRAINT profile_tags_namespace_id_profile_id_number_fkey FOREIGN KEY (namespace_id, profile_id, number) REFERENCES profile_revisions(namespace_id, profile_id, number);

ALTER TABLE ONLY proxy_rule_sets
    ADD CONSTRAINT proxy_rule_sets_namespace_id_fkey FOREIGN KEY (namespace_id) REFERENCES namespaces(id);

ALTER TABLE ONLY quota_keys
    ADD CONSTRAINT quota_keys_namespace_id_fkey FOREIGN KEY (namespace_id) REFERENCES namespaces(id);

ALTER TABLE ONLY quota_requests
    ADD CONSTRAINT quota_requests_namespace_id_fkey FOREIGN KEY (namespace_id) REFERENCES namespaces(id);

ALTER TABLE ONLY quota_reservation_keys
    ADD CONSTRAINT quota_reservation_keys_namespace_id_reservation_id_fkey FOREIGN KEY (namespace_id, reservation_id) REFERENCES quota_reservations(namespace_id, id);

ALTER TABLE ONLY quota_reservations
    ADD CONSTRAINT quota_reservations_namespace_id_fkey FOREIGN KEY (namespace_id) REFERENCES namespaces(id);

ALTER TABLE ONLY redaction_targets
    ADD CONSTRAINT redaction_targets_redaction_id_fkey FOREIGN KEY (redaction_id) REFERENCES redactions(id);

ALTER TABLE ONLY registry_blob_holds
    ADD CONSTRAINT registry_blob_holds_namespace_id_fkey FOREIGN KEY (namespace_id) REFERENCES namespaces(id);

ALTER TABLE ONLY registry_keys
    ADD CONSTRAINT registry_keys_namespace_id_fkey FOREIGN KEY (namespace_id) REFERENCES namespaces(id);

ALTER TABLE ONLY registry_releases
    ADD CONSTRAINT registry_releases_namespace_id_fkey FOREIGN KEY (namespace_id) REFERENCES namespaces(id);

ALTER TABLE ONLY runner_join_tokens
    ADD CONSTRAINT runner_join_tokens_namespace_id_fkey FOREIGN KEY (namespace_id) REFERENCES namespaces(id);

ALTER TABLE ONLY runner_join_tokens
    ADD CONSTRAINT runner_join_tokens_pool_id_fkey FOREIGN KEY (pool_id) REFERENCES runner_pools(id);

ALTER TABLE ONLY runner_pool_proxy_settings
    ADD CONSTRAINT runner_pool_proxy_settings_pool_id_fkey FOREIGN KEY (pool_id) REFERENCES runner_pools(id);

ALTER TABLE ONLY runner_pools
    ADD CONSTRAINT runner_pools_namespace_id_fkey FOREIGN KEY (namespace_id) REFERENCES namespaces(id);

ALTER TABLE ONLY runners
    ADD CONSTRAINT runners_namespace_id_fkey FOREIGN KEY (namespace_id) REFERENCES namespaces(id);

ALTER TABLE ONLY runners
    ADD CONSTRAINT runners_pool_id_fkey FOREIGN KEY (pool_id) REFERENCES runner_pools(id);

ALTER TABLE ONLY saved_views
    ADD CONSTRAINT saved_views_namespace_id_fkey FOREIGN KEY (namespace_id) REFERENCES namespaces(id);

ALTER TABLE ONLY secret_keys
    ADD CONSTRAINT secret_keys_namespace_fkey FOREIGN KEY (namespace) REFERENCES namespaces(name);

ALTER TABLE ONLY self_service_blueprint_versions
    ADD CONSTRAINT self_service_blueprint_versions_namespace_id_name_fkey FOREIGN KEY (namespace_id, name) REFERENCES self_service_blueprints(namespace_id, name);

ALTER TABLE ONLY self_service_blueprints
    ADD CONSTRAINT self_service_blueprints_namespace_id_fkey FOREIGN KEY (namespace_id) REFERENCES namespaces(id);

ALTER TABLE ONLY self_service_requests
    ADD CONSTRAINT self_service_requests_namespace_id_fkey FOREIGN KEY (namespace_id) REFERENCES namespaces(id);

ALTER TABLE ONLY self_service_revisions
    ADD CONSTRAINT self_service_revisions_request_id_fkey FOREIGN KEY (request_id) REFERENCES self_service_requests(id);

ALTER TABLE ONLY sessions
    ADD CONSTRAINT sessions_principal_id_fkey FOREIGN KEY (principal_id) REFERENCES principals(id);

ALTER TABLE ONLY source_snapshot_jobs
    ADD CONSTRAINT source_snapshot_jobs_snapshot_id_fkey FOREIGN KEY (snapshot_id) REFERENCES source_snapshots(id);

ALTER TABLE ONLY source_snapshots
    ADD CONSTRAINT source_snapshots_namespace_id_fkey FOREIGN KEY (namespace_id) REFERENCES namespaces(id);

ALTER TABLE ONLY stack_tags
    ADD CONSTRAINT stack_tags_stack_id_fkey FOREIGN KEY (stack_id) REFERENCES stacks(id) ON DELETE CASCADE;

ALTER TABLE ONLY stacks
    ADD CONSTRAINT stacks_namespace_fkey FOREIGN KEY (namespace) REFERENCES namespaces(name);

ALTER TABLE ONLY remote_runs
    ADD CONSTRAINT remote_runs_configuration_version_id_workspace_id_fkey FOREIGN KEY (configuration_version_id, workspace_id) REFERENCES configuration_versions(id, workspace_id);

ALTER TABLE ONLY remote_runs
    ADD CONSTRAINT remote_runs_workspace_id_fkey FOREIGN KEY (workspace_id) REFERENCES workspaces(id);

ALTER TABLE ONLY state_versions
    ADD CONSTRAINT state_versions_workspace_id_fkey FOREIGN KEY (workspace_id) REFERENCES workspaces(id);

ALTER TABLE ONLY temp_admins
    ADD CONSTRAINT temp_admins_principal_id_fkey FOREIGN KEY (principal_id) REFERENCES principals(id);

ALTER TABLE ONLY triggers
    ADD CONSTRAINT triggers_namespace_id_fkey FOREIGN KEY (namespace_id) REFERENCES namespaces(id);

ALTER TABLE ONLY trust_bundle_versions
    ADD CONSTRAINT trust_bundle_versions_bundle_id_fkey FOREIGN KEY (bundle_id) REFERENCES trust_bundles(id) ON DELETE CASCADE;

ALTER TABLE ONLY trust_rules
    ADD CONSTRAINT trust_rules_principal_id_fkey FOREIGN KEY (principal_id) REFERENCES principals(id);

ALTER TABLE ONLY trust_rules
    ADD CONSTRAINT trust_rules_namespace_bundle_id_fkey FOREIGN KEY (namespace, bundle_id)
    REFERENCES trust_bundles(namespace, id);

ALTER TABLE ONLY unit_defaults
    ADD CONSTRAINT unit_defaults_namespace_id_fkey FOREIGN KEY (namespace_id) REFERENCES namespaces(id);

ALTER TABLE ONLY unit_settings
    ADD CONSTRAINT unit_settings_namespace_id_fkey FOREIGN KEY (namespace_id) REFERENCES namespaces(id);

ALTER TABLE ONLY unit_state
    ADD CONSTRAINT unit_state_namespace_id_fkey FOREIGN KEY (namespace_id) REFERENCES namespaces(id);

ALTER TABLE ONLY unmanaged_scans
    ADD CONSTRAINT unmanaged_scans_namespace_id_fkey FOREIGN KEY (namespace_id) REFERENCES namespaces(id);

ALTER TABLE ONLY unmanaged_targets
    ADD CONSTRAINT unmanaged_targets_namespace_id_fkey FOREIGN KEY (namespace_id) REFERENCES namespaces(id);

ALTER TABLE ONLY unmanaged_targets
    ADD CONSTRAINT unmanaged_targets_pool_id_fkey FOREIGN KEY (pool_id) REFERENCES runner_pools(id);

ALTER TABLE ONLY update_events
    ADD CONSTRAINT update_events_stack_id_fkey FOREIGN KEY (stack_id) REFERENCES stacks(id) ON DELETE CASCADE;

ALTER TABLE ONLY update_events
    ADD CONSTRAINT update_events_update_fkey FOREIGN KEY (stack_id, update_id) REFERENCES updates(stack_id, id) ON DELETE CASCADE;

ALTER TABLE ONLY update_journal_refusals
    ADD CONSTRAINT update_journal_refusals_stack_id_update_id_fkey FOREIGN KEY (stack_id, update_id) REFERENCES updates(stack_id, id) ON DELETE CASCADE;

ALTER TABLE ONLY update_journal_sequences
    ADD CONSTRAINT update_journal_sequences_stack_id_update_id_arrival_fkey FOREIGN KEY (stack_id, update_id, arrival) REFERENCES update_journal(stack_id, update_id, arrival) ON DELETE CASCADE;

ALTER TABLE ONLY update_journal
    ADD CONSTRAINT update_journal_stack_id_update_id_fkey FOREIGN KEY (stack_id, update_id) REFERENCES updates(stack_id, id) ON DELETE CASCADE;

ALTER TABLE ONLY updates
    ADD CONSTRAINT updates_stack_id_fkey FOREIGN KEY (stack_id) REFERENCES stacks(id) ON DELETE CASCADE;

ALTER TABLE ONLY workspace_blame_cursors
    ADD CONSTRAINT workspace_blame_cursors_workspace_id_fkey FOREIGN KEY (workspace_id) REFERENCES workspaces(id);

ALTER TABLE ONLY workspace_blame_items
    ADD CONSTRAINT workspace_blame_items_workspace_id_fkey FOREIGN KEY (workspace_id) REFERENCES workspaces(id);

ALTER TABLE ONLY workspace_claim_touches
    ADD CONSTRAINT workspace_claim_touches_workspace_id_fkey FOREIGN KEY (workspace_id) REFERENCES workspaces(id);

ALTER TABLE ONLY workspace_claim_waits
    ADD CONSTRAINT workspace_claim_waits_workspace_id_fkey FOREIGN KEY (workspace_id) REFERENCES workspaces(id);

ALTER TABLE ONLY workspace_claims
    ADD CONSTRAINT workspace_claims_workspace_id_fkey FOREIGN KEY (workspace_id) REFERENCES workspaces(id);

ALTER TABLE ONLY workspace_resource_changes
    ADD CONSTRAINT workspace_resource_changes_workspace_id_state_version_id_fkey FOREIGN KEY (workspace_id, state_version_id) REFERENCES workspace_blame_items(workspace_id, state_version_id);

ALTER TABLE ONLY workspaces
    ADD CONSTRAINT workspaces_namespace_fkey FOREIGN KEY (namespace) REFERENCES namespaces(name);

CREATE TABLE backups (
    id text NOT NULL,
    state text NOT NULL,
    started_at_ms bigint NOT NULL,
    ended_at_ms bigint,
    target text NOT NULL,
    error text DEFAULT ''::text NOT NULL,
    attempt text DEFAULT ''::text NOT NULL,
    CONSTRAINT backups_attempt_check CHECK ((length(attempt) <= 64))
);

CREATE TABLE installation (
    id bigint NOT NULL,
    state text DEFAULT 'normal'::text NOT NULL,
    kind text,
    housekeeping_installed_at_ms bigint,
    failover_version_floor bigint DEFAULT 0 NOT NULL,
    maintenance_entries bigint DEFAULT 0 NOT NULL,
    maintenance_leaves bigint DEFAULT 0 NOT NULL,
    CONSTRAINT installation_failover_version_floor_check CHECK ((failover_version_floor >= 0)),
    CONSTRAINT installation_id_check CHECK ((id = 1)),
    CONSTRAINT installation_kind_check CHECK (((kind IS NULL) OR (kind = ANY (ARRAY['dev'::text, 'production'::text])))),
    CONSTRAINT installation_state_check CHECK ((state = ANY (ARRAY['normal'::text, 'maintenance'::text])))
);

CREATE TABLE audit_signing_keys (
    key_id text NOT NULL,
    public_key text NOT NULL,
    recorded_at_ms bigint NOT NULL,
    recorded_by text NOT NULL,
    CONSTRAINT audit_signing_keys_key_id CHECK ((length(key_id) = 16)),
    CONSTRAINT audit_signing_keys_public_key CHECK ((length(public_key) = 44)),
    CONSTRAINT audit_signing_keys_recorded_by CHECK (((length(recorded_by) >= 1) AND (length(recorded_by) <= 64)))
);

CREATE TABLE bootstrap_token_hashing (
    id bigint NOT NULL,
    salt bytea NOT NULL,
    memory_kib bigint NOT NULL,
    iterations bigint NOT NULL,
    parallelism bigint NOT NULL,
    CONSTRAINT bootstrap_token_hashing_id CHECK ((id = 1)),
    CONSTRAINT bootstrap_token_hashing_iterations CHECK (((iterations >= 1) AND (iterations <= '4294967295'::bigint))),
    CONSTRAINT bootstrap_token_hashing_memory_kib CHECK (((memory_kib >= 1) AND (memory_kib <= '4294967295'::bigint))),
    CONSTRAINT bootstrap_token_hashing_parallelism CHECK (((parallelism >= 1) AND (parallelism <= 255))),
    CONSTRAINT bootstrap_token_hashing_salt CHECK (((octet_length(salt) >= 16) AND (octet_length(salt) <= 64)))
);

CREATE TABLE bootstrap_tokens (
    id text NOT NULL,
    "position" bigint NOT NULL,
    verifier text NOT NULL,
    recorded_at_ms bigint NOT NULL,
    recorded_by text NOT NULL,
    CONSTRAINT bootstrap_tokens_id CHECK (((length(id) >= 5) AND (length(id) <= 64))),
    CONSTRAINT bootstrap_tokens_position CHECK ((("position" >= 1) AND ("position" <= 32))),
    CONSTRAINT bootstrap_tokens_recorded_by CHECK (((length(recorded_by) >= 1) AND (length(recorded_by) <= 64))),
    CONSTRAINT bootstrap_tokens_verifier CHECK (((length(verifier) >= 1) AND (length(verifier) <= 256)))
);

CREATE TABLE instance_versions (
    id text NOT NULL,
    binary_version text NOT NULL,
    started_at_ms bigint NOT NULL,
    CONSTRAINT instance_versions_binary_version CHECK (((length(binary_version) >= 1) AND (length(binary_version) <= 64))),
    CONSTRAINT instance_versions_id CHECK (((length(id) >= 1) AND (length(id) <= 64)))
);

CREATE TABLE maintenance_revocations (
    id bigint NOT NULL,
    kind text NOT NULL,
    target text NOT NULL,
    end_reason text NOT NULL,
    actor text NOT NULL,
    object text NOT NULL,
    at_ms bigint NOT NULL,
    CONSTRAINT maintenance_revocations_kind CHECK ((kind = ANY (ARRAY['session'::text, 'token'::text, 'principal'::text, 'temp-admin'::text, 'grant'::text, 'join-token'::text, 'provider'::text, 'runner'::text])))
);

CREATE SEQUENCE maintenance_revocations_id_seq
    START WITH 1
    INCREMENT BY 1
    NO MINVALUE
    NO MAXVALUE
    CACHE 1;

ALTER SEQUENCE maintenance_revocations_id_seq OWNED BY maintenance_revocations.id;

CREATE TABLE restores (
    id text NOT NULL,
    state text NOT NULL,
    backup_id text NOT NULL,
    pre_backup_id text DEFAULT ''::text NOT NULL,
    requested_by text DEFAULT ''::text NOT NULL,
    started_at_ms bigint NOT NULL,
    ended_at_ms bigint,
    error text DEFAULT ''::text NOT NULL,
    dev_report text DEFAULT ''::text NOT NULL,
    maintenance_entered boolean DEFAULT false NOT NULL,
    maintenance_entry bigint DEFAULT '-1'::bigint NOT NULL,
    maintenance_leaves bigint DEFAULT '-1'::bigint NOT NULL,
    audit_events text DEFAULT '[]'::text NOT NULL,
    cleanup_deferrals integer DEFAULT 0 NOT NULL,
    cleanup_wait text DEFAULT ''::text NOT NULL,
    swap_tries integer DEFAULT 0 NOT NULL,
    data_unchecked boolean DEFAULT false NOT NULL,
    CONSTRAINT restores_cleanup_deferrals CHECK ((cleanup_deferrals >= 0)),
    CONSTRAINT restores_swap_tries CHECK ((swap_tries >= 0))
);

CREATE TABLE store_checks (
    id text NOT NULL,
    target text NOT NULL,
    state text NOT NULL,
    requested_by text NOT NULL,
    started_at_ms bigint NOT NULL,
    ended_at_ms bigint,
    error text DEFAULT ''::text NOT NULL,
    report text DEFAULT ''::text NOT NULL,
    CONSTRAINT store_checks_id CHECK (((length(id) >= 5) AND (length(id) <= 40))),
    CONSTRAINT store_checks_state CHECK ((state = ANY (ARRAY['running'::text, 'succeeded'::text, 'failed'::text]))),
    CONSTRAINT store_checks_target CHECK ((target = ANY (ARRAY['blobs'::text, 'backup'::text])))
);

ALTER TABLE ONLY maintenance_revocations ALTER COLUMN id SET DEFAULT nextval('maintenance_revocations_id_seq'::regclass);

INSERT INTO installation (id, state, kind) VALUES (1, 'normal', NULL);

ALTER TABLE ONLY backups
    ADD CONSTRAINT backups_pkey PRIMARY KEY (id);

ALTER TABLE ONLY installation
    ADD CONSTRAINT installation_pkey PRIMARY KEY (id);

ALTER TABLE ONLY audit_signing_keys
    ADD CONSTRAINT audit_signing_keys_pkey PRIMARY KEY (key_id);

ALTER TABLE ONLY audit_signing_keys
    ADD CONSTRAINT audit_signing_keys_public_key_key UNIQUE (public_key);

ALTER TABLE ONLY bootstrap_token_hashing
    ADD CONSTRAINT bootstrap_token_hashing_pkey PRIMARY KEY (id);

ALTER TABLE ONLY bootstrap_tokens
    ADD CONSTRAINT bootstrap_tokens_pkey PRIMARY KEY (id);

ALTER TABLE ONLY bootstrap_tokens
    ADD CONSTRAINT bootstrap_tokens_verifier_key UNIQUE (verifier);

ALTER TABLE ONLY instance_versions
    ADD CONSTRAINT instance_versions_pkey PRIMARY KEY (id);

ALTER TABLE ONLY maintenance_revocations
    ADD CONSTRAINT maintenance_revocations_pkey PRIMARY KEY (id);

ALTER TABLE ONLY restores
    ADD CONSTRAINT restores_pkey PRIMARY KEY (id);

ALTER TABLE ONLY store_checks
    ADD CONSTRAINT store_checks_pkey PRIMARY KEY (id);

CREATE UNIQUE INDEX backups_one_running ON backups USING btree (((state = 'running'::text))) WHERE (state = 'running'::text);

CREATE INDEX backups_started_at_ms ON backups USING btree (started_at_ms DESC);

CREATE UNIQUE INDEX restores_one_running ON restores USING btree (((state = ANY (ARRAY['checking'::text, 'applying'::text])))) WHERE (state = ANY (ARRAY['checking'::text, 'applying'::text]));

CREATE INDEX restores_started_at_ms ON restores USING btree (started_at_ms DESC);

CREATE UNIQUE INDEX store_checks_one_running ON store_checks USING btree (((state = 'running'::text))) WHERE (state = 'running'::text);

CREATE INDEX store_checks_started_at_ms ON store_checks USING btree (started_at_ms DESC);

CREATE INDEX store_checks_target_ended ON store_checks USING btree (target, ended_at_ms);

DO $$
DECLARE
  live text := current_schema();
  ctl text := current_schema() || '_control';
BEGIN
  EXECUTE format('CREATE SCHEMA IF NOT EXISTS %I', ctl);
  EXECUTE format('ALTER TABLE %I.backups SET SCHEMA %I', live, ctl);
  EXECUTE format('ALTER TABLE %I.audit_signing_keys SET SCHEMA %I', live, ctl);
  EXECUTE format('ALTER TABLE %I.bootstrap_token_hashing SET SCHEMA %I', live, ctl);
  EXECUTE format('ALTER TABLE %I.bootstrap_tokens SET SCHEMA %I', live, ctl);
  EXECUTE format('ALTER TABLE %I.installation SET SCHEMA %I', live, ctl);
  EXECUTE format('ALTER TABLE %I.instance_versions SET SCHEMA %I', live, ctl);
  EXECUTE format('ALTER TABLE %I.maintenance_revocations SET SCHEMA %I', live, ctl);
  EXECUTE format('ALTER TABLE %I.restores SET SCHEMA %I', live, ctl);
  EXECUTE format('ALTER TABLE %I.store_checks SET SCHEMA %I', live, ctl);
END $$;
