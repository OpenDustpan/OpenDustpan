-- minimum-binary-version: v0.1.0
-- The baseline of the sqlite store. It replaced every migration
-- before it. No binary opens a database or restores a backup from before it.
-- Until the first tag, a change to the schema edits this file in place and
-- adds no numbered migration. The server refuses a database that another
-- version of this file made. make regenerate-baseline writes it again from
-- the numbered migrations of a Git ref.

CREATE TABLE IF NOT EXISTS schema_migrations (
    version INTEGER NOT NULL PRIMARY KEY,
    name    TEXT    NOT NULL
) STRICT;

ALTER TABLE schema_migrations ADD COLUMN min_binary_version TEXT NOT NULL DEFAULT '';

ALTER TABLE schema_migrations ADD COLUMN sha256 TEXT NOT NULL DEFAULT '';

CREATE TABLE namespaces (
    name             TEXT    NOT NULL PRIMARY KEY,
    primary_installation      TEXT    NOT NULL,
    failover_version INTEGER NOT NULL,
    created_at_ms    INTEGER NOT NULL
, allow_forced_writes INTEGER NOT NULL DEFAULT 0, allow_unlocked_writes INTEGER NOT NULL DEFAULT 0, id TEXT NOT NULL, output_sharing_default TEXT NOT NULL DEFAULT 'nobody'
    CHECK (output_sharing_default IN ('nobody', 'namespace')), source_filter TEXT NOT NULL DEFAULT ''
    CHECK (length(CAST(source_filter AS BLOB)) <= 1048576 AND (source_filter = '' OR json_valid(source_filter)))) STRICT;

CREATE TABLE stacks (
    namespace     TEXT    NOT NULL REFERENCES namespaces (name),
    project       TEXT    NOT NULL,
    name          TEXT    NOT NULL,
    version       INTEGER NOT NULL,
    created_at_ms INTEGER NOT NULL,
    updated_at_ms INTEGER NOT NULL, id TEXT NOT NULL, deleted_at_ms INTEGER, deleted_name TEXT,
    PRIMARY KEY (namespace, project, name)
) STRICT;

CREATE TABLE "updates" (
    stack_id            TEXT    NOT NULL REFERENCES stacks (id) ON DELETE CASCADE,
    id                  TEXT    NOT NULL,
    kind                TEXT    NOT NULL,
    dry_run             INTEGER NOT NULL,
    status              TEXT    NOT NULL,
    version             INTEGER NOT NULL,
    revision            INTEGER NOT NULL,
    lease_digest        BLOB    NOT NULL,
    lease_expires_at_ms INTEGER NOT NULL,
    created_at_ms       INTEGER NOT NULL,
    started_at_ms       INTEGER NOT NULL,
    ended_at_ms         INTEGER NOT NULL, created_by TEXT NOT NULL DEFAULT '', created_by_principal_id TEXT NOT NULL DEFAULT '', restored_from INTEGER NOT NULL DEFAULT 0, journal_version INTEGER NOT NULL DEFAULT 0, journal_closed INTEGER NOT NULL DEFAULT 0, token_id TEXT NOT NULL DEFAULT '', journal_records_changed INTEGER NOT NULL DEFAULT 0, job_id TEXT NOT NULL DEFAULT '', job_operation TEXT NOT NULL DEFAULT '', job_claim INTEGER NOT NULL DEFAULT 0, job_fence INTEGER NOT NULL DEFAULT 0, git_head TEXT NOT NULL DEFAULT '', cli_version TEXT NOT NULL DEFAULT '', gate_basis TEXT NOT NULL DEFAULT '', end_reason TEXT NOT NULL DEFAULT '',
    PRIMARY KEY (stack_id, id),
    FOREIGN KEY (stack_id) REFERENCES stacks (id) ON DELETE CASCADE
) STRICT;

CREATE TABLE update_events (
    stack_id     TEXT    NOT NULL,
    update_id    TEXT    NOT NULL,
    sequence     INTEGER NOT NULL,
    timestamp_ms INTEGER NOT NULL,
    payload      BLOB    NOT NULL,
    PRIMARY KEY (stack_id, update_id, sequence),
    FOREIGN KEY (stack_id, update_id) REFERENCES updates (stack_id, id) ON DELETE CASCADE
) STRICT;

CREATE TABLE stack_tags (
    stack_id TEXT NOT NULL REFERENCES stacks (id) ON DELETE CASCADE,
    name     TEXT NOT NULL,
    value    TEXT NOT NULL,
    PRIMARY KEY (stack_id, name)
) STRICT;

CREATE TABLE secret_keys (
    namespace     TEXT NOT NULL REFERENCES namespaces (name),
    stack_id      TEXT NOT NULL,
    wrapper_id    TEXT NOT NULL,
    ciphertext    BLOB NOT NULL,
    created_at_ms INTEGER NOT NULL,
    PRIMARY KEY (namespace, stack_id)
) STRICT;

CREATE TABLE inventory (
    namespace       TEXT NOT NULL REFERENCES namespaces (name),
    tool            TEXT NOT NULL,
    name            TEXT NOT NULL,
    unit_id         TEXT NOT NULL,
    display_name    TEXT NOT NULL,
    last_changed_ms INTEGER NOT NULL,
    status          TEXT NOT NULL DEFAULT '',
    resource_count  INTEGER, lock_holder TEXT, lock_since_ms INTEGER, lock_operation TEXT, last_release_lock_id TEXT NOT NULL DEFAULT '', last_release_holder TEXT NOT NULL DEFAULT '', last_release_by TEXT NOT NULL DEFAULT '', last_release_kind TEXT NOT NULL DEFAULT ''
    CHECK (last_release_kind IN ('', 'normal', 'forced')), last_release_at_ms INTEGER NOT NULL DEFAULT 0,
    PRIMARY KEY (namespace, tool, name)
) STRICT;

CREATE TABLE workspaces (
    id                       TEXT    NOT NULL PRIMARY KEY,
    namespace                TEXT    NOT NULL REFERENCES namespaces (name),
    name                     TEXT    NOT NULL,
    revision                 INTEGER NOT NULL,
    lock_id                  TEXT    NOT NULL DEFAULT '',
    lock_holder              TEXT    NOT NULL DEFAULT '',
    lock_reason              TEXT    NOT NULL DEFAULT '',
    lock_token_id            TEXT    NOT NULL DEFAULT '',
    lock_job_id              TEXT    NOT NULL DEFAULT '',
    locked_at_ms             INTEGER NOT NULL DEFAULT 0,
    current_state_version_id TEXT    NOT NULL DEFAULT '',
    state_generation INTEGER NOT NULL DEFAULT 0 CHECK (
        (current_state_version_id = '' AND state_generation = 0) OR
        (current_state_version_id <> '' AND state_generation > 0)
    ),
    created_at_ms            INTEGER NOT NULL,
    updated_at_ms            INTEGER NOT NULL, allow_forced_writes INTEGER NOT NULL DEFAULT 0, allow_unlocked_writes INTEGER NOT NULL DEFAULT 0, deleted_at_ms INTEGER, deleted_name TEXT, last_release_lock_id TEXT NOT NULL DEFAULT '', last_release_holder TEXT NOT NULL DEFAULT '', last_release_by TEXT NOT NULL DEFAULT '', last_release_kind TEXT NOT NULL DEFAULT ''
    CHECK (last_release_kind IN ('', 'normal', 'forced')), last_release_at_ms INTEGER NOT NULL DEFAULT 0,
    UNIQUE (namespace, name)
) STRICT;

CREATE TABLE state_versions (
    id                    TEXT    NOT NULL PRIMARY KEY,
    workspace_id          TEXT    NOT NULL REFERENCES workspaces (id),
    status                TEXT    NOT NULL,
    serial                INTEGER NOT NULL,
    lineage               TEXT    NOT NULL,
    md5                   BLOB    NOT NULL,
    size                  INTEGER NOT NULL,
    content_key           TEXT    NOT NULL DEFAULT '',
    outputs               BLOB,
    force                 INTEGER NOT NULL DEFAULT 0,
    upload_digest         BLOB    NOT NULL,
    upload_expires_at_ms  INTEGER NOT NULL,
    holder                TEXT    NOT NULL DEFAULT '',
    lock_id               TEXT    NOT NULL DEFAULT '',
    created_at_ms         INTEGER NOT NULL,
    finalized_at_ms       INTEGER NOT NULL DEFAULT 0
, restored_from TEXT NOT NULL DEFAULT '', sealed INTEGER NOT NULL DEFAULT 0, sensitive_marks BLOB, fenced_by TEXT NOT NULL DEFAULT '', unlocked_write INTEGER NOT NULL DEFAULT 0, origin_job TEXT NOT NULL DEFAULT '', client_encrypted INTEGER,
    received_md5 BLOB NOT NULL DEFAULT X'' CHECK (length(received_md5) IN (0, 16)),
    received_size INTEGER NOT NULL DEFAULT 0 CHECK (received_size >= 0),
    parent_version_id TEXT NOT NULL DEFAULT '',
    base_version_id TEXT NOT NULL DEFAULT '',
    claim_id TEXT NOT NULL DEFAULT '',
    origin_attempt TEXT NOT NULL DEFAULT '') STRICT;

CREATE TABLE backups (
    id            TEXT    NOT NULL PRIMARY KEY,
    state         TEXT    NOT NULL,
    started_at_ms INTEGER NOT NULL,
    ended_at_ms   INTEGER,
    target        TEXT    NOT NULL DEFAULT '',
    error         TEXT    NOT NULL DEFAULT '',
    attempt       TEXT    NOT NULL DEFAULT '' CHECK (length(attempt) <= 64)
) STRICT;

CREATE TABLE installation (
    id    INTEGER NOT NULL PRIMARY KEY CHECK (id = 1),
    state TEXT    NOT NULL DEFAULT 'normal' CHECK (state IN ('normal', 'maintenance')),
    kind TEXT CHECK (kind IS NULL OR kind IN ('dev', 'production')),
    housekeeping_installed_at_ms INTEGER,
    failover_version_floor INTEGER NOT NULL DEFAULT 0 CHECK (failover_version_floor >= 0),
    maintenance_entries INTEGER NOT NULL DEFAULT 0,
    maintenance_leaves INTEGER NOT NULL DEFAULT 0
) STRICT;

CREATE TABLE restores (
    id            TEXT    NOT NULL PRIMARY KEY,
    state         TEXT    NOT NULL,
    backup_id     TEXT    NOT NULL,
    pre_backup_id TEXT    NOT NULL DEFAULT '',
    requested_by  TEXT    NOT NULL DEFAULT '',
    started_at_ms INTEGER NOT NULL,
    ended_at_ms   INTEGER,
    error         TEXT    NOT NULL DEFAULT ''
, dev_report TEXT NOT NULL DEFAULT '', maintenance_entered INTEGER NOT NULL DEFAULT 0
    CHECK (maintenance_entered IN (0, 1)),
    maintenance_entry INTEGER NOT NULL DEFAULT -1,
    maintenance_leaves INTEGER NOT NULL DEFAULT -1, audit_events TEXT NOT NULL DEFAULT '[]',
    cleanup_deferrals INTEGER NOT NULL DEFAULT 0 CHECK (cleanup_deferrals >= 0),
    cleanup_wait TEXT NOT NULL DEFAULT '',
    swap_tries INTEGER NOT NULL DEFAULT 0 CHECK (swap_tries >= 0),
    data_unchecked INTEGER NOT NULL DEFAULT 0 CHECK (data_unchecked IN (0, 1))) STRICT;

CREATE TABLE update_journal_sequences (
    stack_id  TEXT    NOT NULL,
    update_id TEXT    NOT NULL,
    sequence  INTEGER NOT NULL,
    arrival   INTEGER NOT NULL,
    sha256    BLOB    NOT NULL,
    PRIMARY KEY (stack_id, update_id, sequence),
    FOREIGN KEY (stack_id, update_id, arrival) REFERENCES update_journal (stack_id, update_id, arrival) ON DELETE CASCADE
) STRICT;

CREATE TABLE "update_journal" (
    stack_id        TEXT    NOT NULL,
    update_id       TEXT    NOT NULL,
    arrival         INTEGER NOT NULL,
    blob_key        TEXT    NOT NULL,
    sha256          BLOB    NOT NULL,
    md5             BLOB    NOT NULL,
    size            INTEGER NOT NULL,
    lowest_sequence INTEGER NOT NULL,
    sequence_ids    TEXT    NOT NULL,
    operation_ids   TEXT    NOT NULL,
    PRIMARY KEY (stack_id, update_id, arrival),
    FOREIGN KEY (stack_id, update_id) REFERENCES updates (stack_id, id) ON DELETE CASCADE
) STRICT;

CREATE TABLE agent_record (
    principal_id      TEXT    NOT NULL PRIMARY KEY REFERENCES principals (id),
    fallback_group_id TEXT    NOT NULL DEFAULT '',
    creator_id        TEXT    NOT NULL REFERENCES principals (id),
    created_at_ms     INTEGER NOT NULL
) STRICT;

CREATE TABLE agent_sponsor (
    principal_id TEXT    NOT NULL REFERENCES agent_record (principal_id),
    sponsor_id   TEXT    NOT NULL REFERENCES principals (id),
    added_by     TEXT    NOT NULL REFERENCES principals (id),
    added_at_ms  INTEGER NOT NULL,
    PRIMARY KEY (principal_id, sponsor_id)
) STRICT;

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
    created_at_ms  INTEGER NOT NULL,
    expiry         TEXT NOT NULL,
    end_ms         INTEGER NOT NULL,
    revoked_at_ms  INTEGER NOT NULL
) STRICT;

CREATE UNIQUE INDEX preview_exemptions_current ON preview_exemptions
    (namespace_id, unit_id, rule_id, revision, class_id, principal_id)
    WHERE revoked_at_ms = 0;

CREATE TABLE principals (
    id            TEXT    NOT NULL PRIMARY KEY,
    subject       TEXT    NOT NULL,
    display_name  TEXT    NOT NULL DEFAULT '',
    kind          TEXT    NOT NULL,
    source        TEXT    NOT NULL DEFAULT 'local',
    created_at_ms INTEGER NOT NULL,
    updated_at_ms INTEGER NOT NULL,
    deleted_at_ms INTEGER
, disabled_at_ms INTEGER, last_active_at_ms INTEGER NOT NULL DEFAULT 0, last_sign_in_at_ms INTEGER, namespace_id TEXT REFERENCES namespaces (id), break_glass INTEGER NOT NULL DEFAULT 0 CHECK (break_glass IN (0, 1)),
    name          TEXT,
    CONSTRAINT principals_name CHECK (CASE
        WHEN kind = 'service' AND namespace_id IS NOT NULL
            THEN name IS NOT NULL AND length(CAST(name AS BLOB)) BETWEEN 1 AND 128 AND length(name) = length(CAST(name AS BLOB))
                AND name GLOB '[A-Za-z0-9]*' AND name NOT GLOB '*[^A-Za-z0-9._@+-]*' AND subject = 'namespace-principal:' || id
        ELSE name IS NULL AND lower(substr(subject, 1, 20)) <> 'namespace-principal:'
    END)) STRICT;

CREATE TABLE principal_groups (
    id            TEXT    NOT NULL PRIMARY KEY,
    name          TEXT    NOT NULL,
    name_key      TEXT    NOT NULL,
    description   TEXT    NOT NULL DEFAULT '',
    source        TEXT    NOT NULL DEFAULT 'local',
    created_at_ms INTEGER NOT NULL,
    updated_at_ms INTEGER NOT NULL,
    deleted_at_ms INTEGER
, closed_to_identity_provider INTEGER NOT NULL DEFAULT 0, trusted_by TEXT NOT NULL DEFAULT '', trusted_at_ms INTEGER, CHECK ((trusted_at_ms IS NULL) = (trusted_by = ''))) STRICT;

CREATE TABLE group_members (
    group_id      TEXT    NOT NULL REFERENCES principal_groups (id),
    principal_id  TEXT    NOT NULL REFERENCES principals (id),
    added_at_ms   INTEGER NOT NULL,
    removed_at_ms INTEGER, source TEXT NOT NULL DEFAULT 'local', source_id TEXT NOT NULL DEFAULT '', state TEXT NOT NULL DEFAULT 'active', suspended_at_ms INTEGER NOT NULL DEFAULT 0, pinned INTEGER NOT NULL DEFAULT 0,
    PRIMARY KEY (group_id, principal_id, added_at_ms)
) STRICT;

CREATE TABLE group_mappings (
    source        TEXT    NOT NULL,
    source_id     TEXT    NOT NULL,
    claim_value   TEXT    NOT NULL,
    group_id      TEXT    NOT NULL REFERENCES principal_groups (id),
    created_by    TEXT    NOT NULL,
    created_at_ms INTEGER NOT NULL,
    PRIMARY KEY (source, source_id, claim_value, group_id)
) STRICT;

CREATE TABLE member_removal_alerts (
    source_kind    TEXT    NOT NULL CHECK (source_kind IN ('identity-provider', 'scim-token')),
    source_id      TEXT    NOT NULL CHECK (source_id <> ''),
    alerted_at_ms  INTEGER NOT NULL CHECK (alerted_at_ms > 0),
    PRIMARY KEY (source_kind, source_id)
) STRICT;

CREATE TABLE member_removals (
    id             TEXT    NOT NULL PRIMARY KEY,
    source_kind    TEXT    NOT NULL CHECK (source_kind IN ('identity-provider', 'scim-token')),
    source_id      TEXT    NOT NULL CHECK (source_id <> ''),
    group_id       TEXT    NOT NULL CHECK (group_id <> ''),
    removed        INTEGER NOT NULL CHECK (removed >= 1),
    members_before INTEGER NOT NULL,
    at_ms          INTEGER NOT NULL CHECK (at_ms > 0),
    CHECK (members_before >= removed)
) STRICT;

CREATE TABLE "audit_entries" (
    namespace    TEXT    NOT NULL,
    sequence     INTEGER NOT NULL,
    subject      TEXT    NOT NULL,
    idp_subject  TEXT    NOT NULL DEFAULT '',
    token_id     TEXT    NOT NULL DEFAULT '',
    action       TEXT    NOT NULL,
    object       TEXT    NOT NULL,
    version      TEXT    NOT NULL DEFAULT '',
    value_path   TEXT    NOT NULL DEFAULT '',
    at_ms          INTEGER NOT NULL,
    source_ip      TEXT    NOT NULL DEFAULT '',
    user_agent     TEXT    NOT NULL DEFAULT '',
    channel        TEXT    NOT NULL,
    agent_run      TEXT    NOT NULL DEFAULT '',
    agent_session  TEXT    NOT NULL DEFAULT '',
    args_digest    TEXT    NOT NULL DEFAULT '',
    break_glass    INTEGER NOT NULL DEFAULT 0,
    delegation_id  TEXT    NOT NULL DEFAULT '',
    secret_stage   TEXT    NOT NULL DEFAULT '',
    tool           TEXT    NOT NULL DEFAULT '',
    kind           TEXT    NOT NULL,
    outcome      TEXT    NOT NULL,
    request_id   TEXT    NOT NULL DEFAULT '',
    prev_hash    TEXT    NOT NULL DEFAULT '',
    hash         TEXT    NOT NULL,
    value_count  INTEGER, changes TEXT, object_id TEXT NOT NULL DEFAULT '', fence_version INTEGER NOT NULL DEFAULT 0, reason TEXT NOT NULL DEFAULT '', principal_kind TEXT NOT NULL DEFAULT '', job_id TEXT NOT NULL DEFAULT '',
    subject_name TEXT NOT NULL DEFAULT '', subject_namespace TEXT NOT NULL DEFAULT '',
    PRIMARY KEY (namespace, sequence)
) STRICT;

CREATE TABLE inventory_deleted (
    namespace      TEXT    NOT NULL REFERENCES namespaces (name),
    tool           TEXT    NOT NULL,
    unit_id        TEXT    NOT NULL,
    name           TEXT    NOT NULL,
    deleted_at_ms  INTEGER NOT NULL,
    purge_after_ms INTEGER NOT NULL,
    PRIMARY KEY (tool, unit_id)
) STRICT;

CREATE TABLE access_tokens (
    id              TEXT    NOT NULL PRIMARY KEY,
    ip_allowlist    TEXT    NOT NULL DEFAULT '',
    principal_id    TEXT    NOT NULL REFERENCES principals (id),
    name            TEXT    NOT NULL,
    kind            TEXT    NOT NULL,
    digest          TEXT    NOT NULL,
    created_at_ms   INTEGER NOT NULL,
    expires_at_ms   INTEGER NOT NULL,
    last_used_at_ms INTEGER,
    revoked_at_ms   INTEGER,
    replaced_by     TEXT,
    created_by      TEXT    NOT NULL DEFAULT '',
    maker_id        TEXT    NOT NULL DEFAULT ''
, disabled_at_ms INTEGER) STRICT;

CREATE TABLE roles (
    id            TEXT    NOT NULL PRIMARY KEY,
    name          TEXT    NOT NULL,
    name_key      TEXT    NOT NULL,
    description   TEXT    NOT NULL DEFAULT '',
    actions       TEXT    NOT NULL,
    created_at_ms INTEGER NOT NULL,
    updated_at_ms INTEGER NOT NULL,
    deleted_at_ms INTEGER
) STRICT;

CREATE TABLE grants (
    id            TEXT    NOT NULL PRIMARY KEY CHECK (
        length(CAST(id AS BLOB)) BETWEEN 5 AND 64 AND length(CAST(id AS BLOB)) = length(id)
        AND id GLOB 'grt-?*'
        AND id NOT GLOB '*[^A-Za-z0-9_.-]*'
    ),
    subject       TEXT    NOT NULL,
    subject_kind  TEXT    NOT NULL,
    subject_id    TEXT    NOT NULL,
    role          TEXT    NOT NULL,
    object        TEXT    NOT NULL,
    target        TEXT    NOT NULL,
    object_kind   TEXT    NOT NULL,
    namespace     TEXT    NOT NULL DEFAULT '',
    condition     TEXT,
    created_at_ms INTEGER NOT NULL,
    created_by    TEXT    NOT NULL DEFAULT '',
    revoked_at_ms INTEGER,
    revoked_by    TEXT    NOT NULL DEFAULT '',
    expires_at_ms INTEGER
) STRICT;

CREATE TABLE audit_sink_cursors (
    sink          TEXT    NOT NULL,
    namespace     TEXT    NOT NULL,
    sequence      INTEGER NOT NULL,
    updated_at_ms INTEGER NOT NULL,
    PRIMARY KEY (sink, namespace)
) STRICT;

CREATE TABLE agent_connection_current (
    ref           TEXT    NOT NULL PRIMARY KEY CHECK (ref = 'cur-1'),
    document      BLOB    NOT NULL,
    version       INTEGER NOT NULL,
    created_at_ms INTEGER NOT NULL,
    changed_at_ms INTEGER NOT NULL
) STRICT;

CREATE TABLE agent_connection_pending (
    probe_id      TEXT    NOT NULL PRIMARY KEY,
    document      BLOB    NOT NULL,
    version       INTEGER NOT NULL,
    created_at_ms INTEGER NOT NULL
) STRICT;

CREATE TABLE agent_egress_allowlist (
    id            INTEGER NOT NULL PRIMARY KEY CHECK (id = 1),
    updated_at_ms INTEGER NOT NULL
) STRICT;

CREATE TABLE agent_egress_allowlist_hosts (
    id    INTEGER NOT NULL PRIMARY KEY,
    host  TEXT    NOT NULL
) STRICT;

CREATE TABLE agent_egress_allowlist_rules (
    id    INTEGER NOT NULL PRIMARY KEY,
    cidr  TEXT    NOT NULL,
    port  INTEGER NOT NULL,
    http  INTEGER NOT NULL DEFAULT 0
) STRICT;

CREATE TABLE agent_hmac_key (
    ref        TEXT NOT NULL PRIMARY KEY CHECK (ref = 'agent-hmac-key'),
    ciphertext BLOB NOT NULL CHECK (length(ciphertext) > 0)
) STRICT;

-- Usage survives a restore that discards probe state.
CREATE TABLE agent_probe_usage (
    probe_id            TEXT NOT NULL,
    check_name          TEXT NOT NULL CHECK (check_name IN ('auth', 'tools', 'tool-result', 'reasoning', 'cache')),
    attempt             INTEGER NOT NULL CHECK (attempt = 1 OR (attempt = 2 AND check_name IN ('tools', 'cache'))),
    origin              TEXT NOT NULL CHECK (origin = 'probe'),
    model               TEXT NOT NULL CHECK (length(model) BETWEEN 1 AND 1024),
    provider_request_id TEXT NOT NULL CHECK (length(provider_request_id) <= 128),
    input_tokens        INTEGER NOT NULL CHECK (input_tokens BETWEEN 0 AND 329406144173384850),
    output_tokens       INTEGER NOT NULL CHECK (output_tokens BETWEEN 0 AND 329406144173384850),
    cache_read_tokens   INTEGER NOT NULL CHECK (cache_read_tokens BETWEEN 0 AND 329406144173384850),
    cache_write_tokens  INTEGER NOT NULL CHECK (cache_write_tokens BETWEEN 0 AND 329406144173384850),
    recorded_at_ms      INTEGER NOT NULL CHECK (recorded_at_ms > 0),
    PRIMARY KEY (probe_id, check_name, attempt)
) STRICT;

CREATE TABLE agent_probes (
    probe_id      TEXT NOT NULL PRIMARY KEY,
    started_at_ms INTEGER NOT NULL CHECK (started_at_ms > 0),
    document_hash TEXT NOT NULL CHECK (length(document_hash) IN (0, 64)),
    state         TEXT NOT NULL CHECK (state IN ('pending', 'canceled'))
) STRICT;

CREATE INDEX agent_probes_started ON agent_probes (started_at_ms);

CREATE TABLE agent_secret_items (
    ref           TEXT    NOT NULL PRIMARY KEY,
    name          TEXT    NOT NULL,
    ciphertext    BLOB    NOT NULL,
    created_at_ms INTEGER NOT NULL,
    changed_at_ms INTEGER NOT NULL,
    last_used_at_ms INTEGER NOT NULL DEFAULT 0
) STRICT;

CREATE TABLE agent_secret_refs (
    ref    TEXT    NOT NULL,
    secret TEXT    NOT NULL REFERENCES agent_secret_items (ref),
    PRIMARY KEY (ref, secret)
) STRICT;

CREATE TABLE access_token_policy (
    id                  INTEGER NOT NULL PRIMARY KEY CHECK (id = 1),
    max_lifetime_ms     INTEGER NOT NULL,
    inactivity_ms       INTEGER NOT NULL,
    disable_tokens      INTEGER NOT NULL,
    disable_accounts    INTEGER NOT NULL,
    disable_break_glass INTEGER NOT NULL,
    updated_at_ms       INTEGER NOT NULL
, exchange_lifetime_ms INTEGER NOT NULL DEFAULT 3600000) STRICT;

CREATE TABLE blob_delete_leases (
    holder        TEXT    NOT NULL PRIMARY KEY,
    expires_at_ms INTEGER NOT NULL
) STRICT;

CREATE TABLE blob_purges (
    tool          TEXT    NOT NULL,
    unit_id       TEXT    NOT NULL,
    purged_at_ms  INTEGER NOT NULL, namespace_id TEXT NOT NULL,
    PRIMARY KEY (tool, unit_id)
) STRICT;

-- change_holds has one row for each phase in which a step that changes resources
-- began. It has no foreign key: the row survives the job, its claims and a
-- restore that does not hold the unit.
CREATE TABLE change_holds (
    unit_id       TEXT    NOT NULL CHECK (unit_id <> ''),
    cause         TEXT    NOT NULL CHECK (cause IN ('end-not-confirmed')),
    job_id        TEXT    NOT NULL CHECK (job_id <> ''),
    phase         INTEGER NOT NULL CHECK (phase >= 0),
    namespace_id  TEXT    NOT NULL,
    tool          TEXT    NOT NULL,
    operation_id  TEXT    NOT NULL CHECK (operation_id <> ''),
    claim_token   INTEGER NOT NULL CHECK (claim_token >= 1),
    started_at_ms INTEGER NOT NULL,
    opened_at_ms  INTEGER,
    open_code     TEXT    NOT NULL DEFAULT '',
    ended_at_ms   INTEGER,
    end_kind      TEXT    NOT NULL DEFAULT '' CHECK (end_kind IN ('', 'confirmed', 'released')),
    ended_by      TEXT    NOT NULL DEFAULT '',
    end_reason    TEXT    NOT NULL DEFAULT '',
    state_stored  INTEGER NOT NULL DEFAULT 0 CHECK (state_stored IN (0, 1)),
    state_refused INTEGER NOT NULL DEFAULT 0 CHECK (state_refused IN (0, 1)),
    base_state_version_id TEXT NOT NULL DEFAULT '',
    accepted_outcome TEXT NOT NULL DEFAULT '' CHECK (accepted_outcome IN ('', 'succeeded', 'failed')),
    CHECK (accepted_outcome = '' OR opened_at_ms IS NOT NULL),
    PRIMARY KEY (unit_id, cause, job_id, phase),
    CHECK ((opened_at_ms IS NULL) = (open_code = '')),
    CHECK ((ended_at_ms IS NULL) = (end_kind = '')),
    CHECK (end_kind <> 'confirmed' OR (opened_at_ms IS NULL AND ended_by = '' AND end_reason = '')),
    CHECK (end_kind <> 'released' OR (opened_at_ms IS NOT NULL AND ended_by <> '' AND end_reason <> ''))
) STRICT;

CREATE INDEX change_holds_unopened ON change_holds (unit_id, cause, job_id, phase)
    WHERE ended_at_ms IS NULL AND opened_at_ms IS NULL;
CREATE INDEX change_holds_job ON change_holds (job_id);
CREATE INDEX change_holds_not_ended ON change_holds (unit_id) WHERE ended_at_ms IS NULL;

CREATE TABLE change_orders (
    id                TEXT    NOT NULL PRIMARY KEY,
    namespace_id      TEXT    NOT NULL REFERENCES namespaces (id),
    title             TEXT    NOT NULL,
    description       TEXT    NOT NULL,
    creator_id        TEXT    NOT NULL,
    creator_subject   TEXT    NOT NULL,
    creator_kind      TEXT    NOT NULL,
    state             TEXT    NOT NULL,
    version           INTEGER NOT NULL,
    revision          INTEGER NOT NULL,
    closed_by_id      TEXT    NOT NULL DEFAULT '',
    closed_by_subject TEXT    NOT NULL DEFAULT '',
    closed_by_kind    TEXT    NOT NULL DEFAULT '',
    close_reason      TEXT    NOT NULL DEFAULT '',
    closed_at_ms      INTEGER,
    created_at_ms     INTEGER NOT NULL,
    updated_at_ms     INTEGER NOT NULL,
    CHECK (state IN ('planning', 'plan-failed', 'in-review', 'approved', 'applying', 'partially-applied',
                     'applied', 'closed', 'expired')),
    CHECK (length(title) BETWEEN 1 AND 200),
    CHECK (length(CAST(description AS BLOB)) <= 16384),
    CHECK (version >= 1),
    CHECK (revision BETWEEN 1 AND 100),
    CHECK (closed_at_ms IS NULL OR length(trim(close_reason)) > 0)
) STRICT;

CREATE INDEX change_orders_namespace_state ON change_orders (namespace_id, state);

CREATE TABLE change_order_units (
    change_order_id TEXT    NOT NULL REFERENCES change_orders (id) ON DELETE CASCADE,
    revision        INTEGER NOT NULL,
    unit_id         TEXT    NOT NULL,
    tool            TEXT    NOT NULL,
    name            TEXT    NOT NULL,
    position        INTEGER NOT NULL,
    PRIMARY KEY (change_order_id, revision, unit_id)
) STRICT;

CREATE INDEX change_order_units_unit ON change_order_units (unit_id);

CREATE TABLE collections (
    id            TEXT    NOT NULL UNIQUE,
    namespace     TEXT    NOT NULL REFERENCES namespaces (name),
    name_key      TEXT    NOT NULL,
    name          TEXT    NOT NULL,
    created_at_ms INTEGER NOT NULL,
    PRIMARY KEY (namespace, name_key),
    UNIQUE (namespace, id)
) STRICT;

CREATE TABLE collection_defaults (
    collection_id          TEXT    NOT NULL PRIMARY KEY REFERENCES collections (id),
    apply_timing           TEXT    NOT NULL,
    forbid_timing_override INTEGER NOT NULL CHECK (forbid_timing_override IN (0, 1)),
    version                INTEGER NOT NULL CHECK (version >= 1),
    updated_at_ms          INTEGER NOT NULL
) STRICT;

CREATE TABLE collection_members (
    unit_id        TEXT    NOT NULL PRIMARY KEY,
    namespace      TEXT    NOT NULL,
    collection_key TEXT    NOT NULL,
    assigned_at_ms INTEGER NOT NULL,
    FOREIGN KEY (namespace, collection_key) REFERENCES collections (namespace, name_key)
) STRICT;

CREATE TABLE session_keys (
    id             TEXT    NOT NULL PRIMARY KEY,
    wrapper_id     TEXT    NOT NULL,
    ciphertext     BLOB    NOT NULL,
    created_at_ms  INTEGER NOT NULL,
    seals_from_ms  INTEGER NOT NULL,
    seals_until_ms INTEGER,
    retired_at_ms  INTEGER,
    CHECK (seals_from_ms >= created_at_ms)
) STRICT;

CREATE TABLE sessions (
    id              TEXT    NOT NULL PRIMARY KEY,
    principal_id    TEXT    NOT NULL REFERENCES principals (id),
    digest          TEXT    NOT NULL,
    provider        TEXT    NOT NULL,
    created_at_ms   INTEGER NOT NULL,
    last_seen_at_ms INTEGER NOT NULL,
    auth_time_ms    INTEGER NOT NULL,
    ended_at_ms     INTEGER,
    end_reason      TEXT    NOT NULL DEFAULT '',
    sign_in_reason  TEXT    NOT NULL DEFAULT '' CHECK (length(sign_in_reason) <= 500),
    source_ip       TEXT    NOT NULL DEFAULT '',
    user_agent      TEXT    NOT NULL DEFAULT ''
, generation INTEGER NOT NULL DEFAULT 0 CHECK (generation >= 0)) STRICT;

CREATE TABLE session_policy (
    id            INTEGER NOT NULL PRIMARY KEY CHECK (id = 1),
    idle_ms       INTEGER NOT NULL,
    max_length_ms INTEGER NOT NULL,
    updated_at_ms INTEGER NOT NULL
, token_freshness_ms INTEGER) STRICT;

CREATE TABLE audit_chain_state (
    id              INTEGER PRIMARY KEY CHECK (id = 1),
    state           TEXT    NOT NULL CHECK (state IN ('on', 'off')),
    changed_at_ms   INTEGER NOT NULL,
    changed_by      TEXT    NOT NULL,
    pending         INTEGER NOT NULL DEFAULT 0 CHECK (pending IN (0, 1)),
    -- entered_maintenance notes whether the chain entered maintenance mode itself.
    entered_maintenance INTEGER NOT NULL DEFAULT 0 CHECK (entered_maintenance IN (0, 1)),
    log_replaced    INTEGER NOT NULL DEFAULT 0 CHECK (log_replaced IN (0, 1)),
    migrating_at_ms INTEGER NOT NULL DEFAULT 0
) STRICT;

CREATE TABLE audit_sink_leases (
    sink          TEXT    NOT NULL PRIMARY KEY,
    holder        TEXT    NOT NULL,
    expires_at_ms INTEGER NOT NULL
) STRICT;

CREATE TABLE update_journal_refusals (
    stack_id     TEXT    NOT NULL,
    update_id    TEXT    NOT NULL,
    arrival      INTEGER NOT NULL,
    sequence_ids TEXT    NOT NULL,
    status       INTEGER NOT NULL,
    reason       TEXT    NOT NULL,
    PRIMARY KEY (stack_id, update_id, arrival),
    FOREIGN KEY (stack_id, update_id) REFERENCES updates (stack_id, id) ON DELETE CASCADE
) STRICT;

CREATE TABLE oidc_providers (
    provider_id   TEXT    NOT NULL PRIMARY KEY,
    issuer        TEXT    NOT NULL,
    created_at_ms INTEGER NOT NULL
) STRICT;

-- The outputs that a sharing rule names. A name is in one list of the rule only.
CREATE TABLE output_sharing_rule_outputs (
    namespace TEXT    NOT NULL,
    rule_id   TEXT    NOT NULL,
    name      TEXT    NOT NULL CHECK (length(CAST(name AS BLOB)) >= 1 AND length(CAST(name AS BLOB)) <= 256),
    secret    INTEGER NOT NULL CHECK (secret IN (0, 1)),
    PRIMARY KEY (namespace, rule_id, name),
    FOREIGN KEY (namespace, rule_id) REFERENCES output_sharing_rules (namespace, id) ON DELETE CASCADE
) STRICT;

CREATE TABLE output_sharing_rules (
    namespace          TEXT    NOT NULL REFERENCES namespaces (name),
    id                 TEXT    NOT NULL CHECK (length(id) >= 1 AND length(id) <= 64 AND id NOT GLOB '*[^a-z0-9_-]*'),
    producer_kind      TEXT    NOT NULL CHECK (producer_kind IN ('unit', 'collection', 'namespace')),
    producer_id        TEXT    NOT NULL DEFAULT '',
    consumer_kind      TEXT    NOT NULL,
    consumer_namespace TEXT    NOT NULL,
    consumer_id        TEXT    NOT NULL DEFAULT '',
    created_by         TEXT    NOT NULL CHECK (created_by <> ''),
    created_at_ms      INTEGER NOT NULL CHECK (created_at_ms >= 0),
    shares_each_plain  INTEGER NOT NULL CHECK (shares_each_plain IN (0, 1)),
    version            INTEGER NOT NULL CHECK (version >= 1),
    PRIMARY KEY (namespace, id),
    CHECK ((producer_kind = 'namespace') = (producer_id = '')),
    CHECK (consumer_namespace = namespace),
    CHECK (
        (consumer_kind = 'namespace' AND consumer_id = '')
        OR (consumer_kind IN ('unit', 'collection') AND consumer_id <> '')
    )
) STRICT;

-- The purge of a unit or a collection finds the rules that name its namespace and ID.
CREATE INDEX output_sharing_rules_consumer ON output_sharing_rules (consumer_namespace, consumer_id) WHERE consumer_id <> '';

CREATE UNIQUE INDEX output_sharing_rules_pair ON output_sharing_rules (
    namespace, producer_kind, producer_id, consumer_kind, consumer_namespace, consumer_id
);

CREATE TABLE installation_secret_keys (
    scope_id      TEXT    NOT NULL PRIMARY KEY,
    wrapper_id    TEXT    NOT NULL,
    ciphertext    BLOB    NOT NULL,
    created_at_ms INTEGER NOT NULL
) STRICT;

CREATE TABLE sign_in_providers (
    provider_id   TEXT    NOT NULL PRIMARY KEY,
    issuer        TEXT    NOT NULL,
    display_name  TEXT    NOT NULL,
    client_id     TEXT    NOT NULL,
    client_secret BLOB    NOT NULL,
    scopes        TEXT    NOT NULL,
    auto_create   INTEGER NOT NULL,
    enabled       INTEGER NOT NULL,
    created_at_ms INTEGER NOT NULL,
    updated_at_ms INTEGER NOT NULL,
    version       INTEGER NOT NULL
, mode TEXT NOT NULL DEFAULT 'oidc' CHECK (mode IN ('oidc', 'oauth', 'cas', 'header', 'ldap')), authorization_url TEXT NOT NULL DEFAULT '', token_url TEXT NOT NULL DEFAULT '', userinfo_url TEXT NOT NULL DEFAULT '', name_claim TEXT NOT NULL DEFAULT '', username_claim TEXT NOT NULL DEFAULT '', email_claim TEXT NOT NULL DEFAULT '', cas_server_url TEXT NOT NULL DEFAULT '', cas_subject_attribute TEXT NOT NULL DEFAULT '', header_preset TEXT NOT NULL DEFAULT '', header_name TEXT NOT NULL DEFAULT '', header_issuer TEXT NOT NULL DEFAULT '', header_audience TEXT NOT NULL DEFAULT '', header_key_url TEXT NOT NULL DEFAULT '', header_signer_arn TEXT NOT NULL DEFAULT '', header_client_id TEXT NOT NULL DEFAULT '', header_trusted_proxies TEXT NOT NULL DEFAULT '[]',
    directory_url TEXT NOT NULL DEFAULT '', directory_settings TEXT NOT NULL DEFAULT '',
    CONSTRAINT sign_in_providers_directory CHECK ((mode = 'ldap') = (directory_url <> '') AND (mode = 'ldap') = (directory_settings <> '')),
    CONSTRAINT sign_in_providers_reserved_id CHECK (provider_id NOT IN ('housekeeping', 'identity-provider', 'local', 'namespace-principal', 'scim-token', 'sign-in', 'system', 'token'))) STRICT;

CREATE TABLE durable_operations (
    id                  TEXT    NOT NULL PRIMARY KEY,
    start_key           TEXT    NOT NULL UNIQUE,
    kind                TEXT    NOT NULL,
    input               BLOB    NOT NULL,
    version             INTEGER NOT NULL,
    state               TEXT    NOT NULL
        CHECK (state IN ('pending', 'running', 'succeeded', 'failed', 'canceled')),
    attempt             INTEGER NOT NULL,
    expiries            INTEGER NOT NULL DEFAULT 0,
    living_expiries     INTEGER NOT NULL DEFAULT 0,
    deadline_releases   INTEGER NOT NULL DEFAULT 0,
    failures            INTEGER NOT NULL DEFAULT 0,
    last_error          TEXT    NOT NULL,
    claim_owner         TEXT,
    claim_token         INTEGER NOT NULL,
    claim_expires_at_ms INTEGER,
    cancel_requested    INTEGER NOT NULL,
    cancel_requested_at_ms INTEGER NOT NULL DEFAULT 0,
    not_before_ms       INTEGER NOT NULL,
    created_at_ms       INTEGER NOT NULL,
    updated_at_ms       INTEGER NOT NULL,
    -- The labels that a claim must hold, as a JSON object of strings.
    required_labels     TEXT    NOT NULL DEFAULT '{}'
        CHECK (json_valid(required_labels) AND json_type(required_labels) = 'object'),
    -- The owners that a claim refuses before avoid_until_ms, as a JSON array.
    avoid_owners        TEXT    NOT NULL DEFAULT '[]'
        CHECK (json_valid(avoid_owners) AND json_type(avoid_owners) = 'array'),
    avoid_until_ms      INTEGER NOT NULL DEFAULT 0
) STRICT;

-- The expired claims that durable_operations.expiries counts, so that a later
-- heartbeat of the owner can take one back.
CREATE TABLE durable_expiries (
    operation_id  TEXT    NOT NULL REFERENCES durable_operations (id) ON DELETE CASCADE,
    claim_token   INTEGER NOT NULL,
    owner         TEXT    NOT NULL,
    expired_at_ms INTEGER NOT NULL,
    PRIMARY KEY (operation_id, claim_token)
) STRICT;

CREATE TABLE durable_steps (
    operation_id TEXT    NOT NULL REFERENCES durable_operations (id) ON DELETE CASCADE,
    name         TEXT    NOT NULL,
    seq          INTEGER NOT NULL,
    result       BLOB    NOT NULL,
    done_at_ms   INTEGER NOT NULL,
    PRIMARY KEY (operation_id, name),
    UNIQUE (operation_id, seq)
) STRICT;

CREATE TABLE durable_schedules (
    name               TEXT    NOT NULL PRIMARY KEY,
    interval_ms        INTEGER NOT NULL CHECK (interval_ms > 0),
    next_run_at_ms     INTEGER NOT NULL,
    last_claimed_at_ms INTEGER
) STRICT;

CREATE TABLE "checkpoints" (
    stack_id       TEXT    NOT NULL REFERENCES stacks (id) ON DELETE CASCADE,
    update_id      TEXT    NOT NULL,
    lease_digest   BLOB    NOT NULL,
    schema_version INTEGER NOT NULL,
    sequence       INTEGER NOT NULL,
    digest         BLOB    NOT NULL,
    invalid        INTEGER NOT NULL,
    features_json  TEXT    NOT NULL,
    saved_at_ms    INTEGER NOT NULL,
    blob_key       TEXT    NOT NULL CHECK (blob_key <> ''),
    size           INTEGER,
    blob_size      INTEGER,
    blob_md5       BLOB,
    PRIMARY KEY (stack_id, update_id),
    FOREIGN KEY (stack_id) REFERENCES stacks (id) ON DELETE CASCADE,
    FOREIGN KEY (stack_id, update_id) REFERENCES updates (stack_id, id) ON DELETE CASCADE
) STRICT;

CREATE TABLE "checkpoint_supersedes" (
    blob_key         TEXT    NOT NULL PRIMARY KEY,
    stack_id         TEXT    NOT NULL REFERENCES stacks (id) ON DELETE CASCADE,
    update_id        TEXT    NOT NULL,
    size             INTEGER NOT NULL,
    superseded_at_ms INTEGER NOT NULL,
    FOREIGN KEY (stack_id) REFERENCES stacks (id) ON DELETE CASCADE,
    FOREIGN KEY (stack_id, update_id) REFERENCES updates (stack_id, id) ON DELETE CASCADE
) STRICT;

CREATE TABLE sign_in_failures (
    source TEXT NOT NULL,
    window_end_ms INTEGER NOT NULL,
    count INTEGER NOT NULL,
    PRIMARY KEY (source, window_end_ms)
) STRICT;

CREATE TABLE object_context (
    namespace_id           TEXT    NOT NULL REFERENCES namespaces (id),
    object_kind            TEXT    NOT NULL,
    object_id              TEXT    NOT NULL,
    tool                   TEXT    NOT NULL,
    resource_key           TEXT    NOT NULL,
    source                 TEXT    NOT NULL,
    fields                 TEXT    NOT NULL,
    warning                TEXT    NOT NULL,
    item_id                TEXT    NOT NULL,
    item_seq               INTEGER NOT NULL,
    resource_deleted_at_ms INTEGER,
    marks_seq              INTEGER NOT NULL,
    updated_at_ms          INTEGER NOT NULL,
    updated_by             TEXT    NOT NULL,
    PRIMARY KEY (namespace_id, object_kind, object_id, resource_key, source),
    CHECK (object_kind IN ('namespace', 'collection', 'unit', 'resource', 'blueprint')),
    CHECK (source IN ('api', 'output'))
) STRICT;

CREATE TABLE object_context_owners (
    namespace_id TEXT NOT NULL,
    owner        TEXT NOT NULL,
    object_kind  TEXT NOT NULL,
    object_id    TEXT NOT NULL,
    resource_key TEXT NOT NULL,
    source       TEXT NOT NULL,
    PRIMARY KEY (namespace_id, owner, object_kind, object_id, resource_key, source),
    FOREIGN KEY (namespace_id, object_kind, object_id, resource_key, source)
        REFERENCES object_context (namespace_id, object_kind, object_id, resource_key, source)
        ON DELETE CASCADE
) STRICT;

CREATE TABLE inventory_change_heads (
    namespace_id TEXT    NOT NULL PRIMARY KEY,
    last_seq     INTEGER NOT NULL
) STRICT;

CREATE TABLE inventory_changes (
    namespace_id   TEXT    NOT NULL,
    seq            INTEGER NOT NULL,
    at_ms          INTEGER NOT NULL,
    tool           TEXT    NOT NULL,
    unit_id        TEXT    NOT NULL,
    name           TEXT    NOT NULL,
    display_name   TEXT    NOT NULL,
    status         TEXT    NOT NULL,
    collection     TEXT    NOT NULL,
    kind           TEXT    NOT NULL,
    resource_count INTEGER,
    PRIMARY KEY (namespace_id, seq)
) STRICT;

CREATE TABLE temp_admins (
  principal_id TEXT PRIMARY KEY REFERENCES principals (id),
  subject TEXT NOT NULL,
  expires_at_ms BIGINT NOT NULL,
  created_at_ms BIGINT NOT NULL,
  created_by TEXT NOT NULL,
  reason TEXT NOT NULL,
  ended_at_ms BIGINT
, review_opened_at_ms BIGINT);

CREATE TABLE break_glass_reviews (
    id                      TEXT    NOT NULL PRIMARY KEY,
    use_kind                TEXT    NOT NULL,
    use_ref                 TEXT    NOT NULL,
    use_scope               TEXT    NOT NULL,
    use_object              TEXT    NOT NULL,
    use_subject             TEXT    NOT NULL,
    use_people              TEXT    NOT NULL,
    use_reason              TEXT    NOT NULL,
    use_at_ms               INTEGER NOT NULL,
    use_until_ms            INTEGER NOT NULL,
    state                   TEXT    NOT NULL,
    created_at_ms           INTEGER NOT NULL,
    due_at_ms               INTEGER NOT NULL,
    calendar                TEXT    NOT NULL,
    calendar_from_namespace TEXT    NOT NULL,
    calendar_from_group     TEXT    NOT NULL,
    step                    INTEGER NOT NULL,
    next_notice_at_ms       INTEGER NOT NULL,
    verdict_reviewer        TEXT    NOT NULL,
    verdict_note            TEXT    NOT NULL,
    verdict_auth            TEXT    NOT NULL,
    verdict_auth_at_ms      INTEGER NOT NULL,
    verdict_reviewed_at_ms  INTEGER NOT NULL,
    verdict_act_as          TEXT    NOT NULL,
    version                 INTEGER NOT NULL,
    CHECK (use_kind IN ('freeze-break', 'account-session', 'temp-admin')),
    CHECK (state IN ('pending', 'accepted', 'disputed'))
) STRICT;

CREATE TABLE gate_break_glass_passes (
    id             TEXT    NOT NULL PRIMARY KEY CHECK (length(id) = 24 AND id GLOB 'bgp-*' AND substr(id, 5) NOT GLOB '*[^a-z0-9]*'),
    namespace_id   TEXT    NOT NULL,
    holder         TEXT    NOT NULL,
    unit_id        TEXT    NOT NULL,
    operation_kind TEXT    NOT NULL,
    record_id      TEXT    NOT NULL,
    reason         TEXT    NOT NULL,
    issued_at_ms   INTEGER NOT NULL,
    expires_at_ms  INTEGER NOT NULL CHECK (expires_at_ms - issued_at_ms = 900000),
    used_at_ms     INTEGER NOT NULL DEFAULT 0,
    used_record_id TEXT    NOT NULL DEFAULT '',
    final_gates    INTEGER NOT NULL CHECK (final_gates IN (0, 1)),
    unanswered_gates INTEGER NOT NULL CHECK (unanswered_gates IN (0, 1)),
    CHECK ((used_at_ms = 0) = (used_record_id = ''))
) STRICT;

CREATE TABLE gate_records (
    id            TEXT    NOT NULL PRIMARY KEY,
    namespace_id  TEXT    NOT NULL,
    point         TEXT    NOT NULL,
    change_kind   TEXT    NOT NULL,
    change_id     TEXT    NOT NULL,
    at_ms         INTEGER NOT NULL,
    last_at_ms    INTEGER NOT NULL,
    count         INTEGER NOT NULL,
    refusal_key   TEXT    NOT NULL,
    body          TEXT    NOT NULL
) STRICT;

CREATE TABLE imports (
    namespace_id TEXT    NOT NULL,
    id           TEXT    NOT NULL,
    kind         TEXT    NOT NULL,
    address      TEXT    NOT NULL,
    selection    TEXT    NOT NULL,
    credential   TEXT    NOT NULL,
    profile      TEXT    NOT NULL,
    profile_path TEXT    NOT NULL,
    options      TEXT    NOT NULL,
    state        TEXT    NOT NULL,
    reason       TEXT    NOT NULL,
    created_by   TEXT    NOT NULL,
    created_at_ms INTEGER NOT NULL,
    plan         TEXT    NOT NULL,
    ended_at_ms  INTEGER NOT NULL,
    PRIMARY KEY (namespace_id, id),
    CHECK (state IN ('planning', 'planned', 'running', 'paused', 'holding', 'released', 'failed', 'canceled')),
    CHECK (credential IN ('profile', 'ephemeral', 'none'))
) STRICT;

CREATE TABLE imports_purged (
    namespace_id TEXT    NOT NULL,
    id           TEXT    NOT NULL,
    purged_at_ms INTEGER NOT NULL,
    PRIMARY KEY (namespace_id, id)
) STRICT;

CREATE TABLE import_units (
    namespace_id   TEXT    NOT NULL,
    import_id      TEXT    NOT NULL,
    id             TEXT    NOT NULL,
    position       INTEGER NOT NULL,
    source_tool    TEXT    NOT NULL,
    source_name    TEXT    NOT NULL,
    target_name    TEXT    NOT NULL,
    target_tool    TEXT    NOT NULL,
    target_unit_id TEXT    NOT NULL,
    state          TEXT    NOT NULL,
    error_code     TEXT    NOT NULL,
    versions       INTEGER NOT NULL,
    committed      INTEGER NOT NULL,
    bytes          INTEGER NOT NULL,
    encryption     TEXT    NOT NULL,
    findings       TEXT    NOT NULL,
    PRIMARY KEY (namespace_id, import_id, id),
    FOREIGN KEY (namespace_id, import_id) REFERENCES imports (namespace_id, id),
    CHECK (state IN ('planned', 'skipped', 'running', 'paused', 'imported', 'failed', 'canceled'))
) STRICT;

CREATE TABLE import_ledger (
    namespace_id   TEXT    NOT NULL,
    import_id      TEXT    NOT NULL,
    import_unit_id TEXT    NOT NULL,
    version        TEXT    NOT NULL,
    source_sha256  TEXT    NOT NULL,
    stored_sha256  TEXT    NOT NULL,
    item_tool      TEXT    NOT NULL,
    item_unit_id   TEXT    NOT NULL,
    item_kind      TEXT    NOT NULL,
    item_id        TEXT    NOT NULL,
    committed_at_ms INTEGER NOT NULL,
    PRIMARY KEY (namespace_id, import_id, import_unit_id, version)
) STRICT;

CREATE TABLE inventory_labels (
    namespace   TEXT NOT NULL REFERENCES namespaces (name),
    unit_id     TEXT NOT NULL,
    label_key   TEXT NOT NULL,
    label_value TEXT NOT NULL,
    PRIMARY KEY (unit_id, label_key)
) STRICT;

CREATE TABLE profiles (
    namespace_id  TEXT    NOT NULL,
    id            TEXT    NOT NULL,
    name          TEXT    NOT NULL,
    latest        INTEGER NOT NULL,
    created_by    TEXT    NOT NULL,
    created_at_ms INTEGER NOT NULL,
    updated_at_ms INTEGER NOT NULL,
    deleted_at_ms INTEGER NOT NULL,
    purge_after_ms INTEGER NOT NULL,
    deletion_protection INTEGER NOT NULL,
    PRIMARY KEY (namespace_id, id),
    CHECK (latest >= 1),
    CHECK (deletion_protection IN (0, 1)),
    CHECK ((deleted_at_ms = 0 AND purge_after_ms = 0) OR (deleted_at_ms <> 0 AND purge_after_ms > deleted_at_ms))
) STRICT;

CREATE TABLE profile_attachments (
    namespace_id  TEXT    NOT NULL,
    id            TEXT    NOT NULL,
    profile_id    TEXT    NOT NULL,
    object_kind   TEXT    NOT NULL,
    object_id     TEXT    NOT NULL,
    tag           TEXT    NOT NULL,
    position      INTEGER NOT NULL,
    authority_id  TEXT    NOT NULL,
    created_by    TEXT    NOT NULL,
    created_at_ms INTEGER NOT NULL,
    version       INTEGER NOT NULL,
    PRIMARY KEY (namespace_id, id),
    UNIQUE (namespace_id, object_kind, object_id, position),
    UNIQUE (namespace_id, object_kind, object_id, profile_id),
    FOREIGN KEY (namespace_id, profile_id) REFERENCES profiles (namespace_id, id),
    -- length and GLOB stop at a NUL, so instr looks for one.
    CHECK (id GLOB 'pat-?*' AND id NOT GLOB '*[^a-z0-9-]*' AND length(id) <= 67 AND instr(id, char(0)) = 0),
    CHECK ((object_kind = 'namespace' AND object_id = '')
        OR (object_kind IN ('collection', 'unit') AND object_id <> '')),
    CHECK (length(tag) BETWEEN 1 AND 63),
    CHECK (position BETWEEN 1 AND 100),
    CHECK (authority_id <> '' AND created_by <> ''),
    CHECK (version >= 1)
) STRICT;

CREATE TABLE profile_labels (
    namespace_id TEXT NOT NULL,
    profile_id   TEXT NOT NULL,
    label_key    TEXT NOT NULL,
    label_value  TEXT NOT NULL,
    PRIMARY KEY (namespace_id, profile_id, label_key),
    FOREIGN KEY (namespace_id, profile_id) REFERENCES profiles (namespace_id, id),
    CHECK (length(label_key) BETWEEN 1 AND 128 AND length(label_value) <= 256)
) STRICT;

CREATE TABLE profile_open_sessions (
    namespace_id    TEXT    NOT NULL REFERENCES namespaces (id),
    id              TEXT    NOT NULL CHECK (substr(id, 1, 4) = 'pos-' AND length(id) > 4),
    root_profile_id TEXT    NOT NULL,
    owner_kind      TEXT    NOT NULL CHECK (owner_kind = 'principal'),
    owner_id        TEXT    NOT NULL CHECK (owner_id <> ''),
    consumer        TEXT    NOT NULL CHECK (consumer IN ('api', 'console', 'pulumi')),
    paths           TEXT    NOT NULL CHECK (json_valid(paths) AND json_type(paths) = 'array'),
    sealed          BLOB    NOT NULL CHECK (length(sealed) > 0),
    created_at_ms   INTEGER NOT NULL,
    expires_at_ms   INTEGER NOT NULL,
    PRIMARY KEY (namespace_id, id),
    FOREIGN KEY (namespace_id, root_profile_id) REFERENCES profiles (namespace_id, id),
    CHECK (expires_at_ms > created_at_ms)
) STRICT;

CREATE TABLE profile_references (
    namespace_id TEXT    NOT NULL,
    profile_id   TEXT    NOT NULL,
    number       INTEGER NOT NULL,
    target_id    TEXT    NOT NULL,
    PRIMARY KEY (namespace_id, profile_id, number, target_id),
    FOREIGN KEY (namespace_id, profile_id, number) REFERENCES profile_revisions (namespace_id, profile_id, number),
    FOREIGN KEY (namespace_id, target_id) REFERENCES profiles (namespace_id, id),
    CHECK (target_id <> profile_id)
) STRICT;

CREATE TABLE profile_retractions (
    namespace_id    TEXT    NOT NULL,
    profile_id      TEXT    NOT NULL,
    number          INTEGER NOT NULL,
    replacement     INTEGER,
    reason          TEXT    NOT NULL,
    retracted_by    TEXT    NOT NULL,
    retracted_at_ms INTEGER NOT NULL,
    PRIMARY KEY (namespace_id, profile_id, number),
    FOREIGN KEY (namespace_id, profile_id, number) REFERENCES profile_revisions (namespace_id, profile_id, number),
    FOREIGN KEY (namespace_id, profile_id, replacement)
        REFERENCES profile_revisions (namespace_id, profile_id, number),
    CHECK (replacement <> number AND reason <> '' AND retracted_by <> '')
) STRICT;

CREATE TABLE profile_revision_units (
    namespace_id TEXT    NOT NULL,
    profile_id   TEXT    NOT NULL,
    number       INTEGER NOT NULL,
    block        TEXT    NOT NULL,
    unit_key     TEXT    NOT NULL,
    tool         TEXT    NOT NULL,
    unit_id      TEXT    NOT NULL,
    unit_name    TEXT    NOT NULL,
    PRIMARY KEY (namespace_id, profile_id, number, block, unit_key),
    FOREIGN KEY (namespace_id, profile_id, number) REFERENCES profile_revisions (namespace_id, profile_id, number),
    CHECK (block <> '' AND unit_key <> '' AND tool <> '' AND unit_id <> '' AND unit_name <> '')
) STRICT;

CREATE TABLE profile_revisions (
    namespace_id  TEXT    NOT NULL,
    profile_id    TEXT    NOT NULL,
    number        INTEGER NOT NULL,
    document      TEXT    NOT NULL,
    document_sha256 TEXT  NOT NULL,
    author        TEXT    NOT NULL,
    created_at_ms INTEGER NOT NULL,
    reason        TEXT    NOT NULL,
    PRIMARY KEY (namespace_id, profile_id, number),
    FOREIGN KEY (namespace_id, profile_id) REFERENCES profiles (namespace_id, id),
    CHECK (number >= 1)
) STRICT;

CREATE TABLE profile_tags (
    namespace_id  TEXT    NOT NULL,
    profile_id    TEXT    NOT NULL,
    name          TEXT    NOT NULL,
    number        INTEGER NOT NULL,
    updated_by    TEXT    NOT NULL,
    updated_at_ms INTEGER NOT NULL,
    PRIMARY KEY (namespace_id, profile_id, name),
    FOREIGN KEY (namespace_id, profile_id, number) REFERENCES profile_revisions (namespace_id, profile_id, number),
    CHECK (name <> 'latest' AND length(name) BETWEEN 1 AND 63),
    CHECK (updated_by <> '')
) STRICT;

CREATE TABLE proxy_rule_sets (
    namespace_id  TEXT    NOT NULL REFERENCES namespaces (id),
    scope_kind    TEXT    NOT NULL,
    unit_id       TEXT    NOT NULL,
    document      TEXT    NOT NULL,
    digest        TEXT    NOT NULL,
    version       INTEGER NOT NULL,
    updated_at_ms INTEGER NOT NULL,
    PRIMARY KEY (namespace_id, scope_kind, unit_id),
    CHECK (scope_kind IN ('namespace', 'unit')),
    CHECK ((scope_kind = 'namespace' AND unit_id = '') OR (scope_kind = 'unit' AND unit_id <> '')),
    CHECK (version >= 1)
) STRICT;

CREATE TABLE runner_pools (
    id             TEXT    NOT NULL PRIMARY KEY,
    namespace_id   TEXT    NOT NULL REFERENCES namespaces (id),
    name           TEXT    NOT NULL,
    purpose        TEXT    NOT NULL,
    lease_ms       INTEGER NOT NULL,
    concurrency    INTEGER NOT NULL,
    isolation      TEXT    NOT NULL,
    git_mode       TEXT    NOT NULL,
    git_helper     TEXT    NOT NULL,
    pod_check      TEXT    NOT NULL DEFAULT 'designed',
    created_at_ms  INTEGER NOT NULL,
    updated_at_ms  INTEGER NOT NULL,
    UNIQUE (namespace_id, name),
    CHECK (purpose IN ('jobs', 'sweeps')),
    CHECK (pod_check IN ('designed', 'strict'))
) STRICT;

CREATE TABLE runner_pool_proxy_settings (
    pool_id        TEXT    NOT NULL PRIMARY KEY REFERENCES runner_pools (id),
    allowed_ranges TEXT    NOT NULL,
    upstream_url   TEXT    NOT NULL,
    credential     BLOB    NOT NULL,
    version        INTEGER NOT NULL CHECK (version >= 1),
    updated_by     TEXT    NOT NULL,
    updated_at_ms  INTEGER NOT NULL
) STRICT;

CREATE TABLE runner_join_tokens (
    id            TEXT    NOT NULL PRIMARY KEY,
    namespace_id  TEXT    NOT NULL REFERENCES namespaces (id),
    pool_id       TEXT    NOT NULL REFERENCES runner_pools (id),
    sha256        TEXT    NOT NULL UNIQUE,
    created_by    TEXT    NOT NULL,
    created_at_ms INTEGER NOT NULL,
    expires_at_ms INTEGER NOT NULL,
    used_at_ms    INTEGER NOT NULL,
    used_by       TEXT    NOT NULL,
    revoked_at_ms INTEGER NOT NULL
) STRICT;

CREATE TABLE runners (
    id                     TEXT    NOT NULL PRIMARY KEY,
    namespace_id           TEXT    NOT NULL REFERENCES namespaces (id),
    pool_id                TEXT    NOT NULL REFERENCES runner_pools (id),
    name                   TEXT    NOT NULL,
    kind                   TEXT    NOT NULL,
    isolation              TEXT    NOT NULL,
    labels                 TEXT    NOT NULL,
    release                TEXT    NOT NULL,
    key_public             BLOB    NOT NULL,
    key_created_at_ms      INTEGER NOT NULL,
    previous_key_public    BLOB    NOT NULL,
    previous_key_created_at_ms INTEGER NOT NULL,
    rotated_at_ms          INTEGER NOT NULL,
    joined_with            TEXT    NOT NULL,
    draining               INTEGER NOT NULL,
    retired_at_ms          INTEGER NOT NULL,
    last_seen_at_ms        INTEGER NOT NULL,
    joined_at_ms           INTEGER NOT NULL,
    CHECK (kind IN ('kubernetes', 'machine'))
) STRICT;

CREATE TABLE runner_claims (
    operation_id  TEXT    NOT NULL,
    token         INTEGER NOT NULL,
    claimed_at_ms INTEGER NOT NULL,
    job_id        TEXT    NOT NULL DEFAULT '',
    phase         INTEGER NOT NULL DEFAULT 0,
    PRIMARY KEY (operation_id, token)
) STRICT;

CREATE TABLE runner_handoff_tokens (
    sha256        TEXT    NOT NULL PRIMARY KEY,
    operation_id  TEXT    NOT NULL,
    token         INTEGER NOT NULL,
    runner_id     TEXT    NOT NULL,
    kind          TEXT    NOT NULL CHECK (kind IN ('launcher', 'proxy')),
    issued_at_ms  INTEGER NOT NULL,
    expires_at_ms INTEGER NOT NULL,
    used_at_ms    INTEGER NOT NULL,
    UNIQUE (operation_id, token, kind)
) STRICT;

CREATE TABLE runner_sessions (
    id                TEXT    NOT NULL PRIMARY KEY,
    operation_id      TEXT    NOT NULL,
    token             INTEGER NOT NULL,
    runner_id         TEXT    NOT NULL,
    kind              TEXT    NOT NULL CHECK (kind IN ('launcher', 'proxy')),
    key_public        BLOB    NOT NULL,
    key_created_at_ms INTEGER NOT NULL,
    created_at_ms     INTEGER NOT NULL,
    step_uid          INTEGER,
    step_gid          INTEGER,
    UNIQUE (operation_id, token, kind),
    -- Both are null, or both are a user and a group of a launcher session:
    -- not 0, and not 4294967295.
    CHECK ((step_uid IS NULL AND step_gid IS NULL)
        OR (kind = 'launcher' AND step_uid BETWEEN 1 AND 4294967294 AND step_gid BETWEEN 1 AND 4294967294))
) STRICT;

CREATE TABLE runner_nonces (
    subject       TEXT    NOT NULL,
    nonce         TEXT    NOT NULL,
    expires_at_ms INTEGER NOT NULL,
    PRIMARY KEY (subject, nonce)
) STRICT;

CREATE TABLE workspace_blame_cursors (
    workspace_id TEXT    NOT NULL PRIMARY KEY REFERENCES workspaces (id),
    ordinal      INTEGER NOT NULL CHECK (ordinal >= 1)
) STRICT;

CREATE TABLE workspace_blame_items (
    workspace_id     TEXT    NOT NULL REFERENCES workspaces (id),
    state_version_id TEXT    NOT NULL,
    ordinal          INTEGER NOT NULL CHECK (ordinal >= 1),
    opaque           INTEGER NOT NULL CHECK (opaque IN (0, 1)),
    lineage_changed  INTEGER NOT NULL CHECK (lineage_changed IN (0, 1)),
    resource_count   INTEGER NOT NULL CHECK (resource_count >= 0),
    PRIMARY KEY (workspace_id, state_version_id),
    UNIQUE (workspace_id, ordinal)
) STRICT;

CREATE TABLE workspace_claim_touches (
    workspace_id TEXT    NOT NULL REFERENCES workspaces (id),
    seq          INTEGER NOT NULL CHECK (seq >= 1),
    version_id   TEXT    NOT NULL CHECK (version_id <> ''),
    addresses    TEXT    NOT NULL,
    finalized_at_ms INTEGER NOT NULL CHECK (finalized_at_ms > 0),
    all_addresses INTEGER NOT NULL CHECK (all_addresses IN (0, 1)),
    PRIMARY KEY (workspace_id, seq)
) STRICT;

CREATE TABLE workspace_claim_waits (
    workspace_id TEXT NOT NULL REFERENCES workspaces (id),
    seq INTEGER NOT NULL CHECK (seq >= 1),
    namespace_id TEXT NOT NULL CHECK (namespace_id <> ''),
    job_id TEXT NOT NULL CHECK (job_id <> ''),
    claim_id TEXT NOT NULL,
    plan_id TEXT NOT NULL,
    holder_id TEXT NOT NULL,
    principal TEXT NOT NULL CHECK (principal <> ''),
    trigger_name TEXT NOT NULL,
    strict_case TEXT NOT NULL,
    holder_case TEXT NOT NULL,
    successor_id TEXT NOT NULL,
    PRIMARY KEY (workspace_id, seq),
    UNIQUE (workspace_id, job_id)
) STRICT;

CREATE UNIQUE INDEX workspace_claim_waits_successor ON workspace_claim_waits (workspace_id, successor_id)
    WHERE successor_id <> '';

CREATE TABLE workspace_claims (
    id            TEXT    NOT NULL PRIMARY KEY CHECK (id <> ''),
    workspace_id  TEXT    NOT NULL REFERENCES workspaces (id),
    seq           INTEGER NOT NULL CHECK (seq >= 1),
    base          TEXT    NOT NULL,
    addresses     TEXT    NOT NULL,
    principal     TEXT    NOT NULL CHECK (principal <> ''),
    job_id        TEXT    NOT NULL DEFAULT '',
    trigger_name  TEXT    NOT NULL DEFAULT '',
    state         TEXT    NOT NULL CHECK (state IN ('accepted', 'ended', 'refused')),
    started_at_ms INTEGER NOT NULL,
    ended_at_ms   INTEGER NOT NULL DEFAULT 0,
    lease_ends_at_ms INTEGER NOT NULL DEFAULT 0 CHECK (lease_ends_at_ms >= 0),
    renewed_at_ms INTEGER NOT NULL DEFAULT 0 CHECK (renewed_at_ms >= 0),
    blocker_id    TEXT    NOT NULL DEFAULT '',
    overlap_address TEXT  NOT NULL DEFAULT '',
    last_client_serial INTEGER NOT NULL DEFAULT -1 CHECK (last_client_serial >= -1),
    strict_case   TEXT    NOT NULL DEFAULT ''
        CHECK (strict_case IN ('', 'data-source', 'data-source-unproven', 'whole-workspace')),
    refusal_case  TEXT    NOT NULL DEFAULT ''
        CHECK (refusal_case IN ('', 'data-source', 'data-source-unproven', 'whole-workspace')),
    plan_id       TEXT    NOT NULL DEFAULT '',
    no_state      INTEGER NOT NULL DEFAULT 0 CHECK (no_state IN (0, 1)),
    CHECK ((base = '') = (no_state = 1)),
    CHECK (no_state = 0 OR strict_case = 'whole-workspace'),
    CHECK ((addresses = '[]') = (strict_case = 'whole-workspace')),
    CHECK ((job_id = '') = (lease_ends_at_ms > 0)),
    CHECK ((state = 'refused') = (blocker_id <> '')),
    CHECK ((blocker_id = '') = (overlap_address = '' AND refusal_case = '')),
    CHECK (overlap_address = '' OR refusal_case = ''),
    CHECK (job_id <> '' OR (strict_case = '' AND plan_id = '')),
    CHECK (job_id = '' OR plan_id <> '' OR strict_case IN ('data-source-unproven', 'whole-workspace')),
    CHECK (state <> 'refused' OR job_id <> ''),
    UNIQUE (workspace_id, seq)
) STRICT;

CREATE INDEX workspace_claims_job ON workspace_claims (job_id) WHERE state = 'accepted';

CREATE INDEX workspace_claims_lease ON workspace_claims (lease_ends_at_ms) WHERE state = 'accepted' AND lease_ends_at_ms > 0;

CREATE TABLE configuration_versions (
    id                   TEXT    NOT NULL PRIMARY KEY CHECK (id <> ''),
    workspace_id         TEXT    NOT NULL REFERENCES workspaces (id),
    created_by           TEXT    NOT NULL CHECK (created_by <> ''),
    created_at_ms        INTEGER NOT NULL,
    speculative          INTEGER NOT NULL CHECK (speculative IN (0, 1)),
    state                TEXT    NOT NULL CHECK (state IN ('pending', 'uploaded', 'errored')),
    upload_digest        BLOB    NOT NULL CHECK (length(upload_digest) = 32),
    -- 0 after a restore, which ends each upload capability of the backup.
    upload_expires_at_ms INTEGER NOT NULL,
    uploaded_at_ms       INTEGER NOT NULL DEFAULT 0,
    -- The HMAC of the hash of the body. Its key is the upload token.
    body_mac             BLOB    NOT NULL DEFAULT x'' CHECK (length(body_mac) IN (0, 32)),
    file_set             TEXT    NOT NULL DEFAULT '',
    reason               TEXT    NOT NULL DEFAULT '',
    CHECK (upload_expires_at_ms = 0 OR upload_expires_at_ms - created_at_ms BETWEEN 1 AND 900000),
    CHECK ((state = 'pending') = (length(body_mac) = 0)),
    CHECK ((state = 'uploaded') = (file_set <> '')),
    CHECK ((state = 'errored') = (reason <> '')),
    UNIQUE (id, workspace_id)
) STRICT;

CREATE INDEX configuration_versions_workspace ON configuration_versions (workspace_id, state);

CREATE TABLE remote_runs (
    id                       TEXT    NOT NULL PRIMARY KEY CHECK (id <> ''),
    workspace_id             TEXT    NOT NULL REFERENCES workspaces (id),
    configuration_version_id TEXT    NOT NULL,
    created_by               TEXT    NOT NULL CHECK (created_by <> ''),
    created_at_ms            INTEGER NOT NULL,
    message                  TEXT    NOT NULL,
    end_state                TEXT    NOT NULL DEFAULT '' CHECK (end_state IN ('', 'errored', 'canceled')),
    reason                   TEXT    NOT NULL DEFAULT '',
    ended_at_ms              INTEGER NOT NULL DEFAULT 0,
    CHECK ((end_state = '') = (reason = '')),
    CHECK ((end_state = '') = (ended_at_ms = 0)),
    FOREIGN KEY (configuration_version_id, workspace_id) REFERENCES configuration_versions (id, workspace_id)
) STRICT;

CREATE INDEX remote_runs_workspace ON remote_runs (workspace_id, created_at_ms DESC, id DESC);

CREATE TABLE workspace_resource_changes (
    workspace_id     TEXT    NOT NULL,
    state_version_id TEXT    NOT NULL,
    address          TEXT    NOT NULL,
    ordinal          INTEGER NOT NULL,
    kind             TEXT    NOT NULL CHECK (kind IN ('created', 'updated', 'replaced', 'deleted')),
    at_ms            INTEGER NOT NULL,
    by_subject       TEXT    NOT NULL,
    by_token_id      TEXT    NOT NULL,
    by_job_id        TEXT    NOT NULL,
    changed_paths    INTEGER NOT NULL CHECK (changed_paths >= 0),
    restored         INTEGER NOT NULL CHECK (restored IN (0, 1)),
    forced           INTEGER NOT NULL CHECK (forced IN (0, 1)),
    lineage_changed  INTEGER NOT NULL CHECK (lineage_changed IN (0, 1)),
    PRIMARY KEY (workspace_id, state_version_id, address),
    FOREIGN KEY (workspace_id, state_version_id) REFERENCES workspace_blame_items (workspace_id, state_version_id)
) STRICT;

CREATE TABLE idempotency_records (
    principal     TEXT    NOT NULL,
    method        TEXT    NOT NULL,
    path          TEXT    NOT NULL,
    idem_key      TEXT    NOT NULL,
    fingerprint   BLOB    NOT NULL,
    token         TEXT    NOT NULL,
    status        INTEGER NOT NULL,
    headers       TEXT    NOT NULL,
    body          BLOB    NOT NULL,
    created_at_ms INTEGER NOT NULL,
    PRIMARY KEY (principal, method, path, idem_key),
    CHECK (status = 0 OR status BETWEEN 200 AND 499)
) STRICT;

CREATE TABLE idempotency_server_key (
    id          INTEGER NOT NULL PRIMARY KEY,
    wrapped_key BLOB    NOT NULL,
    wrapper_id  TEXT    NOT NULL,
    CHECK (id = 1)
) STRICT;

CREATE TABLE durable_heartbeats (
    owner TEXT    NOT NULL PRIMARY KEY,
    at_ms INTEGER NOT NULL
, lease_ms INTEGER NOT NULL DEFAULT 0) STRICT;

CREATE TABLE "manual_locks" (
    kind      TEXT    NOT NULL CHECK (kind IN ('unit', 'collection', 'namespace')),
    object_id TEXT    NOT NULL,
    namespace TEXT    NOT NULL REFERENCES namespaces (name),
    holder    TEXT    NOT NULL CHECK (holder <> ''),
    reason    TEXT    NOT NULL CHECK (reason <> '' AND length(reason) <= 500),
    since_ms  INTEGER NOT NULL,
    PRIMARY KEY (kind, object_id)
) STRICT;

CREATE TABLE audit_chain_check (
    id            INTEGER NOT NULL PRIMARY KEY,
    checked_at_ms INTEGER NOT NULL,
    invalid       INTEGER NOT NULL,
    CHECK (id = 1),
    CHECK (invalid >= 0)
) STRICT;

CREATE TABLE audit_chain_mark (
    scope        TEXT    NOT NULL PRIMARY KEY,
    epoch        INTEGER NOT NULL,
    sequence     INTEGER NOT NULL,
    marked_at_ms INTEGER NOT NULL,
    CHECK (scope <> ''),
    CHECK (epoch >= 0),
    CHECK (sequence >= 0)
) STRICT;

CREATE TABLE jobs (
    id                TEXT    NOT NULL PRIMARY KEY,
    namespace_id      TEXT    NOT NULL REFERENCES namespaces (id),
    unit_id           TEXT    NOT NULL,
    seq               INTEGER NOT NULL,
    state             TEXT    NOT NULL,
    wait              TEXT    NOT NULL,
    current_phase     INTEGER NOT NULL,
    current_changes   INTEGER NOT NULL CHECK (current_changes IN (0, 1)),
    current_operation TEXT    NOT NULL,
    idempotency_key   TEXT    NOT NULL,
    version           INTEGER NOT NULL,
    body              TEXT    NOT NULL,
    created_at_ms     INTEGER NOT NULL,
    updated_at_ms     INTEGER NOT NULL
, state_changed_at_ms INTEGER NOT NULL DEFAULT 0) STRICT;

-- The place of the walk of the job artifact sweep: the ID of the last job that
-- the walk of a run read. The table has at most one row. A backup leaves it out
-- and a restore empties it, so the next walk starts at the newest job.
CREATE TABLE job_artifact_sweep_cursor (
    id            INTEGER NOT NULL PRIMARY KEY CHECK (id = 1),
    after_job_id  TEXT    NOT NULL,
    updated_at_ms INTEGER NOT NULL
) STRICT;

CREATE TABLE job_freezes (
    id            TEXT    NOT NULL PRIMARY KEY,
    namespace_id  TEXT    NOT NULL REFERENCES namespaces (id),
    reason        TEXT    NOT NULL,
    starts_at_ms  INTEGER NOT NULL,
    ends_at_ms    INTEGER NOT NULL,
    created_by    TEXT    NOT NULL,
    ended_by      TEXT    NOT NULL
) STRICT;

CREATE TABLE unit_state (
    unit_id          TEXT    NOT NULL PRIMARY KEY,
    namespace_id     TEXT    NOT NULL REFERENCES namespaces (id),
    version_id       TEXT    NOT NULL DEFAULT '',
    restored_version_id TEXT NOT NULL DEFAULT '',
    final_version_id TEXT    NOT NULL DEFAULT '',
    final_commit     TEXT    NOT NULL DEFAULT '',
    final_job        TEXT    NOT NULL DEFAULT '',
    final_at_ms      INTEGER NOT NULL DEFAULT 0
) STRICT;

CREATE TABLE saved_views (
    id            TEXT    NOT NULL PRIMARY KEY,
    namespace_id  TEXT    NOT NULL REFERENCES namespaces (id),
    owner         TEXT    NOT NULL,
    name          TEXT    NOT NULL,
    query_json    TEXT    NOT NULL,
    created_at_ms INTEGER NOT NULL
) STRICT;

CREATE TABLE person_preferences (
    principal_id  TEXT    NOT NULL PRIMARY KEY REFERENCES principals (id),
    document      TEXT    NOT NULL CHECK (json_valid(document) AND json_type(document) = 'object' AND length(document) <= 4096),
    updated_at_ms INTEGER NOT NULL
) STRICT;

-- The holds on the content blobs of the registry. A publish holds the blobs that
-- its release names, and a delete of the registry sweep holds the blob that it
-- deletes. A live hold of one kind refuses the other. A backup leaves the table
-- out and a restore empties it: a publish from before the restore then fails.
CREATE TABLE registry_blob_holds (
    namespace_id  TEXT    NOT NULL REFERENCES namespaces (id),
    sha256        TEXT    NOT NULL,
    holder        TEXT    NOT NULL,
    purpose       TEXT    NOT NULL CHECK (purpose IN ('publish', 'delete')),
    expires_at_ms INTEGER NOT NULL,
    PRIMARY KEY (namespace_id, sha256, holder)
) STRICT;

CREATE TABLE registry_releases (
    namespace_id     TEXT    NOT NULL REFERENCES namespaces (id),
    kind             TEXT    NOT NULL,
    name             TEXT    NOT NULL,
    system           TEXT    NOT NULL,
    version          TEXT    NOT NULL,
    sums_file        TEXT    NOT NULL,
    sums_sha256      TEXT    NOT NULL,
    signature_file   TEXT    NOT NULL,
    signature_sha256 TEXT    NOT NULL,
    key_fingerprint  TEXT    NOT NULL,
    protocols        TEXT    NOT NULL,
    published_by     TEXT    NOT NULL,
    archives_json    TEXT    NOT NULL,
    published_at_ms  INTEGER NOT NULL, stored_files_json TEXT NOT NULL DEFAULT ''
    CHECK (length(CAST(stored_files_json AS BLOB)) <= 1048576 AND (stored_files_json = '' OR json_valid(stored_files_json))),
    corrupt_files TEXT NOT NULL DEFAULT '{}'
    CHECK (length(CAST(corrupt_files AS BLOB)) <= 8192 AND json_valid(corrupt_files) AND json_type(corrupt_files) = 'object'),
    release_state TEXT NOT NULL DEFAULT 'published' CHECK (release_state IN ('published', 'deprecated', 'retracted', 'revoked')),
    PRIMARY KEY (namespace_id, kind, name, system, version)
) STRICT;

-- The place of the walk of the registry sweep: the key of the last blob that it
-- read. One row exists at most.
CREATE TABLE registry_sweep_cursor (
    id            INTEGER NOT NULL PRIMARY KEY CHECK (id = 1),
    after_key     TEXT    NOT NULL,
    updated_at_ms INTEGER NOT NULL
) STRICT;

CREATE TABLE registry_keys (
    namespace_id TEXT NOT NULL REFERENCES namespaces (id),
    fingerprint  TEXT NOT NULL,
    armored_key  TEXT NOT NULL,
    added_by     TEXT NOT NULL,
    added_at_ms  INTEGER NOT NULL,
    PRIMARY KEY (namespace_id, fingerprint)
) STRICT;

CREATE TABLE git_host_app_registrations (
    kind                       TEXT    NOT NULL PRIMARY KEY,
    app_id                     TEXT    NOT NULL,
    base_url                   TEXT    NOT NULL,
    hook_id                    TEXT    NOT NULL UNIQUE,
    sealed_key                 BLOB    NOT NULL,
    key_set_id                 TEXT    NOT NULL,
    key_created_at_ms          INTEGER NOT NULL,
    sealed_event_secret        BLOB    NOT NULL,
    event_secret_set_id        TEXT    NOT NULL,
    event_secret_created_at_ms INTEGER NOT NULL,
    address_digest             TEXT    NOT NULL,
    version                    INTEGER NOT NULL CHECK (version >= 1),
    created_at_ms              INTEGER NOT NULL,
    updated_at_ms              INTEGER NOT NULL,
    old_event_secret_ends_at_ms INTEGER,
    old_event_secret_set_id     TEXT,
    old_sealed_event_secret     BLOB,
    CHECK ((old_event_secret_ends_at_ms IS NULL) = (old_event_secret_set_id IS NULL)
       AND (old_event_secret_set_id IS NULL) = (old_sealed_event_secret IS NULL))
) STRICT;

CREATE TABLE git_host_installations (
    installation_id TEXT    NOT NULL PRIMARY KEY,
    namespace_id    TEXT    NOT NULL REFERENCES namespaces (id),
    version         INTEGER NOT NULL CHECK (version >= 1),
    created_at_ms   INTEGER NOT NULL,
    updated_at_ms   INTEGER NOT NULL
) STRICT;

CREATE TABLE git_host_connections (
    namespace_id    TEXT    NOT NULL REFERENCES namespaces (id),
    id              TEXT    NOT NULL,
    kind            TEXT    NOT NULL,
    auth            TEXT    NOT NULL,
    app_scope       TEXT    NOT NULL,
    installation_id TEXT    NOT NULL,
    push            INTEGER NOT NULL CHECK (push IN (0, 1)),
    is_default      INTEGER NOT NULL CHECK (is_default IN (0, 1)),
    version         INTEGER NOT NULL CHECK (version >= 1),
    created_at_ms   INTEGER NOT NULL,
    updated_at_ms   INTEGER NOT NULL,
    PRIMARY KEY (namespace_id, id)
) STRICT;

CREATE TABLE git_host_event_receipt_count (
    id           INTEGER NOT NULL PRIMARY KEY CHECK (id = 1),
    receipts     INTEGER NOT NULL CHECK (receipts >= 0),
    max_receipts INTEGER NOT NULL
) STRICT;

CREATE TABLE git_host_event_receipts (
    kind            TEXT    NOT NULL,
    delivery_id     TEXT    NOT NULL,
    body_digest     TEXT    NOT NULL,
    installation_id TEXT    NOT NULL,
    event_kind      TEXT    NOT NULL,
    repo            TEXT    NOT NULL,
    review_id       TEXT    NOT NULL,
    received_at_ms  INTEGER NOT NULL,
    PRIMARY KEY (kind, delivery_id),
    UNIQUE (kind, body_digest)
) STRICT;

CREATE TABLE item_keys (
    id             TEXT    NOT NULL PRIMARY KEY,
    namespace_id   TEXT    NOT NULL REFERENCES namespaces (id),
    scope_id       TEXT    NOT NULL,
    kind           TEXT    NOT NULL CHECK (kind IN ('state', 'plan', 'job-log', 'file-set', 'unstored-state')),
    item           TEXT    NOT NULL,
    wrapper_id     TEXT    NOT NULL,
    created_at_ms  INTEGER NOT NULL,
    shredded_at_ms INTEGER NOT NULL CHECK (shredded_at_ms >= 0),
    blob_version   INTEGER NOT NULL CHECK (blob_version >= 1),
    blob_size      INTEGER NOT NULL CHECK (blob_size >= 1),
    blob_md5       BLOB NOT NULL CHECK (length(blob_md5) = 16),
    -- The attempt part of the key of the wrapped item key blob that the record
    -- names. Each write of a wrapped item key uses a key with a new attempt part,
    -- so two writes never share a key, and a store that replaces an object on a
    -- second write never replaces a blob that a record names. The key is
    -- namespaces/<namespace ID>/item-keys/<id>/v<blob_version>-<blob_attempt>.
    -- The attempt part is 20 lowercase ASCII letters and digits, so it names no
    -- other path.
    blob_attempt   TEXT    NOT NULL CHECK (length(blob_attempt) = 20 AND blob_attempt NOT GLOB '*[^a-z0-9]*')
) STRICT;

CREATE TABLE job_plans (
    id            TEXT    NOT NULL PRIMARY KEY,
    namespace_id  TEXT    NOT NULL REFERENCES namespaces (id),
    job_id        TEXT    NOT NULL,
    body          TEXT    NOT NULL,
    created_at_ms INTEGER NOT NULL,
    -- The end of the retention period, or 0 for a plan that is reserved or
    -- redacted: the retention sweep has nothing to redact then.
    expires_at_ms INTEGER NOT NULL CHECK (expires_at_ms >= 0)
) STRICT;

CREATE TABLE job_logs (
    id            TEXT    NOT NULL PRIMARY KEY,
    namespace_id  TEXT    NOT NULL REFERENCES namespaces (id),
    job_id        TEXT    NOT NULL,
    phase         INTEGER NOT NULL CHECK (phase >= 0),
    step          TEXT    NOT NULL,
    token         INTEGER NOT NULL,
    created_at_ms INTEGER NOT NULL,
    -- The end of the retention period, or 0 for a version that is reserved or
    -- redacted: the retention sweep has nothing to redact then.
    expires_at_ms INTEGER NOT NULL CHECK (expires_at_ms >= 0)
) STRICT;

CREATE TABLE job_log_chunks (
    log_id       TEXT    NOT NULL,
    seq          INTEGER NOT NULL CHECK (seq >= 0),
    namespace_id TEXT    NOT NULL REFERENCES namespaces (id),
    sha256       TEXT    NOT NULL,
    size         INTEGER NOT NULL CHECK (size >= 0),
    confirmed    INTEGER NOT NULL CHECK (confirmed IN (0, 1)), stored_size INTEGER NOT NULL DEFAULT 0 CHECK (stored_size >= 0), stored_md5 BLOB NOT NULL DEFAULT X''
    CHECK (length(stored_md5) IN (0, 16)), blob_key TEXT NOT NULL DEFAULT '' CHECK (length(blob_key) <= 512),
    PRIMARY KEY (log_id, seq)
) STRICT;

CREATE TABLE job_tokens (
    digest          TEXT    NOT NULL PRIMARY KEY
        CHECK (length(digest) = 64 AND digest NOT GLOB '*[^0-9a-f]*'),
    namespace_id    TEXT    NOT NULL REFERENCES namespaces (id),
    starter_id      TEXT    NOT NULL REFERENCES principals (id) CHECK (starter_id <> ''),
    job_id          TEXT    NOT NULL CHECK (job_id <> ''),
    unit_tool       TEXT    NOT NULL CHECK (unit_tool <> ''),
    unit_id         TEXT    NOT NULL CHECK (unit_id <> ''),
    claim_operation TEXT    NOT NULL CHECK (claim_operation <> ''),
    claim_token     INTEGER NOT NULL CHECK (claim_token > 0),
    expires_at_ms   INTEGER NOT NULL,
    created_at_ms   INTEGER NOT NULL
) STRICT;

CREATE TABLE job_unstored_states (
    namespace_id       TEXT    NOT NULL REFERENCES namespaces (id),
    job_id             TEXT    NOT NULL CHECK (job_id <> ''),
    attempt_id         TEXT    NOT NULL CHECK (attempt_id <> ''),
    invocation_id      TEXT    NOT NULL CHECK (invocation_id <> ''),
    workspace_id       TEXT    NOT NULL CHECK (workspace_id <> ''),
    session_id         TEXT    NOT NULL CHECK (session_id <> ''),
    step               TEXT    NOT NULL CHECK (step <> ''),
    claim_id           TEXT    NOT NULL CHECK (claim_id <> ''),
    timing             TEXT    NOT NULL CHECK (timing IN ('timely', 'late')),
    result             TEXT    NOT NULL CHECK (result IN ('kept', 'lost')),
    reason             TEXT    NOT NULL DEFAULT '',
    item_key           TEXT    NOT NULL DEFAULT '',
    blob_key           TEXT    NOT NULL DEFAULT '' CHECK (length(blob_key) <= 512),
    stored_md5         TEXT    NOT NULL DEFAULT '',
    stored_size        INTEGER,
    sha256             TEXT    NOT NULL DEFAULT '',
    size               INTEGER,
    received_at_ms     INTEGER NOT NULL,
    stored_at_ms       INTEGER,
    expires_at_ms      INTEGER,
    reconciled_at_ms   INTEGER,
    stored_version_id  TEXT    NOT NULL DEFAULT '',
    stored_by          TEXT    NOT NULL DEFAULT '',
    PRIMARY KEY (namespace_id, job_id, attempt_id, invocation_id),
    CHECK ((result = 'kept' AND reason = '' AND item_key <> '' AND blob_key <> ''
            AND stored_md5 <> '' AND stored_size IS NOT NULL AND stored_at_ms IS NOT NULL)
        OR (result = 'lost' AND reason <> '' AND item_key = '' AND blob_key = ''
            AND stored_md5 = '' AND stored_size IS NULL AND stored_at_ms IS NULL)),
    CHECK ((stored_version_id = '') = (stored_by = '')),
    CHECK (size IS NULL OR size >= 0),
    CHECK ((stored_size IS NULL) = (stored_at_ms IS NULL)),
    CHECK (timing IN ('timely', 'late')),
    CHECK (reason IN ('', 'too-large', 'not-readable', 'not-accepted')),
    CHECK (sha256 = '' OR (length(sha256) = 64 AND sha256 NOT GLOB '*[^0-9a-f]*'))
) STRICT;

CREATE INDEX job_unstored_states_expiry ON job_unstored_states (expires_at_ms) WHERE expires_at_ms > 0;

CREATE INDEX job_unstored_states_job ON job_unstored_states (job_id);

CREATE TABLE drift_results (
    unit_id        TEXT    NOT NULL PRIMARY KEY,
    namespace_id   TEXT    NOT NULL REFERENCES namespaces (id),
    tool           TEXT    NOT NULL,
    job_id         TEXT    NOT NULL,
    status         TEXT    NOT NULL CHECK (status IN ('drifted', 'in-sync')),
    checked_at_ms  INTEGER NOT NULL,
    truncated      INTEGER NOT NULL CHECK (truncated IN (0, 1)),
    resources_json TEXT    NOT NULL
) STRICT;

-- One row for each purged stack or workspace. The purge writes it in its
-- transaction, and a restore keeps it, so that a backup from before the purge
-- does not bring the unit back.
CREATE TABLE tombstones (
    id             TEXT    NOT NULL PRIMARY KEY CHECK (substr(id, 1, 4) = 'tmb-' AND length(id) BETWEEN 5 AND 100),
    -- The record outlives the namespace, so the column has no foreign key.
    namespace_id   TEXT    NOT NULL CHECK (namespace_id <> ''),
    -- The name of the namespace at the time of the purge, as a label.
    namespace_name TEXT    NOT NULL CHECK (namespace_name <> ''),
    -- The kind of the owner, for example unit. The Go code checks it.
    owner_kind     TEXT    NOT NULL,
    tool           TEXT    NOT NULL,
    unit_id        TEXT    NOT NULL CHECK (unit_id <> ''),
    actor_subject  TEXT    NOT NULL CHECK (actor_subject <> ''),
    actor_token_id TEXT    NOT NULL,
    actor_job_id   TEXT    NOT NULL,
    audit_hash     TEXT    NOT NULL,
    -- The item keys that the purge shredded, as a JSON array of strings.
    item_key_ids   TEXT    NOT NULL DEFAULT '[]',
    -- The prefixes of the blob keys of the unit, as a JSON array of strings.
    prefixes       TEXT    NOT NULL,
    purged_at_ms   INTEGER NOT NULL,
    UNIQUE (namespace_id, owner_kind, tool, unit_id),
    CHECK (owner_kind <> 'unit' OR tool <> '')
) STRICT;

CREATE TABLE tombstone_targets (
    tombstone_id   TEXT    NOT NULL REFERENCES tombstones (id),
    ordinal        INTEGER NOT NULL CHECK (ordinal >= 0),
    kind           TEXT    NOT NULL CHECK (kind IN ('live', 'backup')),
    ref            TEXT    NOT NULL CHECK (ref <> ''),
    state          TEXT    NOT NULL CHECK (state IN ('pending', 'done')),
    done_at_ms     INTEGER NOT NULL DEFAULT 0 CHECK (done_at_ms >= 0),
    attempts       INTEGER NOT NULL DEFAULT 0 CHECK (attempts >= 0),
    last_try_at_ms INTEGER NOT NULL DEFAULT 0 CHECK (last_try_at_ms >= 0),
    -- A fixed word for the reason, never the text of a driver.
    last_error     TEXT    NOT NULL DEFAULT '',
    PRIMARY KEY (tombstone_id, ordinal),
    UNIQUE (tombstone_id, ref),
    CHECK ((kind = 'live') = (ref = '@live'))
) STRICT;

CREATE TABLE triggers (
    namespace_id       TEXT    NOT NULL REFERENCES namespaces (id),
    id                 TEXT    NOT NULL,
    unit_tool          TEXT    NOT NULL,
    unit_id            TEXT    NOT NULL,
    kind               TEXT    NOT NULL CHECK (kind IN ('review-request-push', 'schedule', 'follows')),
    preset             TEXT    NOT NULL,
    cron               TEXT    NOT NULL,
    source_namespace   TEXT    NOT NULL,
    source_tool        TEXT    NOT NULL,
    source_unit_id     TEXT    NOT NULL,
    -- The paths filter of a review-request-push trigger, one pattern on each line.
    -- It is empty for a trigger with no filter of its own.
    paths              TEXT    NOT NULL,
    enabled            INTEGER NOT NULL CHECK (enabled IN (0, 1)),
    last_saver_subject TEXT    NOT NULL,
    last_saver_id      TEXT    NOT NULL,
    run_as_id TEXT NOT NULL DEFAULT '',
    created_at_ms      INTEGER NOT NULL,
    updated_at_ms      INTEGER NOT NULL,
    -- The next slot of a schedule trigger: the first run that a claim can still
    -- take, in Unix milliseconds. Put sets it from the schedule when it makes or
    -- switches on an enabled schedule trigger. The value 0 means that the row has
    -- no slot, which holds for a trigger of another kind and for a trigger that is
    -- off. An enabled schedule trigger with the value 0 is refused. A claim of a slot
    -- moves the value to the slot after it, in one transaction, so of many instances
    -- that claim one slot exactly one succeeds.
    next_slot_ms       INTEGER NOT NULL DEFAULT 0
        CHECK (next_slot_ms >= 0 AND (kind <> 'schedule' OR enabled = 0 OR next_slot_ms > 0)),
    PRIMARY KEY (namespace_id, id)
) STRICT;

CREATE TABLE "maintenance_revocations" (
    id         INTEGER PRIMARY KEY AUTOINCREMENT,
    kind       TEXT    NOT NULL CHECK (kind IN ('session', 'token', 'principal', 'temp-admin', 'grant', 'join-token', 'provider', 'runner')),
    target     TEXT    NOT NULL,
    end_reason TEXT    NOT NULL,
    actor      TEXT    NOT NULL,
    object     TEXT    NOT NULL,
    at_ms      INTEGER NOT NULL
);

CREATE TABLE audit_signing_keys (
    key_id         TEXT    NOT NULL PRIMARY KEY CHECK (length(key_id) = 16),
    public_key     TEXT    NOT NULL UNIQUE CHECK (length(public_key) = 44),
    recorded_at_ms INTEGER NOT NULL,
    recorded_by    TEXT    NOT NULL CHECK (length(recorded_by) BETWEEN 1 AND 64)
) STRICT;

CREATE TABLE bootstrap_token_hashing (
    id          INTEGER NOT NULL PRIMARY KEY CHECK (id = 1),
    salt        BLOB    NOT NULL CHECK (length(salt) BETWEEN 16 AND 64),
    memory_kib  INTEGER NOT NULL CHECK (memory_kib BETWEEN 1 AND 4294967295),
    iterations  INTEGER NOT NULL CHECK (iterations BETWEEN 1 AND 4294967295),
    parallelism INTEGER NOT NULL CHECK (parallelism BETWEEN 1 AND 255)
) STRICT;

CREATE TABLE bootstrap_tokens (
    id             TEXT    NOT NULL PRIMARY KEY CHECK (length(id) BETWEEN 5 AND 64),
    position       INTEGER NOT NULL CHECK (position BETWEEN 1 AND 32),
    verifier       TEXT    NOT NULL UNIQUE CHECK (length(verifier) BETWEEN 1 AND 256),
    recorded_at_ms INTEGER NOT NULL,
    recorded_by    TEXT    NOT NULL CHECK (length(recorded_by) BETWEEN 1 AND 64)
) STRICT;

CREATE TABLE instance_versions (
    id             TEXT    PRIMARY KEY CHECK (length(id) BETWEEN 1 AND 64),
    binary_version TEXT    NOT NULL CHECK (length(binary_version) BETWEEN 1 AND 64),
    started_at_ms  INTEGER NOT NULL
) STRICT;

CREATE TABLE trust_bundle_versions (
    bundle_id          TEXT    NOT NULL REFERENCES trust_bundles (id) ON DELETE CASCADE,
    version            INTEGER NOT NULL CHECK (version >= 1),
    pem                TEXT    NOT NULL,
    created_at_ms      INTEGER NOT NULL,
    overlap_ends_at_ms INTEGER NOT NULL CHECK (overlap_ends_at_ms >= 0),
    PRIMARY KEY (bundle_id, version)
) STRICT;

CREATE TABLE trust_bundles (
    id             TEXT    NOT NULL PRIMARY KEY,
    namespace      TEXT    NOT NULL UNIQUE,
    active_version INTEGER NOT NULL CHECK (active_version >= 1),
    revision       INTEGER NOT NULL CHECK (revision >= 1),
    created_at_ms  INTEGER NOT NULL,
    UNIQUE (namespace, id)
) STRICT;

CREATE TABLE trust_rules (
    id                TEXT    NOT NULL PRIMARY KEY,
    namespace         TEXT    NOT NULL,
    name              TEXT    NOT NULL,
    issuer            TEXT    NOT NULL,
    audience          TEXT    NOT NULL,
    key_source        TEXT    NOT NULL CHECK (key_source IN ('discovery', 'static')),
    static_keys       TEXT    NOT NULL,
    conditions_json   TEXT    NOT NULL,
    principal_id      TEXT    NOT NULL REFERENCES principals (id),
    created_by        TEXT    NOT NULL,
    created_at_ms     INTEGER NOT NULL,
    revision          INTEGER NOT NULL CHECK (revision >= 1),
    spiffe_id_pattern TEXT    NOT NULL,
    bundle_id         TEXT,
    FOREIGN KEY (namespace, bundle_id) REFERENCES trust_bundles (namespace, id)
) STRICT;

-- The file sets: the files of one upload, for the jobs that use them. The row
-- holds the sealed manifest and names the sealed tar file, which is a blob. The
-- item is the SHA-256 of the manifest. A row with no tar_blob is a reserve: its
-- tar file is not stored yet. The table has no reference to a unit, because it
-- holds the units of every tool. A purge of a unit deletes its rows.
CREATE TABLE file_sets (
    namespace_id   TEXT    NOT NULL REFERENCES namespaces (id),
    tool           TEXT    NOT NULL CHECK (tool <> ''),
    unit_id        TEXT    NOT NULL CHECK (unit_id <> ''),
    item           TEXT    NOT NULL CHECK (length(item) = 64 AND item NOT GLOB '*[^0-9a-f]*'),
    manifest       BLOB    NOT NULL CHECK (length(manifest) BETWEEN 1 AND 16777216),
    tar_size       INTEGER NOT NULL CHECK (tar_size >= 1),
    item_key_id    TEXT    NOT NULL CHECK (item_key_id <> ''),
    created_by     TEXT    NOT NULL CHECK (created_by <> ''),
    created_at_ms  INTEGER NOT NULL,
    tar_blob       TEXT    NOT NULL DEFAULT '',
    stored_size    INTEGER NOT NULL DEFAULT 0,
    stored_md5     BLOB    NOT NULL DEFAULT x'',
    redacted_at_ms INTEGER NOT NULL DEFAULT 0 CHECK (redacted_at_ms >= 0),
    PRIMARY KEY (namespace_id, tool, unit_id, item),
    CHECK ((tar_blob = '') = (stored_size = 0)),
    CHECK (length(stored_md5) = CASE WHEN tar_blob = '' THEN 0 ELSE 16 END),
    CHECK (tar_blob <> '' OR redacted_at_ms = 0)
) STRICT;

-- The source snapshots: the code of one commit for the jobs that run it. The
-- pack is a blob, and the row names it. A backup leaves both tables out and a
-- restore empties them, so the next job fetches its commit again.
CREATE TABLE source_snapshots (
    id            TEXT    NOT NULL PRIMARY KEY CHECK (id GLOB 'src-?*'),
    namespace_id  TEXT    NOT NULL REFERENCES namespaces (id),
    snapshot_key  TEXT    NOT NULL CHECK (length(snapshot_key) = 64 AND snapshot_key NOT GLOB '*[^0-9a-f]*'),
    request       TEXT    NOT NULL CHECK (json_valid(request) AND length(CAST(request AS BLOB)) <= 2097152),
    state         TEXT    NOT NULL CHECK (state IN ('fetching', 'ready', 'failed', 'deleting')),
    pack_blob     TEXT    NOT NULL,
    pack_sha256   TEXT    NOT NULL,
    pack_size     INTEGER NOT NULL,
    reason        TEXT    NOT NULL CHECK (length(CAST(reason AS BLOB)) <= 1024),
    created_at_ms INTEGER NOT NULL,
    ended_at_ms   INTEGER NOT NULL,
    CHECK ((state = 'ready') = (pack_blob <> '' AND length(pack_sha256) = 64 AND pack_size > 0)),
    CHECK (state = 'ready' OR (pack_blob = '' AND pack_sha256 = '' AND pack_size = 0)),
    CHECK ((state = 'failed') = (reason <> ''))
) STRICT;

CREATE TABLE source_snapshot_jobs (
    snapshot_id  TEXT    NOT NULL REFERENCES source_snapshots (id),
    job_id       TEXT    NOT NULL CHECK (job_id <> ''),
    linked_at_ms INTEGER NOT NULL,
    PRIMARY KEY (snapshot_id, job_id)
) STRICT;

CREATE TABLE self_service_blueprints (
    namespace_id     TEXT    NOT NULL REFERENCES namespaces (id),
    name             TEXT    NOT NULL,
    draft_version    INTEGER NOT NULL CHECK (draft_version >= 1),
    draft_json       TEXT    NOT NULL,
    draft_updated_at_ms INTEGER NOT NULL,
    PRIMARY KEY (namespace_id, name)
) STRICT;

CREATE TABLE self_service_blueprint_versions (
    namespace_id    TEXT    NOT NULL,
    name            TEXT    NOT NULL,
    number          INTEGER NOT NULL CHECK (number >= 1),
    draft_version   INTEGER NOT NULL CHECK (draft_version >= 1),
    document_json   TEXT    NOT NULL,
    expr_version    TEXT    NOT NULL,
    published_by    TEXT    NOT NULL,
    published_at_ms INTEGER NOT NULL,
    retired         INTEGER NOT NULL CHECK (retired IN (0, 1)),
    PRIMARY KEY (namespace_id, name, number),
    FOREIGN KEY (namespace_id, name) REFERENCES self_service_blueprints (namespace_id, name)
) STRICT;

CREATE TABLE self_service_requests (
    id                TEXT    NOT NULL PRIMARY KEY,
    namespace_id      TEXT    NOT NULL REFERENCES namespaces (id),
    blueprint         TEXT    NOT NULL,
    name              TEXT    NOT NULL,
    home_json         TEXT    NOT NULL,
    ensure            TEXT    NOT NULL CHECK (ensure IN ('', 'present', 'absent')),
    unit_name         TEXT    NOT NULL,
    unit_tool         TEXT    NOT NULL,
    unit_id           TEXT    NOT NULL,
    unit_revision     INTEGER NOT NULL CHECK (unit_revision >= 0 AND unit_revision <= last_revision),
    quota_scopes_json TEXT    NOT NULL,
    last_revision     INTEGER NOT NULL CHECK (last_revision >= 1),
    applied_revision  INTEGER NOT NULL CHECK (applied_revision >= 0 AND applied_revision <= last_revision),
    version           INTEGER NOT NULL CHECK (version >= 1),
    created_at_ms     INTEGER NOT NULL,
    updated_at_ms     INTEGER NOT NULL,
    UNIQUE (namespace_id, blueprint, name),
    CHECK ((unit_tool = '') = (unit_id = '') AND (unit_id = '') = (unit_revision = 0))
) STRICT;

CREATE TABLE self_service_revisions (
    request_id        TEXT    NOT NULL REFERENCES self_service_requests (id),
    number            INTEGER NOT NULL CHECK (number >= 1),
    origin            TEXT    NOT NULL CHECK (origin IN ('api', 'git')),
    state             TEXT    NOT NULL CHECK (state IN (
        'accepted', 'queued', 'awaiting-approval', 'running', 'awaiting-merge', 'awaiting-state',
        'applied', 'failed', 'rejected', 'canceled', 'expired', 'superseded'
    )),
    operation         TEXT    NOT NULL CHECK (operation IN ('create', 'update', 'destroy', 'none')),
    blueprint_version INTEGER NOT NULL CHECK (blueprint_version >= 1),
    git_commit        TEXT    NOT NULL,
    job_id            TEXT    NOT NULL,
    job_version       INTEGER NOT NULL CHECK (job_version >= 0),
    submitted_by      TEXT    NOT NULL,
    agent             TEXT    NOT NULL,
    reason            TEXT    NOT NULL,
    reservation_id    TEXT    NOT NULL,
    key_id            TEXT    NOT NULL CHECK (key_id <> ''),
    deadline_at_ms    INTEGER NOT NULL,
    document_json     TEXT    NOT NULL,
    record_json       TEXT    NOT NULL,
    created_at_ms     INTEGER NOT NULL,
    updated_at_ms     INTEGER NOT NULL,
    PRIMARY KEY (request_id, number)
) STRICT;

-- The check of the ID and of the revision lets the server name and delete a rule
-- whose other values it cannot read.
CREATE TABLE service_classification_rules (
    id                  TEXT    NOT NULL PRIMARY KEY CHECK (
        length(CAST(id AS BLOB)) BETWEEN 5 AND 64 AND length(CAST(id AS BLOB)) = length(id)
        AND id GLOB 'scr-?*'
        AND id NOT GLOB '*[^A-Za-z0-9_.-]*'
    ),
    glob                TEXT    NOT NULL,
    existing_principals TEXT    NOT NULL CHECK (existing_principals IN ('refuse', 'skip')),
    owner_id            TEXT    NOT NULL,
    created_by          TEXT    NOT NULL,
    created_at_ms       INTEGER NOT NULL,
    updated_at_ms       INTEGER NOT NULL,
    revision            INTEGER NOT NULL CHECK (revision >= 1)
) STRICT;

CREATE TABLE quota_keys (
    namespace_id  TEXT    NOT NULL REFERENCES namespaces (id),
    blueprint     TEXT    NOT NULL,
    kind          TEXT    NOT NULL CHECK (kind IN ('units', 'requests', 'expr')),
    scope         TEXT    NOT NULL,
    settled_count INTEGER NOT NULL DEFAULT 0 CHECK (settled_count >= 0),
    PRIMARY KEY (namespace_id, blueprint, kind, scope)
) STRICT;

CREATE TABLE quota_reservations (
    namespace_id TEXT    NOT NULL REFERENCES namespaces (id),
    id           TEXT    NOT NULL,
    state        TEXT    NOT NULL CHECK (state IN ('open', 'settled', 'released')),
    at_ms        INTEGER NOT NULL,
    ends_at_ms   INTEGER NOT NULL CHECK (ends_at_ms > at_ms),
    PRIMARY KEY (namespace_id, id)
) STRICT;

CREATE TABLE quota_reservation_keys (
    namespace_id   TEXT NOT NULL,
    reservation_id TEXT NOT NULL,
    blueprint      TEXT NOT NULL,
    kind           TEXT NOT NULL CHECK (kind = 'units'),
    scope          TEXT NOT NULL,
    PRIMARY KEY (namespace_id, reservation_id, blueprint, kind, scope),
    FOREIGN KEY (namespace_id, reservation_id) REFERENCES quota_reservations (namespace_id, id)
) STRICT;

CREATE TABLE quota_requests (
    id           TEXT    NOT NULL PRIMARY KEY,
    namespace_id TEXT    NOT NULL REFERENCES namespaces (id),
    blueprint    TEXT    NOT NULL,
    kind         TEXT    NOT NULL CHECK (kind = 'requests'),
    scope        TEXT    NOT NULL,
    at_ms        INTEGER NOT NULL
) STRICT;

CREATE TABLE redactions (
    id             TEXT    NOT NULL PRIMARY KEY CHECK (substr(id, 1, 4) = 'rdx-' AND length(id) BETWEEN 5 AND 100),
    -- The record outlives the namespace: a restore can bring back data that does
    -- not hold it. So the column has no foreign key.
    namespace_id   TEXT    NOT NULL,
    tool           TEXT    NOT NULL CHECK (tool <> ''),
    unit_id        TEXT    NOT NULL CHECK (unit_id <> ''),
    kind           TEXT    NOT NULL CHECK (kind IN ('state', 'plan', 'job-log', 'file-set', 'unstored-state')),
    item_id        TEXT    NOT NULL CHECK (item_id <> ''),
    cause          TEXT    NOT NULL CHECK (cause IN ('request', 'retention', 'restore')),
    -- The reason of the person. It holds no text of the match.
    reason         TEXT    NOT NULL,
    actor_subject  TEXT    NOT NULL CHECK (actor_subject <> ''),
    actor_token_id TEXT    NOT NULL,
    actor_job_id   TEXT    NOT NULL,
    item_key_id    TEXT    NOT NULL CHECK (item_key_id <> ''),
    audit_hash     TEXT    NOT NULL,
    -- The blob keys that the redaction deletes, as a JSON array of strings.
    blob_keys      TEXT    NOT NULL DEFAULT '[]',
    -- The known blobs of the wrapped item key, as a JSON array of strings.
    key_blobs      TEXT    NOT NULL DEFAULT '[]',
    redacted_at_ms INTEGER NOT NULL,
    UNIQUE (namespace_id, tool, unit_id, kind, item_id)
) STRICT;

CREATE INDEX redactions_unit_time ON redactions (namespace_id, tool, unit_id, redacted_at_ms, id);

CREATE TABLE redaction_targets (
    redaction_id   TEXT    NOT NULL REFERENCES redactions (id),
    ordinal        INTEGER NOT NULL CHECK (ordinal >= 0),
    kind           TEXT    NOT NULL CHECK (kind IN ('live', 'backup')),
    ref            TEXT    NOT NULL CHECK (ref <> ''),
    state          TEXT    NOT NULL CHECK (state IN ('pending', 'done')),
    done_at_ms     INTEGER NOT NULL DEFAULT 0 CHECK (done_at_ms >= 0),
    attempts       INTEGER NOT NULL DEFAULT 0 CHECK (attempts >= 0),
    last_try_at_ms INTEGER NOT NULL DEFAULT 0 CHECK (last_try_at_ms >= 0),
    -- The earliest time of the next try, 0 for a target that is done or requeued.
    next_try_at_ms INTEGER NOT NULL DEFAULT 0 CHECK (next_try_at_ms >= 0),
    -- Why the last try did not end the target.
    reason         TEXT    NOT NULL DEFAULT '' CHECK (reason IN (
        '', 'invalid-record', 'no-keys', 'no-erase', 'delete-refused', 'old-versions-remain', 'still-used',
        'not-allowed', 'unreachable', 'backup-running', 'restore-running', 'time-limit', 'upload-window'
    )),
    failures       INTEGER NOT NULL DEFAULT 0 CHECK (failures >= 0),
    -- The content keys that are gone, counted from the first one with no gap.
    erased_count   INTEGER NOT NULL DEFAULT 0 CHECK (erased_count >= 0),
    -- The try that can end the target. A later try and a requeue replace it.
    try_id         TEXT    NOT NULL DEFAULT '',
    PRIMARY KEY (redaction_id, ordinal),
    UNIQUE (redaction_id, ref),
    CHECK ((kind = 'live') = (ref = '@live'))
) STRICT;

CREATE INDEX redaction_targets_due ON redaction_targets (ref, state, next_try_at_ms, redaction_id);

CREATE TABLE store_checks (
    id            TEXT    NOT NULL PRIMARY KEY CHECK (length(id) BETWEEN 5 AND 40),
    target        TEXT    NOT NULL CHECK (target IN ('blobs', 'backup')),
    state         TEXT    NOT NULL CHECK (state IN ('running', 'succeeded', 'failed')),
    requested_by  TEXT    NOT NULL,
    started_at_ms INTEGER NOT NULL,
    ended_at_ms   INTEGER,
    error         TEXT    NOT NULL DEFAULT '',
    report        TEXT    NOT NULL DEFAULT ''
) STRICT;

CREATE TABLE issuer_keys (
    namespace_id    TEXT    NOT NULL,
    id              TEXT    NOT NULL,
    state           TEXT    NOT NULL,
    public_key      BLOB    NOT NULL,
    sealed          BLOB    NOT NULL,
    created_at_ms   INTEGER NOT NULL,
    activated_at_ms INTEGER NOT NULL,
    retired_at_ms   INTEGER NOT NULL,
    deleted_at_ms   INTEGER NOT NULL,
    PRIMARY KEY (namespace_id, id),
    CHECK (state IN ('next', 'active', 'retired', 'deleted')),
    CHECK ((state IN ('next', 'active')) = (length(sealed) > 0))
) STRICT;

CREATE TABLE issuer_settings (
    namespace_id         TEXT    NOT NULL,
    issuer_url           TEXT    NOT NULL,
    subject_template     TEXT    NOT NULL,
    allow_block_subjects INTEGER NOT NULL,
    include_actor_name   INTEGER NOT NULL,
    version              INTEGER NOT NULL,
    updated_at_ms        INTEGER NOT NULL,
    updated_by           TEXT    NOT NULL,
    copy_check           TEXT    NOT NULL,
    PRIMARY KEY (namespace_id),
    CHECK (allow_block_subjects IN (0, 1)),
    CHECK (include_actor_name IN (0, 1)),
    CHECK (version >= 0)
) STRICT;

CREATE TABLE notification_sinks (
    id         TEXT    NOT NULL PRIMARY KEY,
    scope      TEXT    NOT NULL,
    kind       TEXT    NOT NULL,
    name       TEXT    NOT NULL,
    platform   TEXT    NOT NULL,
    target     TEXT    NOT NULL,
    created_by TEXT    NOT NULL,
    version    INTEGER NOT NULL
) STRICT;

CREATE TABLE notification_sink_secrets (
    scope      TEXT    NOT NULL,
    ref        TEXT    NOT NULL,
    sink_id    TEXT    NOT NULL,
    position   INTEGER NOT NULL,
    ciphertext BLOB    NOT NULL,
    PRIMARY KEY (scope, ref)
) STRICT;

CREATE TABLE notification_sink_refs (
    scope TEXT NOT NULL,
    ref   TEXT NOT NULL,
    PRIMARY KEY (scope, ref)
) STRICT;

CREATE TABLE notifications (
    scope      TEXT    NOT NULL,
    sequence   INTEGER NOT NULL,
    id         TEXT    NOT NULL UNIQUE,
    type       TEXT    NOT NULL,
    object     TEXT    NOT NULL,
    object_id  TEXT    NOT NULL,
    subject    TEXT    NOT NULL,
    agent      TEXT    NOT NULL,
    severity   INTEGER NOT NULL,
    summary    TEXT    NOT NULL,
    links      TEXT    NOT NULL,
    attributes TEXT    NOT NULL,
    recipients TEXT    NOT NULL,
    dedupe_key TEXT    NOT NULL,
    at_ms      INTEGER NOT NULL,
    PRIMARY KEY (scope, sequence),
    UNIQUE (scope, dedupe_key)
) STRICT;

CREATE TABLE notification_sequences (
    scope         TEXT    NOT NULL PRIMARY KEY,
    last_sequence INTEGER NOT NULL
) STRICT;

CREATE TABLE notification_cursors (
    name     TEXT    NOT NULL,
    scope    TEXT    NOT NULL,
    sequence INTEGER NOT NULL,
    PRIMARY KEY (name, scope)
) STRICT;

CREATE TABLE notification_subscriptions (
    id           TEXT    NOT NULL PRIMARY KEY,
    scope        TEXT    NOT NULL,
    sink_id      TEXT    NOT NULL,
    types        TEXT    NOT NULL,
    objects      TEXT    NOT NULL,
    tools        TEXT    NOT NULL,
    min_severity INTEGER NOT NULL,
    state        TEXT    NOT NULL,
    reason       TEXT    NOT NULL,
    created_by   TEXT    NOT NULL,
    version      INTEGER NOT NULL
) STRICT;

CREATE TABLE notification_deliveries (
    id              TEXT    NOT NULL PRIMARY KEY,
    scope           TEXT    NOT NULL,
    notification_id TEXT    NOT NULL,
    subscription_id TEXT    NOT NULL,
    sink_id         TEXT    NOT NULL,
    contact         TEXT    NOT NULL,
    principal       TEXT    NOT NULL,
    state           TEXT    NOT NULL,
    attempts        INTEGER NOT NULL,
    created_at_ms   INTEGER NOT NULL,
    redeliveries    INTEGER NOT NULL CHECK (redeliveries >= 0),
    next_at_ms      INTEGER NOT NULL,
    last_error      TEXT    NOT NULL,
    delivered_at_ms INTEGER NOT NULL,
    owner           TEXT    NOT NULL,
    lease_until_ms  INTEGER NOT NULL,
    version         INTEGER NOT NULL,
    UNIQUE (scope, notification_id, subscription_id, contact)
) STRICT;

CREATE TABLE settings (
    scope_id      TEXT    NOT NULL,
    key           TEXT    NOT NULL CHECK (length(key) BETWEEN 1 AND 64),
    value         TEXT    NOT NULL CHECK (CASE WHEN key IN ('ipAllowlist.installation', 'ipAllowlist.namespace') THEN length(CAST(value AS BLOB)) <= 4096 ELSE length(CAST(value AS BLOB)) <= 1024 END),
    updated_at_ms INTEGER NOT NULL,
    PRIMARY KEY (scope_id, key)
) STRICT;

CREATE TABLE settings_state (
    scope_id      TEXT    NOT NULL PRIMARY KEY,
    revision      INTEGER NOT NULL CHECK (revision >= 0),
    static_digest TEXT    NOT NULL
) STRICT;

CREATE TABLE import_upload_commits (
    namespace_id    TEXT    NOT NULL,
    import_id       TEXT    NOT NULL,
    unit_dir        TEXT    NOT NULL,
    sequence        INTEGER NOT NULL,
    facts           TEXT    NOT NULL,
    committed_at_ms INTEGER NOT NULL,
    PRIMARY KEY (namespace_id, import_id, unit_dir, sequence),
    CHECK (sequence >= 1)
) STRICT;

CREATE TABLE unit_settings (
    unit_id       TEXT    NOT NULL PRIMARY KEY,
    namespace_id  TEXT    NOT NULL REFERENCES namespaces (id),
    version       INTEGER NOT NULL CHECK (version >= 1),
    body          TEXT    NOT NULL,
    updated_at_ms INTEGER NOT NULL,
    approved_connection TEXT NOT NULL,
    approved_repository TEXT NOT NULL
) STRICT;

CREATE TABLE unit_defaults (
    namespace_id           TEXT    NOT NULL PRIMARY KEY REFERENCES namespaces (id),
    pool                   TEXT    NOT NULL,
    apply_timing           TEXT    NOT NULL,
    forbid_timing_override INTEGER NOT NULL CHECK (forbid_timing_override IN (0, 1)),
    version                INTEGER NOT NULL CHECK (version >= 1),
    updated_at_ms          INTEGER NOT NULL
) STRICT;

CREATE TABLE placement_rules (
    id             TEXT    NOT NULL PRIMARY KEY,
    namespace      TEXT    NOT NULL REFERENCES namespaces (name),
    position       INTEGER NOT NULL CHECK (position >= 1),
    tool           TEXT    NOT NULL,
    project        TEXT    NOT NULL,
    stack          TEXT    NOT NULL,
    collection_id  TEXT    NOT NULL,
    created_by     TEXT    NOT NULL,
    created_at_ms  INTEGER NOT NULL,
    FOREIGN KEY (namespace, collection_id) REFERENCES collections (namespace, id)
) STRICT;

CREATE TABLE plan_upload_attempts (
    attempt_id   TEXT NOT NULL PRIMARY KEY,
    namespace_id TEXT NOT NULL,
    workspace_id TEXT NOT NULL,
    display_key  TEXT NOT NULL UNIQUE,
    apply_key    TEXT NOT NULL UNIQUE,
    created_at_ms INTEGER NOT NULL CHECK (created_at_ms > 0)
) STRICT;

CREATE TABLE local_users (
    id                 TEXT    NOT NULL PRIMARY KEY,
    principal_id       TEXT    NOT NULL UNIQUE REFERENCES principals (id),
    user_name          TEXT    NOT NULL UNIQUE CHECK (
        length(user_name) BETWEEN 1 AND 64
        AND user_name GLOB '[a-z0-9]*'
        AND user_name NOT GLOB '*[^a-z0-9._-]*'
    ),
    password_hash      TEXT    NOT NULL DEFAULT '' CHECK (
        password_hash = ''
        OR (length(password_hash) <= 256 AND substr(password_hash, 1, 15) = '$argon2id$v=19$')
    ),
    password_set_at_ms INTEGER NOT NULL DEFAULT 0,
    change_required    INTEGER NOT NULL DEFAULT 0 CHECK (change_required IN (0, 1)),
    demo               INTEGER NOT NULL DEFAULT 0 CHECK (demo IN (0, 1)),
    created_by         TEXT    NOT NULL,
    created_at_ms      INTEGER NOT NULL,
    UNIQUE (id, principal_id),
    CHECK (password_hash <> '' OR (change_required = 0 AND password_set_at_ms = 0))
) STRICT;

CREATE TABLE local_user_resets (
    id                   TEXT    NOT NULL PRIMARY KEY,
    user_id              TEXT    NOT NULL UNIQUE,
    principal_id         TEXT    NOT NULL,
    digest               TEXT    NOT NULL UNIQUE CHECK (length(digest) = 64 AND digest NOT GLOB '*[^0-9a-f]*'),
    purpose              TEXT    NOT NULL CHECK (purpose IN ('set-up', 'reset')),
    created_by           TEXT    NOT NULL,
    reason               TEXT    NOT NULL DEFAULT '',
    revoke_access_tokens INTEGER NOT NULL DEFAULT 0 CHECK (revoke_access_tokens IN (0, 1)),
    created_at_ms        INTEGER NOT NULL,
    expires_at_ms        INTEGER NOT NULL CHECK (expires_at_ms > created_at_ms),
    FOREIGN KEY (user_id, principal_id) REFERENCES local_users (id, principal_id) ON DELETE CASCADE
) STRICT;

CREATE TABLE passkey_challenges (
    digest        TEXT    NOT NULL PRIMARY KEY CHECK (length(digest) = 64 AND digest NOT GLOB '*[^0-9a-f]*'),
    kind          TEXT    NOT NULL CHECK (kind IN ('register', 'second-factor', 'fresh')),
    principal_id  TEXT    NOT NULL CHECK (length(principal_id) BETWEEN 1 AND 128),
    pending_id    TEXT    NOT NULL DEFAULT '' CHECK (length(pending_id) <= 128),
    session_id    TEXT    NOT NULL DEFAULT '' CHECK (length(session_id) <= 128),
    created_at_ms INTEGER NOT NULL,
    expires_at_ms INTEGER NOT NULL CHECK (expires_at_ms > created_at_ms AND expires_at_ms - created_at_ms <= 300000)
) STRICT;

CREATE TABLE passkeys (
    id              TEXT    NOT NULL PRIMARY KEY CHECK (substr(id, 1, 4) = 'pky-' AND length(id) <= 128),
    principal_id    TEXT    NOT NULL REFERENCES principals (id),
    name            TEXT    NOT NULL CHECK (length(name) BETWEEN 1 AND 100),
    credential_id   BLOB    NOT NULL UNIQUE CHECK (length(credential_id) BETWEEN 1 AND 1023),
    public_key      BLOB    NOT NULL CHECK (length(public_key) BETWEEN 1 AND 4096),
    transports      TEXT    NOT NULL DEFAULT '' CHECK (length(transports) <= 64 AND transports NOT GLOB '*[^a-z,-]*'),
    aaguid          BLOB    NOT NULL CHECK (length(aaguid) = 16),
    sign_count      INTEGER NOT NULL DEFAULT 0 CHECK (sign_count BETWEEN 0 AND 4294967295),
    backup_eligible INTEGER NOT NULL DEFAULT 0 CHECK (backup_eligible IN (0, 1)),
    created_at_ms   INTEGER NOT NULL,
    last_used_at_ms INTEGER NOT NULL DEFAULT 0 CHECK (last_used_at_ms >= 0),
    suspended_at_ms INTEGER NOT NULL DEFAULT 0 CHECK (suspended_at_ms >= 0)
) STRICT;

-- The open enrollment code of a person: the proof that lets a person with no
-- second factor enroll the first one. The row keeps the SHA-256 of the code in
-- lower-case hex, never the code. A used or revoked code is deleted.
CREATE TABLE mfa_enrollment_codes (
    id            TEXT    NOT NULL PRIMARY KEY CHECK (substr(id, 1, 4) = 'enc-' AND length(id) <= 128),
    person_id     TEXT    NOT NULL UNIQUE REFERENCES principals (id),
    digest        TEXT    NOT NULL UNIQUE CHECK (length(digest) = 64 AND digest NOT GLOB '*[^0-9a-f]*'),
    created_by    TEXT    NOT NULL CHECK (length(created_by) BETWEEN 1 AND 128 AND created_by <> person_id),
    reason        TEXT    NOT NULL CHECK (length(reason) BETWEEN 1 AND 500),
    created_at_ms INTEGER NOT NULL,
    expires_at_ms INTEGER NOT NULL CHECK (expires_at_ms - created_at_ms BETWEEN 600000 AND 604800000)
) STRICT;

-- A pending sign-in: a person who passed the first method and has not yet
-- passed the second factor. The key is the SHA-256 of the secret in
-- lower-case hex, never the secret. A row lives at most five minutes.
CREATE TABLE mfa_pending_sign_ins (
    digest        TEXT    NOT NULL PRIMARY KEY CHECK (length(digest) = 64 AND digest NOT GLOB '*[^0-9a-f]*'),
    id            TEXT    NOT NULL UNIQUE CHECK (substr(id, 1, 4) = 'psi-' AND length(id) <= 128),
    person_id     TEXT    NOT NULL REFERENCES principals (id),
    method        TEXT    NOT NULL CHECK (method IN ('password', 'ldap')),
    source_ip     TEXT    NOT NULL DEFAULT '' CHECK (length(CAST(source_ip AS BLOB)) <= 64),
    user_agent    TEXT    NOT NULL DEFAULT '' CHECK (length(CAST(user_agent AS BLOB)) <= 512),
    failures      INTEGER NOT NULL DEFAULT 0 CHECK (failures BETWEEN 0 AND 5),
    enrolls_only  INTEGER NOT NULL DEFAULT 0 CHECK (enrolls_only IN (0, 1)),
    created_at_ms INTEGER NOT NULL,
    first_at_ms   INTEGER NOT NULL,
    expires_at_ms INTEGER NOT NULL CHECK (expires_at_ms > created_at_ms AND expires_at_ms - created_at_ms <= 300000)
) STRICT;

-- The recovery codes of a person. A row keeps the SHA-256 of a code in
-- lower-case hex, never the code. A used code is deleted.
CREATE TABLE mfa_recovery_codes (
    person_id TEXT NOT NULL REFERENCES principals (id),
    digest    TEXT NOT NULL CHECK (length(digest) = 64 AND digest NOT GLOB '*[^0-9a-f]*'),
    PRIMARY KEY (person_id, digest)
) STRICT;

-- The TOTP factor of a person: one active factor and at most one pending
-- factor. The sealed secret is the only secret that the row keeps. The
-- bounds of the time columns and of last_step are the end of the year 9999,
-- as a fixed upper limit. The adapters and the restore hold lower limits
-- that depend on the time of the call.
CREATE TABLE mfa_totp_factors (
    id                      TEXT    NOT NULL PRIMARY KEY CHECK (substr(id, 1, 4) = 'tot-' AND length(id) <= 128),
    person_id               TEXT    NOT NULL REFERENCES principals (id),
    sealed                  BLOB    NOT NULL CHECK (length(sealed) BETWEEN 1 AND 4096),
    pending                 INTEGER NOT NULL CHECK (pending IN (0, 1)),
    pending_until_ms        INTEGER NOT NULL DEFAULT 0 CHECK (pending_until_ms BETWEEN 0 AND 253402300799999),
    last_step               INTEGER NOT NULL DEFAULT 0 CHECK (last_step BETWEEN 0 AND 8446743359),
    failures                INTEGER NOT NULL DEFAULT 0 CHECK (failures >= 0),
    locked_until_ms         INTEGER NOT NULL DEFAULT 0 CHECK (locked_until_ms BETWEEN 0 AND 253402300799999),
    disabled                INTEGER NOT NULL DEFAULT 0 CHECK (disabled IN (0, 1)),
    sign_in_failures        INTEGER NOT NULL DEFAULT 0 CHECK (sign_in_failures >= 0),
    sign_in_locked_until_ms INTEGER NOT NULL DEFAULT 0 CHECK (sign_in_locked_until_ms BETWEEN 0 AND 253402300799999)
) STRICT;

-- The reservations of TOTP attempts on the step-up. A reservation ends with
-- its factor.
CREATE TABLE mfa_totp_attempts (
    id             TEXT    NOT NULL PRIMARY KEY CHECK (substr(id, 1, 4) = 'tra-' AND length(id) <= 128),
    person_id      TEXT    NOT NULL REFERENCES principals (id),
    totp_id        TEXT    NOT NULL REFERENCES mfa_totp_factors (id) ON DELETE CASCADE,
    count          INTEGER NOT NULL CHECK (count >= 0),
    at_ms          INTEGER NOT NULL,
    expires_at_ms  INTEGER NOT NULL CHECK (expires_at_ms > at_ms),
    consumed_at_ms INTEGER
) STRICT;

CREATE TABLE principal_session_generations (
    principal_id TEXT    NOT NULL PRIMARY KEY REFERENCES principals (id),
    generation   INTEGER NOT NULL CHECK (generation >= 2)
) STRICT;

CREATE TABLE name_locks (
    scope            TEXT    NOT NULL CHECK (length(scope) BETWEEN 1 AND 32 AND scope NOT GLOB '*[^a-z]*'),
    name             TEXT    NOT NULL CHECK (length(name) BETWEEN 1 AND 256),
    sub              TEXT    NOT NULL DEFAULT '' CHECK (length(sub) <= 256),
    failures         INTEGER NOT NULL DEFAULT 0 CHECK (failures >= 0),
    locked_until_ms  INTEGER NOT NULL DEFAULT 0 CHECK (locked_until_ms >= 0),
    level            INTEGER NOT NULL DEFAULT 0 CHECK (level BETWEEN 0 AND 64),
    last_failure_ms  INTEGER NOT NULL DEFAULT 0 CHECK (last_failure_ms >= 0),
    last_lock_end_ms INTEGER NOT NULL DEFAULT 0 CHECK (last_lock_end_ms >= 0),
    reset_after_ms   INTEGER NOT NULL DEFAULT 0 CHECK (reset_after_ms >= 0),
    PRIMARY KEY (scope, name, sub)
) STRICT;

CREATE TABLE name_lock_key (
    id  INTEGER NOT NULL PRIMARY KEY CHECK (id = 1),
    key BLOB    NOT NULL CHECK (length(key) = 32)
) STRICT;

-- Records of the SAML assertions that a server used. An assertion gives one
-- sign-in only, at every server of the installation and after a restart. The
-- table keeps the SHA-256 of an assertion ID in lower-case hex, never the ID. A
-- record ends at until_ms and refuses nothing at or after it.
CREATE TABLE used_assertions (
    provider_id      TEXT    NOT NULL CHECK (length(provider_id) BETWEEN 1 AND 256),
    assertion_digest TEXT    NOT NULL CHECK (length(assertion_digest) = 64 AND assertion_digest NOT GLOB '*[^0-9a-f]*'),
    until_ms         INTEGER NOT NULL CHECK (until_ms > 0),
    PRIMARY KEY (provider_id, assertion_digest)
) STRICT;

CREATE INDEX used_assertions_until ON used_assertions (until_ms);

-- Records of the CAS tickets that a server used. A ticket gives one sign-in
-- only, at every server of the installation and after a restart. The table
-- keeps the SHA-256 of a ticket in lower-case hex, never the ticket. A record
-- ends at until_ms and refuses nothing at or after it.
CREATE TABLE used_tickets (
    provider_id   TEXT    NOT NULL CHECK (length(provider_id) BETWEEN 1 AND 256),
    ticket_digest TEXT    NOT NULL CHECK (length(ticket_digest) = 64 AND ticket_digest NOT GLOB '*[^0-9a-f]*'),
    until_ms      INTEGER NOT NULL CHECK (until_ms > 0),
    PRIMARY KEY (provider_id, ticket_digest)
) STRICT;

CREATE INDEX used_tickets_until ON used_tickets (until_ms);

-- The last username of an account of a sign-in provider, the classification and
-- the owner. The values are not columns of principals: a lookup of a principal
-- by its ID runs for each request, and a wide row makes the planner of the other
-- dialect leave the primary key. A row with no rule belongs to a person.
CREATE TABLE external_principals (
    principal_id           TEXT    NOT NULL PRIMARY KEY REFERENCES principals (id),
    username               TEXT    NOT NULL CHECK (username <> ''),
    classification_rule_id TEXT    NOT NULL,
    classified_at_ms       INTEGER NOT NULL,
    classified_by          TEXT    NOT NULL,
    owner_id               TEXT    NOT NULL,
    CHECK ((classification_rule_id = '') = (classified_at_ms = 0) AND (classification_rule_id = '') = (classified_by = ''))
) STRICT;

-- The marker "first administrator made": the one fact that closes the route of
-- the one-time code for good. It holds stable IDs only, never names. The IDs
-- have no foreign key on purpose: the marker is history that stays when the
-- person or the grant ends. The table belongs to the backup, so a restore keeps
-- the route closed together with the grants.
CREATE TABLE first_administrator (
    id           INTEGER NOT NULL PRIMARY KEY CHECK (id = 1),
    principal_id TEXT    NOT NULL CHECK (principal_id <> ''),
    grant_id     TEXT    NOT NULL CHECK (grant_id <> ''),
    session_id   TEXT    NOT NULL CHECK (session_id <> ''),
    created_by   TEXT    NOT NULL CHECK (created_by <> ''),
    made_at_ms   INTEGER NOT NULL
) STRICT;

-- The one open code of the first administrator. It holds the SHA-256 digest of
-- the code and never the code. The table has at most one row, so one code is
-- valid at a time. The lifetime is 600000 ms, fixed by a CHECK, so a row with
-- another lifetime cannot exist. A backup leaves the table out and a restore
-- empties it.
CREATE TABLE first_administrator_codes (
    id            INTEGER NOT NULL PRIMARY KEY CHECK (id = 1),
    principal_id  TEXT    NOT NULL CHECK (principal_id <> ''),
    digest        TEXT    NOT NULL CHECK (length(digest) = 64 AND digest NOT GLOB '*[^0-9a-f]*'),
    created_by    TEXT    NOT NULL CHECK (created_by <> ''),
    reason        TEXT    NOT NULL CHECK (reason <> ''),
    created_at_ms INTEGER NOT NULL,
    expires_at_ms INTEGER NOT NULL,
    CHECK (expires_at_ms - created_at_ms = 600000)
) STRICT;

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
    limit_value        INTEGER NOT NULL,
    job_id             TEXT NOT NULL,
    started_by         TEXT NOT NULL,
    newer_version_id   TEXT NOT NULL,
    published_at_ms    INTEGER NOT NULL,
    ended_at_ms        INTEGER NOT NULL,
    attempt_count      INTEGER NOT NULL,
    next_attempt_ms    INTEGER NOT NULL,
    claim_id           TEXT NOT NULL,
    outage_since_ms    INTEGER NOT NULL,
    notified_at_ms     INTEGER NOT NULL,
    PRIMARY KEY (namespace_id, trigger_id, version_id),
    CHECK (outcome IN ('pending', 'started', 'refused', 'canceled', 'superseded', 'expired')),
    CHECK ((outcome = 'started') = (job_id <> '')),
    CHECK ((outcome = 'superseded') = (newer_version_id <> ''))
) STRICT;

-- Links from an account of a Git host to a principal, and the one-time requests
-- that make them. A link and a request belong to the installation, not to a
-- namespace: a person has one principal for every namespace. An account is
-- named by the kind of the Git host, the host name of its API and the stable
-- account ID that the Git host gives. The primary key compares the three
-- columns byte for byte, so IDs that differ only in case are two accounts. The
-- login is text for a person to read and is never compared. A link goes away
-- with its principal, in the same transaction as the end of the principal.
CREATE TABLE forge_account_links (
    kind         TEXT NOT NULL CHECK (kind IN ('github', 'gitlab')),
    host         TEXT NOT NULL,
    account_id   TEXT NOT NULL,
    login        TEXT NOT NULL,
    principal_id TEXT NOT NULL REFERENCES principals (id),
    linked_at_ms INTEGER NOT NULL,
    PRIMARY KEY (kind, host, account_id)
) STRICT;

-- A request holds the SHA-256 of its one-time token and never the token. The
-- principal is the person who started it. The proved_* columns hold the account
-- that a signed event of the Git host named, and proved_at_ms is 0 until then.
-- used_at_ms is 0 until the person accepts. A request is good for 5 minutes from
-- created_at_ms.
CREATE TABLE forge_link_requests (
    token_sha256       TEXT NOT NULL PRIMARY KEY CHECK (length(token_sha256) = 64),
    principal_id       TEXT NOT NULL REFERENCES principals (id),
    created_at_ms      INTEGER NOT NULL,
    expires_at_ms      INTEGER NOT NULL,
    proved_kind        TEXT NOT NULL,
    proved_host        TEXT NOT NULL,
    proved_account_id  TEXT NOT NULL,
    proved_login       TEXT NOT NULL,
    proved_delivery_id TEXT NOT NULL,
    proved_at_ms       INTEGER NOT NULL,
    used_at_ms         INTEGER NOT NULL,
    CHECK (expires_at_ms > created_at_ms AND proved_at_ms >= 0 AND used_at_ms >= 0)
) STRICT;

CREATE TABLE gate_objects (
    namespace_id  TEXT NOT NULL,
    scope_key     TEXT NOT NULL,
    kind          TEXT NOT NULL,
    id            TEXT NOT NULL,
    level         TEXT NOT NULL,
    unit_id       TEXT NOT NULL,
    version       INTEGER NOT NULL,
    body          TEXT NOT NULL,
    updated_at_ms INTEGER NOT NULL,
    PRIMARY KEY (namespace_id, scope_key, kind, id),
    CHECK (kind IN ('gate', 'access-limit', 'approval-rule', 'ownership-rule', 'path-set',
                    'approval-default', 'carry-over')),
    CHECK (level IN ('installation', 'namespace', 'collection', 'unit')),
    CHECK ((level = 'unit') = (unit_id <> '')),
    CHECK (level <> 'unit' OR scope_key = 'unit/' || unit_id),
    CHECK (version >= 1)
) STRICT;

CREATE TABLE gate_references (
    ref_kind     TEXT NOT NULL,
    ref_id       TEXT NOT NULL,
    namespace_id TEXT NOT NULL,
    scope_key    TEXT NOT NULL,
    owner_kind   TEXT NOT NULL,
    owner_id     TEXT NOT NULL,
    PRIMARY KEY (ref_kind, ref_id, namespace_id, scope_key, owner_kind, owner_id),
    FOREIGN KEY (namespace_id, scope_key, owner_kind, owner_id)
        REFERENCES gate_objects (namespace_id, scope_key, kind, id) ON DELETE CASCADE,
    CHECK (ref_kind IN ('approval-rule', 'path-set'))
) STRICT;

-- Sweep targets and sweeps. A target names a runner pool of its namespace and
-- the account scopes that a sweep reads. A sweep is one run of a target, or one
-- state check of the namespace. A target holds no time of its own: the audit
-- entry of each change holds the time. A target has a stable ID, and a sweep
-- stores that ID in target_id, so a target that a person deletes and creates
-- again with the same name takes over no sweep. A sweep keeps the name of its
-- target as a label, and keeps both after the delete of the target, because a
-- sweep is history; target_id is empty for a state check. Times are Unix
-- milliseconds, and a zero in ended_at_ms means that the sweep did not end.
CREATE TABLE unmanaged_targets (
    id           TEXT    NOT NULL UNIQUE,
    namespace_id TEXT    NOT NULL REFERENCES namespaces (id),
    name         TEXT    NOT NULL,
    pool_id      TEXT    NOT NULL REFERENCES runner_pools (id),
    scopes_json  TEXT    NOT NULL,
    command_json TEXT    NOT NULL,
    every_ms     INTEGER NOT NULL CHECK (every_ms >= 0),
    timeout_ms   INTEGER NOT NULL CHECK (timeout_ms >= 0),
    enabled      INTEGER NOT NULL CHECK (enabled IN (0, 1)),
    PRIMARY KEY (namespace_id, name)
) STRICT;

CREATE TABLE unmanaged_scans (
    id            TEXT    NOT NULL PRIMARY KEY,
    namespace_id  TEXT    NOT NULL REFERENCES namespaces (id),
    seq           INTEGER NOT NULL CHECK (seq >= 1),
    target        TEXT    NOT NULL,
    target_id     TEXT    NOT NULL,
    kind          TEXT    NOT NULL CHECK (kind IN ('cloud', 'state')),
    status        TEXT    NOT NULL CHECK (status IN ('queued', 'dispatched', 'running', 'matching',
                                                     'succeeded', 'failed', 'canceled', 'expired')),
    started_by    TEXT    NOT NULL,
    reason        TEXT    NOT NULL,
    scopes_json   TEXT    NOT NULL,
    counts_json   TEXT    NOT NULL,
    report_key    TEXT    NOT NULL DEFAULT '',
    created_at_ms INTEGER NOT NULL,
    ended_at_ms   INTEGER NOT NULL,
    UNIQUE (namespace_id, seq)
) STRICT;

CREATE INDEX stack_tags_name_value ON stack_tags (name, value, stack_id);

CREATE UNIQUE INDEX source_snapshots_live ON source_snapshots (namespace_id, snapshot_key)
    WHERE state IN ('fetching', 'ready');

CREATE INDEX source_snapshot_jobs_job ON source_snapshot_jobs (job_id);

CREATE UNIQUE INDEX stacks_id ON stacks (id);

CREATE UNIQUE INDEX updates_one_running ON updates (stack_id)
WHERE status = 'running' AND dry_run = 0 AND kind <> 'preview';

CREATE INDEX updates_history ON updates (stack_id, version)
WHERE status <> 'not started' AND dry_run = 0 AND kind <> 'preview';

CREATE INDEX checkpoint_supersedes_age ON checkpoint_supersedes (stack_id, superseded_at_ms);

CREATE INDEX inventory_unit_id ON inventory (unit_id);

CREATE INDEX state_versions_workspace_id ON state_versions (workspace_id);

CREATE INDEX state_versions_workspace_finalized ON state_versions (workspace_id, finalized_at_ms DESC);

CREATE INDEX agent_sponsor_sponsor ON agent_sponsor (sponsor_id);

CREATE UNIQUE INDEX principals_subject ON principals (subject) WHERE deleted_at_ms IS NULL;

CREATE UNIQUE INDEX principal_groups_name_key ON principal_groups (name_key) WHERE deleted_at_ms IS NULL;

CREATE UNIQUE INDEX group_members_current ON group_members (group_id, principal_id) WHERE removed_at_ms IS NULL;

CREATE INDEX group_members_principal ON group_members (principal_id) WHERE removed_at_ms IS NULL;

CREATE INDEX member_removals_source ON member_removals (source_kind, source_id, at_ms);

CREATE INDEX audit_entries_ns_object ON audit_entries (namespace, object_id, sequence DESC);

CREATE INDEX audit_entries_ns_time ON audit_entries (namespace, at_ms DESC, sequence DESC);

CREATE INDEX inventory_deleted_namespace ON inventory_deleted (namespace, tool, name);

CREATE INDEX inventory_deleted_namespace_unit_id ON inventory_deleted (namespace, unit_id);

CREATE UNIQUE INDEX access_tokens_digest ON access_tokens (digest);

CREATE INDEX access_tokens_created ON access_tokens (created_at_ms DESC, id DESC);

CREATE INDEX access_tokens_principal ON access_tokens (principal_id, created_at_ms DESC, id DESC);

CREATE UNIQUE INDEX roles_name_key ON roles (name_key) WHERE deleted_at_ms IS NULL;

CREATE UNIQUE INDEX grants_current ON grants (subject, role, target) WHERE revoked_at_ms IS NULL;

CREATE INDEX grants_target ON grants (target, subject, role) WHERE revoked_at_ms IS NULL;

CREATE INDEX grants_role ON grants (role) WHERE revoked_at_ms IS NULL;

CREATE INDEX grants_holder ON grants (subject_kind, subject_id) WHERE revoked_at_ms IS NULL;

CREATE INDEX inventory_deleted_purge_after ON inventory_deleted (purge_after_ms, tool, unit_id);

CREATE INDEX collection_members_collection ON collection_members (namespace, collection_key);

CREATE INDEX session_keys_open ON session_keys (created_at_ms DESC, id DESC) WHERE retired_at_ms IS NULL;

CREATE UNIQUE INDEX sessions_digest ON sessions (digest);

CREATE INDEX sessions_principal ON sessions (principal_id, created_at_ms DESC, id DESC);

CREATE UNIQUE INDEX sign_in_providers_directory_url ON sign_in_providers (directory_url) WHERE directory_url <> '';
CREATE INDEX blob_purges_age ON blob_purges (purged_at_ms, tool, unit_id);

CREATE INDEX principals_namespace ON principals (namespace_id, subject) WHERE deleted_at_ms IS NULL;

CREATE UNIQUE INDEX principals_namespace_name ON principals (namespace_id, COALESCE(name, subject))
    WHERE deleted_at_ms IS NULL AND namespace_id IS NOT NULL;

CREATE UNIQUE INDEX backups_one_running ON backups ((state = 'running'))
    WHERE state = 'running';

CREATE UNIQUE INDEX restores_one_running ON restores ((state IN ('checking', 'applying')))
    WHERE state IN ('checking', 'applying');

CREATE INDEX durable_operations_open ON durable_operations (created_at_ms, id)
    WHERE state IN ('pending', 'running');

CREATE INDEX durable_operations_open_kind ON durable_operations (kind, created_at_ms, id)
    WHERE state IN ('pending', 'running');

CREATE INDEX durable_operations_created ON durable_operations (created_at_ms, id);

CREATE INDEX sign_in_failures_window_end ON sign_in_failures (window_end_ms);

CREATE UNIQUE INDEX namespaces_id ON namespaces (id);

CREATE INDEX object_context_owners_entry
    ON object_context_owners (namespace_id, object_kind, object_id, resource_key, source);

CREATE INDEX inventory_changes_unit ON inventory_changes (namespace_id, tool, unit_id, seq, at_ms);

CREATE UNIQUE INDEX break_glass_reviews_use ON break_glass_reviews (use_kind, use_ref);

CREATE INDEX break_glass_reviews_due ON break_glass_reviews (state, next_notice_at_ms);

CREATE UNIQUE INDEX gate_break_glass_passes_record ON gate_break_glass_passes (namespace_id, record_id);

CREATE INDEX gate_records_change ON gate_records (namespace_id, change_kind, change_id, at_ms, id);

CREATE INDEX gate_records_point ON gate_records (namespace_id, point, at_ms, id);

CREATE INDEX gate_records_refusal ON gate_records (namespace_id, refusal_key, last_at_ms) WHERE refusal_key <> '';

CREATE INDEX imports_created ON imports (namespace_id, created_at_ms, id);

CREATE INDEX import_ledger_order ON import_ledger (namespace_id, import_id, import_unit_id, committed_at_ms, version);

CREATE INDEX inventory_labels_namespace ON inventory_labels (namespace, unit_id);

CREATE INDEX profile_attachments_profile ON profile_attachments (namespace_id, profile_id);

CREATE INDEX profile_labels_key ON profile_labels (namespace_id, label_key, label_value);

CREATE INDEX profile_open_sessions_expiry ON profile_open_sessions (expires_at_ms);

CREATE INDEX profile_references_target ON profile_references (namespace_id, target_id);

CREATE UNIQUE INDEX profiles_live_name ON profiles (namespace_id, name) WHERE deleted_at_ms = 0;

CREATE INDEX profiles_purge_after ON profiles (purge_after_ms) WHERE deleted_at_ms <> 0;

CREATE INDEX runner_join_tokens_pool ON runner_join_tokens (pool_id, created_at_ms, id);

CREATE UNIQUE INDEX runners_name ON runners (pool_id, name) WHERE retired_at_ms = 0;

CREATE INDEX runner_nonces_expiry ON runner_nonces (expires_at_ms);

CREATE INDEX workspace_resource_changes_address ON workspace_resource_changes (workspace_id, address, ordinal DESC);

CREATE INDEX idempotency_records_created ON idempotency_records (created_at_ms);

CREATE INDEX durable_heartbeats_at ON durable_heartbeats (at_ms);

CREATE INDEX manual_locks_namespace ON manual_locks (namespace);

CREATE UNIQUE INDEX jobs_one_change ON jobs (unit_id)
    WHERE current_changes = 1 AND state IN ('dispatched', 'running', 'canceling');

CREATE UNIQUE INDEX jobs_key ON jobs (namespace_id, idempotency_key)
    WHERE idempotency_key <> '';

CREATE UNIQUE INDEX jobs_list ON jobs (namespace_id, seq);

CREATE INDEX jobs_unit ON jobs (unit_id, seq);

CREATE INDEX jobs_open ON jobs (namespace_id, state)
    WHERE state NOT IN ('succeeded', 'failed', 'canceled', 'rejected', 'expired', 'blocked');

CREATE INDEX job_freezes_namespace ON job_freezes (namespace_id, starts_at_ms);

CREATE UNIQUE INDEX job_freezes_one_open ON job_freezes (namespace_id)
    WHERE ends_at_ms = 0;

CREATE UNIQUE INDEX saved_views_owner_name ON saved_views (namespace_id, owner, name);

CREATE INDEX saved_views_owner ON saved_views (owner);

CREATE INDEX git_host_installations_namespace ON git_host_installations (namespace_id);

CREATE UNIQUE INDEX git_host_connections_installation ON git_host_connections (namespace_id, kind, installation_id);

CREATE UNIQUE INDEX git_host_connections_default ON git_host_connections (namespace_id) WHERE is_default = 1;

CREATE INDEX git_host_event_receipts_received ON git_host_event_receipts (received_at_ms);

CREATE UNIQUE INDEX item_keys_item ON item_keys (namespace_id, scope_id, kind, item);

CREATE INDEX item_keys_scope ON item_keys (namespace_id, scope_id, id);

CREATE INDEX item_keys_wrapper ON item_keys (wrapper_id) WHERE shredded_at_ms = 0;

CREATE INDEX job_plans_expiry ON job_plans (namespace_id, expires_at_ms, id) WHERE expires_at_ms > 0;

CREATE INDEX job_plans_job ON job_plans (job_id);

CREATE INDEX job_logs_expiry ON job_logs (namespace_id, expires_at_ms, id) WHERE expires_at_ms > 0;

CREATE INDEX job_logs_job ON job_logs (job_id);

CREATE UNIQUE INDEX drift_results_job ON drift_results (job_id);

CREATE INDEX drift_results_namespace ON drift_results (namespace_id);

CREATE INDEX follows_deliveries_due ON follows_deliveries (namespace_id, next_attempt_ms) WHERE outcome = 'pending';

CREATE INDEX follows_deliveries_ended ON follows_deliveries (namespace_id, ended_at_ms)
    WHERE outcome IN ('refused', 'canceled', 'superseded', 'expired');

CREATE INDEX follows_deliveries_latest ON follows_deliveries
    (namespace_id, trigger_id, published_at_ms DESC, version_id DESC);

CREATE INDEX follows_deliveries_source ON follows_deliveries (namespace_id, source_unit_id) WHERE outcome = 'pending';

-- The links of one principal, for the list of a person.
CREATE INDEX forge_account_links_principal ON forge_account_links (principal_id);

-- The open and the expired requests of one principal, for the limit and the clean-up.
CREATE INDEX forge_link_requests_principal ON forge_link_requests (principal_id, expires_at_ms);

CREATE INDEX inventory_namespace_unit_id ON inventory (namespace, unit_id);

-- The units that a lock holds, in the order of the unit list. The locked filter
-- of the unit list reads this index first, so the cost follows the count of
-- locked units and not the count of units. The predicate is the lock test of
-- the filter.
CREATE INDEX inventory_locked ON inventory (namespace, unit_id) WHERE (COALESCE(lock_holder, '') <> '' OR lock_since_ms IS NOT NULL OR COALESCE(lock_operation, '') <> '');

CREATE INDEX inventory_labels_value ON inventory_labels (namespace, label_key, label_value, unit_id);

-- The partial index holds the live rows alone (deleted_at_ms IS NULL), so the
-- deleted workspaces are not in it. A list of the live workspaces of a
-- namespace walks the index in name order, and the offset pagination of the
-- list skips index entries and reads no deleted row. The unique constraint on
-- (namespace, name) has no predicate, so it covers the deleted rows too. A
-- soft delete moves the name to deleted_name and sets name to "deleted:" plus
-- the ID, so the deleted row keeps an entry in that index. That index holds
-- the deleted entries with the live ones, so a walk of it reads the deleted
-- rows to skip them. It cannot give the same live-only walk.
CREATE INDEX workspaces_live_name ON workspaces (namespace, name) WHERE deleted_at_ms IS NULL;

CREATE INDEX triggers_unit ON triggers (namespace_id, unit_tool, unit_id);

CREATE INDEX triggers_source ON triggers (namespace_id, source_tool, source_unit_id)
    WHERE kind = 'follows' AND enabled = 1;

CREATE UNIQUE INDEX trust_rules_name ON trust_rules (namespace, name);

CREATE INDEX trust_rules_principal ON trust_rules (principal_id);

CREATE INDEX trust_rules_spiffe ON trust_rules (namespace, bundle_id, spiffe_id_pattern);

CREATE UNIQUE INDEX self_service_blueprint_versions_draft ON self_service_blueprint_versions (namespace_id, name, draft_version);

CREATE INDEX self_service_requests_namespace_id ON self_service_requests (namespace_id, id);

CREATE UNIQUE INDEX self_service_requests_unit ON self_service_requests (unit_id) WHERE (unit_id <> '');

CREATE UNIQUE INDEX self_service_revisions_in_flight ON self_service_revisions (request_id) WHERE (state IN ('accepted', 'queued', 'awaiting-approval', 'running', 'awaiting-merge', 'awaiting-state'));

CREATE INDEX self_service_revisions_reservation ON self_service_revisions (reservation_id) WHERE (reservation_id <> '');

CREATE UNIQUE INDEX store_checks_one_running ON store_checks ((state = 'running')) WHERE state = 'running';

CREATE INDEX store_checks_target_ended ON store_checks (target, ended_at_ms);

CREATE INDEX store_checks_started_at_ms ON store_checks (started_at_ms DESC);

CREATE UNIQUE INDEX issuer_keys_one_active ON issuer_keys (namespace_id) WHERE state = 'active';

CREATE UNIQUE INDEX issuer_keys_one_next ON issuer_keys (namespace_id) WHERE state = 'next';

CREATE INDEX notification_sinks_scope ON notification_sinks (scope, id);

CREATE INDEX notification_sink_secrets_sink ON notification_sink_secrets (scope, sink_id, position);

CREATE INDEX notification_subscriptions_scope ON notification_subscriptions (scope, id);

CREATE INDEX notification_subscriptions_sink ON notification_subscriptions (scope, sink_id);

CREATE INDEX notification_deliveries_due ON notification_deliveries (scope, next_at_ms, id) WHERE state = 'pending';

CREATE INDEX notification_deliveries_subscription ON notification_deliveries (scope, subscription_id, created_at_ms DESC, id DESC);

CREATE INDEX unit_settings_namespace ON unit_settings (namespace_id);

CREATE INDEX placement_rules_order ON placement_rules (namespace, position);

CREATE INDEX local_user_resets_expiry ON local_user_resets (expires_at_ms);

CREATE INDEX passkey_challenges_expiry ON passkey_challenges (expires_at_ms);

CREATE INDEX passkeys_principal ON passkeys (principal_id, created_at_ms, id);
CREATE UNIQUE INDEX mfa_totp_factors_active ON mfa_totp_factors (person_id) WHERE pending = 0;
CREATE UNIQUE INDEX mfa_totp_factors_pending ON mfa_totp_factors (person_id) WHERE pending = 1;
CREATE INDEX mfa_totp_attempts_totp ON mfa_totp_attempts (totp_id);
CREATE INDEX mfa_enrollment_codes_expiry ON mfa_enrollment_codes (expires_at_ms);
CREATE INDEX mfa_pending_sign_ins_expiry ON mfa_pending_sign_ins (expires_at_ms);

CREATE INDEX gate_objects_kind_id ON gate_objects (kind, id);

CREATE INDEX gate_objects_namespace ON gate_objects (namespace_id, level);

CREATE INDEX gate_objects_unit ON gate_objects (namespace_id, unit_id);

CREATE INDEX gate_references_owner ON gate_references (namespace_id, scope_key, owner_kind, owner_id);

CREATE INDEX quota_reservation_keys_key ON quota_reservation_keys (namespace_id, blueprint, kind, scope);

CREATE INDEX quota_requests_window ON quota_requests (namespace_id, blueprint, kind, scope, at_ms);

CREATE INDEX unmanaged_scans_target ON unmanaged_scans (namespace_id, target_id, seq DESC);

CREATE TRIGGER namespaces_id_insert BEFORE INSERT ON namespaces
WHEN NEW.id NOT GLOB 'ns-?*'
BEGIN
    SELECT RAISE(ABORT, 'namespace id must start with ns- and name the namespace');
END;

CREATE TRIGGER namespaces_id_update BEFORE UPDATE OF id ON namespaces
WHEN NEW.id NOT GLOB 'ns-?*'
BEGIN
    SELECT RAISE(ABORT, 'namespace id must start with ns- and name the namespace');
END;

INSERT INTO installation (id, state, kind) VALUES (1, 'normal', NULL);

INSERT INTO access_token_policy (id, max_lifetime_ms, inactivity_ms, disable_tokens, disable_accounts, disable_break_glass, updated_at_ms, exchange_lifetime_ms) VALUES (1, 31536000000, 7776000000, 1, 1, 0, 0, 3600000);

INSERT INTO session_policy (id, idle_ms, max_length_ms, updated_at_ms, token_freshness_ms) VALUES (1, 900000, 43200000, 0, NULL);

INSERT INTO audit_chain_state (id, state, changed_at_ms, changed_by, pending, entered_maintenance, log_replaced, migrating_at_ms) VALUES (1, 'on', 0, '', 0, 0, 0, 0);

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
