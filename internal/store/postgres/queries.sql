-- name: CreateNamespace :execrows
INSERT INTO namespaces (name, primary_installation, failover_version, created_at_ms, id)
SELECT sqlc.arg(name)::text, sqlc.arg(primary_installation)::text, sqlc.arg(failover_version)::bigint,
    sqlc.arg(created_at_ms)::bigint, sqlc.arg(id)::text
WHERE sqlc.arg(failover_version)::bigint >= (SELECT i.failover_version_floor FROM installation AS i WHERE i.id = 1)
ON CONFLICT DO NOTHING;

-- name: GetFailoverVersionFloor :one
SELECT failover_version_floor FROM installation WHERE id = 1;

-- name: GetNamespace :one
SELECT name, primary_installation, failover_version, created_at_ms, allow_forced_writes, allow_unlocked_writes, id
FROM namespaces
WHERE name = $1;

-- name: ListNamespaces :many
SELECT name, primary_installation, failover_version, created_at_ms, allow_forced_writes, allow_unlocked_writes, id
FROM namespaces
ORDER BY name;

-- name: PageNamespaces :many
-- Pages every namespace except the left-out ones.
SELECT name, primary_installation, failover_version, created_at_ms, allow_forced_writes, allow_unlocked_writes, id
FROM namespaces
WHERE name > sqlc.arg('after') AND name <> ALL(sqlc.arg('left_out')::text[])
ORDER BY name
LIMIT sqlc.arg('lim');

-- name: PageNamespacesByNames :many
SELECT name, primary_installation, failover_version, created_at_ms, allow_forced_writes, allow_unlocked_writes, id
FROM namespaces
WHERE name > sqlc.arg('after') AND name = ANY(sqlc.arg('names')::text[])
ORDER BY name
LIMIT sqlc.arg('lim');

-- name: CountNamespaces :one
-- Counts every namespace except the left-out ones.
SELECT COUNT(*)
FROM namespaces
WHERE name <> ALL(sqlc.arg('left_out')::text[]);

-- name: CountNamespacesByNames :one
SELECT COUNT(*)
FROM namespaces
WHERE name = ANY(sqlc.arg('names')::text[]);

-- name: SetNamespaceOverrides :execrows
-- Replaces the override switches of one namespace (ADR 44, decision 6).
UPDATE namespaces
SET allow_forced_writes = $1, allow_unlocked_writes = $2
WHERE name = $3;

-- name: GetNamespaceIPAllowlist :one
-- Reads the IP allowlist of one namespace from the setting
-- ipAllowlist.namespace of its settings: empty when the namespace has no
-- list. No row means that no namespace has the name.
SELECT COALESCE(s.value, '')::text AS ip_allowlist
FROM namespaces AS n
LEFT JOIN settings AS s ON s.scope_id = n.id AND s.key = 'ipAllowlist.namespace'
WHERE n.name = $1;

-- name: NamespacesWithList :many
-- Lists the namespaces that have an IP allowlist (the setting
-- ipAllowlist.namespace), with the list, at most lim of them.
SELECT n.name, s.value AS ip_allowlist
FROM settings AS s
JOIN namespaces AS n ON n.id = s.scope_id
WHERE s.key = 'ipAllowlist.namespace' AND s.value <> ''
ORDER BY n.name
LIMIT sqlc.arg('lim');

-- name: GetNamespaceOutputSharingDefault :one
SELECT output_sharing_default
FROM namespaces
WHERE name = $1;

-- name: SetNamespaceOutputSharingDefault :execrows
-- Replaces the output sharing setting of one namespace.
UPDATE namespaces
SET output_sharing_default = $1
WHERE name = $2;

-- name: CountOutputSharingRulesOfProducer :one
-- The rules of one producer, for the limit. The caller counts in the
-- transaction of the write.
SELECT COUNT(*)
FROM output_sharing_rules
WHERE namespace = sqlc.arg(namespace) AND producer_kind = sqlc.arg(producer_kind)
    AND producer_id = sqlc.arg(producer_id);

-- name: DeleteOutputSharingRule :execrows
-- Removes the rule only when its producer is the producer of the call, and only
-- at the version that the caller read. So the audit entry names what the removed
-- rule shared.
DELETE FROM output_sharing_rules
WHERE namespace = sqlc.arg(namespace) AND id = sqlc.arg(id)
    AND producer_kind = sqlc.arg(producer_kind) AND producer_id = sqlc.arg(producer_id)
    AND version = sqlc.arg(version);

-- name: DeleteOutputSharingRuleOutputs :exec
-- Removes each output that the rule names, before a new selection.
DELETE FROM output_sharing_rule_outputs
WHERE namespace = sqlc.arg(namespace) AND rule_id = sqlc.arg(rule_id);

-- name: DeleteOutputSharingRulesOfCollection :many
-- Remove rules of this namespace that name the collection by stable ID.
DELETE FROM output_sharing_rules
WHERE namespace = sqlc.arg(namespace)
    AND ((producer_kind = 'collection' AND producer_id = sqlc.arg(collection_id))
        OR (consumer_kind = 'collection' AND consumer_namespace = namespace AND consumer_id = sqlc.arg(collection_id)))
RETURNING namespace, id;

-- name: DeleteOutputSharingRulesOfUnit :many
-- Remove rules of this namespace that name the unit by stable ID.
DELETE FROM output_sharing_rules
WHERE namespace = sqlc.arg(namespace)
    AND ((producer_kind = 'unit' AND producer_id = sqlc.arg(unit_id))
        OR (consumer_kind = 'unit' AND consumer_namespace = namespace AND consumer_id = sqlc.arg(unit_id)))
RETURNING namespace, id;

-- name: ExistsOutputSharingCollection :one
-- Whether the namespace holds a collection with the stable ID.
SELECT EXISTS (SELECT 1 FROM collections WHERE namespace = sqlc.arg(namespace) AND id = sqlc.arg(id));

-- name: ExistsOutputSharingUnit :one
-- Whether the namespace holds a unit with the stable ID.
SELECT EXISTS (SELECT 1 FROM inventory WHERE namespace = sqlc.arg(namespace) AND unit_id = sqlc.arg(id));

-- name: GetOutputSharingRule :one
-- One rule by ID, when its producer is the producer of the call. The producer
-- names are the names that its stable ID has now.
-- Each output of the rule is p (plain) or s (secret) and the bytes of its name
-- in hexadecimal, with a comma between two outputs.
SELECT r.id, r.producer_kind, r.producer_id, r.consumer_kind, r.consumer_namespace, r.consumer_id,
    r.created_by, r.created_at_ms, CAST(CAST(r.shares_each_plain AS INTEGER) AS BIGINT) AS shares_each_plain, r.version,
    CAST(COALESCE((
        SELECT string_agg(CASE WHEN o.secret THEN 's' ELSE 'p' END || encode(convert_to(o.name, 'UTF8'), 'hex'), ',')
        FROM output_sharing_rule_outputs AS o
        WHERE o.namespace = r.namespace AND o.rule_id = r.id
    ), '') AS TEXT) AS outputs,
    COALESCE(pu.tool, ''::text)::text AS producer_unit_tool,
    COALESCE(pu.name, ''::text)::text AS producer_unit_name,
    COALESCE(pc.name, ''::text)::text AS producer_collection_name
FROM output_sharing_rules AS r
LEFT JOIN inventory AS pu
    ON r.producer_kind = 'unit' AND pu.namespace = r.namespace AND pu.unit_id = r.producer_id
LEFT JOIN collections AS pc
    ON r.producer_kind = 'collection' AND pc.namespace = r.namespace AND pc.id = r.producer_id
WHERE r.namespace = sqlc.arg(namespace) AND r.id = sqlc.arg(id)
    AND r.producer_kind = sqlc.arg(producer_kind) AND r.producer_id = sqlc.arg(producer_id);

-- name: InsertOutputSharingRule :execrows
-- The caller checks the fence, the limit and the objects in the same
-- transaction. A rule with the same producer and consumer is not written.
INSERT INTO output_sharing_rules (
    namespace, id, producer_kind, producer_id, consumer_kind, consumer_namespace, consumer_id,
    created_by, created_at_ms, shares_each_plain, version
) VALUES (
    sqlc.arg(namespace), sqlc.arg(id), sqlc.arg(producer_kind), sqlc.arg(producer_id), sqlc.arg(consumer_kind),
    sqlc.arg(consumer_namespace), sqlc.arg(consumer_id), sqlc.arg(created_by), sqlc.arg(created_at_ms),
    CAST(sqlc.arg(shares_each_plain) AS BIGINT) = 1, 1
)
ON CONFLICT DO NOTHING;

-- name: InsertOutputSharingRuleOutput :exec
INSERT INTO output_sharing_rule_outputs (namespace, rule_id, name, secret)
VALUES (sqlc.arg(namespace), sqlc.arg(rule_id), sqlc.arg(name), sqlc.arg(secret));

-- name: ListOutputSharingRulesOfProducer :many
-- The rules whose producer is exactly the producer of the call, ordered by ID.
SELECT r.id, r.producer_kind, r.producer_id, r.consumer_kind, r.consumer_namespace, r.consumer_id,
    r.created_by, r.created_at_ms, CAST(CAST(r.shares_each_plain AS INTEGER) AS BIGINT) AS shares_each_plain, r.version,
    CAST(COALESCE((
        SELECT string_agg(CASE WHEN o.secret THEN 's' ELSE 'p' END || encode(convert_to(o.name, 'UTF8'), 'hex'), ',')
        FROM output_sharing_rule_outputs AS o
        WHERE o.namespace = r.namespace AND o.rule_id = r.id
    ), '') AS TEXT) AS outputs,
    COALESCE(pu.tool, ''::text)::text AS producer_unit_tool,
    COALESCE(pu.name, ''::text)::text AS producer_unit_name,
    COALESCE(pc.name, ''::text)::text AS producer_collection_name
FROM output_sharing_rules AS r
LEFT JOIN inventory AS pu
    ON r.producer_kind = 'unit' AND pu.namespace = r.namespace AND pu.unit_id = r.producer_id
LEFT JOIN collections AS pc
    ON r.producer_kind = 'collection' AND pc.namespace = r.namespace AND pc.id = r.producer_id
WHERE r.namespace = sqlc.arg(namespace) AND r.producer_kind = sqlc.arg(producer_kind)
    AND r.producer_id = sqlc.arg(producer_id)
ORDER BY r.id;

-- name: ListOutputSharingRulesThatCover :many
-- The rules of the producer namespace that cover the producer unit, the
-- collection of the unit or the namespace, and name the consumer. A consumer
-- matches by stable ID in the producer namespace. A name never matches.
SELECT r.id, r.producer_kind, r.producer_id, r.consumer_kind, r.consumer_namespace, r.consumer_id,
    r.created_by, r.created_at_ms, CAST(CAST(r.shares_each_plain AS INTEGER) AS BIGINT) AS shares_each_plain, r.version,
    CAST(COALESCE((
        SELECT string_agg(CASE WHEN o.secret THEN 's' ELSE 'p' END || encode(convert_to(o.name, 'UTF8'), 'hex'), ',')
        FROM output_sharing_rule_outputs AS o
        WHERE o.namespace = r.namespace AND o.rule_id = r.id
    ), '') AS TEXT) AS outputs,
    COALESCE(pu.tool, ''::text)::text AS producer_unit_tool,
    COALESCE(pu.name, ''::text)::text AS producer_unit_name,
    COALESCE(pc.name, ''::text)::text AS producer_collection_name
FROM output_sharing_rules AS r
LEFT JOIN inventory AS pu
    ON r.producer_kind = 'unit' AND pu.namespace = r.namespace AND pu.unit_id = r.producer_id
LEFT JOIN collections AS pc
    ON r.producer_kind = 'collection' AND pc.namespace = r.namespace AND pc.id = r.producer_id
WHERE r.namespace = sqlc.arg(namespace)
    AND ((r.producer_kind = 'unit' AND r.producer_id = sqlc.arg(producer_unit_id))
        OR (r.producer_kind = 'collection' AND sqlc.arg(producer_collection_id)::text <> ''
            AND r.producer_id = sqlc.arg(producer_collection_id))
        OR r.producer_kind = 'namespace')
    AND r.consumer_namespace = r.namespace
    AND r.consumer_namespace = sqlc.arg(consumer_namespace)
    AND (r.consumer_kind = 'namespace'
        OR (r.consumer_kind = 'unit' AND r.consumer_id = sqlc.arg(consumer_unit_id))
        OR (r.consumer_kind = 'collection' AND sqlc.arg(consumer_collection_id)::text <> ''
            AND r.consumer_id = sqlc.arg(consumer_collection_id)))
ORDER BY r.id;

-- name: UpdateOutputSharingRuleSelection :execrows
-- Changes the rule only at the version that the caller read, and only when its
-- producer is the producer of the call.
-- Defense in depth: the store reads the rule of this producer first. The producer
-- stays in the condition so that a new caller cannot change a rule of another
-- producer.
UPDATE output_sharing_rules
SET shares_each_plain = CAST(sqlc.arg(shares_each_plain) AS BIGINT) = 1, version = version + 1
WHERE namespace = sqlc.arg(namespace) AND id = sqlc.arg(id)
    AND producer_kind = sqlc.arg(producer_kind) AND producer_id = sqlc.arg(producer_id)
    AND version = sqlc.arg(version);

-- name: GetNamespaceSourceFilter :one
SELECT source_filter
FROM namespaces
WHERE name = $1;

-- name: SetNamespaceSourceFilter :execrows
-- Replaces the source filter of one namespace.
UPDATE namespaces
SET source_filter = $1
WHERE name = $2;

-- name: GetNamespaceForShare :one
-- Reads the namespace row with a shared lock. A switch change waits for the
-- transaction that reads it, so the switch it reads is the one that commits.
SELECT name, primary_installation, failover_version, created_at_ms, allow_forced_writes, allow_unlocked_writes, id
FROM namespaces
WHERE name = $1
FOR SHARE;

-- name: DeleteSourceSnapshot :exec
DELETE FROM source_snapshots WHERE id = sqlc.arg(id);

-- name: DeleteSourceSnapshotJobs :exec
DELETE FROM source_snapshot_jobs WHERE snapshot_id = sqlc.arg(snapshot_id);

-- name: MoveSourceSnapshot :execrows
-- Moves a snapshot from one state to another one.
UPDATE source_snapshots
SET state = sqlc.arg(state), pack_blob = sqlc.arg(pack_blob), pack_sha256 = sqlc.arg(pack_sha256),
    pack_size = sqlc.arg(pack_size), reason = sqlc.arg(reason), ended_at_ms = sqlc.arg(ended_at_ms)
WHERE id = sqlc.arg(id) AND state = sqlc.arg(from_state);

-- name: LockLiveSourceSnapshot :one
-- Locks the live snapshot of a namespace with a key. The index
-- source_snapshots_live holds at most one. The caller reads the row with a second
-- statement: a statement that waited for the lock still sees the operation of
-- the fetch as it was before the wait.
SELECT s.id
FROM source_snapshots AS s
JOIN namespaces AS n ON n.id = s.namespace_id
WHERE n.name = sqlc.arg(namespace) AND s.snapshot_key = sqlc.arg(snapshot_key) AND s.state IN ('fetching', 'ready')
FOR UPDATE OF s;

-- name: GetSourceSnapshot :one
SELECT s.id, s.namespace_id, n.name AS namespace, s.snapshot_key, s.request, s.state, s.pack_blob,
       s.pack_sha256, s.pack_size, s.reason, s.created_at_ms, s.ended_at_ms,
       (CASE WHEN EXISTS (
           SELECT 1 FROM durable_operations AS d
           WHERE d.start_key = 'source.fetch/' || s.id AND d.state IN ('succeeded', 'failed', 'canceled')
       ) THEN 1 ELSE 0 END)::bigint AS fetch_ended
FROM source_snapshots AS s
JOIN namespaces AS n ON n.id = s.namespace_id
WHERE n.name = sqlc.arg(namespace) AND s.id = sqlc.arg(id);

-- name: LockSourceSnapshot :one
-- Locks the row, so that a link to it and its delete wait for each other. The
-- caller reads the row after it, as for LockLiveSourceSnapshot.
SELECT s.id
FROM source_snapshots AS s
JOIN namespaces AS n ON n.id = s.namespace_id
WHERE n.name = sqlc.arg(namespace) AND s.id = sqlc.arg(id)
FOR UPDATE OF s;

-- name: LockSourceSnapshotFetch :execrows
-- Locks the operation of the fetch, so that it cannot end before the commit of the
-- caller. Else a reader could see a lost fetch and a pack for one snapshot. The
-- order of the locks is always the snapshot and then its operation.
SELECT 1 FROM durable_operations
WHERE start_key = 'source.fetch/' || sqlc.arg(id)::text
FOR SHARE;

-- name: GetSourceSnapshotOfJob :one
-- The snapshot that the job linked to last.
SELECT s.id, s.namespace_id, n.name AS namespace, s.snapshot_key, s.request, s.state, s.pack_blob,
       s.pack_sha256, s.pack_size, s.reason, s.created_at_ms, s.ended_at_ms,
       (CASE WHEN EXISTS (
           SELECT 1 FROM durable_operations AS d
           WHERE d.start_key = 'source.fetch/' || s.id AND d.state IN ('succeeded', 'failed', 'canceled')
       ) THEN 1 ELSE 0 END)::bigint AS fetch_ended
FROM source_snapshots AS s
JOIN namespaces AS n ON n.id = s.namespace_id
JOIN source_snapshot_jobs AS l ON l.snapshot_id = s.id
WHERE n.name = sqlc.arg(namespace) AND l.job_id = sqlc.arg(job_id)
ORDER BY l.linked_at_ms DESC, s.id
LIMIT 1;

-- name: HasSourceSnapshot :one
-- Also reports a snapshot in the state deleting.
SELECT EXISTS (SELECT 1 FROM source_snapshots WHERE id = sqlc.arg(id));

-- name: InsertSourceSnapshot :execrows
-- Inserts nothing when a live snapshot of the namespace has the key.
INSERT INTO source_snapshots (
    id, namespace_id, snapshot_key, request, state, pack_blob, pack_sha256, pack_size, reason, created_at_ms,
    ended_at_ms
) VALUES (
    sqlc.arg(id), (SELECT n.id FROM namespaces AS n WHERE n.name = sqlc.arg(namespace)), sqlc.arg(snapshot_key),
    sqlc.arg(request), 'fetching', '', '', 0, '', sqlc.arg(created_at_ms), 0
)
ON CONFLICT (namespace_id, snapshot_key) WHERE state IN ('fetching', 'ready') DO NOTHING;

-- name: IsSourceSnapshotInUse :one
-- Reports whether an open job names the snapshot, or whether the link of a job
-- or the end of a job is at or after the given time. A job start links its job
-- before the row of the job exists, so the time of the link counts too.
SELECT EXISTS (
    SELECT 1 FROM source_snapshot_jobs AS l
    LEFT JOIN jobs AS j ON j.id = l.job_id
    WHERE l.snapshot_id = sqlc.arg(snapshot_id)
      AND (l.linked_at_ms >= sqlc.arg(before_ms)
        OR j.state NOT IN ('succeeded', 'failed', 'canceled', 'rejected', 'expired', 'blocked')
        OR j.state_changed_at_ms >= sqlc.arg(before_ms))
);

-- name: LinkSourceSnapshotJob :exec
-- The new link of a job is always later than its other links, also in one
-- millisecond and after a step back of the clock.
INSERT INTO source_snapshot_jobs (snapshot_id, job_id, linked_at_ms)
VALUES (
    sqlc.arg(snapshot_id), sqlc.arg(job_id),
    GREATEST(sqlc.arg(linked_at_ms)::bigint, (
        SELECT COALESCE(MAX(l.linked_at_ms), 0) + 1 FROM source_snapshot_jobs AS l WHERE l.job_id = sqlc.arg(job_id)
    ))
)
ON CONFLICT (snapshot_id, job_id) DO UPDATE SET linked_at_ms = excluded.linked_at_ms;

-- name: ListExpiredSourceSnapshots :many
-- The snapshots of every namespace in the state deleting, and those that are older
-- than the given time and that IsSourceSnapshotInUse does not report. It reads no
-- request, so a row that is not valid never stops the retention.
SELECT s.id, s.namespace_id, n.name AS namespace
FROM source_snapshots AS s
JOIN namespaces AS n ON n.id = s.namespace_id
WHERE s.id COLLATE "C" > sqlc.arg(after_id) AND (s.state = 'deleting' OR s.created_at_ms < sqlc.arg(before_ms) AND NOT EXISTS (
    SELECT 1 FROM source_snapshot_jobs AS l
    LEFT JOIN jobs AS j ON j.id = l.job_id
    WHERE l.snapshot_id = s.id
      AND (l.linked_at_ms >= sqlc.arg(before_ms)
        OR j.state NOT IN ('succeeded', 'failed', 'canceled', 'rejected', 'expired', 'blocked')
        OR j.state_changed_at_ms >= sqlc.arg(before_ms))
))
ORDER BY s.id COLLATE "C"
LIMIT sqlc.arg(page_limit);

-- name: GetFailoverVersionForShare :one
-- Locks the namespace row so a concurrent promotion waits for this write.
SELECT failover_version
FROM namespaces
WHERE name = $1
FOR SHARE;

-- name: CreateStack :execrows
INSERT INTO stacks (namespace, project, name, id, version, created_at_ms, updated_at_ms)
VALUES ($1, $2, $3, $4, $5, $6, $7)
ON CONFLICT DO NOTHING;

-- name: GetStack :one
-- The namespace ID comes from the join, so a caller that reads blobs of the
-- stack builds their scope without a second read of the namespace.
SELECT s.namespace, s.project, s.name, s.id, n.id AS namespace_id, s.version, s.created_at_ms, s.updated_at_ms
FROM stacks AS s
JOIN namespaces AS n ON n.name = s.namespace
WHERE s.namespace = $1 AND s.project = $2 AND s.name = $3 AND s.deleted_at_ms IS NULL;

-- name: GetStackWithTags :one
-- GetStack with the tags of the stack, ordered by name, in one statement, so
-- the read needs no transaction. The tag names and values are two arrays in
-- the same order.
SELECT s.namespace, s.project, s.name, s.id, n.id AS namespace_id, s.version, s.created_at_ms, s.updated_at_ms,
       ARRAY(SELECT t.name FROM stack_tags AS t WHERE t.stack_id = s.id ORDER BY t.name)::TEXT[] AS tag_names,
       ARRAY(SELECT t.value FROM stack_tags AS t WHERE t.stack_id = s.id ORDER BY t.name)::TEXT[] AS tag_values
FROM stacks AS s
JOIN namespaces AS n ON n.name = s.namespace
WHERE s.namespace = $1 AND s.project = $2 AND s.name = $3 AND s.deleted_at_ms IS NULL;

-- name: ListStacksInNamespace :many
SELECT namespace, project, name, id, version, created_at_ms, updated_at_ms
FROM stacks
WHERE namespace = $1 AND deleted_at_ms IS NULL
ORDER BY project, name;

-- name: ListStacksInProject :many
SELECT namespace, project, name, id, version, created_at_ms, updated_at_ms
FROM stacks
WHERE namespace = $1 AND project = $2 AND deleted_at_ms IS NULL
ORDER BY name;

-- name: ListStackPageInNamespace :many
-- One page of the live stacks of a namespace after a project and a name, in
-- the order of the primary key. The cursor is a range of the key, so the read
-- starts at the cursor. A tag_name that is not empty keeps the stacks that have
-- that tag, and match_value also needs the tag to have the value tag_value.
SELECT s.namespace, s.project, s.name, s.id, s.version, s.created_at_ms, s.updated_at_ms
FROM stacks AS s
WHERE s.namespace = sqlc.arg(namespace) AND s.deleted_at_ms IS NULL
  AND (s.project, s.name) > (sqlc.arg(after_project), sqlc.arg(after_name))
  AND (sqlc.arg(tag_name)::text = '' OR EXISTS (
    SELECT 1 FROM stack_tags AS t
    WHERE t.stack_id = s.id AND t.name = sqlc.arg(tag_name)::text
      AND (NOT sqlc.arg(match_value)::boolean OR t.value = sqlc.arg(tag_value)::text)))
ORDER BY s.project, s.name
LIMIT sqlc.arg(page_limit);

-- name: ListStackPageInProject :many
-- One page of the live stacks of a project after a name, in the order of the
-- primary key, with the tag filter of ListStackPageInNamespace.
SELECT s.namespace, s.project, s.name, s.id, s.version, s.created_at_ms, s.updated_at_ms
FROM stacks AS s
WHERE s.namespace = sqlc.arg(namespace) AND s.project = sqlc.arg(project) AND s.deleted_at_ms IS NULL
  AND s.name > sqlc.arg(after_name)
  AND (sqlc.arg(tag_name)::text = '' OR EXISTS (
    SELECT 1 FROM stack_tags AS t
    WHERE t.stack_id = s.id AND t.name = sqlc.arg(tag_name)::text
      AND (NOT sqlc.arg(match_value)::boolean OR t.value = sqlc.arg(tag_value)::text)))
ORDER BY s.name
LIMIT sqlc.arg(page_limit);

-- name: ListStackTagsOfStacks :many
-- Every tag of the stacks with the IDs, for one page of stacks.
SELECT stack_id, name, value
FROM stack_tags
WHERE stack_id = ANY(sqlc.arg(stack_ids)::text[])
ORDER BY stack_id, name;

-- name: CreateStackTag :exec
INSERT INTO stack_tags (stack_id, name, value)
VALUES ($1, $2, $3);

-- name: GetStackTags :many
SELECT name, value
FROM stack_tags
WHERE stack_id = $1
ORDER BY name;

-- name: ListStackTagsInNamespace :many
SELECT t.stack_id, t.name, t.value
FROM stack_tags AS t
JOIN stacks AS s ON s.id = t.stack_id
WHERE s.namespace = $1 AND s.deleted_at_ms IS NULL
ORDER BY t.stack_id, t.name;

-- name: DeleteStackTags :exec
DELETE FROM stack_tags
WHERE stack_id = $1;

-- name: TouchStack :exec
UPDATE stacks
SET updated_at_ms = $1
WHERE id = $2;

-- name: RenameStack :execrows
UPDATE stacks SET name = $1 WHERE namespace = $2 AND project = $3 AND name = $4 AND deleted_at_ms IS NULL;

-- name: GetStackID :one
SELECT id
FROM stacks
WHERE namespace = $1 AND project = $2 AND name = $3 AND deleted_at_ms IS NULL;

-- name: GetPlacedStack :one
-- The stack ID with whether a collection holds the stack, read in one
-- statement. The writes of a running update use it, so that a stack in no
-- collection is refused in the same transaction as the write.
SELECT id, EXISTS (SELECT 1 FROM collection_members AS m WHERE m.unit_id = stacks.id) AS placed
FROM stacks
WHERE stacks.namespace = $1 AND stacks.project = $2 AND stacks.name = $3 AND deleted_at_ms IS NULL;

-- name: StackRefByID :one
SELECT namespace, project, name
FROM stacks
WHERE id = $1;

-- name: LockStackForUpdates :one
-- Serializes starts and ends of the stack's updates. NO KEY UPDATE does not
-- block the foreign-key checks of checkpoint and event writes.
SELECT id, version, EXISTS (SELECT 1 FROM collection_members AS m WHERE m.unit_id = stacks.id) AS placed
FROM stacks
WHERE stacks.namespace = $1 AND stacks.project = $2 AND stacks.name = $3 AND deleted_at_ms IS NULL
FOR NO KEY UPDATE;

-- name: CreateUpdate :exec
INSERT INTO updates (
    stack_id, id, kind, dry_run, status, version, revision,
    lease_digest, lease_expires_at_ms, created_at_ms, started_at_ms, ended_at_ms,
    created_by, restored_from, token_id, job_id, job_operation, job_claim, job_fence, git_head, cli_version, gate_basis, end_reason,
    created_by_principal_id
) VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10, $11, $12, $13, $14, $15, $16, $17, $18, $19, $20, $21, $22, $23, $24);

-- name: GetUpdate :one
-- One statement finds the stack by its reference and reads the update, so the
-- read needs no transaction. No stack and no update both return no row.
-- read_at_ms is the clock of the database, so the lease of the update has one
-- clock on every instance.
SELECT u.stack_id, u.id, u.kind, u.dry_run, u.status, u.version, u.revision,
       u.lease_digest, u.lease_expires_at_ms, u.created_at_ms, u.started_at_ms, u.ended_at_ms,
       u.created_by, u.created_by_principal_id, u.restored_from, u.journal_version, u.token_id, u.job_id, u.job_operation, u.job_claim, u.job_fence, u.git_head, u.cli_version,
       u.gate_basis, u.end_reason,
       COALESCE(c.size, 0)::BIGINT AS checkpoint_bytes,
       FLOOR(EXTRACT(EPOCH FROM clock_timestamp()) * 1000)::bigint AS read_at_ms
FROM updates AS u
JOIN stacks AS st ON st.id = u.stack_id
LEFT JOIN checkpoints AS c ON c.stack_id = u.stack_id AND c.update_id = u.id
WHERE st.namespace = @namespace AND st.project = @project AND st.name = @name AND st.deleted_at_ms IS NULL AND u.id = @id;

-- name: SaveUpdate :execrows
-- A compare-and-swap: it changes nothing unless the stored revision is the
-- one the caller read.
UPDATE updates
SET status = @status, version = @version, revision = @revision,
    lease_digest = @lease_digest, lease_expires_at_ms = @lease_expires_at_ms,
    started_at_ms = @started_at_ms, ended_at_ms = @ended_at_ms,
    journal_version = @journal_version, token_id = @token_id, job_id = @job_id,
    job_operation = @job_operation, job_claim = @job_claim, job_fence = @job_fence,
    cli_version = @cli_version, end_reason = @end_reason
WHERE stack_id = @stack_id AND id = @id
  AND revision = @expected_revision;

-- name: RunningMutatingUpdate :one
-- The ID of the mutating update that runs on a stack. The unique index
-- updates_one_running holds at most one such row for each stack.
SELECT id
FROM updates
WHERE stack_id = $1
  AND status = 'running' AND NOT dry_run AND kind <> 'preview';

-- name: CountRunningJournaledUpdates :one
-- The count of updates that run now with journal version 1 or higher, for
-- the upgrade check: a downgrade to a binary without the journal route
-- answers its journal batches with 404, which the Pulumi CLI does not retry.
SELECT COUNT(*)
FROM updates
WHERE status = 'running' AND journal_version > 0;

-- name: HighestUpdateVersion :one
SELECT COALESCE(MAX(version), 0)::BIGINT
FROM updates
WHERE stack_id = $1
  AND status <> 'not started' AND NOT dry_run AND kind <> 'preview';

-- name: SetStackVersion :exec
UPDATE stacks
SET version = $1, updated_at_ms = $2
WHERE namespace = $3 AND project = $4 AND name = $5 AND deleted_at_ms IS NULL;

-- name: ActiveUpdate :one
-- One statement finds the stack by its reference and reads the update, so the
-- read needs no transaction. No stack and no running update both return no row.
SELECT u.stack_id, u.id, u.kind, u.dry_run, u.status, u.version, u.revision,
       u.lease_digest, u.lease_expires_at_ms, u.created_at_ms, u.started_at_ms, u.ended_at_ms,
       u.created_by, u.created_by_principal_id, u.restored_from, u.journal_version, u.token_id, u.job_id, u.job_operation, u.job_claim, u.job_fence, u.git_head, u.cli_version,
       u.gate_basis, u.end_reason,
       COALESCE(c.size, 0)::BIGINT AS checkpoint_bytes
FROM updates AS u
JOIN stacks AS st ON st.id = u.stack_id
LEFT JOIN checkpoints AS c ON c.stack_id = u.stack_id AND c.update_id = u.id
WHERE st.namespace = @namespace AND st.project = @project AND st.name = @name AND st.deleted_at_ms IS NULL
  AND u.status = 'running' AND NOT u.dry_run AND u.kind <> 'preview';

-- name: ActiveUpdatesInNamespace :many
-- One statement reads the running mutating update of every live stack in a
-- namespace, so the read count does not grow with the number of stacks.
SELECT st.project, st.name AS stack_name,
       u.stack_id, u.id, u.kind, u.dry_run, u.status, u.version, u.revision,
       u.lease_digest, u.lease_expires_at_ms, u.created_at_ms, u.started_at_ms, u.ended_at_ms,
       u.created_by, u.created_by_principal_id, u.restored_from, u.journal_version, u.token_id, u.job_id, u.job_operation, u.job_claim, u.job_fence, u.git_head, u.cli_version,
       u.gate_basis, u.end_reason,
       COALESCE(c.size, 0)::BIGINT AS checkpoint_bytes
FROM updates AS u
JOIN stacks AS st ON st.id = u.stack_id
LEFT JOIN checkpoints AS c ON c.stack_id = u.stack_id AND c.update_id = u.id
WHERE st.namespace = @namespace AND st.deleted_at_ms IS NULL
  AND u.status = 'running' AND NOT u.dry_run AND u.kind <> 'preview'
ORDER BY st.project, st.name, u.id;

-- name: ListUpdates :many
SELECT u.stack_id, u.id, u.kind, u.dry_run, u.status, u.version, u.revision,
       u.lease_digest, u.lease_expires_at_ms, u.created_at_ms, u.started_at_ms, u.ended_at_ms,
       u.created_by, u.created_by_principal_id, u.restored_from, u.journal_version, u.token_id, u.job_id, u.job_operation, u.job_claim, u.job_fence, u.git_head, u.cli_version,
       u.gate_basis, u.end_reason,
       COALESCE(c.size, 0)::BIGINT AS checkpoint_bytes
FROM updates AS u
LEFT JOIN checkpoints AS c ON c.stack_id = u.stack_id AND c.update_id = u.id
WHERE u.stack_id = $1
  AND u.status <> 'not started' AND NOT u.dry_run AND u.kind <> 'preview'
ORDER BY u.version DESC
LIMIT $2 OFFSET $3;

-- name: UpdateExists :one
SELECT EXISTS (
    SELECT 1 FROM updates WHERE stack_id = $1 AND id = $2
);

-- name: GetUpdateJob :one
-- Each start locks the stack row held by the caller. The save also checks
-- the revision, so a concurrent change cannot be overwritten.
SELECT status, job_id, job_operation, job_claim, job_fence
FROM updates
WHERE stack_id = $1 AND id = $2;

-- name: GetUpdateLeaseForShare :one
-- Locks the update so a concurrent cancel waits until this write commits.
SELECT status, lease_digest, job_id, job_operation, job_claim, job_fence
FROM updates
WHERE stack_id = $1 AND id = $2
FOR SHARE;

-- name: GetUpdateKindForShare :one
-- Locks the update so a concurrent cancel waits until this write commits.
SELECT kind, dry_run
FROM updates
WHERE stack_id = $1 AND id = $2
FOR SHARE;

-- name: ConfirmChangeHold :execrows
-- Ends the hold of one phase with the signed result of the claim that began
-- it, only when the attempt stored a durable final state and no later state
-- write of the attempt was refused. A hold that opened or ended stays as it is.
UPDATE change_holds SET ended_at_ms = sqlc.arg(ended_at_ms), end_kind = 'confirmed'
WHERE unit_id = sqlc.arg(unit_id) AND cause = sqlc.arg(cause) AND job_id = sqlc.arg(job_id) AND phase = sqlc.arg(phase)
  AND operation_id = sqlc.arg(operation_id) AND claim_token = sqlc.arg(claim_token)
  AND opened_at_ms IS NULL AND ended_at_ms IS NULL
  AND state_stored AND NOT state_refused;

-- name: GetChangeHoldForConfirm :one
-- Reads the state of one unopened hold and identifies the attempt of the
-- claim that asks to confirm it. A different claim is not that attempt.
SELECT state_stored, state_refused FROM change_holds
WHERE unit_id = sqlc.arg(unit_id) AND cause = sqlc.arg(cause) AND job_id = sqlc.arg(job_id) AND phase = sqlc.arg(phase)
  AND operation_id = sqlc.arg(operation_id) AND claim_token = sqlc.arg(claim_token)
  AND opened_at_ms IS NULL AND ended_at_ms IS NULL;

-- name: DeleteChangeHoldsOfUnit :exec
-- Deletes the change holds of a unit that is purged, with the ended ones.
DELETE FROM change_holds WHERE unit_id = $1;

-- name: GetChangeHoldForOpening :one
-- Recheck the authorized live unit and its namespace by name and stable ID.
-- The write transaction already holds the namespace fence. The operation
-- must still be locked and checked before the conditional opening.
SELECT h.* FROM change_holds AS h
JOIN inventory AS i ON i.unit_id = h.unit_id AND i.tool = h.tool
JOIN namespaces AS n ON n.name = i.namespace AND n.id = h.namespace_id
WHERE h.unit_id = sqlc.arg(unit_id) AND h.cause = sqlc.arg(cause)
  AND h.job_id = sqlc.arg(job_id) AND h.phase = sqlc.arg(phase)
  AND h.namespace_id = sqlc.arg(namespace_id) AND h.tool = sqlc.arg(tool)
  AND i.namespace = sqlc.arg(namespace) AND i.name = sqlc.arg(unit_name)
  AND h.opened_at_ms IS NULL AND h.ended_at_ms IS NULL;

-- name: GetCompetingChangeHoldClaim :one
-- A new lineage affects every claim, even one on disjoint addresses. Only
-- the jobs of open holds of this workspace are not other holders. A wrapper
-- has no job. A lost operation opens its hold even before the sweep.
SELECT c.id, c.job_id, c.principal FROM workspace_claims AS c
WHERE c.workspace_id = sqlc.arg(workspace_id) AND c.state = 'accepted'
  AND (c.lease_ends_at_ms = 0 OR c.lease_ends_at_ms > sqlc.arg(now_ms))
  AND (c.job_id = '' OR NOT EXISTS (
      SELECT 1 FROM change_holds AS h
      WHERE h.unit_id = c.workspace_id AND h.job_id = c.job_id AND h.ended_at_ms IS NULL
        AND (h.opened_at_ms IS NOT NULL OR NOT EXISTS (
            SELECT 1 FROM durable_operations AS o
            WHERE o.id = h.operation_id AND o.state = 'running' AND o.claim_token = h.claim_token
              AND o.claim_expires_at_ms > sqlc.arg(now_ms)
        ))
  ))
ORDER BY c.seq LIMIT 1;

-- name: HasStandingChangeHold :one
-- Reports whether a unit has a hold that did not end. Almost no unit has one, so
-- the write paths ask this first and read the clock and the rows only for a hold.
SELECT EXISTS (SELECT 1 FROM change_holds WHERE unit_id = $1 AND ended_at_ms IS NULL);

-- name: HoldRefusesStateOfJob :one
-- Reports whether a hold of another job stands on a unit while the job of the
-- state lock does not run a phase that changes resources. Such a job can have the
-- lock for its plan, and it writes no state under that lock. A job with no row
-- counts as one that does not run.
SELECT EXISTS (
    SELECT 1 FROM change_holds AS h
    WHERE h.unit_id = sqlc.arg(unit_id) AND h.ended_at_ms IS NULL AND h.job_id <> sqlc.arg(job_id)
      AND NOT EXISTS (
          SELECT 1 FROM jobs AS j
          WHERE j.id = sqlc.arg(job_id) AND j.unit_id = h.unit_id AND j.current_changes
            AND j.state IN ('running', 'canceling')
      )
);

-- name: InsertChangeHold :execrows
-- Stores the hold of one phase. The first row stays: a second step of the phase
-- under the same claim keeps it. A row that ended, that opened or that is of
-- another claim gives no row, so the step cannot begin without a hold.
INSERT INTO change_holds (
    unit_id, cause, job_id, phase, namespace_id, tool, operation_id, claim_token, started_at_ms, base_state_version_id
)
VALUES (
    sqlc.arg(unit_id), sqlc.arg(cause), sqlc.arg(job_id), sqlc.arg(phase),
    (SELECT n.id FROM namespaces AS n WHERE n.name = sqlc.arg(namespace)),
    sqlc.arg(tool), sqlc.arg(operation_id), sqlc.arg(claim_token), sqlc.arg(started_at_ms),
    sqlc.arg(base_state_version_id)
)
ON CONFLICT (unit_id, cause, job_id, phase) DO UPDATE SET claim_token = excluded.claim_token
WHERE change_holds.claim_token = excluded.claim_token AND change_holds.operation_id = excluded.operation_id
  AND change_holds.opened_at_ms IS NULL AND change_holds.ended_at_ms IS NULL;

-- name: JobPlansUnit :one
-- Reports whether a job of a unit runs a phase that changes nothing.
SELECT EXISTS (
    SELECT 1 FROM jobs
    WHERE id = sqlc.arg(job_id) AND unit_id = sqlc.arg(unit_id) AND NOT current_changes AND state = 'running'
);

-- name: ListExpiredChangeHolds :many
-- Only unopened holds whose original claim is no longer live. The hold
-- survives a damaged or missing job, so this scan never reads that job.
SELECT h.unit_id, h.cause, h.job_id, h.phase, h.namespace_id, h.tool
FROM change_holds AS h
WHERE h.ended_at_ms IS NULL AND h.opened_at_ms IS NULL
  AND (h.unit_id, h.cause, h.job_id, h.phase) >
      (CAST(sqlc.arg(after_unit) AS TEXT), CAST(sqlc.arg(after_cause) AS TEXT),
       CAST(sqlc.arg(after_job) AS TEXT), CAST(sqlc.arg(after_phase) AS BIGINT))
  AND NOT EXISTS (
      SELECT 1 FROM durable_operations AS o
      WHERE o.id = h.operation_id AND o.state = 'running' AND o.claim_token = h.claim_token
        AND o.claim_expires_at_ms > CAST(sqlc.arg(now_ms) AS BIGINT)
  )
ORDER BY h.unit_id, h.cause, h.job_id, h.phase
LIMIT sqlc.arg(page_size);

-- name: ListOpenUnitHolds :many
-- The recorded openings for one authorized page of live units. A hold can
-- survive a restore without its unit. Check the owner and tool as well as the
-- unit ID. No job identity or release text leaves the query.
SELECT i.unit_id, i.namespace, i.tool, i.name, h.opened_at_ms, h.open_code
FROM change_holds AS h
JOIN inventory AS i ON i.unit_id = h.unit_id AND i.tool = h.tool
JOIN namespaces AS n ON n.name = i.namespace AND n.id = h.namespace_id
WHERE i.namespace = sqlc.arg(namespace) AND i.unit_id = ANY(sqlc.arg(unit_ids)::text[])
  AND h.opened_at_ms IS NOT NULL AND h.ended_at_ms IS NULL
ORDER BY i.unit_id, h.opened_at_ms, h.job_id, h.phase;

-- name: ListReleaseOpenings :many
-- Only the separately authorized release preview may read the held job IDs.
-- Bind the live inventory row and namespace incarnation to the lookup.
SELECT h.job_id, h.opened_at_ms, h.open_code
FROM change_holds AS h
JOIN inventory AS i ON i.unit_id = h.unit_id AND i.tool = h.tool
JOIN namespaces AS n ON n.name = i.namespace AND n.id = h.namespace_id
WHERE i.unit_id = sqlc.arg(unit_id) AND i.tool = sqlc.arg(tool) AND i.name = sqlc.arg(unit_name)
  AND n.id = sqlc.arg(owner_id) AND n.name = sqlc.arg(namespace)
  AND n.failover_version = sqlc.arg(failover_version)
  AND h.opened_at_ms IS NOT NULL AND h.ended_at_ms IS NULL
ORDER BY h.opened_at_ms, h.job_id, h.phase;

-- name: ListDeletedReleaseOpenings :many
-- An authorized tombstone without holds yields one row with no opening.
-- An absent, replaced or ambiguous target yields none. Check the physical
-- deletion and the inventory entry together, never a live lookup by name.
SELECT COALESCE(h.job_id, '') AS job_id, h.opened_at_ms, COALESCE(h.open_code, '') AS open_code
FROM inventory_deleted AS d
JOIN namespaces AS n ON n.name = d.namespace
LEFT JOIN change_holds AS h
  ON h.unit_id = d.unit_id AND h.tool = d.tool AND h.namespace_id = n.id
  AND h.opened_at_ms IS NOT NULL AND h.ended_at_ms IS NULL
WHERE d.unit_id = sqlc.arg(unit_id) AND d.tool = sqlc.arg(tool) AND d.name = sqlc.arg(unit_name)
  AND d.deleted_at_ms = sqlc.arg(deleted_at_ms)
  AND n.id = sqlc.arg(owner_id) AND n.name = sqlc.arg(namespace)
  AND n.failover_version = sqlc.arg(failover_version)
  AND NOT EXISTS (SELECT 1 FROM inventory AS i WHERE i.unit_id = d.unit_id
                  OR (i.namespace = d.namespace AND i.tool = d.tool AND i.name = d.name))
  AND NOT EXISTS (SELECT 1 FROM inventory_deleted AS other WHERE other.unit_id <> d.unit_id
                  AND other.namespace = d.namespace AND other.tool = d.tool AND other.name = d.name)
  AND ((d.tool = 'opentofu' AND EXISTS (
        SELECT 1 FROM workspaces AS w WHERE w.id = d.unit_id AND w.namespace = d.namespace
          AND w.deleted_at_ms = d.deleted_at_ms AND w.deleted_name = d.name AND w.name = 'deleted:' || w.id
          AND NOT EXISTS (SELECT 1 FROM workspaces AS x WHERE x.namespace = w.namespace AND x.id <> w.id
                          AND (x.name = w.deleted_name OR x.deleted_name = w.deleted_name))))
    OR (d.tool = 'pulumi' AND EXISTS (
        SELECT 1 FROM stacks AS s WHERE s.id = d.unit_id AND s.namespace = d.namespace
          AND s.deleted_at_ms = d.deleted_at_ms AND s.project || '/' || s.deleted_name = d.name
          AND s.name = 'deleted:' || s.id
          AND NOT EXISTS (SELECT 1 FROM stacks AS x WHERE x.namespace = s.namespace AND x.project = s.project
                          AND x.id <> s.id AND (x.name = s.deleted_name OR x.deleted_name = s.deleted_name)))))
ORDER BY h.opened_at_ms, h.job_id, h.phase;

-- name: ListStandingChangeHolds :many
-- The holds of one unit that did not end, with the live claim that the
-- operation of each hold has now, and whether the job of the hold has a live
-- apply claim of the unit. An operation that does not exist or does not run
-- gives the token 0.
SELECT h.unit_id, h.cause, h.job_id, h.phase, h.operation_id, h.claim_token, h.started_at_ms, h.opened_at_ms, h.open_code, h.accepted_outcome,
       h.state_stored, h.state_refused, h.base_state_version_id,
       h.ended_at_ms, h.end_kind, h.ended_by, h.end_reason,
       CAST(COALESCE(o.claim_token, 0) AS BIGINT) AS lease_token,
       CAST(COALESCE(o.claim_expires_at_ms, 0) AS BIGINT) AS lease_until_ms,
       EXISTS (
           SELECT 1 FROM workspace_claims AS c
           WHERE c.workspace_id = h.unit_id AND c.job_id = h.job_id AND c.state = 'accepted'
             AND (c.lease_ends_at_ms = 0 OR c.lease_ends_at_ms > sqlc.arg(now_ms))
       ) AS has_claim
FROM change_holds AS h
LEFT JOIN durable_operations AS o ON o.id = h.operation_id AND o.state = 'running'
WHERE h.unit_id = sqlc.arg(unit_id) AND h.ended_at_ms IS NULL
ORDER BY h.started_at_ms, h.job_id, h.phase;

-- name: MarkStackHoldStored :exec
-- A checkpoint of the update bound to this claim reached storage.
UPDATE change_holds SET state_stored = TRUE, state_refused = FALSE
WHERE unit_id = sqlc.arg(unit_id) AND job_id = sqlc.arg(job_id)
  AND operation_id = sqlc.arg(operation_id) AND claim_token = sqlc.arg(claim_token)
  AND opened_at_ms IS NULL AND ended_at_ms IS NULL;

-- name: MarkWorkspaceHoldStored :exec
-- Read the attempt recorded at declaration, never an origin supplied at finalization.
UPDATE change_holds SET state_stored = TRUE, state_refused = FALSE,
  base_state_version_id = sqlc.arg(version_id)
WHERE unit_id = sqlc.arg(unit_id) AND opened_at_ms IS NULL AND ended_at_ms IS NULL
  AND EXISTS (
      SELECT 1 FROM state_versions AS v
      WHERE v.workspace_id = change_holds.unit_id AND v.id = sqlc.arg(version_id) AND v.status = 'finalized'
        AND v.origin_job = change_holds.job_id
        AND v.origin_attempt = change_holds.operation_id || '/' || CAST(change_holds.claim_token AS TEXT)
  );

-- name: MarkChangeHoldRefused :execrows
-- The server refused a state write of the attempt after the changing step
-- began. A later stored final state clears this mark.
UPDATE change_holds SET state_refused = TRUE
WHERE unit_id = sqlc.arg(unit_id) AND job_id = sqlc.arg(job_id)
  AND operation_id = sqlc.arg(operation_id) AND claim_token = sqlc.arg(claim_token)
  AND opened_at_ms IS NULL AND ended_at_ms IS NULL
  AND namespace_id = (SELECT n.id FROM namespaces AS n WHERE n.name = sqlc.arg(namespace));

-- name: GetDurableOperationClaim :one
SELECT claim_token, claim_expires_at_ms, state FROM durable_operations WHERE id = sqlc.arg(id);

-- name: LauncherSessionForClaim :one
SELECT EXISTS (
    SELECT 1 FROM runner_sessions AS s
    WHERE s.id = sqlc.arg(session_id) AND s.operation_id = sqlc.arg(operation_id)
      AND s.token = sqlc.arg(token) AND s.kind = 'launcher'
);

-- name: GetJobUnstoredState :one
SELECT u.namespace_id, u.job_id, u.attempt_id, u.invocation_id, u.workspace_id, u.session_id, u.step, u.claim_id,
       u.timing, u.result, u.reason, u.item_key, u.blob_key, u.stored_md5, u.stored_size, u.sha256, u.size,
       u.received_at_ms, u.stored_at_ms, u.expires_at_ms, u.reconciled_at_ms, u.stored_version_id, u.stored_by
FROM job_unstored_states AS u
JOIN namespaces AS n ON n.id = u.namespace_id
WHERE n.name = sqlc.arg(namespace) AND u.job_id = sqlc.arg(job_id)
  AND u.attempt_id = sqlc.arg(attempt_id) AND u.invocation_id = sqlc.arg(invocation_id);

-- name: ListJobUnstoredStates :many
SELECT u.namespace_id, u.job_id, u.attempt_id, u.invocation_id, u.workspace_id, u.session_id, u.step, u.claim_id,
       u.timing, u.result, u.reason, u.item_key, u.blob_key, u.stored_md5, u.stored_size, u.sha256, u.size,
       u.received_at_ms, u.stored_at_ms, u.expires_at_ms, u.reconciled_at_ms, u.stored_version_id, u.stored_by
FROM job_unstored_states AS u
JOIN namespaces AS n ON n.id = u.namespace_id
WHERE n.name = sqlc.arg(namespace) AND u.job_id = sqlc.arg(job_id)
ORDER BY u.received_at_ms DESC, u.invocation_id ASC;

-- name: InsertJobUnstoredState :execrows
INSERT INTO job_unstored_states (
    namespace_id, job_id, attempt_id, invocation_id, workspace_id, session_id, step, claim_id, timing, result, reason,
    item_key, blob_key, stored_md5, stored_size, sha256, size, received_at_ms, stored_at_ms, expires_at_ms,
    stored_version_id, stored_by
) VALUES (
    sqlc.arg(namespace_id), sqlc.arg(job_id), sqlc.arg(attempt_id), sqlc.arg(invocation_id), sqlc.arg(workspace_id),
    sqlc.arg(session_id), sqlc.arg(step), sqlc.arg(claim_id), sqlc.arg(timing), sqlc.arg(result), sqlc.arg(reason),
    sqlc.arg(item_key), sqlc.arg(blob_key), sqlc.arg(stored_md5), sqlc.arg(stored_size), sqlc.arg(sha256), sqlc.arg(size),
    sqlc.arg(received_at_ms), sqlc.arg(stored_at_ms), sqlc.arg(expires_at_ms), sqlc.arg(stored_version_id),
    sqlc.arg(stored_by)
) ON CONFLICT (namespace_id, job_id, attempt_id, invocation_id) DO NOTHING;

-- name: MarkJobUnstoredStateStored :execrows
UPDATE job_unstored_states SET stored_version_id = sqlc.arg(stored_version_id), stored_by = sqlc.arg(stored_by)
WHERE namespace_id = (SELECT n.id FROM namespaces AS n WHERE n.name = sqlc.arg(namespace))
  AND job_id = sqlc.arg(job_id) AND attempt_id = sqlc.arg(attempt_id) AND invocation_id = sqlc.arg(invocation_id)
  AND result = 'kept' AND timing = 'timely' AND stored_version_id = '';

-- name: MarkJobUnstoredStateReconciled :execrows
UPDATE job_unstored_states SET reconciled_at_ms = sqlc.arg(reconciled_at_ms)
WHERE namespace_id = (SELECT n.id FROM namespaces AS n WHERE n.name = sqlc.arg(namespace))
  AND job_id = sqlc.arg(job_id) AND reconciled_at_ms IS NULL;

-- name: ListJobUnstoredBlobKeys :many
SELECT blob_key FROM job_unstored_states
WHERE namespace_id = (SELECT n.id FROM namespaces AS n WHERE n.name = sqlc.arg(namespace))
  AND job_id = sqlc.arg(job_id) AND result = 'kept' AND blob_key <> ''
ORDER BY blob_key;

-- name: ListExpiredJobUnstoredStates :many
SELECT u.namespace_id, u.job_id, u.attempt_id, u.invocation_id, u.workspace_id, u.session_id, u.step, u.claim_id,
       u.timing, u.result, u.reason, u.item_key, u.blob_key, u.stored_md5, u.stored_size, u.sha256, u.size,
       u.received_at_ms, u.stored_at_ms, u.expires_at_ms, u.reconciled_at_ms, u.stored_version_id, u.stored_by,
       n.name AS namespace, n.failover_version AS failover_version
FROM job_unstored_states AS u
JOIN namespaces AS n ON n.id = u.namespace_id
WHERE u.expires_at_ms IS NOT NULL AND u.expires_at_ms > 0 AND u.expires_at_ms <= sqlc.arg(now_ms)
  AND u.reconciled_at_ms IS NOT NULL
  AND NOT EXISTS (
      SELECT 1 FROM change_holds AS h
      WHERE h.unit_id = u.workspace_id AND h.job_id = u.job_id AND h.ended_at_ms IS NULL
  )
ORDER BY u.expires_at_ms, u.namespace_id, u.job_id, u.attempt_id, u.invocation_id
LIMIT sqlc.arg(row_limit);

-- name: DeleteExpiredJobUnstoredState :execrows
DELETE FROM job_unstored_states
WHERE job_unstored_states.namespace_id = (SELECT n.id FROM namespaces AS n WHERE n.name = sqlc.arg(namespace))
  AND job_unstored_states.job_id = sqlc.arg(job_id)
  AND job_unstored_states.attempt_id = sqlc.arg(attempt_id)
  AND job_unstored_states.invocation_id = sqlc.arg(invocation_id)
  AND job_unstored_states.result = sqlc.arg(result)
  AND job_unstored_states.expires_at_ms IS NOT NULL AND job_unstored_states.expires_at_ms > 0
  AND job_unstored_states.expires_at_ms <= sqlc.arg(now_ms)
  AND job_unstored_states.reconciled_at_ms IS NOT NULL
  AND NOT EXISTS (
      SELECT 1 FROM change_holds AS h
      WHERE h.unit_id = job_unstored_states.workspace_id AND h.job_id = job_unstored_states.job_id
        AND h.ended_at_ms IS NULL
  );

-- name: ShredUnstoredStateItemKey :execrows
UPDATE item_keys SET shredded_at_ms = sqlc.arg(shredded_at_ms)
WHERE item_keys.id = sqlc.arg(id) AND item_keys.shredded_at_ms = 0
  AND item_keys.namespace_id = (SELECT n.id FROM namespaces AS n WHERE n.name = sqlc.arg(namespace))
  AND item_keys.scope_id = sqlc.arg(scope_id) AND item_keys.kind = 'unstored-state';

-- name: GetUnstoredStoreHold :one
SELECT phase, operation_id, claim_token FROM change_holds
WHERE unit_id = sqlc.arg(unit_id) AND job_id = sqlc.arg(job_id) AND cause = 'end-not-confirmed'
  AND phase = sqlc.arg(phase) AND opened_at_ms IS NOT NULL AND ended_at_ms IS NULL;

-- name: JobPartClaimExists :one
SELECT EXISTS (
    SELECT 1 FROM workspace_claims
    WHERE workspace_id = sqlc.arg(workspace_id) AND job_id = sqlc.arg(job_id) AND job_id <> ''
      AND (strict_case <> 'whole-workspace' OR addresses <> '[]')
);

-- name: JobTerminalInUnit :one
SELECT EXISTS (
    SELECT 1 FROM jobs
    WHERE id = sqlc.arg(job_id) AND unit_id = sqlc.arg(unit_id)
      AND state IN ('succeeded', 'failed', 'canceled')
);

-- name: OpenChangeHold :execrows
-- Opens the hold of one phase. A hold that opened or ended stays as it is.
UPDATE change_holds SET opened_at_ms = sqlc.arg(opened_at_ms), open_code = sqlc.arg(open_code)
WHERE unit_id = sqlc.arg(unit_id) AND cause = sqlc.arg(cause) AND job_id = sqlc.arg(job_id) AND phase = sqlc.arg(phase)
  AND opened_at_ms IS NULL AND ended_at_ms IS NULL;

-- name: RecordAcceptedChangeResult :exec
-- A signed finish can follow a restore. Keep the result with the exact
-- opening, without confirming or releasing it, even on a later restore.
UPDATE change_holds SET accepted_outcome = sqlc.arg(accepted_outcome)
WHERE unit_id = sqlc.arg(unit_id) AND cause = sqlc.arg(cause) AND job_id = sqlc.arg(job_id) AND phase = sqlc.arg(phase)
  AND operation_id = sqlc.arg(operation_id) AND claim_token = sqlc.arg(claim_token)
  AND opened_at_ms IS NOT NULL AND ended_at_ms IS NULL AND accepted_outcome = '';

-- name: ReleaseChangeHold :execrows
-- End only the exact opening checked by the release transaction. A different
-- attempt, an unrecorded opening and a prior end all require a fresh read.
UPDATE change_holds
SET ended_at_ms = sqlc.arg(ended_at_ms), end_kind = 'released',
    ended_by = sqlc.arg(ended_by), end_reason = sqlc.arg(end_reason)
WHERE unit_id = sqlc.arg(unit_id) AND cause = sqlc.arg(cause) AND job_id = sqlc.arg(job_id) AND phase = sqlc.arg(phase)
  AND operation_id = sqlc.arg(operation_id) AND claim_token = sqlc.arg(claim_token)
  AND started_at_ms = sqlc.arg(started_at_ms) AND opened_at_ms = sqlc.arg(opened_at_ms)
  AND open_code = sqlc.arg(open_code)
  AND ended_at_ms IS NULL AND end_kind = '' AND ended_by = '' AND end_reason = '';

-- name: GetLatestCheckpoint :one
-- The namespace ID comes from the join, so a caller reads the scope of the
-- blob of the row in the same call.
SELECT c.stack_id, n.id AS namespace_id, c.update_id, c.lease_digest, c.schema_version, c.sequence,
       c.digest, c.invalid, c.features, c.saved_at_ms,
       c.blob_key, c.size, c.blob_size, c.blob_md5
FROM checkpoints AS c
JOIN updates AS u ON c.stack_id = u.stack_id AND c.update_id = u.id
JOIN stacks AS st ON st.id = c.stack_id
JOIN namespaces AS n ON n.name = st.namespace
WHERE c.stack_id = $1
ORDER BY u.version DESC
LIMIT 1;

-- name: GetLatestCheckpointByRef :one
-- GetLatestCheckpoint for a stack reference: one statement finds the stack
-- and reads its checkpoint, so the read needs no transaction. No stack and no
-- checkpoint both return no row.
SELECT c.stack_id, n.id AS namespace_id, c.update_id, c.lease_digest, c.schema_version, c.sequence,
       c.digest, c.invalid, c.features, c.saved_at_ms,
       c.blob_key, c.size, c.blob_size, c.blob_md5
FROM checkpoints AS c
JOIN updates AS u ON c.stack_id = u.stack_id AND c.update_id = u.id
JOIN stacks AS st ON st.id = c.stack_id
JOIN namespaces AS n ON n.name = st.namespace
WHERE st.namespace = @namespace AND st.project = @project AND st.name = @name AND st.deleted_at_ms IS NULL
ORDER BY u.version DESC
LIMIT 1;

-- name: GetLatestOtherCheckpointDigest :one
-- The digest of the last saved checkpoint of a stack, without the row of the
-- update that writes now. A write that expects a current state reads it in its
-- own transaction.
SELECT c.digest
FROM checkpoints AS c
JOIN updates AS u ON c.stack_id = u.stack_id AND c.update_id = u.id
WHERE c.stack_id = $1 AND c.update_id <> $2
ORDER BY u.version DESC
LIMIT 1;

-- name: GetLatestOutputCheckpoint :one
-- Select the saved version and the running flag in the same snapshot.
-- Ordinary updates publish every save. A journal must finish successfully.
SELECT st.id AS stack_id, u.version,
    EXISTS (SELECT 1 FROM updates AS active WHERE active.stack_id = st.id
        AND active.status = 'running' AND active.dry_run = false AND active.kind <> 'preview') AS running
FROM stacks AS st
JOIN updates AS u ON u.stack_id = st.id
JOIN checkpoints AS c ON c.stack_id = u.stack_id AND c.update_id = u.id
WHERE st.namespace = sqlc.arg(namespace) AND st.project = sqlc.arg(project)
    AND st.name = sqlc.arg(name) AND st.deleted_at_ms IS NULL
    AND u.status <> 'not started' AND u.dry_run = false AND u.kind <> 'preview'
    AND (u.journal_version = 0 OR (u.status = 'succeeded' AND u.ended_at_ms <> 0))
ORDER BY u.version DESC
LIMIT 1;

-- name: StackExistsByID :one
SELECT id FROM stacks WHERE id = $1;

-- name: StateAtUpdate :one
SELECT u.version, u.ended_at_ms, u.created_by
FROM updates AS u
JOIN checkpoints AS c ON c.stack_id = u.stack_id AND c.update_id = u.id
WHERE u.stack_id = $1
  AND u.dry_run = FALSE AND u.kind <> 'preview'
  AND u.status <> 'not started'
  AND u.ended_at_ms > 0 AND u.ended_at_ms <= $2
ORDER BY u.version DESC
LIMIT 1;

-- name: FirstStateUpdateEnd :one
SELECT u.ended_at_ms
FROM updates AS u
JOIN checkpoints AS c ON c.stack_id = u.stack_id AND c.update_id = u.id
WHERE u.stack_id = $1
  AND u.dry_run = FALSE AND u.kind <> 'preview'
  AND u.status <> 'not started'
  AND u.ended_at_ms > 0
ORDER BY u.version ASC
LIMIT 1;

-- name: RunningUpdateAt :one
SELECT u.version
FROM updates AS u
WHERE u.stack_id = $1
  AND u.version > $3
  AND u.dry_run = FALSE AND u.kind <> 'preview'
  AND u.status <> 'not started'
  AND u.started_at_ms <= $2
  AND (u.ended_at_ms = 0 OR u.ended_at_ms > $2)
ORDER BY u.version DESC
LIMIT 1;

-- name: GetCheckpointByUpdate :one
SELECT c.stack_id, n.id AS namespace_id, c.update_id, c.lease_digest, c.schema_version, c.sequence,
       c.digest, c.invalid, c.features, c.saved_at_ms,
       c.blob_key, c.size, c.blob_size, c.blob_md5
FROM checkpoints AS c
JOIN stacks AS st ON st.id = c.stack_id
JOIN namespaces AS n ON n.name = st.namespace
WHERE c.stack_id = $1 AND c.update_id = $2;

-- name: GetCheckpointByUpdateRef :one
-- GetCheckpointByUpdate for a stack reference: one statement finds the stack
-- and reads the checkpoint, so the read needs no transaction. No stack and no
-- checkpoint both return no row.
SELECT c.stack_id, n.id AS namespace_id, c.update_id, c.lease_digest, c.schema_version, c.sequence,
       c.digest, c.invalid, c.features, c.saved_at_ms,
       c.blob_key, c.size, c.blob_size, c.blob_md5
FROM checkpoints AS c
JOIN stacks AS st ON st.id = c.stack_id
JOIN namespaces AS n ON n.name = st.namespace
WHERE st.namespace = @namespace AND st.project = @project AND st.name = @name AND st.deleted_at_ms IS NULL AND c.update_id = @update_id;

-- name: GetCheckpointByVersion :one
-- One statement finds the stack by its reference and reads the checkpoint, so
-- the read needs no transaction. No stack and no checkpoint both return no row.
SELECT c.stack_id, n.id AS namespace_id, c.update_id, c.lease_digest, c.schema_version, c.sequence,
       c.digest, c.invalid, c.features, c.saved_at_ms,
       c.blob_key, c.size, c.blob_size, c.blob_md5
FROM checkpoints AS c
JOIN updates AS u ON c.stack_id = u.stack_id AND c.update_id = u.id
JOIN stacks AS st ON st.id = c.stack_id
JOIN namespaces AS n ON n.name = st.namespace
WHERE st.namespace = @namespace AND st.project = @project AND st.name = @name AND st.deleted_at_ms IS NULL AND u.version = @version;

-- name: PutCheckpoint :one
-- The row of the update decides which write wins. The conflict update runs only
-- for a write without a sequence number, or for a sequence above the stored one,
-- and the database checks that against the latest committed row, so two writers
-- of one sequence cannot both land. No row means that the write lost.
-- The row that the write returns holds the time of the database clock after the
-- write, and so after every lock wait of the statement. The caller checks the
-- attempt window with it, so the check needs no round trip of its own.
INSERT INTO checkpoints (
    stack_id, update_id, lease_digest, schema_version, sequence,
    digest, invalid, features, saved_at_ms,
    blob_key, size, blob_size, blob_md5
) VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10, $11, $12, $13)
ON CONFLICT (stack_id, update_id) DO UPDATE SET
    lease_digest = excluded.lease_digest,
    schema_version = excluded.schema_version,
    sequence = excluded.sequence,
    digest = excluded.digest,
    invalid = excluded.invalid,
    features = excluded.features,
    saved_at_ms = excluded.saved_at_ms,
    blob_key = excluded.blob_key,
    size = excluded.size,
    blob_size = excluded.blob_size,
    blob_md5 = excluded.blob_md5
WHERE excluded.sequence = 0 OR checkpoints.sequence < excluded.sequence
RETURNING FLOOR(EXTRACT(EPOCH FROM clock_timestamp()) * 1000)::bigint AS now_ms;

-- name: ListReferencedBlobKeys :many
-- Every blob key that a row of one live stack names, ordered, without
-- duplicates: the blobs of the checkpoints and the blobs of the journal
-- batches. A sweeper compares this set against the stored objects to find
-- blobs that no row references. The stack is the driving table, so one
-- statement tells a stack without keys (one row with an empty key) from a
-- stack that is missing or soft-deleted (no row), and the read needs no
-- transaction.
SELECT CAST(COALESCE(k.blob_key, '') AS TEXT) AS blob_key
FROM stacks AS st
LEFT JOIN (
    SELECT c.stack_id, c.blob_key FROM checkpoints AS c
    UNION
    SELECT j.stack_id, j.blob_key FROM update_journal AS j
) AS k ON k.stack_id = st.id
WHERE st.id = @stack_id AND st.deleted_at_ms IS NULL
ORDER BY 1;

-- name: BlobKeyNamed :one
-- Reports whether a checkpoint row or a journal batch row of the stack names
-- the blob key. The sweep reads it in the transaction that drops a mark, so a
-- row that still names the key keeps the blob.
SELECT EXISTS (
    SELECT 1 FROM checkpoints AS c
    WHERE c.stack_id = sqlc.arg(stack_id) AND c.blob_key = sqlc.arg(blob_key)
    UNION ALL
    SELECT 1 FROM update_journal AS j
    WHERE j.stack_id = sqlc.arg(stack_id) AND j.blob_key = sqlc.arg(blob_key)
) AS named;

-- name: DeleteSupersededMark :execrows
-- Deletes the mark of the blob key of the stack. A missing mark deletes no
-- row, which is not an error.
DELETE FROM checkpoint_supersedes
WHERE stack_id = sqlc.arg(stack_id) AND blob_key = sqlc.arg(blob_key);

-- name: ListSupersededBlobs :many
-- Every mark of one live stack, ordered by blob key: the blob that a later
-- save of the same update replaced, with the size of the stored blob and the
-- time of the save that replaced it. The stack is the driving table, so one
-- statement tells a stack without marks (one row with an empty key) from a
-- stack that is missing or soft-deleted (no row), and the read needs no
-- transaction.
SELECT CAST(COALESCE(m.blob_key, '') AS TEXT) AS blob_key,
       CAST(COALESCE(m.size, 0) AS BIGINT) AS size,
       CAST(COALESCE(m.superseded_at_ms, 0) AS BIGINT) AS superseded_at_ms
FROM stacks AS st
LEFT JOIN checkpoint_supersedes AS m ON m.stack_id = st.id
WHERE st.id = @stack_id AND st.deleted_at_ms IS NULL
ORDER BY 1;

-- name: ListSupersededMarks :many
-- One page of the marks of every live stack whose save replaced the blob
-- before the given time, ordered by stack ID and blob key. The read starts
-- after the cursor, so a sweep goes page by page. A soft-deleted stack has no
-- marks in the result.
SELECT m.stack_id, n.id AS namespace_id, m.blob_key, m.size,
       CAST(m.superseded_at_ms AS BIGINT) AS superseded_at_ms
FROM checkpoint_supersedes AS m
JOIN stacks AS st ON st.id = m.stack_id
JOIN namespaces AS n ON n.name = st.namespace
WHERE st.deleted_at_ms IS NULL
  AND m.superseded_at_ms < sqlc.arg(older_than_ms)
  AND (m.stack_id COLLATE "C" > sqlc.arg(after_stack_id)
    OR (m.stack_id = sqlc.arg(after_stack_id) AND m.blob_key COLLATE "C" > sqlc.arg(after_blob_key)))
ORDER BY m.stack_id COLLATE "C", m.blob_key COLLATE "C"
LIMIT sqlc.arg(page_limit);

-- name: MarkSupersededCheckpoint :exec
-- Marks the checkpoint blob that a save of the update replaces, with the time
-- of the database clock, from the same expression as the checkpoint upsert.
-- It marks only the row that still names the key that the sequence check read:
-- the row is not locked, and a concurrent attempt can replace it between the
-- read and the mark. The mark names the blob of that row and the size of the
-- stored blob, and a mark of an earlier save stays as it is.
INSERT INTO checkpoint_supersedes (blob_key, stack_id, update_id, size, superseded_at_ms)
SELECT c.blob_key, c.stack_id, c.update_id, COALESCE(c.blob_size, 0),
       FLOOR(EXTRACT(EPOCH FROM clock_timestamp()) * 1000)::bigint
FROM checkpoints AS c
WHERE c.stack_id = @stack_id AND c.update_id = @update_id
  AND c.blob_key <> @blob_key AND c.blob_key = @read_key
ON CONFLICT (blob_key) DO NOTHING;

-- name: SoftDeleteStack :execrows
-- Moves the name to deleted_name and frees it (ADR 47). A stack name cannot
-- hold ":", so "deleted:" and the ID never match a lookup by name.
UPDATE stacks
SET deleted_name = name, name = 'deleted:' || id, deleted_at_ms = $1
WHERE id = $2 AND deleted_at_ms IS NULL;

-- name: AppendEvents :exec
-- Writes the rows of one batch with one statement. A row whose sequence the
-- update already has is skipped, so a retried batch stays harmless.
INSERT INTO update_events (stack_id, update_id, sequence, timestamp_ms, payload)
SELECT @stack_id::text, @update_id::text, s.sequence, t.timestamp_ms, p.payload
FROM unnest(@sequences::bigint[]) WITH ORDINALITY AS s (sequence, n)
JOIN unnest(@timestamps_ms::bigint[]) WITH ORDINALITY AS t (timestamp_ms, n) ON t.n = s.n
JOIN unnest(@payloads::bytea[]) WITH ORDINALITY AS p (payload, n) ON p.n = s.n
ORDER BY s.n
ON CONFLICT DO NOTHING;

-- name: ListEvents :many
-- One statement finds the stack by its reference, checks the update and reads
-- the page of events, so the read needs no transaction. No stack and no update
-- both return no row. An update with no event in the page returns one row
-- with has_event false.
SELECT (e.sequence IS NOT NULL)::BOOLEAN AS has_event,
       COALESCE(e.sequence, 0)::BIGINT AS sequence,
       COALESCE(e.timestamp_ms, 0)::BIGINT AS timestamp_ms,
       COALESCE(e.payload, ''::BYTEA)::BYTEA AS payload
FROM updates AS u
JOIN stacks AS st ON st.id = u.stack_id
LEFT JOIN LATERAL (
    SELECT ev.sequence, ev.timestamp_ms, ev.payload
    FROM update_events AS ev
    WHERE ev.stack_id = u.stack_id AND ev.update_id = u.id AND ev.sequence > @after
    ORDER BY ev.sequence
    LIMIT @page_limit
) AS e ON TRUE
WHERE st.namespace = @namespace AND st.project = @project AND st.name = @name AND st.deleted_at_ms IS NULL AND u.id = @id
ORDER BY e.sequence;

-- name: CreateSecretKey :execrows
INSERT INTO secret_keys (namespace, stack_id, wrapper_id, ciphertext, created_at_ms)
VALUES ($1, $2, $3, $4, $5)
ON CONFLICT DO NOTHING;

-- name: GetSecretKey :one
SELECT namespace, stack_id, wrapper_id, ciphertext, created_at_ms
FROM secret_keys
WHERE namespace = $1 AND stack_id = $2;

-- name: GetSecretKeys :many
-- One read of the keys of many scopes. The statement matches the namespaces
-- and the stack IDs independently, so it can return a key of a pair that no
-- caller asked for. The caller keeps the rows of its own scopes.
SELECT namespace, stack_id, wrapper_id, ciphertext, created_at_ms
FROM secret_keys
WHERE namespace = ANY(@namespaces::text[]) AND stack_id = ANY(@stack_ids::text[]);

-- name: ListSecretWrapperIDs :many
SELECT DISTINCT wrapper_id
FROM secret_keys
ORDER BY wrapper_id;

-- name: DeleteSecretKeyOfScope :exec
-- The final delete of the data key of one scope: a namespace name and the ID
-- of the scope in it.
DELETE FROM secret_keys
WHERE namespace = sqlc.arg(namespace) AND stack_id = sqlc.arg(stack_id);

-- name: DeleteSecretKeysOfStack :exec
DELETE FROM secret_keys
WHERE stack_id = $1;

-- name: UpsertInventory :exec
-- The lock columns stay out of the upsert: other writes keep the lock a
-- running update or a held workspace published, and only UpdateInventoryLock
-- changes it.
INSERT INTO inventory (namespace, tool, name, unit_id, display_name, last_changed_ms, status, resource_count)
VALUES ($1, $2, $3, $4, $5, $6, $7, $8)
ON CONFLICT (namespace, tool, name) DO UPDATE SET
    unit_id = excluded.unit_id,
    display_name = excluded.display_name,
    last_changed_ms = excluded.last_changed_ms,
    status = excluded.status,
    resource_count = excluded.resource_count;

-- name: UpdateInventoryLock :exec
-- Publishes a lock change of one unit: holder with take time and operation
-- to set it, all NULL to clear it. The caller writes it in the same
-- transaction as the lock itself.
UPDATE inventory
SET lock_holder = $1, lock_since_ms = $2, lock_operation = $3
WHERE namespace = $4 AND tool = $5 AND name = $6;

-- name: UpdateInventoryLastRelease :exec
-- Publishes the last released lock of one workspace unit. The caller writes it
-- in the same transaction as the record on the workspace. An empty kind, empty
-- text and the time 0 mean no record.
UPDATE inventory
SET last_release_lock_id = $1, last_release_holder = $2, last_release_by = $3,
    last_release_kind = $4, last_release_at_ms = $5
WHERE namespace = $6 AND tool = $7 AND name = $8;

-- name: InsertDeletedInventory :exec
-- Records a deleted unit (ADR 47). The delete transaction removes the live
-- entry of the unit with DeleteInventory.
INSERT INTO inventory_deleted (namespace, tool, unit_id, name, deleted_at_ms, purge_after_ms)
VALUES ($1, $2, $3, $4, $5, $6);

-- name: ListDeletedInventory :many
-- Byte order (COLLATE "C"), as QueryDeletedUnits and inventory.PageDeleted
-- order, whatever the collation of the database.
SELECT namespace, tool, unit_id, name, deleted_at_ms, purge_after_ms
FROM inventory_deleted
WHERE namespace = $1
ORDER BY tool COLLATE "C", name COLLATE "C", unit_id COLLATE "C";

-- name: ListExpiredInventory :many
-- The first page of the deleted units of every namespace whose retention
-- ended at or before $1, for the retention sweep. Byte order
-- (COLLATE "C"), as inventory.PageExpired orders.
SELECT namespace, tool, unit_id, name, deleted_at_ms, purge_after_ms
FROM inventory_deleted
WHERE purge_after_ms <= $1
ORDER BY purge_after_ms, tool COLLATE "C", unit_id COLLATE "C"
LIMIT $2;

-- name: ListExpiredInventoryAfter :many
-- The page of ListExpiredInventory after the cursor (end of retention,
-- tool, unit ID). The lower bound on purge_after_ms lets the index scan
-- start at the cursor.
SELECT namespace, tool, unit_id, name, deleted_at_ms, purge_after_ms
FROM inventory_deleted
WHERE purge_after_ms <= sqlc.arg(now_ms)
  AND purge_after_ms >= sqlc.arg(after_ms)
  AND (purge_after_ms > sqlc.arg(after_ms)
    OR (purge_after_ms = sqlc.arg(after_ms) AND tool COLLATE "C" > sqlc.arg(after_tool))
    OR (purge_after_ms = sqlc.arg(after_ms) AND tool = sqlc.arg(after_tool)
      AND unit_id COLLATE "C" > sqlc.arg(after_unit_id)))
ORDER BY purge_after_ms, tool COLLATE "C", unit_id COLLATE "C"
LIMIT sqlc.arg(page_limit);

-- name: DeleteInventory :exec
DELETE FROM inventory
WHERE namespace = $1 AND tool = $2 AND name = $3;

-- name: DeleteInventoryLabels :exec
-- Removes the labels of one unit by its stable ID.
DELETE FROM inventory_labels
WHERE unit_id = $1;

-- name: DeleteInventoryLabelsByName :exec
-- Removes the labels of the unit that the live entry names. It runs before
-- DeleteInventory removes the entry.
DELETE FROM inventory_labels
WHERE unit_id IN (
    SELECT i.unit_id FROM inventory AS i WHERE i.namespace = $1 AND i.tool = $2 AND i.name = $3
);

-- name: CopyStackTagsToInventoryLabels :exec
-- Writes the tags of one stack as the labels of its unit. The caller removes
-- the old labels first, in the same transaction.
INSERT INTO inventory_labels (namespace, unit_id, label_key, label_value)
SELECT s.namespace, t.stack_id, t.name, t.value
FROM stack_tags AS t
JOIN stacks AS s ON s.id = t.stack_id
WHERE t.stack_id = $1;

-- name: ListInventoryLabels :many
-- Every label of the live units of a namespace.
SELECT unit_id, label_key, label_value
FROM inventory_labels
WHERE namespace = $1
ORDER BY unit_id, label_key;

-- name: AppendInventoryChange :one
-- Appends one row to the change log of the namespace that has the name now, in
-- one statement: it resolves the namespace, takes the next number of the log,
-- and writes the row with the name of the collection that holds the unit. No
-- row comes back when the namespace does not exist. The statement runs last in
-- the transaction of the write, after every other row lock, so the order of the
-- numbers is the order of the commits of the namespace.
WITH ns AS (
    SELECT id FROM namespaces WHERE namespaces.name = sqlc.arg(namespace_name)
), head AS (
    INSERT INTO inventory_change_heads (namespace_id, last_seq)
    SELECT id, 1 FROM ns
    ON CONFLICT (namespace_id) DO UPDATE SET last_seq = inventory_change_heads.last_seq + 1
    RETURNING namespace_id, last_seq
)
INSERT INTO inventory_changes (
    namespace_id, seq, at_ms, tool, unit_id, name, display_name, status, collection, kind, resource_count
)
SELECT
    head.namespace_id, head.last_seq, sqlc.arg(at_ms)::bigint, sqlc.arg(tool)::text, sqlc.arg(unit_id)::text,
    sqlc.arg(unit_name)::text, sqlc.arg(display_name)::text, sqlc.arg(status)::text,
    COALESCE((
        SELECT c.name
        FROM collection_members AS m
        JOIN collections AS c ON c.namespace = m.namespace AND c.name_key = m.collection_key
        WHERE m.unit_id = sqlc.arg(unit_id)::text
    ), '')::text,
    sqlc.arg(kind)::text, NULL
FROM head
RETURNING seq;

-- name: ListInventoryChanges :many
-- One page of the change log of a namespace in the order of the sequence.
SELECT namespace_id, seq, at_ms, tool, unit_id, name, display_name, status, collection, kind, resource_count
FROM inventory_changes
WHERE namespace_id = sqlc.arg(namespace_id)
  AND at_ms <= sqlc.arg(until_ms)
  AND seq > sqlc.arg(after_seq)
ORDER BY seq
LIMIT sqlc.arg(page_limit);

-- name: ListInventoryChangeBounds :many
-- For each unit of a namespace, the row with the highest sequence among the
-- rows at or before the time, and the row with the highest sequence of all.
-- ReplayAt and ReplayView need no other row. A skip scan on the index finds
-- each unit once, then two lookups on the index read its rows. The lookup at
-- the time reads the rows of the unit after the time, so the cost follows the
-- count of units and of the rows after the time.
WITH RECURSIVE units(tool, unit_id) AS (
    (SELECT f.tool, f.unit_id
     FROM inventory_changes AS f
     WHERE f.namespace_id = sqlc.arg(namespace_id)
     ORDER BY f.tool, f.unit_id
     LIMIT 1)
    UNION ALL
    SELECT n.tool, n.unit_id
    FROM units AS u
    CROSS JOIN LATERAL (
        SELECT s.tool, s.unit_id
        FROM inventory_changes AS s
        WHERE s.namespace_id = sqlc.arg(namespace_id) AND (s.tool, s.unit_id) > (u.tool, u.unit_id)
        ORDER BY s.tool, s.unit_id
        LIMIT 1
    ) AS n
)
SELECT r.namespace_id, r.seq, r.at_ms, r.tool, r.unit_id, r.name, r.display_name, r.status, r.collection,
       r.kind, r.resource_count
FROM units AS u
CROSS JOIN LATERAL (
    (SELECT a.namespace_id, a.seq, a.at_ms, a.tool, a.unit_id, a.name, a.display_name, a.status, a.collection,
            a.kind, a.resource_count
     FROM inventory_changes AS a
     WHERE a.namespace_id = sqlc.arg(namespace_id) AND a.tool = u.tool AND a.unit_id = u.unit_id
       AND a.at_ms <= sqlc.arg(at_ms)
     ORDER BY a.seq DESC
     LIMIT 1)
    UNION
    (SELECT l.namespace_id, l.seq, l.at_ms, l.tool, l.unit_id, l.name, l.display_name, l.status, l.collection,
            l.kind, l.resource_count
     FROM inventory_changes AS l
     WHERE l.namespace_id = sqlc.arg(namespace_id) AND l.tool = u.tool AND l.unit_id = u.unit_id
     ORDER BY l.seq DESC
     LIMIT 1)
) AS r
ORDER BY r.seq;

-- name: ListInventoryUnitBounds :many
-- The rows of ListInventoryChangeBounds for one unit.
(SELECT a.namespace_id, a.seq, a.at_ms, a.tool, a.unit_id, a.name, a.display_name, a.status, a.collection,
        a.kind, a.resource_count
 FROM inventory_changes AS a
 WHERE a.namespace_id = sqlc.arg(namespace_id) AND a.tool = sqlc.arg(tool) AND a.unit_id = sqlc.arg(unit_id)
   AND a.at_ms <= sqlc.arg(at_ms)
 ORDER BY a.seq DESC
 LIMIT 1)
UNION
(SELECT l.namespace_id, l.seq, l.at_ms, l.tool, l.unit_id, l.name, l.display_name, l.status, l.collection,
        l.kind, l.resource_count
 FROM inventory_changes AS l
 WHERE l.namespace_id = sqlc.arg(namespace_id) AND l.tool = sqlc.arg(tool) AND l.unit_id = sqlc.arg(unit_id)
 ORDER BY l.seq DESC
 LIMIT 1)
ORDER BY seq;

-- name: ListInventory :many
SELECT i.namespace, i.tool, i.name, i.unit_id, i.display_name, i.last_changed_ms, i.status, i.resource_count,
       i.lock_holder, i.lock_since_ms, i.lock_operation,
       i.last_release_lock_id, i.last_release_holder, i.last_release_by, i.last_release_kind,
       i.last_release_at_ms,
       COALESCE(c.name, '') AS collection,
       ul.holder AS unit_manual_holder, ul.reason AS unit_manual_reason, ul.since_ms AS unit_manual_since_ms,
       cl.holder AS collection_manual_holder, cl.reason AS collection_manual_reason,
       cl.since_ms AS collection_manual_since_ms,
       COALESCE(c.id, '') AS collection_id,
       nl.holder AS namespace_manual_holder, nl.reason AS namespace_manual_reason,
       nl.since_ms AS namespace_manual_since_ms,
       CAST(COALESCE(w.running_since_ms, 0) AS bigint) AS running_since_ms,
       CAST(w.running_since_ms IS NOT NULL AS INTEGER) AS has_running,
       CAST(COALESCE(w.queued_since_ms, 0) AS bigint) AS queued_since_ms,
       CAST(COALESCE(w.approval_since_ms, 0) AS bigint) AS approval_since_ms,
       CAST(w.queued_since_ms IS NOT NULL AS INTEGER) AS has_queued,
       CAST(w.approval_since_ms IS NOT NULL AS INTEGER) AS has_approval,
       COALESCE(ns.id, '') AS unit_namespace_id,
       COALESCE(w.namespace_id, '') AS wait_namespace_id
FROM inventory AS i
LEFT JOIN collection_members AS m ON m.unit_id = i.unit_id
LEFT JOIN collections AS c ON c.namespace = m.namespace AND c.name_key = m.collection_key
LEFT JOIN manual_locks AS ul ON ul.kind = 'unit' AND ul.object_id = i.unit_id
LEFT JOIN manual_locks AS cl ON cl.kind = 'collection' AND cl.object_id = c.id
LEFT JOIN namespaces AS ns ON ns.name = i.namespace
LEFT JOIN manual_locks AS nl ON nl.kind = 'namespace' AND nl.object_id = ns.id
LEFT JOIN (
    SELECT j.namespace_id, j.unit_id,
           CAST(MIN(CASE WHEN op.id IS NOT NULL THEN j.state_changed_at_ms END) AS bigint) AS running_since_ms,
           CAST(MIN(CASE WHEN j.state = 'queued' THEN j.state_changed_at_ms END) AS bigint) AS queued_since_ms,
           CAST(MIN(CASE WHEN j.state = 'awaiting-approval' THEN j.state_changed_at_ms END) AS bigint) AS approval_since_ms
    FROM jobs AS j
    -- Running needs a live claim of the current phase: the job runs, its
    -- operation runs, a runner owns the claim and the claim has not expired.
    -- Defense in depth: each of these checks stops a stale running state
    -- alone, so that a change of one check cannot skip the others.
    -- Defense in depth: the start key binds the operation to this job and its
    -- current phase, in the format of job.PhaseKey, and not only the
    -- operation ID that the job row names. The namespace binding is
    -- transitive: the start key binds the operation to this job row, and the
    -- namespace guards of the job read bind the job row to the namespace of
    -- the unit.
    LEFT JOIN durable_operations AS op ON j.state = 'running' AND op.id = j.current_operation
      AND op.start_key = j.id || '/' || CAST(j.current_phase AS text)
      AND op.state = 'running' AND op.claim_owner <> ''
      AND op.claim_expires_at_ms > FLOOR(EXTRACT(EPOCH FROM statement_timestamp()) * 1000)::bigint
    -- Defense in depth: the join below binds each job group to the namespace
    -- of its unit, and the adapter refuses a job group of another namespace.
    -- This filter stays so that a change of the join cannot skip it.
    WHERE j.namespace_id = (SELECT n.id FROM namespaces AS n WHERE n.name = $1)
      AND j.state NOT IN ('succeeded', 'failed', 'canceled', 'rejected', 'expired', 'blocked')
      AND j.state IN ('queued', 'awaiting-approval', 'running')
    GROUP BY j.namespace_id, j.unit_id
    -- Defense in depth: the join binds the job group to the namespace of its
    -- unit. The subquery keeps the jobs of one namespace, and the adapter
    -- refuses a job group of another namespace. The binding stays so that a
    -- change of the subquery cannot skip it.
) AS w ON w.namespace_id = ns.id AND w.unit_id = i.unit_id
WHERE i.namespace = $1
ORDER BY i.tool, i.name;

-- name: GetInventoryEntryByUnitID :one
-- One live unit by its stable ID, which is unique in the installation.
SELECT i.namespace, i.tool, i.name, i.unit_id, i.display_name, i.last_changed_ms, i.status, i.resource_count,
       i.lock_holder, i.lock_since_ms, i.lock_operation,
       i.last_release_lock_id, i.last_release_holder, i.last_release_by, i.last_release_kind,
       i.last_release_at_ms,
       COALESCE(c.name, '') AS collection,
       ul.holder AS unit_manual_holder, ul.reason AS unit_manual_reason, ul.since_ms AS unit_manual_since_ms,
       cl.holder AS collection_manual_holder, cl.reason AS collection_manual_reason,
       cl.since_ms AS collection_manual_since_ms,
       COALESCE(c.id, '') AS collection_id,
       nl.holder AS namespace_manual_holder, nl.reason AS namespace_manual_reason,
       nl.since_ms AS namespace_manual_since_ms,
       CAST(COALESCE(w.running_since_ms, 0) AS bigint) AS running_since_ms,
       CAST(w.running_since_ms IS NOT NULL AS INTEGER) AS has_running,
       CAST(COALESCE(w.queued_since_ms, 0) AS bigint) AS queued_since_ms,
       CAST(COALESCE(w.approval_since_ms, 0) AS bigint) AS approval_since_ms,
       CAST(w.queued_since_ms IS NOT NULL AS INTEGER) AS has_queued,
       CAST(w.approval_since_ms IS NOT NULL AS INTEGER) AS has_approval,
       COALESCE(ns.id, '') AS unit_namespace_id,
       COALESCE(w.namespace_id, '') AS wait_namespace_id
FROM inventory AS i
LEFT JOIN collection_members AS m ON m.unit_id = i.unit_id
LEFT JOIN collections AS c ON c.namespace = m.namespace AND c.name_key = m.collection_key
LEFT JOIN manual_locks AS ul ON ul.kind = 'unit' AND ul.object_id = i.unit_id
LEFT JOIN manual_locks AS cl ON cl.kind = 'collection' AND cl.object_id = c.id
LEFT JOIN namespaces AS ns ON ns.name = i.namespace
LEFT JOIN manual_locks AS nl ON nl.kind = 'namespace' AND nl.object_id = ns.id
LEFT JOIN (
    SELECT j.namespace_id, j.unit_id,
           CAST(MIN(CASE WHEN op.id IS NOT NULL THEN j.state_changed_at_ms END) AS bigint) AS running_since_ms,
           CAST(MIN(CASE WHEN j.state = 'queued' THEN j.state_changed_at_ms END) AS bigint) AS queued_since_ms,
           CAST(MIN(CASE WHEN j.state = 'awaiting-approval' THEN j.state_changed_at_ms END) AS bigint) AS approval_since_ms
    FROM jobs AS j
    -- Running needs a live claim of the current phase: the job runs, its
    -- operation runs, a runner owns the claim and the claim has not expired.
    -- Defense in depth: each of these checks stops a stale running state
    -- alone, so that a change of one check cannot skip the others.
    -- Defense in depth: the start key binds the operation to this job and its
    -- current phase, in the format of job.PhaseKey, and not only the
    -- operation ID that the job row names. The namespace binding is
    -- transitive: the start key binds the operation to this job row, and the
    -- namespace guards of the job read bind the job row to the namespace of
    -- the unit.
    LEFT JOIN durable_operations AS op ON j.state = 'running' AND op.id = j.current_operation
      AND op.start_key = j.id || '/' || CAST(j.current_phase AS text)
      AND op.state = 'running' AND op.claim_owner <> ''
      AND op.claim_expires_at_ms > FLOOR(EXTRACT(EPOCH FROM statement_timestamp()) * 1000)::bigint
    WHERE j.unit_id = $1
      AND j.state NOT IN ('succeeded', 'failed', 'canceled', 'rejected', 'expired', 'blocked')
      AND j.state IN ('queued', 'awaiting-approval', 'running')
    GROUP BY j.namespace_id, j.unit_id
    -- Defense in depth: the join binds the job group to the namespace of its
    -- unit. The adapter refuses a job group of another namespace too. The
    -- binding stays so that a change of the adapter cannot skip it.
) AS w ON w.namespace_id = ns.id AND w.unit_id = i.unit_id
WHERE i.unit_id = $1;

-- name: GetUnitNamespaceByID :one
-- The namespace of one live unit by its stable ID.
SELECT namespace FROM inventory WHERE unit_id = $1;

-- name: ListInventoryUnitLabels :many
-- Every label of one live unit.
SELECT label_key, label_value
FROM inventory_labels
WHERE unit_id = $1
ORDER BY label_key;

-- name: CreateWorkspace :execrows
INSERT INTO workspaces (
    id, namespace, name, revision, lock_id, lock_holder, lock_reason, lock_token_id, lock_job_id,
    locked_at_ms, current_state_version_id, created_at_ms, updated_at_ms,
    allow_forced_writes, allow_unlocked_writes, last_release_lock_id, last_release_holder,
    last_release_by, last_release_kind, last_release_at_ms
) VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10, $11, $12, $13, $14, $15, $16, $17, $18, $19, $20)
ON CONFLICT DO NOTHING;

-- name: GetWorkspace :one
SELECT id, namespace, name, revision, lock_id, lock_holder, lock_reason, lock_token_id, lock_job_id,
       locked_at_ms, current_state_version_id, state_generation, created_at_ms, updated_at_ms, allow_forced_writes, allow_unlocked_writes,
       deleted_at_ms, deleted_name,
       last_release_lock_id, last_release_holder, last_release_by, last_release_kind, last_release_at_ms
FROM workspaces
WHERE namespace = $1 AND name = $2 AND deleted_at_ms IS NULL;

-- name: WorkspaceForPublication :one
SELECT id, namespace, name, revision, lock_id, lock_holder, lock_reason, lock_token_id, lock_job_id,
       locked_at_ms, current_state_version_id, state_generation, created_at_ms, updated_at_ms, allow_forced_writes, allow_unlocked_writes,
       deleted_at_ms, deleted_name,
       last_release_lock_id, last_release_holder, last_release_by, last_release_kind, last_release_at_ms
FROM workspaces
WHERE workspaces.id = @id AND workspaces.namespace = @namespace AND num_nulls(deleted_at_ms) = 1 FOR UPDATE;

-- name: ValidPublication :one
-- Check the pointer after the workspace lock has been acquired.
SELECT EXISTS (
    SELECT 1 FROM state_versions
    WHERE id = @id AND workspace_id = @workspace_id AND status = 'finalized'
);

-- name: GetWorkspaceByID :one
-- The live check is num_nulls(deleted_at_ms) = 1, not IS NULL, so the
-- partial index workspaces_live_name cannot serve this lookup by ID.
-- Only NULL reads as live: a stored -1 or 0 does not, as with IS NULL.
SELECT id, namespace, name, revision, lock_id, lock_holder, lock_reason, lock_token_id, lock_job_id,
       locked_at_ms, current_state_version_id, state_generation, created_at_ms, updated_at_ms, allow_forced_writes, allow_unlocked_writes,
       deleted_at_ms, deleted_name,
       last_release_lock_id, last_release_holder, last_release_by, last_release_kind, last_release_at_ms
FROM workspaces
WHERE id = $1 AND num_nulls(deleted_at_ms) = 1;

-- name: ReadWorkspace :one
-- The read behind the store port: the workspace with the ID of its namespace,
-- from the join with the namespace row, so a caller needs no second read.
SELECT sqlc.embed(w), n.id AS namespace_id,
       EXISTS (SELECT 1 FROM collection_members AS m WHERE m.unit_id = w.id AND m.namespace = w.namespace) AS in_collection
FROM workspaces AS w
JOIN namespaces AS n ON n.name = w.namespace
WHERE w.namespace = $1 AND w.name = $2 AND w.deleted_at_ms IS NULL;

-- name: ReadWorkspaceByID :one
-- The live check is num_nulls(deleted_at_ms) = 1, not IS NULL, so the
-- partial index workspaces_live_name cannot serve this lookup by ID.
-- Only NULL reads as live: a stored -1 or 0 does not, as with IS NULL.
SELECT sqlc.embed(w), n.id AS namespace_id,
       EXISTS (SELECT 1 FROM collection_members AS m WHERE m.unit_id = w.id AND m.namespace = w.namespace) AS in_collection
FROM workspaces AS w
JOIN namespaces AS n ON n.name = w.namespace
WHERE w.id = $1 AND num_nulls(w.deleted_at_ms) = 1;

-- name: ReadWorkspaces :many
SELECT sqlc.embed(w), n.id AS namespace_id
FROM workspaces AS w
JOIN namespaces AS n ON n.name = w.namespace
WHERE w.namespace = $1 AND w.deleted_at_ms IS NULL
ORDER BY w.name;

-- name: ListStateOwners :many
-- The workspaces of state versions for the backup, live and deleted: a backup
-- holds the state of a deleted workspace until its retention period ends. No
-- other read may use this query, because each other read hides a deleted
-- workspace.
SELECT w.id, w.namespace, n.id AS namespace_id, CAST(COALESCE(w.deleted_name, w.name) AS TEXT) AS name,
       (w.deleted_at_ms IS NOT NULL)::bool AS deleted
FROM workspaces AS w
JOIN namespaces AS n ON n.name = w.namespace
WHERE w.id = ANY(@ids::text[]);

-- name: CountWorkspacePage :one
-- The count of the live workspaces of a namespace whose name holds the
-- search, for the total of a workspace page.
SELECT COUNT(*)
FROM workspaces AS w
WHERE w.namespace = sqlc.arg(namespace) AND w.deleted_at_ms IS NULL AND strpos(w.name, sqlc.arg(name_contains)) > 0;

-- name: ReadWorkspacePage :many
-- One page of the live workspaces of a namespace whose name holds the search,
-- in the order of ReadWorkspaces. The inner query finds the names of the page
-- in the index of the live workspace names alone, so an offset skips index
-- entries and no table rows. The outer query reads the rows of the page by
-- name = ANY of that array, so the names are in the index condition of each
-- plan. A join on the names let a plan with no table statistics read all the
-- live workspaces of the namespace for each name of the page.
SELECT sqlc.embed(w), n.id AS namespace_id
FROM workspaces AS w
JOIN namespaces AS n ON n.name = w.namespace
WHERE w.namespace = sqlc.arg(namespace) AND w.deleted_at_ms IS NULL
    AND w.name = ANY (ARRAY(
        SELECT p.name
        FROM workspaces AS p
        WHERE p.namespace = sqlc.arg(namespace) AND p.deleted_at_ms IS NULL AND strpos(p.name, sqlc.arg(name_contains)) > 0
        ORDER BY p.name
        LIMIT sqlc.arg(page_limit) OFFSET sqlc.arg(page_offset)
    ))
ORDER BY w.name;

-- name: LockWorkspaceForFinalize :one
-- Locks the workspace row so two finalizes on one workspace cannot both pass
-- the serial check.
-- The live check is num_nulls(deleted_at_ms) = 1, not IS NULL, so the
-- partial index workspaces_live_name cannot serve this lookup by ID.
-- Only NULL reads as live: a stored -1 or 0 does not, as with IS NULL.
SELECT id, namespace, name, revision, lock_id, lock_holder, lock_reason, lock_token_id, lock_job_id,
       locked_at_ms, current_state_version_id, state_generation, created_at_ms, updated_at_ms, allow_forced_writes, allow_unlocked_writes,
       deleted_at_ms, deleted_name,
       last_release_lock_id, last_release_holder, last_release_by, last_release_kind, last_release_at_ms
FROM workspaces
WHERE id = $1 AND num_nulls(deleted_at_ms) = 1
FOR UPDATE;

-- name: ListWorkspaces :many
SELECT id, namespace, name, revision, lock_id, lock_holder, lock_reason, lock_token_id, lock_job_id,
       locked_at_ms, current_state_version_id, state_generation, created_at_ms, updated_at_ms, allow_forced_writes, allow_unlocked_writes,
       deleted_at_ms, deleted_name,
       last_release_lock_id, last_release_holder, last_release_by, last_release_kind, last_release_at_ms
FROM workspaces
WHERE namespace = $1 AND deleted_at_ms IS NULL
ORDER BY name;

-- name: SaveWorkspace :execrows
-- A compare-and-swap: it changes nothing unless the stored revision is the
-- one the caller read. The current state pointer stays: only FinalizeStateVersion moves it.
UPDATE workspaces
SET revision = @revision, lock_id = @lock_id, lock_holder = @lock_holder,
    lock_reason = @lock_reason, lock_token_id = @lock_token_id, lock_job_id = @lock_job_id, locked_at_ms = @locked_at_ms,
    updated_at_ms = @updated_at_ms,
    allow_forced_writes = @allow_forced_writes, allow_unlocked_writes = @allow_unlocked_writes,
    last_release_lock_id = @last_release_lock_id, last_release_holder = @last_release_holder,
    last_release_by = @last_release_by, last_release_kind = @last_release_kind,
    last_release_at_ms = @last_release_at_ms
WHERE id = @id AND revision = @expected_revision;

-- name: WorkspaceExists :one
-- The live check is num_nulls(deleted_at_ms) = 1, not IS NULL, so the
-- partial index workspaces_live_name cannot serve this lookup by ID.
-- Only NULL reads as live: a stored -1 or 0 does not, as with IS NULL.
SELECT EXISTS (
    SELECT 1 FROM workspaces WHERE id = $1 AND num_nulls(deleted_at_ms) = 1
);

-- name: SoftDeleteWorkspace :execrows
-- Moves the name to deleted_name and frees it (ADR 47). A workspace name
-- cannot hold ":", so "deleted:" and the ID never match a lookup by name. The
-- revision moves on, so a concurrent compare-and-swap of the row fails.
-- The live check is num_nulls(deleted_at_ms) = 1, not IS NULL, so the
-- partial index workspaces_live_name cannot serve this lookup by ID.
-- Only NULL reads as live: a stored -1 or 0 does not, as with IS NULL.
UPDATE workspaces
SET deleted_name = name, name = 'deleted:' || id, deleted_at_ms = $1, revision = revision + 1
WHERE id = $2 AND num_nulls(deleted_at_ms) = 1;

-- name: CountPendingConfigVersions :one
-- The versions of a workspace that wait for an upload whose capability is
-- valid at now_ms.
SELECT COUNT(*) FROM configuration_versions
WHERE workspace_id = sqlc.arg(workspace_id) AND state = 'pending' AND upload_expires_at_ms > sqlc.arg(now_ms);

-- name: CountRemoteRuns :one
SELECT COUNT(*) FROM remote_runs WHERE workspace_id = sqlc.arg(workspace_id);

-- name: DeleteConfigVersionsOfWorkspace :exec
DELETE FROM configuration_versions WHERE workspace_id = sqlc.arg(workspace_id);

-- name: DeleteRemoteRunsOfWorkspace :exec
DELETE FROM remote_runs WHERE workspace_id = sqlc.arg(workspace_id);

-- name: EndRemoteRun :execrows
-- Ends a run one time. A run that ended stays as it is, and a run whose job
-- exists ends with its job.
UPDATE remote_runs SET end_state = sqlc.arg(end_state), reason = sqlc.arg(reason), ended_at_ms = sqlc.arg(ended_at_ms)
WHERE remote_runs.id = sqlc.arg(id) AND end_state = ''
  AND NOT EXISTS (SELECT 1 FROM jobs AS j WHERE j.id = sqlc.arg(job_id));

-- name: FinishConfigVersion :execrows
-- Stores the result of the upload of a version that waits. The first upload
-- takes the version.
UPDATE configuration_versions
SET state = sqlc.arg(state), body_mac = sqlc.arg(body_mac), uploaded_at_ms = sqlc.arg(uploaded_at_ms),
    file_set = sqlc.arg(file_set), reason = sqlc.arg(reason)
WHERE id = sqlc.arg(id) AND state = 'pending';

-- name: GetConfigVersion :one
SELECT id, workspace_id, created_by, created_at_ms, speculative, state, upload_digest, upload_expires_at_ms,
       uploaded_at_ms, body_mac, file_set, reason
FROM configuration_versions WHERE id = sqlc.arg(id);

-- name: GetLiveConfigVersion :one
-- One version of a live workspace of the namespace.
SELECT v.id, v.workspace_id, v.created_by, v.created_at_ms, v.speculative, v.state, v.upload_digest,
       v.upload_expires_at_ms, v.uploaded_at_ms, v.body_mac, v.file_set, v.reason
FROM configuration_versions AS v JOIN workspaces AS w ON w.id = v.workspace_id
WHERE v.id = sqlc.arg(id) AND w.namespace = sqlc.arg(namespace) AND w.deleted_at_ms IS NULL;

-- name: GetLiveRemoteRun :one
-- One run of a live workspace of the namespace.
SELECT r.id, r.workspace_id, r.configuration_version_id, r.created_by, r.created_at_ms, r.message, r.end_state,
       r.reason, r.ended_at_ms
FROM remote_runs AS r JOIN workspaces AS w ON w.id = r.workspace_id
WHERE r.id = sqlc.arg(id) AND w.namespace = sqlc.arg(namespace) AND w.deleted_at_ms IS NULL;

-- name: GetRemoteRun :one
SELECT id, workspace_id, configuration_version_id, created_by, created_at_ms, message, end_state, reason, ended_at_ms
FROM remote_runs WHERE id = sqlc.arg(id);

-- name: InsertConfigVersion :exec
INSERT INTO configuration_versions (
    id, workspace_id, created_by, created_at_ms, speculative, state, upload_digest, upload_expires_at_ms
) VALUES (
    sqlc.arg(id), sqlc.arg(workspace_id), sqlc.arg(created_by), sqlc.arg(created_at_ms), sqlc.arg(speculative),
    'pending', sqlc.arg(upload_digest), sqlc.arg(upload_expires_at_ms)
);

-- name: InsertRemoteRun :execrows
-- Stores a run only when its version is an uploaded one of the same workspace.
-- The foreign key of the version and the workspace refuses the pair too.
INSERT INTO remote_runs (id, workspace_id, configuration_version_id, created_by, created_at_ms, message)
SELECT CAST(sqlc.arg(id) AS TEXT), v.workspace_id, v.id, CAST(sqlc.arg(created_by) AS TEXT),
       CAST(sqlc.arg(created_at_ms) AS BIGINT), CAST(sqlc.arg(message) AS TEXT)
FROM configuration_versions AS v
WHERE v.id = sqlc.arg(configuration_version_id) AND v.workspace_id = sqlc.arg(workspace_id) AND v.state = 'uploaded';

-- name: ListRemoteRuns :many
SELECT id, workspace_id, configuration_version_id, created_by, created_at_ms, message, end_state, reason, ended_at_ms
FROM remote_runs WHERE workspace_id = sqlc.arg(workspace_id)
ORDER BY created_at_ms DESC, id DESC
LIMIT sqlc.arg(row_limit)::bigint OFFSET sqlc.arg(row_offset)::bigint;

-- name: DeleteStateVersionsOfWorkspace :exec
-- Removes every state version of one workspace, pending and finalized.
DELETE FROM state_versions
WHERE workspace_id = $1;

-- name: CreateStateVersion :exec
INSERT INTO state_versions (
    id, workspace_id, status, serial, lineage, md5, size, content_key, outputs,
    force, upload_digest, upload_expires_at_ms, holder, lock_id, created_at_ms, finalized_at_ms,
    restored_from, sealed, sensitive_marks, fenced_by, unlocked_write, origin_job, origin_attempt
) VALUES (
    $1, $2, $3, $4, $5, $6, $7, $8, $9, $10, $11, $12, $13, $14, $15, $16, $17, $18, $19, $20, $21, $22, $23
);

-- name: GetLatestStateVersionOfClaim :one
-- The last version that a merge committed under the claim. The finalize time
-- orders the commits of a workspace, and each merge has the next serial.
SELECT id, workspace_id, status, serial, lineage, md5, size, content_key, outputs,
       force, upload_digest, upload_expires_at_ms, holder, lock_id, created_at_ms, finalized_at_ms,
       restored_from, sealed, sensitive_marks, fenced_by, unlocked_write, origin_job, client_encrypted, received_md5, received_size,
       parent_version_id, base_version_id, claim_id, origin_attempt
FROM state_versions
WHERE workspace_id = $1 AND claim_id = $2 AND claim_id <> '' AND status = 'finalized'
ORDER BY finalized_at_ms DESC, serial DESC
LIMIT 1;

-- name: GetStateVersion :one
SELECT id, workspace_id, status, serial, lineage, md5, size, content_key, outputs,
       force, upload_digest, upload_expires_at_ms, holder, lock_id, created_at_ms, finalized_at_ms,
       restored_from, sealed, sensitive_marks, fenced_by, unlocked_write, origin_job, client_encrypted, received_md5, received_size,
       parent_version_id, base_version_id, claim_id, origin_attempt
FROM state_versions
WHERE id = $1;

-- name: GetStateVersions :many
SELECT id, workspace_id, status, serial, lineage, md5, size, content_key, outputs,
       force, upload_digest, upload_expires_at_ms, holder, lock_id, created_at_ms, finalized_at_ms,
       restored_from, sealed, sensitive_marks, fenced_by, unlocked_write, origin_job, client_encrypted, received_md5, received_size,
       parent_version_id, base_version_id, claim_id, origin_attempt
FROM state_versions
WHERE id = ANY(@ids::text[]);

-- name: GetStateVersionStatus :one
SELECT status FROM state_versions
WHERE workspace_id = @workspace_id AND id = @id;

-- name: GetUploadVersion :one
-- Check the capability before returning the namespace to the caller.
SELECT sqlc.embed(v), w.namespace
FROM state_versions v JOIN workspaces w ON w.id = v.workspace_id
WHERE v.id = $1;

-- name: GetWorkspaceStateVersion :one
-- One state version, only when it belongs to the workspace in the namespace.
SELECT sv.*
FROM state_versions sv
JOIN workspaces w ON w.id = sv.workspace_id
WHERE sv.id = $1 AND sv.workspace_id = $2 AND w.namespace = $3;

-- name: ListStateVersionHistory :many
-- A page of stable identifiers, with no state bytes or output values.
SELECT v.id, v.parent_version_id, v.base_version_id, v.claim_id, v.origin_job, v.finalized_at_ms,
       COALESCE(c.strict_case, '') AS strict_case
FROM state_versions AS v JOIN workspaces AS w ON w.id = v.workspace_id
LEFT JOIN workspace_claims AS c ON c.id = v.claim_id AND c.workspace_id = v.workspace_id
WHERE w.namespace = @namespace AND v.workspace_id = @workspace_id
  AND v.status = 'finalized' AND v.finalized_at_ms <= @at_ms
ORDER BY v.finalized_at_ms DESC, v.id DESC LIMIT 100;

-- name: ListStateVersions :many
-- Finalized versions of one workspace, newest first. Ties on finalize time
-- break by ID, as the port comment promises. The caller normalizes the page.
SELECT id, workspace_id, status, serial, lineage, md5, size, content_key, outputs,
       force, upload_digest, upload_expires_at_ms, holder, lock_id, created_at_ms, finalized_at_ms,
       restored_from, sealed, sensitive_marks, fenced_by, unlocked_write, origin_job, client_encrypted, received_md5, received_size,
       parent_version_id, base_version_id, claim_id, origin_attempt
FROM state_versions
WHERE workspace_id = $1 AND status = 'finalized'
ORDER BY finalized_at_ms DESC, id ASC
LIMIT $2 OFFSET $3;

-- name: WorkspaceExistsByID :one
-- A workspace by its ID, a soft-deleted one included.
SELECT id FROM workspaces WHERE id = $1;

-- name: WorkspaceStateAt :one
-- The finalized state version with the latest finalize time at or before a
-- time. A finalize stamps a time after every earlier finalize of the
-- workspace, so the version that became current last has the latest finalize
-- time, and a read at the present agrees with the current pointer. Ties break
-- by ID, as in the state version list; only rows that the stamp did not write
-- can tie. The index on (workspace_id, finalized_at_ms DESC) serves the order.
SELECT id, finalized_at_ms, holder
FROM state_versions
WHERE workspace_id = $1 AND status = 'finalized' AND finalized_at_ms <= $2
ORDER BY finalized_at_ms DESC, id ASC
LIMIT 1;

-- name: LatestWorkspaceStateFinalize :one
-- The latest finalize time of the finalized state versions of a workspace. A
-- finalize stamps a later time than this one, in the same transaction.
SELECT finalized_at_ms
FROM state_versions
WHERE workspace_id = $1 AND status = 'finalized'
ORDER BY finalized_at_ms DESC
LIMIT 1;

-- name: FirstWorkspaceStateFinalize :one
-- The finalize time of the first finalized state version of a workspace.
SELECT finalized_at_ms
FROM state_versions
WHERE workspace_id = $1 AND status = 'finalized'
ORDER BY finalized_at_ms ASC, id ASC
LIMIT 1;

-- name: CountStateVersions :one
SELECT COUNT(*)
FROM state_versions
WHERE workspace_id = $1 AND status = 'finalized';

-- name: CountPendingStateVersions :one
SELECT COUNT(*)
FROM state_versions
WHERE workspace_id = $1 AND status = 'pending';

-- name: LockWorkspaceForDeclare :one
-- Locks the workspace row so concurrent declares cannot both pass the
-- pending cap.
-- The live check is num_nulls(deleted_at_ms) = 1, not IS NULL, so the
-- partial index workspaces_live_name cannot serve this lookup by ID.
-- Only NULL reads as live: a stored -1 or 0 does not, as with IS NULL.
SELECT id, namespace, name, revision, lock_id, lock_holder, lock_reason, lock_token_id, lock_job_id,
       locked_at_ms, current_state_version_id, state_generation, created_at_ms, updated_at_ms, allow_forced_writes, allow_unlocked_writes,
       deleted_at_ms, deleted_name,
       last_release_lock_id, last_release_holder, last_release_by, last_release_kind, last_release_at_ms
FROM workspaces
WHERE id = $1 AND num_nulls(deleted_at_ms) = 1
FOR UPDATE;

-- name: ListStateContentKeys :many
-- Every blob key the versions of one workspace name, without the empty ones.
-- The workspace is the driving table, so one statement tells a workspace
-- without keys (one row with an empty key) from a workspace that does not
-- exist (no row). A soft-deleted workspace still has its row and its keys.
SELECT CAST(COALESCE(k.content_key, '') AS TEXT) AS content_key
FROM workspaces AS w
LEFT JOIN state_versions AS k ON k.workspace_id = w.id AND k.content_key <> ''
WHERE w.id = $1;

-- name: ListExpiredPendingStateVersions :many
-- Expired pending versions of one workspace, oldest expiry first. Ties on
-- expiry break by ID, as the port comment promises.
SELECT id, workspace_id, status, serial, lineage, md5, size, content_key, outputs,
       force, upload_digest, upload_expires_at_ms, holder, lock_id, created_at_ms, finalized_at_ms,
       restored_from, sealed, sensitive_marks, fenced_by, unlocked_write, origin_job, client_encrypted, received_md5, received_size,
       parent_version_id, base_version_id, claim_id, origin_attempt
FROM state_versions
WHERE workspace_id = $1 AND status = 'pending' AND upload_expires_at_ms < $2
ORDER BY upload_expires_at_ms ASC, id ASC;

-- name: DeleteStateVersion :execrows
-- Deletes one pending version. A finalized version matches no row, so a
-- concurrent finalize wins over a sweep: the sweep then skips the version.
DELETE FROM state_versions
WHERE id = $1 AND status = 'pending';

-- name: SetClientEncrypted :execrows
-- Records the client-encryption bit of a finalized version whose bit is not known.
-- The content key ties the bit to the content that the server read. A version with a
-- bit matches no row, so a known bit never changes.
UPDATE state_versions
SET client_encrypted = @client_encrypted
WHERE id = @id AND workspace_id = @workspace_id AND status = 'finalized' AND content_key = @content_key AND client_encrypted IS NULL;

-- name: SetPendingContentKey :execrows
-- Notes one upload attempt on a pending version. A finalized version
-- matches no row, so a late attempt reports no change.
UPDATE state_versions
SET content_key = $1
WHERE id = $2 AND status = 'pending';

-- name: SaveSensitiveMarks :execrows
-- Stores the secret paths of the json-state rendering of one version. It
-- works on a pending and on a finalized version: the rendering may land
-- after the state upload finalizes. A missing version matches no row.
UPDATE state_versions
SET sensitive_marks = $1
WHERE id = $2;

-- name: GetCurrentStateVersion :one
-- Follows the workspace pointer: a forced upload may carry a lower serial and
-- still be current, so the highest serial is not always the current state.
SELECT sv.id, sv.workspace_id, sv.status, sv.serial, sv.lineage, sv.md5, sv.size,
       sv.content_key, sv.outputs, sv.force, sv.upload_digest, sv.upload_expires_at_ms,
       sv.holder, sv.lock_id, sv.created_at_ms, sv.finalized_at_ms, sv.restored_from, sv.sealed,
       sv.sensitive_marks, sv.fenced_by, unlocked_write, origin_job, sv.client_encrypted, sv.received_md5, sv.received_size,
       sv.parent_version_id, sv.base_version_id, sv.claim_id, sv.origin_attempt
FROM state_versions AS sv
JOIN workspaces AS w ON w.current_state_version_id = sv.id
WHERE w.id = $1;

-- name: FinalizeStateVersion :one
-- Marks one pending version finalized with its recorded attempt. The write
-- matches only the recorded content key, so a superseded attempt reports no
-- change instead of finalizing over a newer one; a finalized version also
-- matches no row, so a retry reports no change. It also sets the declared
-- serial, lineage, MD5 and outputs, and the client-encryption bit of the
-- document: a streamed write declares them only after its content is read
-- and its row holds placeholders until then.
UPDATE state_versions
SET serial = @serial, lineage = @lineage, md5 = @md5, outputs = @outputs, status = 'finalized', finalized_at_ms = @finalized_at_ms, size = @size, client_encrypted = @client_encrypted, received_md5 = @received_md5, received_size = @received_size,
    parent_version_id = @parent_version_id
WHERE id = @id AND workspace_id = @workspace_id AND status = 'pending' AND content_key = @content_key
RETURNING origin_job;

-- name: SetVersionClaim :execrows
UPDATE state_versions SET base_version_id = @base_version_id, claim_id = @claim_id
WHERE id = @id AND status = 'finalized' AND claim_id = '' AND parent_version_id = @parent_version_id;

-- name: SetWorkspaceCurrent :execrows
UPDATE workspaces
SET state_generation = state_generation + 1, current_state_version_id = $1, updated_at_ms = $2
WHERE id = $3 AND state_generation < 9223372036854775807;

-- name: CreateBackup :execrows
INSERT INTO backups (id, state, started_at_ms, ended_at_ms, target, error)
VALUES ($1, $2, $3, $4, $5, $6)
ON CONFLICT DO NOTHING;

-- name: GetBackup :one
SELECT id, state, started_at_ms, ended_at_ms, target, error, attempt
FROM backups
WHERE id = $1;

-- name: GetBackupStatus :one
SELECT sqlc.embed(b), CAST(COALESCE(o.expiries, 0) AS bigint) AS expiry_count,
  CAST(COALESCE(o.living_expiries, 0) AS bigint) AS living_expiry_count
FROM backups b
LEFT JOIN durable_operations o
  ON o.start_key = sqlc.arg('prefix')::text || b.id AND o.kind = sqlc.arg('kind')
WHERE b.id = sqlc.arg('id');

-- name: RunningWork :one
-- Reads one backup in the running state, or else one restore in the checking
-- or applying state, in one statement. The guard of the blob deletes uses it.
-- A backup comes first, and the smaller ID comes first, so the answer is the
-- same for the same rows.
SELECT kind, id
FROM (
    SELECT 'backup'::text AS kind, id FROM backups WHERE state = 'running'
    UNION ALL
    SELECT 'restore'::text AS kind, id FROM restores WHERE state IN ('checking', 'applying')
) AS running_work
ORDER BY kind, id
LIMIT 1;

-- name: CountLiveBlobDeleteLeases :one
-- The number of lease rows that end after the database clock. A restore waits
-- for zero of them before it applies the data.
SELECT COUNT(*) FROM blob_delete_leases
WHERE expires_at_ms > FLOOR(EXTRACT(EPOCH FROM clock_timestamp()) * 1000)::bigint;

-- name: LockBlobDeleteLeaseExclusive :exec
-- Takes the exclusive form of the blob delete lease lock for this
-- transaction. It waits for every take of a lease in flight and holds every
-- later take back until this transaction ends, so the take of a lease and the
-- write of a running backup or restore row cannot interleave.
SELECT pg_advisory_xact_lock(sqlc.arg(class)::int, hashtext(current_schema()));

-- name: LockBlobDeleteLeaseShared :exec
-- Takes the shared form of the blob delete lease lock for this transaction.
-- The take of a lease runs as a later statement, so its READ COMMITTED
-- snapshot is newer than the lock: a backup or a restore that committed its
-- running row before the lock is visible to the take.
SELECT pg_advisory_xact_lock_shared(sqlc.arg(class)::int, hashtext(current_schema()));

-- name: ReleaseBlobDeleteLease :exec
-- Deletes the lease row of one holder. A holder with no row is not an error.
DELETE FROM blob_delete_leases
WHERE holder = sqlc.arg(holder);

-- name: TakeBlobDeleteLease :one
-- Writes the lease of holder, ending at the database clock plus ttl_ms, in
-- one statement. While a backup runs or a restore checks or applies, it
-- writes nothing and answers that work instead, so a deleter that read the
-- guard before a restore started cannot take a lease after it. A take for a
-- holder with a row replaces that row. An empty kind and an empty ID are the
-- answer of a written lease.
WITH running AS (
    SELECT kind, id
    FROM (
        SELECT 'backup'::text AS kind, id FROM backups WHERE state = 'running'
        UNION ALL
        SELECT 'restore'::text AS kind, id FROM restores WHERE state IN ('checking', 'applying')
    ) AS running_work
    ORDER BY kind, id
    LIMIT 1
), written AS (
    INSERT INTO blob_delete_leases (holder, expires_at_ms)
    SELECT sqlc.arg(holder)::text,
           FLOOR(EXTRACT(EPOCH FROM clock_timestamp()) * 1000)::bigint + sqlc.arg(ttl_ms)::bigint
    WHERE NOT EXISTS (SELECT 1 FROM running)
    ON CONFLICT (holder) DO UPDATE SET expires_at_ms = EXCLUDED.expires_at_ms
    RETURNING holder
)
SELECT COALESCE((SELECT kind FROM running), '')::text AS kind,
       COALESCE((SELECT id FROM running), '')::text AS id;

-- name: LastGoodBackup :one
-- The newest end time of a succeeded backup that no restore started, 0 when
-- none exists. A restore that stops before applying never links its row to
-- the backup. The operation already names the restore at the start.
SELECT COALESCE(MAX(b.ended_at_ms), 0)::bigint AS ended_at_ms
FROM backups AS b
WHERE b.state = 'succeeded'
  AND NOT EXISTS (SELECT 1 FROM restores AS r WHERE r.pre_backup_id = b.id)
  AND NOT EXISTS (
      SELECT 1 FROM durable_operations AS o
      WHERE o.start_key = sqlc.arg('prefix')::text || b.id
        AND o.kind = sqlc.arg('kind')
        AND CASE WHEN pg_input_is_valid(convert_from(o.input, 'UTF8'), 'json')
            THEN (convert_from(o.input, 'UTF8')::json ->> 'id') = b.id
             AND (convert_from(o.input, 'UTF8')::json ->> 'restore') ~ '^rst-[a-z2-7]{20}$'
            ELSE false END);

-- name: ListBackupTargets :many
-- Each backup target that a backup of this installation names, one time.
SELECT DISTINCT target
FROM backups
WHERE target <> ''
ORDER BY target;

-- name: ListBackups :many
SELECT id, state, started_at_ms, ended_at_ms, target, error, attempt
FROM backups
ORDER BY started_at_ms DESC, id ASC;

-- name: ListEndedBackups :many
-- The IDs of the running backups whose operation ended failed or canceled
-- without a finish write.
SELECT b.id
FROM backups AS b
WHERE b.state = 'running'
  AND EXISTS (
      SELECT 1 FROM durable_operations AS o
      WHERE o.start_key = sqlc.arg('prefix')::text || b.id
        AND o.kind = sqlc.arg('kind')
        AND o.state IN ('failed', 'canceled'))
ORDER BY b.id;

-- name: RecordBackupAttempt :execrows
-- Stores the attempt of the write step on the running row. The Go code
-- checks the fence and records the step in the same transaction, and the
-- finish compares the attempt before it moves the row.
UPDATE backups
SET attempt = $1
WHERE id = $2 AND state = 'running';

-- name: FinishBackup :execrows
-- Moves one running backup to its end state. The attempt stays the one that
-- the write step recorded. A finished backup matches no row, so a retry
-- reports no change.
UPDATE backups
SET state = $1, error = $2, ended_at_ms = $3
WHERE id = $4 AND state = 'running';

-- name: LockInstallationState :one
-- The installation state, with the row locked FOR UPDATE until the end of the
-- transaction, so a leave of maintenance mode waits for the swap of a
-- restore that checked the state.
SELECT state
FROM installation
WHERE id = 1
FOR UPDATE;

-- name: LockAuditChainWait :one
-- Whether a change of the audit chain waits, with the row locked until the end
-- of the transaction, so that a wait which starts at the same time commits
-- before this read or after the transaction.
SELECT pending FROM audit_chain_state WHERE id = 1 FOR UPDATE;

-- name: ClearAuditChainMaintenanceNote :exec
-- Clears the note that the chain entered maintenance mode, at the start and at
-- the end of a stay in maintenance mode.
UPDATE audit_chain_state SET entered_maintenance = false WHERE id = 1 AND entered_maintenance;

-- name: GetInstallationState :one
-- The installation state: normal or maintenance. The migration seeds the
-- one row; a missing row is a fault.
SELECT state
FROM installation
WHERE id = 1;

-- name: GetMaintenanceEntries :one
-- The count of the entries of maintenance mode. It is the number of the last
-- entry.
SELECT maintenance_entries
FROM installation
WHERE id = 1;

-- name: SetInstallationState :execrows
-- Stores the installation state in the seeded row. It changes nothing when
-- the row is missing. It counts as SetInstallationStateIf does.
UPDATE installation
SET state = sqlc.arg(next),
    maintenance_entries = maintenance_entries + CASE WHEN sqlc.arg(next) = 'maintenance' THEN 1 ELSE 0 END,
    maintenance_leaves = maintenance_leaves + CASE WHEN state = 'maintenance' AND sqlc.arg(next) = 'normal' THEN 1 ELSE 0 END
WHERE id = 1;

-- name: SetInstallationStateIf :one
-- Stores next only when the stored state is expected: a compare-and-swap, so
-- enters on several instances of one database stay ordered. It changes
-- nothing and returns no row when the stored state differs or the row is
-- missing. It counts each entry, also one that finds maintenance mode on, and
-- each leave, and returns the count of the entries. The counts are here, so
-- that no write of the state can skip them.
UPDATE installation
SET state = sqlc.arg(next),
    maintenance_entries = maintenance_entries + CASE WHEN sqlc.arg(next) = 'maintenance' THEN 1 ELSE 0 END,
    maintenance_leaves = maintenance_leaves + CASE WHEN state = 'maintenance' AND sqlc.arg(next) = 'normal' THEN 1 ELSE 0 END
WHERE id = 1 AND state = sqlc.arg(expected)
RETURNING maintenance_entries;

-- name: MarkHousekeepingInstalled :execrows
-- Records the install time of the housekeeping grants, once.
UPDATE installation
SET housekeeping_installed_at_ms = $1
WHERE id = 1 AND housekeeping_installed_at_ms IS NULL;

-- name: RecordMaintenanceRevocation :exec
-- Journals one write that only reduces access, when the installation is in
-- maintenance mode, and nothing otherwise. A restore applies the journal
-- again after the swap. The read of the state holds the installation row FOR
-- SHARE until the transaction ends. An enter updates that row, so it waits
-- for a revocation in flight, and a revocation that starts after the enter
-- reads maintenance: no revocation commits in maintenance mode without its
-- journal row.
INSERT INTO maintenance_revocations (kind, target, end_reason, actor, object, at_ms)
SELECT sqlc.arg('kind')::text, sqlc.arg('target')::text, sqlc.arg('end_reason')::text, sqlc.arg('actor')::text,
       sqlc.arg('object')::text, sqlc.arg('at_ms')::bigint
WHERE (SELECT state FROM installation WHERE id = 1 FOR SHARE) = 'maintenance';

-- name: ClearMaintenanceRevocationsOnEnter :exec
-- Starts a new stay in maintenance mode: it clears the journal when the stored
-- state is not maintenance yet. Run it before the state changes.
DELETE FROM maintenance_revocations
WHERE (SELECT state FROM installation WHERE id = 1) <> 'maintenance';

-- name: CurrentSearchPath :one
-- The search path of the session, so a caller that changes it for one
-- transaction can set it back.
SELECT current_setting('search_path')::text;

-- name: SetLocalSearchPath :exec
-- Sets the search path until the end of the transaction, as SET LOCAL does.
-- The value is a parameter, and the caller quotes each schema name.
SELECT set_config('search_path', sqlc.arg(path)::text, true);

-- name: ReadMaintenanceRevocations :many
-- The revocation journal, in the order of the writes. A restore reads it in the
-- schema search path of the live schema and its control schema, and applies it
-- with the Replay queries below.
SELECT id, kind, target, end_reason, actor, object, at_ms FROM maintenance_revocations ORDER BY id;

-- name: ReplayDisablePrincipal :execrows
-- Replays the disable of a principal. The last enabled break-glass account of
-- a scope stays enabled, as in DisablePrincipal: a restore must not leave the
-- installation or a namespace with no way in. The count is in the scope of the
-- target only (its namespace, or the installation when it is empty): an
-- account of another scope does not let the replay disable the last one of
-- this scope. Defense in depth: the floor check of the swap counts working
-- accounts after the replay too; this condition stays so that the replay alone
-- never disables the last enabled account of a scope.
UPDATE principals AS p SET disabled_at_ms = @at_ms::bigint, updated_at_ms = @at_ms::bigint
WHERE p.id = @target::text AND p.deleted_at_ms IS NULL AND p.disabled_at_ms IS NULL
  AND (NOT p.break_glass OR EXISTS (
    SELECT 1 FROM principals o
    WHERE o.id <> p.id AND o.break_glass AND o.kind = 'person' AND o.namespace_id IS NOT DISTINCT FROM p.namespace_id
      AND o.deleted_at_ms IS NULL AND o.disabled_at_ms IS NULL));

-- name: ReplayDisableProvider :execrows
-- Replays the disable of a sign-in provider. It only disables a provider that
-- is enabled.
UPDATE sign_in_providers SET enabled = FALSE, updated_at_ms = @at_ms::bigint, version = version + 1
WHERE provider_id = @target::text AND enabled;

-- name: ReplayEndProviderSessions :execrows
-- Replays the end of the live sessions of the principals of a sign-in
-- provider: the subjects of the provider start with its ID and a colon.
UPDATE sessions SET ended_at_ms = @at_ms::bigint, end_reason = @end_reason::text
WHERE ended_at_ms IS NULL AND principal_id IN (
  SELECT id FROM principals WHERE starts_with(subject, @target::text || ':'));

-- name: ReplayEndSession :execrows
-- Replays the end of a session. It only ends a live session.
UPDATE sessions SET ended_at_ms = @at_ms::bigint, end_reason = @end_reason::text
WHERE id = @target::text AND ended_at_ms IS NULL;

-- name: ReplayEndTempAdmin :execrows
-- Replays the end of a temporary administrator. It only ends a live one.
UPDATE temp_admins SET ended_at_ms = @at_ms::bigint
WHERE principal_id = @target::text AND ended_at_ms IS NULL;

-- name: ReplayReleaseRunnerClaims :execrows
-- Replays the release of the live claims of a retired runner, as
-- Runners.Retire does.
UPDATE durable_operations SET claim_owner = NULL, claim_expires_at_ms = 0
WHERE state = 'running' AND claim_owner = @target::text;

-- name: ReplayRetireRunner :execrows
-- Replays the retire of a runner. It only retires a runner that is live.
UPDATE runners SET retired_at_ms = @at_ms::bigint
WHERE id = @target::text AND retired_at_ms = 0;

-- name: ReplayRevokeGrant :execrows
-- Replays the revoke of a grant. The live check is num_nulls(revoked_at_ms) = 1,
-- not IS NULL, so no partial index of the live grants can serve this lookup by
-- ID. Only NULL reads as live: a stored -1 or 0 does not, as with IS NULL.
UPDATE grants SET revoked_at_ms = @at_ms::bigint, revoked_by = @revoked_by::text
WHERE id = @target::text AND num_nulls(revoked_at_ms) = 1;

-- name: ReplayRevokeJoinToken :execrows
-- Replays the revoke of a runner join token. It only revokes a token that is
-- neither revoked nor used.
UPDATE runner_join_tokens SET revoked_at_ms = @at_ms::bigint
WHERE id = @target::text AND revoked_at_ms = 0 AND used_at_ms = 0;

-- name: ReplayRevokeToken :execrows
-- Replays the revoke of an access token. It only revokes a live token.
UPDATE access_tokens SET revoked_at_ms = @at_ms::bigint
WHERE id = @target::text AND revoked_at_ms IS NULL;

-- name: ReplayTempAdminDisablePrincipal :execrows
-- Replays the disable of the principal of a temporary administrator whose
-- time ended. The last enabled break-glass account of a scope stays enabled, as
-- in the replay of the disable of a principal, in the scope of the target only.
-- Defense in depth: the floor check of the swap cannot see a scope that had no
-- working account before the restore, and the expiry of a temporary
-- administrator does not refuse a break-glass target; this condition stays so
-- that the replay alone never disables the last enabled account of a scope.
UPDATE principals AS p SET disabled_at_ms = @at_ms::bigint
WHERE p.id = @target::text AND p.deleted_at_ms IS NULL AND p.disabled_at_ms IS NULL
  AND (NOT p.break_glass OR EXISTS (
    SELECT 1 FROM principals o
    WHERE o.id <> p.id AND o.break_glass AND o.kind = 'person' AND o.namespace_id IS NOT DISTINCT FROM p.namespace_id
      AND o.deleted_at_ms IS NULL AND o.disabled_at_ms IS NULL));

-- name: ReplayTempAdminRemoveMemberships :execrows
-- Replays the end of the group memberships of the principal of a temporary
-- administrator whose time ended.
-- The target of the expiry keeps this access when it is the last enabled
-- break-glass account of its scope, the account that the disable of the
-- principal kept enabled. Defense in depth: the disable has the same scope
-- term; this condition stays so that a later step never takes away the access
-- of the last working account of a scope.
UPDATE group_members SET removed_at_ms = @at_ms::bigint
WHERE principal_id = @target::text AND removed_at_ms IS NULL
  AND NOT EXISTS (
    SELECT 1 FROM principals t
    WHERE t.id = @target::text AND t.break_glass AND t.deleted_at_ms IS NULL AND t.disabled_at_ms IS NULL
      AND NOT EXISTS (
        SELECT 1 FROM principals o
        WHERE o.id <> t.id AND o.break_glass AND o.kind = 'person' AND o.namespace_id IS NOT DISTINCT FROM t.namespace_id
          AND o.deleted_at_ms IS NULL AND o.disabled_at_ms IS NULL));

-- name: ReplayTempAdminRevokeGrants :execrows
-- Replays the revoke of the grants to the principal of a temporary
-- administrator whose time ended.
-- The target of the expiry keeps this access when it is the last enabled
-- break-glass account of its scope, the account that the disable of the
-- principal kept enabled. Defense in depth: the disable has the same scope
-- term; this condition stays so that a later step never takes away the access
-- of the last working account of a scope.
UPDATE grants SET revoked_at_ms = @at_ms::bigint, revoked_by = @revoked_by::text
WHERE subject_kind = 'principal' AND subject_id = @target::text AND revoked_at_ms IS NULL
  AND NOT EXISTS (
    SELECT 1 FROM principals t
    WHERE t.id = @target::text AND t.break_glass AND t.deleted_at_ms IS NULL AND t.disabled_at_ms IS NULL
      AND NOT EXISTS (
        SELECT 1 FROM principals o
        WHERE o.id <> t.id AND o.break_glass AND o.kind = 'person' AND o.namespace_id IS NOT DISTINCT FROM t.namespace_id
          AND o.deleted_at_ms IS NULL AND o.disabled_at_ms IS NULL));

-- name: ReplayTempAdminRevokeTokens :execrows
-- Replays the revoke of the live access tokens of the principal of a
-- temporary administrator whose time ended.
-- The target of the expiry keeps this access when it is the last enabled
-- break-glass account of its scope, the account that the disable of the
-- principal kept enabled. Defense in depth: the disable has the same scope
-- term; this condition stays so that a later step never takes away the access
-- of the last working account of a scope.
UPDATE access_tokens SET revoked_at_ms = @at_ms::bigint
WHERE principal_id = @target::text AND revoked_at_ms IS NULL AND disabled_at_ms IS NULL
  AND expires_at_ms > @at_ms::bigint
  AND NOT EXISTS (
    SELECT 1 FROM principals t
    WHERE t.id = @target::text AND t.break_glass AND t.deleted_at_ms IS NULL AND t.disabled_at_ms IS NULL
      AND NOT EXISTS (
        SELECT 1 FROM principals o
        WHERE o.id <> t.id AND o.break_glass AND o.kind = 'person' AND o.namespace_id IS NOT DISTINCT FROM t.namespace_id
          AND o.deleted_at_ms IS NULL AND o.disabled_at_ms IS NULL));

-- name: SetLockTimeout :exec
-- Limits the wait for a lock in this transaction, as SET LOCAL lock_timeout.
-- The timeout is a PostgreSQL duration text, for example 10000ms.
SELECT set_config('lock_timeout', sqlc.arg(timeout)::text, true);

-- name: LockWritesExclusive :exec
-- Takes the exclusive form of the write lock for this transaction. It waits
-- for every write transaction in flight, and holds every later write back
-- until this transaction ends. Each write transaction takes the shared form.
SELECT pg_advisory_xact_lock(sqlc.arg(class)::int, hashtext(current_schema()));

-- name: GetInstallationKind :one
-- The installation kind: dev, production or NULL before the first claim. The
-- migration seeds the one row; a missing row is a fault.
SELECT kind
FROM installation
WHERE id = 1;

-- name: ClaimInstallationKind :execrows
-- Stores the kind in the seeded row only when no kind is stored: a
-- compare-and-set, so several instances on one new database all claim and one
-- wins. It changes nothing when a kind is stored or the row is missing.
UPDATE installation
SET kind = $1
WHERE id = 1 AND kind IS NULL;

-- name: InsertRestore :execrows
-- Stores one checking restore. The unique index on the running restores, and
-- the primary key, make a second running restore or a taken ID match no row.
INSERT INTO restores (id, state, backup_id, pre_backup_id, requested_by, started_at_ms, ended_at_ms, error, dev_report)
VALUES ($1, 'checking', $2, '', $3, $4, NULL, '', $5)
ON CONFLICT DO NOTHING;

-- name: GetRestore :one
SELECT id, state, backup_id, pre_backup_id, requested_by, started_at_ms, ended_at_ms, error, dev_report,
       cleanup_deferrals, cleanup_wait, data_unchecked
FROM restores
WHERE id = $1;

-- name: ListRestores :many
SELECT id, state, backup_id, pre_backup_id, requested_by, started_at_ms, ended_at_ms, error, dev_report,
       cleanup_deferrals, cleanup_wait, data_unchecked
FROM restores
ORDER BY started_at_ms DESC, id ASC;

-- name: ListRunningRestoreIDs :many
-- Lists the IDs of the restores in the checking or applying state. A host
-- recovery reads it in its transaction and refuses while a restore runs:
-- the restore can replace the access tables.
SELECT id
FROM restores
WHERE state IN ('checking', 'applying')
ORDER BY id;

-- name: MarkRestoreUnchecked :execrows
-- Marks one running restore whose data the swap makes live: nobody checked
-- that data yet. The swap writes it in its own transaction.
UPDATE restores
SET data_unchecked = true
WHERE id = $1 AND state IN ('checking', 'applying');

-- name: ClearUncheckedRestores :execrows
-- Clears the mark of each restore whose live data did not pass its checks. An
-- ended restore loses its maintenance flag too. A running restore keeps it: it
-- leaves the mode later, in its own step.
UPDATE restores
SET data_unchecked = false,
    maintenance_entered = CASE WHEN state IN ('checking', 'applying') THEN maintenance_entered ELSE false END
WHERE data_unchecked = true;

-- name: GetUncheckedRestore :one
-- Reads the restore whose data is live and did not pass its checks: the running
-- restore after its swap, or else the newest ended one.
SELECT id, maintenance_entered, state
FROM restores
WHERE data_unchecked = true
ORDER BY CASE WHEN state IN ('checking', 'applying') THEN 0 ELSE 1 END, ended_at_ms DESC, id ASC
LIMIT 1;

-- name: GetRestoreMaintenance :one
-- Reads the state of one restore together with the installation, in one
-- snapshot. maintenance_entered is whether the restore entered maintenance
-- mode itself. same_stay is whether maintenance mode did not end since the
-- restore recorded its stay: it is false also when another stay started since.
-- A restore that recorded no stay holds -1, which matches no count.
SELECT r.state, r.maintenance_entered,
    (r.maintenance_leaves = i.maintenance_leaves)::boolean AS same_stay,
    r.maintenance_entry, i.state AS installation_state,
    i.maintenance_entries, i.maintenance_leaves
FROM restores AS r
CROSS JOIN installation AS i
WHERE r.id = $1 AND i.id = 1;

-- name: CountRestoreSwap :one
-- Counts one try of the swap of one applying restore. The count stops at
-- max_tries. A restore that is not applying matches no row.
-- Defense in depth: countSwapTry returns before this query when the count is
-- at the limit already. The LEAST cap stays so that a caller that skips that
-- check cannot count past the limit; it does not rely on that check.
UPDATE restores
SET swap_tries = LEAST(swap_tries + 1, sqlc.arg(max_tries)::integer)
WHERE id = sqlc.arg(id) AND state = 'applying'
RETURNING swap_tries;

-- name: GetRestoreSwapTries :one
-- Reads the count of the swap tries of one restore and its state.
SELECT state, swap_tries
FROM restores
WHERE id = $1;

-- name: DeferRestoreCleanup :one
-- Counts one cleanup wait of one applying restore and stores the reason of the
-- wait. The count stops at max_deferrals. A restore that is not applying
-- matches no row.
-- Defense in depth: countCleanupWait returns before this query when the count
-- is at MaxCleanupDeferrals already. The LEAST cap stays so that a caller that
-- skips that check cannot count past the limit; it does not rely on that check.
UPDATE restores
SET cleanup_deferrals = LEAST(cleanup_deferrals + 1, sqlc.arg(max_deferrals)::integer),
    cleanup_wait = sqlc.arg(wait)
WHERE id = sqlc.arg(id) AND state = 'applying'
RETURNING cleanup_deferrals;

-- name: EndRestore :execrows
-- Moves one running restore to its end state with its final dev report, and
-- clears its maintenance flag, unless its live data did not pass its checks.
-- A finished restore matches no row.
UPDATE restores
SET state = sqlc.arg(state), error = sqlc.arg(error), ended_at_ms = sqlc.arg(ended_at_ms),
    dev_report = sqlc.arg(dev_report), maintenance_entered = maintenance_entered AND data_unchecked
WHERE id = sqlc.arg(id) AND state IN ('checking', 'applying');

-- name: JoinUncheckedRestore :execrows
-- An unchecked restore may pass its stay to the next restore only when
-- nobody else entered it. Count the new restore's join on the keeper too,
-- so a failure before the swap still lets a later restore take over.
UPDATE restores
SET maintenance_entry = maintenance_entry + 1
WHERE id = $1 AND maintenance_entry = $2 AND maintenance_leaves = $3
    AND data_unchecked AND maintenance_entered AND state = 'failed';

-- name: MarkRestoreApplying :execrows
-- Moves one checking restore to applying with the backup taken before the
-- apply. Any other state matches no row, so a retry reports no change.
UPDATE restores
SET state = 'applying', pre_backup_id = $1
WHERE id = $2 AND state = 'checking';

-- name: SetRestoreDevReport :execrows
-- Stores the report of the dev data of one running restore, with the codes
-- of its warnings. A restore that does not run matches no row.
UPDATE restores
SET dev_report = $1
WHERE id = $2 AND state IN ('checking', 'applying');

-- name: GetRestoreAuditEvents :one
-- Reads the state of one restore and the object texts of its audit events.
SELECT state, audit_events
FROM restores
WHERE id = $1;

-- name: SetRestoreAuditEvents :execrows
-- Stores the audit events of one running restore. A restore that does not
-- run matches no row.
UPDATE restores
SET audit_events = $1
WHERE id = $2 AND state IN ('checking', 'applying');

-- name: SetRestoreMaintenanceEntered :execrows
-- Sets whether one running restore holds the maintenance mode that it
-- entered, with the numbers of its entry and of its stay. A restore that does
-- not run matches no row.
UPDATE restores
SET maintenance_entered = $1, maintenance_entry = $2, maintenance_leaves = $3
WHERE id = $4 AND state IN ('checking', 'applying');

-- name: BumpFailoverVersions :execrows
-- Increments the failover version of every namespace by one (ADR 38
-- decision 7), so leases and locks from before the restore stop working.
UPDATE namespaces
SET failover_version = failover_version + 1;

-- name: BackupPrimaryInstallations :many
SELECT DISTINCT primary_installation
FROM namespaces
ORDER BY primary_installation;

-- name: BackupWrapperIDs :many
-- The wrapper IDs of the namespace keys, of the installation keys and of the
-- item keys that are not shredded, so the restore check finds the
-- key-encryption key of each.
SELECT wrapper_id FROM secret_keys
UNION
SELECT wrapper_id FROM installation_secret_keys
UNION
SELECT wrapper_id FROM item_keys WHERE shredded_at_ms = 0
ORDER BY wrapper_id;

-- name: BackupBlobs :many
-- Every blob key the finalized state versions, the checkpoints, the journal
-- batches and the item keys that are not shredded name, with the size
-- and MD5 of the plain bytes and the sealed flag, ordered by key. Sealed
-- state blobs are stored sealed: the backup opens them to check and stores
-- the sealed bytes. A pending version has no committed content, so the backup
-- leaves pending rows out.
SELECT content_key, size, md5, sealed
FROM state_versions
WHERE content_key <> '' AND status = 'finalized'
UNION ALL
SELECT blob_key AS content_key, blob_size AS size, blob_md5 AS md5, FALSE AS sealed
FROM checkpoints
UNION ALL
SELECT blob_key AS content_key, size AS size, md5 AS md5, FALSE AS sealed
FROM update_journal
UNION ALL
SELECT 'namespaces/' || k.namespace_id || '/item-keys/' || k.id || '/v' || k.blob_version::text
       || '-' || k.blob_attempt AS content_key,
       k.blob_size AS size, k.blob_md5 AS md5, FALSE AS sealed
FROM item_keys AS k
WHERE k.shredded_at_ms = 0
ORDER BY content_key;

-- name: GetAuditEntry :one
-- The entry of a scope at one sequence, for the check of signed
-- checkpoints. A missing entry matches no row.
SELECT namespace, sequence, subject, idp_subject, token_id, action, object, version, value_path,
       at_ms, source_ip, user_agent, channel, agent_run, agent_session, args_digest, break_glass, delegation_id, secret_stage, tool, kind, outcome, request_id, prev_hash, hash, value_count, changes, object_id,
       fence_version, reason, principal_kind, job_id, subject_name, subject_namespace
FROM audit_entries
WHERE namespace = $1 AND sequence = $2;

-- name: GetAuditSubjectName :one
-- The short name and the namespace of a service principal of a namespace, for
-- the audit entry of its action. A deleted principal keeps its name.
SELECT CAST(p.name AS TEXT) AS name, n.name AS namespace
FROM principals p JOIN namespaces n ON n.id = p.namespace_id
WHERE p.id = $1 AND p.subject = $2 AND p.name IS NOT NULL;

-- name: LastAuditEntry :one
-- The entry with the highest sequence of a namespace, for the next append.
-- A namespace with no entries matches no row.
SELECT namespace, sequence, subject, idp_subject, token_id, action, object, version, value_path,
       at_ms, source_ip, user_agent, channel, agent_run, agent_session, args_digest, break_glass, delegation_id, secret_stage, tool, kind, outcome, request_id, prev_hash, hash, value_count, changes, object_id,
       fence_version, reason, principal_kind, job_id, subject_name, subject_namespace
FROM audit_entries
WHERE namespace = $1
ORDER BY sequence DESC
LIMIT 1;

-- name: LastAuditEntryOfAction :one
-- The newest entry of one action in one scope, for a conditional append.
-- A scope with no entry of the action matches no row.
SELECT namespace, sequence, subject, idp_subject, token_id, action, object, version, value_path,
       at_ms, source_ip, user_agent, channel, agent_run, agent_session, args_digest, break_glass, delegation_id, secret_stage, tool, kind, outcome, request_id, prev_hash, hash, value_count, changes, object_id,
       fence_version, reason, principal_kind, job_id, subject_name, subject_namespace
FROM audit_entries
WHERE namespace = $1 AND action = $2
ORDER BY sequence DESC
LIMIT 1;

-- name: InsertAuditEntry :exec
INSERT INTO audit_entries (
    namespace, sequence, subject, idp_subject, token_id, action, object, version, value_path,
    at_ms, source_ip, user_agent, channel, agent_run, agent_session, args_digest, break_glass, delegation_id, secret_stage, tool, kind, outcome, request_id, prev_hash, hash, value_count, changes, object_id,
    fence_version, reason, principal_kind, job_id, subject_name, subject_namespace
) VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10, $11, $12, $13, $14, $15, $16, $17, $18, $19, $20, $21, $22, $23, $24, $25, $26, $27, $28, $29, $30, $31, $32, $33, $34);

-- name: ListAuditEntriesBefore :many
-- One page of the entries of a namespace below a sequence, newest first. It
-- reads the primary key (namespace, sequence) backwards, so a page costs the
-- same at any depth.
SELECT namespace, sequence, subject, idp_subject, token_id, action, object, version, value_path,
       at_ms, source_ip, user_agent, channel, agent_run, agent_session, args_digest, break_glass, delegation_id, secret_stage, tool, kind, outcome, request_id, prev_hash, hash, value_count, changes, object_id,
       fence_version, reason, principal_kind, job_id, subject_name, subject_namespace
FROM audit_entries
WHERE namespace = $1 AND sequence < $2
ORDER BY sequence DESC
LIMIT $3;

-- name: ListAuditEntriesOfObjectBefore :many
-- One page of the entries of one object of a namespace below a sequence,
-- newest first. It reads the index audit_entries_ns_object, so a page reads no
-- entry of another object.
SELECT namespace, sequence, subject, idp_subject, token_id, action, object, version, value_path,
       at_ms, source_ip, user_agent, channel, agent_run, agent_session, args_digest, break_glass, delegation_id, secret_stage, tool, kind, outcome, request_id, prev_hash, hash, value_count, changes, object_id,
       fence_version, reason, principal_kind, job_id, subject_name, subject_namespace
FROM audit_entries
WHERE namespace = $1 AND object_id = $2 AND sequence < $3
ORDER BY sequence DESC
LIMIT $4;

-- name: ListAuditChainPage :many
-- One bounded page of the chain of a namespace oldest first, for the chain
-- check. The check reads the chain with this query in pages of
-- audit.CheckPageSize entries after the last sequence it saw, so a namespace
-- with a large log never grows the check without a bound.
SELECT namespace, sequence, subject, idp_subject, token_id, action, object, version, value_path,
       at_ms, source_ip, user_agent, channel, agent_run, agent_session, args_digest, break_glass, delegation_id, secret_stage, tool, kind, outcome, request_id, prev_hash, hash, value_count, changes, object_id,
       fence_version, reason, principal_kind, job_id, subject_name, subject_namespace
FROM audit_entries
WHERE namespace = $1 AND sequence > $2
ORDER BY sequence ASC
LIMIT $3;

-- name: HasJournalBatches :one
-- Release must preserve every stored batch, even a restored arrival of zero.
SELECT EXISTS (
    SELECT 1 FROM update_journal WHERE stack_id = $1 AND update_id = $2
);

-- name: JournalSequenceSHA :one
SELECT sha256 FROM update_journal_sequences
WHERE stack_id = $1 AND update_id = $2 AND sequence = $3;

-- name: NextJournalArrival :one
SELECT (COALESCE(MAX(arrival), 0) + 1)::BIGINT AS arrival
FROM update_journal
WHERE stack_id = $1 AND update_id = $2;

-- name: InsertJournal :exec
INSERT INTO update_journal (
    stack_id, update_id, arrival, blob_key, sha256, md5, size,
    lowest_sequence, sequence_ids, operation_ids
) VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10);

-- name: InsertJournalSequence :exec
INSERT INTO update_journal_sequences (stack_id, update_id, sequence, arrival, sha256)
VALUES ($1, $2, $3, $4, $5);

-- name: LockUpdateForJournal :one
-- Locks the update FOR UPDATE so two batches of one update cannot read the same
-- last arrival or both store the same batch: the second waits for the first.
SELECT id
FROM updates
WHERE stack_id = $1 AND id = $2
FOR UPDATE;

-- name: ListJournalOperations :many
SELECT operation_ids FROM update_journal
WHERE stack_id = $1 AND update_id = $2
ORDER BY arrival;

-- name: ClearJournalOperations :exec
-- A batch that holds a rebuilt base state entry starts the known set again:
-- earlier batches keep their rows for the replay, but their operation IDs no
-- longer count.
UPDATE update_journal SET operation_ids = '[]'
WHERE stack_id = $1 AND update_id = $2;

-- name: JournalBlobKeys :many
SELECT blob_key FROM update_journal
WHERE stack_id = $1 AND update_id = $2
ORDER BY arrival;

-- name: JournalBatchRefs :many
SELECT blob_key, sha256, size FROM update_journal
WHERE stack_id = $1 AND update_id = $2
ORDER BY arrival;

-- name: DeleteJournalSequences :exec
DELETE FROM update_journal_sequences
WHERE stack_id = $1 AND update_id = $2;

-- name: DeleteJournal :exec
DELETE FROM update_journal
WHERE stack_id = $1 AND update_id = $2;

-- name: NextRefusalArrival :one
SELECT (COALESCE(MAX(arrival), 0) + 1)::BIGINT AS arrival
FROM update_journal_refusals
WHERE stack_id = $1 AND update_id = $2;

-- name: InsertJournalRefusal :exec
INSERT INTO update_journal_refusals (stack_id, update_id, arrival, sequence_ids, status, reason)
VALUES ($1, $2, $3, $4, $5, $6);

-- name: ListJournalRefusals :many
SELECT sequence_ids, status, reason FROM update_journal_refusals
WHERE stack_id = $1 AND update_id = $2
ORDER BY arrival;

-- name: ListJournalSequences :many
SELECT sequence FROM update_journal_sequences
WHERE stack_id = $1 AND update_id = $2
ORDER BY sequence;

-- name: DeleteJournalRefusals :exec
DELETE FROM update_journal_refusals
WHERE stack_id = $1 AND update_id = $2;

-- name: JournalState :one
SELECT journal_closed, journal_version, journal_records_changed, status FROM updates
WHERE stack_id = $1 AND id = $2;

-- name: SetJournalRecordsChanged :exec
UPDATE updates SET journal_records_changed = TRUE
WHERE stack_id = $1 AND id = $2;

-- name: CloseJournal :exec
UPDATE updates SET journal_closed = TRUE
WHERE stack_id = $1 AND id = $2;

-- name: CreateAgentRecord :execrows
INSERT INTO agent_record (principal_id, fallback_group_id, creator_id, created_at_ms)
VALUES ($1, $2, $3, $4)
ON CONFLICT DO NOTHING;

-- name: CreateAgentSponsor :execrows
INSERT INTO agent_sponsor (principal_id, sponsor_id, added_by, added_at_ms)
VALUES ($1, $2, $3, $4)
ON CONFLICT DO NOTHING;

-- name: GetAgentRecord :one
SELECT principal_id, fallback_group_id, creator_id, created_at_ms FROM agent_record
WHERE principal_id = $1;

-- name: GetAgentSponsorCheck :one
SELECT id, kind, disabled_at_ms FROM principals
WHERE id = $1 AND deleted_at_ms IS NULL;

-- name: ListAgentSponsors :many
SELECT principal_id, sponsor_id, added_by, added_at_ms FROM agent_sponsor
WHERE principal_id = $1
ORDER BY sponsor_id;

-- name: InsertPreviewExemption :execrows
INSERT INTO preview_exemptions (id, namespace_id, unit_id, rule_id, revision, class_id, principal_id, creator_id, reason, created_at_ms, expiry, end_ms, revoked_at_ms)
VALUES (sqlc.arg(id), sqlc.arg(namespace_id), sqlc.arg(unit_id), sqlc.arg(rule_id), sqlc.arg(revision), sqlc.arg(class_id), sqlc.arg(principal_id), sqlc.arg(creator_id), sqlc.arg(reason), sqlc.arg(created_at_ms), sqlc.arg(expiry), sqlc.arg(end_ms), sqlc.arg(revoked_at_ms))
ON CONFLICT DO NOTHING;

-- name: ListPreviewExemptions :many
SELECT * FROM preview_exemptions
WHERE revoked_at_ms = 0 AND namespace_id = sqlc.arg(namespace_id) AND unit_id = sqlc.arg(unit_id)
  AND rule_id = sqlc.arg(rule_id) AND revision = sqlc.arg(revision) AND class_id = sqlc.arg(class_id)
ORDER BY principal_id FOR SHARE;

-- name: PreviewExemptionPrincipal :one
SELECT id FROM principals WHERE id = sqlc.arg(id) AND deleted_at_ms IS NULL AND disabled_at_ms IS NULL
  AND (namespace_id IS NULL OR namespace_id = sqlc.arg(scope_id)) FOR SHARE;

-- name: PreviewExemptionUnit :one
WITH matching_stacks AS (
    SELECT st.id FROM stacks st WHERE st.namespace = sqlc.arg(namespace) AND st.id = sqlc.arg(id) AND st.deleted_at_ms IS NULL FOR SHARE
), matching_workspaces AS (
    SELECT ws.id FROM workspaces ws WHERE ws.namespace = sqlc.arg(namespace) AND ws.id = sqlc.arg(id) AND ws.deleted_at_ms IS NULL FOR SHARE
)
SELECT count(*) FROM (SELECT id FROM matching_stacks UNION ALL SELECT id FROM matching_workspaces) AS units;

-- name: RevokePreviewExemption :execrows
UPDATE preview_exemptions SET revoked_at_ms = sqlc.arg(revoked_at_ms)
WHERE namespace_id = sqlc.arg(namespace_id) AND id = sqlc.arg(id) AND revoked_at_ms = 0;

-- name: CreatePrincipal :execrows
INSERT INTO principals (id, subject, display_name, kind, source, created_at_ms, updated_at_ms, namespace_id, break_glass, name)
VALUES (@id, @subject, @display_name, @kind, @source,
  @created_at_ms, @updated_at_ms, (CASE WHEN @namespace::text = '' THEN NULL ELSE COALESCE((SELECT pn.id FROM namespaces pn WHERE pn.name = @namespace::text), '') END), @break_glass,
  NULLIF(@name::text, ''))
ON CONFLICT DO NOTHING;

-- name: GetPrincipal :one
SELECT p.id, p.subject, p.display_name, p.kind, p.source, p.created_at_ms, p.updated_at_ms, p.disabled_at_ms, (CASE WHEN p.namespace_id IS NULL THEN '' ELSE (SELECT pn.name FROM namespaces pn WHERE pn.id = p.namespace_id) END)::text AS namespace,
  p.break_glass, COALESCE(p.name, '')::text AS name,
  (SELECT COUNT(*) FROM group_members m WHERE m.principal_id = p.id AND m.removed_at_ms IS NULL AND m.state = 'active') AS group_count
FROM principals p WHERE p.id = $1 AND p.deleted_at_ms IS NULL;

-- name: GetPrincipalBySubject :many
-- Reads two rows at most, so that the adapter refuses a subject of two principals.
SELECT p.id, p.subject, p.display_name, p.kind, p.source, p.created_at_ms, p.updated_at_ms, p.disabled_at_ms, (CASE WHEN p.namespace_id IS NULL THEN '' ELSE (SELECT pn.name FROM namespaces pn WHERE pn.id = p.namespace_id) END)::text AS namespace,
  p.break_glass, COALESCE(p.name, '')::text AS name,
  (SELECT COUNT(*) FROM group_members m WHERE m.principal_id = p.id AND m.removed_at_ms IS NULL AND m.state = 'active') AS group_count
FROM principals p WHERE p.subject COLLATE "C" = @subject::text AND p.deleted_at_ms IS NULL
LIMIT 2;

-- name: ClearExternalClassification :execrows
-- Removes the classification and the owner, and keeps the username, so that a
-- later sign-in with the same username is no rename.
UPDATE external_principals SET classification_rule_id = '', classified_at_ms = 0, classified_by = '', owner_id = ''
WHERE principal_id = @id AND classification_rule_id <> '';

-- name: CountClassificationKeeps :one
-- Counts what a classification of a person keeps: the active memberships, the
-- current grants to the principal, the saved triggers that use the rights of
-- the principal, and the open jobs that the principal started. An executor
-- holds a running job. Each other open job waits.
SELECT
  (SELECT COUNT(*) FROM group_members m
    WHERE m.principal_id = @id::text AND m.removed_at_ms IS NULL AND m.state = 'active') AS member_groups,
  (SELECT COUNT(*) FROM grants g
    WHERE g.subject_kind = 'principal' AND g.subject_id = @id::text AND g.revoked_at_ms IS NULL
      AND (g.expires_at_ms IS NULL OR g.expires_at_ms > @at_ms::bigint)) AS held_grants,
  (SELECT COUNT(*) FROM triggers tr WHERE tr.last_saver_id = @id::text AND tr.run_as_id = '') AS saved_triggers,
  (SELECT COUNT(*) FROM jobs j
    WHERE j.state IN ('running', 'canceling') AND j.body::jsonb ->> 'startedByID' = @id::text) AS running_jobs,
  (SELECT COUNT(*) FROM jobs j
    WHERE j.state IN ('queued', 'awaiting-approval', 'dispatched', 'awaiting-state')
      AND j.body::jsonb ->> 'startedByID' = @id::text) AS waiting_jobs;

-- name: CountSignInFactors :one
-- Counts the passkeys and the one-time code factors that work for a person.
SELECT ((SELECT COUNT(*) FROM passkeys k WHERE k.principal_id = @id::text AND k.suspended_at_ms = 0)
  + (SELECT COUNT(*) FROM mfa_totp_factors f WHERE f.person_id = @id::text AND NOT f.pending AND NOT f.disabled))::bigint AS factors;

-- name: DeleteExternalPrincipal :execrows
-- Removes the external values of a principal whose row the server cannot read.
DELETE FROM external_principals WHERE principal_id = @id;

-- name: EndSessionsOfPrincipal :execrows
UPDATE sessions SET ended_at_ms = @at_ms::bigint, end_reason = @end_reason
WHERE principal_id = @id AND ended_at_ms IS NULL;

-- name: GetClassified :one
-- Whether the principal has a classification. A row with one of its values
-- counts, so a damaged row is never read as no classification.
SELECT CAST(EXISTS (
  SELECT 1 FROM external_principals x WHERE x.principal_id = sqlc.arg('principal_id')
    AND (x.classification_rule_id <> '' OR x.classified_at_ms <> 0 OR x.classified_by <> '')
) AS INTEGER) AS classified;

-- name: GetExternalPrincipal :one
-- Reads a principal of the installation with its external values.
SELECT p.id, p.subject, p.display_name, p.kind, p.source, p.created_at_ms, p.updated_at_ms, p.disabled_at_ms, (CASE WHEN p.namespace_id IS NULL THEN '' ELSE (SELECT pn.name FROM namespaces pn WHERE pn.id = p.namespace_id) END)::text AS namespace,
  p.break_glass,
  (SELECT COUNT(*) FROM group_members m WHERE m.principal_id = p.id AND m.removed_at_ms IS NULL AND m.state = 'active') AS group_count,
  (p.last_sign_in_at_ms IS NOT NULL)::boolean AS signed_in,
  (EXISTS (SELECT 1 FROM temp_admins t WHERE t.principal_id = p.id))::boolean AS temp_admin,
  (x.principal_id IS NOT NULL)::boolean AS has_account,
  COALESCE(x.username, '') AS username, COALESCE(x.classification_rule_id, '') AS classification_rule_id,
  COALESCE(x.classified_at_ms, 0) AS classified_at_ms, COALESCE(x.classified_by, '') AS classified_by,
  COALESCE(x.owner_id, '') AS owner_id
FROM principals p LEFT JOIN external_principals x ON x.principal_id = p.id
WHERE p.id = @id AND p.deleted_at_ms IS NULL AND p.namespace_id IS NULL;

-- name: GetExternalPrincipalBySubject :one
-- Reads a principal of the installation with its external values, by the
-- subject. No query finds a principal by its username.
SELECT p.id, p.subject, p.display_name, p.kind, p.source, p.created_at_ms, p.updated_at_ms, p.disabled_at_ms, (CASE WHEN p.namespace_id IS NULL THEN '' ELSE (SELECT pn.name FROM namespaces pn WHERE pn.id = p.namespace_id) END)::text AS namespace,
  p.break_glass,
  (SELECT COUNT(*) FROM group_members m WHERE m.principal_id = p.id AND m.removed_at_ms IS NULL AND m.state = 'active') AS group_count,
  (p.last_sign_in_at_ms IS NOT NULL)::boolean AS signed_in,
  (EXISTS (SELECT 1 FROM temp_admins t WHERE t.principal_id = p.id))::boolean AS temp_admin,
  (x.principal_id IS NOT NULL)::boolean AS has_account,
  COALESCE(x.username, '') AS username, COALESCE(x.classification_rule_id, '') AS classification_rule_id,
  COALESCE(x.classified_at_ms, 0) AS classified_at_ms, COALESCE(x.classified_by, '') AS classified_by,
  COALESCE(x.owner_id, '') AS owner_id
FROM principals p LEFT JOIN external_principals x ON x.principal_id = p.id
WHERE p.subject COLLATE "C" = @subject::text AND p.deleted_at_ms IS NULL AND p.namespace_id IS NULL;

-- name: ListAgentsWithNoActiveSponsor :many
-- Reads the agents of the sponsor whose other sponsors are all disabled,
-- deleted or no persons.
SELECT a.principal_id FROM agent_sponsor a
JOIN principals g ON g.id = a.principal_id AND g.deleted_at_ms IS NULL
WHERE a.sponsor_id = @id AND NOT EXISTS (
  SELECT 1 FROM agent_sponsor o JOIN principals s ON s.id = o.sponsor_id
  WHERE o.principal_id = a.principal_id AND o.sponsor_id <> a.sponsor_id AND s.kind = 'person'
    AND s.deleted_at_ms IS NULL AND s.disabled_at_ms IS NULL)
ORDER BY a.principal_id COLLATE "C";

-- name: ListExternalPrincipals :many
-- Reads one page of the persons of the installation, and of the principals with
-- external values, in the order of the ID. A rule never changes a break-glass
-- account, a temporary administrator or a principal that the server makes, so
-- the page leaves them out.
SELECT p.id, p.subject, p.display_name, p.kind, p.source, p.created_at_ms, p.updated_at_ms, p.disabled_at_ms, (CASE WHEN p.namespace_id IS NULL THEN '' ELSE (SELECT pn.name FROM namespaces pn WHERE pn.id = p.namespace_id) END)::text AS namespace,
  p.break_glass,
  (SELECT COUNT(*) FROM group_members m WHERE m.principal_id = p.id AND m.removed_at_ms IS NULL AND m.state = 'active') AS group_count,
  (p.last_sign_in_at_ms IS NOT NULL)::boolean AS signed_in,
  (EXISTS (SELECT 1 FROM temp_admins t WHERE t.principal_id = p.id))::boolean AS temp_admin,
  (x.principal_id IS NOT NULL)::boolean AS has_account,
  COALESCE(x.username, '') AS username, COALESCE(x.classification_rule_id, '') AS classification_rule_id,
  COALESCE(x.classified_at_ms, 0) AS classified_at_ms, COALESCE(x.classified_by, '') AS classified_by,
  COALESCE(x.owner_id, '') AS owner_id
FROM principals p LEFT JOIN external_principals x ON x.principal_id = p.id
WHERE p.id > @after AND p.deleted_at_ms IS NULL AND p.namespace_id IS NULL
  AND (p.kind = 'person' OR x.principal_id IS NOT NULL)
  AND NOT p.break_glass AND p.source <> 'builtin'
  AND NOT EXISTS (SELECT 1 FROM temp_admins t WHERE t.principal_id = p.id)
ORDER BY p.id
LIMIT @row_limit;

-- name: MakePrincipalPerson :execrows
-- Makes a classified principal a person. Defense in depth: the caller reads the
-- classification first. The conditions stay so that this statement alone never
-- changes a service principal that no rule classified.
UPDATE principals SET kind = 'person', updated_at_ms = @at_ms::bigint
WHERE principals.id = @id AND principals.kind = 'service' AND principals.deleted_at_ms IS NULL
  AND principals.namespace_id IS NULL AND NOT principals.break_glass
  AND EXISTS (SELECT 1 FROM external_principals x
    WHERE x.principal_id = principals.id AND x.classification_rule_id <> '');

-- name: MakePrincipalService :execrows
-- Makes a person with a stored classification a service principal. Defense in
-- depth: the caller refuses a break-glass account and a temporary administrator
-- first. The conditions stay so that this statement alone never changes one.
UPDATE principals SET kind = 'service', updated_at_ms = @at_ms::bigint
WHERE principals.id = @id AND principals.kind = 'person' AND principals.deleted_at_ms IS NULL
  AND principals.namespace_id IS NULL AND NOT principals.break_glass AND principals.source <> 'builtin'
  AND NOT EXISTS (SELECT 1 FROM temp_admins t WHERE t.principal_id = principals.id)
  AND EXISTS (SELECT 1 FROM external_principals x
    WHERE x.principal_id = principals.id AND x.classification_rule_id <> '');

-- name: PutExternalClassification :execrows
-- Stores the username and the rule that classifies a principal. It never
-- changes a stored classification.
INSERT INTO external_principals (principal_id, username, classification_rule_id, classified_at_ms, classified_by, owner_id)
SELECT p.id, @username::text, @rule_id::text, @at_ms::bigint, @classified_by::text, ''
FROM principals p WHERE p.id = @id AND p.deleted_at_ms IS NULL AND p.namespace_id IS NULL
ON CONFLICT (principal_id) DO UPDATE SET username = excluded.username,
  classification_rule_id = excluded.classification_rule_id, classified_at_ms = excluded.classified_at_ms,
  classified_by = excluded.classified_by
WHERE external_principals.classification_rule_id = '';

-- name: PutExternalUsername :execrows
-- Stores the last username of an account. It keeps the classification and the
-- owner.
INSERT INTO external_principals (principal_id, username, classification_rule_id, classified_at_ms, classified_by, owner_id)
SELECT p.id, @username::text, '', 0, '', ''
FROM principals p WHERE p.id = @id AND p.deleted_at_ms IS NULL AND p.namespace_id IS NULL
ON CONFLICT (principal_id) DO UPDATE SET username = excluded.username;

-- name: SetExternalOwner :execrows
-- Stores the owner of a classified principal, and of no other one.
UPDATE external_principals SET owner_id = @owner_id
WHERE principal_id = @id AND classification_rule_id <> '';

-- name: ListPrincipals :many
SELECT p.id, p.subject, p.display_name, p.kind, p.source, p.created_at_ms, p.updated_at_ms, p.disabled_at_ms, (CASE WHEN p.namespace_id IS NULL THEN '' ELSE (SELECT pn.name FROM namespaces pn WHERE pn.id = p.namespace_id) END)::text AS namespace,
  p.break_glass, COALESCE(p.name, '')::text AS name,
  (SELECT COUNT(*) FROM group_members m WHERE m.principal_id = p.id AND m.removed_at_ms IS NULL AND m.state = 'active') AS group_count
FROM principals p
WHERE p.deleted_at_ms IS NULL
  AND p.subject COLLATE "C" > @after::text
  AND p.subject COLLATE "C" >= @low::text
  AND (@high::text = '' OR p.subject COLLATE "C" < @high::text)
  AND (@kind::text = '' OR p.kind = @kind::text)
  AND (@installation_only::boolean = false OR p.namespace_id IS NULL)
  AND (@source::text = '' OR p.source = @source::text)
ORDER BY p.subject COLLATE "C"
LIMIT @row_limit;

-- name: CountPrincipals :one
SELECT COUNT(*) FROM principals
WHERE deleted_at_ms IS NULL
  AND subject COLLATE "C" >= @low::text
  AND (@high::text = '' OR subject COLLATE "C" < @high::text)
  AND (@kind::text = '' OR kind = @kind::text)
  AND (@installation_only::boolean = false OR namespace_id IS NULL)
  AND (@source::text = '' OR source = @source::text);

-- name: CountNamespacePrincipals :one
SELECT COUNT(*) FROM principals p
WHERE p.deleted_at_ms IS NULL
  AND COALESCE(p.name, p.subject) COLLATE "C" >= @low::text
  AND (@high::text = '' OR COALESCE(p.name, p.subject) COLLATE "C" < @high::text)
  AND p.namespace_id = (SELECT pn.id FROM namespaces pn WHERE pn.name = @namespace::text);

-- name: ListNamespacePrincipals :many
-- The key of the list is the name, and the subject for a principal with no
-- name. The index principals_namespace_name makes the key unique in the
-- namespace, so a cursor never skips a principal.
SELECT p.id, p.subject, p.display_name, p.kind, p.source, p.created_at_ms, p.updated_at_ms, p.disabled_at_ms, (CASE WHEN p.namespace_id IS NULL THEN '' ELSE (SELECT pn.name FROM namespaces pn WHERE pn.id = p.namespace_id) END)::text AS namespace,
  p.break_glass, COALESCE(p.name, '')::text AS name,
  (SELECT COUNT(*) FROM group_members m WHERE m.principal_id = p.id AND m.removed_at_ms IS NULL AND m.state = 'active') AS group_count
FROM principals p
WHERE p.deleted_at_ms IS NULL
  AND COALESCE(p.name, p.subject) COLLATE "C" > @after::text
  AND COALESCE(p.name, p.subject) COLLATE "C" >= @low::text
  AND (@high::text = '' OR COALESCE(p.name, p.subject) COLLATE "C" < @high::text)
  AND p.namespace_id = (SELECT pn.id FROM namespaces pn WHERE pn.name = @namespace::text)
ORDER BY COALESCE(p.name, p.subject) COLLATE "C"
LIMIT @row_limit;

-- name: CountWorkingBreakGlassPrincipals :one
-- The working break-glass accounts of one scope: the installation (an empty
-- namespace, with grants on the installation) or one namespace (its
-- principals, with grants on its namespace object). An enabled local person
-- of the scope with a passkey that is not suspended, and a current grant
-- without a condition of an administration role on the scope, directly or
-- through an active membership of a group that exists. The count does not read
-- the IP allowlists: it does not count network reach.
SELECT COUNT(*) FROM principals p
WHERE p.break_glass
  AND p.kind = 'person'
  AND p.namespace_id IS NOT DISTINCT FROM (CASE WHEN @namespace::text = '' THEN NULL ELSE COALESCE((SELECT pn.id FROM namespaces pn WHERE pn.name = @namespace::text), '') END)
  AND p.deleted_at_ms IS NULL
  AND p.disabled_at_ms IS NULL
  AND p.source = 'local'
  AND p.created_at_ms <= @at_ms::bigint
  AND EXISTS (
    SELECT 1 FROM passkeys pk
    WHERE pk.principal_id = p.id AND pk.suspended_at_ms = 0
      AND pk.created_at_ms <= @at_ms::bigint
  )
  AND EXISTS (
    SELECT 1 FROM grants g
    WHERE g.object_kind = @object_kind::text
      AND g.namespace = @namespace::text
      AND (
        (g.object_kind = 'installation' AND g.role IN ('site-administrator', 'account-administrator'))
        OR (g.object_kind = 'namespace' AND g.role = 'admin')
      )
      AND g.revoked_at_ms IS NULL
      AND g.condition IS NULL
      AND g.created_at_ms <= @at_ms::bigint
      AND (
        (g.subject_kind = 'principal' AND g.subject_id = p.id)
        OR (g.subject_kind = 'group' AND EXISTS (
          SELECT 1 FROM group_members m
          JOIN principal_groups pg ON pg.id = m.group_id
          WHERE m.group_id = g.subject_id
            AND m.principal_id = p.id
            AND m.removed_at_ms IS NULL
            AND m.state = 'active'
            AND pg.deleted_at_ms IS NULL
            AND m.added_at_ms <= @at_ms::bigint
            AND pg.created_at_ms <= @at_ms::bigint
        ))
      )
  );

-- name: ListBreakGlassNamespaceScopes :many
-- The namespaces that hold a break-glass person: the scopes that the
-- namespace count of a restore reads. The installation is no row: its empty
-- namespace is the scope of CountWorkingBreakGlass.
SELECT DISTINCT n.name AS namespace FROM principals p
JOIN namespaces n ON n.id = p.namespace_id
WHERE p.break_glass
  AND p.kind = 'person'
  AND p.deleted_at_ms IS NULL;

-- name: GetPrincipalDisableTarget :one
-- Read the stored namespace ID before a disable. Never infer the scope from a label.
SELECT kind, source, namespace_id, break_glass FROM principals
WHERE id = $1 AND deleted_at_ms IS NULL FOR UPDATE;

-- name: GetPrincipalNamespace :one
-- The namespace of a current principal: empty for a principal of the
-- installation. A grant write reads it in its own transaction.
SELECT (CASE WHEN principals.namespace_id IS NULL THEN '' ELSE (SELECT pn.name FROM namespaces pn WHERE pn.id = principals.namespace_id) END)::text AS namespace FROM principals WHERE principals.id = $1 AND principals.deleted_at_ms IS NULL;

-- name: UpdatePrincipal :execrows
-- The live check is num_nulls(deleted_at_ms) = 1, not IS NULL, so no
-- partial index of the live rows can serve this lookup by ID.
-- Only NULL reads as live: a stored -1 or 0 does not, as with IS NULL.
UPDATE principals SET display_name = @display_name, updated_at_ms = @updated_at_ms
WHERE principals.id = @id AND namespace_id IS NOT DISTINCT FROM (CASE WHEN @namespace::text = '' THEN NULL ELSE COALESCE((SELECT pn.id FROM namespaces pn WHERE pn.name = @namespace::text), '') END) AND num_nulls(principals.deleted_at_ms) = 1;

-- name: DeletePrincipal :execrows
-- The live check is num_nulls(deleted_at_ms) = 1, not IS NULL, so no
-- partial index of the live rows can serve this lookup by ID.
-- Only NULL reads as live: a stored -1 or 0 does not, as with IS NULL.
-- An enabled break-glass account stays while no other enabled break-glass
-- account exists. A disabled account is not the last enabled one, so its end
-- is allowed. The condition alone does not stop two writes at the same time:
-- under READ COMMITTED each statement sees the other account as enabled, and
-- both succeed. The caller must hold the advisory lock of the server audit
-- scope (LockServerAuditScope) first. The lock serializes the writes, and the
-- statement of the second one reads the commit of the first.
UPDATE principals SET deleted_at_ms = @deleted_at_ms
WHERE principals.id = @id AND principals.namespace_id IS NOT DISTINCT FROM (CASE WHEN @namespace::text = '' THEN NULL ELSE COALESCE((SELECT pn.id FROM namespaces pn WHERE pn.name = @namespace::text), '') END) AND num_nulls(principals.deleted_at_ms) = 1
  AND (NOT principals.break_glass OR principals.disabled_at_ms IS NOT NULL OR EXISTS (
    SELECT 1 FROM principals o
    WHERE o.id <> principals.id AND o.break_glass AND o.kind = 'person' AND o.namespace_id IS NOT DISTINCT FROM principals.namespace_id
      AND o.deleted_at_ms IS NULL AND o.disabled_at_ms IS NULL
  ));

-- name: CountBreakGlassWithPassword :one
-- The break-glass accounts that have a local password. A break-glass account
-- signs in with a passkey or a hardware key only, so a restore refuses data
-- that holds one.
SELECT COUNT(*) FROM principals p
JOIN local_users u ON u.principal_id = p.id
WHERE p.break_glass AND u.password_hash <> '';

-- name: CountEnabledBreakGlassTarget :one
-- 1 when the principal is an enabled break-glass account, in any scope: the
-- installation or one namespace.
SELECT COUNT(*) FROM principals
WHERE id = $1 AND break_glass AND deleted_at_ms IS NULL AND disabled_at_ms IS NULL;

-- name: CountOtherEnabledBreakGlassInScope :one
-- The scope rows of a disable or a delete: the enabled break-glass persons of
-- the same namespace as the principal, other than the principal. The
-- installation scope is the empty namespace. A person of another namespace
-- never counts.
SELECT COUNT(*) FROM principals o
JOIN principals t ON t.id = $1
WHERE o.id <> t.id AND o.namespace_id IS NOT DISTINCT FROM t.namespace_id AND o.break_glass AND o.kind = 'person'
  AND o.deleted_at_ms IS NULL AND o.disabled_at_ms IS NULL;

-- name: EndMembershipsOfPrincipal :exec
UPDATE group_members SET removed_at_ms = $1
WHERE principal_id = $2 AND removed_at_ms IS NULL;

-- name: CreateGroup :execrows
INSERT INTO principal_groups (id, name, name_key, description, source, created_at_ms, updated_at_ms, closed_to_identity_provider)
VALUES ($1, $2, $3, $4, $5, $6, $7, $8)
ON CONFLICT DO NOTHING;

-- name: GetGroup :one
SELECT g.id, g.name, g.description, g.source, g.created_at_ms, g.updated_at_ms, g.closed_to_identity_provider,
  (SELECT COUNT(*) FROM group_members m WHERE m.group_id = g.id AND m.removed_at_ms IS NULL AND m.state = 'active') AS member_count
FROM principal_groups g WHERE g.id = $1 AND g.deleted_at_ms IS NULL;

-- name: GetGroupClaimState :one
SELECT source, closed_to_identity_provider, trusted_by, trusted_at_ms
FROM principal_groups WHERE id = $1 AND deleted_at_ms IS NULL;

-- name: ListGroupTrusts :many
SELECT id, trusted_by, trusted_at_ms FROM principal_groups
WHERE id = ANY(@ids::text[]) AND deleted_at_ms IS NULL AND trusted_at_ms IS NOT NULL;

-- name: SetGroupTrust :execrows
UPDATE principal_groups SET trusted_by = $1, trusted_at_ms = $2, updated_at_ms = $3
WHERE id = $4 AND deleted_at_ms IS NULL;

-- name: GroupIDByNameKey :one
SELECT id FROM principal_groups WHERE name_key COLLATE "C" = @name_key::text AND deleted_at_ms IS NULL;

-- name: ListGroups :many
SELECT g.id, g.name, g.description, g.source, g.created_at_ms, g.updated_at_ms, g.closed_to_identity_provider,
  (SELECT COUNT(*) FROM group_members m WHERE m.group_id = g.id AND m.removed_at_ms IS NULL AND m.state = 'active') AS member_count
FROM principal_groups g
WHERE g.deleted_at_ms IS NULL
  AND g.name_key COLLATE "C" > @after::text
  AND g.name_key COLLATE "C" >= @low::text
  AND (@high::text = '' OR g.name_key COLLATE "C" < @high::text)
ORDER BY g.name_key COLLATE "C"
LIMIT @row_limit;

-- name: CountGroups :one
SELECT COUNT(*) FROM principal_groups
WHERE deleted_at_ms IS NULL
  AND name_key COLLATE "C" >= @low::text
  AND (@high::text = '' OR name_key COLLATE "C" < @high::text);

-- name: UpdateGroup :execrows
UPDATE principal_groups SET name = $1, name_key = $2, description = $3, closed_to_identity_provider = $4, updated_at_ms = $5
WHERE id = $6 AND deleted_at_ms IS NULL;

-- name: DeleteGroup :execrows
UPDATE principal_groups SET deleted_at_ms = $1
WHERE id = $2 AND deleted_at_ms IS NULL;

-- name: EndMembershipsInGroup :exec
UPDATE group_members SET removed_at_ms = $1
WHERE group_id = $2 AND removed_at_ms IS NULL;

-- name: PrincipalExists :one
SELECT COUNT(*) FROM principals WHERE id = $1 AND deleted_at_ms IS NULL;

-- name: GroupSource :one
SELECT source FROM principal_groups WHERE id = $1 AND deleted_at_ms IS NULL;

-- name: AddGroupMember :execrows
INSERT INTO group_members (group_id, principal_id, added_at_ms, source, source_id, state, suspended_at_ms, pinned)
VALUES ($1, $2, $3, $4, $5, $6, $7, $8)
ON CONFLICT DO NOTHING;

-- name: RemoveGroupMember :execrows
UPDATE group_members SET removed_at_ms = $1
WHERE group_id = $2 AND principal_id = $3 AND removed_at_ms IS NULL;

-- name: RestoreGroupMember :execrows
-- Undoes RemoveGroupMember in the same transaction, for a removal that the
-- last-site-administrator rule refuses.
UPDATE group_members SET removed_at_ms = NULL
WHERE group_id = $1 AND principal_id = $2 AND removed_at_ms = $3;

-- name: SuspendGroupMember :execrows
-- Suspends the active membership of the principal in the group: the member
-- loses the rights of the group at once, and the record stays.
UPDATE group_members SET state = 'suspended', suspended_at_ms = $1
WHERE group_id = $2 AND principal_id = $3 AND removed_at_ms IS NULL AND state = 'active';

-- name: UnsuspendGroupMember :execrows
-- Undoes SuspendGroupMember in the same transaction, for a suspension that the
-- last-site-administrator rule refuses.
UPDATE group_members SET state = 'active', suspended_at_ms = 0
WHERE group_id = $1 AND principal_id = $2 AND removed_at_ms IS NULL AND state = 'suspended' AND suspended_at_ms = $3;

-- name: ListGroupMembers :many
SELECT p.id, p.subject, p.display_name, p.kind, p.source, p.created_at_ms, p.updated_at_ms, p.disabled_at_ms, (CASE WHEN p.namespace_id IS NULL THEN '' ELSE (SELECT pn.name FROM namespaces pn WHERE pn.id = p.namespace_id) END)::text AS namespace,
  p.break_glass, COALESCE(p.name, '')::text AS name,
  (SELECT COUNT(*) FROM group_members o WHERE o.principal_id = p.id AND o.removed_at_ms IS NULL AND o.state = 'active') AS group_count,
  m.added_at_ms, m.source AS member_source, m.source_id AS member_source_id, m.state AS member_state,
  m.suspended_at_ms AS member_suspended_at_ms, m.pinned AS member_pinned
FROM group_members m JOIN principals p ON p.id = m.principal_id
WHERE m.group_id = @group_id AND m.removed_at_ms IS NULL
  AND p.subject COLLATE "C" > @after::text
  AND p.subject COLLATE "C" >= @low::text
  AND (@high::text = '' OR p.subject COLLATE "C" < @high::text)
ORDER BY p.subject COLLATE "C"
LIMIT @row_limit;

-- name: CountGroupMembers :one
SELECT COUNT(*)
FROM group_members m JOIN principals p ON p.id = m.principal_id
WHERE m.group_id = @group_id AND m.removed_at_ms IS NULL
  AND p.subject COLLATE "C" >= @low::text
  AND (@high::text = '' OR p.subject COLLATE "C" < @high::text);

-- name: CountProviderMembersOfGroup :one
-- The current memberships of one group that an identity provider manages,
-- active or suspended: each source except local.
SELECT COUNT(*) FROM group_members
WHERE group_id = $1 AND source <> 'local' AND removed_at_ms IS NULL;

-- name: CountActiveBreakGlassMembers :one
-- The break-glass persons that are active members of one group. The floor
-- guard of a group write counts the accounts of a scope only when this is not
-- zero.
SELECT COUNT(*)
FROM group_members m JOIN principals p ON p.id = m.principal_id
WHERE m.group_id = $1 AND m.removed_at_ms IS NULL AND m.state = 'active'
  AND p.break_glass AND p.kind = 'person' AND p.deleted_at_ms IS NULL;

-- name: ListActiveGroupIDsOfPrincipal :many
-- The IDs, not the names: a policy names a group by its stable ID. The order is
-- the order of the names, so that a read is stable.
SELECT g.id
FROM group_members m JOIN principal_groups g ON g.id = m.group_id
WHERE m.principal_id = @principal_id AND m.removed_at_ms IS NULL
  AND m.state = 'active' AND g.deleted_at_ms IS NULL
GROUP BY g.id, g.name_key
ORDER BY g.name_key COLLATE "C";

-- name: ListGroupsOfPrincipal :many
SELECT g.id, g.name, g.description, g.source, g.created_at_ms, g.updated_at_ms, g.closed_to_identity_provider,
  (SELECT COUNT(*) FROM group_members o WHERE o.group_id = g.id AND o.removed_at_ms IS NULL AND o.state = 'active') AS member_count
FROM group_members m JOIN principal_groups g ON g.id = m.group_id
WHERE m.principal_id = @principal_id AND m.removed_at_ms IS NULL
  AND g.name_key COLLATE "C" > @after::text
  AND g.name_key COLLATE "C" >= @low::text
  AND (@high::text = '' OR g.name_key COLLATE "C" < @high::text)
ORDER BY g.name_key COLLATE "C"
LIMIT @row_limit;

-- name: CountGroupsOfPrincipal :one
SELECT COUNT(*)
FROM group_members m JOIN principal_groups g ON g.id = m.group_id
WHERE m.principal_id = @principal_id AND m.removed_at_ms IS NULL
  AND g.name_key COLLATE "C" >= @low::text
  AND (@high::text = '' OR g.name_key COLLATE "C" < @high::text);

-- name: CountActiveMembershipsInGroups :one
-- The memberships of a principal that are in effect in the given groups: not ended, state active, group not deleted.
-- Defense in depth: DeleteGroup ends the memberships of the group too. The filter on the group row stays so that a
-- membership row that outlives its group gives no rights. The caller checks that the principal is enabled.
SELECT COUNT(*)
FROM group_members m JOIN principal_groups g ON g.id = m.group_id
WHERE m.principal_id = @principal_id AND m.removed_at_ms IS NULL AND m.state = 'active'
  AND g.deleted_at_ms IS NULL
  AND m.group_id = ANY(@group_ids::text[]);

-- name: LockNamespaceCreatesShared :exec
-- A create of a workspace takes this lock, in the shared form, before it reads
-- the manual lock of its namespace. The put of a manual lock on a namespace
-- takes the exclusive form. So a lock that commits while a create runs is
-- either read by the create or waits until the create ends: no create commits
-- under a lock that it did not read. The key holds the schema, so databases that
-- hold several schemas do not wait for each other.
SELECT pg_advisory_xact_lock_shared(
  hashtextextended('namespace-creates:' || current_schema() || ':' || sqlc.arg(namespace)::text, 0));

-- name: LockNamespaceCreatesExclusive :exec
-- Takes the exclusive form of the lock of LockNamespaceCreatesShared.
SELECT pg_advisory_xact_lock(
  hashtextextended('namespace-creates:' || current_schema() || ':' || sqlc.arg(namespace)::text, 0));

-- name: LockNamespaceQueueExclusive :one
-- Takes the write queue of a namespace alone, starts the limit of the time that
-- a write keeps a namespace, and then locks the row of the namespace FOR UPDATE. Each
-- part reads the answer of the part before it, so the order is fixed. It is one
-- statement, so that a write does not need another round trip.
--
-- A row lock at READ COMMITTED reads the newest committed version of the row, also when
-- the statement waited in the queue. So the version is the one that a promotion wrote.
--
-- The answer is no row, and no lock, when the connection has no search path. The version
-- is -1 for a namespace that does not exist.
-- The setting opendustpan.hold_end holds the start of the transaction and the time at
-- which the hold ends, in epoch milliseconds. A value that does not name the start of
-- this transaction does not count, so a preset value cannot turn the limit off. A second queue
-- finds its own value and does not start the limit again. PostgreSQL does not restart a running timer for a new value, so the
-- statement turns the timer off first. A smaller value of the operator keeps its timer.
WITH held AS MATERIALIZED (
    SELECT pg_advisory_xact_lock(k.key)::text AS lock
    FROM (
        SELECT hashtextextended(NULLIF(current_setting('search_path'), '') || ':namespace write queue:' || sqlc.arg(name)::text, 0) AS key
    ) AS k
    WHERE k.key IS NOT NULL
), limited AS MATERIALIZED (
    SELECT (CASE
        WHEN starts_with(current_setting('opendustpan.hold_end', true),
            (extract(epoch FROM transaction_timestamp()) * 1000000)::bigint::text || ':')
        THEN current_setting('opendustpan.hold_end')
        WHEN current_setting('transaction_timeout')::interval > '0'
            AND current_setting('transaction_timeout')::interval <= '20s'
        THEN set_config('opendustpan.hold_end', held.lock
            || (extract(epoch FROM transaction_timestamp()) * 1000000)::bigint::text || ':'
            || (extract(epoch FROM
            transaction_timestamp() + current_setting('transaction_timeout')::interval) * 1000)::bigint::text, true)
        ELSE left(set_config('transaction_timeout',
            held.lock || left(set_config('transaction_timeout', '0', true), 0) || '20s', true), 0)
            || set_config('opendustpan.hold_end',
                held.lock || (extract(epoch FROM transaction_timestamp()) * 1000000)::bigint::text || ':'
                    || (extract(epoch FROM clock_timestamp()) * 1000 + 20000)::bigint::text, true)
    END)::text AS hold_limit
    FROM held
)
SELECT COALESCE((
    SELECT n.failover_version FROM namespaces AS n
    WHERE n.name = sqlc.arg(name)::text AND limited.hold_limit <> ''
    FOR UPDATE
), -1)::bigint AS failover_version
FROM limited;

-- name: LockNamespaceQueueShared :one
-- Takes the write queue of a namespace next to other shared writes, starts the limit of
-- the time that a write keeps a namespace, and then locks the row of the namespace FOR SHARE. Each
-- part reads the answer of the part before it, so the order is fixed. It is one
-- statement, so that a write does not need another round trip.
--
-- A row lock at READ COMMITTED reads the newest committed version of the row, also when
-- the statement waited in the queue. So the version is the one that a promotion wrote.
--
-- The answer is no row, and no lock, when the connection has no search path. The version
-- is -1 for a namespace that does not exist.
-- The setting opendustpan.hold_end holds the start of the transaction and the time at
-- which the hold ends, in epoch milliseconds. A value that does not name the start of
-- this transaction does not count, so a preset value cannot turn the limit off. A second queue
-- finds its own value and does not start the limit again. PostgreSQL does not restart a running timer for a new value, so the
-- statement turns the timer off first. A smaller value of the operator keeps its timer.
WITH held AS MATERIALIZED (
    SELECT pg_advisory_xact_lock_shared(k.key)::text AS lock
    FROM (
        SELECT hashtextextended(NULLIF(current_setting('search_path'), '') || ':namespace write queue:' || sqlc.arg(name)::text, 0) AS key
    ) AS k
    WHERE k.key IS NOT NULL
), limited AS MATERIALIZED (
    SELECT (CASE
        WHEN starts_with(current_setting('opendustpan.hold_end', true),
            (extract(epoch FROM transaction_timestamp()) * 1000000)::bigint::text || ':')
        THEN current_setting('opendustpan.hold_end')
        WHEN current_setting('transaction_timeout')::interval > '0'
            AND current_setting('transaction_timeout')::interval <= '20s'
        THEN set_config('opendustpan.hold_end', held.lock
            || (extract(epoch FROM transaction_timestamp()) * 1000000)::bigint::text || ':'
            || (extract(epoch FROM
            transaction_timestamp() + current_setting('transaction_timeout')::interval) * 1000)::bigint::text, true)
        ELSE left(set_config('transaction_timeout',
            held.lock || left(set_config('transaction_timeout', '0', true), 0) || '20s', true), 0)
            || set_config('opendustpan.hold_end',
                held.lock || (extract(epoch FROM transaction_timestamp()) * 1000000)::bigint::text || ':'
                    || (extract(epoch FROM clock_timestamp()) * 1000 + 20000)::bigint::text, true)
    END)::text AS hold_limit
    FROM held
)
SELECT COALESCE((
    SELECT n.failover_version FROM namespaces AS n
    WHERE n.name = sqlc.arg(name)::text AND limited.hold_limit <> ''
    FOR SHARE
), -1)::bigint AS failover_version
FROM limited;

-- name: LockRestoredNamespace :one
-- Locks the row of a namespace FOR UPDATE for the swap of a restore. It takes no place in
-- the write queue and starts no limit: a swap can take longer than the limit, and it wrote
-- this row before in its own transaction.
SELECT failover_version FROM namespaces WHERE name = $1 FOR UPDATE;

-- name: TryLockSweep :one
-- Takes the session lock of the retention sweep without a wait. It answers
-- false when a session of any server process holds it. The second key is the
-- schema, so two installations in one database do not wait for each other.
SELECT pg_try_advisory_lock(sqlc.arg(class)::int, hashtext(current_schema()))::boolean AS held;

-- name: CheckSweepLockConnection :one
-- Proves that the session of the sweep lock still runs. The sweep calls it on
-- the lock connection before each batch.
SELECT 1::int AS alive;

-- name: UnlockSweep :one
-- Gives up the session lock of TryLockSweep. It answers false when the
-- session does not hold the lock.
SELECT pg_advisory_unlock(sqlc.arg(class)::int, hashtext(current_schema()))::boolean AS unlocked;

-- name: LockServerAuditScope :execrows
-- Orders the appends of the audit scope @server, which has no namespace row
-- to lock. The key holds the search path, which each connection of the store
-- gets from its configuration and which names the live schema. So installations
-- that share a database in several schemas do not wait for each other. The key
-- does not use current_schema(): during the rename of a restore swap that
-- function can return the old name, or NULL. A NULL key takes no lock, so an
-- empty path gives no row, and the caller refuses the write (see
-- takeServerAuditLock).
SELECT pg_advisory_xact_lock(k.key)
FROM (
    SELECT hashtextextended(NULLIF(current_setting('search_path'), '') || ':server audit scope', 0) AS key
) AS k
WHERE k.key IS NOT NULL;

-- name: PutGroupMapping :execrows
INSERT INTO group_mappings (source, source_id, claim_value, group_id, created_by, created_at_ms)
VALUES ($1, $2, $3, $4, $5, $6)
ON CONFLICT DO NOTHING;

-- name: DeleteGroupMapping :execrows
DELETE FROM group_mappings
WHERE source = $1 AND source_id = $2 AND claim_value = $3 AND group_id = $4;

-- name: ListGroupMappings :many
SELECT source, source_id, claim_value, group_id, created_by, created_at_ms
FROM group_mappings
WHERE source = $1 AND source_id = $2
ORDER BY claim_value COLLATE "C", group_id COLLATE "C";

-- name: ListLiveGroupMappings :many
-- The mappings of the source and the source ID whose group exists and was
-- not deleted. A mapping of a deleted group stays in the table for the record
-- and never answers here.
SELECT m.claim_value, m.group_id
FROM group_mappings m JOIN principal_groups g ON g.id = m.group_id
WHERE m.source = $1 AND m.source_id = $2 AND g.deleted_at_ms IS NULL
ORDER BY m.claim_value COLLATE "C", m.group_id COLLATE "C";

-- name: ListCurrentMembershipsOfPrincipal :many
-- Each current membership of the principal, whatever its source, so that a
-- group claim changes only the memberships of its own source and source ID.
SELECT group_id, source, source_id, state, pinned
FROM group_members
WHERE principal_id = $1 AND removed_at_ms IS NULL
ORDER BY group_id COLLATE "C";

-- name: AddMemberRemoval :exec
INSERT INTO member_removals (id, source_kind, source_id, group_id, removed, members_before, at_ms)
VALUES ($1, $2, $3, $4, $5, $6, $7);

-- name: MarkMemberRemovalAlert :exec
INSERT INTO member_removal_alerts (source_kind, source_id, alerted_at_ms)
VALUES ($1, $2, $3)
ON CONFLICT (source_kind, source_id) DO UPDATE SET alerted_at_ms = excluded.alerted_at_ms;

-- name: MemberRemovalAlertedAt :one
-- The time of the last alert of one source, or 0 when the source has none.
SELECT COALESCE((SELECT alerted_at_ms FROM member_removal_alerts
    WHERE source_kind = @source_kind AND source_id = @source_id), 0)::bigint
    AS alerted_at_ms;

-- name: MemberRemovalTotals :one
-- The totals of the removals of one source in one window: the members that
-- the source removed from any group, the members that it removed from one
-- group, and the largest group that it saw before a removal. The window
-- holds the rows above low_ms and at most high_ms.
SELECT
    COALESCE(SUM(removed), 0)::bigint AS source_removed,
    COALESCE(SUM(CASE WHEN group_id = @group_id THEN removed ELSE 0 END), 0)::bigint AS group_removed,
    COALESCE(MAX(CASE WHEN group_id = @group_id THEN members_before ELSE 0 END), 0)::bigint AS group_members
FROM member_removals
WHERE source_kind = @source_kind AND source_id = @source_id
  AND at_ms > @low_ms::bigint AND at_ms <= @high_ms::bigint;

-- name: PruneMemberRemovals :execrows
-- Deletes at most max_rows of the oldest rows of one source at or before
-- cutoff_ms.
DELETE FROM member_removals
WHERE id IN (
    SELECT m.id FROM member_removals AS m
    WHERE m.source_kind = @source_kind AND m.source_id = @source_id
      AND m.at_ms <= @cutoff_ms::bigint
    ORDER BY m.at_ms, m.id
    LIMIT @max_rows::bigint
);

-- name: CreateRole :execrows
INSERT INTO roles (id, name, name_key, description, actions, created_at_ms, updated_at_ms)
VALUES ($1, $2, $3, $4, $5, $6, $7)
ON CONFLICT DO NOTHING;

-- name: GetRole :one
SELECT id, name, description, actions, created_at_ms, updated_at_ms FROM roles
WHERE id = $1 AND deleted_at_ms IS NULL;

-- name: RolesByIDs :many
-- The live check is num_nulls(deleted_at_ms) = 1, not IS NULL, so no
-- partial index of the live rows can serve this lookup by ID.
-- Only NULL reads as live: a stored -1 or 0 does not, as with IS NULL.
SELECT id, name, description, actions, created_at_ms, updated_at_ms FROM roles
WHERE id = ANY(@ids::text[]) AND num_nulls(deleted_at_ms) = 1;

-- name: RoleIDByNameKey :one
SELECT id FROM roles WHERE name_key COLLATE "C" = @name_key::text AND deleted_at_ms IS NULL;

-- name: ListRoles :many
SELECT id, name, description, actions, created_at_ms, updated_at_ms FROM roles
WHERE deleted_at_ms IS NULL
ORDER BY name_key COLLATE "C";

-- name: UpdateRole :execrows
UPDATE roles SET name = $1, name_key = $2, description = $3, actions = $4, updated_at_ms = $5
WHERE id = $6 AND deleted_at_ms IS NULL;

-- name: DeleteRole :execrows
UPDATE roles SET deleted_at_ms = $1 WHERE id = $2 AND deleted_at_ms IS NULL;

-- name: CountGrantsWithRole :one
SELECT COUNT(*) FROM grants WHERE role = $1 AND revoked_at_ms IS NULL;

-- name: CreateGrant :execrows
INSERT INTO grants (id, subject, subject_kind, subject_id, role, object, target, object_kind, namespace, condition, created_at_ms, created_by, expires_at_ms)
VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10, $11, $12, $13)
ON CONFLICT DO NOTHING;

-- name: GetGrant :one
-- The live check is num_nulls(revoked_at_ms) = 1, not IS NULL, so no
-- partial index of the live rows can serve this lookup by ID.
-- Only NULL reads as live: a stored -1 or 0 does not, as with IS NULL.
SELECT id, subject, subject_kind, subject_id, role, object, target, object_kind, namespace, condition, created_at_ms, created_by, expires_at_ms
FROM grants WHERE id = $1 AND num_nulls(revoked_at_ms) = 1;

-- name: ListGrantsOn :many
-- One page of the current grants on a target, with the name and the kind of
-- each holder: the display name (else the subject) and the kind of a
-- principal, or the name of a group and the kind "group". An empty subject
-- or role filter keeps every grant.
SELECT g.id, g.subject, g.subject_kind, g.subject_id, g.role, g.object, g.target, g.object_kind, g.namespace,
  g.condition, g.created_at_ms, g.created_by, g.expires_at_ms,
  COALESCE(NULLIF(p.display_name, ''), p.subject, pg.name, '')::text AS holder_name,
  COALESCE(p.kind, CASE WHEN pg.id IS NOT NULL THEN 'group' END, '')::text AS holder_kind
FROM grants g
LEFT JOIN principals p ON g.subject_kind = 'principal' AND p.id = g.subject_id
LEFT JOIN principal_groups pg ON g.subject_kind = 'group' AND pg.id = g.subject_id
WHERE g.target = @target AND g.revoked_at_ms IS NULL
  AND (@subject::text = '' OR g.subject = @subject::text)
  AND (@role::text = '' OR g.role = @role::text)
  AND (g.subject > @after_subject OR (g.subject = @after_subject AND g.role > @after_role))
ORDER BY g.subject, g.role
LIMIT @row_limit;

-- name: CountGrantsOn :one
SELECT COUNT(*) FROM grants
WHERE target = @target AND revoked_at_ms IS NULL
  AND (@subject::text = '' OR subject = @subject::text)
  AND (@role::text = '' OR role = @role::text);

-- name: RevokeGrant :execrows
-- The live check is num_nulls(revoked_at_ms) = 1, not IS NULL, so no
-- partial index of the live rows can serve this lookup by ID.
-- Only NULL reads as live: a stored -1 or 0 does not, as with IS NULL.
UPDATE grants SET revoked_at_ms = $1, revoked_by = $2 WHERE id = $3 AND num_nulls(revoked_at_ms) = 1;

-- name: GrantsOn :many
SELECT id, subject, subject_kind, subject_id, role, object, target, object_kind, namespace, condition, created_at_ms, created_by, expires_at_ms
FROM grants
WHERE subject = ANY(@subjects::text[]) AND target = ANY(@targets::text[]) AND revoked_at_ms IS NULL
ORDER BY target, subject, role;

-- name: GrantsWithRoles :many
SELECT id, subject, subject_kind, subject_id, role, object, target, object_kind, namespace, condition, created_at_ms, created_by, expires_at_ms
FROM grants
WHERE subject = ANY(@subjects::text[]) AND role = ANY(@roles::text[]) AND revoked_at_ms IS NULL
ORDER BY target, subject, role;

-- name: RevokeGrantsOfSubject :exec
UPDATE grants SET revoked_at_ms = $1, revoked_by = $2
WHERE subject_kind = $3 AND subject_id = $4 AND revoked_at_ms IS NULL;

-- name: GrantsOfSubject :many
SELECT id, subject, subject_kind, subject_id, role, object, target, object_kind, namespace, condition, created_at_ms, created_by, expires_at_ms
FROM grants
WHERE subject_kind = $1 AND subject_id = $2 AND revoked_at_ms IS NULL
ORDER BY target, role;

-- name: GrantsOfSubjects :many
-- The current grants of each subject of the list, in one query. The unique
-- index grants_current starts with the subject, so each subject is one seek.
SELECT id, subject, subject_kind, subject_id, role, object, target, object_kind, namespace, condition, created_at_ms, created_by, expires_at_ms
FROM grants
WHERE subject = ANY(@subjects::text[]) AND revoked_at_ms IS NULL
ORDER BY subject, target, role;

-- name: CountRoleGrantsBelowInstallation :one
SELECT COUNT(*) FROM grants
WHERE role = $1 AND object_kind IN ('namespace', 'collection', 'unit') AND revoked_at_ms IS NULL;

-- name: CountSiteAdministrators :one
-- holders counts the principals that can act now with the role @role: a
-- current grant of the role on the installation to the principal, or to a
-- group with an active membership of the principal. A principal that was
-- ended, was disabled or belongs to a namespace does not count. Only a person
-- counts: a service principal can hold the role, but every route that makes a
-- site administrator needs a fresh console session, which only a person has.
--
-- lasting counts the holders that can sign in and whose role has no end: no
-- temporary administrator, and a grant with no end and no condition.
-- @can_sign_in holds the IDs that ListSiteAdministratorsWithSignIn answers, each
-- between two line feeds.
SELECT
  COUNT(*) AS holders,
  COUNT(*) FILTER (WHERE
    NOT EXISTS (SELECT 1 FROM temp_admins ta WHERE ta.principal_id = p.id)
    AND EXISTS (
      SELECT 1 FROM grants g
      WHERE g.role = @role::text AND g.object_kind = 'installation' AND g.revoked_at_ms IS NULL AND g.expires_at_ms IS NULL AND g.condition IS NULL
        AND ((g.subject_kind = 'principal' AND g.subject_id = p.id)
          OR (g.subject_kind = 'group' AND EXISTS (
            SELECT 1 FROM group_members m
            JOIN principal_groups pg ON pg.id = m.group_id
            WHERE m.group_id = g.subject_id AND m.principal_id = p.id
              AND m.removed_at_ms IS NULL AND m.state = 'active' AND pg.deleted_at_ms IS NULL)))
    )
    AND strpos(@can_sign_in::text, chr(10) || p.id || chr(10)) > 0
  ) AS lasting
FROM principals p
WHERE p.deleted_at_ms IS NULL AND p.disabled_at_ms IS NULL AND p.namespace_id IS NULL AND p.kind = 'person'
  AND EXISTS (
    SELECT 1 FROM grants g
    WHERE g.role = @role::text AND g.object_kind = 'installation' AND g.revoked_at_ms IS NULL
      AND ((g.subject_kind = 'principal' AND g.subject_id = p.id)
        OR (g.subject_kind = 'group' AND EXISTS (
          SELECT 1 FROM group_members m
          JOIN principal_groups pg ON pg.id = m.group_id
          WHERE m.group_id = g.subject_id AND m.principal_id = p.id
            AND m.removed_at_ms IS NULL AND m.state = 'active' AND pg.deleted_at_ms IS NULL))));

-- name: ListSiteAdministratorsWithSignIn :many
-- The one rule for which holder of the role @role can sign in. The count of
-- CountSiteAdministrators and the warning of ListLastSiteAdministratorExpiries
-- take the answer of this query, so they cannot differ:
--   - a break-glass account needs a passkey that is not suspended;
--   - another local user needs such a passkey, or a password while
--     @password_sign_in is true. The demo user never counts;
--   - each other person needs an identity provider with the ID in front of the
--     colon of the subject in @providers.
-- @providers holds the IDs of the providers that can sign a person in, each
-- between two line feeds. SQL cannot tell a damaged provider from a sound one, so
-- the caller gives both values from the providers that it read in the same
-- transaction.
SELECT p.id
FROM principals p
WHERE p.deleted_at_ms IS NULL AND p.disabled_at_ms IS NULL AND p.namespace_id IS NULL AND p.kind = 'person'
  AND EXISTS (
    SELECT 1 FROM grants g
    WHERE g.role = @role::text AND g.object_kind = 'installation' AND g.revoked_at_ms IS NULL
      AND ((g.subject_kind = 'principal' AND g.subject_id = p.id)
        OR (g.subject_kind = 'group' AND EXISTS (
          SELECT 1 FROM group_members m
          JOIN principal_groups pg ON pg.id = m.group_id
          WHERE m.group_id = g.subject_id AND m.principal_id = p.id
            AND m.removed_at_ms IS NULL AND m.state = 'active' AND pg.deleted_at_ms IS NULL))))
  AND (
    (EXISTS (SELECT 1 FROM passkeys pk WHERE pk.principal_id = p.id AND pk.suspended_at_ms = 0)
      AND (p.break_glass OR EXISTS (SELECT 1 FROM local_users lu WHERE lu.principal_id = p.id AND NOT lu.demo)))
    OR (NOT (p.break_glass) AND EXISTS (SELECT 1 FROM local_users lu WHERE lu.principal_id = p.id AND lu.password_hash <> '' AND NOT lu.demo)
      AND @password_sign_in::boolean)
    OR (NOT (p.break_glass) AND NOT EXISTS (SELECT 1 FROM local_users lu WHERE lu.principal_id = p.id)
      AND strpos(p.subject, ':') > 1
      AND strpos(@providers::text, chr(10) || split_part(p.subject, ':', 1) || chr(10)) > 0)
  )
ORDER BY p.id;

-- name: CountRoleGrantsOnPrincipal :one
SELECT COUNT(*) FROM grants WHERE role = $1 AND object_kind = 'principal' AND revoked_at_ms IS NULL;

-- name: CountEndedGrantRecords :one
-- The records of a new grant that have ended: its principal or group, and
-- its custom role. The grant write checks it in its own transaction, so a
-- delete that commits first wins.
SELECT (SELECT COUNT(*) FROM principals p WHERE @subject_kind::text = 'principal' AND p.id = @subject_id::text
          AND p.deleted_at_ms IS NOT NULL)
     + (SELECT COUNT(*) FROM principal_groups g WHERE @subject_kind::text = 'group' AND g.id = @subject_id::text
          AND g.deleted_at_ms IS NOT NULL)
     + (SELECT COUNT(*) FROM roles r WHERE r.id = @role::text AND r.deleted_at_ms IS NOT NULL);

-- name: SubjectsOfCaller :many
SELECT p.id AS principal_id, COALESCE(m.group_id, '')::text AS group_id
FROM principals p
LEFT JOIN group_members m ON m.principal_id = p.id AND m.removed_at_ms IS NULL AND m.state = 'active'
WHERE p.subject COLLATE "C" = @subject::text AND p.deleted_at_ms IS NULL;

-- name: SubjectsOfEnabledCaller :many
-- The subjects of a caller as the check of a grant write reads them: a
-- principal that is disabled has none.
SELECT p.id AS principal_id, COALESCE(m.group_id, '')::text AS group_id
FROM principals p
LEFT JOIN group_members m ON m.principal_id = p.id AND m.removed_at_ms IS NULL AND m.state = 'active'
WHERE p.subject COLLATE "C" = @subject::text AND p.deleted_at_ms IS NULL AND p.disabled_at_ms IS NULL;

-- name: ReviewGrants :many
-- One page of an access-review export (ADR 52, decision 10). The join on
-- group_members reads the memberships of the groups of the grants: of one
-- principal for a subject filter, or of every member for expand. It gives
-- one row for each membership that overlaps the grant and the window (a
-- history), or that is current at as_of_ms (a snapshot). In a history, a
-- grant on a container with a custom role is in the export, a deleted role
-- included. The IDs order with the C collation, as in SQLite.
SELECT g.id, g.subject, g.subject_kind, g.subject_id, g.role, g.object, g.target, g.condition,
  g.created_at_ms, g.created_by, g.revoked_at_ms, g.revoked_by, g.expires_at_ms,
  COALESCE(m.added_at_ms, 0)::bigint AS member_added_at_ms,
  m.removed_at_ms AS member_removed_at_ms,
  COALESCE(m.principal_id, '')::text AS member_id,
  COALESCE(mp.subject, '')::text AS member_subject,
  COALESCE(m.source, '')::text AS member_source,
  COALESCE(m.source_id, '')::text AS member_source_id,
  (CASE WHEN m.state = 'suspended' AND m.suspended_at_ms <= @as_of_ms::bigint
    THEN 1 ELSE 0 END)::bigint AS member_suspended,
  COALESCE(p.subject, pg.name, '')::text AS subject_name,
  (SELECT COUNT(*) FROM group_members c
   WHERE g.subject_kind = 'group' AND c.group_id = g.subject_id
     AND c.added_at_ms <= @as_of_ms::bigint
     AND COALESCE(c.removed_at_ms, 9223372036854775807) > @as_of_ms::bigint
     AND c.state = 'active') AS member_count
FROM grants g
LEFT JOIN principals p ON g.subject_kind = 'principal' AND p.id = g.subject_id
LEFT JOIN principal_groups pg ON g.subject_kind = 'group' AND pg.id = g.subject_id
LEFT JOIN group_members m ON g.subject_kind = 'group' AND m.group_id = g.subject_id
  AND ((@principal::text <> '' AND m.principal_id = @principal::text)
    OR (@principal::text = '' AND @expand::boolean))
  AND (m.state = 'active' OR (NOT @history::boolean AND m.state = 'suspended'))
  AND CASE WHEN @history::boolean THEN
    m.added_at_ms < @to_ms::bigint
    AND COALESCE(m.removed_at_ms, 9223372036854775807) > @from_ms::bigint
    AND m.added_at_ms < COALESCE(g.revoked_at_ms, 9223372036854775807)
    AND COALESCE(m.removed_at_ms, 9223372036854775807) > g.created_at_ms
  ELSE m.added_at_ms <= @as_of_ms::bigint AND COALESCE(m.removed_at_ms, 9223372036854775807) > @as_of_ms::bigint END
LEFT JOIN principals mp ON mp.id = m.principal_id
WHERE (@all_grants::boolean
    OR (@namespace::text <> '' AND g.namespace = @namespace::text AND g.object_kind <> 'installation')
    OR g.target = @target::text
    OR g.target = ANY(@inside_targets::text[])
    OR (g.target = ANY(@containers::text[])
      AND (g.role = ANY(@container_roles::text[])
        OR (@history::boolean AND EXISTS (SELECT 1 FROM roles r WHERE r.id = g.role))))
    OR (@token_namespace::text <> '' AND g.target = @token_namespace::text
      AND (g.role = ANY(@token_namespace_roles::text[])
        OR (@history::boolean AND EXISTS (SELECT 1 FROM roles r WHERE r.id = g.role)))))
  AND (@subject::text = '' OR g.subject = @subject::text
    OR (@principal::text <> '' AND m.principal_id IS NOT NULL))
  AND CASE WHEN @history::boolean THEN
    g.created_at_ms < @to_ms::bigint AND COALESCE(g.revoked_at_ms, 9223372036854775807) > @from_ms::bigint
  ELSE g.created_at_ms <= @as_of_ms::bigint AND COALESCE(g.revoked_at_ms, 9223372036854775807) > @as_of_ms::bigint END
  AND (g.created_at_ms > @after_at_ms::bigint
    OR (g.created_at_ms = @after_at_ms::bigint
      AND (g.id COLLATE "C" > @after_id::text
        OR (g.id = @after_id::text
          AND (COALESCE(m.added_at_ms, 0) > @after_member_at_ms::bigint
            OR (COALESCE(m.added_at_ms, 0) = @after_member_at_ms::bigint
              AND COALESCE(m.principal_id, '') COLLATE "C" > @after_member_id::text))))))
ORDER BY g.created_at_ms, g.id COLLATE "C", member_added_at_ms, COALESCE(m.principal_id, '') COLLATE "C"
LIMIT @row_limit::bigint;

-- name: CountReviewGrants :one
SELECT COUNT(*)
FROM grants g
LEFT JOIN group_members m ON g.subject_kind = 'group' AND m.group_id = g.subject_id
  AND ((@principal::text <> '' AND m.principal_id = @principal::text)
    OR (@principal::text = '' AND @expand::boolean))
  AND (m.state = 'active' OR (NOT @history::boolean AND m.state = 'suspended'))
  AND CASE WHEN @history::boolean THEN
    m.added_at_ms < @to_ms::bigint
    AND COALESCE(m.removed_at_ms, 9223372036854775807) > @from_ms::bigint
    AND m.added_at_ms < COALESCE(g.revoked_at_ms, 9223372036854775807)
    AND COALESCE(m.removed_at_ms, 9223372036854775807) > g.created_at_ms
  ELSE m.added_at_ms <= @as_of_ms::bigint AND COALESCE(m.removed_at_ms, 9223372036854775807) > @as_of_ms::bigint END
WHERE (@all_grants::boolean
    OR (@namespace::text <> '' AND g.namespace = @namespace::text AND g.object_kind <> 'installation')
    OR g.target = @target::text
    OR g.target = ANY(@inside_targets::text[])
    OR (g.target = ANY(@containers::text[])
      AND (g.role = ANY(@container_roles::text[])
        OR (@history::boolean AND EXISTS (SELECT 1 FROM roles r WHERE r.id = g.role))))
    OR (@token_namespace::text <> '' AND g.target = @token_namespace::text
      AND (g.role = ANY(@token_namespace_roles::text[])
        OR (@history::boolean AND EXISTS (SELECT 1 FROM roles r WHERE r.id = g.role)))))
  AND (@subject::text = '' OR g.subject = @subject::text
    OR (@principal::text <> '' AND m.principal_id IS NOT NULL))
  AND CASE WHEN @history::boolean THEN
    g.created_at_ms < @to_ms::bigint AND COALESCE(g.revoked_at_ms, 9223372036854775807) > @from_ms::bigint
  ELSE g.created_at_ms <= @as_of_ms::bigint AND COALESCE(g.revoked_at_ms, 9223372036854775807) > @as_of_ms::bigint END;

-- name: CallerGrants :many
-- One page of the current grants of a caller (ADR 52): the grants of the
-- principal, and the grants of each of its groups through its membership
-- at as_of_ms. Each holder reads its grants from grants_holder, so the cost
-- follows the grants of the caller, not the grants of the installation. The
-- IDs order with the C collation, as in SQLite.
WITH holders (kind, id) AS (
  SELECT 'principal'::text, @principal::text
  UNION ALL SELECT 'group'::text, unnest(@groups::text[])
)
SELECT g.id, g.subject, g.subject_kind, g.subject_id, g.role, g.object, g.target, g.condition,
  g.created_at_ms, g.created_by, g.revoked_at_ms, g.revoked_by, g.expires_at_ms,
  COALESCE(m.added_at_ms, 0)::bigint AS member_added_at_ms,
  m.removed_at_ms AS member_removed_at_ms,
  COALESCE(m.principal_id, '')::text AS member_id,
  COALESCE(mp.subject, '')::text AS member_subject,
  COALESCE(m.source, '')::text AS member_source,
  COALESCE(m.source_id, '')::text AS member_source_id,
  (CASE WHEN m.state = 'suspended' AND m.suspended_at_ms <= @as_of_ms::bigint
    THEN 1 ELSE 0 END)::bigint AS member_suspended,
  COALESCE(p.subject, pg.name, '')::text AS subject_name,
  (SELECT COUNT(*) FROM group_members c
   WHERE g.subject_kind = 'group' AND c.group_id = g.subject_id
     AND c.added_at_ms <= @as_of_ms::bigint
     AND COALESCE(c.removed_at_ms, 9223372036854775807) > @as_of_ms::bigint
     AND c.state = 'active') AS member_count
FROM holders h
JOIN grants g ON g.subject_kind = h.kind AND g.subject_id = h.id AND g.revoked_at_ms IS NULL
LEFT JOIN principals p ON g.subject_kind = 'principal' AND p.id = g.subject_id
LEFT JOIN principal_groups pg ON g.subject_kind = 'group' AND pg.id = g.subject_id
LEFT JOIN group_members m ON g.subject_kind = 'group' AND m.group_id = g.subject_id
  AND m.principal_id = @principal::text
  AND m.state = 'active'
  AND m.added_at_ms <= @as_of_ms::bigint AND COALESCE(m.removed_at_ms, 9223372036854775807) > @as_of_ms::bigint
LEFT JOIN principals mp ON mp.id = m.principal_id
WHERE (g.subject_kind = 'principal' OR m.principal_id IS NOT NULL)
  AND g.created_at_ms <= @as_of_ms::bigint
  AND (g.created_at_ms > @after_at_ms::bigint
    OR (g.created_at_ms = @after_at_ms::bigint
      AND (g.id COLLATE "C" > @after_id::text
        OR (g.id = @after_id::text
          AND (COALESCE(m.added_at_ms, 0) > @after_member_at_ms::bigint
            OR (COALESCE(m.added_at_ms, 0) = @after_member_at_ms::bigint
              AND COALESCE(m.principal_id, '') COLLATE "C" > @after_member_id::text))))))
ORDER BY g.created_at_ms, g.id COLLATE "C", member_added_at_ms, COALESCE(m.principal_id, '') COLLATE "C"
LIMIT @row_limit::bigint;

-- name: CountCallerGrants :one
WITH holders (kind, id) AS (
  SELECT 'principal'::text, @principal::text
  UNION ALL SELECT 'group'::text, unnest(@groups::text[])
)
SELECT COUNT(*)
FROM holders h
JOIN grants g ON g.subject_kind = h.kind AND g.subject_id = h.id AND g.revoked_at_ms IS NULL
LEFT JOIN group_members m ON g.subject_kind = 'group' AND m.group_id = g.subject_id
  AND m.principal_id = @principal::text
  AND m.state = 'active'
  AND m.added_at_ms <= @as_of_ms::bigint AND COALESCE(m.removed_at_ms, 9223372036854775807) > @as_of_ms::bigint
WHERE (g.subject_kind = 'principal' OR m.principal_id IS NOT NULL)
  AND g.created_at_ms <= @as_of_ms::bigint;

-- name: ReviewStacksByIDs :many
-- The stacks of the unit grants of an export, deleted ones included (ADR 47):
-- an export shows a grant on a deleted unit, with its name at the time of
-- the delete, so a reviewer can clean it up. The namespace predicate keeps a
-- unit of another namespace out, whatever ID a grant names.
SELECT id, namespace, project, CAST(COALESCE(deleted_name, name) AS TEXT) AS name, deleted_at_ms FROM stacks WHERE namespace = @namespace::text AND id = ANY(@ids::text[]);

-- name: ReviewWorkspacesByIDs :many
-- The workspaces of the unit grants of an export, deleted ones included. The
-- namespace predicate keeps a unit of another namespace out.
SELECT id, namespace, CAST(COALESCE(deleted_name, name) AS TEXT) AS name, deleted_at_ms FROM workspaces WHERE namespace = @namespace::text AND id = ANY(@ids::text[]);

-- name: UnitStackID :one
-- The stable ID of a Pulumi stack, for a grant on the unit (ADR 19, ADR 52).
SELECT id FROM stacks WHERE namespace = $1 AND project = $2 AND name = $3 AND deleted_at_ms IS NULL;

-- name: UnitWorkspaceID :one
-- The stable ID of an OpenTofu workspace, for a grant on the unit.
SELECT id FROM workspaces WHERE namespace = $1 AND name = $2 AND deleted_at_ms IS NULL;

-- name: UnitStacksByIDs :many
-- A deleted stack (ADR 47) is left out: its grants give nothing until a
-- restore brings it back.
SELECT id, namespace, project, name FROM stacks WHERE id = ANY(@ids::text[]) AND deleted_at_ms IS NULL;

-- name: UnitWorkspacesByIDs :many
-- A deleted workspace (ADR 47) is left out: its grants give nothing until
-- a restore brings it back.
SELECT id, namespace, name FROM workspaces WHERE id = ANY(@ids::text[]) AND deleted_at_ms IS NULL;

-- Access tokens (ADR 53).

-- name: CreateAccessToken :execrows
-- Inserts a token for a live principal. A personal token needs a person, and
-- each other kind needs a principal that is not a person. An external service
-- principal gets no token.
INSERT INTO access_tokens (id, principal_id, name, kind, digest, created_at_ms, expires_at_ms, created_by, maker_id, ip_allowlist)
SELECT sqlc.arg('id'), p.id, sqlc.arg('name'), sqlc.arg('kind'), sqlc.arg('digest'),
  sqlc.arg('created_at_ms'), sqlc.arg('expires_at_ms'), sqlc.arg('created_by'), sqlc.arg('maker_id'), sqlc.arg('ip_allowlist')
FROM principals p
WHERE p.id = sqlc.arg('principal_id') AND p.deleted_at_ms IS NULL
  AND (p.kind = 'person') = (sqlc.arg('kind') = 'personal')
  AND (p.kind = 'person' OR NOT EXISTS (SELECT 1 FROM external_principals x WHERE x.principal_id = p.id))
ON CONFLICT DO NOTHING;

-- name: GetTokenOwner :one
-- Reads what decides the access tokens of a live principal: its kind, and
-- whether it is the account of an external service principal.
SELECT p.kind,
  CAST(p.kind <> 'person' AND EXISTS (SELECT 1 FROM external_principals x WHERE x.principal_id = p.id) AS INTEGER) AS external
FROM principals p WHERE p.id = sqlc.arg('id') AND p.deleted_at_ms IS NULL;

-- name: CountLivePrincipal :one
SELECT COUNT(*) FROM principals WHERE id = $1 AND deleted_at_ms IS NULL;

-- name: CountAccessToken :one
SELECT COUNT(*) FROM access_tokens WHERE id = $1;

-- name: GetAccessToken :one
SELECT id, principal_id, name, kind, created_at_ms, expires_at_ms, last_used_at_ms, revoked_at_ms, replaced_by, created_by, maker_id, disabled_at_ms, ip_allowlist
FROM access_tokens WHERE id = $1;

-- name: GetAccessTokenByDigest :one
-- The token, its owner and the token policy of the installation in one read,
-- so a policy change applies to the next lookup on every instance. The row of a
-- deleted owner comes back too: the adapter refuses it and names the token.
-- principal_external is 1 for an owner that is an external service principal.
SELECT t.id, t.principal_id, t.name, t.kind, t.digest, t.created_at_ms, t.expires_at_ms, t.last_used_at_ms,
  t.revoked_at_ms, t.replaced_by, t.created_by, t.maker_id, t.disabled_at_ms, t.ip_allowlist, p.subject, p.display_name, p.kind AS principal_kind,
  p.disabled_at_ms AS principal_disabled_at_ms, p.deleted_at_ms AS principal_deleted_at_ms, p.break_glass AS principal_break_glass,
  CAST(p.kind <> 'person' AND EXISTS (SELECT 1 FROM external_principals x WHERE x.principal_id = p.id) AS INTEGER) AS principal_external,
  GREATEST(p.created_at_ms, p.last_active_at_ms, COALESCE(p.last_sign_in_at_ms, 0), COALESCE((
    SELECT MAX(GREATEST(o.created_at_ms, COALESCE(o.last_used_at_ms, 0))) FROM access_tokens o WHERE o.principal_id = p.id
  ), 0), COALESCE((
    SELECT MAX(s.last_seen_at_ms) FROM sessions s WHERE s.principal_id = p.id
  ), 0))::bigint AS principal_active_at_ms,
  ap.max_lifetime_ms AS policy_max_lifetime_ms, ap.inactivity_ms AS policy_inactivity_ms,
  ap.disable_tokens AS policy_disable_tokens, ap.disable_accounts AS policy_disable_accounts,
  ap.disable_break_glass AS policy_disable_break_glass, ap.updated_at_ms AS policy_updated_at_ms,
  ap.exchange_lifetime_ms AS policy_exchange_lifetime_ms
FROM access_tokens t
JOIN principals p ON p.id = t.principal_id
CROSS JOIN access_token_policy ap
WHERE t.digest = $1 AND ap.id = 1;

-- name: ListAccessTokens :many
SELECT id, principal_id, name, kind, created_at_ms, expires_at_ms, last_used_at_ms, revoked_at_ms, replaced_by, created_by, maker_id, disabled_at_ms, ip_allowlist
FROM access_tokens
WHERE (sqlc.arg('principal_id')::text = '' OR principal_id = sqlc.arg('principal_id')::text)
  AND (sqlc.arg('status')::bigint = 0
    OR ((sqlc.arg('status')::bigint = 1 OR sqlc.arg('status')::bigint = 2) AND revoked_at_ms IS NULL AND disabled_at_ms IS NULL AND expires_at_ms > sqlc.arg('at_ms')::bigint
      AND (sqlc.arg('status')::bigint = 1 OR expires_at_ms <= sqlc.arg('soon_ms')::bigint))
    OR (sqlc.arg('status')::bigint = 3 AND (revoked_at_ms IS NOT NULL OR disabled_at_ms IS NOT NULL OR expires_at_ms <= sqlc.arg('at_ms')::bigint)))
  AND (NOT sqlc.arg('has_after')::boolean
    OR created_at_ms < sqlc.arg('after_ms')::bigint
    OR (created_at_ms = sqlc.arg('after_ms')::bigint AND id COLLATE "C" < sqlc.arg('after_id')::text))
ORDER BY created_at_ms DESC, id COLLATE "C" DESC
LIMIT sqlc.arg('row_limit');

-- name: CountAccessTokens :one
SELECT COUNT(*) FROM access_tokens
WHERE (sqlc.arg('principal_id')::text = '' OR principal_id = sqlc.arg('principal_id')::text)
  AND (sqlc.arg('status')::bigint = 0
    OR ((sqlc.arg('status')::bigint = 1 OR sqlc.arg('status')::bigint = 2) AND revoked_at_ms IS NULL AND disabled_at_ms IS NULL AND expires_at_ms > sqlc.arg('at_ms')::bigint
      AND (sqlc.arg('status')::bigint = 1 OR expires_at_ms <= sqlc.arg('soon_ms')::bigint))
    OR (sqlc.arg('status')::bigint = 3 AND (revoked_at_ms IS NOT NULL OR disabled_at_ms IS NOT NULL OR expires_at_ms <= sqlc.arg('at_ms')::bigint)));

-- name: RevokeAccessToken :execrows
UPDATE access_tokens SET revoked_at_ms = sqlc.arg('revoked_at_ms')::bigint
WHERE id = sqlc.arg('id') AND revoked_at_ms IS NULL;

-- name: EndRotatedAccessToken :execrows
UPDATE access_tokens
SET expires_at_ms = LEAST(expires_at_ms, sqlc.arg('ends_at_ms')::bigint), replaced_by = sqlc.arg('replaced_by')::text
WHERE id = sqlc.arg('id') AND revoked_at_ms IS NULL AND disabled_at_ms IS NULL AND replaced_by IS NULL
  AND expires_at_ms > sqlc.arg('now_ms')::bigint;

-- name: SetAccessTokenIPAllowlist :execrows
-- Defense in depth: codec.TokenListChange.Check refuses an ended row and the
-- store reads the previous list in the same transaction. These predicates
-- stay so that the write does not rely on that check: a stale previous list
-- or an ended row (revoked, disabled, replaced or expired) changes 0 rows.
UPDATE access_tokens SET ip_allowlist = sqlc.arg('ip_allowlist')
WHERE id = sqlc.arg('id') AND ip_allowlist = sqlc.arg('previous_list')
  AND revoked_at_ms IS NULL AND disabled_at_ms IS NULL AND replaced_by IS NULL
  AND expires_at_ms > sqlc.arg('at_ms')::bigint;

-- name: TouchAccessToken :exec
UPDATE access_tokens SET last_used_at_ms = sqlc.arg('at_ms')::bigint
WHERE id = sqlc.arg('id') AND (last_used_at_ms IS NULL OR last_used_at_ms <= sqlc.arg('before_ms')::bigint);
-- name: CreateCollection :execrows
-- The caller checks the fence in the same transaction. A row that exists
-- under the same key (the name in lower case) is not written.
INSERT INTO collections (id, namespace, name_key, name, created_at_ms)
VALUES ($1, $2, $3, $4, $5)
ON CONFLICT (namespace, name_key) DO NOTHING;

-- name: GetCollection :one
SELECT id, namespace, name, created_at_ms
FROM collections
WHERE namespace = $1 AND name_key = $2;

-- name: ListCollections :many
SELECT id, namespace, name, created_at_ms
FROM collections
WHERE namespace = $1
ORDER BY name_key;

-- name: CountLiveCollectionMembers :one
-- Counts the units of a collection that the inventory still holds. A unit that
-- was deleted has left the inventory, and its membership does not count.
SELECT COUNT(*)
FROM collection_members AS m
JOIN inventory AS i ON i.unit_id = m.unit_id
WHERE m.namespace = $1 AND m.collection_key = $2;

-- name: ListCollectionUnitIDs :many
-- The stable IDs of the units in one collection, ordered. The membership of a
-- unit that was deleted stays until the collection is deleted, so these units
-- are in the list too. The collection is selected by its namespace, its name
-- and its stable ID together: a collection that was deleted and created again
-- under the same name has another ID and gives nothing.
SELECT m.unit_id
FROM collection_members AS m
JOIN collections AS c ON c.namespace = m.namespace AND c.name_key = m.collection_key
WHERE c.namespace = $1 AND c.name_key = $2 AND c.id = $3
ORDER BY m.unit_id COLLATE "C";

-- name: DeleteCollectionMembers :exec
-- Removes the memberships of a collection. The caller removes them only after
-- it found no live unit, so the rows that remain belong to deleted units.
DELETE FROM collection_members
WHERE namespace = $1 AND collection_key = $2;

-- name: DeleteCollection :execrows
DELETE FROM collections
WHERE namespace = $1 AND name_key = $2;

-- name: GetGraphCollections :many
-- A deleted unit keeps its current membership until purge.
SELECT m.namespace, CAST((j.value->>'tool') AS TEXT) AS tool, m.unit_id, c.name, c.name_key
FROM jsonb_array_elements(sqlc.arg('units')::jsonb) AS j
JOIN collection_members AS m ON m.unit_id = (j.value->>'id') AND m.namespace = (j.value->>'namespace')
JOIN collections AS c ON c.namespace = m.namespace AND c.name_key = m.collection_key
WHERE EXISTS (SELECT 1 FROM inventory AS i
              WHERE i.namespace = m.namespace AND i.tool = (j.value->>'tool') AND i.unit_id = m.unit_id)
   OR EXISTS (SELECT 1 FROM inventory_deleted AS d
              WHERE d.namespace = m.namespace AND d.tool = (j.value->>'tool') AND d.unit_id = m.unit_id);

-- name: GetInventoryUnit :one
-- The inventory row of one unit: its ID. The collection is read by a join on
-- the unit ID, not from the inventory.
SELECT unit_id
FROM inventory
WHERE namespace = $1 AND tool = $2 AND name = $3;

-- name: ContextUnitExists :one
-- Whether the namespace holds the unit in its live inventory or in its deleted
-- units. A context write checks it in its own transaction, so a purge that
-- committed before the write refuses the write.
SELECT (EXISTS (SELECT 1 FROM inventory AS i WHERE i.namespace = $1 AND i.tool = $2 AND i.unit_id = $3)
    OR EXISTS (SELECT 1 FROM inventory_deleted AS d WHERE d.namespace = $1 AND d.tool = $2 AND d.unit_id = $3))::boolean AS present;

-- name: GetUnitCollection :one
-- The collection of one unit by its ID, as written.
SELECT c.name
FROM collection_members AS m
JOIN collections AS c ON c.namespace = m.namespace AND c.name_key = m.collection_key
WHERE m.unit_id = $1;

-- name: GetUnitCollectionByName :one
-- The ID and the collection of one live unit by its name, in one statement.
-- The collection is NULL when the unit is in no collection. No row means that
-- the namespace holds no live unit with the name.
SELECT i.unit_id, c.name AS collection_name
FROM inventory AS i
LEFT JOIN collection_members AS m ON m.unit_id = i.unit_id
LEFT JOIN collections AS c ON c.namespace = m.namespace AND c.name_key = m.collection_key
WHERE i.namespace = $1 AND i.tool = $2 AND i.name = $3;

-- name: UnitCollectionID :one
-- The stable ID of the collection of one unit by its ID.
SELECT c.id
FROM collection_members AS m
JOIN collections AS c ON c.namespace = m.namespace AND c.name_key = m.collection_key
WHERE m.unit_id = $1;

-- name: UpsertUnitCollection :exec
INSERT INTO collection_members (unit_id, namespace, collection_key, assigned_at_ms)
VALUES ($1, $2, $3, $4)
ON CONFLICT (unit_id) DO UPDATE SET
    namespace = excluded.namespace,
    collection_key = excluded.collection_key,
    assigned_at_ms = excluded.assigned_at_ms;

-- name: LastAccessByPrincipals :many
-- The latest use of each given principal: the last use of its access
-- tokens and of its console sessions, and its last sign-in. One row for
-- each principal with a used token, a session or a sign-in. Revoked, replaced and expired tokens and ended
-- sessions count: a use is a use.
SELECT u.principal_id, MAX(u.used_at_ms)::bigint AS last_used_at_ms
FROM (
  SELECT t.principal_id, t.last_used_at_ms AS used_at_ms
  FROM access_tokens t
  WHERE t.principal_id = ANY(sqlc.arg('principal_ids')::text[]) AND t.last_used_at_ms IS NOT NULL
  UNION ALL
  SELECT s.principal_id, s.last_seen_at_ms AS used_at_ms
  FROM sessions s
  WHERE s.principal_id = ANY(sqlc.arg('principal_ids')::text[])
  UNION ALL
  SELECT p.id AS principal_id, p.last_sign_in_at_ms AS used_at_ms
  FROM principals p
  WHERE p.id = ANY(sqlc.arg('principal_ids')::text[]) AND p.last_sign_in_at_ms IS NOT NULL
) u
GROUP BY u.principal_id;

-- name: GetAuditChainState :one
-- The audit chain state that this installation keeps: the state, when it
-- last changed, who changed it, whether a change waits for an approval,
-- whether the chain entered maintenance mode itself, whether a restore
-- replaced the log, and when the running migration started, 0 when none
-- runs. No row means the chain is on.
SELECT state, changed_at_ms, changed_by, pending, entered_maintenance, log_replaced, migrating_at_ms FROM audit_chain_state WHERE id = 1;

-- name: LockAuditChainState :one
-- Locks the row of the audit chain state until the end of the transaction.
SELECT id FROM audit_chain_state WHERE id = 1 FOR UPDATE;

-- name: SwapAuditChainState :execrows
-- Stores the audit chain state of this installation when the stored state is
-- still the old one. A row count of 0 is a state that another writer changed,
-- or a missing row.
UPDATE audit_chain_state SET state = sqlc.arg('state')::text,
    changed_at_ms = sqlc.arg('changed_at_ms')::bigint,
    changed_by = sqlc.arg('changed_by')::text,
    pending = sqlc.arg('pending')::boolean,
    entered_maintenance = sqlc.arg('entered_maintenance')::boolean,
    log_replaced = sqlc.arg('log_replaced')::boolean,
    migrating_at_ms = sqlc.arg('migrating_at_ms')::bigint
WHERE id = 1 AND state = sqlc.arg('old_state')::text
  AND changed_at_ms = sqlc.arg('old_changed_at_ms')::bigint
  AND changed_by = sqlc.arg('old_changed_by')::text
  AND pending = sqlc.arg('old_pending')::boolean
  AND entered_maintenance = sqlc.arg('old_entered_maintenance')::boolean
  AND log_replaced = sqlc.arg('old_log_replaced')::boolean
  AND migrating_at_ms = sqlc.arg('old_migrating_at_ms')::bigint;

-- name: LastAuditChainStartSequence :one
-- The sequence of the last start entry of the audit chain of a namespace,
-- or 0 when there is none. The chain check starts there.
SELECT CAST(COALESCE(MAX(sequence), 0) AS BIGINT) FROM audit_entries
WHERE namespace = $1 AND action = 'server:start-audit-chain' AND sequence >= 1;

-- name: MinAuditSequence :one
-- The lowest sequence of a namespace, or 1 when it has no entry. The chain
-- check fails a namespace with a row below 1, because the walk starts at 1.
SELECT CAST(COALESCE(MIN(sequence), 1) AS BIGINT) FROM audit_entries WHERE namespace = $1;

-- name: LockDeletedStackForHoldRelease :one
-- Verify the deletion and exclude journal debris and orphan checkpoints.
-- A built journal closes with its checkpoint. buildBeforeEnd
-- skips an empty journal. It has neither a close marker nor a checkpoint.
-- Both cases must also pass the terminal update and no-debris checks.
-- The caller decodes every writer under this lock before releasing any hold.
SELECT s.id,
       (SELECT COUNT(*) FROM change_holds AS h
        WHERE h.unit_id = s.id AND h.ended_at_ms IS NULL AND h.opened_at_ms IS NOT NULL
          AND h.namespace_id = n.id AND h.tool = d.tool) AS visible_holds
FROM stacks AS s
JOIN namespaces AS n ON n.name = s.namespace
JOIN inventory_deleted AS d ON d.unit_id = s.id AND d.namespace = s.namespace
    AND d.tool = 'pulumi' AND d.name = s.project || '/' || s.deleted_name AND d.deleted_at_ms = s.deleted_at_ms
WHERE s.id = sqlc.arg(stack_id) AND s.namespace = sqlc.arg(namespace)
  AND n.id = sqlc.arg(namespace_id) AND d.name = sqlc.arg(original_name)
  AND d.deleted_at_ms = sqlc.arg(deleted_at_ms) AND s.deleted_at_ms IS NOT NULL
  AND s.name = 'deleted:' || s.id
  AND NOT EXISTS (SELECT 1 FROM stacks AS other
                  WHERE other.namespace = s.namespace AND other.project = s.project AND other.id <> s.id
                    AND (other.name = s.deleted_name OR other.deleted_name = s.deleted_name))
  AND NOT EXISTS (SELECT 1 FROM inventory AS i
                  WHERE i.unit_id = s.id OR (i.namespace = s.namespace AND i.tool = d.tool AND i.name = d.name))
  AND NOT EXISTS (SELECT 1 FROM updates AS u WHERE u.stack_id = s.id
                  AND (u.id = '' OR u.lease_expires_at_ms <> 0 OR u.ended_at_ms <= 0
                       OR u.ended_at_ms > s.deleted_at_ms
                       OR NOT ((u.journal_version = 0 AND NOT u.journal_closed AND NOT u.journal_records_changed)
                               OR (u.journal_version IN (1, 2)
                                   AND (u.journal_closed = FALSE AND u.journal_records_changed = FALSE
                                        OR u.journal_closed = TRUE AND u.journal_records_changed IN (TRUE, FALSE))
                                   AND u.journal_closed = EXISTS (
                                       SELECT 1 FROM checkpoints AS built
                                       WHERE built.stack_id = u.stack_id AND built.update_id = u.id)))))
  AND NOT EXISTS (SELECT 1 FROM updates AS u JOIN durable_operations AS o ON o.id = u.job_operation
                  WHERE u.stack_id = s.id AND o.state = 'running')
  AND NOT EXISTS (SELECT 1 FROM jobs AS j JOIN durable_operations AS o ON o.id = j.current_operation
                  WHERE j.unit_id = s.id AND o.state = 'running')
  AND NOT EXISTS (SELECT 1 FROM update_journal AS j WHERE j.stack_id = s.id)
  AND NOT EXISTS (SELECT 1 FROM update_journal_sequences AS seq WHERE seq.stack_id = s.id)
  AND NOT EXISTS (SELECT 1 FROM update_journal_refusals AS r WHERE r.stack_id = s.id)
  AND NOT EXISTS (SELECT 1 FROM checkpoints AS c WHERE c.stack_id = s.id
                  AND NOT EXISTS (SELECT 1 FROM updates AS u WHERE u.stack_id = c.stack_id AND u.id = c.update_id
                                  AND NOT u.dry_run AND u.kind <> 'preview' AND u.version > 0))
FOR UPDATE OF s;

-- name: DeletedHoldUpdates :many
-- Include every update, including previews and unstarted or unknown writers.
SELECT u.stack_id, u.id, u.kind, u.dry_run, u.status, u.version, u.revision,
       u.lease_digest, u.lease_expires_at_ms, u.created_at_ms, u.started_at_ms, u.ended_at_ms,
       u.created_by, u.created_by_principal_id, u.restored_from, u.journal_version, u.token_id, u.job_id, u.job_operation, u.job_claim, u.job_fence, u.git_head, u.cli_version,
       u.gate_basis, u.end_reason,
       COALESCE(c.size, 0)::BIGINT AS checkpoint_bytes
FROM updates AS u
LEFT JOIN checkpoints AS c ON c.stack_id = u.stack_id AND c.update_id = u.id
WHERE u.stack_id = sqlc.arg(stack_id) AND u.id > sqlc.arg(after_id)
ORDER BY u.id LIMIT 128;

-- name: GetDeletedStack :one
-- A deleted stack of one namespace by its stable ID (ADR 47), for a restore
-- or a purge. A live stack matches no row.
SELECT project, deleted_name
FROM stacks
WHERE namespace = $1 AND id = $2 AND deleted_at_ms IS NOT NULL;

-- name: RestoreStack :execrows
-- Brings a deleted stack back under name. The unique key on (namespace,
-- project, name) refuses a name that a live stack holds.
UPDATE stacks
SET name = $1, deleted_name = NULL, deleted_at_ms = NULL, updated_at_ms = $2
WHERE namespace = $3 AND id = $4 AND deleted_at_ms IS NOT NULL;

-- name: PurgeStack :execrows
-- The final delete of a deleted stack by its stable ID (ADR 47). The
-- children go first, through the queries below.
DELETE FROM stacks
WHERE namespace = $1 AND id = $2 AND deleted_at_ms IS NOT NULL;

-- name: DeleteEventsOfStack :exec
DELETE FROM update_events
WHERE stack_id = $1;

-- name: DeleteCheckpointsOfStack :exec
DELETE FROM checkpoints
WHERE stack_id = $1;

-- name: DeleteJournalSequencesOfStack :exec
DELETE FROM update_journal_sequences
WHERE stack_id = $1;

-- name: DeleteJournalOfStack :exec
DELETE FROM update_journal
WHERE stack_id = $1;

-- name: DeleteUpdatesOfStack :exec
DELETE FROM updates
WHERE stack_id = $1;

-- name: LockDeletedWorkspaceForHoldRelease :one
-- Bind the authorized deleted entry to the original owner and deletion.
-- Require an empty history or a valid current parent and no pending write
-- other than the exact fence candidate at finalization.
SELECT sqlc.embed(w),
       (SELECT COUNT(*) FROM change_holds AS h
        WHERE h.unit_id = w.id AND h.ended_at_ms IS NULL AND h.opened_at_ms IS NOT NULL
          AND h.namespace_id = n.id AND h.tool = d.tool) AS visible_holds
FROM workspaces AS w
JOIN namespaces AS n ON n.name = w.namespace
JOIN inventory_deleted AS d ON d.unit_id = w.id AND d.namespace = w.namespace
    AND d.tool = 'opentofu' AND d.name = w.deleted_name AND d.deleted_at_ms = w.deleted_at_ms
WHERE w.id = sqlc.arg(workspace_id) AND w.namespace = sqlc.arg(namespace)
  AND n.id = sqlc.arg(namespace_id) AND d.name = sqlc.arg(original_name)
  AND d.deleted_at_ms = sqlc.arg(deleted_at_ms) AND w.deleted_at_ms IS NOT NULL
  AND w.name = 'deleted:' || w.id
  AND ((w.current_state_version_id = '' AND w.state_generation = 0
        AND NOT EXISTS (SELECT 1 FROM state_versions AS sv WHERE sv.workspace_id = w.id))
       OR (w.current_state_version_id <> '' AND w.state_generation > 0
           AND EXISTS (SELECT 1 FROM state_versions AS v WHERE v.workspace_id = w.id
                       AND v.id = w.current_state_version_id AND v.status = 'finalized')
           AND NOT EXISTS (SELECT 1 FROM state_versions AS p WHERE p.workspace_id = w.id
                           AND p.status <> 'finalized' AND NOT (p.status = 'pending'
                                AND p.id <> '' AND p.id = sqlc.arg(stage_id)))))
  AND NOT EXISTS (SELECT 1 FROM workspaces AS other
                  WHERE other.namespace = w.namespace AND other.id <> w.id
                    AND (other.name = d.name OR other.deleted_name = d.name))
  AND NOT EXISTS (SELECT 1 FROM inventory AS i
                  WHERE i.unit_id = w.id OR (i.namespace = w.namespace AND i.tool = d.tool AND i.name = d.name))
FOR UPDATE OF w;

-- name: DeletedFenceHasConsumers :one
-- Publishing a final version closes write-back jobs and can feed a follower.
-- Never treat a fence on a tombstone as a delivery to an existing consumer.
SELECT EXISTS (
    SELECT 1 FROM jobs AS j WHERE j.unit_id = sqlc.arg(unit_id) AND j.state = 'awaiting-state'
    UNION ALL
    SELECT 1 FROM triggers AS t WHERE t.source_unit_id = sqlc.arg(unit_id) AND t.kind = 'follows'
    UNION ALL
    SELECT 1 FROM follows_deliveries AS d WHERE d.source_unit_id = sqlc.arg(unit_id) AND d.outcome = 'pending'
);

-- name: GetDeletedWorkspace :one
-- A deleted workspace of one namespace by its ID (ADR 47), for a restore or
-- a purge. A live workspace matches no row.
SELECT deleted_name
FROM workspaces
WHERE namespace = $1 AND id = $2 AND deleted_at_ms IS NOT NULL;

-- name: RestoreWorkspace :execrows
-- Brings a deleted workspace back under name. The revision moves on, as
-- the delete moved it. The unique key on (namespace, name) refuses a name
-- that a live workspace holds.
UPDATE workspaces
SET name = $1, deleted_name = NULL, deleted_at_ms = NULL, revision = revision + 1, updated_at_ms = $2
WHERE namespace = $3 AND id = $4 AND deleted_at_ms IS NOT NULL;

-- name: PurgeWorkspace :execrows
-- The final delete of a deleted workspace by its ID (ADR 47). The state
-- versions and the data key go first.
DELETE FROM workspaces
WHERE namespace = $1 AND id = $2 AND deleted_at_ms IS NOT NULL;

-- name: GetDeletedInventory :one
SELECT namespace, tool, unit_id, name, deleted_at_ms, purge_after_ms
FROM inventory_deleted
WHERE namespace = $1 AND tool = $2 AND unit_id = $3;

-- name: DeleteDeletedInventory :execrows
DELETE FROM inventory_deleted
WHERE tool = $1 AND unit_id = $2;

-- name: RevokeGrantsOnTarget :execrows
-- Ends every current grant on one target, for example unit:<stable ID> when
-- the purge of a deleted unit removes it (ADR 47). The rows stay for the
-- access-review history (ADR 52, decision 10).
UPDATE grants SET revoked_at_ms = $1, revoked_by = $2
WHERE target = $3 AND revoked_at_ms IS NULL;

-- name: ExpireGrants :many
UPDATE grants
SET revoked_at_ms = expires_at_ms, revoked_by = $1
WHERE id IN (
    SELECT g.id FROM grants AS g
    WHERE g.namespace = $2 AND g.revoked_at_ms IS NULL AND g.expires_at_ms IS NOT NULL AND g.expires_at_ms <= $3
    ORDER BY g.expires_at_ms, g.id
    LIMIT $4
)
RETURNING id, subject, role, object;

-- name: InsertBlobPurge :exec
-- Records a purged unit whose blobs may still exist (ADR 47). A second
-- purge of the same unit cannot happen, but the row stays as it is.
INSERT INTO blob_purges (tool, unit_id, namespace_id, purged_at_ms)
VALUES ($1, $2, $3, $4)
ON CONFLICT (tool, unit_id) DO NOTHING;

-- name: DeleteBlobPurge :exec
DELETE FROM blob_purges WHERE tool = $1 AND unit_id = $2;

-- name: ListBlobPurges :many
-- The oldest rows first, so the sweep finishes the oldest purges first. The
-- record holds the namespace ID, so the list never joins by name.
SELECT tool, unit_id, namespace_id, purged_at_ms
FROM blob_purges
ORDER BY purged_at_ms, tool COLLATE "C", unit_id COLLATE "C"
LIMIT $1;

-- name: ListBlobPurgesAfter :many
-- The page of ListBlobPurges after the cursor (purge time, tool, unit ID).
-- The lower bound on purged_at_ms lets the index scan start at the cursor.
SELECT tool, unit_id, namespace_id, purged_at_ms
FROM blob_purges
WHERE purged_at_ms >= sqlc.arg(after_ms)
  AND (purged_at_ms > sqlc.arg(after_ms)
    OR (purged_at_ms = sqlc.arg(after_ms) AND tool COLLATE "C" > sqlc.arg(after_tool))
    OR (purged_at_ms = sqlc.arg(after_ms) AND tool = sqlc.arg(after_tool)
      AND unit_id COLLATE "C" > sqlc.arg(after_unit_id)))
ORDER BY purged_at_ms, tool COLLATE "C", unit_id COLLATE "C"
LIMIT sqlc.arg(page_limit);

-- name: CountBlobPurges :one
-- The number of blob purge records and the purge time of the oldest one. The
-- time is 0 when no record exists.
SELECT COUNT(*) AS pending, COALESCE(MIN(purged_at_ms), 0)::BIGINT AS oldest_ms
FROM blob_purges;

-- name: GetAuditSinkCursor :one
-- The highest sequence of a namespace that a log sink holds (ADR 60
-- decision 13). A sink with no row holds no entry of the namespace.
SELECT sequence FROM audit_sink_cursors
WHERE sink = $1 AND namespace = $2;

-- name: ListAuditSinkPending :many
-- Read the first undelivered entry by sequence in each scope. An absent
-- cursor starts at zero. Keep the origin fields for the same check as After.
SELECT pending.at_ms, pending.agent_run, pending.agent_session, pending.tool,
       pending.args_digest, pending.break_glass, pending.delegation_id, pending.secret_stage
FROM (SELECT name FROM namespaces UNION ALL SELECT sqlc.arg(installation)::text) AS scope
LEFT JOIN audit_sink_cursors c ON c.namespace = scope.name AND c.sink = sqlc.arg(sink)
CROSS JOIN LATERAL (
    SELECT e.at_ms, e.agent_run, e.agent_session, e.tool, e.args_digest,
           e.break_glass, e.delegation_id, e.secret_stage
    FROM audit_entries e
    WHERE e.namespace = scope.name AND e.sequence > COALESCE(c.sequence, 0)
    ORDER BY e.sequence
    LIMIT 1
) AS pending;

-- name: AdvanceAuditSinkCursor :exec
-- Moves the cursor of a sink in a namespace up to a sequence. A cursor that
-- is already at the sequence or higher stays, so two instances that ship
-- the same batch never move it back.
INSERT INTO audit_sink_cursors (sink, namespace, sequence, updated_at_ms)
VALUES ($1, $2, $3, $4)
ON CONFLICT (sink, namespace) DO UPDATE
SET sequence = EXCLUDED.sequence, updated_at_ms = EXCLUDED.updated_at_ms
WHERE EXCLUDED.sequence > audit_sink_cursors.sequence;

-- name: ClaimSinkOperation :one
-- Claims the sink operation id for a new holder: the state returns to
-- running, the attempt and the claim token grow, and the expiry is the
-- database clock plus the TTL. The caller holds the row, checked the claim
-- first, and passes the new token. It adds add_expiries to the expiries:
-- one when the claim takes over an expired claim, none for a first claim.
UPDATE durable_operations
SET state = 'running', attempt = attempt + 1, expiries = expiries + sqlc.arg('add_expiries')::bigint,
  claim_owner = sqlc.arg('owner')::text, claim_token = sqlc.arg('token')::bigint,
  claim_expires_at_ms = sqlc.arg('expires_at_ms')::bigint, updated_at_ms = sqlc.arg('now_ms')::bigint
WHERE id = sqlc.arg('id')::text
RETURNING claim_token, claim_expires_at_ms;

-- Token policy and the inactivity disable (ADR 53).

-- name: GetAccessTokenPolicy :one
SELECT max_lifetime_ms, inactivity_ms, disable_tokens, disable_accounts, disable_break_glass, updated_at_ms,
  exchange_lifetime_ms
FROM access_token_policy WHERE id = 1;

-- name: SetAccessTokenPolicy :execrows
UPDATE access_token_policy
SET max_lifetime_ms = sqlc.arg('max_lifetime_ms')::bigint, inactivity_ms = sqlc.arg('inactivity_ms')::bigint,
  disable_tokens = sqlc.arg('disable_tokens')::boolean, disable_accounts = sqlc.arg('disable_accounts')::boolean,
  disable_break_glass = sqlc.arg('disable_break_glass')::boolean, updated_at_ms = sqlc.arg('updated_at_ms')::bigint,
  exchange_lifetime_ms = sqlc.arg('exchange_lifetime_ms')::bigint
WHERE id = 1;

-- name: DatabaseNowMs :one
-- The time of the database clock in Unix milliseconds. The sweep uses it, so
-- a wrong clock on one instance cannot disable every record.
SELECT FLOOR(EXTRACT(EPOCH FROM clock_timestamp()) * 1000)::bigint AS now_ms;

-- name: DisableInactiveAccessTokens :many
-- A token of a break-glass account is always exempt from the inactivity
-- disable. A token of a temporary administrator that still works is exempt
-- too: only the fixed expiry ends it. An expired record is a tombstone, not
-- an exemption: it never keeps a token.
UPDATE access_tokens SET disabled_at_ms = sqlc.arg('at_ms')::bigint
WHERE revoked_at_ms IS NULL AND disabled_at_ms IS NULL AND expires_at_ms > sqlc.arg('at_ms')::bigint
  AND COALESCE(last_used_at_ms, created_at_ms) <= sqlc.arg('cutoff_ms')::bigint
  AND principal_id NOT IN (SELECT principal_id FROM temp_admins WHERE expires_at_ms > sqlc.arg('at_ms')::bigint)
  AND NOT EXISTS (
    SELECT 1 FROM principals p
    WHERE p.id = access_tokens.principal_id AND p.break_glass = TRUE
  )
RETURNING id, principal_id;

-- name: DisableInactivePrincipals :many
-- A person is inactive when its creation, its activity baseline, its last
-- sign-in, the creation and the last use of each of its tokens, and the
-- last use of each of its console sessions are all at or before the
-- cutoff. The session use counts by itself, so the result does not depend
-- on the maximum length of a session. A break-glass account is always
-- exempt from the inactivity disable. A temporary administrator that still
-- works is exempt too: only the fixed expiry ends it. An expired record is
-- a tombstone, not an exemption: it never keeps a principal.
UPDATE principals SET disabled_at_ms = sqlc.arg('at_ms')::bigint
WHERE kind = 'person' AND deleted_at_ms IS NULL AND disabled_at_ms IS NULL
  AND break_glass = FALSE
  AND created_at_ms <= sqlc.arg('cutoff_ms')::bigint
  AND last_active_at_ms <= sqlc.arg('cutoff_ms')::bigint
  AND COALESCE(last_sign_in_at_ms, 0) <= sqlc.arg('cutoff_ms')::bigint
  AND NOT EXISTS (
    SELECT 1 FROM access_tokens t
    WHERE t.principal_id = principals.id
      AND (t.created_at_ms > sqlc.arg('cutoff_ms')::bigint OR t.last_used_at_ms > sqlc.arg('cutoff_ms')::bigint)
  )
  AND NOT EXISTS (
    SELECT 1 FROM sessions s
    WHERE s.principal_id = principals.id AND s.last_seen_at_ms > sqlc.arg('cutoff_ms')::bigint
  )
  AND id NOT IN (SELECT principal_id FROM temp_admins WHERE expires_at_ms > sqlc.arg('at_ms')::bigint)
RETURNING id;

-- name: ListSweepSkippedBreakGlassPrincipals :many
-- The enabled break-glass persons that the inactivity disable of the same
-- parameters would disable if the exemption did not keep them. The sweep
-- writes one audit record for each of them in the transaction of its run.
-- Every condition of DisableInactivePrincipals is here, with break_glass
-- flipped, so a record names an account that the rule would have disabled.
SELECT id FROM principals
WHERE kind = 'person' AND deleted_at_ms IS NULL AND disabled_at_ms IS NULL
  AND break_glass = TRUE
  AND created_at_ms <= sqlc.arg('cutoff_ms')::bigint
  AND last_active_at_ms <= sqlc.arg('cutoff_ms')::bigint
  AND COALESCE(last_sign_in_at_ms, 0) <= sqlc.arg('cutoff_ms')::bigint
  AND NOT EXISTS (
    SELECT 1 FROM access_tokens t
    WHERE t.principal_id = principals.id
      AND (t.created_at_ms > sqlc.arg('cutoff_ms')::bigint OR t.last_used_at_ms > sqlc.arg('cutoff_ms')::bigint)
  )
  AND NOT EXISTS (
    SELECT 1 FROM sessions s
    WHERE s.principal_id = principals.id AND s.last_seen_at_ms > sqlc.arg('cutoff_ms')::bigint
  )
  AND id NOT IN (SELECT principal_id FROM temp_admins WHERE expires_at_ms > sqlc.arg('at_ms')::bigint);

-- name: EnablePrincipal :execrows
-- An enable also sets the activity baseline from the database clock, the
-- clock of the sweep, so the next sweep does not disable the principal again.
UPDATE principals SET disabled_at_ms = NULL, updated_at_ms = sqlc.arg('updated_at_ms')::bigint,
  last_active_at_ms = FLOOR(EXTRACT(EPOCH FROM clock_timestamp()) * 1000)::bigint
WHERE id = sqlc.arg('id') AND deleted_at_ms IS NULL AND disabled_at_ms IS NOT NULL;

-- name: DeleteCollectionMembersOfUnit :exec
-- Removes the membership of one unit. The purge of a unit calls it in the same
-- transaction as the purge of its rows (ADR 47, ADR 51).
DELETE FROM collection_members
WHERE unit_id = $1;

-- name: DeleteMissingCollectionMembership :exec
-- Removes the membership of one unit when its collection no longer exists. A
-- restore calls it, so a restored unit never points at a missing collection.
DELETE FROM collection_members
WHERE unit_id = $1 AND NOT EXISTS (
    SELECT 1
    FROM collections AS c
    WHERE c.namespace = collection_members.namespace AND c.name_key = collection_members.collection_key
);

-- name: GrantRefsOnTarget :many
-- The parts of the audit object of each current grant on one target, in order.
-- A deleted collection revokes each of them, so that none outlives it.
SELECT id, subject, role, object FROM grants
WHERE target = $1 AND revoked_at_ms IS NULL
ORDER BY id;

-- name: CreateSession :one
-- A session needs a person principal that exists and is not disabled. A
-- taken ID or digest inserts nothing.
-- The session stores the session generation of its principal. A
-- generation of 0 takes the stored generation in this statement. Another
-- generation must be the stored one, so a sign-in that read its generation
-- before a password write or a reset inserts nothing. The answer is the
-- generation that the session has now.
INSERT INTO sessions (id, principal_id, digest, provider, created_at_ms, last_seen_at_ms, auth_time_ms, sign_in_reason, source_ip, user_agent, generation)
SELECT sqlc.arg('id'), p.id, sqlc.arg('digest'), sqlc.arg('provider'), sqlc.arg('created_at_ms')::bigint,
  sqlc.arg('created_at_ms')::bigint, sqlc.arg('auth_time_ms')::bigint, sqlc.arg('sign_in_reason'), sqlc.arg('source_ip'), sqlc.arg('user_agent'),
  COALESCE(g.generation, 1)
FROM principals p
LEFT JOIN principal_session_generations g ON g.principal_id = p.id
WHERE p.id = sqlc.arg('principal_id') AND p.deleted_at_ms IS NULL AND p.disabled_at_ms IS NULL AND p.kind = 'person'
  AND (sqlc.arg('generation')::bigint = 0 OR COALESCE(g.generation, 1) = sqlc.arg('generation')::bigint)
ON CONFLICT DO NOTHING
RETURNING generation;

-- name: GetSessionPrincipal :one
-- The kind and the disable time of a principal that exists, so a refused
-- session insert can name its cause.
SELECT p.kind, p.disabled_at_ms, COALESCE(g.generation, 1)::bigint AS generation
FROM principals p LEFT JOIN principal_session_generations g ON g.principal_id = p.id
WHERE p.id = $1 AND p.deleted_at_ms IS NULL;

-- name: ListBreakGlassSignIns :many
-- The last sign-in of each live break-glass person of the installation that
-- signed in at least once. A sign-in of a break-glass account is its test.
SELECT id, last_sign_in_at_ms::bigint AS last_sign_in_at_ms FROM principals
WHERE break_glass
  AND kind = 'person'
  AND namespace_id IS NULL
  AND deleted_at_ms IS NULL
  AND last_sign_in_at_ms IS NOT NULL
ORDER BY id;

-- name: SetLastSignIn :exec
UPDATE principals SET last_sign_in_at_ms = GREATEST(COALESCE(last_sign_in_at_ms, 0), sqlc.arg('at_ms')::bigint)
WHERE id = sqlc.arg('id');

-- name: GetSession :one
SELECT id, principal_id, provider, created_at_ms, last_seen_at_ms, auth_time_ms, ended_at_ms, end_reason, sign_in_reason, source_ip, user_agent,
  generation
FROM sessions WHERE id = $1;

-- name: GetSessionByDigest :one
-- principal_active_at_ms is the latest activity of the owner by the account
-- rule of the inactivity disable, as in GetAccessTokenByDigest. The session
-- policy and the account part of the token policy come from the same read,
-- so a policy change applies to the next lookup on every instance.
-- The live check is num_nulls(p.deleted_at_ms) = 1, not IS NULL, so no
-- partial index of the live rows can serve this lookup by ID.
-- Only NULL reads as live: a stored -1 or 0 does not, as with IS NULL.
SELECT s.id, s.principal_id, s.digest, s.provider, s.created_at_ms, s.last_seen_at_ms, s.auth_time_ms, s.ended_at_ms,
  s.end_reason, s.sign_in_reason, s.source_ip, s.user_agent, s.generation, p.subject, p.display_name, p.kind AS principal_kind,
  p.disabled_at_ms AS principal_disabled_at_ms, p.break_glass AS principal_break_glass,
  GREATEST(p.created_at_ms, p.last_active_at_ms, COALESCE(p.last_sign_in_at_ms, 0), COALESCE((
    SELECT MAX(GREATEST(o.created_at_ms, COALESCE(o.last_used_at_ms, 0))) FROM access_tokens o WHERE o.principal_id = p.id
  ), 0), COALESCE((
    SELECT MAX(x.last_seen_at_ms) FROM sessions x WHERE x.principal_id = p.id
  ), 0))::bigint AS principal_active_at_ms,
  sp.idle_ms AS policy_idle_ms, sp.max_length_ms AS policy_max_length_ms, sp.updated_at_ms AS policy_updated_at_ms,
  sp.token_freshness_ms AS policy_token_freshness_ms,
  ap.inactivity_ms AS accounts_inactivity_ms, ap.disable_accounts AS accounts_disable,
  COALESCE(g.generation, 1)::bigint AS principal_generation
FROM sessions s
JOIN principals p ON p.id = s.principal_id
LEFT JOIN principal_session_generations g ON g.principal_id = p.id
CROSS JOIN session_policy sp
CROSS JOIN access_token_policy ap
WHERE s.digest = $1 AND num_nulls(p.deleted_at_ms) = 1 AND sp.id = 1 AND ap.id = 1;

-- name: GetSessionForShare :one
-- The redeem of the first administrator reads the session row with a share
-- lock, so a sign-out cannot end the session between the read and the commit.
-- The audit lock of the installation serializes the redeems only. It does not
-- serialize a sign-out, so this share lock is the guard against one.
SELECT id, principal_id, provider, created_at_ms, last_seen_at_ms, auth_time_ms, ended_at_ms, end_reason, sign_in_reason, source_ip, user_agent,
  generation
FROM sessions WHERE id = $1
FOR SHARE;

-- name: TouchSession :exec
-- An idle or expired session keeps its last use: seen_after_ms and
-- created_after_ms are the bounds of an active session at at_ms.
UPDATE sessions SET last_seen_at_ms = sqlc.arg('at_ms')::bigint
WHERE id = sqlc.arg('id') AND ended_at_ms IS NULL AND last_seen_at_ms <= sqlc.arg('before_ms')::bigint
  AND last_seen_at_ms > sqlc.arg('seen_after_ms')::bigint AND created_at_ms > sqlc.arg('created_after_ms')::bigint;

-- name: EndSession :execrows
UPDATE sessions SET ended_at_ms = sqlc.arg('at_ms')::bigint, end_reason = sqlc.arg('end_reason')
WHERE id = sqlc.arg('id') AND ended_at_ms IS NULL;

-- name: RenewSession :execrows
-- Gives a live session a new secret and the generation of the change of a
-- credential. The deadlines and the ID stay. An ended session, a generation
-- that is not the stored one, a generation that is not newer than the one of
-- the session, and a taken digest change nothing.
UPDATE sessions SET digest = sqlc.arg('digest'), generation = sqlc.arg('generation')::bigint
WHERE sessions.id = sqlc.arg('id') AND sessions.principal_id = sqlc.arg('principal_id')
  AND sessions.ended_at_ms IS NULL AND sessions.generation < sqlc.arg('generation')::bigint
  AND NOT EXISTS (SELECT 1 FROM sessions x WHERE x.digest = sqlc.arg('digest'))
  AND EXISTS (
    SELECT 1 FROM principals p LEFT JOIN principal_session_generations g ON g.principal_id = p.id
    WHERE p.id = sqlc.arg('principal_id') AND p.deleted_at_ms IS NULL AND p.disabled_at_ms IS NULL
      AND p.kind = 'person' AND COALESCE(g.generation, 1) = sqlc.arg('generation')::bigint
  );

-- name: CountSession :one
SELECT COUNT(*) FROM sessions WHERE id = $1;

-- name: DeleteEndedAssertion :execrows
DELETE FROM used_assertions
WHERE provider_id = sqlc.arg(provider_id) AND assertion_digest = sqlc.arg(digest) AND until_ms <= sqlc.arg(until_ms);

-- name: InsertUsedAssertion :execrows
INSERT INTO used_assertions (provider_id, assertion_digest, until_ms)
VALUES (sqlc.arg(provider_id), sqlc.arg(digest), sqlc.arg(until_ms))
ON CONFLICT DO NOTHING;

-- name: PruneUsedAssertions :execrows
DELETE FROM used_assertions WHERE until_ms <= $1;

-- name: DeleteEndedTicket :execrows
DELETE FROM used_tickets
WHERE provider_id = sqlc.arg(provider_id) AND ticket_digest = sqlc.arg(digest) AND until_ms <= sqlc.arg(until_ms);

-- name: InsertTicket :execrows
INSERT INTO used_tickets (provider_id, ticket_digest, until_ms)
VALUES (sqlc.arg(provider_id), sqlc.arg(digest), sqlc.arg(until_ms))
ON CONFLICT DO NOTHING;

-- name: PruneUsedTickets :execrows
DELETE FROM used_tickets WHERE until_ms <= $1;

-- name: GetSessionKeyRetiredAt :one
-- Reads the retirement time of one session key version, NULL while it is
-- not retired.
SELECT retired_at_ms FROM session_keys WHERE id = $1;

-- name: InsertSessionKey :execrows
-- Stores a new session key version. A taken ID writes no row.
INSERT INTO session_keys (id, wrapper_id, ciphertext, created_at_ms, seals_from_ms)
VALUES ($1, $2, $3, $4, $5)
ON CONFLICT DO NOTHING;

-- name: ListSessionKeys :many
-- Lists the session key versions that are not retired, newest first.
SELECT id, wrapper_id, ciphertext, created_at_ms, seals_from_ms, seals_until_ms
FROM session_keys
WHERE retired_at_ms IS NULL
ORDER BY created_at_ms DESC, id COLLATE "C" DESC;

-- name: RetireSessionKey :execrows
-- Retires one session key version that is not retired.
UPDATE session_keys SET retired_at_ms = sqlc.arg('retired_at_ms')::bigint
WHERE id = sqlc.arg('id') AND retired_at_ms IS NULL;

-- name: SetSessionKeySealsUntil :exec
-- Sets the end of the seal of one session key version, NULL for the newest.
UPDATE session_keys SET seals_until_ms = sqlc.narg('seals_until_ms')::bigint WHERE id = sqlc.arg('id');

-- name: GetSessionPolicy :one
SELECT idle_ms, max_length_ms, updated_at_ms, token_freshness_ms FROM session_policy WHERE id = 1;

-- name: SetSessionPolicy :execrows
UPDATE session_policy
SET idle_ms = sqlc.arg('idle_ms')::bigint, max_length_ms = sqlc.arg('max_length_ms')::bigint,
  updated_at_ms = sqlc.arg('updated_at_ms')::bigint, token_freshness_ms = sqlc.narg('token_freshness_ms')::bigint
WHERE id = 1;

-- name: CreateTempAdmin :execrows
-- Records the principal as a temporary administrator with its fixed expiry.
-- A principal holds at most one record.
INSERT INTO temp_admins (principal_id, subject, expires_at_ms, created_at_ms, created_by, reason)
VALUES ($1, $2, $3, $4, $5, $6)
ON CONFLICT DO NOTHING;

-- name: GetTempAdmin :one
SELECT principal_id, subject, expires_at_ms, created_at_ms, created_by, reason, ended_at_ms, review_opened_at_ms
FROM temp_admins WHERE principal_id = $1;

-- name: GetTempAdminBySubject :many
-- Answers the record of the live principal with the subject. A record of a
-- deleted principal never answers, so a new person with a reused subject
-- is not the old temporary administrator. Reads two rows at most, so that the
-- adapter refuses a subject of two principals.
SELECT t.principal_id, t.subject, t.expires_at_ms, t.created_at_ms, t.created_by, t.reason, t.ended_at_ms, t.review_opened_at_ms
FROM temp_admins t
JOIN principals p ON p.id = t.principal_id
WHERE p.subject = $1 AND p.deleted_at_ms IS NULL
LIMIT 2;

-- name: CountTempAdminCallers :one
-- Answers 1 when the subject is a temporary administrator that did not end,
-- and the token is a live access token of the same person. Defense in depth:
-- the authentication refuses an ended person and an ended token too, and the
-- route checks the role; the query reads all of it again in the transaction of
-- the change and does not rely on them. The role must be a grant to the person
-- itself, as the host command makes it.
SELECT COUNT(*)
FROM temp_admins t
JOIN principals p ON p.id = t.principal_id
JOIN access_tokens a ON a.principal_id = p.id
WHERE p.subject = sqlc.arg('subject')::text AND p.deleted_at_ms IS NULL AND p.disabled_at_ms IS NULL
  AND t.ended_at_ms IS NULL AND t.expires_at_ms > sqlc.arg('at_ms')::bigint
  AND a.id = sqlc.arg('token_id')::text AND a.revoked_at_ms IS NULL AND a.disabled_at_ms IS NULL
  AND a.expires_at_ms > sqlc.arg('at_ms')::bigint
  AND EXISTS (
    SELECT 1 FROM grants g
    WHERE g.subject_kind = 'principal' AND g.subject_id = p.id AND g.role = sqlc.arg('role')::text
      AND g.object_kind = 'installation' AND g.revoked_at_ms IS NULL AND g.condition IS NULL
      AND (g.expires_at_ms IS NULL OR g.expires_at_ms > sqlc.arg('at_ms')::bigint));

-- name: ListLastSiteAdministratorExpiries :many
-- The records of temporary administrators that end after now and at or before
-- until, whose person is a site administrator now, and after whose expiry no
-- other person is one. The holders of CountSiteAdministrators have the same
-- rule for who is a site administrator. A person does not count after the
-- expiry of the record when the own temporary record of the person ended or ends
-- by then, when the grant of the person ends by then or has a condition, or when
-- the person cannot sign in. @can_sign_in holds the IDs that
-- ListSiteAdministratorsWithSignIn answers, each between two line feeds. A
-- temporary administrator needs no sign-in, because the host command gives it a
-- token. The query does not read the token: a temporary administrator with a
-- revoked token still counts, and its own expiry gives a warning later.
WITH admins AS (
  SELECT p.id AS principal_id, g.expires_at_ms AS grant_ends_at_ms, g.condition IS NOT NULL AS conditional,
    strpos(@can_sign_in::text, chr(10) || p.id || chr(10)) > 0 AS can_sign_in
  FROM principals p
  JOIN grants g ON g.role = @role AND g.object_kind = 'installation' AND g.revoked_at_ms IS NULL
    AND ((g.subject_kind = 'principal' AND g.subject_id = p.id)
      OR (g.subject_kind = 'group' AND EXISTS (
        SELECT 1 FROM group_members m
        JOIN principal_groups pg ON pg.id = m.group_id
        WHERE m.group_id = g.subject_id AND m.principal_id = p.id
          AND m.removed_at_ms IS NULL AND m.state = 'active' AND pg.deleted_at_ms IS NULL)))
  WHERE p.deleted_at_ms IS NULL AND p.disabled_at_ms IS NULL AND p.namespace_id IS NULL AND p.kind = 'person'
)
SELECT t.principal_id, t.subject, t.expires_at_ms, t.created_at_ms, t.created_by, t.reason, t.ended_at_ms,
  t.review_opened_at_ms
FROM temp_admins t
WHERE t.ended_at_ms IS NULL AND t.expires_at_ms > @now_ms::bigint AND t.expires_at_ms <= @until_ms::bigint
  AND EXISTS (
    SELECT 1 FROM admins a
    WHERE a.principal_id = t.principal_id
      AND (a.grant_ends_at_ms IS NULL OR a.grant_ends_at_ms > @now_ms::bigint))
  AND NOT EXISTS (
    SELECT 1 FROM admins a
    WHERE (a.grant_ends_at_ms IS NULL OR a.grant_ends_at_ms > t.expires_at_ms)
      AND NOT a.conditional
      AND (a.can_sign_in OR EXISTS (SELECT 1 FROM temp_admins own WHERE own.principal_id = a.principal_id))
      AND NOT EXISTS (
        SELECT 1 FROM temp_admins o
        WHERE o.principal_id = a.principal_id
          AND (o.ended_at_ms IS NOT NULL OR o.expires_at_ms <= t.expires_at_ms)))
ORDER BY t.expires_at_ms, t.principal_id;

-- name: ListTempAdmins :many
SELECT principal_id, subject, expires_at_ms, created_at_ms, created_by, reason, ended_at_ms, review_opened_at_ms
FROM temp_admins ORDER BY expires_at_ms, principal_id;

-- name: ListTempAdminsAwaitingReview :many
-- Answers the records that ended and whose review is not marked as opened.
-- The table stays small (one row for each recovery), so the query has no
-- index: a scan costs less than the upkeep of a partial index.
SELECT principal_id, subject, expires_at_ms, created_at_ms, created_by, reason, ended_at_ms, review_opened_at_ms
FROM temp_admins
WHERE ended_at_ms IS NOT NULL AND review_opened_at_ms IS NULL
ORDER BY expires_at_ms, principal_id;

-- name: MarkTempAdminReviewOpened :execrows
-- Marks the review of an ended record as opened. A record with a mark keeps
-- its first mark, and a record that did not end gets none.
UPDATE temp_admins SET review_opened_at_ms = sqlc.arg('review_opened_at_ms')::bigint
WHERE principal_id = sqlc.arg('principal_id') AND ended_at_ms IS NOT NULL AND review_opened_at_ms IS NULL;

-- name: CreateFirstHostToken :execrows
-- Inserts the first token of a temporary administrator that the host
-- command just made. It inserts nothing unless the principal is a live,
-- enabled person of the installation with no token of any status, made in
-- the window before the time of the token and not after it, and a record
-- names the principal that works past the time and the expiry of the token.
-- The live check is num_nulls(p.deleted_at_ms) = 1, not IS NULL, so no
-- partial index of the live rows can serve this lookup by ID.
-- Only NULL reads as live: a stored -1 or 0 does not, as with IS NULL.
INSERT INTO access_tokens (id, principal_id, name, kind, digest, created_at_ms, expires_at_ms, created_by, maker_id)
SELECT sqlc.arg('id'), p.id, sqlc.arg('name'), sqlc.arg('kind'), sqlc.arg('digest'),
  sqlc.arg('created_at_ms')::bigint, sqlc.arg('expires_at_ms')::bigint, sqlc.arg('created_by'), sqlc.arg('maker_id')
FROM principals p
JOIN temp_admins t ON t.principal_id = p.id
WHERE p.id = sqlc.arg('principal_id') AND num_nulls(p.deleted_at_ms) = 1 AND p.disabled_at_ms IS NULL
  AND p.kind = 'person' AND p.namespace_id IS NULL
  AND p.created_at_ms <= sqlc.arg('created_at_ms')::bigint
  AND p.created_at_ms >= sqlc.arg('created_at_ms')::bigint - sqlc.arg('window_ms')::bigint
  AND t.expires_at_ms > sqlc.arg('created_at_ms')::bigint
  AND t.expires_at_ms >= sqlc.arg('expires_at_ms')::bigint
  AND NOT EXISTS (SELECT 1 FROM access_tokens a WHERE a.principal_id = p.id)
ON CONFLICT DO NOTHING;

-- name: DeleteTempAdmin :execrows
DELETE FROM temp_admins WHERE principal_id = $1;

-- name: RevokeTempAdminTokens :execrows
-- Ends every live token of the principal at the expiry of its temporary
-- administrator record, whatever its name. Tokens that already ended stay
-- as they are.
UPDATE access_tokens SET revoked_at_ms = $1
WHERE principal_id = $2 AND revoked_at_ms IS NULL AND disabled_at_ms IS NULL
  AND expires_at_ms > $3;

-- name: EndTempAdmin :execrows
-- Marks the record of the principal as ended at the expiry. A record that
-- already ended stays as it is, so a repeated expiry changes nothing.
UPDATE temp_admins SET ended_at_ms = $1
WHERE principal_id = $2 AND ended_at_ms IS NULL;

-- name: DisablePrincipal :execrows
-- Disables the principal. A principal that is disabled or ended stays as it
-- is. The write only narrows access. An enabled break-glass account stays
-- enabled while no other enabled break-glass account exists. The condition
-- alone does not stop two writes at the same time: under READ COMMITTED each
-- statement sees the other account as enabled, and both succeed. The caller
-- must hold the advisory lock of the server audit scope
-- (LockServerAuditScope) first. The lock serializes the writes, and the
-- statement of the second one reads the commit of the first.
UPDATE principals SET disabled_at_ms = sqlc.arg('disabled_at_ms')::bigint,
  updated_at_ms = sqlc.arg('disabled_at_ms')::bigint
WHERE principals.id = sqlc.arg('id') AND principals.deleted_at_ms IS NULL AND principals.disabled_at_ms IS NULL
  AND (NOT principals.break_glass OR EXISTS (
    SELECT 1 FROM principals o
    WHERE o.id <> principals.id AND o.break_glass AND o.kind = 'person' AND o.namespace_id IS NOT DISTINCT FROM principals.namespace_id
      AND o.deleted_at_ms IS NULL AND o.disabled_at_ms IS NULL
  ));

-- name: DisablePrincipalForExpiry :execrows
-- Disables the principal at the expiry of its temporary administrator
-- record. A principal that is already disabled stays as it is. An enabled
-- break-glass account stays enabled while no other enabled break-glass person
-- exists in its scope (its namespace, or the installation when the namespace is
-- empty), as in DisablePrincipal. The condition alone does not stop two writes
-- at the same time: the caller holds the advisory lock of the server audit
-- scope (LockServerAuditScope) first, which serializes them.
UPDATE principals SET disabled_at_ms = sqlc.arg('disabled_at_ms')::bigint,
  updated_at_ms = sqlc.arg('disabled_at_ms')::bigint
WHERE principals.id = sqlc.arg('id') AND principals.deleted_at_ms IS NULL AND principals.disabled_at_ms IS NULL
  AND (NOT principals.break_glass OR EXISTS (
    SELECT 1 FROM principals o
    WHERE o.id <> principals.id AND o.break_glass AND o.kind = 'person' AND o.namespace_id IS NOT DISTINCT FROM principals.namespace_id
      AND o.deleted_at_ms IS NULL AND o.disabled_at_ms IS NULL
  ));

-- name: InsertBreakGlassReview :execrows
-- Inserts the review of a new use. The unique index on (use_kind, use_ref)
-- keeps one review for each use and the primary key keeps one for each ID,
-- so a repeated open stores no second review.
INSERT INTO break_glass_reviews (
  id, use_kind, use_ref, use_scope, use_object, use_subject, use_people, use_reason, use_at_ms, use_until_ms,
  state, created_at_ms, due_at_ms, calendar, calendar_from_namespace, calendar_from_group, step, next_notice_at_ms,
  verdict_reviewer, verdict_note, verdict_auth, verdict_auth_at_ms, verdict_reviewed_at_ms, verdict_act_as, version
) VALUES (
  $1, $2, $3, $4, $5, $6, $7, $8, $9, $10, $11, $12, $13, $14, $15, $16, $17, $18, $19, $20, $21, $22, $23,
  $24, $25
) ON CONFLICT DO NOTHING;

-- name: GetBreakGlassReview :one
SELECT id, use_kind, use_ref, use_scope, use_object, use_subject, use_people, use_reason, use_at_ms, use_until_ms,
  state, created_at_ms, due_at_ms, calendar, calendar_from_namespace, calendar_from_group, step, next_notice_at_ms,
  verdict_reviewer, verdict_note, verdict_auth, verdict_auth_at_ms, verdict_reviewed_at_ms, verdict_act_as, version
FROM break_glass_reviews WHERE id = $1;

-- name: GetBreakGlassReviewByUse :one
-- The review of the kind and the reference of a use, for an open that runs
-- again after a crash. The unique index makes at most one row match.
SELECT id, use_kind, use_ref, use_scope, use_object, use_subject, use_people, use_reason, use_at_ms, use_until_ms,
  state, created_at_ms, due_at_ms, calendar, calendar_from_namespace, calendar_from_group, step, next_notice_at_ms,
  verdict_reviewer, verdict_note, verdict_auth, verdict_auth_at_ms, verdict_reviewed_at_ms, verdict_act_as, version
FROM break_glass_reviews WHERE use_kind = $1 AND use_ref = $2;

-- name: UpdateBreakGlassReviewVerdict :execrows
-- Stores the verdict of a review and clears the next notice. It changes no
-- row when the stored version is not the one that the caller read.
UPDATE break_glass_reviews
SET state = sqlc.arg('state'), verdict_reviewer = sqlc.arg('verdict_reviewer'),
  verdict_note = sqlc.arg('verdict_note'), verdict_auth = sqlc.arg('verdict_auth'),
  verdict_auth_at_ms = sqlc.arg('verdict_auth_at_ms'),
  verdict_reviewed_at_ms = sqlc.arg('verdict_reviewed_at_ms'), verdict_act_as = sqlc.arg('verdict_act_as'),
  next_notice_at_ms = 0, version = sqlc.arg('version')
WHERE id = sqlc.arg('id') AND version = sqlc.arg('prev_version');

-- name: UpdateBreakGlassReviewStep :execrows
-- Stores the notice step of a review. It changes no row when the stored
-- version is not the one that the caller read.
UPDATE break_glass_reviews
SET step = sqlc.arg('step'), next_notice_at_ms = sqlc.arg('next_notice_at_ms'), version = sqlc.arg('version')
WHERE id = sqlc.arg('id') AND version = sqlc.arg('prev_version');

-- name: DueBreakGlassReviews :many
-- The pending reviews with a notice due at or before now, oldest first.
SELECT id, use_kind, use_ref, use_scope, use_object, use_subject, use_people, use_reason, use_at_ms, use_until_ms,
  state, created_at_ms, due_at_ms, calendar, calendar_from_namespace, calendar_from_group, step, next_notice_at_ms,
  verdict_reviewer, verdict_note, verdict_auth, verdict_auth_at_ms, verdict_reviewed_at_ms, verdict_act_as, version
FROM break_glass_reviews
WHERE state = 'pending' AND next_notice_at_ms <> 0 AND next_notice_at_ms <= sqlc.arg('now_ms')::bigint
ORDER BY next_notice_at_ms, id
LIMIT sqlc.arg('max_rows')::bigint;

-- name: InsertOIDCProvider :exec
-- The first start with a provider ID records its issuer. A later start
-- keeps the record.
INSERT INTO oidc_providers (provider_id, issuer, created_at_ms) VALUES ($1, $2, $3)
ON CONFLICT (provider_id) DO NOTHING;

-- name: GetOIDCProviderIssuer :one
SELECT issuer FROM oidc_providers WHERE provider_id = $1;

-- name: ListProviderReachPrincipals :many
-- The principals with the prefix "<provider ID>:" that hold a grant of their
-- own. A disabled principal counts, because a person can enable it again.
SELECT p.id FROM principals p
WHERE starts_with(p.subject, sqlc.arg('prefix')) AND p.deleted_at_ms IS NULL
  AND EXISTS (SELECT 1 FROM grants g
    WHERE g.subject_kind = 'principal' AND g.subject_id = p.id AND g.revoked_at_ms IS NULL)
ORDER BY p.id;

-- name: ListProviderReachGroups :many
-- The groups that give a principal of the provider its reach: each group with
-- a membership of such a principal, also a suspended one, and each group that
-- a mapping of the provider fills.
SELECT pg.id FROM principal_groups pg
WHERE pg.deleted_at_ms IS NULL
  AND (EXISTS (SELECT 1 FROM group_mappings gm WHERE gm.group_id = pg.id AND gm.source_id = sqlc.arg('provider_id'))
    OR EXISTS (SELECT 1 FROM group_members m JOIN principals p ON p.id = m.principal_id
      WHERE m.group_id = pg.id AND m.removed_at_ms IS NULL AND p.deleted_at_ms IS NULL
        AND starts_with(p.subject, sqlc.arg('prefix'))))
ORDER BY pg.id;

-- name: CountProviderMemberships :one
-- Counts the memberships that sign-ins through the provider gave and that did not
-- end, also the suspended ones. A rebind keeps them.
SELECT COUNT(*) FROM group_members m JOIN principals p ON p.id = m.principal_id
WHERE m.source = 'ldap' AND m.source_id = sqlc.arg('provider_id') AND m.removed_at_ms IS NULL AND p.deleted_at_ms IS NULL;

-- name: LockOIDCProviderIssuer :one
-- The read of a rebind. The row lock makes two rebinds run one after the other.
SELECT issuer FROM oidc_providers WHERE provider_id = $1 FOR UPDATE;

-- name: SetOIDCProviderIssuer :exec
-- A rebind replaces the record of an LDAP provider, or writes a lost one.
INSERT INTO oidc_providers (provider_id, issuer, created_at_ms) VALUES ($1, $2, $3)
ON CONFLICT (provider_id) DO UPDATE SET issuer = excluded.issuer;

-- name: CancelAgentPendingProbes :exec
UPDATE agent_probes SET state = 'canceled'
WHERE state = 'pending' AND document_hash <> '';

-- name: CancelAgentProbe :execrows
UPDATE agent_probes SET state = 'canceled'
WHERE probe_id = $1 AND state = 'pending';

-- name: CreateAgentSecretItem :execrows
INSERT INTO agent_secret_items (ref, name, ciphertext, created_at_ms, changed_at_ms, last_used_at_ms)
VALUES ($1, $2, $3, $4, $5, 0);

-- name: DeleteAgentConnectionCurrent :execrows
DELETE FROM agent_connection_current
WHERE ref = 'cur-1';

-- name: DeleteAgentConnectionPending :execrows
DELETE FROM agent_connection_pending
WHERE probe_id = $1;

-- name: DeleteAgentConnectionPendingAll :execrows
DELETE FROM agent_connection_pending;

-- name: DeleteAgentEgressAllowlistHosts :exec
DELETE FROM agent_egress_allowlist_hosts;

-- name: DeleteAgentEgressAllowlistRules :exec
DELETE FROM agent_egress_allowlist_rules;

-- name: DeleteAgentSecretItem :execrows
DELETE FROM agent_secret_items
WHERE ref = $1;

-- name: DeleteAgentSecretRefs :exec
DELETE FROM agent_secret_refs
WHERE ref = $1;

-- name: DeleteAgentSecretRefsAll :exec
DELETE FROM agent_secret_refs;

-- name: GetAgentConnectionCurrent :one
SELECT document, version
FROM agent_connection_current
WHERE ref = 'cur-1';

-- name: GetAgentConnectionPending :one
SELECT document, version
FROM agent_connection_pending
WHERE probe_id = $1;

-- name: GetAgentHMACKey :many
SELECT ref, ciphertext FROM agent_hmac_key LIMIT 2;

-- name: GetAgentProbe :one
SELECT probe_id, started_at_ms, document_hash, state FROM agent_probes
WHERE probe_id = $1;

-- name: GetAgentSecretItem :one
SELECT ref, name, created_at_ms, changed_at_ms, last_used_at_ms
FROM agent_secret_items
WHERE ref = $1;

-- name: GetAgentSecretItemCiphertext :one
SELECT ciphertext
FROM agent_secret_items
WHERE ref = $1;

-- name: HasAgentProbeUsage :one
SELECT EXISTS (SELECT 1 FROM agent_probe_usage WHERE probe_id = $1);

-- name: InsertAgentEgressAllowlistHost :exec
INSERT INTO agent_egress_allowlist_hosts (id, host)
VALUES ($1, $2);

-- name: InsertAgentEgressAllowlistRule :exec
INSERT INTO agent_egress_allowlist_rules (id, cidr, port, http)
VALUES ($1, $2, $3, $4);

-- name: InsertAgentHMACKey :execrows
INSERT INTO agent_hmac_key (ref, ciphertext)
VALUES ('agent-hmac-key', $1)
ON CONFLICT (ref) DO NOTHING;

-- name: InsertAgentProbe :execrows
INSERT INTO agent_probes (probe_id, started_at_ms, document_hash, state)
VALUES ($1, $2, $3, 'pending')
ON CONFLICT (probe_id) DO NOTHING;

-- name: InsertAgentProbeUsage :exec
INSERT INTO agent_probe_usage (
    probe_id, check_name, attempt, origin, model, provider_request_id,
    input_tokens, output_tokens, cache_read_tokens, cache_write_tokens, recorded_at_ms
) VALUES ($1, $2, $3, 'probe', $4, $5, $6, $7, $8, $9, $10)
ON CONFLICT (probe_id, check_name, attempt) DO NOTHING;

-- name: InsertAgentSecretRef :exec
INSERT INTO agent_secret_refs (ref, secret)
VALUES ($1, $2);

-- name: ListAgentConnectionPending :many
SELECT probe_id, document, version
FROM agent_connection_pending
ORDER BY created_at_ms, probe_id;

-- name: ListAgentEgressAllowlistHosts :many
SELECT host
FROM agent_egress_allowlist_hosts
ORDER BY id;

-- name: ListAgentEgressAllowlistRules :many
SELECT cidr, port, http
FROM agent_egress_allowlist_rules
ORDER BY id;

-- name: ListAgentPendingProbes :many
SELECT probe_id FROM agent_probes
WHERE state = 'pending' AND document_hash <> '';

-- name: ListAgentProbeStarts :many
SELECT started_at_ms FROM agent_probes
WHERE started_at_ms > $1 ORDER BY started_at_ms DESC LIMIT 6;

-- name: ListAgentSecretItems :many
SELECT ref, name, created_at_ms, changed_at_ms, last_used_at_ms
FROM agent_secret_items
ORDER BY created_at_ms DESC, ref;

-- name: PutAgentConnectionCurrent :exec
-- The current document keeps its creation time when it is replaced.
INSERT INTO agent_connection_current (ref, document, version, created_at_ms, changed_at_ms)
VALUES ('cur-1', $1, $2, $3, $4)
ON CONFLICT (ref) DO UPDATE SET
    document = excluded.document,
    version = excluded.version,
    changed_at_ms = excluded.changed_at_ms;

-- name: PutAgentConnectionPending :exec
INSERT INTO agent_connection_pending (probe_id, document, version, created_at_ms)
VALUES ($1, $2, $3, $4)
ON CONFLICT (probe_id) DO UPDATE SET
    document = excluded.document,
    version = excluded.version,
    created_at_ms = excluded.created_at_ms;

-- name: ReplaceAgentSecretItem :one
-- The new change time is after the old one, also when two writes share one
-- millisecond.
UPDATE agent_secret_items
SET ciphertext = sqlc.arg('ciphertext'),
    changed_at_ms = GREATEST(sqlc.arg('changed_at_ms')::bigint, changed_at_ms + 1)
WHERE ref = sqlc.arg('ref')
RETURNING ref, name, created_at_ms, changed_at_ms, last_used_at_ms;

-- name: SetAgentEgressAllowlist :exec
INSERT INTO agent_egress_allowlist (id, updated_at_ms)
VALUES (1, $1)
ON CONFLICT (id) DO UPDATE SET
    updated_at_ms = excluded.updated_at_ms;

-- name: CreateInstallationSecretKey :execrows
-- The first seal in an installation scope stores its key. A concurrent
-- first seal keeps the stored key.
INSERT INTO installation_secret_keys (scope_id, wrapper_id, ciphertext, created_at_ms)
VALUES ($1, $2, $3, $4)
ON CONFLICT DO NOTHING;

-- name: GetInstallationSecretKey :one
SELECT scope_id, wrapper_id, ciphertext, created_at_ms
FROM installation_secret_keys
WHERE scope_id = $1;

-- name: ListInstallationWrapperIDs :many
SELECT DISTINCT wrapper_id
FROM installation_secret_keys
ORDER BY wrapper_id;

-- name: CreateSignInProvider :execrows
INSERT INTO sign_in_providers (
    provider_id, issuer, display_name, client_id, client_secret, scopes, auto_create, enabled,
    created_at_ms, updated_at_ms, version, mode, authorization_url, token_url, userinfo_url, name_claim,
    username_claim, email_claim, cas_server_url, cas_subject_attribute,
    header_preset, header_name, header_issuer, header_audience, header_key_url, header_signer_arn,
    header_client_id, header_trusted_proxies, directory_url, directory_settings
) VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10, $11, $12, $13, $14, $15, $16, $17, $18, $19, $20,
    $21, $22, $23, $24, $25, $26, $27, $28, $29, $30)
ON CONFLICT DO NOTHING;

-- name: GetSignInProvider :one
SELECT provider_id, issuer, display_name, client_id, client_secret, scopes, auto_create, enabled,
    created_at_ms, updated_at_ms, version, mode, authorization_url, token_url, userinfo_url, name_claim,
    username_claim, email_claim, cas_server_url, cas_subject_attribute,
    header_preset, header_name, header_issuer, header_audience, header_key_url, header_signer_arn,
    header_client_id, header_trusted_proxies, directory_url, directory_settings
FROM sign_in_providers
WHERE provider_id = $1;

-- name: ListSignInProviders :many
SELECT provider_id, issuer, display_name, client_id, client_secret, scopes, auto_create, enabled,
    created_at_ms, updated_at_ms, version, mode, authorization_url, token_url, userinfo_url, name_claim,
    username_claim, email_claim, cas_server_url, cas_subject_attribute,
    header_preset, header_name, header_issuer, header_audience, header_key_url, header_signer_arn,
    header_client_id, header_trusted_proxies, directory_url, directory_settings
FROM sign_in_providers
ORDER BY provider_id COLLATE "C";

-- name: UpdateSignInProvider :execrows
-- The update applies only to the version that the change read. The mode
-- never changes. A rebind alone changes the directory URL.
UPDATE sign_in_providers
SET issuer = sqlc.arg('issuer'), display_name = sqlc.arg('display_name'), client_id = sqlc.arg('client_id'),
    client_secret = sqlc.arg('client_secret'), scopes = sqlc.arg('scopes'),
    auto_create = sqlc.arg('auto_create'), enabled = sqlc.arg('enabled'),
    authorization_url = sqlc.arg('authorization_url'), token_url = sqlc.arg('token_url'),
    userinfo_url = sqlc.arg('userinfo_url'), name_claim = sqlc.arg('name_claim'),
    username_claim = sqlc.arg('username_claim'), email_claim = sqlc.arg('email_claim'),
    cas_server_url = sqlc.arg('cas_server_url'), cas_subject_attribute = sqlc.arg('cas_subject_attribute'),
    header_preset = sqlc.arg('header_preset'), header_name = sqlc.arg('header_name'),
    header_issuer = sqlc.arg('header_issuer'), header_audience = sqlc.arg('header_audience'),
    header_key_url = sqlc.arg('header_key_url'), header_signer_arn = sqlc.arg('header_signer_arn'),
    header_client_id = sqlc.arg('header_client_id'), header_trusted_proxies = sqlc.arg('header_trusted_proxies'),
    directory_settings = sqlc.arg('directory_settings'),
    updated_at_ms = sqlc.arg('updated_at_ms'), version = sqlc.arg('version')
WHERE provider_id = sqlc.arg('provider_id') AND version = sqlc.arg('version') - 1;

-- name: DisableSignInProvider :execrows
-- Disables the provider. The update applies only to the version that the
-- change read, and changes nothing but the flag, the update time and the
-- version. The write only narrows access.
UPDATE sign_in_providers
SET enabled = FALSE, updated_at_ms = sqlc.arg('updated_at_ms'), version = sqlc.arg('version') + 1
WHERE provider_id = sqlc.arg('provider_id') AND version = sqlc.arg('version');

-- name: GetOtherDirectoryProvider :one
-- The other stored provider that has the directory URL.
SELECT provider_id FROM sign_in_providers
WHERE directory_url = sqlc.arg('directory_url') AND provider_id <> sqlc.arg('provider_id')
ORDER BY provider_id LIMIT 1;

-- name: GetOtherDirectoryRecord :one
-- Another provider ID that has a record of the directory, no stored provider and
-- at least one principal: a provider of the configuration. binding is the record
-- with no subject attribute, and prefix is the record up to that attribute. An ID
-- with no principal does not count, because no person can get two accounts.
SELECT r.provider_id FROM oidc_providers r
WHERE (r.issuer = sqlc.arg('binding') OR starts_with(r.issuer, sqlc.arg('prefix')))
  AND r.provider_id <> sqlc.arg('provider_id')
  AND NOT EXISTS (SELECT 1 FROM sign_in_providers s WHERE s.provider_id = r.provider_id)
  AND EXISTS (SELECT 1 FROM principals p WHERE starts_with(p.subject, r.provider_id || ':'))
ORDER BY r.provider_id LIMIT 1;

-- name: RebindSignInProvider :execrows
-- Gives the stored LDAP provider the directory URL of a rebind. A provider of
-- another mode does not change. The new version refuses each change that read the
-- old URL.
UPDATE sign_in_providers
SET directory_url = sqlc.arg('directory_url'), updated_at_ms = sqlc.arg('updated_at_ms'), version = version + 1
WHERE provider_id = sqlc.arg('provider_id') AND mode = 'ldap';

-- name: CountSignInProvider :one
SELECT COUNT(*) FROM sign_in_providers WHERE provider_id = $1;

-- name: GetSignInProviderState :one
-- Reads the state of a stored provider and its record, with a shared lock on
-- the provider, in the transaction that inserts a session of it. A disable and a
-- rebind wait for that transaction, and their session end then sees the new
-- session. The record is empty when it is lost.
SELECT p.enabled, p.version, COALESCE(r.issuer, '') AS binding
FROM sign_in_providers p LEFT JOIN oidc_providers r ON r.provider_id = p.provider_id
WHERE p.provider_id = $1 FOR SHARE OF p;

-- name: DeleteSignInProvider :execrows
DELETE FROM sign_in_providers WHERE provider_id = $1;

-- name: EndSessionsWithSubjectPrefix :execrows
-- Ends every active session of a principal whose subject starts with the
-- prefix "<provider ID>:". The compare is exact, as in
-- CountPrincipalsWithSubjectPrefix.
UPDATE sessions SET ended_at_ms = sqlc.arg('at_ms')::bigint, end_reason = sqlc.arg('end_reason')
WHERE ended_at_ms IS NULL
  AND principal_id IN (SELECT id FROM principals WHERE starts_with(subject, sqlc.arg('prefix')));

-- name: CountPrincipalsWithSubjectPrefix :one
-- The prefix is "<provider ID>:". The compare is exact, with no pattern
-- and no case folding. Deleted principals count too.
SELECT COUNT(*) FROM principals WHERE starts_with(subject, sqlc.arg('prefix'));

-- name: CountProviderPrincipals :one
-- Counts the principals with the prefix "<provider ID>:" by where they came
-- from. The compare is exact, and deleted principals count, as in
-- CountPrincipalsWithSubjectPrefix.
SELECT COUNT(*) AS total,
  COALESCE(SUM(CASE WHEN source = 'ldap' THEN 1 ELSE 0 END), 0)::bigint AS directory,
  COALESCE(SUM(CASE WHEN source NOT IN ('ldap', 'local') THEN 1 ELSE 0 END), 0)::bigint AS other,
  COALESCE(SUM(CASE WHEN source <> 'local' OR last_sign_in_at_ms IS NOT NULL THEN 1 ELSE 0 END), 0)::bigint AS signed_in
FROM principals WHERE starts_with(subject, sqlc.arg('prefix'));

-- Durable operations. Every time comes from the database clock, read with
-- clock_timestamp() when the statement runs, so neither the clock of an
-- instance nor the start of a long transaction moves a decision.

-- name: InsertDurableOperation :one
-- Creates a pending operation that can run at once. It inserts nothing when
-- the start key names an operation, and then returns no row.
INSERT INTO durable_operations (
  id, start_key, kind, input, version, state, attempt, expiries, living_expiries, deadline_releases, failures, last_error, claim_owner, claim_token, claim_expires_at_ms,
  cancel_requested, cancel_requested_at_ms, not_before_ms, created_at_ms, updated_at_ms, required_labels, avoid_owners, avoid_until_ms
)
SELECT sqlc.arg('id')::text, sqlc.arg('start_key')::text, sqlc.arg('kind')::text, sqlc.arg('input')::bytea,
  sqlc.arg('version')::bigint, 'pending', 0, 0, 0, 0, 0, '', NULL, 0, NULL, FALSE, 0, c.now_ms, c.now_ms, c.now_ms,
  sqlc.arg('required_labels')::text, '[]', 0
FROM (SELECT FLOOR(EXTRACT(EPOCH FROM clock_timestamp()) * 1000)::bigint AS now_ms) c
ON CONFLICT (start_key) DO NOTHING
RETURNING id, start_key, kind, input, version, state, attempt, expiries, living_expiries, deadline_releases, failures, last_error, claim_owner, claim_token, claim_expires_at_ms,
  cancel_requested, cancel_requested_at_ms, not_before_ms, created_at_ms, updated_at_ms, required_labels, avoid_owners, avoid_until_ms;

-- name: GetDurableOperation :one
SELECT id, start_key, kind, input, version, state, attempt, expiries, living_expiries, deadline_releases, failures, last_error, claim_owner, claim_token, claim_expires_at_ms,
  cancel_requested, cancel_requested_at_ms, not_before_ms, created_at_ms, updated_at_ms, required_labels, avoid_owners, avoid_until_ms
FROM durable_operations WHERE id = $1;

-- name: GetDurableOperationByKey :one
SELECT id, start_key, kind, input, version, state, attempt, expiries, living_expiries, deadline_releases, failures, last_error, claim_owner, claim_token, claim_expires_at_ms,
  cancel_requested, cancel_requested_at_ms, not_before_ms, created_at_ms, updated_at_ms, required_labels, avoid_owners, avoid_until_ms
FROM durable_operations WHERE start_key = $1;

-- name: CountClaimableDurableOperations :one
-- Use the filters of ClaimDurableOperation without taking row locks. The
-- count stops at max_count rows, so a long queue does not make it slow. The
-- index durable_operations_open_kind finds the open operations of the kinds.
WITH c AS MATERIALIZED (
  SELECT FLOOR(EXTRACT(EPOCH FROM clock_timestamp()) * 1000)::bigint AS now_ms
)
SELECT COUNT(*) FROM (
  SELECT 1 FROM durable_operations o, c
  WHERE o.kind = ANY(sqlc.arg('kinds')::text[])
    AND o.state IN ('pending', 'running')
    AND o.version <= (sqlc.arg('max_versions')::bigint[])[array_position(sqlc.arg('kinds')::text[], o.kind)] AND (
    (o.state = 'pending' AND o.not_before_ms <= c.now_ms)
    OR (o.state = 'running' AND o.claim_expires_at_ms <= c.now_ms
      AND (NOT o.cancel_requested OR sqlc.arg('take_canceled')::boolean))
  )
    AND o.required_labels::jsonb <@ sqlc.arg('labels')::jsonb
    AND NOT (o.avoid_until_ms > c.now_ms AND o.avoid_owners::jsonb @> to_jsonb(sqlc.arg('owner')::text))
  LIMIT sqlc.arg('max_count')::bigint
) AS m;

-- name: CountRunnableDurableOperations :one
-- The count of operations of one kind that can run now: pending or running.
-- An approval of an audit chain change reads it in the transaction of its
-- own start, while it holds the advisory lock of the server audit scope, so
-- a second approval waits for the first and refuses.
SELECT COUNT(*) FROM durable_operations WHERE kind = $1 AND state IN ('pending', 'running');

-- name: LockDurableOperation :one
-- Holds the row of one operation until the transaction ends, so the checks
-- and the write of a holder see one state.
SELECT id, start_key, kind, input, version, state, attempt, expiries, living_expiries, deadline_releases, failures, last_error, claim_owner, claim_token, claim_expires_at_ms,
  cancel_requested, cancel_requested_at_ms, not_before_ms, created_at_ms, updated_at_ms, required_labels, avoid_owners, avoid_until_ms
FROM durable_operations WHERE id = $1
FOR UPDATE;

-- name: ListDurableOperations :many
-- An empty kind or state list matches every operation. A limit of 0 means
-- no limit.
SELECT id, start_key, kind, input, version, state, attempt, expiries, living_expiries, deadline_releases, failures, last_error, claim_owner, claim_token, claim_expires_at_ms,
  cancel_requested, cancel_requested_at_ms, not_before_ms, created_at_ms, updated_at_ms, required_labels, avoid_owners, avoid_until_ms
FROM durable_operations
WHERE (sqlc.arg('kind')::text = '' OR kind = sqlc.arg('kind')::text)
  AND (cardinality(sqlc.arg('states')::text[]) = 0 OR state = ANY(sqlc.arg('states')::text[]))
ORDER BY created_at_ms, id
LIMIT NULLIF(sqlc.arg('max_rows')::bigint, 0);

-- name: ListDurableSteps :many
SELECT operation_id, name, seq, result, done_at_ms
FROM durable_steps
WHERE operation_id = ANY(sqlc.arg('ids')::text[])
ORDER BY operation_id, seq;

-- name: EndExpiredCanceledDurableOperations :exec
-- Ends canceled each running operation of the kinds whose claim expired
-- after a cancel request. kinds and max_versions are pairs: a claim takes an
-- operation of a kind only up to its version limit. A row that another claim
-- holds is skipped.
WITH c AS MATERIALIZED (
  SELECT FLOOR(EXTRACT(EPOCH FROM clock_timestamp()) * 1000)::bigint AS now_ms
), ended AS (
  SELECT o.id FROM durable_operations o, c
  WHERE o.kind = ANY(sqlc.arg('kinds')::text[])
    AND o.version <= (sqlc.arg('max_versions')::bigint[])[array_position(sqlc.arg('kinds')::text[], o.kind)] AND o.state = 'running' AND o.cancel_requested
    AND o.claim_expires_at_ms <= c.now_ms
  FOR UPDATE OF o SKIP LOCKED
)
UPDATE durable_operations o
SET state = 'canceled', claim_owner = NULL, claim_expires_at_ms = NULL, updated_at_ms = c.now_ms
FROM c, ended
WHERE o.id = ended.id;

-- name: ClaimDurableOperation :one
-- Claims the oldest operation of the kinds, up to the version limit of its
-- kind, that can run now: a pending one
-- whose not_before_ms passed, or a running one whose claim expired without a
-- cancel request, unless take_canceled is true. A row that another claim holds is skipped, so of several
-- concurrent claims of one operation at most one gets it. The expiry is the
-- database clock plus the lease. A claim that takes over an expired claim
-- counts one more expiry, unless the owner of the expired claim wrote a
-- heartbeat after the expiry: that instance lived through a gap, and the claim
-- counts one more living expiry instead. The statement keeps the owner and the expiry of each claim that it counts, for
-- DeleteRefutedDurableExpiries. A row with no owner always counts. The labels
-- of the claim, one JSON object, must hold each required label of the
-- operation with the same value: jsonb containment of two objects of strings
-- is that subset match. An owner in avoid_owners does not get the operation
-- before avoid_until_ms.
WITH c AS MATERIALIZED (
  SELECT FLOOR(EXTRACT(EPOCH FROM clock_timestamp()) * 1000)::bigint AS now_ms
), pick AS (
  SELECT o.id, o.claim_token, COALESCE(o.claim_owner, '') AS claim_owner,
    COALESCE(o.claim_expires_at_ms, 0) AS claim_expires_at_ms,
    o.state = 'running' AS expired
  FROM durable_operations o, c
  WHERE o.kind = ANY(sqlc.arg('kinds')::text[])
    AND o.version <= (sqlc.arg('max_versions')::bigint[])[array_position(sqlc.arg('kinds')::text[], o.kind)] AND (
    (o.state = 'pending' AND o.not_before_ms <= c.now_ms)
    OR (o.state = 'running' AND o.claim_expires_at_ms <= c.now_ms
      AND (NOT o.cancel_requested OR sqlc.arg('take_canceled')::boolean))
  )
    AND o.required_labels::jsonb <@ sqlc.arg('labels')::jsonb
    AND NOT (o.avoid_until_ms > c.now_ms AND o.avoid_owners::jsonb @> to_jsonb(sqlc.arg('owner')::text))
  ORDER BY o.created_at_ms, o.id
  LIMIT 1
  FOR UPDATE OF o SKIP LOCKED
), judged AS (
  SELECT pick.*, EXISTS (
    SELECT 1 FROM durable_heartbeats h WHERE h.owner = pick.claim_owner AND h.at_ms > pick.claim_expires_at_ms
  ) AS lived
  FROM pick
), counted AS (
  INSERT INTO durable_expiries (operation_id, claim_token, owner, expired_at_ms)
  SELECT j.id, j.claim_token, j.claim_owner, j.claim_expires_at_ms FROM judged j WHERE j.expired AND NOT j.lived
)
UPDATE durable_operations o
SET state = 'running', attempt = o.attempt + 1, claim_token = o.claim_token + 1,
  expiries = o.expiries + CASE WHEN judged.expired AND NOT judged.lived THEN 1 ELSE 0 END,
  living_expiries = o.living_expiries + CASE WHEN judged.expired AND judged.lived THEN 1 ELSE 0 END,
  claim_owner = sqlc.arg('owner')::text, claim_expires_at_ms = c.now_ms + sqlc.arg('lease_ms')::bigint,
  updated_at_ms = c.now_ms
FROM c, judged
WHERE o.id = judged.id
RETURNING o.id, o.start_key, o.kind, o.input, o.version, o.state, o.attempt, o.expiries, o.living_expiries, o.deadline_releases, o.failures, o.last_error, o.claim_owner, o.claim_token,
  o.claim_expires_at_ms, o.cancel_requested, o.cancel_requested_at_ms, o.not_before_ms, o.created_at_ms, o.updated_at_ms,
  o.required_labels, o.avoid_owners, o.avoid_until_ms;

-- name: ClaimStartedDurableOperation :one
-- Claims the pending operation id that the transaction started, for the
-- starter: the claim of a durable.StartClaim. The expiry is the database
-- clock plus the lease.
WITH c AS MATERIALIZED (
  SELECT FLOOR(EXTRACT(EPOCH FROM clock_timestamp()) * 1000)::bigint AS now_ms
)
UPDATE durable_operations o
SET state = 'running', attempt = o.attempt + 1, claim_token = o.claim_token + 1,
  claim_owner = sqlc.arg('owner')::text, claim_expires_at_ms = c.now_ms + sqlc.arg('lease_ms')::bigint,
  updated_at_ms = c.now_ms
FROM c
WHERE o.id = sqlc.arg('id')::text AND o.state = 'pending'
RETURNING o.id, o.start_key, o.kind, o.input, o.version, o.state, o.attempt, o.expiries, o.living_expiries, o.deadline_releases, o.failures, o.last_error, o.claim_owner, o.claim_token,
  o.claim_expires_at_ms, o.cancel_requested, o.cancel_requested_at_ms, o.not_before_ms, o.created_at_ms, o.updated_at_ms,
  o.required_labels, o.avoid_owners, o.avoid_until_ms;

-- name: ExtendDurableClaim :exec
-- Moves the expiry. It leaves the count of deadline releases in a row as it
-- is: a renewal whose reply came too late shows nothing about the holder.
UPDATE durable_operations
SET claim_expires_at_ms = sqlc.arg('expires_at_ms')::bigint, updated_at_ms = sqlc.arg('now_ms')::bigint
WHERE id = sqlc.arg('id')::text;

-- name: LastDurableStepAt :one
-- Returns the time of the last recorded step of an operation, or 0.
SELECT CAST(COALESCE(MAX(done_at_ms), 0) AS bigint) AS done_at_ms FROM durable_steps WHERE operation_id = $1;

-- name: DeleteRefutedDurableExpiries :many
-- Deletes the counted expiries of one operation whose owner wrote a heartbeat
-- after the expiry: that instance lived through a gap.
DELETE FROM durable_expiries e USING durable_heartbeats h
WHERE e.operation_id = sqlc.arg('operation_id')::text AND h.owner = e.owner AND h.at_ms > e.expired_at_ms
RETURNING e.expired_at_ms;

-- name: TakeBackDurableExpiries :exec
-- Takes the deleted expiries from the count of the operation, and adds those
-- after its last step to its living expiries.
UPDATE durable_operations
SET expiries = expiries - sqlc.arg('refuted')::bigint,
  living_expiries = living_expiries + sqlc.arg('living')::bigint, updated_at_ms = sqlc.arg('now_ms')::bigint
WHERE id = sqlc.arg('id')::text;

-- name: DeleteDurableSteps :exec
-- Removes the steps of an operation that runs again.
DELETE FROM durable_steps WHERE operation_id = $1;

-- name: DeleteDurableExpiries :exec
-- Removes the counted expiries of an operation that runs again: its count
-- starts at 0, so no later check must take one of them from it.
DELETE FROM durable_expiries WHERE operation_id = $1;

-- name: DurableStepExists :one
SELECT EXISTS (SELECT 1 FROM durable_steps WHERE operation_id = $1 AND name = $2) AS done;

-- name: InsertDurableStep :exec
-- The caller holds the row of the operation, so the next seq is safe.
INSERT INTO durable_steps (operation_id, name, seq, result, done_at_ms)
SELECT sqlc.arg('operation_id')::text, sqlc.arg('name')::text, COALESCE(MAX(seq), 0) + 1,
  sqlc.arg('result')::bytea, sqlc.arg('now_ms')::bigint
FROM durable_steps WHERE operation_id = sqlc.arg('operation_id')::text;

-- name: TouchDurableOperationStep :exec
-- Follows a recorded step: the step ended, so its living expiries end too. The
-- record of a failure ends no step: from it on, the count stays, so that a
-- reader sees why the operation ended.
UPDATE durable_operations SET updated_at_ms = sqlc.arg('now_ms')::bigint, living_expiries = CASE WHEN EXISTS (
    SELECT 1 FROM durable_steps WHERE operation_id = sqlc.arg('id')::text AND name = sqlc.arg('failed_step')::text
  ) THEN living_expiries ELSE 0 END
WHERE id = sqlc.arg('id')::text;

-- name: EndDurableClaim :exec
-- Ends the claim of an operation with its next state, adds add_failures to
-- its failures, and sets its deadline releases in a row to deadline_releases
-- and the owners that must leave the next claim to another owner.
-- The claim token stays, so the next claim gets a larger one.
UPDATE durable_operations
SET state = sqlc.arg('state')::text, last_error = sqlc.arg('last_error')::text,
  failures = failures + sqlc.arg('add_failures')::bigint,
  deadline_releases = sqlc.arg('deadline_releases')::bigint,
  not_before_ms = sqlc.arg('not_before_ms')::bigint, claim_owner = NULL, claim_expires_at_ms = NULL,
  avoid_owners = sqlc.arg('avoid_owners')::text, avoid_until_ms = sqlc.arg('avoid_until_ms')::bigint,
  updated_at_ms = sqlc.arg('now_ms')::bigint
WHERE id = sqlc.arg('id')::text;

-- name: RestartDurableOperation :exec
-- Makes a succeeded operation pending again. The attempt and the claim token
-- stay, so the next claim gets a larger token. The refusals of the run before do
-- not count for the next run, so each owner can claim it.
UPDATE durable_operations
SET state = 'pending', avoid_owners = '[]', avoid_until_ms = 0, expiries = 0, living_expiries = 0, deadline_releases = 0,
  failures = 0, last_error = '',
  claim_owner = NULL, claim_expires_at_ms = NULL, cancel_requested = FALSE, cancel_requested_at_ms = 0,
  not_before_ms = sqlc.arg('now_ms')::bigint, updated_at_ms = sqlc.arg('now_ms')::bigint
WHERE id = sqlc.arg('id')::text AND state = 'succeeded';

-- name: CancelDurableOperation :exec
UPDATE durable_operations
SET state = sqlc.arg('state')::text, cancel_requested = sqlc.arg('cancel_requested')::boolean,
  cancel_requested_at_ms = sqlc.arg('cancel_requested_at_ms')::bigint,
  updated_at_ms = sqlc.arg('now_ms')::bigint
WHERE id = sqlc.arg('id')::text;

-- Sign-in failure budget. Every time comes from DatabaseNowMs, the clock of
-- the store, read in the same transaction as the write.

-- name: AddSignInFailure :one
-- Adds one miss of source in the current window of length_ms, in one atomic
-- write, and answers the count of that window after the add with the time of
-- the add and the end of the window. Every time comes from the clock of the
-- store, read once in the statement, so the clock of an instance never moves
-- the window. Concurrent adds each count once.
WITH now_ms AS (
    SELECT FLOOR(EXTRACT(EPOCH FROM clock_timestamp()) * 1000)::bigint AS now
)
INSERT INTO sign_in_failures (source, window_end_ms, count)
SELECT sqlc.arg('source')::text, (now / sqlc.arg('length_ms')::bigint + 1) * sqlc.arg('length_ms')::bigint, 1
FROM now_ms
ON CONFLICT (source, window_end_ms) DO UPDATE SET count = sign_in_failures.count + 1
RETURNING window_end_ms, count, (SELECT now FROM now_ms) AS now_ms;

-- name: PruneSignInFailures :execrows
-- Deletes every window that ended age_ms or longer ago on the clock of the
-- store, read in the statement.
DELETE FROM sign_in_failures
WHERE window_end_ms <= (
    FLOOR(EXTRACT(EPOCH FROM clock_timestamp()) * 1000)::bigint - sqlc.arg('age_ms')::bigint
);

-- name: PruneSignInFailuresAt :execrows
-- Deletes every window that ended at or before threshold_ms. The caller
-- passes the threshold instead of the clock of the store, so a test can pin
-- the prune at the boundary of a window.
DELETE FROM sign_in_failures
WHERE window_end_ms <= sqlc.arg('threshold_ms')::bigint;

-- Durable schedules. Every time comes from the database clock, read with
-- clock_timestamp() when the statement runs, so neither the clock of an
-- instance nor the start of a long transaction moves a decision.

-- name: GetDurableSchedule :one
SELECT name, interval_ms, next_run_at_ms, last_claimed_at_ms FROM durable_schedules WHERE name = $1;

-- name: LockDurableSchedule :one
-- Reads the schedule and locks its row until the end of the transaction, so
-- the interval that an ensure compares is the interval that it replaces. The
-- lock also orders the ensure of a binary that does not take the lock of the
-- audit scope @server.
SELECT name, interval_ms, next_run_at_ms, last_claimed_at_ms FROM durable_schedules WHERE name = $1
FOR UPDATE;

-- name: InsertDurableSchedule :execrows
INSERT INTO durable_schedules (name, interval_ms, next_run_at_ms, last_claimed_at_ms)
VALUES (sqlc.arg('name')::text, sqlc.arg('interval_ms')::bigint, sqlc.arg('now_ms')::bigint, NULL)
ON CONFLICT (name) DO NOTHING;

-- name: SetDurableScheduleInterval :exec
-- Sets the interval, and moves the next run to now plus the interval when
-- that is earlier.
UPDATE durable_schedules
SET interval_ms = sqlc.arg('interval_ms')::bigint,
  next_run_at_ms = LEAST(next_run_at_ms, sqlc.arg('now_ms')::bigint + sqlc.arg('interval_ms')::bigint)
WHERE name = sqlc.arg('name')::text;

-- name: ClaimDurableScheduleTick :execrows
-- The conditional update that claims a due tick: it changes the row only
-- when next_run_at_ms is the value that the claim read and is due at now.
UPDATE durable_schedules
SET next_run_at_ms = sqlc.arg('now_ms')::bigint + interval_ms,
  last_claimed_at_ms = sqlc.arg('now_ms')::bigint
WHERE name = sqlc.arg('name')::text AND next_run_at_ms = sqlc.arg('due_at_ms')::bigint
  AND next_run_at_ms <= sqlc.arg('now_ms')::bigint;

-- Durable heartbeats. Every time comes from the database clock, read in the
-- transaction of the write.

-- name: UpsertDurableHeartbeat :exec
INSERT INTO durable_heartbeats (owner, at_ms, lease_ms)
VALUES (sqlc.arg('owner')::text, sqlc.arg('now_ms')::bigint, sqlc.arg('lease_ms')::bigint)
ON CONFLICT (owner) DO UPDATE SET at_ms = excluded.at_ms, lease_ms = excluded.lease_ms;

-- name: DeleteStaleDurableHeartbeats :exec
DELETE FROM durable_heartbeats WHERE at_ms < sqlc.arg('threshold_ms')::bigint;

-- name: GetLatestDurableHeartbeat :one
SELECT owner, at_ms, lease_ms FROM durable_heartbeats
ORDER BY at_ms + 2 * lease_ms DESC, at_ms DESC, owner DESC LIMIT 1;

-- name: GetNamespaceID :one
-- The stable ID of the namespace that has the name now.
SELECT id
FROM namespaces
WHERE name = $1;

-- name: LockChangeOrderCreates :exec
-- Takes a lock for the rest of the transaction, so two creates of change
-- orders in one namespace count the open change orders one after the other.
-- The fence holds the row of the namespace FOR SHARE, so a row lock FOR
-- UPDATE here could deadlock two creates.
SELECT pg_advisory_xact_lock(
  hashtextextended('change-order-creates:' || current_schema() || ':' || sqlc.arg(namespace)::text, 0));

-- name: CountOpenChangeOrders :one
-- The count of the change orders of the namespace that are not terminal.
SELECT count(*) FROM change_orders
WHERE namespace_id = sqlc.arg('namespace_id') AND state NOT IN ('applied', 'closed', 'expired');

-- name: CountOpenChangeOrdersOfUnit :one
-- The count of the change orders that are not terminal and whose current
-- revision holds the unit.
SELECT count(*) FROM change_order_units AS u
JOIN change_orders AS o ON o.id = u.change_order_id AND o.revision = u.revision
WHERE u.unit_id = sqlc.arg('unit_id') AND o.state NOT IN ('applied', 'closed', 'expired');

-- name: GetChangeOrder :one
-- One change order with the name of its namespace. A row of a namespace
-- that no longer exists is not found.
SELECT o.id, n.name AS namespace_name, o.title, o.description, o.creator_id, o.creator_subject, o.creator_kind,
       o.state, o.version, o.revision, o.closed_by_id, o.closed_by_subject, o.closed_by_kind, o.close_reason,
       o.closed_at_ms, o.created_at_ms, o.updated_at_ms
FROM change_orders AS o
JOIN namespaces AS n ON n.id = o.namespace_id
WHERE o.id = sqlc.arg('id');

-- name: GetChangeOrderUnitOfNamespace :many
-- The inventory rows of the unit ID in the namespace, each with a flag
-- that the unit is deleted.
SELECT i.tool, i.name,
       EXISTS (SELECT 1 FROM inventory_deleted AS d WHERE d.tool = i.tool AND d.unit_id = i.unit_id) AS deleted
FROM inventory AS i
WHERE i.namespace = sqlc.arg('namespace') AND i.unit_id = sqlc.arg('unit_id');

-- name: InsertChangeOrder :exec
INSERT INTO change_orders (
    id, namespace_id, title, description, creator_id, creator_subject, creator_kind, state, version, revision,
    created_at_ms, updated_at_ms
) VALUES (
    sqlc.arg('id'), sqlc.arg('namespace_id'), sqlc.arg('title'), sqlc.arg('description'), sqlc.arg('creator_id'),
    sqlc.arg('creator_subject'), sqlc.arg('creator_kind'), sqlc.arg('state'), sqlc.arg('version'),
    sqlc.arg('revision'), sqlc.arg('created_at_ms'), sqlc.arg('updated_at_ms')
);

-- name: InsertChangeOrderUnit :exec
INSERT INTO change_order_units (change_order_id, revision, unit_id, tool, name, position)
VALUES (sqlc.arg('change_order_id'), sqlc.arg('revision'), sqlc.arg('unit_id'), sqlc.arg('tool'), sqlc.arg('name'),
        sqlc.arg('position'));

-- name: ListChangeOrderUnits :many
SELECT unit_id, tool, name
FROM change_order_units
WHERE change_order_id = sqlc.arg('change_order_id') AND revision = sqlc.arg('revision')
ORDER BY position;

-- name: ListChangeOrders :many
-- One page of the change orders of the namespace, after the cursor. An
-- empty states value keeps each state; else it holds the states as
-- '|planning|closed|'.
SELECT o.id, n.name AS namespace_name, o.title, o.description, o.creator_id, o.creator_subject, o.creator_kind,
       o.state, o.version, o.revision, o.closed_by_id, o.closed_by_subject, o.closed_by_kind, o.close_reason,
       o.closed_at_ms, o.created_at_ms, o.updated_at_ms
FROM change_orders AS o
JOIN namespaces AS n ON n.id = o.namespace_id
WHERE o.namespace_id = sqlc.arg('namespace_id')
  AND (sqlc.arg('states')::text = '' OR strpos(sqlc.arg('states')::text, '|' || o.state || '|') > 0)
  AND (sqlc.arg('author')::text = '' OR o.creator_id = sqlc.arg('author'))
  AND (sqlc.arg('unit_id')::text = '' OR EXISTS (
      SELECT 1 FROM change_order_units AS u
      WHERE u.change_order_id = o.id AND u.revision = o.revision AND u.unit_id = sqlc.arg('unit_id')))
  AND (o.created_at_ms > sqlc.arg('after_ms') OR (o.created_at_ms = sqlc.arg('after_ms') AND o.id COLLATE "C" > sqlc.arg('after_id')::text))
ORDER BY o.created_at_ms, o.id COLLATE "C"
LIMIT sqlc.arg('page_limit')::bigint;

-- name: UpdateChangeOrderEnd :execrows
-- Writes the end of a change order when its version is the version that
-- the transaction read.
UPDATE change_orders
SET state = sqlc.arg('state'), version = sqlc.arg('new_version'), closed_by_id = sqlc.arg('closed_by_id'),
    closed_by_subject = sqlc.arg('closed_by_subject'), closed_by_kind = sqlc.arg('closed_by_kind'),
    close_reason = sqlc.arg('close_reason'), closed_at_ms = sqlc.arg('closed_at_ms'),
    updated_at_ms = sqlc.arg('updated_at_ms')
WHERE id = sqlc.arg('id') AND version = sqlc.arg('old_version');

-- name: GetCollectionNameByID :one
SELECT name
FROM collections
WHERE namespace = $1 AND id = $2;

-- name: ListObjectContext :many
-- The entries of one object, both sources, API first. The caller checks the
-- fence of the namespace in the same transaction for a write.
SELECT tool, source, fields, warning, item_id, item_seq, updated_at_ms, updated_by
FROM object_context
WHERE namespace_id = $1 AND object_kind = $2 AND object_id = $3 AND resource_key = $4
ORDER BY source;

-- name: ListObjectContextBatch :many
-- The input position keeps duplicates and the order of the references.
SELECT CAST((j.value->>'idx') AS BIGINT) AS ref_index,
       o.tool, o.source, o.fields, o.warning, o.item_id, o.item_seq, o.updated_at_ms, o.updated_by
FROM jsonb_array_elements(sqlc.arg('objects')::jsonb) AS j
JOIN namespaces AS n ON n.name = (j.value->>'namespace')
LEFT JOIN collections AS c ON (j.value->>'kind') = 'collection'
    AND c.namespace = n.name AND c.name_key = (j.value->>'nameKey')
JOIN object_context AS o ON o.namespace_id = n.id AND o.object_kind = (j.value->>'kind')
    AND o.object_id = CASE WHEN (j.value->>'kind') = 'collection' THEN c.id ELSE (j.value->>'id') END
    AND o.resource_key = ''
ORDER BY ref_index, o.source;

-- name: UpsertObjectContext :exec
-- Writes one entry. The deleted mark of a resource and its order stay as
-- they are on a conflict.
INSERT INTO object_context (
    namespace_id, object_kind, object_id, tool, resource_key, source, fields, warning,
    item_id, item_seq, resource_deleted_at_ms, marks_seq, updated_at_ms, updated_by
)
VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10, NULL, 0, $11, $12)
ON CONFLICT (namespace_id, object_kind, object_id, resource_key, source) DO UPDATE
SET tool = excluded.tool,
    fields = excluded.fields,
    warning = excluded.warning,
    item_id = excluded.item_id,
    item_seq = excluded.item_seq,
    updated_at_ms = excluded.updated_at_ms,
    updated_by = excluded.updated_by;

-- name: DeleteObjectContext :execrows
-- Deletes one entry. The owner rows of the entry go with it.
DELETE FROM object_context
WHERE namespace_id = $1 AND object_kind = $2 AND object_id = $3 AND resource_key = $4 AND source = $5;

-- name: DeleteObjectOwners :exec
DELETE FROM object_context_owners
WHERE namespace_id = $1 AND object_kind = $2 AND object_id = $3 AND resource_key = $4 AND source = $5;

-- name: InsertObjectOwner :exec
INSERT INTO object_context_owners (namespace_id, owner, object_kind, object_id, resource_key, source)
VALUES ($1, $2, $3, $4, $5, $6)
ON CONFLICT DO NOTHING;

-- name: GetUnitOutputSeq :one
-- The order of the state item that the output entries of a unit come from.
SELECT item_seq
FROM object_context
WHERE namespace_id = $1 AND object_kind = 'unit' AND object_id = $2 AND resource_key = '' AND source = 'output';

-- name: DeleteUnitOutputContext :exec
-- Deletes the output entries of a unit and of its resources.
DELETE FROM object_context
WHERE namespace_id = $1 AND object_kind IN ('unit', 'resource') AND object_id = $2 AND source = 'output';

-- name: DeleteUnitContext :exec
-- Deletes the entries of a unit and of its resources, both sources.
DELETE FROM object_context
WHERE namespace_id = $1 AND object_kind IN ('unit', 'resource') AND object_id = $2;

-- name: PageObjectContextByOwner :many
-- One page of the entries that name an owner, read from the owner index and
-- joined by the primary key of the entries.
SELECT c.object_kind, c.object_id, c.tool, c.resource_key, c.source, c.fields, c.warning, c.item_id,
       c.item_seq, c.updated_at_ms, c.updated_by
FROM object_context_owners o
JOIN object_context c
    ON c.namespace_id = o.namespace_id AND c.object_kind = o.object_kind AND c.object_id = o.object_id
   AND c.resource_key = o.resource_key AND c.source = o.source
WHERE o.namespace_id = sqlc.arg(namespace_id) AND o.owner = sqlc.arg(owner)
  AND (o.object_kind, o.object_id, o.resource_key, o.source) > (sqlc.arg(after_kind), sqlc.arg(after_id), sqlc.arg(after_key), sqlc.arg(after_source))
ORDER BY o.object_kind, o.object_id, o.resource_key, o.source
LIMIT sqlc.arg(page_limit);

-- name: InsertImport :exec
-- A new import in the namespace with the stable ID namespace_id.
INSERT INTO imports (
    namespace_id, id, kind, address, selection, credential, profile, profile_path, options,
    state, reason, created_by, created_at_ms, plan, ended_at_ms
) VALUES (
    sqlc.arg(namespace_id), sqlc.arg(id), sqlc.arg(kind), sqlc.arg(address), sqlc.arg(selection),
    sqlc.arg(credential), sqlc.arg(profile), sqlc.arg(profile_path), sqlc.arg(options),
    sqlc.arg(state), sqlc.arg(reason), sqlc.arg(created_by), sqlc.arg(created_at_ms), sqlc.arg(plan),
    sqlc.arg(ended_at_ms)
);

-- name: GetImport :one
SELECT namespace_id, id, kind, address, selection, credential, profile, profile_path, options,
       state, reason, created_by, created_at_ms, plan, ended_at_ms
FROM imports
WHERE namespace_id = sqlc.arg(namespace_id) AND id = sqlc.arg(id);

-- name: ListImports :many
-- The imports of a namespace, oldest first.
SELECT namespace_id, id, kind, address, selection, credential, profile, profile_path, options,
       state, reason, created_by, created_at_ms, plan, ended_at_ms
FROM imports
WHERE namespace_id = sqlc.arg(namespace_id)
ORDER BY created_at_ms, id;

-- name: CountPurgedImport :one
SELECT COUNT(*)
FROM imports_purged
WHERE namespace_id = sqlc.arg(namespace_id) AND id = sqlc.arg(id);

-- name: SetImportState :execrows
-- Moves an import out of the state from_state. It changes no row when the
-- import is in another state.
UPDATE imports
SET state = sqlc.arg(state), reason = sqlc.arg(reason), ended_at_ms = sqlc.arg(ended_at_ms)
WHERE namespace_id = sqlc.arg(namespace_id) AND id = sqlc.arg(id) AND state = sqlc.arg(from_state);

-- name: SetImportPlan :exec
UPDATE imports
SET plan = sqlc.arg(plan)
WHERE namespace_id = sqlc.arg(namespace_id) AND id = sqlc.arg(id);

-- name: DeleteImport :exec
DELETE FROM imports
WHERE namespace_id = sqlc.arg(namespace_id) AND id = sqlc.arg(id);

-- name: InsertPurgedImport :exec
INSERT INTO imports_purged (namespace_id, id, purged_at_ms)
VALUES (sqlc.arg(namespace_id), sqlc.arg(id), sqlc.arg(purged_at_ms));

-- name: DeleteImportUnits :exec
DELETE FROM import_units
WHERE namespace_id = sqlc.arg(namespace_id) AND import_id = sqlc.arg(import_id);

-- name: InsertImportUnit :exec
INSERT INTO import_units (
    namespace_id, import_id, id, position, source_tool, source_name, target_name, target_tool,
    target_unit_id, state, error_code, versions, committed, bytes, encryption, findings
) VALUES (
    sqlc.arg(namespace_id), sqlc.arg(import_id), sqlc.arg(id), sqlc.arg(position), sqlc.arg(source_tool),
    sqlc.arg(source_name), sqlc.arg(target_name), sqlc.arg(target_tool), sqlc.arg(target_unit_id),
    sqlc.arg(state), sqlc.arg(error_code), sqlc.arg(versions), sqlc.arg(committed), sqlc.arg(bytes),
    sqlc.arg(encryption), sqlc.arg(findings)
);

-- name: ListImportUnits :many
-- The units of an import in the order of the plan.
SELECT namespace_id, import_id, id, position, source_tool, source_name, target_name, target_tool,
       target_unit_id, state, error_code, versions, committed, bytes, encryption, findings
FROM import_units
WHERE namespace_id = sqlc.arg(namespace_id) AND import_id = sqlc.arg(import_id)
ORDER BY position;

-- name: GetImportUnit :one
SELECT namespace_id, import_id, id, position, source_tool, source_name, target_name, target_tool,
       target_unit_id, state, error_code, versions, committed, bytes, encryption, findings
FROM import_units
WHERE namespace_id = sqlc.arg(namespace_id) AND import_id = sqlc.arg(import_id) AND id = sqlc.arg(id);

-- name: SetImportUnitState :execrows
-- Moves an import unit out of the state from_state. It changes no row when
-- the unit is in another state or does not exist.
UPDATE import_units
SET state = sqlc.arg(state), error_code = sqlc.arg(error_code)
WHERE namespace_id = sqlc.arg(namespace_id) AND import_id = sqlc.arg(import_id) AND id = sqlc.arg(id)
  AND state = sqlc.arg(from_state);

-- name: SetImportUnitCounts :execrows
UPDATE import_units
SET versions = sqlc.arg(versions), committed = sqlc.arg(committed)
WHERE namespace_id = sqlc.arg(namespace_id) AND import_id = sqlc.arg(import_id) AND id = sqlc.arg(id);

-- name: SetImportUnitTarget :execrows
-- Records the target unit of an import unit. The Tool adapters call it in the
-- transaction that creates the target.
UPDATE import_units
SET target_tool = sqlc.arg(target_tool), target_unit_id = sqlc.arg(target_unit_id)
WHERE namespace_id = sqlc.arg(namespace_id) AND import_id = sqlc.arg(import_id) AND id = sqlc.arg(id);

-- name: InsertImportLedger :exec
-- One committed source version. The Tool adapters call it in the transaction
-- of the history item.
INSERT INTO import_ledger (
    namespace_id, import_id, import_unit_id, version, source_sha256, stored_sha256, item_tool,
    item_unit_id, item_kind, item_id, committed_at_ms
) VALUES (
    sqlc.arg(namespace_id), sqlc.arg(import_id), sqlc.arg(import_unit_id), sqlc.arg(version),
    sqlc.arg(source_sha256), sqlc.arg(stored_sha256), sqlc.arg(item_tool), sqlc.arg(item_unit_id),
    sqlc.arg(item_kind), sqlc.arg(item_id), sqlc.arg(committed_at_ms)
);

-- name: CountImportLedger :one
-- The number of committed versions of an import. An import that has one
-- cannot plan again.
SELECT COUNT(*) FROM import_ledger
WHERE namespace_id = sqlc.arg(namespace_id) AND import_id = sqlc.arg(import_id);

-- name: InsertImportUploadCommit :execrows
-- The commit row of one upload version, in one statement: the namespace must
-- hold the failover version of the caller, the import must not have
-- ended, and the attempt must have started no more than deadline_ms before
-- the clock of the database, and no more than skew_ms ahead of it. The time of
-- the row is the clock of the database. It inserts no row when a check fails, and the primary key
-- refuses a second row for the version.
INSERT INTO import_upload_commits (namespace_id, import_id, unit_dir, sequence, facts, committed_at_ms)
SELECT n.id, i.id, sqlc.arg(unit_dir)::text, sqlc.arg(sequence)::bigint, sqlc.arg(facts)::text, (extract(epoch FROM clock_timestamp()) * 1000)::bigint
FROM namespaces n
JOIN imports i ON i.namespace_id = n.id
WHERE n.name = sqlc.arg(namespace) AND n.failover_version = sqlc.arg(failover_version)
  AND i.id = sqlc.arg(import_id) AND i.state NOT IN ('released', 'canceled')
  AND sqlc.arg(started_at_ms)::bigint + sqlc.arg(deadline_ms)::bigint >= (extract(epoch FROM clock_timestamp()) * 1000)::bigint
  AND sqlc.arg(started_at_ms)::bigint <= (extract(epoch FROM clock_timestamp()) * 1000)::bigint + sqlc.arg(skew_ms)::bigint;

-- name: ListImportUploadCommits :many
-- The commit rows of one unit directory of an import, in the order of the
-- sequences.
SELECT namespace_id, import_id, unit_dir, sequence, facts, committed_at_ms
FROM import_upload_commits
WHERE namespace_id = sqlc.arg(namespace_id) AND import_id = sqlc.arg(import_id)
  AND unit_dir = sqlc.arg(unit_dir)
ORDER BY sequence;

-- name: DeleteImportUploadCommits :exec
DELETE FROM import_upload_commits
WHERE namespace_id = sqlc.arg(namespace_id) AND import_id = sqlc.arg(import_id);

-- name: ListImportLedger :many
-- The ledger rows of an import unit, oldest first.
SELECT namespace_id, import_id, import_unit_id, version, source_sha256, stored_sha256, item_tool,
       item_unit_id, item_kind, item_id, committed_at_ms
FROM import_ledger
WHERE namespace_id = sqlc.arg(namespace_id) AND import_id = sqlc.arg(import_id)
  AND import_unit_id = sqlc.arg(import_unit_id)
ORDER BY committed_at_ms, version;

-- name: GetGateObject :one
-- One configuration object of a scope.
SELECT version, body
FROM gate_objects
WHERE namespace_id = sqlc.arg(namespace_id) AND scope_key = sqlc.arg(scope_key)
  AND kind = sqlc.arg(kind) AND id = sqlc.arg(id);

-- name: ListGateObjects :many
-- The objects of one kind in one scope, ordered by ID.
SELECT id, version, body
FROM gate_objects
WHERE namespace_id = sqlc.arg(namespace_id) AND scope_key = sqlc.arg(scope_key) AND kind = sqlc.arg(kind)
ORDER BY id COLLATE "C";

-- name: ListGateObjectsOfKind :many
-- Every object of one kind, of every scope, ordered by scope key and ID.
SELECT namespace_id, scope_key, unit_id, id, version, body
FROM gate_objects
WHERE kind = sqlc.arg(kind)
ORDER BY scope_key COLLATE "C", id COLLATE "C";

-- name: HasGateObjectOfKind :one
-- Whether any scope holds an object of one kind.
SELECT EXISTS (SELECT 1 FROM gate_objects WHERE kind = sqlc.arg(kind)) AS found;

-- name: ListGateObjectsOfScopes :many
-- Every object and setting of each scope, in the order of the scopes and then
-- by kind and ID. The three lists have one element for each scope. The
-- position is the place of the scope in the list of the caller.
SELECT p.position::bigint AS position, o.kind, o.id, o.version, o.body
FROM unnest(@positions::bigint[]) WITH ORDINALITY AS p (position, n)
JOIN unnest(@namespace_ids::text[]) WITH ORDINALITY AS s (namespace_id, n) ON s.n = p.n
JOIN unnest(@scope_keys::text[]) WITH ORDINALITY AS k (scope_key, n) ON k.n = p.n
JOIN gate_objects AS o ON o.namespace_id = s.namespace_id AND o.scope_key = k.scope_key
ORDER BY p.n, o.kind COLLATE "C", o.id COLLATE "C";

-- name: CountGateObjects :one
-- The count of objects of one kind in one scope.
SELECT COUNT(*)
FROM gate_objects
WHERE namespace_id = sqlc.arg(namespace_id) AND scope_key = sqlc.arg(scope_key) AND kind = sqlc.arg(kind);

-- name: InsertGateObject :exec
INSERT INTO gate_objects (namespace_id, scope_key, kind, id, level, unit_id, version, body, updated_at_ms)
VALUES (sqlc.arg(namespace_id), sqlc.arg(scope_key), sqlc.arg(kind), sqlc.arg(id), sqlc.arg(level), sqlc.arg(unit_id),
        sqlc.arg(version), sqlc.arg(body), sqlc.arg(updated_at_ms));

-- name: UpdateGateObject :execrows
-- Replaces an object when its version is the expected one.
UPDATE gate_objects
SET version = sqlc.arg(version), body = sqlc.arg(body), updated_at_ms = sqlc.arg(updated_at_ms)
WHERE namespace_id = sqlc.arg(namespace_id) AND scope_key = sqlc.arg(scope_key)
  AND kind = sqlc.arg(kind) AND id = sqlc.arg(id) AND version = sqlc.arg(prev_version);

-- name: DeleteGateObject :execrows
-- Removes an object when its version is the expected one. Its references go
-- with it.
DELETE FROM gate_objects
WHERE namespace_id = sqlc.arg(namespace_id) AND scope_key = sqlc.arg(scope_key)
  AND kind = sqlc.arg(kind) AND id = sqlc.arg(id) AND version = sqlc.arg(prev_version);

-- name: InsertGateReference :exec
INSERT INTO gate_references (ref_kind, ref_id, namespace_id, scope_key, owner_kind, owner_id)
VALUES (sqlc.arg(ref_kind), sqlc.arg(ref_id), sqlc.arg(namespace_id), sqlc.arg(scope_key),
        sqlc.arg(owner_kind), sqlc.arg(owner_id));

-- name: DeleteGateReferences :exec
DELETE FROM gate_references
WHERE namespace_id = sqlc.arg(namespace_id) AND scope_key = sqlc.arg(scope_key)
  AND owner_kind = sqlc.arg(owner_kind) AND owner_id = sqlc.arg(owner_id);

-- name: ListNarrowerGateObjects :many
-- The objects of one kind and ID in the scope and in the scopes after it: for
-- the installation, every scope; for a namespace, every scope of the
-- namespace; for a collection, the collection and the units that it holds
-- now, by the stable ID of the unit; for a unit, the unit. level,
-- namespace_id, scope_key and collection_key describe the scope. The
-- namespace_id and the unit_id of a row name the unit of a unit row.
SELECT o.scope_key, o.namespace_id, o.unit_id, o.version, o.body
FROM gate_objects AS o
WHERE o.kind = sqlc.arg(kind) AND o.id = sqlc.arg(id)
  AND (
      sqlc.arg(level)::text = 'installation'
      OR (sqlc.arg(level)::text = 'namespace' AND o.namespace_id = sqlc.arg(namespace_id))
      OR (o.namespace_id = sqlc.arg(namespace_id) AND o.scope_key = sqlc.arg(scope_key))
      OR (sqlc.arg(level)::text = 'collection' AND o.level = 'unit' AND o.namespace_id = sqlc.arg(namespace_id)
          AND EXISTS (
              SELECT 1
              FROM namespaces AS n
              JOIN collection_members AS m ON m.namespace = n.name
              WHERE n.id = o.namespace_id AND m.unit_id = o.unit_id
                AND m.collection_key = sqlc.arg(collection_key)))
  )
ORDER BY o.scope_key COLLATE "C";

-- name: ListGateReferrers :many
-- The objects, in the scope and in the scopes after it (see
-- ListNarrowerGateObjects), that name the approval rule or the path set.
SELECT o.scope_key, o.namespace_id, o.unit_id, o.kind, o.id, o.version, o.body
FROM gate_references AS r
JOIN gate_objects AS o
    ON o.namespace_id = r.namespace_id AND o.scope_key = r.scope_key AND o.kind = r.owner_kind AND o.id = r.owner_id
WHERE r.ref_kind = sqlc.arg(ref_kind) AND r.ref_id = sqlc.arg(ref_id)
  AND (
      sqlc.arg(level)::text = 'installation'
      OR (sqlc.arg(level)::text = 'namespace' AND o.namespace_id = sqlc.arg(namespace_id))
      OR (o.namespace_id = sqlc.arg(namespace_id) AND o.scope_key = sqlc.arg(scope_key))
      OR (sqlc.arg(level)::text = 'collection' AND o.level = 'unit' AND o.namespace_id = sqlc.arg(namespace_id)
          AND EXISTS (
              SELECT 1
              FROM namespaces AS n
              JOIN collection_members AS m ON m.namespace = n.name
              WHERE n.id = o.namespace_id AND m.unit_id = o.unit_id
                AND m.collection_key = sqlc.arg(collection_key)))
  )
ORDER BY o.scope_key COLLATE "C", o.kind COLLATE "C", o.id COLLATE "C";

-- name: GateUnitCollection :one
-- The key of the collection that holds the unit of a stable ID. A unit in no
-- collection has no row.
SELECT m.collection_key
FROM namespaces AS n
JOIN collection_members AS m ON m.namespace = n.name
WHERE n.id = sqlc.arg(namespace_id) AND m.unit_id = sqlc.arg(unit_id);

-- name: GetGateLiveUnit :one
-- The namespace, the tool and the name of the live unit of a stable ID. A gate
-- row of a unit names the unit by its ID only, and a check that names the
-- scope of the row reads the name here.
SELECT n.name AS namespace, i.tool, i.name
FROM namespaces AS n
JOIN inventory AS i ON i.namespace = n.name
WHERE n.id = sqlc.arg(namespace_id) AND i.unit_id = sqlc.arg(unit_id);

-- name: GetGateDeletedUnit :one
-- The namespace, the tool and the name of the deleted unit of a stable ID.
SELECT n.name AS namespace, d.tool, d.name
FROM namespaces AS n
JOIN inventory_deleted AS d ON d.namespace = n.name
WHERE n.id = sqlc.arg(namespace_id) AND d.unit_id = sqlc.arg(unit_id);

-- name: ListUnitGateObjectKeys :many
-- The kind and ID of the configuration of a unit that a purge removes, for
-- the audit entry of the purge.
SELECT kind, id
FROM gate_objects
WHERE namespace_id = sqlc.arg(namespace_id) AND level = 'unit' AND unit_id = sqlc.arg(unit_id)
ORDER BY kind, id;

-- name: ListScopeGateObjectKeys :many
-- The kind, ID and scope key of the configuration of one scope that a delete
-- removes, for the audit entry of the delete.
SELECT kind, id, scope_key
FROM gate_objects
WHERE namespace_id = sqlc.arg(namespace_id) AND scope_key = sqlc.arg(scope_key)
ORDER BY kind, id;

-- name: DeleteUnitGateObjects :exec
-- Deletes the configuration of a unit that a purge removes. The references go
-- with it.
DELETE FROM gate_objects
WHERE namespace_id = sqlc.arg(namespace_id) AND level = 'unit' AND unit_id = sqlc.arg(unit_id);

-- name: DeleteScopeGateObjects :exec
-- Deletes the configuration of one scope, for example a collection that a
-- delete removes. The references go with it.
DELETE FROM gate_objects
WHERE namespace_id = sqlc.arg(namespace_id) AND scope_key = sqlc.arg(scope_key);

-- name: InsertGateBreakGlassPass :execrows
-- The issue of a break-glass pass. A pass ends 15 minutes after its issue. The
-- insert stores no row when a pass of the namespace names the same record. The
-- unique index decides it, so two inserts at once give one pass.
INSERT INTO gate_break_glass_passes (id, namespace_id, holder, unit_id, operation_kind, record_id, reason,
                                     issued_at_ms, expires_at_ms, final_gates, unanswered_gates)
VALUES (sqlc.arg(id), sqlc.arg(namespace_id), sqlc.arg(holder), sqlc.arg(unit_id), sqlc.arg(operation_kind),
        sqlc.arg(record_id), sqlc.arg(reason), sqlc.arg(issued_at_ms), sqlc.arg(expires_at_ms),
        sqlc.arg(final_gates), sqlc.arg(unanswered_gates))
ON CONFLICT (namespace_id, record_id) DO NOTHING;

-- name: UseGateBreakGlassPass :one
-- The use of a break-glass pass, in one conditional statement: it marks the
-- pass used only when the whole key matches, the pass is unused and the time
-- of the use is in the window of the pass. It returns no row for a missing,
-- a used, an expired and a foreign pass.
UPDATE gate_break_glass_passes
SET used_at_ms = sqlc.arg(used_at_ms), used_record_id = sqlc.arg(used_record_id)
WHERE id = sqlc.arg(id)
  AND namespace_id = sqlc.arg(namespace_id)
  AND holder = sqlc.arg(holder)
  AND unit_id = sqlc.arg(unit_id)
  AND operation_kind = sqlc.arg(operation_kind)
  AND used_at_ms = 0
  AND issued_at_ms <= sqlc.arg(window_start_ms)
  AND expires_at_ms > sqlc.arg(window_end_ms)
RETURNING id, holder, unit_id, operation_kind, record_id, reason, issued_at_ms, final_gates, unanswered_gates;

-- name: InsertGateRecord :exec
INSERT INTO gate_records (id, namespace_id, point, change_kind, change_id, at_ms, last_at_ms, count, refusal_key, body)
VALUES (sqlc.arg(id), sqlc.arg(namespace_id), sqlc.arg(point), sqlc.arg(change_kind), sqlc.arg(change_id),
        sqlc.arg(at_ms), sqlc.arg(last_at_ms), sqlc.arg(count), sqlc.arg(refusal_key), sqlc.arg(body));

-- name: InsertGateRecordInNamespace :execrows
-- The insert of a record of the namespace with the name, in one statement. It
-- inserts no row when no namespace has the name or when a record has the ID.
INSERT INTO gate_records (id, namespace_id, point, change_kind, change_id, at_ms, last_at_ms, count, refusal_key, body)
SELECT sqlc.arg(id)::text, n.id, sqlc.arg(point)::text, sqlc.arg(change_kind)::text, sqlc.arg(change_id)::text,
       sqlc.arg(at_ms)::bigint, sqlc.arg(last_at_ms)::bigint, sqlc.arg(count)::bigint, sqlc.arg(refusal_key)::text,
       sqlc.arg(body)::text
FROM namespaces n
WHERE n.name = sqlc.arg(namespace)::text
  AND NOT EXISTS (SELECT 1 FROM gate_records r WHERE r.id = sqlc.arg(id)::text);

-- name: GetGateRecord :one
SELECT body
FROM gate_records
WHERE id = sqlc.arg(id) AND namespace_id = sqlc.arg(namespace_id);

-- name: ListGateRecordsByChange :many
SELECT body
FROM gate_records
WHERE namespace_id = sqlc.arg(namespace_id) AND change_kind = sqlc.arg(change_kind)
  AND change_id = sqlc.arg(change_id)
ORDER BY at_ms, id COLLATE "C";

-- name: QueryGateRecords :many
-- The records of a decision point with at_ms from from_ms up to, not
-- including, to_ms, newest first.
SELECT body
FROM gate_records
WHERE namespace_id = sqlc.arg(namespace_id) AND point = sqlc.arg(point)
  AND at_ms >= sqlc.arg(from_ms) AND at_ms < sqlc.arg(to_ms)
ORDER BY at_ms DESC, id COLLATE "C" DESC
LIMIT sqlc.arg(max_rows);

-- name: PruneGateRecords :many
-- Deletes the records of a decision point with at_ms before cutoff_ms, lowest ID
-- first, up to max_rows, and returns their IDs.
DELETE FROM gate_records
WHERE id IN (
    SELECT p.id
    FROM gate_records p
    WHERE p.namespace_id = sqlc.arg(namespace_id) AND p.point = sqlc.arg(point) AND p.at_ms < sqlc.arg(cutoff_ms)
    ORDER BY p.id COLLATE "C"
    LIMIT sqlc.arg(max_rows)
)
RETURNING id;

-- name: FindGateRefusal :one
-- The newest record of a refusal key whose last refusal is not before since_ms.
SELECT id, count, body
FROM gate_records
WHERE namespace_id = sqlc.arg(namespace_id) AND refusal_key = sqlc.arg(refusal_key) AND refusal_key <> ''
  AND last_at_ms >= sqlc.arg(since_ms)
ORDER BY last_at_ms DESC, id COLLATE "C" DESC
LIMIT 1;

-- name: UpdateGateRefusal :exec
UPDATE gate_records
SET count = sqlc.arg(count), last_at_ms = sqlc.arg(last_at_ms), body = sqlc.arg(body)
WHERE id = sqlc.arg(id);

-- name: LockGateRefusal :exec
-- Takes a lock until the end of the transaction on one refusal key of a
-- namespace, so two refusals of one key at the same time share one record.
SELECT pg_advisory_xact_lock(hashtextextended(sqlc.arg(lock_key)::text, 0));

-- name: GetGateRecordByID :one
-- The namespace of the record with an ID, in any namespace.
SELECT namespace_id
FROM gate_records
WHERE id = sqlc.arg(id);

-- name: WorkspaceOwnedBy :one
-- The ID of a workspace of a namespace, also a deleted one that the retention
-- period keeps.
SELECT id FROM workspaces WHERE id = $1 AND namespace = $2;

-- name: DeleteWorkspaceClaimTouches :exec
DELETE FROM workspace_claim_touches WHERE workspace_id = $1;

-- name: DeleteWorkspaceClaimWaits :exec
DELETE FROM workspace_claim_waits WHERE workspace_id = $1;

-- name: DeleteWorkspaceClaims :exec
DELETE FROM workspace_claims WHERE workspace_id = $1;

-- name: EndWorkspaceClaim :execrows
-- Ends one accepted claim. A claim that is not accepted stays as it is.
UPDATE workspace_claims SET state = 'ended', ended_at_ms = $1 WHERE id = $2 AND state = 'accepted';

-- name: GetLiveStrictClaimOfWorkspace :one
-- The first live claim of the workspace that takes turns. No row means that no
-- such claim holds the workspace. last_client_serial is -1 before the first
-- write of the job.
SELECT id, job_id, strict_case, last_client_serial FROM workspace_claims
WHERE workspace_id = sqlc.arg(workspace_id) AND strict_case <> '' AND state = 'accepted'
  AND (lease_ends_at_ms = 0 OR lease_ends_at_ms > FLOOR(EXTRACT(EPOCH FROM clock_timestamp()) * 1000)::bigint)
ORDER BY seq LIMIT 1;

-- name: GetLiveClaimOfStateVersion :one
-- The ID of the claim when it is live for the state version: it is on the
-- workspace of the version, its job is the origin job of the version and is
-- not empty, it is accepted, and it has no lease or a lease that ends after
-- the time of the database. Any other claim gives no row. client_serial is the serial that the
-- client declared: the version is still pending. last_client_serial is -1
-- before the first upload of the claim, and base_serial is -1 when the base is
-- not a finalized version of the workspace.
-- Defense in depth: this transaction holds the namespace row FOR UPDATE. Each
-- other write of a claim takes that row FOR UPDATE or FOR SHARE, so it waits
-- for this transaction. The lock of the claim row does not rely on that lock.
-- It stays so that a writer that does not take the namespace row still waits
-- for this transaction, which records the client serial.
SELECT c.id, c.base, c.no_state, c.strict_case, c.job_id, v.holder, v.origin_attempt, v.serial AS client_serial, v.force, c.last_client_serial,
       CAST(COALESCE(b.serial, -1) AS BIGINT) AS base_serial
FROM workspace_claims AS c JOIN state_versions AS v ON v.workspace_id = c.workspace_id AND v.origin_job = c.job_id
LEFT JOIN state_versions AS b ON b.id = c.base AND b.workspace_id = c.workspace_id AND b.status = 'finalized'
WHERE c.id = sqlc.arg(claim_id) AND v.id = sqlc.arg(version_id) AND c.job_id <> '' AND c.state = 'accepted'
  AND (c.lease_ends_at_ms = 0 OR c.lease_ends_at_ms > FLOOR(EXTRACT(EPOCH FROM clock_timestamp()) * 1000)::bigint)
FOR NO KEY UPDATE OF c;

-- name: GetWorkspaceCurrentVersionBit :one
-- The ID of the current state version of a workspace, or empty for none, and the
-- client-encryption bit of that version. The claim transaction reads it under the
-- claim lock.
SELECT w.current_state_version_id, sv.client_encrypted
FROM workspaces AS w LEFT JOIN state_versions AS sv ON sv.id = w.current_state_version_id AND sv.workspace_id = w.id
WHERE w.id = $1;

-- name: InsertWorkspaceClaim :exec
-- The sequence number is the next one of the workspace. The caller holds the
-- claim lock of the workspace, and the unique key refuses a repeat.
INSERT INTO workspace_claims (
    id, workspace_id, seq, base, addresses, principal, job_id, trigger_name, state, started_at_ms, ended_at_ms,
    lease_ends_at_ms, blocker_id, overlap_address, strict_case, refusal_case, plan_id, no_state
)
VALUES (
    sqlc.arg(id), sqlc.arg(workspace_id),
    (SELECT COALESCE(MAX(c.seq), 0) + 1 FROM workspace_claims AS c WHERE c.workspace_id = sqlc.arg(workspace_id)),
    sqlc.arg(base), sqlc.arg(addresses), sqlc.arg(principal), sqlc.arg(job_id), sqlc.arg(trigger_name),
    sqlc.arg(state), sqlc.arg(started_at_ms), 0, sqlc.arg(lease_ends_at_ms), sqlc.arg(blocker_id),
    sqlc.arg(overlap_address), sqlc.arg(strict_case), sqlc.arg(refusal_case), sqlc.arg(plan_id), sqlc.arg(no_state)
);

-- name: InsertWorkspaceClaimTouch :exec
INSERT INTO workspace_claim_touches (workspace_id, seq, version_id, addresses, finalized_at_ms, all_addresses)
VALUES (
    sqlc.arg(workspace_id),
    (SELECT COALESCE(MAX(t.seq), 0) + 1 FROM workspace_claim_touches AS t WHERE t.workspace_id = sqlc.arg(workspace_id)),
    sqlc.arg(version_id), sqlc.arg(addresses), sqlc.arg(finalized_at_ms), sqlc.arg(all_addresses)
);

-- name: InsertWorkspaceClaimWait :execrows
INSERT INTO workspace_claim_waits (
    workspace_id, seq, namespace_id, job_id, claim_id, plan_id, holder_id,
    principal, trigger_name, strict_case, holder_case, successor_id
) VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10, $11, $12);

-- name: GetDeletedWorkspaceRefByID :one
-- The reference of a soft-deleted workspace: its namespace, its name and the
-- name it had when it was deleted. A workspace that does not exist, or that is
-- not deleted, returns no row.
SELECT id, namespace, name, deleted_name FROM workspaces WHERE id = $1 AND deleted_at_ms IS NOT NULL;

-- name: ListExpiredWorkspaceClaims :many
-- The accepted claims of one namespace whose lease ended before the time now,
-- oldest lease first, at most max_rows, with the name of their workspace. A
-- claim with no lease (lease_ends_at_ms of 0) is never listed.
-- A deleted workspace gives the name that it had.
SELECT c.id, c.workspace_id, c.job_id,
       CAST(CASE WHEN w.deleted_at_ms IS NULL THEN w.name ELSE w.deleted_name END AS TEXT) AS name
FROM workspace_claims AS c JOIN workspaces AS w ON w.id = c.workspace_id
WHERE c.state = 'accepted' AND c.job_id = '' AND c.lease_ends_at_ms > 0 AND c.lease_ends_at_ms < sqlc.arg(now_ms)
  AND w.namespace = sqlc.arg(namespace)
ORDER BY c.lease_ends_at_ms, c.id
LIMIT sqlc.arg(max_rows)::bigint;

-- name: ListJobWorkspaceClaims :many
-- The accepted claims of one job in one namespace, with the name of their
-- workspace.
-- A deleted workspace gives the name that it had.
SELECT c.id, c.workspace_id, c.job_id,
       CAST(CASE WHEN w.deleted_at_ms IS NULL THEN w.name ELSE w.deleted_name END AS TEXT) AS name
FROM workspace_claims AS c JOIN workspaces AS w ON w.id = c.workspace_id
WHERE c.job_id = sqlc.arg(job_id) AND c.state = 'accepted' AND w.namespace = sqlc.arg(namespace)
ORDER BY c.workspace_id, c.seq;

-- name: ListWorkspaceClaimJobs :many
-- The IDs of the jobs that hold an accepted claim in a workspace of one
-- namespace, each one time, in ascending order, only the IDs after after_job,
-- at most max_rows. A claim of the local wrapper has no job and is not listed.
SELECT DISTINCT c.job_id
FROM workspace_claims AS c JOIN workspaces AS w ON w.id = c.workspace_id
WHERE c.state = 'accepted' AND c.job_id <> '' AND c.job_id > sqlc.arg(after_job) AND w.namespace = sqlc.arg(namespace)
ORDER BY c.job_id
LIMIT sqlc.arg(max_rows)::bigint;

-- name: GetJobClaim :one
-- The claim that one job has now on the operation of its current phase, for
-- the check of an update that a job started, with the failover version of the
-- namespace. A job of another unit and a job with no operation give no row.
SELECT j.state AS job_state, o.id AS operation_id, o.state AS operation_state,
       o.claim_owner, o.claim_token, o.claim_expires_at_ms, n.failover_version
FROM jobs AS j JOIN durable_operations AS o ON o.id = j.current_operation
JOIN namespaces AS n ON n.id = j.namespace_id
WHERE j.id = sqlc.arg(id) AND j.unit_id = sqlc.arg(unit_id);

-- name: GetJobClaimForShare :one
-- GetJobClaim with the row of the job and then the row of the operation held
-- until the transaction ends, so that a cancel, a takeover or a move to
-- another phase cannot commit between the check and the write.
SELECT j.state AS job_state, o.id AS operation_id, o.state AS operation_state,
       o.claim_owner, o.claim_token, o.claim_expires_at_ms, n.failover_version
FROM jobs AS j JOIN durable_operations AS o ON o.id = j.current_operation
JOIN namespaces AS n ON n.id = j.namespace_id
WHERE j.id = sqlc.arg(id) AND j.unit_id = sqlc.arg(unit_id)
FOR SHARE OF j, o;

-- name: LockJobForClaimEnd :one
-- The run of one job, for the check before its claims end: the namespace,
-- the state, the current phase and the operation of that phase. It holds the
-- row of the job until the transaction ends, so that the job cannot move to
-- another phase or operation between the check and the end of the claims.
SELECT n.name AS namespace, j.state, j.current_phase, j.current_operation
FROM jobs AS j JOIN namespaces AS n ON n.id = j.namespace_id
WHERE j.id = sqlc.arg(id)
FOR SHARE OF j;

-- name: ListWorkspaceClaimTouches :many
SELECT version_id, addresses, finalized_at_ms, all_addresses FROM workspace_claim_touches WHERE workspace_id = $1 ORDER BY seq;

-- name: ListWorkspaceClaimWaits :many
SELECT workspace_id, seq, namespace_id, job_id, claim_id, plan_id, holder_id,
    principal, trigger_name, strict_case, holder_case, successor_id
FROM workspace_claim_waits WHERE workspace_id = $1 ORDER BY seq;

-- name: ListWorkspaceClaims :many
SELECT id, workspace_id, base, addresses, principal, job_id, trigger_name, state, started_at_ms, ended_at_ms,
       lease_ends_at_ms, renewed_at_ms, blocker_id, overlap_address, last_client_serial, strict_case, refusal_case, plan_id, no_state
FROM workspace_claims WHERE workspace_id = $1 ORDER BY seq;

-- name: LockWorkspaceForClaims :one
-- The ID of a live workspace of a namespace, with its row locked FOR UPDATE
-- until the end of the transaction: the row lock is the claim lock.
SELECT id FROM workspaces WHERE id = $1 AND namespace = $2 AND deleted_at_ms IS NULL
FOR UPDATE;

-- name: RecordWorkspaceClaimSerial :execrows
-- Records the client serial of the upload that commits under an accepted claim,
-- or of a direct write of the job of a strict claim.
-- Defense in depth: the read of the live claim refuses a claim that is not
-- accepted. The state clause does not rely on that read. It stays so that no
-- caller can change a claim that ended.
UPDATE workspace_claims SET last_client_serial = sqlc.arg(client_serial)
WHERE id = sqlc.arg(id) AND state = 'accepted';

-- name: RenewWorkspaceClaim :one
-- Extends the lease of one accepted claim of one principal that has a lease
-- and whose lease has not ended, and records the time of the renewal. It matches no row for any other claim.
UPDATE workspace_claims SET lease_ends_at_ms = sqlc.arg(lease_ends_at_ms), renewed_at_ms = sqlc.arg(now_ms)
WHERE id = sqlc.arg(id) AND workspace_id = sqlc.arg(workspace_id) AND principal = sqlc.arg(principal)
  AND state = 'accepted' AND lease_ends_at_ms > sqlc.arg(now_ms)
RETURNING id, workspace_id, base, addresses, principal, job_id, trigger_name, state, started_at_ms, ended_at_ms,
          lease_ends_at_ms, renewed_at_ms, blocker_id, overlap_address, last_client_serial, strict_case, refusal_case, plan_id,
          no_state;

-- name: AdvanceWorkspaceBlameCursor :execrows
-- Moves the blame cursor of a workspace up to an ordinal. It changes nothing,
-- and affects no row, when the cursor is already at or past the ordinal.
INSERT INTO workspace_blame_cursors (workspace_id, ordinal)
VALUES ($1, $2)
ON CONFLICT (workspace_id) DO UPDATE SET ordinal = excluded.ordinal
WHERE workspace_blame_cursors.ordinal < excluded.ordinal;

-- name: GetWorkspaceBlameCursor :one
SELECT ordinal FROM workspace_blame_cursors WHERE workspace_id = $1;

-- name: InsertWorkspaceBlameItem :exec
INSERT INTO workspace_blame_items (workspace_id, state_version_id, ordinal, opaque, lineage_changed, resource_count)
VALUES ($1, $2, $3, $4, $5, $6);

-- name: GetWorkspaceBlameItem :one
SELECT ordinal, opaque, lineage_changed, resource_count
FROM workspace_blame_items
WHERE workspace_id = $1 AND state_version_id = $2;

-- name: ListWorkspaceBlameSummaries :many
-- One row for each blame item among the state versions, with the count of its
-- resource change rows by kind.
SELECT i.state_version_id, i.ordinal, i.opaque, i.lineage_changed, i.resource_count,
    COALESCE(SUM(CASE WHEN c.kind = 'created' THEN 1 ELSE 0 END), 0)::bigint AS created,
    COALESCE(SUM(CASE WHEN c.kind = 'updated' THEN 1 ELSE 0 END), 0)::bigint AS updated,
    COALESCE(SUM(CASE WHEN c.kind = 'replaced' THEN 1 ELSE 0 END), 0)::bigint AS replaced,
    COALESCE(SUM(CASE WHEN c.kind = 'deleted' THEN 1 ELSE 0 END), 0)::bigint AS deleted
FROM workspace_blame_items AS i
LEFT JOIN workspace_resource_changes AS c
    ON c.workspace_id = i.workspace_id AND c.state_version_id = i.state_version_id
WHERE i.workspace_id = sqlc.arg(workspace_id) AND i.state_version_id = ANY(sqlc.arg(state_version_ids)::text[])
GROUP BY i.state_version_id, i.ordinal, i.opaque, i.lineage_changed, i.resource_count;

-- name: InsertWorkspaceResourceChange :exec
INSERT INTO workspace_resource_changes (
    workspace_id, state_version_id, address, ordinal, kind, at_ms, by_subject, by_token_id, by_job_id,
    changed_paths, restored, forced, lineage_changed
) VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10, $11, $12, $13);

-- name: ListWorkspaceResourceChangesOfItem :many
SELECT address, ordinal, kind, at_ms, by_subject, by_token_id, by_job_id, changed_paths, restored, forced,
    lineage_changed
FROM workspace_resource_changes
WHERE workspace_id = $1 AND state_version_id = $2
ORDER BY address COLLATE "C";

-- name: ListWorkspaceResourceHistory :many
-- The rows of one resource instance, newest first, with an ordinal below
-- before.
SELECT state_version_id, ordinal, kind, at_ms, by_subject, by_token_id, by_job_id, changed_paths, restored,
    forced, lineage_changed
FROM workspace_resource_changes
WHERE workspace_id = sqlc.arg(workspace_id) AND address = sqlc.arg(address) AND ordinal < sqlc.arg(before)
ORDER BY ordinal DESC
LIMIT sqlc.arg(max_rows)::bigint;

-- name: DeleteWorkspaceResourceChanges :exec
DELETE FROM workspace_resource_changes WHERE workspace_id = $1;

-- name: DeleteWorkspaceBlameItems :exec
DELETE FROM workspace_blame_items WHERE workspace_id = $1;

-- name: DeleteWorkspaceBlameCursor :exec
DELETE FROM workspace_blame_cursors WHERE workspace_id = $1;

-- Runner pools, join tokens and runners. The tables hold the stable ID of the
-- namespace. A zero in a *_ms column that can be empty means "not set".

-- name: InsertRunnerPool :exec
INSERT INTO runner_pools (id, namespace_id, name, purpose, lease_ms, concurrency, isolation, git_mode, git_helper,
                          pod_check, created_at_ms, updated_at_ms)
VALUES (sqlc.arg(id), sqlc.arg(namespace_id), sqlc.arg(name), sqlc.arg(purpose), sqlc.arg(lease_ms),
        sqlc.arg(concurrency), sqlc.arg(isolation), sqlc.arg(git_mode), sqlc.arg(git_helper),
        sqlc.arg(pod_check), sqlc.arg(created_at_ms), sqlc.arg(updated_at_ms));

-- name: GetRunnerPool :one
SELECT p.id, p.namespace_id, n.name AS namespace_name, p.name, p.purpose, p.lease_ms, p.concurrency, p.isolation,
       p.git_mode, p.git_helper, p.pod_check, p.created_at_ms, p.updated_at_ms
FROM runner_pools p
JOIN namespaces n ON n.id = p.namespace_id
WHERE p.id = sqlc.arg(id);

-- name: GetRunnerPoolByName :one
-- The pool of a namespace with the name, for a caller that names a pool as a
-- person does. It returns no row for a pool of another namespace.
SELECT id, purpose FROM runner_pools
WHERE namespace_id = sqlc.arg(namespace_id) AND name = sqlc.arg(name);

-- name: ListRunnerPools :many
SELECT p.id, p.namespace_id, n.name AS namespace_name, p.name, p.purpose, p.lease_ms, p.concurrency, p.isolation,
       p.git_mode, p.git_helper, p.pod_check, p.created_at_ms, p.updated_at_ms
FROM runner_pools p
JOIN namespaces n ON n.id = p.namespace_id
WHERE n.name = sqlc.arg(namespace)
ORDER BY p.name;

-- name: CountRunnerPoolsOfNamespace :one
SELECT COUNT(*) FROM runner_pools WHERE namespace_id = sqlc.arg(namespace_id);

-- name: CountRunnerPoolNamed :one
SELECT COUNT(*) FROM runner_pools WHERE namespace_id = sqlc.arg(namespace_id) AND name = sqlc.arg(name);

-- name: UpdateRunnerPool :exec
UPDATE runner_pools
SET name = sqlc.arg(name), lease_ms = sqlc.arg(lease_ms), concurrency = sqlc.arg(concurrency),
    isolation = sqlc.arg(isolation), git_mode = sqlc.arg(git_mode), git_helper = sqlc.arg(git_helper),
    pod_check = sqlc.arg(pod_check), updated_at_ms = sqlc.arg(updated_at_ms)
WHERE id = sqlc.arg(id);

-- name: DeleteRunnerPool :exec
DELETE FROM runner_pools WHERE id = sqlc.arg(id);

-- name: GetRunnerPoolProxySettings :one
-- Holds the row until the transaction ends, so two saves run one after the other.
SELECT pool_id, allowed_ranges, upstream_url, credential, version, updated_by, updated_at_ms
FROM runner_pool_proxy_settings
WHERE pool_id = sqlc.arg(pool_id)
FOR UPDATE;

-- name: InsertRunnerPoolProxySettings :exec
INSERT INTO runner_pool_proxy_settings (pool_id, allowed_ranges, upstream_url, credential, version, updated_by,
                                        updated_at_ms)
VALUES (sqlc.arg(pool_id), sqlc.arg(allowed_ranges), sqlc.arg(upstream_url), sqlc.arg(credential), 1,
        sqlc.arg(updated_by), sqlc.arg(updated_at_ms));

-- name: UpdateRunnerPoolProxySettings :execrows
-- Writes the next version. It changes no row, and so returns 0 rows, when the
-- stored version is not the one that the caller read.
UPDATE runner_pool_proxy_settings
SET allowed_ranges = sqlc.arg(allowed_ranges), upstream_url = sqlc.arg(upstream_url),
    credential = sqlc.arg(credential), version = version + 1, updated_by = sqlc.arg(updated_by),
    updated_at_ms = sqlc.arg(updated_at_ms)
WHERE pool_id = sqlc.arg(pool_id) AND version = sqlc.arg(version);

-- name: DeleteRunnerPoolProxySettings :exec
DELETE FROM runner_pool_proxy_settings WHERE pool_id = sqlc.arg(pool_id);

-- name: DeleteRunnerPoolJoinTokens :exec
DELETE FROM runner_join_tokens WHERE pool_id = sqlc.arg(pool_id);

-- name: DeleteRunnerPoolRunners :exec
DELETE FROM runners WHERE pool_id = sqlc.arg(pool_id);

-- name: CountOpenOperationsOfKinds :one
-- The durable operations of the kinds that did not end. A pool is in use
-- while one names it.
SELECT COUNT(*)
FROM durable_operations
WHERE kind IN (sqlc.arg(kind_a), sqlc.arg(kind_b)) AND state IN ('pending', 'running');

-- name: InsertRunnerJoinToken :exec
INSERT INTO runner_join_tokens (id, namespace_id, pool_id, sha256, created_by, created_at_ms, expires_at_ms,
                                used_at_ms, used_by, revoked_at_ms)
VALUES (sqlc.arg(id), sqlc.arg(namespace_id), sqlc.arg(pool_id), sqlc.arg(sha256), sqlc.arg(created_by),
        sqlc.arg(created_at_ms), sqlc.arg(expires_at_ms), 0, '', 0);

-- name: CountOpenRunnerJoinTokens :one
SELECT COUNT(*)
FROM runner_join_tokens
WHERE pool_id = sqlc.arg(pool_id) AND used_at_ms = 0 AND revoked_at_ms = 0 AND expires_at_ms > sqlc.arg(now_ms);

-- name: GetRunnerJoinToken :one
SELECT id, namespace_id, pool_id, sha256, created_by, created_at_ms, expires_at_ms, used_at_ms, used_by, revoked_at_ms
FROM runner_join_tokens
WHERE id = sqlc.arg(id);

-- name: GetRunnerJoinTokenBySHA256 :one
SELECT id, namespace_id, pool_id, sha256, created_by, created_at_ms, expires_at_ms, used_at_ms, used_by, revoked_at_ms
FROM runner_join_tokens
WHERE sha256 = sqlc.arg(sha256);

-- name: ListRunnerJoinTokens :many
SELECT id, namespace_id, pool_id, sha256, created_by, created_at_ms, expires_at_ms, used_at_ms, used_by, revoked_at_ms
FROM runner_join_tokens
WHERE pool_id = sqlc.arg(pool_id)
ORDER BY created_at_ms DESC, id DESC;

-- name: RevokeRunnerJoinToken :exec
UPDATE runner_join_tokens SET revoked_at_ms = sqlc.arg(revoked_at_ms) WHERE id = sqlc.arg(id);

-- name: UseRunnerJoinToken :exec
UPDATE runner_join_tokens SET used_at_ms = sqlc.arg(used_at_ms), used_by = sqlc.arg(used_by) WHERE id = sqlc.arg(id);

-- name: InsertRunner :exec
INSERT INTO runners (id, namespace_id, pool_id, name, kind, isolation, labels, release, key_public,
                     key_created_at_ms, previous_key_public, previous_key_created_at_ms, rotated_at_ms, joined_with,
                     draining, retired_at_ms, last_seen_at_ms, joined_at_ms)
VALUES (sqlc.arg(id), sqlc.arg(namespace_id), sqlc.arg(pool_id), sqlc.arg(name), sqlc.arg(kind),
        sqlc.arg(isolation), sqlc.arg(labels), sqlc.arg(release), sqlc.arg(key_public),
        sqlc.arg(key_created_at_ms), ''::bytea, 0, 0, sqlc.arg(joined_with), false, 0, sqlc.arg(last_seen_at_ms),
        sqlc.arg(joined_at_ms));

-- name: GetRunner :one
SELECT r.id, r.namespace_id, n.name AS namespace_name, r.pool_id, r.name, r.kind, r.isolation, r.labels,
       r.release, r.key_public, r.key_created_at_ms, r.previous_key_public, r.previous_key_created_at_ms,
       r.rotated_at_ms, r.joined_with, r.draining, r.retired_at_ms, r.last_seen_at_ms, r.joined_at_ms
FROM runners r
JOIN namespaces n ON n.id = r.namespace_id
WHERE r.id = sqlc.arg(id);

-- name: GetRunnerNamed :one
-- The runner of the pool with the name that is not retired.
SELECT r.id, r.namespace_id, n.name AS namespace_name, r.pool_id, r.name, r.kind, r.isolation, r.labels,
       r.release, r.key_public, r.key_created_at_ms, r.previous_key_public, r.previous_key_created_at_ms,
       r.rotated_at_ms, r.joined_with, r.draining, r.retired_at_ms, r.last_seen_at_ms, r.joined_at_ms
FROM runners r
JOIN namespaces n ON n.id = r.namespace_id
WHERE r.pool_id = sqlc.arg(pool_id) AND r.name = sqlc.arg(name) AND r.retired_at_ms = 0;

-- name: ListRunners :many
SELECT r.id, r.namespace_id, n.name AS namespace_name, r.pool_id, r.name, r.kind, r.isolation, r.labels,
       r.release, r.key_public, r.key_created_at_ms, r.previous_key_public, r.previous_key_created_at_ms,
       r.rotated_at_ms, r.joined_with, r.draining, r.retired_at_ms, r.last_seen_at_ms, r.joined_at_ms
FROM runners r
JOIN namespaces n ON n.id = r.namespace_id
WHERE r.pool_id = sqlc.arg(pool_id) AND r.retired_at_ms = 0
ORDER BY r.name;

-- name: CountRunnersOfPool :one
SELECT COUNT(*) FROM runners WHERE pool_id = sqlc.arg(pool_id) AND retired_at_ms = 0;

-- name: RejoinRunner :exec
-- A join again keeps the ID, takes the new key, and clears the previous key.
UPDATE runners
SET kind = sqlc.arg(kind), isolation = sqlc.arg(isolation), labels = sqlc.arg(labels), release = sqlc.arg(release),
    key_public = sqlc.arg(key_public), key_created_at_ms = sqlc.arg(key_created_at_ms), previous_key_public = ''::bytea,
    previous_key_created_at_ms = 0, rotated_at_ms = 0, joined_with = sqlc.arg(joined_with),
    last_seen_at_ms = sqlc.arg(last_seen_at_ms)
WHERE id = sqlc.arg(id);

-- name: TouchRunner :exec
UPDATE runners SET release = sqlc.arg(release), last_seen_at_ms = sqlc.arg(last_seen_at_ms) WHERE id = sqlc.arg(id);

-- name: RotateRunnerKey :exec
UPDATE runners
SET previous_key_public = key_public, previous_key_created_at_ms = key_created_at_ms,
    rotated_at_ms = sqlc.arg(rotated_at_ms), key_public = sqlc.arg(key_public),
    key_created_at_ms = sqlc.arg(key_created_at_ms)
WHERE id = sqlc.arg(id);

-- name: SetRunnerDraining :exec
UPDATE runners SET draining = sqlc.arg(draining)::boolean WHERE id = sqlc.arg(id);

-- name: RetireRunner :exec
UPDATE runners SET retired_at_ms = sqlc.arg(retired_at_ms) WHERE id = sqlc.arg(id);

-- name: ListRunnerClaimsWithoutSession :many
-- The operations whose live claim ExpireRunnerClaimsWithoutSession ends.
SELECT id
FROM durable_operations
WHERE state = 'running' AND claim_owner = sqlc.arg(runner_id)::text
  AND NOT EXISTS (
    SELECT 1 FROM runner_sessions s
    WHERE s.operation_id = durable_operations.id AND s.token = durable_operations.claim_token
      AND s.kind = 'launcher'
  )
ORDER BY id;

-- name: ExpireRunnerClaimsWithoutSession :exec
-- Ends the live claims of the runner that have no job session, as an expiry
-- does: the claim has no owner and its expiry passed, so the next claim of
-- the operation takes it over with a new token.
UPDATE durable_operations
SET claim_owner = NULL, claim_expires_at_ms = 0
WHERE state = 'running' AND claim_owner = sqlc.arg(runner_id)::text
  AND NOT EXISTS (
    SELECT 1 FROM runner_sessions s
    WHERE s.operation_id = durable_operations.id AND s.token = durable_operations.claim_token
      AND s.kind = 'launcher'
  );

-- name: ExpireRunnerClaims :exec
-- Ends every live claim of the runner, also a claim with a job session.
UPDATE durable_operations
SET claim_owner = NULL, claim_expires_at_ms = 0
WHERE state = 'running' AND claim_owner = sqlc.arg(runner_id)::text;

-- name: SetRunnerClaimExpiry :exec
UPDATE durable_operations
SET claim_expires_at_ms = sqlc.arg(expires_at_ms)
WHERE id = sqlc.arg(id) AND claim_token = sqlc.arg(token);

-- name: GetRunnerClaim :one
SELECT claimed_at_ms, job_id, phase FROM runner_claims
WHERE operation_id = sqlc.arg(operation_id) AND token = sqlc.arg(token);

-- name: InsertRunnerClaimTime :exec
INSERT INTO runner_claims (operation_id, token, claimed_at_ms, job_id, phase)
VALUES (sqlc.arg(operation_id), sqlc.arg(token), sqlc.arg(claimed_at_ms), sqlc.arg(job_id), sqlc.arg(phase))
ON CONFLICT (operation_id, token) DO NOTHING;

-- name: DeleteRunnerHandoffTokenOfClaim :one
-- A claim has one token of each kind at most.
DELETE FROM runner_handoff_tokens
WHERE operation_id = sqlc.arg(operation_id) AND token = sqlc.arg(token) AND kind = sqlc.arg(kind)
RETURNING expires_at_ms, used_at_ms;

-- name: InsertRunnerHandoffToken :exec
INSERT INTO runner_handoff_tokens (sha256, operation_id, token, runner_id, kind, issued_at_ms, expires_at_ms, used_at_ms)
VALUES (sqlc.arg(sha256), sqlc.arg(operation_id), sqlc.arg(token), sqlc.arg(runner_id), sqlc.arg(kind),
        sqlc.arg(issued_at_ms), sqlc.arg(expires_at_ms), 0);

-- name: LockRunnerHandoffToken :one
-- Holds the row until the transaction ends, so two opens of one token run one after the other.
SELECT sha256, operation_id, token, runner_id, kind, issued_at_ms, expires_at_ms, used_at_ms
FROM runner_handoff_tokens
WHERE sha256 = sqlc.arg(sha256)
FOR UPDATE;

-- name: UseRunnerHandoffToken :exec
UPDATE runner_handoff_tokens SET used_at_ms = sqlc.arg(used_at_ms) WHERE sha256 = sqlc.arg(sha256);

-- name: InsertRunnerSession :exec
INSERT INTO runner_sessions (id, operation_id, token, runner_id, kind, key_public, key_created_at_ms, created_at_ms,
                             step_uid, step_gid)
VALUES (sqlc.arg(id), sqlc.arg(operation_id), sqlc.arg(token), sqlc.arg(runner_id), sqlc.arg(kind),
        sqlc.arg(key_public), sqlc.arg(key_created_at_ms), sqlc.arg(created_at_ms),
        sqlc.narg(step_uid), sqlc.narg(step_gid));

-- name: CountRunnerSessionsOfClaim :one
SELECT COUNT(*) FROM runner_sessions
WHERE operation_id = sqlc.arg(operation_id) AND token = sqlc.arg(token) AND kind = sqlc.arg(kind);

-- name: GetRunnerSession :one
SELECT s.id, s.operation_id, s.token, s.runner_id, s.kind, s.key_public, s.key_created_at_ms, s.created_at_ms,
       s.step_uid, s.step_gid,
       COALESCE((SELECT r.retired_at_ms FROM runners r WHERE r.id = s.runner_id), 1)::bigint AS runner_retired_at_ms
FROM runner_sessions s
WHERE s.id = sqlc.arg(id);

-- name: DeleteExpiredRunnerNonces :exec
DELETE FROM runner_nonces WHERE expires_at_ms < sqlc.arg(before_ms);

-- name: UseRunnerNonce :one
-- Keeps the nonce until its expiry. It changes nothing, and so returns no
-- row, when the store holds the nonce. Else it returns the time of the
-- database clock in Unix milliseconds, read after the insert: an insert that
-- waited for a delete of the same nonce gets a later time than the delete.
INSERT INTO runner_nonces (subject, nonce, expires_at_ms)
VALUES (sqlc.arg(subject), sqlc.arg(nonce), sqlc.arg(expires_at_ms))
ON CONFLICT (subject, nonce) DO NOTHING
RETURNING FLOOR(EXTRACT(EPOCH FROM clock_timestamp()) * 1000)::bigint AS now_ms;

-- name: InsertProfile :exec
-- A new live profile in the namespace with the stable ID namespace_id.
INSERT INTO profiles (
    namespace_id, id, name, latest, created_by, created_at_ms, updated_at_ms, deleted_at_ms, purge_after_ms,
    deletion_protection
) VALUES (
    sqlc.arg(namespace_id), sqlc.arg(id), sqlc.arg(name), sqlc.arg(latest), sqlc.arg(created_by),
    sqlc.arg(created_at_ms), sqlc.arg(updated_at_ms), 0, 0, FALSE
);

-- name: InsertProfileReference :exec
-- One read of a revision: the profile target_id that it imports or reads.
INSERT INTO profile_references (namespace_id, profile_id, number, target_id)
VALUES (sqlc.arg(namespace_id), sqlc.arg(profile_id), sqlc.arg(number), sqlc.arg(target_id));

-- name: ListUnitOwners :many
-- The namespace and the tool of the stacks and workspaces with the IDs ids,
-- the deleted ones too, because a restore brings a deleted one back with its ID.
SELECT id, namespace, 'pulumi'::text AS tool FROM stacks WHERE id = ANY(sqlc.arg(ids)::text[])
UNION ALL
SELECT id, namespace, 'opentofu'::text AS tool FROM workspaces WHERE id = ANY(sqlc.arg(ids)::text[]);

-- name: InsertProfileRevisionUnit :exec
-- One source of a block of a revision. unit_name is the name at the save.
INSERT INTO profile_revision_units (namespace_id, profile_id, number, block, unit_key, tool, unit_id, unit_name)
VALUES (
    sqlc.arg(namespace_id), sqlc.arg(profile_id), sqlc.arg(number), sqlc.arg(block), sqlc.arg(unit_key),
    sqlc.arg(tool), sqlc.arg(unit_id), sqlc.arg(unit_name)
);

-- name: InsertProfileRevision :exec
INSERT INTO profile_revisions (
    namespace_id, profile_id, number, document, document_sha256, author, created_at_ms, reason
) VALUES (
    sqlc.arg(namespace_id), sqlc.arg(profile_id), sqlc.arg(number), sqlc.arg(document), sqlc.arg(document_sha256),
    sqlc.arg(author), sqlc.arg(created_at_ms), sqlc.arg(reason)
);

-- name: GetLiveProfileByID :one
-- The live check is COALESCE(deleted_at_ms, -1) = 0, not deleted_at_ms = 0, so
-- no partial index of the live rows can serve this lookup by ID.
SELECT namespace_id, id, name, latest, created_by, created_at_ms, updated_at_ms, deleted_at_ms, purge_after_ms,
       deletion_protection
FROM profiles
WHERE namespace_id = sqlc.arg(namespace_id) AND id = sqlc.arg(id) AND COALESCE(deleted_at_ms, -1) = 0;

-- name: GetLiveProfileByName :one
SELECT namespace_id, id, name, latest, created_by, created_at_ms, updated_at_ms, deleted_at_ms, purge_after_ms,
       deletion_protection
FROM profiles
WHERE namespace_id = sqlc.arg(namespace_id) AND name = sqlc.arg(name) AND deleted_at_ms = 0;

-- name: CountLiveProfiles :one
SELECT COUNT(*)
FROM profiles
WHERE namespace_id = sqlc.arg(namespace_id) AND deleted_at_ms = 0;

-- name: ListDeletedProfiles :many
-- The deleted profiles of a namespace after the name after_name and the ID
-- after_id, ordered by name, then by ID.
SELECT namespace_id, id, name, latest, created_by, created_at_ms, updated_at_ms, deleted_at_ms, purge_after_ms,
       deletion_protection
FROM profiles
WHERE namespace_id = sqlc.arg(namespace_id)
  AND deleted_at_ms <> 0
  AND (name > sqlc.arg(after_name) OR (name = sqlc.arg(after_name) AND id > sqlc.arg(after_id)))
ORDER BY name, id
LIMIT sqlc.arg(page_limit);

-- name: ListExpiredProfiles :many
-- The deleted profiles of every namespace whose recovery window ended at or
-- before now_ms, the oldest end first, then by the name of the namespace and
-- the ID in byte order, after the position (after_ms, after_namespace,
-- after_id), with the name of the namespace. An after_ms of -1 reads from the
-- start.
SELECT p.namespace_id, p.id, p.name, p.latest, p.created_by, p.created_at_ms, p.updated_at_ms, p.deleted_at_ms,
       p.purge_after_ms, p.deletion_protection, n.name AS namespace_name
FROM profiles AS p
JOIN namespaces AS n ON n.id = p.namespace_id
WHERE p.deleted_at_ms <> 0 AND p.purge_after_ms <= sqlc.arg(now_ms)
  AND (p.purge_after_ms > sqlc.arg(after_ms)::bigint
    OR (p.purge_after_ms = sqlc.arg(after_ms)::bigint AND (n.name COLLATE "C" > sqlc.arg(after_namespace)::text
      OR (n.name = sqlc.arg(after_namespace)::text AND p.id COLLATE "C" > sqlc.arg(after_id)::text))))
ORDER BY p.purge_after_ms, n.name COLLATE "C", p.id COLLATE "C"
LIMIT sqlc.arg(page_limit);

-- name: ListLiveProfiles :many
-- The live profiles of a namespace after the name after_name, ordered by name.
-- A folder limits the list to the names that start with folder and a slash.
SELECT namespace_id, id, name, latest, created_by, created_at_ms, updated_at_ms, deleted_at_ms, purge_after_ms,
       deletion_protection
FROM profiles
WHERE namespace_id = sqlc.arg(namespace_id)
  AND deleted_at_ms = 0
  AND name > sqlc.arg(after_name)
  AND (CAST(sqlc.arg(folder) AS TEXT) = ''
       OR substr(name, 1, length(CAST(sqlc.arg(folder) AS TEXT)) + 1) = CAST(sqlc.arg(folder) AS TEXT) || '/')
ORDER BY name
LIMIT sqlc.arg(page_limit);

-- name: DeleteProfileReferencesOfProfile :exec
-- The final delete of the reads of each revision of a profile.
DELETE FROM profile_references
WHERE namespace_id = sqlc.arg(namespace_id) AND profile_id = sqlc.arg(profile_id);

-- name: DeleteProfileReferencesOfTarget :exec
-- The final delete of each read of any revision that names target_id.
DELETE FROM profile_references
WHERE namespace_id = sqlc.arg(namespace_id) AND target_id = sqlc.arg(target_id);

-- name: DeleteProfileRevisionUnits :exec
-- The final delete of the sources of each revision of a profile.
DELETE FROM profile_revision_units
WHERE namespace_id = sqlc.arg(namespace_id) AND profile_id = sqlc.arg(profile_id);

-- name: DeleteProfileRevisions :exec
-- The final delete of the revisions of a profile.
DELETE FROM profile_revisions
WHERE namespace_id = sqlc.arg(namespace_id) AND profile_id = sqlc.arg(profile_id);

-- name: ListProfileReferences :many
-- The reads of one revision, in ID order.
SELECT target_id
FROM profile_references
WHERE namespace_id = sqlc.arg(namespace_id) AND profile_id = sqlc.arg(profile_id) AND number = sqlc.arg(number)
ORDER BY target_id;

-- name: ListProfileRevisionUnits :many
-- The sources of the revisions from first to last, in the order of the
-- revision, then in the byte order of the block and the key.
SELECT number, block, unit_key, tool, unit_id, unit_name
FROM profile_revision_units
WHERE namespace_id = sqlc.arg(namespace_id) AND profile_id = sqlc.arg(profile_id)
  AND number >= sqlc.arg(first) AND number <= sqlc.arg(last)
ORDER BY number, block COLLATE "C", unit_key COLLATE "C";

-- name: ListProfileReferrers :many
-- The live profiles whose newest revision reads target_id, ordered by name.
SELECT p.id, p.name, p.latest
FROM profile_references r
JOIN profiles p ON p.namespace_id = r.namespace_id AND p.id = r.profile_id AND p.latest = r.number
WHERE r.namespace_id = sqlc.arg(namespace_id) AND r.target_id = sqlc.arg(target_id) AND p.deleted_at_ms = 0
ORDER BY p.name;

-- name: GetDeletedProfileByID :one
-- A deleted profile that a purge has not removed.
SELECT namespace_id, id, name, latest, created_by, created_at_ms, updated_at_ms, deleted_at_ms, purge_after_ms,
       deletion_protection
FROM profiles
WHERE namespace_id = sqlc.arg(namespace_id) AND id = sqlc.arg(id) AND deleted_at_ms <> 0;

-- name: GetProfileRevision :one
SELECT namespace_id, profile_id, number, document, document_sha256, author, created_at_ms, reason
FROM profile_revisions
WHERE namespace_id = sqlc.arg(namespace_id) AND profile_id = sqlc.arg(profile_id) AND number = sqlc.arg(number);

-- name: ListProfileRevisions :many
-- The revisions of a profile with a number below before_number, newest first.
SELECT namespace_id, profile_id, number, document, document_sha256, author, created_at_ms, reason
FROM profile_revisions
WHERE namespace_id = sqlc.arg(namespace_id) AND profile_id = sqlc.arg(profile_id)
  AND number < sqlc.arg(before_number)
ORDER BY number DESC
LIMIT sqlc.arg(page_limit);

-- name: CountProfileAttachmentsOfProfile :one
-- The number of attachments of one profile.
SELECT COUNT(*)
FROM profile_attachments
WHERE namespace_id = sqlc.arg(namespace_id) AND profile_id = sqlc.arg(profile_id);

-- name: DeleteProfileAttachment :execrows
DELETE FROM profile_attachments
WHERE namespace_id = sqlc.arg(namespace_id) AND id = sqlc.arg(id) AND version = sqlc.arg(version);

-- name: DeleteProfileAttachmentsOfObject :many
-- Removes the attachments that a unit or a collection of the namespace holds,
-- when the object goes for good.
DELETE FROM profile_attachments
WHERE namespace_id = (SELECT n.id FROM namespaces AS n WHERE n.name = sqlc.arg(namespace))
    AND object_kind = sqlc.arg(object_kind) AND object_id = sqlc.arg(object_id)
RETURNING id;

-- name: DeleteProfileAttachmentsOfProfile :many
-- Removes the attachments of a deleted profile before its purge.
DELETE FROM profile_attachments
WHERE namespace_id = sqlc.arg(namespace_id) AND profile_id = sqlc.arg(profile_id)
RETURNING id;

-- name: GetProfileAttachment :many
-- One attachment. The names are the names that the stable ID of its object has
-- now. A deleted unit keeps its name until its purge.
-- Two units with one ID give two rows, and the caller refuses them.
SELECT a.id, a.profile_id, a.object_kind, a.object_id, a.tag, a."position", a.authority_id, a.created_by,
    a.created_at_ms, a.version,
    COALESCE(u.tool, d.tool, '')::text AS unit_tool,
    COALESCE(u.name, d.name, '')::text AS unit_name,
    COALESCE(c.name, '')::text AS collection_name
FROM profile_attachments AS a
JOIN namespaces AS n ON n.id = a.namespace_id
LEFT JOIN inventory AS u ON a.object_kind = 'unit' AND u.namespace = n.name AND u.unit_id = a.object_id
LEFT JOIN inventory_deleted AS d ON a.object_kind = 'unit' AND d.namespace = n.name AND d.unit_id = a.object_id
LEFT JOIN collections AS c ON a.object_kind = 'collection' AND c.namespace = n.name AND c.id = a.object_id
WHERE a.namespace_id = sqlc.arg(namespace_id) AND a.id = sqlc.arg(id);

-- name: GetProfileAttachmentVersion :one
-- The version of one attachment, with no other column: a detach reads it from a
-- row that does not decode.
SELECT version
FROM profile_attachments
WHERE namespace_id = sqlc.arg(namespace_id) AND id = sqlc.arg(id);

-- name: InsertProfileAttachment :exec
INSERT INTO profile_attachments (
    namespace_id, id, profile_id, object_kind, object_id, tag, "position", authority_id, created_by, created_at_ms,
    version
) VALUES (
    sqlc.arg(namespace_id), sqlc.arg(id), sqlc.arg(profile_id), sqlc.arg(object_kind), sqlc.arg(object_id),
    sqlc.arg(tag), sqlc.arg(position), sqlc.arg(authority_id), sqlc.arg(created_by), sqlc.arg(created_at_ms),
    sqlc.arg(version)
);

-- name: ListProfileAttachments :many
-- One page of the attachments of a namespace, ordered by ID. An empty
-- profile_id means each profile, and an empty object_kind means each object.
SELECT a.id, a.profile_id, a.object_kind, a.object_id, a.tag, a."position", a.authority_id, a.created_by,
    a.created_at_ms, a.version,
    COALESCE(u.tool, d.tool, '')::text AS unit_tool,
    COALESCE(u.name, d.name, '')::text AS unit_name,
    COALESCE(c.name, '')::text AS collection_name
FROM profile_attachments AS a
JOIN namespaces AS n ON n.id = a.namespace_id
LEFT JOIN inventory AS u ON a.object_kind = 'unit' AND u.namespace = n.name AND u.unit_id = a.object_id
LEFT JOIN inventory_deleted AS d ON a.object_kind = 'unit' AND d.namespace = n.name AND d.unit_id = a.object_id
LEFT JOIN collections AS c ON a.object_kind = 'collection' AND c.namespace = n.name AND c.id = a.object_id
WHERE a.namespace_id = sqlc.arg(namespace_id) AND a.id COLLATE "C" > sqlc.arg(after_id)
    AND (sqlc.arg(profile_id)::text = '' OR a.profile_id = sqlc.arg(profile_id))
    AND (sqlc.arg(object_kind)::text = ''
        OR (a.object_kind = sqlc.arg(object_kind) AND a.object_id = sqlc.arg(object_id)))
ORDER BY a.id COLLATE "C"
LIMIT sqlc.arg(page_limit)::bigint;

-- name: ListProfileAttachmentsForUnit :many
-- The attachments that cover a live unit, in merge order: the namespace, the
-- collection that holds the unit now, the unit, each by position. One statement
-- reads all, because each start of a job makes this read. A unit with no
-- attachment gives one row with attached = false. No row means that the
-- namespace holds no such unit.
-- Defense in depth: the ID of a collection is unique in the database, so the
-- join on c.id finds one row. The namespace in that join stays so that a schema
-- without the constraint gives no name of another namespace.
SELECT (a.id IS NOT NULL)::boolean AS attached,
    COALESCE(a.id, '')::text AS id,
    COALESCE(a.profile_id, '')::text AS profile_id,
    COALESCE(a.object_kind, '')::text AS object_kind,
    COALESCE(a.object_id, '')::text AS object_id,
    COALESCE(a.tag, '')::text AS tag,
    COALESCE(a."position", 0)::bigint AS "position",
    COALESCE(a.authority_id, '')::text AS authority_id,
    COALESCE(a.created_by, '')::text AS created_by,
    COALESCE(a.created_at_ms, 0)::bigint AS created_at_ms,
    COALESCE(a.version, 0)::bigint AS version,
    COALESCE(u.tool, d.tool, '')::text AS unit_tool,
    COALESCE(u.name, d.name, '')::text AS unit_name,
    COALESCE(c.name, '')::text AS collection_name
FROM inventory AS target
JOIN namespaces AS n ON n.name = target.namespace
LEFT JOIN profile_attachments AS a ON a.namespace_id = n.id
    AND (a.object_kind = 'namespace'
        OR (a.object_kind = 'unit' AND a.object_id = target.unit_id)
        OR (a.object_kind = 'collection' AND a.object_id = (
            SELECT mc.id
            FROM collection_members AS m
            JOIN collections AS mc ON mc.namespace = m.namespace AND mc.name_key = m.collection_key
            WHERE m.unit_id = target.unit_id AND m.namespace = n.name
        )))
LEFT JOIN inventory AS u ON a.object_kind = 'unit' AND u.namespace = n.name AND u.unit_id = a.object_id
LEFT JOIN inventory_deleted AS d ON a.object_kind = 'unit' AND d.namespace = n.name AND d.unit_id = a.object_id
LEFT JOIN collections AS c ON a.object_kind = 'collection' AND c.namespace = n.name AND c.id = a.object_id
WHERE target.namespace = sqlc.arg(namespace) AND target.unit_id = sqlc.arg(unit_id)
ORDER BY CASE a.object_kind WHEN 'namespace' THEN 1 WHEN 'collection' THEN 2 ELSE 3 END, a."position";

-- name: ListProfileAttachmentsOfProfile :many
-- The first attachments of one profile, ordered by ID.
SELECT a.id, a.profile_id, a.object_kind, a.object_id, a.tag, a."position", a.authority_id, a.created_by,
    a.created_at_ms, a.version,
    COALESCE(u.tool, d.tool, '')::text AS unit_tool,
    COALESCE(u.name, d.name, '')::text AS unit_name,
    COALESCE(c.name, '')::text AS collection_name
FROM profile_attachments AS a
JOIN namespaces AS n ON n.id = a.namespace_id
LEFT JOIN inventory AS u ON a.object_kind = 'unit' AND u.namespace = n.name AND u.unit_id = a.object_id
LEFT JOIN inventory_deleted AS d ON a.object_kind = 'unit' AND d.namespace = n.name AND d.unit_id = a.object_id
LEFT JOIN collections AS c ON a.object_kind = 'collection' AND c.namespace = n.name AND c.id = a.object_id
WHERE a.namespace_id = sqlc.arg(namespace_id) AND a.profile_id = sqlc.arg(profile_id)
ORDER BY a.id COLLATE "C"
LIMIT sqlc.arg(page_limit);

-- name: ListProfileAttachmentSlots :many
-- The profile and the position of each attachment that one object holds.
SELECT profile_id, "position"
FROM profile_attachments
WHERE namespace_id = sqlc.arg(namespace_id) AND object_kind = sqlc.arg(object_kind)
    AND object_id = sqlc.arg(object_id)
ORDER BY "position";

-- name: SetProfileAttachmentAuthority :execrows
UPDATE profile_attachments
SET authority_id = sqlc.arg(authority_id), version = version + 1
WHERE namespace_id = sqlc.arg(namespace_id) AND id = sqlc.arg(id) AND version = sqlc.arg(version);

-- name: CountProfileTags :one
-- The number of tags of a profile. latest is not a row.
SELECT COUNT(*)
FROM profile_tags
WHERE namespace_id = sqlc.arg(namespace_id) AND profile_id = sqlc.arg(profile_id);

-- name: DeleteProfileTag :execrows
-- Deletes a tag that names the revision number. It changes no row when the tag
-- names another revision or does not exist.
DELETE FROM profile_tags
WHERE namespace_id = sqlc.arg(namespace_id) AND profile_id = sqlc.arg(profile_id) AND name = sqlc.arg(name)
  AND number = sqlc.arg(number);

-- name: DeleteProfileTagsOfProfile :exec
-- The final delete of the tags of a profile.
DELETE FROM profile_tags
WHERE namespace_id = sqlc.arg(namespace_id) AND profile_id = sqlc.arg(profile_id);

-- name: GetProfileTag :one
SELECT namespace_id, profile_id, name, number, updated_by, updated_at_ms
FROM profile_tags
WHERE namespace_id = sqlc.arg(namespace_id) AND profile_id = sqlc.arg(profile_id) AND name = sqlc.arg(name);

-- name: InsertProfileTag :exec
INSERT INTO profile_tags (namespace_id, profile_id, name, number, updated_by, updated_at_ms)
VALUES (
    sqlc.arg(namespace_id), sqlc.arg(profile_id), sqlc.arg(name), sqlc.arg(number), sqlc.arg(updated_by),
    sqlc.arg(updated_at_ms)
);

-- name: ListProfileTags :many
-- The tags of a profile, ordered by name.
SELECT namespace_id, profile_id, name, number, updated_by, updated_at_ms
FROM profile_tags
WHERE namespace_id = sqlc.arg(namespace_id) AND profile_id = sqlc.arg(profile_id)
ORDER BY name;

-- name: MoveProfileTag :execrows
-- Moves a tag from the revision base to the revision next. It changes no row
-- when the tag names another revision or does not exist.
UPDATE profile_tags
SET number = sqlc.arg(next), updated_by = sqlc.arg(updated_by), updated_at_ms = sqlc.arg(updated_at_ms)
WHERE namespace_id = sqlc.arg(namespace_id) AND profile_id = sqlc.arg(profile_id) AND name = sqlc.arg(name)
  AND number = sqlc.arg(base);

-- name: DeleteProfileLabels :exec
-- Deletes each label of a profile, before the write of its new labels.
DELETE FROM profile_labels
WHERE namespace_id = sqlc.arg(namespace_id) AND profile_id = sqlc.arg(profile_id);

-- name: InsertProfileLabel :exec
INSERT INTO profile_labels (namespace_id, profile_id, label_key, label_value)
VALUES (sqlc.arg(namespace_id), sqlc.arg(profile_id), sqlc.arg(label_key), sqlc.arg(label_value));

-- name: ListProfileLabelValues :many
-- Each label key and value of the live profiles of a namespace, once, in key
-- order and value order.
SELECT l.label_key, l.label_value
FROM profile_labels l
JOIN profiles p ON p.namespace_id = l.namespace_id AND p.id = l.profile_id
WHERE l.namespace_id = sqlc.arg(namespace_id) AND p.deleted_at_ms = 0
GROUP BY l.label_key, l.label_value
ORDER BY l.label_key COLLATE "C", l.label_value COLLATE "C";

-- name: ListProfileLabels :many
-- The labels of a profile, in key order.
SELECT label_key, label_value
FROM profile_labels
WHERE namespace_id = sqlc.arg(namespace_id) AND profile_id = sqlc.arg(profile_id)
ORDER BY label_key COLLATE "C";

-- name: DeleteProfileRetractionsOfProfile :exec
-- The final delete of the retractions of a profile.
DELETE FROM profile_retractions
WHERE namespace_id = sqlc.arg(namespace_id) AND profile_id = sqlc.arg(profile_id);

-- name: GetProfileRetraction :one
SELECT namespace_id, profile_id, number, replacement, reason, retracted_by, retracted_at_ms
FROM profile_retractions
WHERE namespace_id = sqlc.arg(namespace_id) AND profile_id = sqlc.arg(profile_id) AND number = sqlc.arg(number);

-- name: InsertProfileRetraction :exec
INSERT INTO profile_retractions (
    namespace_id, profile_id, number, replacement, reason, retracted_by, retracted_at_ms
) VALUES (
    sqlc.arg(namespace_id), sqlc.arg(profile_id), sqlc.arg(number), sqlc.arg(replacement), sqlc.arg(reason),
    sqlc.arg(retracted_by), sqlc.arg(retracted_at_ms)
);

-- name: ListProfileRetractions :many
-- The retractions of a profile, in revision order.
SELECT namespace_id, profile_id, number, replacement, reason, retracted_by, retracted_at_ms
FROM profile_retractions
WHERE namespace_id = sqlc.arg(namespace_id) AND profile_id = sqlc.arg(profile_id)
ORDER BY number;

-- name: MoveProfileLatest :execrows
-- Moves the newest revision from base to next. It changes no row when the
-- newest revision is another.
-- The live check is COALESCE(deleted_at_ms, -1) = 0, not deleted_at_ms = 0, so
-- no partial index of the live rows can serve this lookup by ID.
UPDATE profiles
SET latest = sqlc.arg(next), updated_at_ms = sqlc.arg(updated_at_ms)
WHERE namespace_id = sqlc.arg(namespace_id) AND id = sqlc.arg(id) AND COALESCE(deleted_at_ms, -1) = 0
  AND latest = sqlc.arg(base);

-- name: MarkProfileDeleted :execrows
-- Frees the name of a live profile and sets the end of its recovery window. A
-- non-zero if_latest must be the newest revision.
-- The live check is COALESCE(deleted_at_ms, -1) = 0, not deleted_at_ms = 0, so
-- no partial index of the live rows can serve this lookup by ID.
UPDATE profiles
SET deleted_at_ms = sqlc.arg(deleted_at_ms), purge_after_ms = sqlc.arg(purge_after_ms)
WHERE namespace_id = sqlc.arg(namespace_id) AND id = sqlc.arg(id) AND COALESCE(deleted_at_ms, -1) = 0
  AND (CAST(sqlc.arg(if_latest) AS BIGINT) = 0 OR latest = CAST(sqlc.arg(if_latest) AS BIGINT));

-- name: PurgeProfile :execrows
-- The final delete of a deleted profile whose recovery window ended at or
-- before due_by_ms. The caller deletes its child rows first.
DELETE FROM profiles
WHERE namespace_id = sqlc.arg(namespace_id) AND id = sqlc.arg(id) AND deleted_at_ms <> 0
  AND purge_after_ms <= sqlc.arg(due_by_ms);

-- name: RestoreProfile :execrows
-- Brings back a deleted profile whose recovery window ends after now_ms.
UPDATE profiles
SET deleted_at_ms = 0, purge_after_ms = 0
WHERE namespace_id = sqlc.arg(namespace_id) AND id = sqlc.arg(id) AND deleted_at_ms <> 0
  AND purge_after_ms > sqlc.arg(now_ms);

-- name: SetProfileSettings :execrows
-- Sets the settings of a live profile. A non-zero if_latest must be the
-- newest revision.
-- The live check is COALESCE(deleted_at_ms, -1) = 0, not deleted_at_ms = 0, so
-- no partial index of the live rows can serve this lookup by ID.
UPDATE profiles
SET deletion_protection = sqlc.arg(deletion_protection)
WHERE namespace_id = sqlc.arg(namespace_id) AND id = sqlc.arg(id) AND COALESCE(deleted_at_ms, -1) = 0
  AND (CAST(sqlc.arg(if_latest) AS BIGINT) = 0 OR latest = CAST(sqlc.arg(if_latest) AS BIGINT));

-- name: DeleteEndedProfileOpenSessions :execrows
-- Removes at most page_limit sessions that ended at or before now_ms, in any
-- namespace, the oldest end first.
DELETE FROM profile_open_sessions
WHERE (namespace_id, id) IN (
    SELECT s.namespace_id, s.id
    FROM profile_open_sessions AS s
    WHERE s.expires_at_ms <= sqlc.arg(now_ms)
    ORDER BY s.expires_at_ms, s.namespace_id, s.id
    LIMIT sqlc.arg(page_limit)::BIGINT
);

-- name: DeleteProfileOpenSessionsOfProfile :exec
-- The final delete of the open sessions whose root is a profile.
DELETE FROM profile_open_sessions
WHERE namespace_id = sqlc.arg(namespace_id) AND root_profile_id = sqlc.arg(root_profile_id);

-- name: DeleteProfileOpenSession :execrows
-- Removes the session of the owner, ended or not. No row removed means that
-- the session does not exist or belongs to another owner.
DELETE FROM profile_open_sessions
WHERE namespace_id = sqlc.arg(namespace_id) AND id = sqlc.arg(id)
  AND owner_kind = sqlc.arg(owner_kind) AND owner_id = sqlc.arg(owner_id);

-- name: GetProfileOpenSession :one
-- The session of the owner that has not ended at now_ms.
SELECT namespace_id, id, root_profile_id, owner_kind, owner_id, consumer, paths, sealed,
       created_at_ms, expires_at_ms
FROM profile_open_sessions
WHERE namespace_id = sqlc.arg(namespace_id) AND id = sqlc.arg(id)
  AND owner_kind = sqlc.arg(owner_kind) AND owner_id = sqlc.arg(owner_id)
  AND expires_at_ms > sqlc.arg(now_ms);

-- name: InsertProfileOpenSession :exec
INSERT INTO profile_open_sessions (
    namespace_id, id, root_profile_id, owner_kind, owner_id, consumer, paths, sealed,
    created_at_ms, expires_at_ms
) VALUES (
    sqlc.arg(namespace_id), sqlc.arg(id), sqlc.arg(root_profile_id), sqlc.arg(owner_kind), sqlc.arg(owner_id),
    sqlc.arg(consumer), sqlc.arg(paths), sqlc.arg(sealed), sqlc.arg(created_at_ms), sqlc.arg(expires_at_ms)
);

-- name: DeleteProxyRuleSet :execrows
-- The caller checks the fence in the same transaction. A row of another
-- version is not removed.
DELETE FROM proxy_rule_sets
WHERE namespace_id = (SELECT n.id FROM namespaces AS n WHERE n.name = sqlc.arg(namespace))
  AND scope_kind = sqlc.arg(scope_kind) AND unit_id = sqlc.arg(unit_id) AND version = sqlc.arg(version)::BIGINT;

-- name: GetProxyRuleSet :one
-- The namespace, the kind and the unit ID are the whole key: a unit scope never
-- reads the row of its namespace.
SELECT p.document, p.digest, p.version, p.updated_at_ms
FROM proxy_rule_sets AS p
JOIN namespaces AS n ON n.id = p.namespace_id
WHERE n.name = sqlc.arg(namespace) AND p.scope_kind = sqlc.arg(scope_kind) AND p.unit_id = sqlc.arg(unit_id);

-- name: InsertProxyRuleSet :execrows
-- The caller checks the fence in the same transaction. A scope that has a set
-- is not written.
INSERT INTO proxy_rule_sets (namespace_id, scope_kind, unit_id, document, digest, version, updated_at_ms)
VALUES (
    (SELECT n.id FROM namespaces AS n WHERE n.name = sqlc.arg(namespace)),
    sqlc.arg(scope_kind), sqlc.arg(unit_id), sqlc.arg(document), sqlc.arg(digest), 1, sqlc.arg(updated_at_ms)
)
ON CONFLICT (namespace_id, scope_kind, unit_id) DO NOTHING;

-- name: ListUnitProxyRuleSets :many
-- The proxy rule set of each unit of the namespace, in the order of the unit
-- ID. The set of the namespace itself is not in the result.
SELECT p.unit_id, p.document, p.digest, p.version, p.updated_at_ms
FROM proxy_rule_sets AS p
JOIN namespaces AS n ON n.id = p.namespace_id
WHERE n.name = sqlc.arg(namespace) AND p.scope_kind = 'unit'
ORDER BY p.unit_id COLLATE "C";

-- name: UpdateProxyRuleSet :execrows
-- A row of another version than the one that the caller read is not written.
UPDATE proxy_rule_sets
SET document = sqlc.arg(document), digest = sqlc.arg(digest), version = sqlc.arg(version)::BIGINT + 1,
    updated_at_ms = sqlc.arg(updated_at_ms)
WHERE namespace_id = (SELECT n.id FROM namespaces AS n WHERE n.name = sqlc.arg(namespace))
  AND scope_kind = sqlc.arg(scope_kind) AND unit_id = sqlc.arg(unit_id) AND version = sqlc.arg(version)::BIGINT;

-- name: InsertManualLock :execrows
-- Records the manual lock of one object. A row that exists for the object is
-- not written. The caller checks the fence in the same transaction.
INSERT INTO manual_locks (kind, object_id, namespace, holder, reason, since_ms)
VALUES ($1, $2, $3, $4, $5, $6)
ON CONFLICT (kind, object_id) DO NOTHING;

-- name: GetManualLock :one
SELECT holder, reason, since_ms
FROM manual_locks
WHERE kind = $1 AND object_id = $2;

-- name: GetManualLockForUpdate :one
-- Reads the lock and holds a row lock until the transaction ends, so that a
-- removal and a new lock cannot interleave between the read and the delete.
SELECT holder, reason, since_ms
FROM manual_locks
WHERE kind = $1 AND object_id = $2
FOR UPDATE;

-- name: DeleteManualLock :execrows
-- Deletes the lock that the caller read, and no other lock: the holder and the
-- time must match too.
DELETE FROM manual_locks
WHERE kind = $1 AND object_id = $2 AND holder = $3 AND since_ms = $4;

-- name: DeleteManualLocksOfObject :exec
-- Removes the manual lock of one object by its kind and its stable ID. The purge
-- of a unit and the delete of a collection call it in the same transaction as
-- their own rows. Defense in depth: the kind is in the filter too, so that an ID
-- of one kind never removes the lock of another kind.
DELETE FROM manual_locks
WHERE kind = $1 AND object_id = $2;

-- name: GetCoveringManualLocks :one
-- The manual locks that can cover one unit: its own lock, the lock of the
-- collection it is in now, and the lock of its namespace. No row means that the inventory holds no such unit.
SELECT ul.holder AS unit_holder, ul.reason AS unit_reason, ul.since_ms AS unit_since_ms,
       cl.holder AS collection_holder, cl.reason AS collection_reason, cl.since_ms AS collection_since_ms,
       nl.holder AS namespace_holder, nl.reason AS namespace_reason, nl.since_ms AS namespace_since_ms,
       c.name AS collection_name
FROM inventory AS i
LEFT JOIN collection_members AS m ON m.unit_id = i.unit_id
LEFT JOIN collections AS c ON c.namespace = m.namespace AND c.name_key = m.collection_key
LEFT JOIN manual_locks AS ul ON ul.kind = 'unit' AND ul.object_id = i.unit_id
LEFT JOIN manual_locks AS cl ON cl.kind = 'collection' AND cl.object_id = c.id
LEFT JOIN namespaces AS ns ON ns.name = i.namespace
LEFT JOIN manual_locks AS nl ON nl.kind = 'namespace' AND nl.object_id = ns.id
WHERE i.namespace = $1 AND i.tool = $2 AND i.name = $3;

-- name: GetCoveringManualLocksByUnitID :one
-- The same locks as GetCoveringManualLocks, found by the stable unit ID of the
-- unit in the namespace. A rename of the unit does not hide its locks. No row
-- means that the inventory holds no such unit: the caller fails closed.
SELECT i.tool AS unit_tool, i.name AS unit_name,
       ul.holder AS unit_holder, ul.reason AS unit_reason, ul.since_ms AS unit_since_ms,
       cl.holder AS collection_holder, cl.reason AS collection_reason, cl.since_ms AS collection_since_ms,
       nl.holder AS namespace_holder, nl.reason AS namespace_reason, nl.since_ms AS namespace_since_ms,
       c.name AS collection_name
FROM inventory AS i
LEFT JOIN collection_members AS m ON m.unit_id = i.unit_id
LEFT JOIN collections AS c ON c.namespace = m.namespace AND c.name_key = m.collection_key
LEFT JOIN manual_locks AS ul ON ul.kind = 'unit' AND ul.object_id = i.unit_id
LEFT JOIN manual_locks AS cl ON cl.kind = 'collection' AND cl.object_id = c.id
LEFT JOIN namespaces AS ns ON ns.name = i.namespace
LEFT JOIN manual_locks AS nl ON nl.kind = 'namespace' AND nl.object_id = ns.id
WHERE i.namespace = sqlc.arg(namespace) AND i.unit_id = sqlc.arg(unit_id);

-- name: DeleteExpiredIdempotencyRecord :exec
-- Deletes the record of the name when it is past its period: a record past
-- record_ttl_ms, or a pending record past pending_ttl_ms. The time is the
-- clock of the database. A non-zero now_override_ms replaces it, for tests.
DELETE FROM idempotency_records
WHERE principal = sqlc.arg(principal) AND method = sqlc.arg(method) AND path = sqlc.arg(path)
  AND idem_key = sqlc.arg(idem_key)
  AND (created_at_ms < (
         CASE WHEN sqlc.arg(now_override_ms)::bigint <> 0 THEN sqlc.arg(now_override_ms)::bigint
            ELSE (extract(epoch FROM clock_timestamp()) * 1000)::bigint END) - sqlc.arg(record_ttl_ms)
       OR (status = 0 AND created_at_ms < (
         CASE WHEN sqlc.arg(now_override_ms)::bigint <> 0 THEN sqlc.arg(now_override_ms)::bigint
            ELSE (extract(epoch FROM clock_timestamp()) * 1000)::bigint END) - sqlc.arg(pending_ttl_ms)));

-- name: InsertIdempotencyRecord :execrows
-- Writes a pending record. It changes no row when a record holds the name.
-- created_at_ms is the clock of the database. A non-zero now_override_ms
-- replaces it, for tests.
INSERT INTO idempotency_records (
    principal, method, path, idem_key, fingerprint, token, status, headers, body, created_at_ms
) VALUES (
    sqlc.arg(principal), sqlc.arg(method), sqlc.arg(path), sqlc.arg(idem_key), sqlc.arg(fingerprint),
    sqlc.arg(token), 0, '', ''::bytea,
    CASE WHEN sqlc.arg(now_override_ms)::bigint <> 0 THEN sqlc.arg(now_override_ms)::bigint
            ELSE (extract(epoch FROM clock_timestamp()) * 1000)::bigint END
)
ON CONFLICT (principal, method, path, idem_key) DO NOTHING;

-- name: GetIdempotencyRecord :one
SELECT fingerprint, token, status, headers, body, created_at_ms
FROM idempotency_records
WHERE principal = sqlc.arg(principal) AND method = sqlc.arg(method) AND path = sqlc.arg(path)
  AND idem_key = sqlc.arg(idem_key);

-- name: LockIdempotencyReservation :one
-- Wait for a competing writer before sampling the clock in the update.
SELECT token FROM idempotency_records
WHERE principal = sqlc.arg(principal) AND method = sqlc.arg(method) AND path = sqlc.arg(path)
  AND idem_key = sqlc.arg(idem_key) FOR UPDATE;

-- name: AttachIdempotencyFingerprint :execrows
UPDATE idempotency_records SET fingerprint = sqlc.arg(fingerprint)
WHERE principal = sqlc.arg(principal) AND method = sqlc.arg(method) AND path = sqlc.arg(path)
  AND idem_key = sqlc.arg(idem_key) AND token = sqlc.arg(token)
  AND status = 0 AND length(fingerprint) = 0
  AND created_at_ms >= (
    CASE WHEN sqlc.arg(now_override_ms)::bigint <> 0 THEN sqlc.arg(now_override_ms)::bigint
            ELSE (extract(epoch FROM clock_timestamp()) * 1000)::bigint END) - sqlc.arg(ttl_ms)::bigint;

-- name: GetLiveIdempotencyFingerprint :one
SELECT fingerprint FROM idempotency_records
WHERE principal = sqlc.arg(principal) AND method = sqlc.arg(method) AND path = sqlc.arg(path)
  AND idem_key = sqlc.arg(idem_key) AND token = sqlc.arg(token)
  AND status <> 0
  AND created_at_ms >= (
    CASE WHEN sqlc.arg(now_override_ms)::bigint <> 0 THEN sqlc.arg(now_override_ms)::bigint
            ELSE (extract(epoch FROM clock_timestamp()) * 1000)::bigint END) - sqlc.arg(ttl_ms)::bigint;

-- name: CompleteIdempotencyRecord :execrows
-- Stores the final answer of the pending record that holds token. It changes
-- no row when another request holds the record or the record is done.
-- Defense in depth: BeginStream returns a token only after it stores the
-- fingerprint. The check of the length does not rely on that.
UPDATE idempotency_records
SET status = sqlc.arg(status), headers = sqlc.arg(headers), body = sqlc.arg(body)
WHERE principal = sqlc.arg(principal) AND method = sqlc.arg(method) AND path = sqlc.arg(path)
  AND idem_key = sqlc.arg(idem_key) AND token = sqlc.arg(token) AND status = 0 AND length(fingerprint) > 0;

-- name: AbandonIdempotencyRecord :exec
DELETE FROM idempotency_records
WHERE principal = sqlc.arg(principal) AND method = sqlc.arg(method) AND path = sqlc.arg(path)
  AND idem_key = sqlc.arg(idem_key) AND token = sqlc.arg(token) AND status = 0;

-- name: SweepIdempotencyRecords :execrows
-- The time is the clock of the database. A non-zero now_override_ms replaces
-- it, for tests.
DELETE FROM idempotency_records
WHERE created_at_ms < (
         CASE WHEN sqlc.arg(now_override_ms)::bigint <> 0 THEN sqlc.arg(now_override_ms)::bigint
            ELSE (extract(epoch FROM clock_timestamp()) * 1000)::bigint END) - sqlc.arg(record_ttl_ms)
   OR (status = 0 AND created_at_ms < (
         CASE WHEN sqlc.arg(now_override_ms)::bigint <> 0 THEN sqlc.arg(now_override_ms)::bigint
            ELSE (extract(epoch FROM clock_timestamp()) * 1000)::bigint END) - sqlc.arg(pending_ttl_ms));

-- name: GetIdempotencyServerKeyShared :one
-- The share lock keeps a reset by another process from changing the row before
-- the transaction ends.
SELECT wrapped_key, wrapper_id FROM idempotency_server_key WHERE id = 1 FOR SHARE;

-- name: GetIdempotencyServerKeyExclusive :one
-- A reset takes this lock. Two processes that hold the share lock and then
-- write the row wait for each other, so a reset starts again with this lock.
SELECT wrapped_key, wrapper_id FROM idempotency_server_key WHERE id = 1 FOR UPDATE;

-- name: InsertIdempotencyServerKey :exec
-- It changes no row when a key is in place: the first writer wins.
INSERT INTO idempotency_server_key (id, wrapped_key, wrapper_id)
VALUES (1, sqlc.arg(wrapped_key), sqlc.arg(wrapper_id))
ON CONFLICT DO NOTHING;

-- name: ReplaceIdempotencyServerKey :execrows
-- It changes no row when another process replaced the key first.
UPDATE idempotency_server_key
SET wrapped_key = sqlc.arg(new_wrapped_key), wrapper_id = sqlc.arg(new_wrapper_id)
WHERE id = 1 AND wrapped_key = sqlc.arg(old_wrapped_key);

-- name: DeleteAllIdempotencyRecords :exec
DELETE FROM idempotency_records;

-- name: GetAuditChainCheck :one
-- The stored result of the scheduled audit chain check. No row means no check
-- ran.
SELECT checked_at_ms, invalid FROM audit_chain_check WHERE id = 1;

-- name: SaveAuditChainCheckResult :exec
-- Stores the count of scopes that did not match, with the time of the clock
-- of the store read in the statement.
INSERT INTO audit_chain_check (id, checked_at_ms, invalid)
VALUES (1, FLOOR(EXTRACT(EPOCH FROM clock_timestamp()) * 1000)::bigint, sqlc.arg('invalid')::bigint)
ON CONFLICT (id) DO UPDATE SET checked_at_ms = excluded.checked_at_ms, invalid = excluded.invalid;

-- name: ListAuditChainMarks :many
-- The marks of checkpoint mismatches, one for each scope.
SELECT scope, epoch, sequence, marked_at_ms FROM audit_chain_mark ORDER BY scope;

-- name: SaveAuditChainMark :exec
-- Stores the mark of a checkpoint mismatch of one scope. The first mark of a
-- scope in an epoch stays, and a mark of a newer epoch replaces the older
-- one. The time of the mark is the clock of the store, read in the statement.
INSERT INTO audit_chain_mark (scope, epoch, sequence, marked_at_ms)
VALUES (
    sqlc.arg('scope')::text, sqlc.arg('epoch')::bigint, sqlc.arg('sequence')::bigint,
    FLOOR(EXTRACT(EPOCH FROM clock_timestamp()) * 1000)::bigint
)
ON CONFLICT (scope) DO UPDATE SET epoch = excluded.epoch, sequence = excluded.sequence,
    marked_at_ms = excluded.marked_at_ms
WHERE audit_chain_mark.epoch < excluded.epoch;

-- name: NextJobSeq :one
-- The sequence number of the next job of a namespace. The write transaction
-- holds the namespace row FOR UPDATE, so two creates of one namespace never read
-- the same maximum. The unique index on (namespace_id, seq) refuses a duplicate.
SELECT (COALESCE(MAX(j.seq), 0) + 1)::bigint AS seq
FROM jobs AS j
JOIN namespaces AS n ON n.id = j.namespace_id
WHERE n.name = sqlc.arg(namespace);

-- name: InsertJob :exec
INSERT INTO jobs (
    id, namespace_id, unit_id, seq, state, wait, current_phase, current_changes, current_operation,
    idempotency_key, version, body, created_at_ms, updated_at_ms, state_changed_at_ms
) VALUES (
    sqlc.arg(id), (SELECT n.id FROM namespaces AS n WHERE n.name = sqlc.arg(namespace)), sqlc.arg(unit_id),
    sqlc.arg(seq), sqlc.arg(state), sqlc.arg(wait), sqlc.arg(current_phase), sqlc.arg(current_changes),
    sqlc.arg(current_operation), sqlc.arg(idempotency_key), sqlc.arg(version), sqlc.arg(body),
    sqlc.arg(created_at_ms), sqlc.arg(updated_at_ms), sqlc.arg(state_changed_at_ms)
);

-- name: GetJob :one
SELECT j.id, n.name AS namespace, j.namespace_id, j.unit_id, j.seq, j.state, j.wait, j.current_phase, j.current_changes,
       j.current_operation, j.idempotency_key, j.version, j.body, j.created_at_ms, j.updated_at_ms,
       j.state_changed_at_ms
FROM jobs AS j
JOIN namespaces AS n ON n.id = j.namespace_id
WHERE j.id = sqlc.arg(id);

-- name: GetJobByKey :one
SELECT j.id, n.name AS namespace, j.namespace_id, j.unit_id, j.seq, j.state, j.wait, j.current_phase, j.current_changes,
       j.current_operation, j.idempotency_key, j.version, j.body, j.created_at_ms, j.updated_at_ms,
       j.state_changed_at_ms
FROM jobs AS j
JOIN namespaces AS n ON n.id = j.namespace_id
WHERE n.name = sqlc.arg(namespace) AND j.idempotency_key = sqlc.arg(idempotency_key);

-- name: UpdateJob :execrows
-- It changes no row when the stored version is not the one that the caller
-- read. The query never sets or changes a key: only an update that carries
-- the clear signal clears the stored key.
UPDATE jobs
SET state = sqlc.arg(state), wait = sqlc.arg(wait), current_phase = sqlc.arg(current_phase),
    current_changes = sqlc.arg(current_changes), current_operation = sqlc.arg(current_operation),
    version = sqlc.arg(version), body = sqlc.arg(body), updated_at_ms = sqlc.arg(updated_at_ms),
    state_changed_at_ms = sqlc.arg(state_changed_at_ms),
    idempotency_key = CASE WHEN sqlc.arg(clear_key)::boolean THEN '' ELSE idempotency_key END
WHERE id = sqlc.arg(id) AND version = sqlc.arg(prev_version);

-- name: CountOpenJobsOfUnit :one
SELECT COUNT(*) FROM jobs AS j
JOIN namespaces AS n ON n.id = j.namespace_id
WHERE n.name = sqlc.arg(namespace) AND j.unit_id = sqlc.arg(unit_id)
  AND j.state NOT IN ('succeeded', 'failed', 'canceled', 'rejected', 'expired', 'blocked');

-- name: CountOpenJobsOfNamespace :one
SELECT COUNT(*) FROM jobs AS j
JOIN namespaces AS n ON n.id = j.namespace_id
WHERE n.name = sqlc.arg(namespace)
  AND j.state NOT IN ('succeeded', 'failed', 'canceled', 'rejected', 'expired', 'blocked');

-- name: ListOpenJobsWithText :many
-- The jobs of a namespace that are not terminal and whose body holds the text,
-- oldest first, with the size of each body. The caller decodes each body: the
-- text can stand in any field. JSON can also write a letter, a digit or a hyphen
-- as an escape, and a body with such an escape is in the answer too. One read
-- finds all of them, so the search reads each body one time.
-- The list of the open jobs comes first, so that the search never reads the
-- body of a job that ended.
WITH open_jobs AS MATERIALIZED (
    SELECT o.id
    FROM jobs AS o
    WHERE o.namespace_id = sqlc.arg(namespace_id)
      AND o.state NOT IN ('succeeded', 'failed', 'canceled', 'rejected', 'expired', 'blocked')
)
SELECT j.id, octet_length(j.body)::bigint AS body_bytes
FROM open_jobs
JOIN jobs AS j ON j.id = open_jobs.id
WHERE strpos(j.body, sqlc.arg(text)::text) > 0
    OR j.body ~ '\\u00(2[dD]|3[0-9]|[67][0-9a-fA-F])'
ORDER BY j.seq;

-- name: GetJobHolderOfUnit :one
-- A job other than the given one that holds the unit for a change.
SELECT j.id FROM jobs AS j
WHERE j.namespace_id = (SELECT n.id FROM namespaces AS n WHERE n.name = sqlc.arg(namespace))
  AND j.unit_id = sqlc.arg(unit_id) AND j.id <> sqlc.arg(except_id) AND j.current_changes
  AND j.state IN ('dispatched', 'running', 'canceling')
LIMIT 1;

-- name: ListAwaitingJobsOfUnit :many
SELECT j.id, n.name AS namespace, j.namespace_id, j.unit_id, j.seq, j.state, j.wait, j.current_phase, j.current_changes,
       j.current_operation, j.idempotency_key, j.version, j.body, j.created_at_ms, j.updated_at_ms,
       j.state_changed_at_ms
FROM jobs AS j
JOIN namespaces AS n ON n.id = j.namespace_id
WHERE j.namespace_id = (SELECT x.id FROM namespaces AS x WHERE x.name = sqlc.arg(namespace))
  AND j.unit_id = sqlc.arg(unit_id) AND j.state = 'awaiting-state'
ORDER BY j.seq;

-- name: ListOpenJobs :many
-- The jobs that did not end, of every namespace, in the order of the ID. The
-- swap of a restore reads them page by page.
SELECT j.id, n.name AS namespace, j.namespace_id, j.unit_id, j.seq, j.state, j.wait, j.current_phase, j.current_changes,
       j.current_operation, j.idempotency_key, j.version, j.body, j.created_at_ms, j.updated_at_ms,
       j.state_changed_at_ms
FROM jobs AS j
JOIN namespaces AS n ON n.id = j.namespace_id
WHERE j.id > sqlc.arg(after_id)
  AND j.state NOT IN ('succeeded', 'failed', 'canceled', 'rejected', 'expired', 'blocked')
ORDER BY j.id
LIMIT sqlc.arg(max_rows);

-- name: ListOrphanJobs :many
-- Jobs that hold their unit while the durable operation of their current
-- phase does not exist or ended. op_state is NULL for a missing operation.
SELECT j.id, n.name AS namespace, j.namespace_id, j.unit_id, j.seq, j.state, j.wait, j.current_phase, j.current_changes,
       j.current_operation, j.idempotency_key, j.version, j.body, j.created_at_ms, j.updated_at_ms,
       j.state_changed_at_ms,
       d.state AS op_state
FROM jobs AS j
JOIN namespaces AS n ON n.id = j.namespace_id
LEFT JOIN durable_operations AS d ON d.id = j.current_operation
WHERE j.state IN ('dispatched', 'running', 'canceling')
  AND j.state NOT IN ('succeeded', 'failed', 'canceled', 'rejected', 'expired', 'blocked')
  AND (d.id IS NULL OR d.state IN ('succeeded', 'failed', 'canceled'))
ORDER BY j.seq
LIMIT sqlc.arg(max_rows);

-- name: GetActiveJobFreeze :one
-- The read locks the namespace row FOR SHARE, so a freeze create that locks
-- the same row FOR NO KEY UPDATE waits, and a freeze that the create commits
-- first is seen here. The left join keeps the namespace row when no freeze is
-- active, so the read locks the row either way. A lock on a freeze row alone
-- locks an existing row only.
-- Defense in depth: the fence check of a write transaction locks the same
-- namespace row FOR UPDATE (LockNamespaceQueueExclusive); this lock stays so
-- that a read outside a fenced write cannot pass a freeze create.
SELECT f.id AS id
FROM namespaces AS n
LEFT JOIN job_freezes AS f
  ON f.namespace_id = n.id AND f.starts_at_ms <= sqlc.arg(now_ms)
  AND (f.ends_at_ms = 0 OR sqlc.arg(now_ms) < f.ends_at_ms)
WHERE n.name = sqlc.arg(namespace)
ORDER BY f.starts_at_ms NULLS LAST, f.id
LIMIT 1
FOR SHARE OF n;

-- name: InsertJobFreeze :execrows
-- The insert locks the namespace row FOR NO KEY UPDATE before it inserts, so
-- a dispatch that reads the active freeze with the same row FOR SHARE waits,
-- and a freeze that this insert makes cannot pass a dispatch that read no
-- freeze. A lock on the freeze row alone locks an existing row only.
-- Defense in depth: the fence check of a write transaction locks the same
-- namespace row FOR UPDATE (LockNamespaceQueueExclusive); this lock stays so
-- that an insert without that fence lock cannot pass a dispatch.
WITH locked AS (
    SELECT n.id FROM namespaces AS n WHERE n.name = sqlc.arg(namespace) FOR NO KEY UPDATE
)
INSERT INTO job_freezes (id, namespace_id, reason, starts_at_ms, ends_at_ms, created_by, ended_by)
SELECT sqlc.arg(id), locked.id, sqlc.arg(reason), sqlc.arg(starts_at_ms), sqlc.arg(ends_at_ms),
       sqlc.arg(created_by), sqlc.arg(ended_by)
FROM locked
ON CONFLICT (id) DO NOTHING;

-- name: GetJobFreeze :one
SELECT f.id, n.name AS namespace, f.reason, f.starts_at_ms, f.ends_at_ms, f.created_by, f.ended_by
FROM job_freezes AS f
JOIN namespaces AS n ON n.id = f.namespace_id
WHERE f.id = sqlc.arg(id);

-- name: EndJobFreeze :exec
UPDATE job_freezes SET ends_at_ms = sqlc.arg(ends_at_ms), ended_by = sqlc.arg(ended_by)
WHERE id = sqlc.arg(id);

-- name: ListJobFreezes :many
SELECT f.id, n.name AS namespace, f.reason, f.starts_at_ms, f.ends_at_ms, f.created_by, f.ended_by
FROM job_freezes AS f
JOIN namespaces AS n ON n.id = f.namespace_id
WHERE n.name = sqlc.arg(namespace) AND (f.ends_at_ms = 0 OR f.ends_at_ms > sqlc.arg(since_ms))
  AND (f.starts_at_ms > sqlc.arg(after_starts_ms) OR (f.starts_at_ms = sqlc.arg(after_starts_ms) AND f.id > sqlc.arg(after_id)))
ORDER BY f.starts_at_ms, f.id
LIMIT sqlc.arg(max_rows);

-- name: FinalizeReleasedUnitState :one
-- Make the current state version of the unit final, with the origin of a
-- release, and do nothing when the unit has no state version row or its
-- current version is final already. It returns the version and the time that
-- the database clock gives it.
UPDATE unit_state
SET final_version_id = version_id, final_commit = sqlc.arg(final_commit), final_job = sqlc.arg(final_job),
    final_at_ms = FLOOR(EXTRACT(EPOCH FROM clock_timestamp()) * 1000)::bigint
WHERE namespace_id = (SELECT n.id FROM namespaces AS n WHERE n.name = sqlc.arg(namespace))
  AND unit_id = sqlc.arg(unit_id) AND version_id <> final_version_id
RETURNING version_id, final_at_ms;

-- name: FinalizeUnitState :one
-- Make the current state version of the unit final, with the origin of the
-- write that ends it, at the time of the database clock. A unit with no state
-- version row gets a row with the empty version as final. It returns the final
-- version and its time.
INSERT INTO unit_state (unit_id, namespace_id, version_id, final_version_id, final_commit, final_job, final_at_ms)
VALUES (
    sqlc.arg(unit_id), (SELECT n.id FROM namespaces AS n WHERE n.name = sqlc.arg(namespace)),
    '', '', sqlc.arg(final_commit), sqlc.arg(final_job), FLOOR(EXTRACT(EPOCH FROM clock_timestamp()) * 1000)::bigint
)
ON CONFLICT (unit_id) DO UPDATE SET final_version_id = unit_state.version_id,
    final_commit = excluded.final_commit, final_job = excluded.final_job, final_at_ms = excluded.final_at_ms
RETURNING version_id, final_at_ms;

-- name: GetUnitState :one
SELECT version_id, final_version_id, final_commit, final_job, final_at_ms FROM unit_state
WHERE namespace_id = (SELECT n.id FROM namespaces AS n WHERE n.name = sqlc.arg(namespace)) AND unit_id = sqlc.arg(unit_id);

-- name: PublishUnitState :exec
INSERT INTO unit_state (unit_id, namespace_id, version_id, final_version_id, final_commit, final_job, final_at_ms)
VALUES (
    sqlc.arg(unit_id), (SELECT n.id FROM namespaces AS n WHERE n.name = sqlc.arg(namespace)),
    sqlc.arg(version_id), sqlc.arg(final_version_id), sqlc.arg(final_commit), sqlc.arg(final_job), sqlc.arg(final_at_ms)
)
ON CONFLICT (unit_id) DO UPDATE SET version_id = excluded.version_id,
    final_version_id = CASE WHEN sqlc.arg(final)::boolean THEN excluded.final_version_id ELSE unit_state.final_version_id END,
    final_commit = CASE WHEN sqlc.arg(final)::boolean THEN excluded.final_commit ELSE unit_state.final_commit END,
    final_job = CASE WHEN sqlc.arg(final)::boolean THEN excluded.final_job ELSE unit_state.final_job END,
    final_at_ms = CASE WHEN sqlc.arg(final)::boolean THEN excluded.final_at_ms ELSE unit_state.final_at_ms END;

-- name: SupersedeFollowsDeliveries :execrows
-- Run right after the write of the final version to unit_state, in the same
-- fenced transaction, and before the statements that close waiting jobs. So the
-- delivery rows are locked before the job rows. ended_at_ms is the final_at_ms
-- that unit_state holds now. Zero rows can also mean that the publication does
-- not match.
-- Defense in depth: match that publication, not just the caller's source ID.
-- Version IDs establish identity, even when the clock moved backwards.
-- Keep outage_since_ms and notified_at_ms for the next delivery to inherit.
UPDATE follows_deliveries
SET outcome = 'superseded', newer_version_id = sqlc.arg(newer_version_id),
    ended_at_ms = sqlc.arg(ended_at_ms), next_attempt_ms = 0, claim_id = '',
    reason = '', limit_name = '', limit_value = 0, started_by = ''
WHERE namespace_id = (
    SELECT n.id FROM namespaces AS n
    JOIN unit_state AS u ON u.namespace_id = n.id
    WHERE n.name = sqlc.arg(namespace) AND n.failover_version = sqlc.arg(fence_version)
      AND u.unit_id = sqlc.arg(source_unit_id) AND u.unit_id <> ''
      AND u.final_version_id = sqlc.arg(newer_version_id) AND u.final_version_id <> ''
      AND u.version_id = u.final_version_id AND u.final_at_ms = sqlc.arg(ended_at_ms)
)
  AND source_unit_id = sqlc.arg(source_unit_id)
  AND outcome = 'pending' AND version_id <> sqlc.arg(newer_version_id);

-- name: GetPersonPreferences :one
-- One row for a live person, with the stored preferences when the person has
-- a row. No row means no live person: a service, a deleted principal or an
-- unknown ID.
SELECT p.id, pp.document, pp.updated_at_ms
FROM principals AS p
LEFT JOIN person_preferences AS pp ON pp.principal_id = p.id
WHERE p.id = sqlc.arg(id) AND p.kind = 'person' AND p.deleted_at_ms IS NULL;

-- name: LockPersonPreferences :one
-- GetPersonPreferences that locks the row of the person until the end of the
-- transaction. Two updates of one person, and the end of the person, wait for
-- each other here, so no update loses the change of another.
SELECT p.id, pp.document, pp.updated_at_ms
FROM principals AS p
LEFT JOIN person_preferences AS pp ON pp.principal_id = p.id
WHERE p.id = sqlc.arg(id) AND p.kind = 'person' AND p.deleted_at_ms IS NULL
FOR NO KEY UPDATE OF p;

-- name: UpsertPersonPreferences :exec
INSERT INTO person_preferences (principal_id, document, updated_at_ms)
VALUES (sqlc.arg(principal_id), sqlc.arg(document), sqlc.arg(updated_at_ms))
ON CONFLICT (principal_id) DO UPDATE SET document = excluded.document, updated_at_ms = excluded.updated_at_ms;

-- name: DeletePersonPreferences :exec
DELETE FROM person_preferences WHERE principal_id = sqlc.arg(principal_id);

-- name: InsertSavedView :execrows
-- The caller checks the fence in the same transaction. A view of the same
-- owner with the same name in the namespace is not written.
INSERT INTO saved_views (id, namespace_id, owner, name, query_json, created_at_ms)
VALUES (
    sqlc.arg(id), (SELECT n.id FROM namespaces AS n WHERE n.name = sqlc.arg(namespace)),
    sqlc.arg(owner), sqlc.arg(name), sqlc.arg(query_json), sqlc.arg(created_at_ms)
)
ON CONFLICT (namespace_id, owner, name) DO NOTHING;

-- name: CountSavedViewsOfOwner :one
SELECT COUNT(*) FROM saved_views
WHERE namespace_id = (SELECT n.id FROM namespaces AS n WHERE n.name = sqlc.arg(namespace)) AND owner = sqlc.arg(owner);

-- name: CountSavedViewsInNamespace :one
SELECT COUNT(*) FROM saved_views
WHERE namespace_id = (SELECT n.id FROM namespaces AS n WHERE n.name = sqlc.arg(namespace));

-- name: GetSavedView :one
-- The owner is part of the key: a view of another owner reads as no row.
SELECT v.id, n.name AS namespace, v.owner, v.name, v.query_json, v.created_at_ms
FROM saved_views AS v
JOIN namespaces AS n ON n.id = v.namespace_id
WHERE n.name = sqlc.arg(namespace) AND v.id = sqlc.arg(id) AND v.owner = sqlc.arg(owner);

-- name: ListSavedViewsOfOwner :many
SELECT v.id, n.name AS namespace, v.owner, v.name, v.query_json, v.created_at_ms
FROM saved_views AS v
JOIN namespaces AS n ON n.id = v.namespace_id
WHERE n.name = sqlc.arg(namespace) AND v.owner = sqlc.arg(owner)
-- The order is by code point, whatever the collation of the database.
ORDER BY v.name COLLATE "C", v.id COLLATE "C";

-- name: DeleteSavedView :execrows
DELETE FROM saved_views
WHERE saved_views.id = sqlc.arg(id) AND saved_views.owner = sqlc.arg(owner)
  AND saved_views.namespace_id = (SELECT n.id FROM namespaces AS n WHERE n.name = sqlc.arg(namespace));

-- name: ListSavedViewIDsOfOwner :many
SELECT v.id
FROM saved_views AS v
WHERE v.namespace_id = (SELECT n.id FROM namespaces AS n WHERE n.name = sqlc.arg(namespace)) AND v.owner = sqlc.arg(owner)
ORDER BY v.id COLLATE "C";

-- name: AddRegistryBlobHolds :execrows
-- Adds one hold for each content hash, in one statement. It adds no hold when a
-- live hold of the purpose blocked_by is on one of the hashes. The caller locks
-- the namespace and checks the fence in the same transaction.
INSERT INTO registry_blob_holds (namespace_id, sha256, holder, purpose, expires_at_ms)
SELECT n.id, h.sha256, sqlc.arg(holder)::text, sqlc.arg(purpose)::text, sqlc.arg(expires_at_ms)::bigint
FROM namespaces AS n CROSS JOIN unnest(sqlc.arg(hashes)::text[]) AS h (sha256)
WHERE n.name = sqlc.arg(namespace) AND NOT EXISTS (
    SELECT 1 FROM registry_blob_holds AS o
    WHERE o.namespace_id = n.id AND o.sha256 = ANY(sqlc.arg(hashes)::text[])
      AND o.purpose = sqlc.arg(blocked_by)::text AND o.expires_at_ms > sqlc.arg(now_ms)::bigint
);

-- name: CountRegistryBlobHoldsOfHolder :one
-- The number of the content hashes on which one publish has a live hold, by the
-- clock of the database.
SELECT COUNT(DISTINCT sha256) FROM registry_blob_holds
WHERE namespace_id = (SELECT n.id FROM namespaces AS n WHERE n.name = sqlc.arg(namespace))
  AND sha256 = ANY(sqlc.arg(hashes)::text[]) AND holder = sqlc.arg(holder) AND purpose = 'publish'
  AND expires_at_ms > FLOOR(EXTRACT(EPOCH FROM clock_timestamp()) * 1000)::bigint;

-- name: EndRegistryBlobHolds :one
-- Deletes the holds of the namespace that ended, and answers the clock of the
-- database that decided it.
WITH clock AS MATERIALIZED (
    SELECT FLOOR(EXTRACT(EPOCH FROM clock_timestamp()) * 1000)::bigint AS now_ms
), ended AS (
    DELETE FROM registry_blob_holds AS h USING clock AS c
    WHERE h.namespace_id = (SELECT n.id FROM namespaces AS n WHERE n.name = sqlc.arg(namespace))
      AND h.expires_at_ms <= c.now_ms
)
SELECT clock.now_ms FROM clock;

-- name: DeleteRegistryBlobHoldsOfHolder :exec
DELETE FROM registry_blob_holds
WHERE namespace_id = (SELECT n.id FROM namespaces AS n WHERE n.name = sqlc.arg(namespace))
  AND holder = sqlc.arg(holder);

-- name: RegistryBlobNamed :one
-- Reports whether a release row of the namespace holds the hash in the text of
-- any column that names a file. The match is on the text and not on the decoded
-- document, so a row that does not decode still keeps its blobs.
SELECT EXISTS (
    SELECT 1 FROM registry_releases AS r
    WHERE r.namespace_id = (SELECT n.id FROM namespaces AS n WHERE n.name = sqlc.arg(namespace))
      AND strpos(r.sums_sha256 || ' ' || r.signature_sha256 || ' ' || r.archives_json || ' ' || r.stored_files_json, CAST(sqlc.arg(sha256) AS TEXT)) > 0
) AS named;

-- name: GetRegistrySweepCursor :one
-- The place of the walk of the registry sweep. One row exists at most.
SELECT after_key FROM registry_sweep_cursor WHERE id = 1;

-- name: SetRegistrySweepCursor :exec
INSERT INTO registry_sweep_cursor (id, after_key, updated_at_ms)
VALUES (1, sqlc.arg(after_key), sqlc.arg(updated_at_ms))
ON CONFLICT (id) DO UPDATE SET after_key = excluded.after_key, updated_at_ms = excluded.updated_at_ms;

-- name: InsertRegistryRelease :execrows
-- The caller checks the fence in the same transaction. A release of the same
-- address and version is not written.
INSERT INTO registry_releases (
    namespace_id, kind, name, system, version, sums_file, sums_sha256, signature_file, signature_sha256,
    key_fingerprint, protocols, published_by, archives_json, published_at_ms, stored_files_json
)
VALUES (
    (SELECT n.id FROM namespaces AS n WHERE n.name = sqlc.arg(namespace)), sqlc.arg(kind), sqlc.arg(name),
    sqlc.arg(system), sqlc.arg(version), sqlc.arg(sums_file), sqlc.arg(sums_sha256), sqlc.arg(signature_file),
    sqlc.arg(signature_sha256), sqlc.arg(key_fingerprint), sqlc.arg(protocols), sqlc.arg(published_by), sqlc.arg(archives_json),
    sqlc.arg(published_at_ms), sqlc.arg(stored_files_json)
)
ON CONFLICT (namespace_id, kind, name, system, version) DO NOTHING;

-- name: FlagRegistryFile :execrows
-- jsonb_build_object takes the digest as a key, never as a JSON path, so no
-- character of the digest can select another member. The row changes only
-- when it does not hold the flag yet.
UPDATE registry_releases
SET corrupt_files = (corrupt_files::jsonb || jsonb_build_object(sqlc.arg(digest)::text, 1))::text
WHERE namespace_id = (SELECT id FROM namespaces WHERE namespaces.name = sqlc.arg(namespace))
  AND kind = 'provider' AND registry_releases.name = sqlc.arg(name) AND system = ''
  AND version = sqlc.arg(version)
  AND NOT jsonb_exists(corrupt_files::jsonb, sqlc.arg(digest)::text);

-- name: GetRegistryFileFlags :one
SELECT r.corrupt_files
FROM registry_releases AS r
JOIN namespaces AS n ON n.id = r.namespace_id
WHERE n.name = sqlc.arg(namespace) AND r.kind = sqlc.arg(kind) AND r.name = sqlc.arg(name)
  AND r.system = sqlc.arg(system) AND r.version = sqlc.arg(version);

-- name: GetRegistryRelease :one
SELECT n.name AS namespace, r.kind, r.name, r.system, r.version, r.sums_file, r.sums_sha256, r.signature_file,
    r.signature_sha256, r.key_fingerprint, r.protocols, r.published_by, r.archives_json, r.published_at_ms,
    r.stored_files_json, r.release_state
FROM registry_releases AS r
JOIN namespaces AS n ON n.id = r.namespace_id
WHERE n.name = sqlc.arg(namespace) AND r.kind = sqlc.arg(kind) AND r.name = sqlc.arg(name)
  AND r.system = sqlc.arg(system) AND r.version = sqlc.arg(version);

-- name: ListRegistryReleases :many
-- The caller orders the rows by version precedence.
SELECT n.name AS namespace, r.kind, r.name, r.system, r.version, r.sums_file, r.sums_sha256, r.signature_file,
    r.signature_sha256, r.key_fingerprint, r.protocols, r.published_by, r.archives_json, r.published_at_ms,
    r.stored_files_json, r.release_state
FROM registry_releases AS r
JOIN namespaces AS n ON n.id = r.namespace_id
WHERE n.name = sqlc.arg(namespace) AND r.kind = sqlc.arg(kind) AND r.name = sqlc.arg(name)
  AND r.system = sqlc.arg(system)
  AND (CAST(sqlc.arg(include_flagged) AS INTEGER) = 1 OR r.corrupt_files = '{}')
ORDER BY r.version COLLATE "C";

-- name: ListPluginNamespaces :many
-- One page of the names of the namespaces that hold a release of the plugin
-- name, after the namespace after_namespace. Each namespace costs one probe of
-- the primary key of registry_releases.
SELECT n.name
FROM namespaces AS n
WHERE n.name COLLATE "C" > sqlc.arg(after_namespace)
  AND EXISTS (
    SELECT 1 FROM registry_releases AS r
    WHERE r.namespace_id = n.id AND r.kind = 'plugin' AND r.name = sqlc.arg(plugin) AND r.system = ''
  )
ORDER BY n.name COLLATE "C"
LIMIT sqlc.arg(lim);

-- name: ListRegistryAddresses :many
-- One page of the distinct addresses of a kind in a namespace, after the
-- cursor (name, system). The caller reads one row more than the page size, so
-- that the extra row tells whether a next page exists.
SELECT r.name, r.system
FROM registry_releases AS r
JOIN namespaces AS n ON n.id = r.namespace_id
WHERE n.name = sqlc.arg(namespace) AND r.kind = sqlc.arg(kind)
  AND (r.name COLLATE "C" > sqlc.arg(after_name)
    OR (r.name COLLATE "C" = sqlc.arg(after_name) AND r.system COLLATE "C" > sqlc.arg(after_system)))
GROUP BY r.name, r.system
-- The order is by code point, whatever the collation of the database.
ORDER BY r.name COLLATE "C", r.system COLLATE "C"
LIMIT sqlc.arg(lim);

-- name: MoveRegistryRelease :execrows
UPDATE registry_releases SET release_state = sqlc.arg(target_state)
WHERE namespace_id = (SELECT n.id FROM namespaces AS n WHERE n.name = sqlc.arg(namespace))
  AND kind = sqlc.arg(kind) AND registry_releases.name = sqlc.arg(name) AND system = sqlc.arg(system)
  AND version = sqlc.arg(version) AND release_state = sqlc.arg(previous_state);

-- name: InsertRegistryKey :execrows
-- The caller checks the fence in the same transaction. A key with the same
-- fingerprint in the namespace is not written.
INSERT INTO registry_keys (namespace_id, fingerprint, armored_key, added_by, added_at_ms)
VALUES (
    (SELECT n.id FROM namespaces AS n WHERE n.name = sqlc.arg(namespace)), sqlc.arg(fingerprint),
    sqlc.arg(armored_key), sqlc.arg(added_by), sqlc.arg(added_at_ms)
)
ON CONFLICT (namespace_id, fingerprint) DO NOTHING;

-- name: GetRegistryKey :one
SELECT n.name AS namespace, k.fingerprint, k.armored_key, k.added_by, k.added_at_ms
FROM registry_keys AS k
JOIN namespaces AS n ON n.id = k.namespace_id
WHERE n.name = sqlc.arg(namespace) AND k.fingerprint = sqlc.arg(fingerprint);

-- name: CountRegistryKeys :one
SELECT COUNT(*) FROM registry_keys
WHERE namespace_id = (SELECT n.id FROM namespaces AS n WHERE n.name = sqlc.arg(namespace));

-- name: ListRegistryKeys :many
SELECT n.name AS namespace, k.fingerprint, k.armored_key, k.added_by, k.added_at_ms
FROM registry_keys AS k
JOIN namespaces AS n ON n.id = k.namespace_id
WHERE n.name = sqlc.arg(namespace)
-- The order is by code point, whatever the collation of the database.
ORDER BY k.fingerprint COLLATE "C";

-- name: DeleteRegistryKey :execrows
DELETE FROM registry_keys
WHERE registry_keys.fingerprint = sqlc.arg(fingerprint)
  AND registry_keys.namespace_id = (SELECT n.id FROM namespaces AS n WHERE n.name = sqlc.arg(namespace));

-- name: GitHostNamespaceID :one
SELECT n.id FROM namespaces AS n WHERE n.name = sqlc.arg(namespace);

-- name: InsertGitHostConnection :execrows
-- The caller checks the fence in the same transaction. The first connection of
-- a namespace is the default. A second connection of the namespace to the same
-- installation is not written.
INSERT INTO git_host_connections (
    namespace_id, id, kind, auth, app_scope, installation_id, push, is_default, version, created_at_ms, updated_at_ms
)
SELECT
    n.id, sqlc.arg(id), sqlc.arg(kind), sqlc.arg(auth), sqlc.arg(app_scope), sqlc.arg(installation_id),
    sqlc.arg(push), NOT EXISTS (SELECT 1 FROM git_host_connections AS c WHERE c.namespace_id = n.id), 1,
    sqlc.arg(created_at_ms), sqlc.arg(updated_at_ms)
FROM namespaces AS n
WHERE n.name = sqlc.arg(namespace)
ON CONFLICT (namespace_id, kind, installation_id) DO NOTHING;

-- name: CountGitHostConnections :one
SELECT COUNT(*) FROM git_host_connections
WHERE namespace_id = (SELECT n.id FROM namespaces AS n WHERE n.name = sqlc.arg(namespace));

-- name: CountGitHostConnectionUses :one
-- Counts the settings of units and the jobs of the namespace that name the
-- connection. A terminal job does not count. The condition on the state is
-- the one of the index jobs_open.
SELECT
    (SELECT COUNT(*) FROM unit_settings AS s
        WHERE s.namespace_id = n.id AND s.body::jsonb #>> '{codeLocation,connection}' = CAST(sqlc.arg(id) AS TEXT))
    + (SELECT COUNT(*) FROM jobs AS j
        WHERE j.namespace_id = n.id
          AND j.state NOT IN ('succeeded', 'failed', 'canceled', 'rejected', 'expired', 'blocked')
          AND j.body::jsonb #>> '{spec,location,connection}' = CAST(sqlc.arg(id) AS TEXT)) AS uses
FROM namespaces AS n
WHERE n.name = sqlc.arg(namespace);

-- name: GetGitHostConnection :one
SELECT n.name AS namespace, c.id, c.kind, c.auth, c.app_scope, c.installation_id, c.push, c.is_default, c.version,
    c.created_at_ms, c.updated_at_ms
FROM git_host_connections AS c
JOIN namespaces AS n ON n.id = c.namespace_id
WHERE n.name = sqlc.arg(namespace) AND c.id = sqlc.arg(id);

-- name: ListGitHostConnections :many
SELECT n.name AS namespace, c.id, c.kind, c.auth, c.app_scope, c.installation_id, c.push, c.is_default, c.version,
    c.created_at_ms, c.updated_at_ms
FROM git_host_connections AS c
JOIN namespaces AS n ON n.id = c.namespace_id
WHERE n.name = sqlc.arg(namespace)
ORDER BY c.created_at_ms, c.id COLLATE "C";

-- name: DeleteGitHostConnection :execrows
-- A version of 0 sets no condition.
DELETE FROM git_host_connections
WHERE git_host_connections.id = sqlc.arg(id)
  AND git_host_connections.namespace_id = (SELECT n.id FROM namespaces AS n WHERE n.name = sqlc.arg(namespace))
  AND (sqlc.arg(if_version)::bigint = 0 OR git_host_connections.version = sqlc.arg(if_version)::bigint);

-- name: ClearGitHostDefault :execrows
UPDATE git_host_connections
SET is_default = false, version = version + 1, updated_at_ms = GREATEST(sqlc.arg(updated_at_ms), git_host_connections.created_at_ms)
WHERE git_host_connections.namespace_id = (SELECT n.id FROM namespaces AS n WHERE n.name = sqlc.arg(namespace))
  AND git_host_connections.is_default = true AND git_host_connections.id <> sqlc.arg(id);

-- name: SetGitHostDefault :execrows
UPDATE git_host_connections
SET is_default = true, version = version + 1, updated_at_ms = GREATEST(sqlc.arg(updated_at_ms), git_host_connections.created_at_ms)
WHERE git_host_connections.namespace_id = (SELECT n.id FROM namespaces AS n WHERE n.name = sqlc.arg(namespace))
  AND git_host_connections.id = sqlc.arg(id)
  AND (sqlc.arg(if_version)::bigint = 0 OR git_host_connections.version = sqlc.arg(if_version)::bigint);

-- name: GetGitHostRegistration :one
SELECT kind, app_id, base_url, hook_id, sealed_key, key_set_id, key_created_at_ms, sealed_event_secret,
    event_secret_set_id, event_secret_created_at_ms, address_digest, version, created_at_ms, updated_at_ms,
    old_event_secret_ends_at_ms, old_event_secret_set_id, old_sealed_event_secret
FROM git_host_app_registrations
WHERE kind = sqlc.arg(kind);

-- name: InsertGitHostRegistration :execrows
INSERT INTO git_host_app_registrations (
    kind, app_id, base_url, hook_id, sealed_key, key_set_id, key_created_at_ms, sealed_event_secret,
    event_secret_set_id, event_secret_created_at_ms, address_digest, version, created_at_ms, updated_at_ms,
    old_event_secret_ends_at_ms, old_event_secret_set_id, old_sealed_event_secret
)
VALUES (
    sqlc.arg(kind), sqlc.arg(app_id), sqlc.arg(base_url), sqlc.arg(hook_id), sqlc.arg(sealed_key),
    sqlc.arg(key_set_id), sqlc.arg(key_created_at_ms), sqlc.arg(sealed_event_secret),
    sqlc.arg(event_secret_set_id), sqlc.arg(event_secret_created_at_ms), sqlc.arg(address_digest), 1,
    sqlc.arg(created_at_ms), sqlc.arg(updated_at_ms),
    sqlc.narg(old_event_secret_ends_at_ms), sqlc.narg(old_event_secret_set_id), sqlc.narg(old_sealed_event_secret)
)
ON CONFLICT (kind) DO NOTHING;

-- name: UpdateGitHostRegistration :execrows
-- The hook ID and the creation time stay. A version of 0 sets no condition.
UPDATE git_host_app_registrations
SET app_id = sqlc.arg(app_id), base_url = sqlc.arg(base_url), sealed_key = sqlc.arg(sealed_key),
    key_set_id = sqlc.arg(key_set_id), key_created_at_ms = sqlc.arg(key_created_at_ms),
    sealed_event_secret = sqlc.arg(sealed_event_secret), event_secret_set_id = sqlc.arg(event_secret_set_id),
    event_secret_created_at_ms = sqlc.arg(event_secret_created_at_ms), address_digest = sqlc.arg(address_digest),
    old_event_secret_ends_at_ms = sqlc.narg(old_event_secret_ends_at_ms),
    old_event_secret_set_id = sqlc.narg(old_event_secret_set_id),
    old_sealed_event_secret = sqlc.narg(old_sealed_event_secret),
    version = version + 1, updated_at_ms = GREATEST(sqlc.arg(updated_at_ms), git_host_app_registrations.created_at_ms)
WHERE kind = sqlc.arg(kind) AND (sqlc.arg(if_version)::bigint = 0 OR version = sqlc.arg(if_version)::bigint);

-- name: ConfirmGitHostRotation :execrows
-- Ends the window of the old event secret. It writes only while a window is open:
-- the window ends after the time of the write, which is the updated_at_ms argument.
UPDATE git_host_app_registrations
SET old_event_secret_ends_at_ms = NULL, old_event_secret_set_id = NULL, old_sealed_event_secret = NULL,
    version = version + 1, updated_at_ms = GREATEST(sqlc.arg(updated_at_ms), git_host_app_registrations.created_at_ms)
WHERE kind = sqlc.arg(kind) AND old_event_secret_ends_at_ms > sqlc.arg(updated_at_ms) AND (sqlc.arg(if_version)::bigint = 0 OR version = sqlc.arg(if_version)::bigint);

-- name: DeleteGitHostRegistration :execrows
DELETE FROM git_host_app_registrations
WHERE kind = sqlc.arg(kind) AND (sqlc.arg(if_version)::bigint = 0 OR version = sqlc.arg(if_version)::bigint);

-- name: CountGitHostInstallations :one
SELECT COUNT(*) FROM git_host_installations;

-- name: GetGitHostInstallation :one
SELECT i.installation_id, n.name AS namespace, i.version, i.created_at_ms, i.updated_at_ms
FROM git_host_installations AS i
JOIN namespaces AS n ON n.id = i.namespace_id
WHERE i.installation_id = sqlc.arg(installation_id);

-- name: ListGitHostInstallations :many
SELECT i.installation_id, n.name AS namespace, i.version, i.created_at_ms, i.updated_at_ms
FROM git_host_installations AS i
JOIN namespaces AS n ON n.id = i.namespace_id
ORDER BY char_length(i.installation_id), i.installation_id COLLATE "C";

-- name: InsertGitHostInstallation :execrows
INSERT INTO git_host_installations (installation_id, namespace_id, version, created_at_ms, updated_at_ms)
SELECT sqlc.arg(installation_id), n.id, 1, sqlc.arg(created_at_ms), sqlc.arg(updated_at_ms)
FROM namespaces AS n
WHERE n.name = sqlc.arg(namespace)
ON CONFLICT (installation_id) DO NOTHING;

-- name: UpdateGitHostInstallation :execrows
-- A version of 0 sets no condition.
UPDATE git_host_installations
SET namespace_id = (SELECT n.id FROM namespaces AS n WHERE n.name = sqlc.arg(namespace)),
    version = version + 1, updated_at_ms = GREATEST(sqlc.arg(updated_at_ms), git_host_installations.created_at_ms)
WHERE installation_id = sqlc.arg(installation_id) AND (sqlc.arg(if_version)::bigint = 0 OR version = sqlc.arg(if_version)::bigint);

-- name: DeleteGitHostInstallation :execrows
DELETE FROM git_host_installations
WHERE installation_id = sqlc.arg(installation_id) AND (sqlc.arg(if_version)::bigint = 0 OR version = sqlc.arg(if_version)::bigint);

-- name: DeleteFirstAdministratorCode :execrows
-- The delete is a check: it matches the code row only when the digest, the
-- principal and the open time are those that the redeem checked.
DELETE FROM first_administrator_codes
WHERE id = 1 AND digest = sqlc.arg(digest) AND principal_id = sqlc.arg(principal_id) AND expires_at_ms > sqlc.arg(now_ms);

-- name: GetFirstAdministratorCode :one
SELECT principal_id, digest, created_by, reason, created_at_ms, expires_at_ms FROM first_administrator_codes WHERE id = 1
FOR UPDATE;

-- name: GetFirstAdministratorMarker :one
SELECT principal_id, grant_id, session_id, created_by, made_at_ms FROM first_administrator WHERE id = 1;

-- name: InsertFirstAdministratorMarker :exec
INSERT INTO first_administrator (id, principal_id, grant_id, session_id, created_by, made_at_ms)
VALUES (1, sqlc.arg(principal_id), sqlc.arg(grant_id), sqlc.arg(session_id), sqlc.arg(created_by), sqlc.arg(made_at_ms));

-- name: ReplaceFirstAdministratorCode :exec
INSERT INTO first_administrator_codes (id, principal_id, digest, created_by, reason, created_at_ms, expires_at_ms)
VALUES (1, sqlc.arg(principal_id), sqlc.arg(digest), sqlc.arg(created_by), sqlc.arg(reason), sqlc.arg(created_at_ms), sqlc.arg(expires_at_ms))
ON CONFLICT (id) DO UPDATE SET principal_id = excluded.principal_id, digest = excluded.digest,
  created_by = excluded.created_by, reason = excluded.reason, created_at_ms = excluded.created_at_ms,
  expires_at_ms = excluded.expires_at_ms;

-- name: AddGitHostEventReceiptCount :one
-- Adds delta to the counter of the event receipts and returns the new count. The row lock that this
-- statement takes is the only wait between two writers of receipts, and it ends with the transaction.
-- It writes nothing, and returns no row, when the new count would pass max_receipts. The row keeps the
-- bound of the last write, so a reader sees it. EnsureGitHostEventReceiptCount runs before it.
UPDATE git_host_event_receipt_count
SET receipts = receipts + sqlc.arg(delta)::bigint, max_receipts = sqlc.arg(max_receipts)::bigint
WHERE id = TRUE AND receipts + sqlc.arg(delta)::bigint <= sqlc.arg(max_receipts)::bigint
RETURNING receipts;

-- name: EnsureGitHostEventReceiptCount :exec
-- Makes the counter row when it is missing, as after a restore, which leaves the receipts empty. A row
-- that exists is not locked or changed.
INSERT INTO git_host_event_receipt_count (id, receipts, max_receipts)
VALUES (TRUE, 0, sqlc.arg(max_receipts)::bigint)
ON CONFLICT (id) DO NOTHING;

-- name: PurgeGitHostEventReceipts :execrows
-- Deletes the receipts that are older than before_ms. It locks the rows in the order of ctid first, so two
-- purges with overlapping sets take the row locks in the same order and never deadlock. A purge waits for
-- the lock of another purge, then finds the row deleted and counts only the rows that it deleted, so the
-- counter stays exact and a writer does not see a full table that another purge is about to empty.
DELETE FROM git_host_event_receipts
WHERE ctid IN (
    SELECT r.ctid FROM git_host_event_receipts AS r
    WHERE r.received_at_ms < sqlc.arg(before_ms)::bigint
    ORDER BY r.ctid
    FOR UPDATE
);

-- name: InsertGitHostEventReceipt :execrows
-- A receipt that hits the key of the delivery ID or the key of the body digest writes nothing.
INSERT INTO git_host_event_receipts (
    kind, delivery_id, body_digest, installation_id, event_kind, repo, review_id, received_at_ms
)
VALUES (
    sqlc.arg(kind), sqlc.arg(delivery_id), sqlc.arg(body_digest), sqlc.arg(installation_id), sqlc.arg(event_kind),
    sqlc.arg(repo), sqlc.arg(review_id), sqlc.arg(received_at_ms)
)
ON CONFLICT DO NOTHING;

-- name: CountOpenForgeLinkRequests :one
SELECT COUNT(*) AS open_requests FROM forge_link_requests
WHERE forge_link_requests.principal_id = sqlc.arg(principal_id) AND forge_link_requests.used_at_ms = 0
  AND forge_link_requests.expires_at_ms > sqlc.arg(now_ms);

-- name: DeleteExpiredForgeLinkRequestsOf :exec
DELETE FROM forge_link_requests
WHERE forge_link_requests.principal_id = sqlc.arg(principal_id) AND forge_link_requests.expires_at_ms <= sqlc.arg(before_ms);

-- name: DeleteForgeAccountLink :execrows
DELETE FROM forge_account_links
WHERE forge_account_links.kind = sqlc.arg(kind) AND forge_account_links.host = sqlc.arg(host)
  AND forge_account_links.account_id = sqlc.arg(account_id);

-- name: DeleteForgeAccountLinksOfPrincipal :exec
DELETE FROM forge_account_links WHERE forge_account_links.principal_id = sqlc.arg(principal_id);

-- name: DeleteForgeLinkRequestsOfPrincipal :exec
DELETE FROM forge_link_requests WHERE forge_link_requests.principal_id = sqlc.arg(principal_id);

-- name: GetForgeAccountLink :one
SELECT l.kind, l.host, l.account_id, l.login, l.principal_id, l.linked_at_ms
FROM forge_account_links AS l
WHERE l.kind = sqlc.arg(kind) AND l.host = sqlc.arg(host) AND l.account_id = sqlc.arg(account_id);

-- name: GetForgeLinkRequest :one
SELECT r.token_sha256, r.principal_id, r.created_at_ms, r.expires_at_ms, r.proved_kind, r.proved_host,
    r.proved_account_id, r.proved_login, r.proved_delivery_id, r.proved_at_ms, r.used_at_ms
FROM forge_link_requests AS r
WHERE r.token_sha256 = sqlc.arg(token_sha256);

-- name: InsertForgeAccountLink :exec
INSERT INTO forge_account_links (kind, host, account_id, login, principal_id, linked_at_ms)
VALUES (sqlc.arg(kind), sqlc.arg(host), sqlc.arg(account_id), sqlc.arg(login), sqlc.arg(principal_id),
    sqlc.arg(linked_at_ms));

-- name: InsertForgeLinkRequest :exec
INSERT INTO forge_link_requests (
    token_sha256, principal_id, created_at_ms, expires_at_ms, proved_kind, proved_host, proved_account_id,
    proved_login, proved_delivery_id, proved_at_ms, used_at_ms
) VALUES (
    sqlc.arg(token_sha256), sqlc.arg(principal_id), sqlc.arg(created_at_ms), sqlc.arg(expires_at_ms), '', '', '', '', '',
    0, 0
);

-- name: ListForgeAccountLinksOf :many
SELECT l.kind, l.host, l.account_id, l.login, l.principal_id, l.linked_at_ms
FROM forge_account_links AS l
WHERE l.principal_id = sqlc.arg(principal_id)
ORDER BY l.kind COLLATE "C", l.host COLLATE "C", l.account_id COLLATE "C";

-- name: ProveForgeLinkRequest :execrows
-- The first proof wins: the statement changes a row only while it has no proof
-- and no accept, and before its expiry.
UPDATE forge_link_requests
SET proved_kind = sqlc.arg(proved_kind), proved_host = sqlc.arg(proved_host),
    proved_account_id = sqlc.arg(proved_account_id), proved_login = sqlc.arg(proved_login),
    proved_delivery_id = sqlc.arg(proved_delivery_id), proved_at_ms = sqlc.arg(proved_at_ms)
WHERE forge_link_requests.token_sha256 = sqlc.arg(token_sha256) AND forge_link_requests.proved_at_ms = 0
  AND forge_link_requests.used_at_ms = 0 AND forge_link_requests.expires_at_ms > sqlc.arg(now_ms);

-- name: ReplaceForgeAccountLink :execrows
-- Replaces the link only while it names the principal that the person saw.
UPDATE forge_account_links
SET login = sqlc.arg(login), principal_id = sqlc.arg(principal_id), linked_at_ms = sqlc.arg(linked_at_ms)
WHERE forge_account_links.kind = sqlc.arg(kind) AND forge_account_links.host = sqlc.arg(host)
  AND forge_account_links.account_id = sqlc.arg(account_id)
  AND forge_account_links.principal_id = sqlc.arg(previous_principal_id);

-- name: UseForgeLinkRequest :execrows
-- The accept wins once: the statement changes a row only for the principal that
-- started it, after a proof, before its expiry, and while it has no accept.
UPDATE forge_link_requests
SET used_at_ms = sqlc.arg(used_at_ms)
WHERE forge_link_requests.token_sha256 = sqlc.arg(token_sha256) AND forge_link_requests.used_at_ms = 0
  AND forge_link_requests.proved_at_ms > 0 AND forge_link_requests.expires_at_ms > sqlc.arg(used_at_ms)
  AND forge_link_requests.principal_id = sqlc.arg(principal_id);

-- name: GetNotificationSink :one
-- The caller compares the scope of the row with the scope of the request.
SELECT k.id, k.scope AS namespace, COALESCE(n.name, '') AS scope_name, k.kind, k.name, k.platform, k.target,
       k.created_by, k.version
FROM notification_sinks AS k
LEFT JOIN namespaces AS n ON n.id = k.scope
WHERE k.id = sqlc.arg(id);

-- name: ListNotificationSinks :many
SELECT k.id, k.scope AS namespace, COALESCE(n.name, '') AS scope_name, k.kind, k.name, k.platform, k.target,
       k.created_by, k.version
FROM notification_sinks AS k
LEFT JOIN namespaces AS n ON n.id = k.scope
WHERE k.scope = sqlc.arg(namespace)
ORDER BY k.id COLLATE "C";

-- name: ListNotificationSinkRefs :many
-- The secret refs of every sink of a scope, in the order of each sink.
SELECT sink_id, ref
FROM notification_sink_secrets
WHERE scope = sqlc.arg(namespace)
ORDER BY sink_id COLLATE "C", position;

-- name: InsertNotificationSink :execrows
-- The caller checks the fence in the same transaction. A sink with the same
-- ID is not written.
INSERT INTO notification_sinks (id, scope, kind, name, platform, target, created_by, version)
VALUES (
    sqlc.arg(id), sqlc.arg(namespace), sqlc.arg(kind), sqlc.arg(name), sqlc.arg(platform), sqlc.arg(target),
    sqlc.arg(created_by), 1
)
ON CONFLICT (id) DO NOTHING;

-- name: UpdateNotificationSink :execrows
-- A replace changes the name and the target. The kind, the platform and the
-- creator stay. The version guards the replace.
UPDATE notification_sinks
SET name = sqlc.arg(name), target = sqlc.arg(target), version = notification_sinks.version + 1
WHERE notification_sinks.id = sqlc.arg(id) AND notification_sinks.version = sqlc.arg(version)
  AND notification_sinks.scope = sqlc.arg(namespace);

-- name: DeleteNotificationSink :execrows
DELETE FROM notification_sinks
WHERE notification_sinks.id = sqlc.arg(id) AND notification_sinks.scope = sqlc.arg(namespace);

-- name: ClaimNotificationSinkRef :execrows
-- Records that the scope holds the ref. It writes nothing, and the caller
-- refuses the new value, when the scope held the ref before.
INSERT INTO notification_sink_refs (scope, ref)
VALUES (sqlc.arg(namespace), sqlc.arg(ref))
ON CONFLICT (scope, ref) DO NOTHING;

-- name: InsertNotificationSinkSecret :exec
INSERT INTO notification_sink_secrets (scope, ref, sink_id, position, ciphertext)
VALUES (sqlc.arg(namespace), sqlc.arg(ref), sqlc.arg(sink_id), sqlc.arg(position), sqlc.arg(ciphertext));

-- name: ListNotificationSinkSecrets :many
SELECT ref, ciphertext
FROM notification_sink_secrets
WHERE scope = sqlc.arg(namespace) AND sink_id = sqlc.arg(sink_id)
ORDER BY position;

-- name: MoveNotificationSinkSecret :exec
UPDATE notification_sink_secrets
SET position = sqlc.arg(position)
WHERE notification_sink_secrets.ref = sqlc.arg(ref) AND notification_sink_secrets.sink_id = sqlc.arg(sink_id)
  AND notification_sink_secrets.scope = sqlc.arg(namespace);

-- name: DeleteNotificationSinkSecret :exec
DELETE FROM notification_sink_secrets
WHERE notification_sink_secrets.ref = sqlc.arg(ref) AND notification_sink_secrets.sink_id = sqlc.arg(sink_id)
  AND notification_sink_secrets.scope = sqlc.arg(namespace);

-- name: DeleteNotificationSinkSecrets :exec
DELETE FROM notification_sink_secrets
WHERE notification_sink_secrets.sink_id = sqlc.arg(sink_id) AND notification_sink_secrets.scope = sqlc.arg(namespace);

-- name: EnsureNotificationSequence :exec
-- Makes the counter row of a scope. A PostgreSQL adapter locks this row to
-- order the appends of the scope.
INSERT INTO notification_sequences (scope, last_sequence)
VALUES (sqlc.arg(scope), 0)
ON CONFLICT (scope) DO NOTHING;

-- name: GetNotificationSequence :one
-- Locks the counter row until the commit, so the appends of a scope wait for
-- each other and a later sequence never becomes visible before an earlier one.
SELECT last_sequence FROM notification_sequences WHERE scope = sqlc.arg(scope) FOR UPDATE;

-- name: SetNotificationSequence :exec
UPDATE notification_sequences SET last_sequence = sqlc.arg(last_sequence) WHERE scope = sqlc.arg(scope);

-- name: GetNotificationIDByDedupe :one
SELECT id FROM notifications WHERE scope = sqlc.arg(scope) AND dedupe_key = sqlc.arg(dedupe_key);

-- name: CountNotificationsByID :one
SELECT COUNT(*) FROM notifications WHERE id = sqlc.arg(id);

-- name: GetNotificationScopeByID :one
SELECT scope FROM notifications WHERE id = sqlc.arg(id);

-- name: GetNotification :one
SELECT n.scope, COALESCE(ns.name, '') AS scope_name, n.sequence, n.id, n.type, n.object, n.object_id, n.subject,
       n.agent, n.severity, n.summary, n.links, n.attributes, n.recipients, n.dedupe_key, n.at_ms
FROM notifications AS n
LEFT JOIN namespaces AS ns ON ns.id = n.scope
WHERE n.scope = sqlc.arg(scope) AND n.id = sqlc.arg(id);

-- name: InsertNotification :exec
INSERT INTO notifications (
    scope, sequence, id, type, object, object_id, subject, agent, severity, summary, links, attributes, recipients,
    dedupe_key, at_ms
) VALUES (
    sqlc.arg(scope), sqlc.arg(sequence), sqlc.arg(id), sqlc.arg(type), sqlc.arg(object), sqlc.arg(object_id),
    sqlc.arg(subject), sqlc.arg(agent), sqlc.arg(severity), sqlc.arg(summary), sqlc.arg(links),
    sqlc.arg(attributes), sqlc.arg(recipients), sqlc.arg(dedupe_key), sqlc.arg(at_ms)
);

-- name: ListNotificationsAfter :many
SELECT n.scope, COALESCE(ns.name, '') AS scope_name, n.sequence, n.id, n.type, n.object, n.object_id, n.subject,
       n.agent, n.severity, n.summary, n.links, n.attributes, n.recipients, n.dedupe_key, n.at_ms
FROM notifications AS n
LEFT JOIN namespaces AS ns ON ns.id = n.scope
WHERE n.scope = sqlc.arg(scope) AND n.sequence > sqlc.arg(after)
ORDER BY n.sequence
LIMIT sqlc.arg(max_rows);

-- name: ListNotificationScopesAbove :many
-- The scopes that hold a notification above the cursor of the dispatcher.
SELECT s.scope, COALESCE(ns.name, '') AS scope_name
FROM notification_sequences AS s
LEFT JOIN namespaces AS ns ON ns.id = s.scope
LEFT JOIN notification_cursors AS c ON c.scope = s.scope AND c.name = sqlc.arg(name)
WHERE EXISTS (
    SELECT 1 FROM notifications AS n WHERE n.scope = s.scope AND n.sequence > COALESCE(c.sequence, 0)
)
ORDER BY s.scope COLLATE "C";

-- name: GetNotificationCursor :one
SELECT sequence FROM notification_cursors WHERE name = sqlc.arg(name) AND scope = sqlc.arg(scope);

-- name: EnsureNotificationCursor :exec
INSERT INTO notification_cursors (name, scope, sequence)
VALUES (sqlc.arg(name), sqlc.arg(scope), 0)
ON CONFLICT (name, scope) DO NOTHING;

-- name: MoveNotificationCursor :execrows
UPDATE notification_cursors
SET sequence = sqlc.arg(to_sequence)
WHERE name = sqlc.arg(name) AND scope = sqlc.arg(scope) AND sequence = sqlc.arg(from_sequence);

-- name: GetNotificationFilterCollection :one
-- The collection with the stable ID in the namespace with the stable ID: an
-- object entry of a notification filter. A collection of another namespace
-- has no row here.
SELECT c.namespace, c.name
FROM collections AS c
JOIN namespaces AS n ON n.name = c.namespace
WHERE c.id = sqlc.arg(id) AND n.id = sqlc.arg(namespace_id);

-- name: GetNotificationFilterUnit :one
-- The live unit with the stable ID in the namespace with the stable ID, with
-- the stable ID of its collection: what a notification filter reads of a
-- unit. A unit of another namespace has no row here.
SELECT i.namespace, i.tool, i.name, i.unit_id, CAST(COALESCE(c.id, '') AS TEXT) AS collection_id
FROM inventory AS i
JOIN namespaces AS n ON n.name = i.namespace
LEFT JOIN collection_members AS m ON m.unit_id = i.unit_id AND m.namespace = i.namespace
LEFT JOIN collections AS c ON c.namespace = m.namespace AND c.name_key = m.collection_key
WHERE i.unit_id = sqlc.arg(unit_id) AND n.id = sqlc.arg(namespace_id);

-- name: GetNotificationSubscription :one
SELECT s.id, s.scope, COALESCE(n.name, '') AS scope_name, s.sink_id, s.types, s.objects, s.tools, s.min_severity, s.state,
       s.reason, s.created_by, s.version
FROM notification_subscriptions AS s
LEFT JOIN namespaces AS n ON n.id = s.scope
WHERE s.id = sqlc.arg(id);

-- name: GetNotificationSubscriptionVersionForShare :one
-- Locks the row, so a write of the subscription waits for the transaction that
-- stores a delivery of it.
SELECT scope, version
FROM notification_subscriptions
WHERE id = sqlc.arg(id)
FOR SHARE;

-- name: ListNotificationSubscriptions :many
SELECT s.id, s.scope, COALESCE(n.name, '') AS scope_name, s.sink_id, s.types, s.objects, s.tools, s.min_severity, s.state,
       s.reason, s.created_by, s.version
FROM notification_subscriptions AS s
LEFT JOIN namespaces AS n ON n.id = s.scope
WHERE s.scope = sqlc.arg(scope)
ORDER BY s.id COLLATE "C";

-- name: ListNotificationSubscriptionsOfSink :many
SELECT s.id, s.scope, COALESCE(n.name, '') AS scope_name, s.sink_id, s.types, s.objects, s.tools, s.min_severity, s.state,
       s.reason, s.created_by, s.version
FROM notification_subscriptions AS s
LEFT JOIN namespaces AS n ON n.id = s.scope
WHERE s.scope = sqlc.arg(scope) AND s.sink_id = sqlc.arg(sink_id)
ORDER BY s.id COLLATE "C";

-- name: InsertNotificationSubscription :execrows
-- A subscription with the same ID is not written.
INSERT INTO notification_subscriptions (
    id, scope, sink_id, types, objects, tools, min_severity, state, reason, created_by, version
) VALUES (
    sqlc.arg(id), sqlc.arg(scope), sqlc.arg(sink_id), sqlc.arg(types), sqlc.arg(objects), sqlc.arg(tools),
    sqlc.arg(min_severity),
    sqlc.arg(state), sqlc.arg(reason), sqlc.arg(created_by), 1
)
ON CONFLICT (id) DO NOTHING;

-- name: UpdateNotificationSubscription :execrows
-- The sink, the creator and the filter of a replace are the new values. The
-- version guards the replace.
UPDATE notification_subscriptions
SET sink_id = sqlc.arg(sink_id), types = sqlc.arg(types), objects = sqlc.arg(objects),
    tools = sqlc.arg(tools),
    min_severity = sqlc.arg(min_severity), state = sqlc.arg(state), reason = sqlc.arg(reason),
    created_by = sqlc.arg(created_by), version = notification_subscriptions.version + 1
WHERE notification_subscriptions.id = sqlc.arg(id) AND notification_subscriptions.scope = sqlc.arg(scope)
  AND notification_subscriptions.version = sqlc.arg(version);

-- name: SuspendNotificationSubscription :exec
UPDATE notification_subscriptions
SET state = 'suspended', reason = sqlc.arg(reason), version = notification_subscriptions.version + 1
WHERE notification_subscriptions.id = sqlc.arg(id) AND notification_subscriptions.scope = sqlc.arg(scope);

-- name: DeleteNotificationSubscription :execrows
DELETE FROM notification_subscriptions
WHERE notification_subscriptions.id = sqlc.arg(id) AND notification_subscriptions.scope = sqlc.arg(scope);

-- name: DeletePendingNotificationDeliveriesOfSubscription :exec
DELETE FROM notification_deliveries
WHERE scope = sqlc.arg(scope) AND subscription_id = sqlc.arg(subscription_id) AND state = 'pending';

-- name: SkipPendingNotificationDeliveriesOfSink :exec
-- The sink of the delivery decides, not its subscription: the subscription can
-- send to another sink now and come back later.
UPDATE notification_deliveries
SET state = 'skipped', delivered_at_ms = sqlc.arg(delivered_at_ms), owner = '', lease_until_ms = 0,
    version = notification_deliveries.version + 1
WHERE scope = sqlc.arg(scope) AND sink_id = sqlc.arg(sink_id) AND state = 'pending';

-- name: GetNotificationDelivery :one
SELECT d.id, d.scope, COALESCE(n.name, '') AS scope_name, d.notification_id, d.subscription_id, d.sink_id, d.contact,
       d.principal, d.state, d.attempts, d.created_at_ms, d.redeliveries, d.next_at_ms, d.last_error,
       d.delivered_at_ms, d.owner, d.lease_until_ms, d.version
FROM notification_deliveries AS d
LEFT JOIN namespaces AS n ON n.id = d.scope
WHERE d.id = sqlc.arg(id);

-- name: CountNotificationDeliveryRoute :one
SELECT COUNT(*) FROM notification_deliveries
WHERE scope = sqlc.arg(scope) AND notification_id = sqlc.arg(notification_id)
  AND subscription_id = sqlc.arg(subscription_id) AND contact = sqlc.arg(contact);

-- name: InsertNotificationDelivery :exec
INSERT INTO notification_deliveries (
    id, scope, notification_id, subscription_id, sink_id, contact, principal, state, attempts, created_at_ms, redeliveries,
    next_at_ms, last_error, delivered_at_ms, owner, lease_until_ms, version
) VALUES (
    sqlc.arg(id), sqlc.arg(scope), sqlc.arg(notification_id), sqlc.arg(subscription_id), sqlc.arg(sink_id),
    sqlc.arg(contact), sqlc.arg(principal), 'pending', 0, sqlc.arg(created_at_ms), 0, sqlc.arg(next_at_ms), '', 0, '',
    0, 1
);

-- name: ListDueNotificationDeliveryScopes :many
SELECT d.scope, COALESCE(n.name, '') AS scope_name
FROM notification_deliveries AS d
LEFT JOIN namespaces AS n ON n.id = d.scope
WHERE d.state = 'pending' AND d.next_at_ms <= sqlc.arg(now_ms) AND d.lease_until_ms <= sqlc.arg(now_ms)
GROUP BY d.scope, n.name
ORDER BY d.scope COLLATE "C";

-- name: ClaimNotificationDeliveries :many
-- Takes at most max_rows pending deliveries of the scope that are due and that
-- no live claim holds, oldest first. The caller runs it in a write transaction.
-- The caller knows the scope of the claim, so the query returns the rows
-- without the display name; the adapter uses the scope of the request.
UPDATE notification_deliveries
SET owner = sqlc.arg(owner), lease_until_ms = sqlc.arg(lease_until_ms), version = notification_deliveries.version + 1
WHERE notification_deliveries.id IN (
    SELECT d.id FROM notification_deliveries AS d
    WHERE d.scope = sqlc.arg(scope) AND d.state = 'pending' AND d.next_at_ms <= sqlc.arg(now_ms)
      AND d.lease_until_ms <= sqlc.arg(now_ms)
    ORDER BY d.next_at_ms, d.id COLLATE "C"
    LIMIT sqlc.arg(max_rows)
    FOR UPDATE SKIP LOCKED
)
RETURNING id, scope, notification_id, subscription_id, sink_id, contact, principal, state, attempts, created_at_ms, redeliveries,
          next_at_ms, last_error, delivered_at_ms, owner, lease_until_ms, version;

-- name: RecordNotificationAttempt :execrows
-- Stores the result for the live claim only: the owner and the version of the
-- stored claim, and a lease that has not passed at now_ms. A stopped state
-- needs a delivered time above zero: the wait of a redeliver starts there.
UPDATE notification_deliveries
SET state = sqlc.arg(state), attempts = sqlc.arg(attempts), next_at_ms = sqlc.arg(next_at_ms),
    last_error = sqlc.arg(last_error), delivered_at_ms = sqlc.arg(delivered_at_ms), owner = '',
    lease_until_ms = 0, version = notification_deliveries.version + 1
WHERE notification_deliveries.id = sqlc.arg(id) AND notification_deliveries.scope = sqlc.arg(scope)
  AND notification_deliveries.owner = sqlc.arg(owner) AND notification_deliveries.version = sqlc.arg(version)
  AND notification_deliveries.state = 'pending' AND notification_deliveries.lease_until_ms > sqlc.arg(now_ms)
  AND (CAST(sqlc.arg(state) AS TEXT) = 'pending' OR CAST(sqlc.arg(delivered_at_ms) AS BIGINT) > 0);

-- name: CountNotificationDeliveriesOfSubscriptionBefore :one
-- The number of deliveries of the subscription at or before the cursor
-- (creation time, delivery ID) in the order of
-- ListNotificationDeliveriesOfSubscription: the deliveries that a page after
-- the cursor leaves behind, in byte order
-- (COLLATE "C"). The count stops at max_rows. The row
-- comparison is a bound of the index of the history, so the scan reads only
-- the rows that it counts. The ORDER BY does not change the count; it stays so
-- that the plan reads that index in order and stops at max_rows.
SELECT COUNT(*) FROM (
    SELECT 1 FROM notification_deliveries
    WHERE scope = sqlc.arg(scope) AND subscription_id = sqlc.arg(subscription_id)
      AND (created_at_ms, id COLLATE "C") >= (sqlc.arg(after_ms)::bigint, sqlc.arg(after_id)::text)
    ORDER BY created_at_ms DESC, id COLLATE "C" DESC
    LIMIT sqlc.arg(max_rows)
) AS within_bound;

-- name: ListNotificationDeliveriesOfSubscription :many
SELECT d.id, d.scope, COALESCE(n.name, '') AS scope_name, d.notification_id, d.subscription_id, d.sink_id, d.contact,
       d.principal, d.state, d.attempts, d.created_at_ms, d.redeliveries, d.next_at_ms, d.last_error,
       d.delivered_at_ms, d.owner, d.lease_until_ms, d.version
FROM notification_deliveries AS d
LEFT JOIN namespaces AS n ON n.id = d.scope
WHERE d.scope = sqlc.arg(scope) AND d.subscription_id = sqlc.arg(subscription_id)
ORDER BY d.created_at_ms DESC, d.id COLLATE "C" DESC
LIMIT sqlc.arg(max_rows);

-- name: ListNotificationDeliveriesOfSubscriptionAfter :many
-- The page of ListNotificationDeliveriesOfSubscription after the cursor
-- (creation time, delivery ID): the rows with an older creation time, or with
-- the same creation time and a smaller ID, in byte order (COLLATE "C"), as
-- the order of the query. The row comparison is a bound of the
-- index of the history, so the scan starts at the cursor.
SELECT d.id, d.scope, COALESCE(n.name, '') AS scope_name, d.notification_id, d.subscription_id, d.sink_id, d.contact,
       d.principal, d.state, d.attempts, d.created_at_ms, d.redeliveries, d.next_at_ms, d.last_error,
       d.delivered_at_ms, d.owner, d.lease_until_ms, d.version
FROM notification_deliveries AS d
LEFT JOIN namespaces AS n ON n.id = d.scope
WHERE d.scope = sqlc.arg(scope) AND d.subscription_id = sqlc.arg(subscription_id)
  AND (d.created_at_ms, d.id COLLATE "C") < (sqlc.arg(after_ms)::bigint, sqlc.arg(after_id)::text)
ORDER BY d.created_at_ms DESC, d.id COLLATE "C" DESC
LIMIT sqlc.arg(max_rows);

-- name: RedeliverNotificationDelivery :execrows
UPDATE notification_deliveries
SET state = 'pending', attempts = 0, redeliveries = notification_deliveries.redeliveries + 1,
    last_error = '', owner = '', lease_until_ms = 0, version = notification_deliveries.version + 1
WHERE notification_deliveries.id = sqlc.arg(id) AND notification_deliveries.scope = sqlc.arg(scope)
  AND notification_deliveries.state <> 'pending'
  -- Defense in depth: the adapter checks the limit before the update; this predicate stays so that two
  -- redelivers at the same time cannot pass the limit.
  AND notification_deliveries.redeliveries < sqlc.arg(max_redeliveries);

-- name: UpsertTrigger :execrows
-- The caller checks the fence in the same transaction. A row that exists keeps
-- its unit, its kind and its creation time.
INSERT INTO triggers (
    namespace_id, id, unit_tool, unit_id, kind, preset, cron, source_namespace, source_tool, source_unit_id, paths, enabled,
    last_saver_subject, last_saver_id, run_as_id, created_at_ms, updated_at_ms, next_slot_ms
)
SELECT
    n.id, sqlc.arg(id), sqlc.arg(unit_tool), sqlc.arg(unit_id), sqlc.arg(kind), sqlc.arg(preset), sqlc.arg(cron),
    sqlc.arg(source_namespace), sqlc.arg(source_tool), sqlc.arg(source_unit_id), sqlc.arg(paths), sqlc.arg(enabled)::bigint,
    sqlc.arg(last_saver_subject), sqlc.arg(last_saver_id), sqlc.arg(run_as_id), sqlc.arg(created_at_ms)::bigint, sqlc.arg(updated_at_ms)::bigint,
    sqlc.arg(next_slot_ms)::bigint
FROM namespaces AS n
WHERE n.name = sqlc.arg(namespace)
ON CONFLICT (namespace_id, id) DO UPDATE SET
    preset = excluded.preset, cron = excluded.cron, source_namespace = excluded.source_namespace,
    source_tool = excluded.source_tool, source_unit_id = excluded.source_unit_id, paths = excluded.paths, enabled = excluded.enabled,
    last_saver_subject = excluded.last_saver_subject, last_saver_id = excluded.last_saver_id, run_as_id = excluded.run_as_id,
    updated_at_ms = GREATEST(triggers.updated_at_ms, excluded.updated_at_ms), next_slot_ms = excluded.next_slot_ms;

-- name: GetTrigger :one
SELECT n.name AS namespace, t.id, t.unit_tool, t.unit_id, t.kind, t.preset, t.cron, t.source_namespace,
    t.source_tool, t.source_unit_id, t.paths, t.enabled, t.last_saver_subject, t.last_saver_id, t.run_as_id, t.created_at_ms, t.updated_at_ms,
    t.next_slot_ms
FROM triggers AS t
JOIN namespaces AS n ON n.id = t.namespace_id
WHERE n.name = sqlc.arg(namespace) AND t.id = sqlc.arg(id);

-- name: TriggerLimits :many
-- One statement reads a consistent pair even during an installation PATCH.
SELECT key, value FROM settings
WHERE scope_id = sqlc.arg(scope_id) AND (key = sqlc.arg(unit_key) OR key = sqlc.arg(source_key));

-- name: ClaimFollowsDelivery :execrows
-- Run after LockDueFollowsDelivery and claim validation in the fenced transaction.
-- Defense in depth: repeat the fence, snapshot and due checks at the write,
-- even under the lock. The caller must see exactly one changed row.
UPDATE follows_deliveries
SET claim_id = sqlc.arg(claim_id), attempt_count = attempt_count + 1,
    next_attempt_ms = sqlc.arg(next_attempt_ms)
WHERE namespace_id = sqlc.arg(namespace_id)
  AND namespace_id = (SELECT n.id FROM namespaces AS n
                      WHERE n.name = sqlc.arg(namespace) AND n.failover_version = sqlc.arg(fence_version))
  AND trigger_id = sqlc.arg(trigger_id)
  AND version_id = sqlc.arg(version_id)
  AND outcome = 'pending'
  AND source_unit_id = sqlc.arg(source_unit_id)
  AND target_unit_id = sqlc.arg(target_unit_id)
  AND run_as_id = sqlc.arg(run_as_id)
  AND published_at_ms = sqlc.arg(published_at_ms)
  AND attempt_count = sqlc.arg(attempt_count)
  AND claim_id = sqlc.arg(old_claim_id)
  AND next_attempt_ms = sqlc.arg(old_next_attempt_ms)
  AND next_attempt_ms <= sqlc.arg(now_ms)
  AND sqlc.arg(claim_id) <> ''
  AND sqlc.arg(claim_id) <> claim_id
  AND sqlc.arg(next_attempt_ms) > sqlc.arg(now_ms);

-- name: CountTriggersOfUnit :one
-- Disabled rows still occupy a slot. Count before adding a new ID.
SELECT count(*) FROM triggers AS t
JOIN namespaces AS n ON n.id = t.namespace_id
WHERE n.name = sqlc.arg(namespace) AND t.unit_tool = sqlc.arg(unit_tool) AND t.unit_id = sqlc.arg(unit_id);

-- name: CountDeclaredFollowers :one
-- Count distinct dependents for a delete, without the graph page limit. The
-- subquery lets the planner search the triggers of one namespace instead of a
-- scan of all of them.
SELECT count(*) FROM (
    SELECT DISTINCT t.unit_tool, t.unit_id FROM triggers AS t
    JOIN namespaces AS n ON n.id = t.namespace_id
    WHERE t.namespace_id = (SELECT owner.id FROM namespaces AS owner WHERE owner.name = sqlc.arg(namespace))
      AND t.kind = 'follows' AND t.source_namespace = n.name
      AND t.source_tool = sqlc.arg(source_tool) AND t.source_unit_id = sqlc.arg(source_unit_id)
      AND (EXISTS (SELECT 1 FROM inventory AS i
                   WHERE i.namespace = n.name AND i.tool = t.unit_tool AND i.unit_id = t.unit_id)
        OR EXISTS (SELECT 1 FROM inventory_deleted AS d
                   WHERE d.namespace = n.name AND d.tool = t.unit_tool AND d.unit_id = t.unit_id))
) AS followers;

-- name: CountTriggerFollowers :one
-- Count saved followers, including disabled ones, before adding an edge.
SELECT count(*) FROM triggers AS t
JOIN namespaces AS n ON n.id = t.namespace_id
WHERE n.name = sqlc.arg(namespace) AND t.kind = 'follows'
  AND t.source_namespace = sqlc.arg(source_namespace) AND t.source_tool = sqlc.arg(source_tool)
  AND t.source_unit_id = sqlc.arg(source_unit_id);

-- name: CountLiveInventoryUnit :one
-- Counts the live entries of one unit by its stable ID. A soft delete removes
-- the entry in its own transaction, so a save under the namespace fence reads
-- the answer of the last delete.
SELECT count(*) FROM inventory
WHERE namespace = sqlc.arg(namespace) AND tool = sqlc.arg(tool) AND unit_id = sqlc.arg(unit_id);

-- name: ExpireDueFollowsDelivery :one
-- Only after refuseBadHistory and the claim check of the locked candidate.
-- Defense in depth: the conditions on the history do not rely on either.
-- A lease taken just
-- before the deadline can keep the row out of the due set past 24 hours.
-- Return the stored reason for the audit in this transaction.
UPDATE follows_deliveries
SET outcome = 'expired', ended_at_ms = sqlc.arg(now_ms),
    reason = CASE WHEN reason = '' THEN 'not-tried' ELSE reason END,
    claim_id = '', next_attempt_ms = 0, outage_since_ms = 0, notified_at_ms = 0
WHERE namespace_id = sqlc.arg(namespace_id)
  AND namespace_id = (SELECT n.id FROM namespaces AS n
                      WHERE n.name = sqlc.arg(namespace) AND n.failover_version = sqlc.arg(fence_version))
  AND trigger_id = sqlc.arg(trigger_id)
  AND version_id = sqlc.arg(version_id)
  AND outcome = 'pending'
  AND source_unit_id = sqlc.arg(source_unit_id)
  AND target_unit_id = sqlc.arg(target_unit_id)
  AND run_as_id = sqlc.arg(run_as_id)
  AND published_at_ms = sqlc.arg(published_at_ms)
  AND attempt_count = sqlc.arg(attempt_count)
  AND claim_id = sqlc.arg(claim_id)
  AND next_attempt_ms = sqlc.arg(next_attempt_ms)
  AND next_attempt_ms <= sqlc.arg(now_ms)
  AND published_at_ms BETWEEN 1 AND CAST(sqlc.arg(now_ms) AS BIGINT) - 86400000
  AND ended_at_ms = 0 AND started_by = ''
  AND reason = sqlc.arg(reason) AND limit_name = sqlc.arg(limit_name) AND limit_value = sqlc.arg(limit_value)
  AND ((reason IN ('', 'internal', 'unavailable') AND limit_name = '' AND limit_value = 0)
    OR (reason = 'job.limit' AND limit_name IN ('unit', 'namespace') AND limit_value > 0))
RETURNING reason;

-- name: ListTriggersOfUnit :many
SELECT n.name AS namespace, t.id, t.unit_tool, t.unit_id, t.kind, t.preset, t.cron, t.source_namespace,
    t.source_tool, t.source_unit_id, t.paths, t.enabled, t.last_saver_subject, t.last_saver_id, t.run_as_id, t.created_at_ms, t.updated_at_ms,
    t.next_slot_ms
FROM triggers AS t
JOIN namespaces AS n ON n.id = t.namespace_id
WHERE n.name = sqlc.arg(namespace) AND t.unit_tool = sqlc.arg(unit_tool) AND t.unit_id = sqlc.arg(unit_id)
ORDER BY t.id COLLATE "C";

-- name: ListTriggerFollowers :many
SELECT n.name AS namespace, t.id, t.unit_tool, t.unit_id, t.kind, t.preset, t.cron, t.source_namespace,
    t.source_tool, t.source_unit_id, t.paths, t.enabled, t.last_saver_subject, t.last_saver_id, t.run_as_id, t.created_at_ms, t.updated_at_ms,
    t.next_slot_ms
FROM triggers AS t
JOIN namespaces AS n ON n.id = t.namespace_id
WHERE n.name = sqlc.arg(namespace) AND t.kind = 'follows' AND t.enabled = 1
  AND t.source_namespace = sqlc.arg(source_namespace) AND t.source_tool = sqlc.arg(source_tool)
  AND t.source_unit_id = sqlc.arg(source_unit_id)
ORDER BY t.id COLLATE "C";

-- name: ListDeclaredFollowers :many
-- A disabled trigger keeps its declaration. Keep both ends through recovery.
WITH ranked AS (
    SELECT n.name AS namespace, t.*,
        row_number() OVER (PARTITION BY t.namespace_id, t.source_tool, t.source_unit_id, t.unit_tool, t.unit_id
                           ORDER BY t.updated_at_ms DESC, t.id) AS position_in_pair
    FROM triggers AS t
    JOIN namespaces AS n ON n.id = t.namespace_id
    WHERE t.kind = 'follows' AND t.source_namespace = n.name
      AND ((t.source_tool || ':' || n.name || '/' || t.source_unit_id) = ANY(sqlc.arg(sources)::text[])
        OR (t.unit_tool || ':' || n.name || '/' || t.unit_id) = ANY(sqlc.arg(dependents)::text[]))
      AND (EXISTS (SELECT 1 FROM inventory AS i
                   WHERE i.namespace = n.name AND i.tool = t.source_tool AND i.unit_id = t.source_unit_id)
        OR EXISTS (SELECT 1 FROM inventory_deleted AS d
                   WHERE d.namespace = n.name AND d.tool = t.source_tool AND d.unit_id = t.source_unit_id))
      AND (EXISTS (SELECT 1 FROM inventory AS i
                   WHERE i.namespace = n.name AND i.tool = t.unit_tool AND i.unit_id = t.unit_id)
        OR EXISTS (SELECT 1 FROM inventory_deleted AS d
                   WHERE d.namespace = n.name AND d.tool = t.unit_tool AND d.unit_id = t.unit_id))
)
SELECT namespace, id, unit_tool, unit_id, kind, preset, cron, source_namespace, source_tool,
    source_unit_id, paths, enabled, last_saver_subject, last_saver_id, run_as_id, created_at_ms, updated_at_ms, next_slot_ms
FROM ranked
WHERE position_in_pair = 1
ORDER BY (source_tool || ':' || namespace || '/' || source_unit_id) COLLATE "C",
         (unit_tool || ':' || namespace || '/' || unit_id) COLLATE "C"
LIMIT sqlc.arg(max_rows);

-- name: ListDeclaredFollowersOfSource :many
-- List the dependents that CountDeclaredFollowers counts. The delete runs it
-- under its locks. The subquery lets the planner search the triggers of one
-- namespace instead of a scan of all of them.
WITH ranked AS (
    SELECT n.name AS namespace, t.*,
        row_number() OVER (PARTITION BY t.unit_tool, t.unit_id
                           ORDER BY t.updated_at_ms DESC, t.id) AS position_in_pair
    FROM triggers AS t
    JOIN namespaces AS n ON n.id = t.namespace_id
    WHERE t.namespace_id = (SELECT owner.id FROM namespaces AS owner WHERE owner.name = sqlc.arg(namespace))
      AND t.kind = 'follows' AND t.source_namespace = n.name
      AND t.source_tool = sqlc.arg(source_tool) AND t.source_unit_id = sqlc.arg(source_unit_id)
      AND (EXISTS (SELECT 1 FROM inventory AS i
                   WHERE i.namespace = n.name AND i.tool = t.unit_tool AND i.unit_id = t.unit_id)
        OR EXISTS (SELECT 1 FROM inventory_deleted AS d
                   WHERE d.namespace = n.name AND d.tool = t.unit_tool AND d.unit_id = t.unit_id))
)
SELECT namespace, id, unit_tool, unit_id, kind, preset, cron, source_namespace, source_tool,
    source_unit_id, paths, enabled, last_saver_subject, last_saver_id, run_as_id, created_at_ms, updated_at_ms, next_slot_ms
FROM ranked
WHERE position_in_pair = 1
ORDER BY unit_tool COLLATE "C", unit_id COLLATE "C"
LIMIT sqlc.arg(max_rows);

-- name: ListDueFollowsNamespaces :many
-- Only the namespaces of the installation home. The fence refuses a claim in
-- another one, so it must not use a place in the round.
WITH cursor_id AS (SELECT CAST(sqlc.arg(after_id) AS TEXT) AS after_id)
SELECT n.id, n.name
FROM namespaces AS n CROSS JOIN cursor_id
WHERE n.primary_installation = sqlc.arg(home) AND EXISTS (
    SELECT 1 FROM follows_deliveries AS d
    WHERE d.namespace_id = n.id AND d.outcome = 'pending'
      AND d.next_attempt_ms <= sqlc.arg(now_ms)
)
ORDER BY CASE WHEN n.id COLLATE "C" > cursor_id.after_id THEN 0 ELSE 1 END,
         n.id COLLATE "C"
LIMIT CAST(sqlc.arg(max_rows) AS BIGINT);

-- name: ListEnabledFollowTriggers :many
SELECT n.name AS namespace, t.id, t.unit_tool, t.unit_id, t.kind, t.preset, t.cron, t.source_namespace,
    t.source_tool, t.source_unit_id, t.paths, t.enabled, t.last_saver_subject, t.last_saver_id, t.run_as_id, t.created_at_ms, t.updated_at_ms,
    t.next_slot_ms
FROM triggers AS t
JOIN namespaces AS n ON n.id = t.namespace_id
WHERE n.name = sqlc.arg(namespace) AND t.kind = 'follows' AND t.enabled = 1
ORDER BY t.id COLLATE "C";

-- name: LockDueFollowsDelivery :one
-- Inside the fenced write transaction, take one candidate for validation.
-- Include malformed and expired pending rows so the caller can end them.
SELECT * FROM follows_deliveries
WHERE namespace_id = sqlc.arg(namespace_id) AND outcome = 'pending'
  AND next_attempt_ms <= sqlc.arg(now_ms)
ORDER BY next_attempt_ms, trigger_id COLLATE "C", version_id COLLATE "C"
LIMIT 1
FOR UPDATE SKIP LOCKED;

-- name: MoveTriggerNextSlot :execrows
-- Moves the next slot of a schedule trigger from the value that the caller read
-- to the value after the claim. The compare on the old value is a layer of its
-- own: the transaction of the caller already serializes the writes of the
-- namespace, and this statement still changes no row when the slot moved.
UPDATE triggers
SET next_slot_ms = sqlc.arg(next_slot_ms)::bigint
WHERE triggers.id = sqlc.arg(id)
  AND triggers.kind = 'schedule' AND triggers.enabled = 1
  AND triggers.next_slot_ms = sqlc.arg(old_next_slot_ms)::bigint
  AND triggers.namespace_id = (SELECT n.id FROM namespaces AS n WHERE n.name = sqlc.arg(namespace));

-- name: PruneFollowsDeliveries :execrows
-- Run in the publication transaction. Keep 30 days of ended rows and
-- the last publication of each live trigger. For equal millisecond times,
-- the larger version ID in byte order wins on both stores.
WITH victims AS (
    SELECT d.namespace_id, d.trigger_id, d.version_id
    FROM follows_deliveries AS d
    WHERE d.namespace_id = sqlc.arg(namespace_id)
      AND d.outcome IN ('refused', 'canceled', 'superseded', 'expired')
      AND d.ended_at_ms > 0
      AND d.ended_at_ms < CAST(sqlc.arg(now_ms) AS BIGINT) - 2592000000
      AND (
          NOT EXISTS (
              SELECT 1 FROM triggers AS t
              WHERE t.namespace_id = d.namespace_id AND t.id = d.trigger_id
          )
          OR d.version_id <> (
              SELECT n.version_id FROM follows_deliveries AS n
              WHERE n.namespace_id = d.namespace_id AND n.trigger_id = d.trigger_id
              ORDER BY n.published_at_ms DESC, n.version_id COLLATE "C" DESC
              LIMIT 1
          )
      )
    ORDER BY d.ended_at_ms, d.trigger_id COLLATE "C", d.version_id COLLATE "C"
    LIMIT GREATEST(100, CAST(sqlc.arg(written) AS BIGINT))
    FOR UPDATE OF d SKIP LOCKED
)
DELETE FROM follows_deliveries AS f
USING victims AS v
WHERE f.namespace_id = v.namespace_id AND f.trigger_id = v.trigger_id AND f.version_id = v.version_id;

-- name: RefuseCorruptDelivery :execrows
-- Defense in depth: the selection already holds the row lock and the
-- namespace fence. Match the same claim snapshot at the terminal write.
UPDATE follows_deliveries
SET outcome = 'refused', reason = 'trigger.delivery-corrupt', ended_at_ms = sqlc.arg(now_ms),
    claim_id = '', next_attempt_ms = 0, job_id = '', started_by = '', newer_version_id = '',
    limit_name = '', limit_value = 0, outage_since_ms = 0, notified_at_ms = 0
WHERE namespace_id = sqlc.arg(namespace_id)
  AND namespace_id = (SELECT n.id FROM namespaces AS n
                      WHERE n.name = sqlc.arg(namespace) AND n.failover_version = sqlc.arg(fence_version))
  AND trigger_id = sqlc.arg(trigger_id)
  AND version_id = sqlc.arg(version_id)
  AND outcome = 'pending'
  AND source_unit_id = sqlc.arg(source_unit_id)
  AND target_unit_id = sqlc.arg(target_unit_id)
  AND run_as_id = sqlc.arg(run_as_id)
  AND published_at_ms = sqlc.arg(published_at_ms)
  AND attempt_count = sqlc.arg(attempt_count)
  AND claim_id = sqlc.arg(claim_id)
  AND next_attempt_ms = sqlc.arg(next_attempt_ms)
  AND next_attempt_ms <= sqlc.arg(now_ms);

-- name: WaitFollowsDelivery :execrows
-- Run after receipt, row and lease checks in the fenced transaction.
-- Defense in depth: consume the exact pending claim once. A failed
-- try cannot push the retry past the due time set when taking the claim.
-- A row at its publication deadline expires and takes no wait.
UPDATE follows_deliveries
SET claim_id = '', next_attempt_ms = sqlc.arg(next_attempt_ms),
    reason = sqlc.arg(reason), limit_name = sqlc.arg(limit_name), limit_value = sqlc.arg(limit_value),
    outage_since_ms = CASE WHEN outage_since_ms = 0 THEN CAST(sqlc.arg(now_ms) AS BIGINT) ELSE outage_since_ms END
WHERE namespace_id = sqlc.arg(namespace_id)
  AND namespace_id = (SELECT n.id FROM namespaces AS n
                      WHERE n.name = sqlc.arg(namespace) AND n.failover_version = sqlc.arg(fence_version))
  AND trigger_id = sqlc.arg(trigger_id)
  AND version_id = sqlc.arg(version_id)
  AND outcome = 'pending'
  AND source_unit_id = sqlc.arg(source_unit_id)
  AND target_unit_id = sqlc.arg(target_unit_id)
  AND run_as_id = sqlc.arg(run_as_id)
  AND published_at_ms = sqlc.arg(published_at_ms)
  AND attempt_count = sqlc.arg(attempt_count)
  AND claim_id = sqlc.arg(claim_id) AND claim_id <> ''
  AND next_attempt_ms = sqlc.arg(old_next_attempt_ms)
  AND CAST(sqlc.arg(next_attempt_ms) AS BIGINT) > CAST(sqlc.arg(now_ms) AS BIGINT)
  AND sqlc.arg(next_attempt_ms) <= next_attempt_ms
  AND published_at_ms > CAST(sqlc.arg(now_ms) AS BIGINT) - 86400000
  AND (((sqlc.arg(reason) = 'unavailable' OR sqlc.arg(reason) = 'internal')
        AND sqlc.arg(limit_name) = '' AND CAST(sqlc.arg(limit_value) AS BIGINT) = 0)
    OR (sqlc.arg(reason) = 'job.limit'
        AND (sqlc.arg(limit_name) = 'unit' OR sqlc.arg(limit_name) = 'namespace') AND sqlc.arg(limit_value) > 0));

-- name: DeleteTrigger :execrows
DELETE FROM triggers
WHERE triggers.id = sqlc.arg(id)
  AND triggers.namespace_id = (SELECT n.id FROM namespaces AS n WHERE n.name = sqlc.arg(namespace));

-- name: GetDriftResult :one
-- The namespace and the tool are part of the key: a result of another
-- namespace or another tool reads as no row.
SELECT d.unit_id, n.name AS namespace, d.tool, d.job_id, d.status, d.checked_at_ms, d.truncated, d.resources_json
FROM drift_results AS d
JOIN namespaces AS n ON n.id = d.namespace_id
WHERE n.name = sqlc.arg(namespace) AND d.unit_id = sqlc.arg(unit_id) AND d.tool = sqlc.arg(tool);

-- name: UpsertDriftResult :execrows
-- The caller checks the fence, the job and the time in the same transaction.
-- A row of the same unit ID in another namespace or of another tool is not
-- replaced: the count is 0. A stored row of the same job is not replaced
-- either (count 0). A stored row that is not older is not replaced either
-- (count 0), so that two writers cannot put an older result over a newer one.
INSERT INTO drift_results (unit_id, namespace_id, tool, job_id, status, checked_at_ms, truncated, resources_json)
VALUES (
    sqlc.arg(unit_id), (SELECT n.id FROM namespaces AS n WHERE n.name = sqlc.arg(namespace)), sqlc.arg(tool),
    sqlc.arg(job_id), sqlc.arg(status), sqlc.arg(checked_at_ms), sqlc.arg(truncated), sqlc.arg(resources_json)
)
ON CONFLICT (unit_id) DO UPDATE SET
    job_id = excluded.job_id, status = excluded.status, checked_at_ms = excluded.checked_at_ms,
    truncated = excluded.truncated, resources_json = excluded.resources_json
WHERE drift_results.namespace_id = excluded.namespace_id AND drift_results.tool = excluded.tool
  AND drift_results.job_id <> excluded.job_id
  AND drift_results.checked_at_ms < excluded.checked_at_ms;

-- name: DeleteDriftResult :exec
DELETE FROM drift_results
WHERE drift_results.unit_id = sqlc.arg(unit_id)
  AND drift_results.namespace_id = (SELECT n.id FROM namespaces AS n WHERE n.name = sqlc.arg(namespace));

-- name: GetFileSet :one
SELECT n.name AS namespace, f.tool, f.unit_id, f.item, f.manifest, f.tar_size, f.item_key_id,
       f.created_by, f.created_at_ms, f.tar_blob, f.stored_size, f.stored_md5, f.redacted_at_ms
FROM file_sets AS f
JOIN namespaces AS n ON n.id = f.namespace_id
WHERE n.name = sqlc.arg(namespace) AND f.tool = sqlc.arg(tool) AND f.unit_id = sqlc.arg(unit_id)
  AND f.item = sqlc.arg(item);

-- name: NextUnredactedFileSet :one
SELECT n.name AS namespace, f.tool, f.unit_id, f.item, f.manifest, f.tar_size, f.item_key_id,
       f.created_by, f.created_at_ms, f.tar_blob, f.stored_size, f.stored_md5, f.redacted_at_ms
FROM file_sets AS f
JOIN namespaces AS n ON n.id = f.namespace_id
WHERE n.name = sqlc.arg(namespace) AND f.tool = sqlc.arg(tool) AND f.unit_id = sqlc.arg(unit_id)
  AND f.item > sqlc.arg(after_item) AND f.tar_blob <> '' AND f.redacted_at_ms = 0
  -- Defense in depth: the manifest survives redaction even if the row loses its mark.
  AND NOT EXISTS (
      SELECT 1 FROM redactions AS r
      WHERE r.namespace_id = f.namespace_id AND r.tool = f.tool AND r.unit_id = f.unit_id
        AND r.kind = 'file-set' AND r.item_id = f.item
  )
ORDER BY f.item
LIMIT 1;

-- name: InsertFileSet :execrows
-- The caller checks the fence and the unit in the same transaction.
INSERT INTO file_sets (
    namespace_id, tool, unit_id, item, manifest, tar_size, item_key_id, created_by, created_at_ms
)
VALUES (
    (SELECT n.id FROM namespaces AS n WHERE n.name = sqlc.arg(namespace)),
    sqlc.arg(tool), sqlc.arg(unit_id), sqlc.arg(item), sqlc.arg(manifest),
    sqlc.arg(tar_size), sqlc.arg(item_key_id), sqlc.arg(created_by), sqlc.arg(created_at_ms)
);

-- name: CommitFileSet :execrows
-- Only a row with no tar file changes, so the first commit stays.
UPDATE file_sets
SET tar_blob = sqlc.arg(tar_blob), stored_size = sqlc.arg(stored_size), stored_md5 = sqlc.arg(stored_md5)
WHERE file_sets.tar_blob = '' AND file_sets.tool = sqlc.arg(tool) AND file_sets.unit_id = sqlc.arg(unit_id)
  AND file_sets.item = sqlc.arg(item)
  AND file_sets.namespace_id = (SELECT n.id FROM namespaces AS n WHERE n.name = sqlc.arg(namespace));

-- name: MarkFileSetRedacted :execrows
UPDATE file_sets
SET redacted_at_ms = sqlc.arg(redacted_at_ms)
WHERE file_sets.redacted_at_ms = 0 AND file_sets.tool = sqlc.arg(tool) AND file_sets.unit_id = sqlc.arg(unit_id)
  AND file_sets.item = sqlc.arg(item)
  AND file_sets.namespace_id = (SELECT n.id FROM namespaces AS n WHERE n.name = sqlc.arg(namespace));

-- name: DeleteFileSetsOfUnit :exec
DELETE FROM file_sets
WHERE file_sets.tool = sqlc.arg(tool) AND file_sets.unit_id = sqlc.arg(unit_id)
  AND file_sets.namespace_id = (SELECT n.id FROM namespaces AS n WHERE n.name = sqlc.arg(namespace));

-- name: InsertItemKey :one
-- The caller checks the fence in the same transaction. A record for the same
-- item is not written, and the statement returns no row: the caller reads the
-- stored record. The row holds the clock of the database, which the caller
-- compares with the start of the attempt. It is clock_timestamp() and not now():
-- now() is the start of the transaction, so a transaction that waited for a lock
-- would look younger than it is.
INSERT INTO item_keys (
    id, namespace_id, scope_id, kind, item, wrapper_id, created_at_ms, shredded_at_ms, blob_version, blob_size, blob_md5,
    blob_attempt
)
VALUES (
    sqlc.arg(id), (SELECT n.id FROM namespaces AS n WHERE n.name = sqlc.arg(namespace)),
    sqlc.arg(scope_id), sqlc.arg(kind), sqlc.arg(item), sqlc.arg(wrapper_id), sqlc.arg(created_at_ms), 0,
    sqlc.arg(blob_version), sqlc.arg(blob_size), sqlc.arg(blob_md5), sqlc.arg(blob_attempt)
)
ON CONFLICT (namespace_id, scope_id, kind, item) DO NOTHING
RETURNING FLOOR(EXTRACT(EPOCH FROM clock_timestamp()) * 1000)::bigint AS now_ms;

-- name: GetItemKey :one
SELECT k.id, n.name AS namespace, k.scope_id, k.kind, k.item, k.wrapper_id, k.created_at_ms, k.shredded_at_ms,
       k.blob_version, k.blob_size, k.blob_md5, k.blob_attempt
FROM item_keys AS k
JOIN namespaces AS n ON n.id = k.namespace_id
WHERE n.name = sqlc.arg(namespace) AND k.scope_id = sqlc.arg(scope_id) AND k.kind = sqlc.arg(kind)
  AND k.item = sqlc.arg(item);

-- name: GetItemKeyNow :one
-- The clock of the database, and the record of the item with it. There is always one
-- row: without a record its id is empty. One statement reads both, so a writer
-- gets the start of its attempt with no second round trip.
-- The time is clock_timestamp(), the time of the read. now() is the start of the
-- transaction, which can be earlier.
SELECT
    FLOOR(EXTRACT(EPOCH FROM clock_timestamp()) * 1000)::bigint AS now_ms,
    COALESCE(k.id, '')::text AS id,
    COALESCE(k.scope_id, '')::text AS scope_id,
    COALESCE(k.kind, '')::text AS kind,
    COALESCE(k.item, '')::text AS item,
    COALESCE(k.wrapper_id, '')::text AS wrapper_id,
    COALESCE(k.created_at_ms, 0)::bigint AS created_at_ms,
    COALESCE(k.shredded_at_ms, 0)::bigint AS shredded_at_ms,
    COALESCE(k.blob_version, 0)::bigint AS blob_version,
    COALESCE(k.blob_size, 0)::bigint AS blob_size,
    COALESCE(k.blob_md5, '')::bytea AS blob_md5,
    COALESCE(k.blob_attempt, '')::text AS blob_attempt
FROM (SELECT 1 AS one) AS always
LEFT JOIN item_keys AS k
    ON k.namespace_id = (SELECT n.id FROM namespaces AS n WHERE n.name = sqlc.arg(namespace))
    AND k.scope_id = sqlc.arg(scope_id) AND k.kind = sqlc.arg(kind) AND k.item = sqlc.arg(item);

-- name: ShredItemKey :execrows
-- Only a record that is not shredded changes, so a second shred keeps the
-- first shred time.
UPDATE item_keys
SET shredded_at_ms = sqlc.arg(shredded_at_ms)
WHERE item_keys.shredded_at_ms = 0 AND item_keys.scope_id = sqlc.arg(scope_id) AND item_keys.kind = sqlc.arg(kind)
  AND item_keys.item = sqlc.arg(item)
  AND item_keys.namespace_id = (SELECT n.id FROM namespaces AS n WHERE n.name = sqlc.arg(namespace));

-- name: ListItemKeys :many
SELECT k.id, n.name AS namespace, k.scope_id, k.kind, k.item, k.wrapper_id, k.created_at_ms, k.shredded_at_ms,
       k.blob_version, k.blob_size, k.blob_md5, k.blob_attempt
FROM item_keys AS k
JOIN namespaces AS n ON n.id = k.namespace_id
WHERE n.name = sqlc.arg(namespace) AND k.scope_id = sqlc.arg(scope_id) AND k.id > sqlc.arg(after)
ORDER BY k.id
LIMIT sqlc.arg(max_rows)::bigint;

-- name: ListItemKeyBlobNames :many
-- One statement reads the namespace and its records. No row means that the
-- namespace is missing. A row with an empty ID means that no record matches.
SELECT COALESCE(k.id, '') AS id, COALESCE(k.blob_version, 0) AS blob_version, COALESCE(k.blob_attempt, '') AS blob_attempt
FROM namespaces AS n
LEFT JOIN item_keys AS k ON k.namespace_id = n.id AND k.id = ANY(sqlc.arg(ids)::text[])
WHERE n.id = sqlc.arg(namespace_id);

-- name: ListItemKeyWrapperIDs :many
SELECT DISTINCT wrapper_id
FROM item_keys
WHERE shredded_at_ms = 0
ORDER BY wrapper_id;

-- name: GetRedaction :one
SELECT r.id, n.name AS namespace, r.tool, r.unit_id, r.kind, r.item_id, r.cause, r.reason, r.actor_subject,
       r.actor_token_id, r.actor_job_id, r.item_key_id, r.audit_hash, r.blob_keys, r.key_blobs,
       r.redacted_at_ms
FROM redactions AS r
JOIN namespaces AS n ON n.id = r.namespace_id
WHERE r.id = sqlc.arg(id) AND n.name = sqlc.arg(namespace);

-- name: GetRedactionOfItem :one
SELECT r.id, n.name AS namespace, r.tool, r.unit_id, r.kind, r.item_id, r.cause, r.reason, r.actor_subject,
       r.actor_token_id, r.actor_job_id, r.item_key_id, r.audit_hash, r.blob_keys, r.key_blobs,
       r.redacted_at_ms
FROM redactions AS r
JOIN namespaces AS n ON n.id = r.namespace_id
WHERE n.name = sqlc.arg(namespace) AND r.tool = sqlc.arg(tool) AND r.unit_id = sqlc.arg(unit_id)
  AND r.kind = sqlc.arg(kind) AND r.item_id = sqlc.arg(item_id);

-- name: GetRedactionTarget :one
-- The caller checks the fence and holds the namespace row for update in the same
-- transaction.
SELECT t.ordinal, t.ref, t.state, t.done_at_ms, t.attempts, t.last_try_at_ms, t.next_try_at_ms, t.reason,
       t.failures, t.erased_count, t.try_id
FROM redaction_targets AS t
WHERE t.redaction_id = sqlc.arg(redaction_id) AND t.ref = sqlc.arg(ref);

-- name: GetRedactionKeyBlobs :one
-- The caller holds the namespace row for update in the same transaction.
SELECT r.key_blobs
FROM redactions AS r
JOIN namespaces AS n ON n.id = r.namespace_id
WHERE r.id = sqlc.arg(id) AND n.name = sqlc.arg(namespace);

-- name: DeleteStoppedRedaction :exec
-- Deletes the record of an item that has no shred target: a restore stopped it,
-- and it removed nothing. The caller checks the fence and stores the record of
-- a real redaction in the same transaction.
DELETE FROM redactions
WHERE redactions.namespace_id = (SELECT n.id FROM namespaces AS n WHERE n.name = sqlc.arg(namespace))
  AND redactions.tool = sqlc.arg(tool) AND redactions.unit_id = sqlc.arg(unit_id)
  AND redactions.kind = sqlc.arg(kind) AND redactions.item_id = sqlc.arg(item_id)
  AND NOT EXISTS (SELECT 1 FROM redaction_targets AS t WHERE t.redaction_id = redactions.id);

-- name: InsertRedaction :execrows
-- The caller checks the fence in the same transaction. A record of the same
-- item is not written: the caller reads the stored record.
INSERT INTO redactions (
    id, namespace_id, tool, unit_id, kind, item_id, cause, reason, actor_subject, actor_token_id, actor_job_id,
    item_key_id, audit_hash, blob_keys, key_blobs, redacted_at_ms
)
VALUES (
    sqlc.arg(id), (SELECT n.id FROM namespaces AS n WHERE n.name = sqlc.arg(namespace)), sqlc.arg(tool),
    sqlc.arg(unit_id), sqlc.arg(kind), sqlc.arg(item_id), sqlc.arg(cause), sqlc.arg(reason),
    sqlc.arg(actor_subject), sqlc.arg(actor_token_id), sqlc.arg(actor_job_id), sqlc.arg(item_key_id),
    sqlc.arg(audit_hash), sqlc.arg(blob_keys), sqlc.arg(key_blobs), sqlc.arg(redacted_at_ms)
)
ON CONFLICT DO NOTHING;

-- name: InsertRedactionTarget :exec
-- The caller checks the fence in the same transaction.
INSERT INTO redaction_targets (redaction_id, ordinal, kind, ref, state, next_try_at_ms)
VALUES (
    sqlc.arg(redaction_id), sqlc.arg(ordinal), sqlc.arg(kind), sqlc.arg(ref), 'pending', sqlc.arg(next_try_at_ms)
);

-- name: ListDueRedactions :many
SELECT r.id, n.name AS namespace
FROM redaction_targets AS t
JOIN redactions AS r ON r.id = t.redaction_id
JOIN namespaces AS n ON n.id = r.namespace_id
WHERE t.ref = sqlc.arg(ref) AND t.state = 'pending' AND t.next_try_at_ms <= sqlc.arg(now_ms)
ORDER BY t.next_try_at_ms, t.redaction_id
LIMIT sqlc.arg(max_rows)::bigint;

-- name: ListRedactionTargets :many
SELECT t.ordinal, t.ref, t.state, t.done_at_ms, t.attempts, t.last_try_at_ms, t.next_try_at_ms, t.reason,
       t.failures, t.erased_count, t.try_id
FROM redaction_targets AS t
WHERE t.redaction_id = sqlc.arg(redaction_id)
ORDER BY t.ordinal;

-- name: ListRedactionsOfUnit :many
SELECT r.id, n.name AS namespace, r.tool, r.unit_id, r.kind, r.item_id, r.cause, r.reason, r.actor_subject,
       r.actor_token_id, r.actor_job_id, r.item_key_id, r.audit_hash, r.blob_keys, r.key_blobs,
       r.redacted_at_ms
FROM redactions AS r
JOIN namespaces AS n ON n.id = r.namespace_id
WHERE n.name = sqlc.arg(namespace) AND r.tool = sqlc.arg(tool) AND r.unit_id = sqlc.arg(unit_id)
ORDER BY r.redacted_at_ms DESC, r.id DESC
LIMIT sqlc.arg(max_rows)::bigint;

-- name: ListRedactionsOfUnitAfter :many
SELECT r.id, n.name AS namespace, r.tool, r.unit_id, r.kind, r.item_id, r.cause, r.reason, r.actor_subject,
       r.actor_token_id, r.actor_job_id, r.item_key_id, r.audit_hash, r.blob_keys, r.key_blobs,
       r.redacted_at_ms
FROM redactions AS r
JOIN namespaces AS n ON n.id = r.namespace_id
WHERE n.name = sqlc.arg(namespace) AND r.tool = sqlc.arg(tool) AND r.unit_id = sqlc.arg(unit_id)
  AND (r.redacted_at_ms < sqlc.arg(after_ms) OR (r.redacted_at_ms = sqlc.arg(after_ms) AND r.id < sqlc.arg(after_id)))
ORDER BY r.redacted_at_ms DESC, r.id DESC
LIMIT sqlc.arg(max_rows)::bigint;

-- name: RequeueRedactionTarget :execrows
-- A restore calls it with the names of the live target and the source target
-- only. It keeps the count of tries and the time of the last one. It changes a
-- pending target too: the blobs that an earlier try erased can be back. It has
-- the rule of historyshredsvc.Requeue in one statement for all records. It
-- changes only the records of the namespace; the caller checks the fence in the
-- same transaction.
UPDATE redaction_targets
SET state = 'pending', done_at_ms = 0, next_try_at_ms = 0, reason = '', failures = 0, erased_count = 0,
    try_id = ''
WHERE redaction_targets.ref = sqlc.arg(ref)
  AND redaction_targets.redaction_id IN (
      SELECT r.id
      FROM redactions AS r
      JOIN namespaces AS n ON n.id = r.namespace_id
      WHERE n.name = sqlc.arg(namespace)
  );

-- name: UpdateRedactionKeyBlobs :execrows
-- The caller checks the fence in the same transaction. This lookup scopes the
-- write to the namespace of the fence as a second layer.
UPDATE redactions SET key_blobs = sqlc.arg(key_blobs)
WHERE redactions.id = sqlc.arg(id)
  AND redactions.namespace_id = (SELECT n.id FROM namespaces AS n WHERE n.name = sqlc.arg(namespace));

-- name: UpdateRedactionTarget :execrows
-- The caller checks the fence and the namespace of the record, and read the row,
-- in the same transaction.
UPDATE redaction_targets
SET state = sqlc.arg(state), done_at_ms = sqlc.arg(done_at_ms), attempts = sqlc.arg(attempts),
    last_try_at_ms = sqlc.arg(last_try_at_ms), next_try_at_ms = sqlc.arg(next_try_at_ms),
    reason = sqlc.arg(reason), failures = sqlc.arg(failures), erased_count = sqlc.arg(erased_count),
    try_id = sqlc.arg(try_id)
WHERE redaction_targets.redaction_id = sqlc.arg(redaction_id) AND redaction_targets.ref = sqlc.arg(ref);

-- name: DeleteStoppedTombstone :exec
-- Deletes the record of a unit that has no shred target: a restore stopped it,
-- and it removed nothing. The caller checks the fence and stores the record of
-- a real purge in the same transaction.
DELETE FROM tombstones
WHERE tombstones.namespace_id = (SELECT n.id FROM namespaces AS n WHERE n.name = sqlc.arg(namespace))
  AND tombstones.owner_kind = 'unit' AND tombstones.tool = sqlc.arg(tool)
  AND tombstones.unit_id = sqlc.arg(unit_id)
  AND NOT EXISTS (SELECT 1 FROM tombstone_targets AS t WHERE t.tombstone_id = tombstones.id);

-- name: GetTombstoneOfUnit :one
-- The record keeps the ID of its namespace, so the name is the current one.
SELECT t.id, n.name AS namespace, t.tool, t.unit_id, t.actor_subject, t.actor_token_id, t.actor_job_id,
       t.audit_hash, t.item_key_ids, t.prefixes, t.purged_at_ms
FROM tombstones AS t
JOIN namespaces AS n ON n.id = t.namespace_id
WHERE n.name = sqlc.arg(namespace) AND t.owner_kind = 'unit' AND t.tool = sqlc.arg(tool) AND t.unit_id = sqlc.arg(unit_id);

-- name: InsertTombstone :execrows
-- The caller checks the fence in the same transaction. A second record of the
-- same unit is not written: the caller reads the stored record.
INSERT INTO tombstones (
    id, namespace_id, namespace_name, owner_kind, tool, unit_id, actor_subject, actor_token_id, actor_job_id, audit_hash,
    item_key_ids, prefixes, purged_at_ms
)
SELECT sqlc.arg(id)::text, n.id, n.name, 'unit', sqlc.arg(tool)::text, sqlc.arg(unit_id)::text, sqlc.arg(actor_subject)::text,
       sqlc.arg(actor_token_id)::text, sqlc.arg(actor_job_id)::text, sqlc.arg(audit_hash)::text, sqlc.arg(item_key_ids)::text,
       sqlc.arg(prefixes)::text, sqlc.arg(purged_at_ms)::bigint
FROM namespaces AS n
WHERE n.name = sqlc.arg(namespace)
ON CONFLICT DO NOTHING;

-- name: InsertTombstoneTarget :exec
-- The caller checks the fence in the same transaction.
INSERT INTO tombstone_targets (tombstone_id, ordinal, kind, ref, state, done_at_ms, attempts, last_try_at_ms, last_error)
VALUES (sqlc.arg(tombstone_id), sqlc.arg(ordinal), sqlc.arg(kind), sqlc.arg(ref), 'pending', 0, 0, 0, '');

-- name: ListTombstoneTargets :many
SELECT t.ordinal, t.ref, t.state, t.done_at_ms, t.attempts, t.last_try_at_ms, t.last_error
FROM tombstone_targets AS t
WHERE t.tombstone_id = sqlc.arg(tombstone_id)
ORDER BY t.ordinal;

-- name: SetTransactionTimeout :one
-- The attempt deadline of an item key transaction, on the clock of the
-- database. The setting ends with the transaction. The value is milliseconds.
-- It never goes past the end of the hold of the namespace, and it is at most 20 seconds,
-- also when the clock of the database host goes back. The answer is the
-- value that it set, in milliseconds. PostgreSQL does not restart a running timer for a new value,
-- so the statement turns the timer off first.
SELECT (extract(epoch FROM set_config('transaction_timeout',
    left(set_config('transaction_timeout', '0', true), 0) || GREATEST(1, LEAST(
        sqlc.arg(timeout_ms)::bigint,
        20000,
        CASE WHEN starts_with(current_setting('opendustpan.hold_end', true),
            (extract(epoch FROM transaction_timestamp()) * 1000000)::bigint::text || ':')
        THEN split_part(current_setting('opendustpan.hold_end'), ':', 2)::bigint
            - (extract(epoch FROM clock_timestamp()) * 1000)::bigint
        END
    ))::text, true)::interval) * 1000)::bigint AS effective;

-- name: InsertJobPlan :exec
-- The caller checks the fence and the claim in the same transaction.
INSERT INTO job_plans (id, namespace_id, job_id, body, created_at_ms, expires_at_ms)
VALUES (
    sqlc.arg(id), (SELECT n.id FROM namespaces AS n WHERE n.name = sqlc.arg(namespace)), sqlc.arg(job_id),
    sqlc.arg(body), sqlc.arg(created_at_ms), sqlc.arg(expires_at_ms)
);

-- name: UpdateJobPlanBody :exec
-- The caller checks the fence and the claim in the same transaction.
UPDATE job_plans SET body = sqlc.arg(body), expires_at_ms = sqlc.arg(expires_at_ms)
WHERE job_plans.id = sqlc.arg(id) AND job_plans.namespace_id = (SELECT n.id FROM namespaces AS n WHERE n.name = sqlc.arg(namespace));

-- name: GetJobPlan :one
SELECT p.id, p.job_id, p.body, p.created_at_ms, p.expires_at_ms
FROM job_plans AS p
JOIN namespaces AS n ON n.id = p.namespace_id
WHERE n.name = sqlc.arg(namespace) AND p.id = sqlc.arg(id);

-- name: InsertJobLog :exec
-- The caller checks the fence and the claim in the same transaction.
INSERT INTO job_logs (id, namespace_id, job_id, phase, step, token, created_at_ms, expires_at_ms)
VALUES (
    sqlc.arg(id), (SELECT n.id FROM namespaces AS n WHERE n.name = sqlc.arg(namespace)), sqlc.arg(job_id),
    sqlc.arg(phase), sqlc.arg(step), sqlc.arg(token), sqlc.arg(created_at_ms), sqlc.arg(expires_at_ms)
);

-- name: SetJobLogExpiry :execrows
-- The caller checks the fence in the same transaction.
UPDATE job_logs SET expires_at_ms = sqlc.arg(expires_at_ms)
WHERE job_logs.id = sqlc.arg(id) AND job_logs.namespace_id = (SELECT n.id FROM namespaces AS n WHERE n.name = sqlc.arg(namespace));

-- name: GetJobLog :one
SELECT l.id, l.job_id, l.phase, l.step, l.token, l.created_at_ms, l.expires_at_ms
FROM job_logs AS l
JOIN namespaces AS n ON n.id = l.namespace_id
WHERE n.name = sqlc.arg(namespace) AND l.id = sqlc.arg(id);

-- name: ListExpiredJobLogs :many
-- The log versions of one namespace whose retention period ended, in the order
-- of the end and then of the ID, after the place of the caller.
SELECT l.id, l.expires_at_ms
FROM job_logs AS l
JOIN namespaces AS n ON n.id = l.namespace_id
WHERE n.name = sqlc.arg(namespace) AND l.expires_at_ms > 0 AND l.expires_at_ms <= sqlc.arg(now_ms)
  AND (l.expires_at_ms > sqlc.arg(after_ms)
      OR (l.expires_at_ms = sqlc.arg(after_ms) AND l.id > sqlc.arg(after_id)))
ORDER BY l.expires_at_ms, l.id
LIMIT sqlc.arg(row_limit)::bigint;

-- name: ListExpiredJobPlans :many
-- The plans of one namespace whose retention period ended and whose job ended,
-- in the order of the end of the period and then of the ID, after the place of
-- the caller.
SELECT p.id, p.expires_at_ms
FROM job_plans AS p
JOIN namespaces AS n ON n.id = p.namespace_id
JOIN jobs AS j ON j.id = p.job_id AND j.namespace_id = p.namespace_id
WHERE n.name = sqlc.arg(namespace) AND p.expires_at_ms > 0 AND p.expires_at_ms <= sqlc.arg(now_ms)
  AND (p.expires_at_ms > sqlc.arg(after_ms)
      OR (p.expires_at_ms = sqlc.arg(after_ms) AND p.id > sqlc.arg(after_id)))
  AND j.state IN ('succeeded', 'failed', 'canceled', 'rejected', 'expired', 'blocked')
ORDER BY p.expires_at_ms, p.id
LIMIT sqlc.arg(row_limit)::bigint;

-- name: InsertJobLogChunk :exec
-- The write transaction of the namespace serializes the reserves of a chunk,
-- so the caller reads the row before it inserts. A row that exists stays.
INSERT INTO job_log_chunks (log_id, seq, namespace_id, sha256, size, confirmed)
VALUES (
    sqlc.arg(log_id), sqlc.arg(seq), (SELECT n.id FROM namespaces AS n WHERE n.name = sqlc.arg(namespace)),
    sqlc.arg(sha256), sqlc.arg(size), 0
)
ON CONFLICT (log_id, seq) DO NOTHING;

-- name: GetJobLogChunk :one
SELECT c.sha256, c.size, c.confirmed, c.blob_key
FROM job_log_chunks AS c
JOIN namespaces AS n ON n.id = c.namespace_id
WHERE n.name = sqlc.arg(namespace) AND c.log_id = sqlc.arg(log_id) AND c.seq = sqlc.arg(seq);

-- name: ConfirmJobLogChunk :execrows
UPDATE job_log_chunks
SET confirmed = 1, stored_size = sqlc.arg(stored_size), stored_md5 = sqlc.arg(stored_md5),
    blob_key = sqlc.arg(blob_key)
WHERE job_log_chunks.log_id = sqlc.arg(log_id) AND job_log_chunks.seq = sqlc.arg(seq)
  AND job_log_chunks.namespace_id = (SELECT n.id FROM namespaces AS n WHERE n.name = sqlc.arg(namespace));

-- name: ListJobLogChunkKeys :many
-- The blob key of each confirmed chunk of one log version, in the order of the
-- chunk numbers.
SELECT c.seq, c.blob_key
FROM job_log_chunks AS c
JOIN namespaces AS n ON n.id = c.namespace_id
WHERE n.name = sqlc.arg(namespace) AND c.log_id = sqlc.arg(log_id) AND c.confirmed = 1
ORDER BY c.seq;

-- name: ListJobPlanIDs :many
-- The ID of each plan row of one job: a stored plan, a plan that a replan
-- or a later claim cleared and a reserved plan. The sweep of the artifact blobs keeps every
-- part of each of these plans.
SELECT p.id
FROM job_plans AS p
JOIN namespaces AS n ON n.id = p.namespace_id
WHERE n.name = sqlc.arg(namespace) AND p.job_id = sqlc.arg(job_id)
ORDER BY p.id;

-- name: ListJobChunkBlobKeys :many
-- The blob key of each confirmed chunk of each log version of one job. The
-- sweep of the artifact blobs keeps these blobs.
SELECT c.blob_key
FROM job_log_chunks AS c
JOIN job_logs AS l ON l.id = c.log_id AND l.namespace_id = c.namespace_id
JOIN namespaces AS n ON n.id = c.namespace_id
WHERE n.name = sqlc.arg(namespace) AND l.job_id = sqlc.arg(job_id) AND c.confirmed = 1
ORDER BY c.blob_key;

-- name: GetJobArtifactSweepCursor :one
-- The place of the walk of the job artifact sweep: the ID of the last job that
-- the walk of a run read. No row means that the next walk starts at the newest
-- job.
SELECT after_job_id FROM job_artifact_sweep_cursor WHERE id = 1;

-- name: SetJobArtifactSweepCursor :exec
-- Stores the place of the walk of the job artifact sweep in the one row.
INSERT INTO job_artifact_sweep_cursor (id, after_job_id, updated_at_ms)
VALUES (1, $1, $2)
ON CONFLICT (id) DO UPDATE
SET after_job_id = EXCLUDED.after_job_id, updated_at_ms = EXCLUDED.updated_at_ms;

-- name: InsertJobToken :exec
INSERT INTO job_tokens (
    digest, namespace_id, starter_id, job_id, unit_tool, unit_id, claim_operation,
    claim_token, expires_at_ms, created_at_ms
) VALUES (
    sqlc.arg(digest), (SELECT n.id FROM namespaces AS n WHERE n.name = sqlc.arg(namespace)),
    sqlc.arg(starter_id), sqlc.arg(job_id), sqlc.arg(unit_tool), sqlc.arg(unit_id),
    sqlc.arg(claim_operation), sqlc.arg(claim_token), sqlc.arg(expires_at_ms),
    sqlc.arg(created_at_ms)
);

-- name: GetJobToken :one
SELECT t.digest, n.name AS namespace, u.namespace AS unit_namespace, t.starter_id, t.job_id, t.unit_tool, t.unit_id,
       CAST(u.name AS TEXT) AS unit_name,
       t.claim_operation, t.claim_token, t.expires_at_ms, t.created_at_ms,
       o.state AS operation_state, o.claim_token AS operation_claim_token,
       o.claim_expires_at_ms AS operation_claim_expires_at_ms,
       j.id AS job_record_id, j.state AS job_state, j.state_changed_at_ms AS job_state_changed_at_ms,
       j.current_operation AS job_operation,
       j.unit_id AS job_unit_id, jn.name AS job_namespace, js.id AS job_starter_id,
       s.id AS starter_record_id, s.subject AS starter_subject, s.display_name AS starter_display_name,
       s.kind AS starter_kind, s.disabled_at_ms AS starter_disabled_at_ms
FROM job_tokens AS t
JOIN namespaces AS n ON n.id = t.namespace_id
-- Defense in depth: the service checks the unit ID too. Resolve only a live
-- unit row so that a restored token cannot reach a removed unit by name.
-- The lateral join gives each branch the unit ID and the tool of the token, so
-- each branch reads one row by its unit ID index and no branch scans a table.
JOIN LATERAL (
    SELECT s.id, s.namespace, s.project || '/' || s.name AS name
    FROM stacks AS s
    WHERE s.id = t.unit_id AND t.unit_tool = 'pulumi' AND s.deleted_at_ms IS NULL
    UNION ALL
    SELECT w.id, w.namespace, w.name
    FROM workspaces AS w
    WHERE w.id = t.unit_id AND t.unit_tool = 'opentofu' AND w.deleted_at_ms IS NULL
) AS u ON true
-- Defense in depth: the service checks the claim token of the operation too,
-- and the issue checks it at the issue. Match the claim token of the token row
-- here as well, so that the store alone gives no row for a token whose claim
-- another runner took over, also before the stored step deadline.
JOIN durable_operations AS o ON o.id = t.claim_operation AND o.claim_token = t.claim_token
JOIN jobs AS j ON j.id = t.job_id
JOIN namespaces AS jn ON jn.id = j.namespace_id
JOIN principals AS js ON js.id = (j.body::jsonb ->> 'startedByID') AND js.deleted_at_ms IS NULL
JOIN principals AS s ON s.id = t.starter_id AND s.deleted_at_ms IS NULL
WHERE t.digest = sqlc.arg(digest);

-- name: GetJobTokenUnitNamespace :one
-- The stable namespace ID of the live unit row that a job token names, by
-- tool and stable unit ID. The issue of a job token reads it to refuse a
-- token whose unit row is in another namespace.
SELECT n.id
FROM namespaces AS n
WHERE n.name = (
    SELECT s.namespace
    FROM stacks AS s
    WHERE s.id = sqlc.arg(unit_id) AND s.deleted_at_ms IS NULL AND sqlc.arg(unit_tool)::text = 'pulumi'
    UNION ALL
    SELECT w.namespace
    FROM workspaces AS w
    WHERE w.id = sqlc.arg(unit_id) AND w.deleted_at_ms IS NULL AND sqlc.arg(unit_tool)::text = 'opentofu'
);

-- name: InsertAuditSigningKey :exec
-- Records one public key that signs the audit checkpoints.
INSERT INTO audit_signing_keys (key_id, public_key, recorded_at_ms, recorded_by)
VALUES (sqlc.arg(key_id), sqlc.arg(public_key), sqlc.arg(recorded_at_ms), sqlc.arg(recorded_by));

-- name: ListAuditSigningKeys :many
-- Lists every recorded signing key, oldest first.
SELECT key_id, public_key, recorded_at_ms, recorded_by
FROM audit_signing_keys
ORDER BY recorded_at_ms, key_id;

-- name: DeleteAuditSigningKey :execrows
-- Deletes one recorded signing key. It deletes nothing when no row has the ID.
DELETE FROM audit_signing_keys
WHERE key_id = sqlc.arg(key_id);

-- name: InsertBootstrapTokenHashing :exec
-- Writes the salt and the cost of the token verifiers. It fails when a row exists.
INSERT INTO bootstrap_token_hashing (id, salt, memory_kib, iterations, parallelism)
VALUES (1, sqlc.arg(salt), sqlc.arg(memory_kib), sqlc.arg(iterations), sqlc.arg(parallelism));

-- name: GetBootstrapTokenHashing :one
-- Reads the salt and the cost of the token verifiers.
SELECT salt, memory_kib, iterations, parallelism
FROM bootstrap_token_hashing
WHERE id = 1;

-- name: InsertBootstrapToken :exec
-- Records one token of a position of the list of bootstrap admin tokens.
INSERT INTO bootstrap_tokens (id, position, verifier, recorded_at_ms, recorded_by)
VALUES (sqlc.arg(id), sqlc.arg(position), sqlc.arg(verifier), sqlc.arg(recorded_at_ms), sqlc.arg(recorded_by));

-- name: ListBootstrapTokens :many
-- Lists every recorded token by position, then oldest first.
SELECT id, position, verifier, recorded_at_ms, recorded_by
FROM bootstrap_tokens
ORDER BY position, recorded_at_ms, id;

-- name: DeleteBootstrapToken :execrows
-- Deletes one recorded token. It deletes nothing when no row has the ID.
DELETE FROM bootstrap_tokens
WHERE id = sqlc.arg(id);

-- name: UpsertInstanceVersion :exec
-- Writes the version row of one server process. A row with the same ID is
-- replaced, so a process that starts again with its ID keeps one row.
INSERT INTO instance_versions (id, binary_version, started_at_ms)
VALUES (sqlc.arg(id), sqlc.arg(binary_version), sqlc.arg(started_at_ms))
ON CONFLICT (id) DO UPDATE
SET binary_version = excluded.binary_version, started_at_ms = excluded.started_at_ms;

-- name: DeleteInstanceVersion :execrows
-- Deletes the version row of one server process. It deletes nothing when no
-- row has the ID.
DELETE FROM instance_versions
WHERE id = sqlc.arg(id);

-- name: ListInstanceVersions :many
-- Lists every version row, oldest start first.
SELECT id, binary_version, started_at_ms
FROM instance_versions
ORDER BY started_at_ms, id;

-- name: ListSettings :many
-- The database values of one scope, in key order.
SELECT key, value
FROM settings
WHERE scope_id = sqlc.arg(scope_id)
ORDER BY key;

-- name: ListSettingsWithState :many
-- The database values of one scope in key order, each with the revision and the
-- digest of the static layer of the scope. One statement, so the values and the
-- revision are of one moment. A scope with no value gives one row with no key.
SELECT s.key, s.value, st.revision, st.static_digest
FROM (SELECT 1 AS one) AS o
LEFT JOIN settings_state AS st ON st.scope_id = sqlc.arg(scope_id)
LEFT JOIN settings AS s ON s.scope_id = sqlc.arg(scope_id)
ORDER BY s.key;

-- name: GetSettingValue :one
-- The database value of one key of one scope. No row means no database value.
SELECT value
FROM settings
WHERE scope_id = $1 AND key = $2;

-- name: GetSettingsState :one
-- The revision and the digest of the static layer of one scope. No row means
-- a scope that never changed.
SELECT revision, static_digest
FROM settings_state
WHERE scope_id = sqlc.arg(scope_id);

-- name: UpsertSetting :exec
INSERT INTO settings (scope_id, key, value, updated_at_ms)
VALUES (sqlc.arg(scope_id), sqlc.arg(key), sqlc.arg(value), sqlc.arg(updated_at_ms))
ON CONFLICT (scope_id, key) DO UPDATE SET value = excluded.value, updated_at_ms = excluded.updated_at_ms;

-- name: DeleteSetting :exec
DELETE FROM settings WHERE scope_id = sqlc.arg(scope_id) AND key = sqlc.arg(key);

-- name: UpsertSettingsRevision :exec
-- Sets the revision of a scope and keeps its digest.
INSERT INTO settings_state (scope_id, revision, static_digest)
VALUES (sqlc.arg(scope_id), sqlc.arg(revision), '')
ON CONFLICT (scope_id) DO UPDATE SET revision = excluded.revision;

-- name: UpsertSettingsDigest :exec
-- Sets the digest of the static layer and the revision of the installation.
INSERT INTO settings_state (scope_id, revision, static_digest)
VALUES (sqlc.arg(scope_id), sqlc.arg(revision), sqlc.arg(static_digest))
ON CONFLICT (scope_id) DO UPDATE SET revision = excluded.revision, static_digest = excluded.static_digest;

-- name: GetUnitSettings :one
-- The namespace is part of the key: a row of the same unit ID in another
-- namespace reads as no row.
SELECT s.unit_id, n.name AS namespace, s.version, s.body, s.updated_at_ms, s.approved_connection,
    s.approved_repository
FROM unit_settings AS s
JOIN namespaces AS n ON n.id = s.namespace_id
WHERE n.name = sqlc.arg(namespace) AND s.unit_id = sqlc.arg(unit_id);

-- name: InsertUnitSettings :execrows
-- The caller checks the fence in the same transaction. A row that exists for
-- the unit is not written: the count is 0.
INSERT INTO unit_settings (unit_id, namespace_id, version, body, updated_at_ms, approved_connection, approved_repository)
VALUES (
    sqlc.arg(unit_id), (SELECT n.id FROM namespaces AS n WHERE n.name = sqlc.arg(namespace)), 1,
    sqlc.arg(body), sqlc.arg(updated_at_ms), sqlc.arg(approved_connection), sqlc.arg(approved_repository)
)
ON CONFLICT (unit_id) DO NOTHING;

-- name: UpdateUnitSettings :execrows
-- Replaces the row that the caller read: the version must be the one that the
-- caller read, and the namespace must match. It sets the version one above.
UPDATE unit_settings
SET body = sqlc.arg(body), version = sqlc.arg(expected)::bigint + 1, updated_at_ms = sqlc.arg(updated_at_ms),
    approved_connection = sqlc.arg(approved_connection), approved_repository = sqlc.arg(approved_repository)
WHERE unit_id = sqlc.arg(unit_id) AND version = sqlc.arg(expected)::bigint
  AND namespace_id = (SELECT n.id FROM namespaces AS n WHERE n.name = sqlc.arg(namespace));

-- name: DeleteUnitSettings :execrows
-- Deletes the row that the caller read, and no other row.
DELETE FROM unit_settings
WHERE unit_id = sqlc.arg(unit_id) AND version = sqlc.arg(expected)::bigint
  AND namespace_id = (SELECT n.id FROM namespaces AS n WHERE n.name = sqlc.arg(namespace));

-- name: DeleteUnitSettingsOfUnit :exec
-- Removes the settings of a purged unit, in the same transaction as the purge.
DELETE FROM unit_settings
WHERE unit_id = sqlc.arg(unit_id)
  AND namespace_id = (SELECT n.id FROM namespaces AS n WHERE n.name = sqlc.arg(namespace));

-- name: GetUnitDefaults :one
SELECT n.name AS namespace, d.pool, d.apply_timing, d.forbid_timing_override, d.version, d.updated_at_ms
FROM unit_defaults AS d
JOIN namespaces AS n ON n.id = d.namespace_id
WHERE n.name = sqlc.arg(namespace);

-- name: InsertUnitDefaults :execrows
-- The caller checks the fence in the same transaction. A row that exists is
-- not written: the count is 0.
INSERT INTO unit_defaults (namespace_id, pool, apply_timing, forbid_timing_override, version, updated_at_ms)
VALUES (
    (SELECT n.id FROM namespaces AS n WHERE n.name = sqlc.arg(namespace)), sqlc.arg(pool), sqlc.arg(apply_timing),
    sqlc.arg(forbid_timing_override), 1, sqlc.arg(updated_at_ms)
)
ON CONFLICT (namespace_id) DO NOTHING;

-- name: UpdateUnitDefaults :execrows
-- Replaces the row that the caller read: the version must be the one that the
-- caller read. It sets the version one above.
UPDATE unit_defaults
SET pool = sqlc.arg(pool), apply_timing = sqlc.arg(apply_timing),
    forbid_timing_override = sqlc.arg(forbid_timing_override),
    version = sqlc.arg(expected)::bigint + 1, updated_at_ms = sqlc.arg(updated_at_ms)
WHERE version = sqlc.arg(expected)::bigint
  AND namespace_id = (SELECT n.id FROM namespaces AS n WHERE n.name = sqlc.arg(namespace));

-- name: GetCollectionOfUnit :one
-- The stable ID and the name of the collection that holds the unit now. The
-- namespace is in the filter too, so a membership of another namespace is never read.
SELECT c.id, c.name
FROM collection_members AS m
JOIN collections AS c ON c.namespace = m.namespace AND c.name_key = m.collection_key
WHERE m.unit_id = sqlc.arg(unit_id) AND m.namespace = sqlc.arg(namespace);

-- name: GetCollectionDefaults :one
SELECT d.apply_timing, d.forbid_timing_override, d.version, d.updated_at_ms
FROM collection_defaults AS d
JOIN collections AS c ON c.id = d.collection_id
WHERE c.namespace = sqlc.arg(namespace) AND c.id = sqlc.arg(collection_id);

-- name: InsertCollectionDefaults :execrows
-- The caller checks the fence in the same transaction. A row that exists is
-- not written: the count is 0.
INSERT INTO collection_defaults (collection_id, apply_timing, forbid_timing_override, version, updated_at_ms)
VALUES (
    (SELECT c.id FROM collections AS c WHERE c.namespace = sqlc.arg(namespace) AND c.id = sqlc.arg(collection_id)),
    sqlc.arg(apply_timing), sqlc.arg(forbid_timing_override), 1, sqlc.arg(updated_at_ms)
)
ON CONFLICT (collection_id) DO NOTHING;

-- name: UpdateCollectionDefaults :execrows
-- Replaces the row that the caller read: the version must be the one that the
-- caller read. It sets the version one above.
UPDATE collection_defaults
SET apply_timing = sqlc.arg(apply_timing), forbid_timing_override = sqlc.arg(forbid_timing_override),
    version = sqlc.arg(expected)::bigint + 1, updated_at_ms = sqlc.arg(updated_at_ms)
WHERE version = sqlc.arg(expected)::bigint
  AND collection_id = (
    SELECT c.id FROM collections AS c WHERE c.namespace = sqlc.arg(namespace) AND c.id = sqlc.arg(collection_id)
  );

-- name: DeleteCollectionDefaults :many
-- Removes the defaults of a collection. The delete of the collection calls it in
-- the same transaction, and writes the removed values into its audit entry.
DELETE FROM collection_defaults
WHERE collection_id = sqlc.arg(collection_id)
RETURNING apply_timing, forbid_timing_override;

-- name: CheckUploadWorkspace :one
SELECT w.id FROM workspaces AS w
JOIN namespaces AS n ON n.name = w.namespace
WHERE n.name = sqlc.arg(namespace) AND n.id = sqlc.arg(namespace_id)
  AND w.id = sqlc.arg(workspace_id) AND w.deleted_at_ms IS NULL
FOR SHARE OF w;

-- name: GetUploadAttempt :one
SELECT * FROM plan_upload_attempts
WHERE attempt_id = sqlc.arg(attempt_id) AND namespace_id = sqlc.arg(namespace_id)
  AND workspace_id = sqlc.arg(workspace_id);

-- name: InsertUploadAttempt :execrows
INSERT INTO plan_upload_attempts (attempt_id, namespace_id, workspace_id, display_key, apply_key, created_at_ms)
VALUES (sqlc.arg(attempt_id), sqlc.arg(namespace_id), sqlc.arg(workspace_id),
        sqlc.arg(display_key), sqlc.arg(apply_key), sqlc.arg(created_at_ms))
ON CONFLICT DO NOTHING;

-- name: CreatePlacementRule :exec
-- The caller checks the fence in the same transaction and renumbers the list
-- after the insert.
INSERT INTO placement_rules (id, namespace, position, tool, project, stack, collection_id, created_by, created_at_ms)
VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9);

-- name: GetPlacementCollection :one
-- The collection ID must belong to the namespace of the rule.
SELECT id FROM collections WHERE namespace = $1 AND id = $2;

-- name: GetPlacementRule :one
SELECT r.id, r.namespace, r.position, r.tool, r.project, r.stack, r.collection_id, c.name AS collection_name, r.created_by, r.created_at_ms
FROM placement_rules AS r
JOIN collections AS c ON c.namespace = r.namespace AND c.id = r.collection_id
WHERE r.namespace = $1 AND r.id = $2;

-- name: ListPlacementRules :many
SELECT r.id, r.namespace, r.position, r.tool, r.project, r.stack, r.collection_id, c.name AS collection_name, r.created_by, r.created_at_ms
FROM placement_rules AS r
JOIN collections AS c ON c.namespace = r.namespace AND c.id = r.collection_id
WHERE r.namespace = $1
ORDER BY r.position, r.id;

-- name: ListPlacementRuleIDs :many
-- The IDs of the rules of a namespace in list order.
SELECT id
FROM placement_rules
WHERE namespace = $1
ORDER BY position, id;

-- name: UpdatePlacementRuleContent :execrows
UPDATE placement_rules
SET tool = $1, project = $2, stack = $3, collection_id = $4
WHERE namespace = $5 AND id = $6;

-- name: SetPlacementRulePosition :exec
UPDATE placement_rules
SET position = $1
WHERE namespace = $2 AND id = $3;

-- name: DeletePlacementRule :execrows
DELETE FROM placement_rules
WHERE namespace = $1 AND id = $2;

-- name: ListPlacementRulesOfCollection :many
-- The rules that name one collection, for the audit entry of its delete.
SELECT id, tool, project, stack
FROM placement_rules
WHERE namespace = $1 AND collection_id = $2
ORDER BY position, id;

-- name: DeletePlacementRulesOfCollection :exec
DELETE FROM placement_rules
WHERE namespace = $1 AND collection_id = $2;

-- name: CreateStoreCheck :execrows
INSERT INTO store_checks (id, target, state, requested_by, started_at_ms, ended_at_ms, error, report)
VALUES ($1, $2, 'running', $3, $4, NULL, '', '')
ON CONFLICT DO NOTHING;

-- name: GetStoreCheck :one
SELECT id, target, state, requested_by, started_at_ms, ended_at_ms, error, report
FROM store_checks
WHERE id = $1;

-- name: ListStoreChecks :many
SELECT id, target, state, requested_by, started_at_ms, ended_at_ms, error, report
FROM store_checks
ORDER BY started_at_ms DESC, id ASC;

-- name: FinishStoreCheck :execrows
UPDATE store_checks
SET state = $1, error = $2, report = $3, ended_at_ms = $4
WHERE id = $5 AND state = 'running';

-- name: CountStoreChecksEndedSince :one
-- The checks of one target that ended after the given time. A running check
-- has no end time and is not counted.
SELECT count(*)
FROM store_checks
WHERE target = $1 AND state <> 'running' AND ended_at_ms > $2;

-- name: FailEndedStoreChecks :execrows
-- Marks failed each running check whose operation ended failed or canceled
-- without a finish write. The error text is a fixed text of the caller: the
-- last error of the operation never reaches the row.
UPDATE store_checks AS c
SET state = 'failed',
    error = sqlc.arg('error')::text,
    ended_at_ms = sqlc.arg('ended_at_ms')
FROM durable_operations AS o
WHERE c.state = 'running'
  AND o.start_key = sqlc.arg('prefix')::text || c.id
  AND o.kind = sqlc.arg('kind')
  AND o.state IN ('failed', 'canceled');

-- name: InsertSelfServiceBlueprint :execrows
-- The caller checks the fence in the same transaction. A blueprint of the same
-- name in the namespace is not written.
INSERT INTO self_service_blueprints (namespace_id, name, draft_version, draft_json, draft_updated_at_ms)
VALUES (
    (SELECT n.id FROM namespaces AS n WHERE n.name = sqlc.arg(namespace)),
    sqlc.arg(name), 1, sqlc.arg(draft_json), sqlc.arg(draft_updated_at_ms)
)
ON CONFLICT (namespace_id, name) DO NOTHING;

-- name: UpdateSelfServiceBlueprintDraft :execrows
-- The draft changes only at the version that the caller read.
UPDATE self_service_blueprints
SET draft_version = draft_version + 1, draft_json = sqlc.arg(draft_json), draft_updated_at_ms = sqlc.arg(draft_updated_at_ms)
WHERE namespace_id = (SELECT n.id FROM namespaces AS n WHERE n.name = sqlc.arg(namespace))
  AND self_service_blueprints.name = sqlc.arg(name) AND draft_version = sqlc.arg(draft_version);

-- name: CountSelfServiceBlueprints :one
SELECT COUNT(*) FROM self_service_blueprints
WHERE namespace_id = (SELECT n.id FROM namespaces AS n WHERE n.name = sqlc.arg(namespace));

-- name: GetSelfServiceBlueprintDraft :one
SELECT b.draft_version, b.draft_json
FROM self_service_blueprints AS b
JOIN namespaces AS n ON n.id = b.namespace_id
WHERE n.name = sqlc.arg(namespace) AND b.name = sqlc.arg(name);

-- name: GetSelfServiceBlueprintVersionOfDraft :one
-- The number of the version that published a draft version. No row means the
-- draft version has no version.
SELECT v.number
FROM self_service_blueprint_versions AS v
JOIN namespaces AS n ON n.id = v.namespace_id
WHERE n.name = sqlc.arg(namespace) AND v.name = sqlc.arg(name) AND v.draft_version = sqlc.arg(draft_version);

-- name: LastSelfServiceBlueprintVersion :one
-- The last published number of a blueprint, 0 for none. The caller holds the
-- write lock of the namespace, so the next number is exact.
SELECT CAST(COALESCE(MAX(v.number), 0) AS BIGINT) AS number
FROM self_service_blueprint_versions AS v
JOIN namespaces AS n ON n.id = v.namespace_id
WHERE n.name = sqlc.arg(namespace) AND v.name = sqlc.arg(name);

-- name: InsertSelfServiceBlueprintVersion :exec
INSERT INTO self_service_blueprint_versions (
    namespace_id, name, number, draft_version, document_json, expr_version, published_by, published_at_ms, retired
)
VALUES (
    (SELECT n.id FROM namespaces AS n WHERE n.name = sqlc.arg(namespace)),
    sqlc.arg(name), sqlc.arg(number), sqlc.arg(draft_version), sqlc.arg(document_json), sqlc.arg(expr_version),
    sqlc.arg(published_by), sqlc.arg(published_at_ms), 0
);

-- name: GetSelfServiceBlueprintVersion :one
SELECT n.name AS namespace, v.name, v.number, v.draft_version, v.document_json, v.expr_version, v.published_by,
       v.published_at_ms, v.retired
FROM self_service_blueprint_versions AS v
JOIN namespaces AS n ON n.id = v.namespace_id
WHERE n.name = sqlc.arg(namespace) AND v.name = sqlc.arg(name) AND v.number = sqlc.arg(number);

-- name: ListSelfServiceBlueprintLatest :many
-- The newest published version of each blueprint of a namespace, by name.
SELECT n.name AS namespace, v.name, v.number, v.draft_version, v.document_json, v.expr_version, v.published_by,
       v.published_at_ms, v.retired
FROM self_service_blueprint_versions AS v
JOIN namespaces AS n ON n.id = v.namespace_id
WHERE n.name = sqlc.arg(namespace)
  AND v.number = (
      SELECT MAX(w.number) FROM self_service_blueprint_versions AS w
      WHERE w.namespace_id = v.namespace_id AND w.name = v.name
  )
ORDER BY v.name;

-- name: RetireSelfServiceBlueprintVersion :execrows
-- A retire of a retired version matches the row and changes nothing.
UPDATE self_service_blueprint_versions
SET retired = 1
WHERE namespace_id = (SELECT n.id FROM namespaces AS n WHERE n.name = sqlc.arg(namespace))
  AND self_service_blueprint_versions.name = sqlc.arg(name) AND number = sqlc.arg(number);

-- name: SetSelfServiceBlueprintExprVersion :execrows
UPDATE self_service_blueprint_versions
SET expr_version = sqlc.arg(expr_version)
WHERE namespace_id = (SELECT n.id FROM namespaces AS n WHERE n.name = sqlc.arg(namespace))
  AND self_service_blueprint_versions.name = sqlc.arg(name) AND number = sqlc.arg(number);

-- name: GetSelfServiceRequest :one
-- unit_current_name is the name of the unit in the inventory now, or empty when
-- the inventory has no such unit. The unit ID is the reference.
SELECT n.name AS namespace, r.id, r.blueprint, r.name, r.home_json, r.ensure, r.unit_name, r.unit_tool, r.unit_id,
       r.unit_revision, r.quota_scopes_json, r.last_revision, r.applied_revision, r.version, r.created_at_ms, r.updated_at_ms,
       CAST(COALESCE((
           SELECT MAX(i.name) FROM inventory AS i
           WHERE i.namespace = n.name AND i.tool = r.unit_tool AND i.unit_id = r.unit_id
       ), '') AS TEXT) AS unit_current_name
FROM self_service_requests AS r
JOIN namespaces AS n ON n.id = r.namespace_id
WHERE n.name = sqlc.arg(namespace) AND r.blueprint = sqlc.arg(blueprint) AND r.name = sqlc.arg(name);

-- name: GetSelfServiceRequestByID :one
-- The namespace is a condition, so an ID of another namespace finds no row.
SELECT n.name AS namespace, r.id, r.blueprint, r.name, r.home_json, r.ensure, r.unit_name, r.unit_tool, r.unit_id,
       r.unit_revision, r.quota_scopes_json, r.last_revision, r.applied_revision, r.version, r.created_at_ms, r.updated_at_ms,
       CAST(COALESCE((
           SELECT MAX(i.name) FROM inventory AS i
           WHERE i.namespace = n.name AND i.tool = r.unit_tool AND i.unit_id = r.unit_id
       ), '') AS TEXT) AS unit_current_name
FROM self_service_requests AS r
JOIN namespaces AS n ON n.id = r.namespace_id
WHERE n.name = sqlc.arg(namespace) AND r.id = sqlc.arg(id);

-- name: GetSelfServiceRequestOfUnit :one
SELECT n.name AS namespace, r.id, r.blueprint, r.name, r.home_json, r.ensure, r.unit_name, r.unit_tool, r.unit_id,
       r.unit_revision, r.quota_scopes_json, r.last_revision, r.applied_revision, r.version, r.created_at_ms, r.updated_at_ms,
       CAST(COALESCE((
           SELECT MAX(i.name) FROM inventory AS i
           WHERE i.namespace = n.name AND i.tool = r.unit_tool AND i.unit_id = r.unit_id
       ), '') AS TEXT) AS unit_current_name
FROM self_service_requests AS r
JOIN namespaces AS n ON n.id = r.namespace_id
WHERE n.name = sqlc.arg(namespace) AND r.unit_tool = sqlc.arg(unit_tool) AND r.unit_id = sqlc.arg(unit_id)
  AND r.unit_id <> '';

-- name: ListSelfServiceRequests :many
-- An empty argument selects every request. The states are the states of the
-- last revision.
SELECT n.name AS namespace, r.id, r.blueprint, r.name, r.home_json, r.ensure, r.unit_name, r.unit_tool, r.unit_id,
       r.unit_revision, r.quota_scopes_json, r.last_revision, r.applied_revision, r.version, r.created_at_ms, r.updated_at_ms,
       CAST(COALESCE((
           SELECT MAX(i.name) FROM inventory AS i
           WHERE i.namespace = n.name AND i.tool = r.unit_tool AND i.unit_id = r.unit_id
       ), '') AS TEXT) AS unit_current_name
FROM self_service_requests AS r
JOIN namespaces AS n ON n.id = r.namespace_id
WHERE (sqlc.arg(namespace)::text = '' OR n.name = sqlc.arg(namespace)::text)
  AND (sqlc.arg(blueprint)::text = '' OR r.blueprint = sqlc.arg(blueprint)::text)
  AND (sqlc.arg(unit_id)::text = '' OR r.unit_id = sqlc.arg(unit_id)::text)
  AND r.id COLLATE "C" > sqlc.arg(after_id)::text
  AND (cardinality(sqlc.arg(states)::text[]) = 0 OR EXISTS (
      SELECT 1 FROM self_service_revisions AS v
      WHERE v.request_id = r.id AND v.number = r.last_revision AND v.state = ANY(sqlc.arg(states)::text[])
  ))
ORDER BY r.id COLLATE "C"
LIMIT sqlc.arg(max_rows)::bigint;

-- name: CountSelfServiceRequests :one
SELECT COUNT(*) FROM self_service_requests AS r
JOIN namespaces AS n ON n.id = r.namespace_id
WHERE n.name = sqlc.arg(namespace);

-- name: CountSelfServiceRevisionsInFlight :one
-- The list of states is the predicate of the index self_service_revisions_in_flight.
SELECT COUNT(*) FROM self_service_revisions AS v
JOIN self_service_requests AS r ON r.id = v.request_id
JOIN namespaces AS n ON n.id = r.namespace_id
WHERE n.name = sqlc.arg(namespace)
  AND v.state IN ('accepted', 'queued', 'awaiting-approval', 'running', 'awaiting-merge', 'awaiting-state');

-- name: ListSelfServiceRevisionsInFlight :many
-- The revisions in flight of every namespace. The swap of a restore ends them.
-- The list of states is the predicate of the index self_service_revisions_in_flight.
SELECT n.name AS namespace, r.blueprint, r.name, v.number, r.version FROM self_service_revisions AS v
JOIN self_service_requests AS r ON r.id = v.request_id
JOIN namespaces AS n ON n.id = r.namespace_id
WHERE v.state IN ('accepted', 'queued', 'awaiting-approval', 'running', 'awaiting-merge', 'awaiting-state')
ORDER BY v.request_id, v.number;

-- name: InsertSelfServiceRequest :exec
-- The caller checks the fence in the same transaction.
INSERT INTO self_service_requests (
    id, namespace_id, blueprint, name, home_json, ensure, unit_name, unit_tool, unit_id, unit_revision, quota_scopes_json,
    last_revision, applied_revision, version, created_at_ms, updated_at_ms
)
VALUES (
    sqlc.arg(id), (SELECT n.id FROM namespaces AS n WHERE n.name = sqlc.arg(namespace)), sqlc.arg(blueprint),
    sqlc.arg(name), sqlc.arg(home_json), sqlc.arg(ensure), sqlc.arg(unit_name), sqlc.arg(unit_tool),
    sqlc.arg(unit_id), sqlc.arg(unit_revision), sqlc.arg(quota_scopes_json), sqlc.arg(last_revision),
    sqlc.arg(applied_revision), sqlc.arg(version), sqlc.arg(created_at_ms), sqlc.arg(updated_at_ms)
);

-- name: SelfServiceReservationUsed :one
-- A reservation ID is unique in its namespace.
SELECT EXISTS (
    SELECT 1 FROM self_service_revisions AS v
    JOIN self_service_requests AS r ON r.id = v.request_id
    JOIN namespaces AS n ON n.id = r.namespace_id
    WHERE n.name = sqlc.arg(namespace) AND v.reservation_id = sqlc.arg(reservation_id) AND v.reservation_id <> ''
);

-- name: SelfServiceUnitExists :one
SELECT EXISTS (
    SELECT 1 FROM inventory
    WHERE namespace = sqlc.arg(namespace) AND tool = sqlc.arg(tool) AND unit_id = sqlc.arg(unit_id)
);

-- name: SelfServiceVersionExists :one
SELECT EXISTS (
    SELECT 1 FROM self_service_blueprint_versions AS v
    JOIN namespaces AS n ON n.id = v.namespace_id
    WHERE n.name = sqlc.arg(namespace) AND v.name = sqlc.arg(name) AND v.number = sqlc.arg(number)
);

-- name: UpdateSelfServiceRequest :execrows
-- The request changes only in its namespace and at the version that the caller
-- read. The names and the home never change.
UPDATE self_service_requests
SET ensure = sqlc.arg(ensure), unit_tool = sqlc.arg(unit_tool), unit_id = sqlc.arg(unit_id),
    unit_revision = sqlc.arg(unit_revision), quota_scopes_json = sqlc.arg(quota_scopes_json),
    last_revision = sqlc.arg(last_revision),
    applied_revision = sqlc.arg(applied_revision), version = version + 1, updated_at_ms = sqlc.arg(updated_at_ms)
WHERE self_service_requests.id = sqlc.arg(id) AND version = sqlc.arg(read_version)
  AND namespace_id = (SELECT n.id FROM namespaces AS n WHERE n.name = sqlc.arg(namespace));

-- name: GetSelfServiceRevision :one
SELECT n.name AS namespace, r.blueprint, r.name, v.request_id, v.number, v.origin, v.state, v.operation,
       v.blueprint_version, v.git_commit, v.job_id, v.job_version, v.submitted_by, v.agent, v.reason,
       v.reservation_id, v.key_id, v.deadline_at_ms, v.document_json, v.record_json, v.created_at_ms, v.updated_at_ms
FROM self_service_revisions AS v
JOIN self_service_requests AS r ON r.id = v.request_id
JOIN namespaces AS n ON n.id = r.namespace_id
WHERE v.request_id = sqlc.arg(request_id) AND v.number = sqlc.arg(number);

-- name: InsertSelfServiceRevision :exec
INSERT INTO self_service_revisions (
    request_id, number, origin, state, operation, blueprint_version, git_commit, job_id, job_version, submitted_by,
    agent, reason, reservation_id, key_id, deadline_at_ms, document_json, record_json, created_at_ms, updated_at_ms
)
VALUES (
    sqlc.arg(request_id), sqlc.arg(number), sqlc.arg(origin), sqlc.arg(state), sqlc.arg(operation),
    sqlc.arg(blueprint_version), sqlc.arg(git_commit), sqlc.arg(job_id), sqlc.arg(job_version),
    sqlc.arg(submitted_by), sqlc.arg(agent), sqlc.arg(reason), sqlc.arg(reservation_id), sqlc.arg(key_id),
    sqlc.arg(deadline_at_ms), sqlc.arg(document_json), sqlc.arg(record_json), sqlc.arg(created_at_ms), sqlc.arg(updated_at_ms)
);

-- name: UpdateSelfServiceRevision :execrows
-- Only a revision in flight changes. A terminal revision is a record.
UPDATE self_service_revisions
SET state = sqlc.arg(state), job_id = sqlc.arg(job_id), job_version = sqlc.arg(job_version), reason = sqlc.arg(reason),
    deadline_at_ms = sqlc.arg(deadline_at_ms), record_json = sqlc.arg(record_json),
    updated_at_ms = sqlc.arg(updated_at_ms)
WHERE request_id = sqlc.arg(request_id) AND number = sqlc.arg(number)
  AND self_service_revisions.state IN ('accepted', 'queued', 'awaiting-approval', 'running', 'awaiting-merge', 'awaiting-state');

-- name: AddQuotaSettled :exec
-- Moves one unit of the key from reserved to settled, in the transaction of
-- the settle of its reservation.
INSERT INTO quota_keys (namespace_id, blueprint, kind, scope, settled_count)
VALUES (
    (SELECT n.id FROM namespaces AS n WHERE n.name = sqlc.arg(namespace)),
    sqlc.arg(blueprint), sqlc.arg(kind), sqlc.arg(scope), 1
)
ON CONFLICT (namespace_id, blueprint, kind, scope)
DO UPDATE SET settled_count = quota_keys.settled_count + 1;

-- name: CountQuotaRequests :one
-- The requests of the key in the window that ends at at_ms: after
-- at_ms - window_ms, and not after at_ms.
SELECT COUNT(*) FROM quota_requests
WHERE namespace_id = (SELECT n.id FROM namespaces AS n WHERE n.name = sqlc.arg(namespace))
  AND blueprint = sqlc.arg(blueprint) AND kind = sqlc.arg(kind) AND scope = sqlc.arg(scope)
  AND at_ms > sqlc.arg(after_ms) AND at_ms <= sqlc.arg(at_ms);

-- name: CountQuotaReserved :one
-- The open reservations of the key that end after at_ms.
SELECT COUNT(*) FROM quota_reservation_keys AS k
JOIN quota_reservations AS r ON r.namespace_id = k.namespace_id AND r.id = k.reservation_id
WHERE k.namespace_id = (SELECT n.id FROM namespaces AS n WHERE n.name = sqlc.arg(namespace))
  AND k.blueprint = sqlc.arg(blueprint) AND k.kind = sqlc.arg(kind) AND k.scope = sqlc.arg(scope)
  AND r.state = 'open' AND r.ends_at_ms > sqlc.arg(at_ms);

-- name: EnsureQuotaKey :exec
-- Makes the row of a key, so that the counter can lock it. The row holds no
-- unit yet.
INSERT INTO quota_keys (namespace_id, blueprint, kind, scope, settled_count)
VALUES (
    (SELECT n.id FROM namespaces AS n WHERE n.name = sqlc.arg(namespace)),
    sqlc.arg(blueprint), sqlc.arg(kind), sqlc.arg(scope), 0
)
ON CONFLICT (namespace_id, blueprint, kind, scope) DO NOTHING;

-- name: GetQuotaReservation :one
-- The state and the times of the reservation id of a namespace.
SELECT r.id, r.state, r.at_ms, r.ends_at_ms
FROM quota_reservations AS r
JOIN namespaces AS n ON n.id = r.namespace_id
WHERE n.name = sqlc.arg(namespace) AND r.id = sqlc.arg(id);

-- name: GetQuotaReservationForUpdate :one
-- The state and the times of the reservation id of a namespace, with the row
-- locked until the commit, so two ends of one reservation wait for each
-- other.
SELECT r.id, r.state, r.at_ms, r.ends_at_ms
FROM quota_reservations AS r
JOIN namespaces AS n ON n.id = r.namespace_id
WHERE n.name = sqlc.arg(namespace) AND r.id = sqlc.arg(id)
FOR UPDATE OF r;

-- name: GetQuotaSettled :one
-- The settled count of the key. No row means the counter does not know the key.
SELECT settled_count FROM quota_keys
WHERE namespace_id = (SELECT n.id FROM namespaces AS n WHERE n.name = sqlc.arg(namespace))
  AND blueprint = sqlc.arg(blueprint) AND kind = sqlc.arg(kind) AND scope = sqlc.arg(scope);

-- name: InsertQuotaRequest :exec
-- One request of the key, recorded at at_ms.
INSERT INTO quota_requests (id, namespace_id, blueprint, kind, scope, at_ms)
VALUES (
    sqlc.arg(id),
    (SELECT n.id FROM namespaces AS n WHERE n.name = sqlc.arg(namespace)),
    sqlc.arg(blueprint), sqlc.arg(kind), sqlc.arg(scope), sqlc.arg(at_ms)
);

-- name: InsertQuotaReservation :exec
-- One reservation of a namespace, open at at_ms.
INSERT INTO quota_reservations (namespace_id, id, state, at_ms, ends_at_ms)
VALUES (
    (SELECT n.id FROM namespaces AS n WHERE n.name = sqlc.arg(namespace)),
    sqlc.arg(id), sqlc.arg(state), sqlc.arg(at_ms), sqlc.arg(ends_at_ms)
);

-- name: InsertQuotaReservationKey :exec
-- One key that the reservation holds.
INSERT INTO quota_reservation_keys (namespace_id, reservation_id, blueprint, kind, scope)
VALUES (
    (SELECT n.id FROM namespaces AS n WHERE n.name = sqlc.arg(namespace)),
    sqlc.arg(reservation_id), sqlc.arg(blueprint), sqlc.arg(kind), sqlc.arg(scope)
);

-- name: ListQuotaReservationKeys :many
-- Every key of the reservation, by name.
SELECT blueprint, kind, scope
FROM quota_reservation_keys
WHERE namespace_id = (SELECT n.id FROM namespaces AS n WHERE n.name = sqlc.arg(namespace))
  AND reservation_id = sqlc.arg(reservation_id)
ORDER BY blueprint, kind, scope;

-- name: LockQuotaKey :one
-- Locks the row of the key until the commit, so the writes of one key wait
-- for each other and two writes never both pass a limit.
SELECT settled_count FROM quota_keys
WHERE namespace_id = (SELECT n.id FROM namespaces AS n WHERE n.name = sqlc.arg(namespace))
  AND blueprint = sqlc.arg(blueprint) AND kind = sqlc.arg(kind) AND scope = sqlc.arg(scope)
FOR UPDATE;

-- name: SetQuotaReservationEnd :execrows
-- Moves the end time of the open reservation id. A reservation that ended
-- matches no row.
UPDATE quota_reservations
SET ends_at_ms = sqlc.arg(ends_at_ms)
WHERE namespace_id = (SELECT n.id FROM namespaces AS n WHERE n.name = sqlc.arg(namespace))
  AND quota_reservations.id = sqlc.arg(id) AND state = 'open';

-- name: SetQuotaReservationState :execrows
-- Ends the open reservation id, settled or released. A reservation that ended
-- matches no row.
UPDATE quota_reservations
SET state = sqlc.arg(state)
WHERE namespace_id = (SELECT n.id FROM namespaces AS n WHERE n.name = sqlc.arg(namespace))
  AND quota_reservations.id = sqlc.arg(id) AND state = 'open';

-- name: SetQuotaSettled :exec
-- Writes the settled count of the key, as the reconcile of the inventory
-- counts it.
INSERT INTO quota_keys (namespace_id, blueprint, kind, scope, settled_count)
VALUES (
    (SELECT n.id FROM namespaces AS n WHERE n.name = sqlc.arg(namespace)),
    sqlc.arg(blueprint), sqlc.arg(kind), sqlc.arg(scope), sqlc.arg(settled_count)
)
ON CONFLICT (namespace_id, blueprint, kind, scope)
DO UPDATE SET settled_count = excluded.settled_count;

-- name: GetNamespaceByID :one
-- The namespace with the stable ID id.
SELECT name, primary_installation, failover_version, created_at_ms, allow_forced_writes, allow_unlocked_writes, id
FROM namespaces
WHERE id = sqlc.arg(id);

-- name: ListIssuerKeys :many
-- Every key of the issuer of a namespace, also the deleted keys, oldest first.
SELECT id, state, public_key, sealed, created_at_ms, activated_at_ms, retired_at_ms, deleted_at_ms
FROM issuer_keys
WHERE namespace_id = sqlc.arg(namespace_id)
ORDER BY created_at_ms, id;

-- name: InsertIssuerKey :exec
INSERT INTO issuer_keys (
    namespace_id, id, state, public_key, sealed, created_at_ms, activated_at_ms, retired_at_ms, deleted_at_ms
) VALUES (
    sqlc.arg(namespace_id), sqlc.arg(id), sqlc.arg(state), sqlc.arg(public_key), sqlc.arg(sealed),
    sqlc.arg(created_at_ms), sqlc.arg(activated_at_ms), sqlc.arg(retired_at_ms), sqlc.arg(deleted_at_ms)
);

-- name: UpdateIssuerKey :execrows
-- The new state, times and sealed key of one key. The caller checked the move.
UPDATE issuer_keys
SET state = sqlc.arg(state), sealed = sqlc.arg(sealed), activated_at_ms = sqlc.arg(activated_at_ms),
    retired_at_ms = sqlc.arg(retired_at_ms), deleted_at_ms = sqlc.arg(deleted_at_ms)
WHERE namespace_id = sqlc.arg(namespace_id) AND id = sqlc.arg(id) AND state = sqlc.arg(from_state);

-- name: GetIssuerSettings :one
SELECT issuer_url, subject_template, allow_block_subjects, include_actor_name, version, updated_at_ms, updated_by,
    copy_check
FROM issuer_settings
WHERE namespace_id = sqlc.arg(namespace_id);

-- name: UpsertIssuerSettings :execrows
-- Stores the settings at the version new_version when the stored version is
-- the one before it. A namespace with no row has version 0. It keeps the
-- stored copy check when the issuer URL stays, and clears it when the URL
-- changes: a check of one address says nothing about another.
INSERT INTO issuer_settings (
    namespace_id, issuer_url, subject_template, allow_block_subjects, include_actor_name, version, updated_at_ms,
    updated_by, copy_check
) VALUES (
    sqlc.arg(namespace_id), sqlc.arg(issuer_url), sqlc.arg(subject_template), sqlc.arg(allow_block_subjects),
    sqlc.arg(include_actor_name), sqlc.arg(new_version), sqlc.arg(updated_at_ms), sqlc.arg(updated_by), ''
)
ON CONFLICT (namespace_id) DO UPDATE SET
    issuer_url = excluded.issuer_url, subject_template = excluded.subject_template,
    allow_block_subjects = excluded.allow_block_subjects, include_actor_name = excluded.include_actor_name,
    version = excluded.version, updated_at_ms = excluded.updated_at_ms, updated_by = excluded.updated_by,
    copy_check = CASE WHEN issuer_settings.issuer_url = excluded.issuer_url THEN issuer_settings.copy_check ELSE '' END
WHERE issuer_settings.version = excluded.version - 1;

-- name: ListIssuerURLs :many
-- Every issuer URL that a namespace sets, ordered. The server compares them
-- with the issuer of a trust rule.
SELECT DISTINCT issuer_url FROM issuer_settings WHERE issuer_url <> '' ORDER BY issuer_url;

-- name: UpdateIssuerCopyCheck :execrows
-- Stores the last copy check when the issuer URL that it checked is the stored
-- one. It keeps the version, so a copy check never changes the entity tag of
-- the settings. No row, or another URL, writes nothing.
UPDATE issuer_settings SET copy_check = sqlc.arg(copy_check)
WHERE namespace_id = sqlc.arg(namespace_id) AND issuer_url = sqlc.arg(issuer_url);

-- name: DeleteServiceClassificationRule :execrows
DELETE FROM service_classification_rules WHERE id = @id AND revision = @revision;

-- name: GetServiceClassificationRule :one
SELECT id, glob, existing_principals, owner_id, created_by, created_at_ms, updated_at_ms, revision
FROM service_classification_rules WHERE id = @id;

-- name: InsertServiceClassificationRule :execrows
INSERT INTO service_classification_rules (id, glob, existing_principals, owner_id, created_by, created_at_ms, updated_at_ms, revision)
VALUES (@id, @glob, @existing_principals, @owner_id, @created_by, @created_at_ms, @updated_at_ms, @revision)
ON CONFLICT DO NOTHING;

-- name: ListServiceClassificationRules :many
SELECT id, glob, existing_principals, owner_id, created_by, created_at_ms, updated_at_ms, revision
FROM service_classification_rules ORDER BY created_at_ms, id COLLATE "C";

-- name: LockServiceClassification :execrows
-- Orders the rule writes and the sign-ins that make a principal or store
-- another username. The key holds the search path, as in LockServerAuditScope,
-- so the lock works with no rule too. The caller holds the lock of the server
-- audit scope first, in each path, so two paths never wait for each other. A
-- NULL key takes no lock and gives no row.
SELECT pg_advisory_xact_lock(k.key)
FROM (
    SELECT hashtextextended(NULLIF(current_setting('search_path'), '') || ':service classification', 0) AS key
) AS k
WHERE k.key IS NOT NULL;

-- name: UpdateServiceClassificationRule :execrows
-- The creator and the creation time never change.
UPDATE service_classification_rules SET glob = @glob, existing_principals = @existing_principals,
  owner_id = @owner_id, updated_at_ms = @updated_at_ms, revision = @revision
WHERE id = @id AND revision = @stored_revision;

-- name: InsertTrustRule :execrows
-- The caller checks the fence and the principal in the same transaction. A
-- rule with a taken ID, or with a name that the namespace has, is not written.
INSERT INTO trust_rules (
    id, namespace, name, issuer, audience, key_source, static_keys, conditions_json, principal_id,
    created_by, created_at_ms, revision, spiffe_id_pattern, bundle_id
)
VALUES (
    sqlc.arg(id), sqlc.arg(namespace), sqlc.arg(name), sqlc.arg(issuer), sqlc.arg(audience),
    sqlc.arg(key_source), sqlc.arg(static_keys), sqlc.arg(conditions_json), sqlc.arg(principal_id),
    sqlc.arg(created_by), sqlc.arg(created_at_ms), sqlc.arg(revision), sqlc.arg(spiffe_id_pattern),
    CAST(NULLIF(sqlc.arg(bundle_id), '') AS text)
)
ON CONFLICT DO NOTHING;

-- name: CountTrustRulesInNamespace :one
SELECT COUNT(*) FROM trust_rules WHERE namespace = sqlc.arg(namespace);

-- name: GetTrustRulePrincipal :one
-- Reads the principal of a new rule in the transaction of the create, so a
-- delete of the principal cannot pass between the check and the insert.
SELECT kind, (CASE WHEN principals.namespace_id IS NULL THEN '' ELSE (SELECT pn.name FROM namespaces pn WHERE pn.id = principals.namespace_id) END)::text AS namespace, COALESCE(deleted_at_ms, 0) AS deleted_at_ms
FROM principals
WHERE principals.id = sqlc.arg(id)
FOR SHARE;

-- name: GetTrustRule :one
-- The namespace is part of the key: a rule of another namespace reads as no
-- row.
SELECT id, namespace, name, issuer, audience, key_source, static_keys, conditions_json, principal_id,
    created_by, created_at_ms, revision, spiffe_id_pattern, CAST(COALESCE(bundle_id, '') AS text) AS bundle_id
FROM trust_rules
WHERE namespace = sqlc.arg(namespace) AND id = sqlc.arg(id);

-- name: ListTrustRulesNamingSpiffeID :many
-- The recheck of an mTLS exchange reads at most 2 rules: the rules of the
-- bundle that name the same SPIFFE ID. Two rows already refuse the exchange,
-- so the read stops at 2. No ORDER BY: no row order changes the answer.
SELECT id, CAST(COALESCE(bundle_id, '') AS text) AS bundle_id, spiffe_id_pattern
FROM trust_rules
WHERE namespace = sqlc.arg(namespace)
  AND bundle_id = CAST(sqlc.arg(bundle_id) AS text)
  AND spiffe_id_pattern = sqlc.arg(spiffe_id_pattern)
LIMIT 2;

-- name: ListTrustRulesOfNamespace :many
SELECT id, namespace, name, issuer, audience, key_source, static_keys, conditions_json, principal_id,
    created_by, created_at_ms, revision, spiffe_id_pattern, CAST(COALESCE(bundle_id, '') AS text) AS bundle_id
FROM trust_rules
WHERE namespace = sqlc.arg(namespace)
ORDER BY name COLLATE "C", id COLLATE "C";

-- name: DeleteTrustRule :execrows
DELETE FROM trust_rules WHERE namespace = sqlc.arg(namespace) AND id = sqlc.arg(id);

-- name: UpdateTrustRule :execrows
-- The caller reads the rule and checks the revision, the fence and the
-- principal in the same transaction. The revision in the WHERE clause is the
-- stored one, so a write that lost a race changes no row. The namespace, the
-- creator and the creation time never change.
UPDATE trust_rules SET
    name = sqlc.arg(name), issuer = sqlc.arg(issuer), audience = sqlc.arg(audience),
    key_source = sqlc.arg(key_source), static_keys = sqlc.arg(static_keys),
    conditions_json = sqlc.arg(conditions_json), principal_id = sqlc.arg(principal_id),
    revision = sqlc.arg(revision), spiffe_id_pattern = sqlc.arg(spiffe_id_pattern),
    bundle_id = CAST(NULLIF(sqlc.arg(bundle_id), '') AS text)
WHERE namespace = sqlc.arg(namespace) AND id = sqlc.arg(id) AND revision = sqlc.arg(stored_revision);

-- name: CountTrustRulesNamedInNamespace :one
-- Counts the rules of the namespace with a name, except one rule. An update
-- uses it to refuse a name that another rule has.
SELECT COUNT(*) FROM trust_rules
WHERE namespace = sqlc.arg(namespace) AND name = sqlc.arg(name) AND id <> sqlc.arg(except_id);

-- name: GetTrustBundleOfNamespace :one
-- The namespace is part of the key: a bundle of another namespace reads as no
-- row.
SELECT id, namespace, active_version, revision, created_at_ms
FROM trust_bundles
WHERE namespace = sqlc.arg(namespace);

-- name: ListTrustBundleVersions :many
SELECT version, pem, created_at_ms, overlap_ends_at_ms
FROM trust_bundle_versions
WHERE bundle_id = sqlc.arg(bundle_id)
ORDER BY version;

-- name: InsertTrustBundle :exec
-- The caller checks the fence and the PEM text in the same transaction. The
-- namespace holds one bundle: a second bundle of a namespace fails the unique key.
INSERT INTO trust_bundles (id, namespace, active_version, revision, created_at_ms)
VALUES (sqlc.arg(id), sqlc.arg(namespace), sqlc.arg(active_version), sqlc.arg(revision), sqlc.arg(created_at_ms));

-- name: InsertTrustBundleVersion :exec
INSERT INTO trust_bundle_versions (bundle_id, version, pem, created_at_ms, overlap_ends_at_ms)
VALUES (sqlc.arg(bundle_id), sqlc.arg(version), sqlc.arg(pem), sqlc.arg(created_at_ms), sqlc.arg(overlap_ends_at_ms));

-- name: UpdateTrustBundle :execrows
-- The revision in the WHERE clause is the stored one, so a write that lost a
-- race changes no row.
UPDATE trust_bundles SET active_version = sqlc.arg(active_version), revision = sqlc.arg(revision)
WHERE id = sqlc.arg(id) AND revision = sqlc.arg(stored_revision);

-- name: DeleteTrustBundleVersion :execrows
DELETE FROM trust_bundle_versions WHERE bundle_id = sqlc.arg(bundle_id) AND version = sqlc.arg(version);

-- name: GetExchangePrincipal :one
-- Reads the principal of a token exchange in its transaction, so a delete or
-- a disable of the principal cannot pass between the check and the insert of
-- the token.
SELECT kind, (CASE WHEN principals.namespace_id IS NULL THEN '' ELSE (SELECT pn.name FROM namespaces pn WHERE pn.id = principals.namespace_id) END)::text AS namespace, COALESCE(deleted_at_ms, 0) AS deleted_at_ms, COALESCE(disabled_at_ms, 0) AS disabled_at_ms
FROM principals
WHERE principals.id = sqlc.arg(id)
FOR SHARE;

-- name: GetLocalUserPrincipal :one
-- The kind, the break-glass flag and the subject of a principal that exists,
-- for the checks of a local user write. The row stays locked until the end of
-- the transaction, so two writes that change the credentials of one person
-- run one after the other.
SELECT kind, break_glass, subject FROM principals WHERE id = $1 AND deleted_at_ms IS NULL FOR UPDATE;

-- name: CreateLocalUser :execrows
INSERT INTO local_users (id, principal_id, user_name, password_hash, password_set_at_ms, change_required, demo, created_by, created_at_ms)
VALUES ($1, $2, $3, '', 0, false, false, $4, $5)
ON CONFLICT DO NOTHING;

-- name: CountLocalUserConflicts :one
-- The local users that hold the ID, the principal or the user name.
SELECT COUNT(*) FROM local_users
WHERE id = sqlc.arg('id') OR principal_id = sqlc.arg('principal_id') OR user_name = sqlc.arg('user_name');

-- name: GetLocalUserByName :one
-- The user, its hash and the session generation of its person, in one read:
-- a sign-in seals this generation, so a write that bumps the generation after
-- this read ends the session that the sign-in makes. A person with no row of
-- generation has the generation 1.
SELECT u.id, u.principal_id, u.user_name, u.password_hash, u.password_set_at_ms, u.change_required, u.demo,
  u.created_by, u.created_at_ms,
  CAST(COALESCE(g.generation, 1) AS bigint) AS session_generation
FROM local_users u LEFT JOIN principal_session_generations g ON g.principal_id = u.principal_id
WHERE u.user_name = $1;

-- name: GetLocalUserByPrincipal :one
SELECT id, principal_id, user_name, password_hash, password_set_at_ms, change_required, demo, created_by, created_at_ms
FROM local_users WHERE principal_id = $1;

-- name: GetLocalUser :one
SELECT id, principal_id, user_name, password_hash, password_set_at_ms, change_required, demo, created_by, created_at_ms
FROM local_users WHERE id = $1;

-- name: CountLocalUserName :one
-- The other local users that hold the user name.
SELECT COUNT(*) FROM local_users WHERE user_name = sqlc.arg('user_name') AND id <> sqlc.arg('id');

-- name: RenameLocalUser :execrows
UPDATE local_users SET user_name = $1 WHERE id = $2;

-- name: DeleteLocalUser :execrows
DELETE FROM local_users WHERE id = $1;

-- name: DeleteLocalUserResets :exec
DELETE FROM local_user_resets WHERE user_id = $1;

-- name: SetLocalUserPassword :execrows
UPDATE local_users
SET password_hash = sqlc.arg('password_hash'), password_set_at_ms = sqlc.arg('set_at_ms'),
  change_required = sqlc.arg('change_required')
WHERE id = sqlc.arg('id');

-- name: SetLocalUserChangeRequired :execrows
UPDATE local_users SET change_required = $1 WHERE id = $2 AND password_hash <> '';

-- name: RehashLocalUserPassword :execrows
-- Replaces the hash only while the stored hash is still the old one.
UPDATE local_users SET password_hash = sqlc.arg('new_hash')
WHERE id = sqlc.arg('id') AND password_hash = sqlc.arg('old_hash') AND password_hash <> '';

-- name: CreateDemoLocalUser :execrows
INSERT INTO local_users (id, principal_id, user_name, password_hash, password_set_at_ms, change_required, demo, created_by, created_at_ms)
VALUES ($1, $2, $3, '', 0, false, true, $4, $5)
ON CONFLICT DO NOTHING;

-- name: BumpSessionGeneration :execrows
-- Adds 1 to the session generation of a principal, so that each console
-- session of the principal ends. A principal with no row has the generation
-- 1, so the first bump writes 2.
INSERT INTO principal_session_generations (principal_id, generation)
VALUES ($1, 2)
ON CONFLICT (principal_id) DO UPDATE SET generation = principal_session_generations.generation + 1;

-- name: BumpSessionGenerationFrom :execrows
-- Adds 1 to the stored session generation of a principal only while it is
-- the expected one: a compare-and-swap. The update locks the row and checks
-- the condition again on its latest version, so two bumps from one
-- generation never both pass. A principal with no row writes no row here.
UPDATE principal_session_generations SET generation = generation + 1
WHERE principal_id = sqlc.arg('principal_id') AND generation = sqlc.arg('expected')::bigint;

-- name: InsertFirstSessionGeneration :execrows
-- Writes the generation 2 for a principal with no row, which has the
-- generation 1: the compare-and-swap from the generation 1. A row that
-- exists, or that a concurrent bump wrote first, writes nothing.
INSERT INTO principal_session_generations (principal_id, generation)
VALUES ($1, 2)
ON CONFLICT (principal_id) DO NOTHING;

-- name: GetSessionGeneration :one
-- The session generation of a principal that exists: 1 when it has no row.
SELECT CAST(COALESCE(g.generation, 1) AS bigint) AS generation
FROM principals p LEFT JOIN principal_session_generations g ON g.principal_id = p.id
WHERE p.id = $1 AND p.deleted_at_ms IS NULL;

-- name: RevokePrincipalAccessTokens :execrows
-- Ends every live access token of a principal.
UPDATE access_tokens SET revoked_at_ms = sqlc.arg('revoked_at_ms')::bigint
WHERE principal_id = sqlc.arg('principal_id') AND revoked_at_ms IS NULL;

-- name: CreateLocalUserReset :execrows
INSERT INTO local_user_resets (id, user_id, principal_id, digest, purpose, created_by, reason, revoke_access_tokens, created_at_ms, expires_at_ms)
VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10)
ON CONFLICT DO NOTHING;

-- name: GetLocalUserResetByDigest :one
SELECT id, user_id, principal_id, digest, purpose, created_by, reason, revoke_access_tokens, created_at_ms, expires_at_ms
FROM local_user_resets WHERE digest = $1;

-- name: DeleteLocalUserReset :execrows
DELETE FROM local_user_resets WHERE id = $1;

-- name: DeleteExpiredLocalUserReset :execrows
DELETE FROM local_user_resets WHERE digest = sqlc.arg('digest') AND expires_at_ms <= sqlc.arg('at_ms');

-- name: PruneLocalUserResets :execrows
DELETE FROM local_user_resets WHERE expires_at_ms <= $1;

-- name: CountLivePasskeys :one
-- The passkeys of a person that are not suspended, read under the lock of the
-- principal. A suspended passkey cannot sign in, so the rule of the last
-- credential counts only these.
SELECT COUNT(*) FROM passkeys WHERE principal_id = $1 AND suspended_at_ms = 0;

-- name: CountPasskeys :one
-- The passkeys of a person, read under the lock of the principal.
SELECT COUNT(*) FROM passkeys WHERE principal_id = $1;

-- name: CreatePasskey :execrows
INSERT INTO passkeys (id, principal_id, name, credential_id, public_key, transports, aaguid, sign_count,
                      backup_eligible, created_at_ms, last_used_at_ms, suspended_at_ms)
VALUES (sqlc.arg('id'), sqlc.arg('principal_id'), sqlc.arg('name'), sqlc.arg('credential_id'), sqlc.arg('public_key'),
        sqlc.arg('transports'), sqlc.arg('aaguid'), sqlc.arg('sign_count'), sqlc.arg('backup_eligible'),
        sqlc.arg('created_at_ms'), 0, 0)
ON CONFLICT DO NOTHING;

-- name: CreatePasskeyChallenge :execrows
INSERT INTO passkey_challenges (digest, kind, principal_id, pending_id, session_id, created_at_ms, expires_at_ms)
VALUES ($1, $2, $3, $4, $5, $6, $7)
ON CONFLICT DO NOTHING;

-- name: DeleteExpiredPasskeyChallenges :execrows
DELETE FROM passkey_challenges WHERE expires_at_ms <= $1;

-- name: DeletePasskey :execrows
DELETE FROM passkeys WHERE id = sqlc.arg('id') AND principal_id = sqlc.arg('principal_id');

-- name: GetPasskey :one
SELECT * FROM passkeys WHERE id = $1;

-- name: GetPasskeyByCredentialID :one
SELECT * FROM passkeys WHERE credential_id = $1;

-- name: ListPasskeys :many
SELECT * FROM passkeys WHERE principal_id = $1 ORDER BY created_at_ms, id COLLATE "C";

-- name: RecordPasskeyUse :execrows
-- The use of a passkey that is not suspended, when the new counter is above
-- the stored counter or both are 0. A use that changes no row is a
-- regression, a suspended passkey or no passkey. The update takes the lock of
-- the row, so of two uses with one counter, one passes.
UPDATE passkeys SET sign_count = sqlc.arg('sign_count'), last_used_at_ms = sqlc.arg('at_ms')
WHERE id = sqlc.arg('id') AND suspended_at_ms = 0
  AND (sign_count < sqlc.arg('sign_count') OR (sign_count = 0 AND sqlc.arg('sign_count')::bigint = 0));

-- name: SuspendPasskey :execrows
UPDATE passkeys SET suspended_at_ms = sqlc.arg('at_ms') WHERE id = sqlc.arg('id') AND suspended_at_ms = 0;

-- name: TakePasskeyChallenge :one
-- The delete of a challenge returns it, so that a challenge works once,
-- also after its expiry: the caller checks the expiry.
DELETE FROM passkey_challenges WHERE digest = $1 RETURNING *;

-- name: AcceptTOTPSignInStep :execrows
-- The sign-in accept of a time step on an active factor that is not disabled
-- and whose sign-in lock does not hold at the given time: the step must be
-- higher than the stored step. It changes no step-up counter. A row count of
-- 0 is a step that is not higher, a disabled factor, a factor that is not
-- active or a held sign-in lock.
UPDATE mfa_totp_factors SET last_step = sqlc.arg('step'), sign_in_failures = 0
WHERE id = sqlc.arg('id') AND pending = FALSE AND disabled = FALSE
  AND sign_in_locked_until_ms <= sqlc.arg('at_ms') AND last_step < sqlc.arg('step');

-- name: AcceptTOTPStep :execrows
-- The step-up accept of a time step on an active factor that the step-up
-- failures did not disable: the step must be higher than the stored step. It
-- sets the step-up failures to 0 and ends the lock. A row count of 0 is a
-- step that is not higher, a disabled factor or a factor that is not active.
UPDATE mfa_totp_factors SET last_step = sqlc.arg('step'), failures = 0, locked_until_ms = 0
WHERE id = sqlc.arg('id') AND pending = FALSE AND disabled = FALSE AND last_step < sqlc.arg('step');

-- name: ActivateTOTPFactor :execrows
-- Makes the pending factor active, with the step of its first code. A row count of 0 is no pending factor with
-- that ID for that person.
UPDATE mfa_totp_factors SET pending = FALSE, pending_until_ms = 0, last_step = sqlc.arg('step')
WHERE id = sqlc.arg('id') AND person_id = sqlc.arg('person_id') AND pending = TRUE;

-- name: ConsumeTOTPAttempt :execrows
-- Consumes a reservation once. A row count of 0 is a reservation that a
-- concurrent call consumed first.
UPDATE mfa_totp_attempts SET consumed_at_ms = sqlc.arg('at_ms')
WHERE id = sqlc.arg('id') AND consumed_at_ms IS NULL;

-- name: CountMFARecoveryCodes :one
-- The recovery codes of a person that are not used.
SELECT COUNT(*) FROM mfa_recovery_codes WHERE person_id = $1;

-- name: CreateMFAEnrollmentCode :execrows
-- A row count of 0 is an ID, a person or a digest that exists.
INSERT INTO mfa_enrollment_codes (id, person_id, digest, created_by, reason, created_at_ms, expires_at_ms)
VALUES ($1, $2, $3, $4, $5, $6, $7)
ON CONFLICT DO NOTHING;

-- name: CreateMFAPendingSignIn :execrows
-- A row count of 0 is a digest or an ID that exists.
INSERT INTO mfa_pending_sign_ins (digest, id, person_id, method, source_ip, user_agent, failures, enrolls_only,
                                  created_at_ms, first_at_ms, expires_at_ms)
VALUES (sqlc.arg('digest'), sqlc.arg('id'), sqlc.arg('person_id'), sqlc.arg('method'), sqlc.arg('source_ip'),
        sqlc.arg('user_agent'), 0, sqlc.arg('enrolls_only'), sqlc.arg('created_at_ms'), sqlc.arg('first_at_ms'),
        sqlc.arg('expires_at_ms'))
ON CONFLICT DO NOTHING;

-- name: CreateMFARecoveryCode :execrows
-- A row count of 0 is a digest that exists for the person.
INSERT INTO mfa_recovery_codes (person_id, digest) VALUES ($1, $2)
ON CONFLICT DO NOTHING;

-- name: UseMFAEnrollmentCode :execrows
-- A used code is deleted. A row count of 0 is a code that does not exist or
-- that expired.
DELETE FROM mfa_enrollment_codes
WHERE person_id = sqlc.arg('person_id') AND digest = sqlc.arg('digest') AND expires_at_ms > sqlc.arg('at_ms');

-- name: CreateTOTPAttempt :exec
-- The reservation of a TOTP attempt, made by the count of the failure.
INSERT INTO mfa_totp_attempts (id, person_id, totp_id, count, at_ms, expires_at_ms, consumed_at_ms)
VALUES ($1, $2, $3, $4, $5, $6, NULL);

-- name: CreateTOTPFactor :exec
-- The factor of a person, pending or active.
INSERT INTO mfa_totp_factors (id, person_id, sealed, pending, pending_until_ms, last_step, failures,
                              locked_until_ms, disabled, sign_in_failures, sign_in_locked_until_ms)
VALUES (sqlc.arg('id'), sqlc.arg('person_id'), sqlc.arg('sealed'), sqlc.arg('pending'), sqlc.arg('pending_until_ms'),
        sqlc.arg('last_step'), sqlc.arg('failures'), sqlc.arg('locked_until_ms'), sqlc.arg('disabled'), 0, 0);

-- name: DeleteActiveTOTPFactor :execrows
-- The reservations of the factor end with it.
DELETE FROM mfa_totp_factors WHERE person_id = $1 AND pending = FALSE;

-- name: DeleteExpiredMFAPendingSignIns :execrows
-- Prunes the rows that expired at or before the given time.
DELETE FROM mfa_pending_sign_ins WHERE expires_at_ms <= $1;

-- name: DeleteMFAEnrollmentCode :execrows
-- A revoked, replaced or expired code. A row count of 0 is a code that does
-- not exist.
DELETE FROM mfa_enrollment_codes WHERE person_id = sqlc.arg('person_id') AND id = sqlc.arg('id');

-- name: DeleteMFAPendingSignIn :execrows
-- A row count of 0 is a digest that does not exist.
DELETE FROM mfa_pending_sign_ins WHERE digest = $1;

-- name: DeleteMFARecoveryCode :execrows
-- A used code is deleted. A row count of 0 is a code that does not exist.
DELETE FROM mfa_recovery_codes WHERE person_id = sqlc.arg('person_id') AND digest = sqlc.arg('digest');

-- name: DeleteMFARecoveryCodes :exec
-- All the recovery codes of a person.
DELETE FROM mfa_recovery_codes WHERE person_id = $1;

-- name: DeletePendingTOTPFactor :execrows
-- The pending factor of a person.
DELETE FROM mfa_totp_factors WHERE person_id = $1 AND pending = TRUE;

-- name: DeleteTOTPFactor :execrows
-- The remove of one active factor. The reservations of the factor end with it.
DELETE FROM mfa_totp_factors WHERE person_id = $1 AND id = $2 AND pending = FALSE;

-- name: DisableTOTPFactor :execrows
-- The disable after the upper limit of step-up failures.
UPDATE mfa_totp_factors SET disabled = TRUE WHERE id = $1 AND pending = FALSE;

-- name: FailMFAPendingSignIn :one
-- Counts one wrong code on a pending sign-in that has less than the maximum
-- failures. No row is a digest that does not exist or a row at the maximum.
UPDATE mfa_pending_sign_ins SET failures = failures + 1
WHERE digest = sqlc.arg('digest') AND failures < sqlc.arg('max_failures')
RETURNING failures;

-- name: FailTOTPSignIn :one
-- Counts one failed sign-in check on an active factor that the sign-in lock
-- does not hold at the given time. It changes no step-up counter. No row is
-- no active factor or a held lock.
UPDATE mfa_totp_factors SET sign_in_failures = sign_in_failures + 1
WHERE id = sqlc.arg('id') AND pending = FALSE AND sign_in_locked_until_ms <= sqlc.arg('at_ms')
RETURNING sign_in_failures;

-- name: GetActiveTOTPFactor :one
-- The active factor of a person.
SELECT * FROM mfa_totp_factors WHERE person_id = $1 AND pending = FALSE;

-- name: GetMFAEnrollmentCode :one
SELECT id, person_id, created_by, reason, created_at_ms, expires_at_ms
FROM mfa_enrollment_codes WHERE person_id = $1;

-- name: ListExpiredMFAEnrollmentCodes :many
-- The codes that expired, the oldest first, for one batch of the prune.
SELECT id, person_id, created_by, reason, created_at_ms, expires_at_ms
FROM mfa_enrollment_codes WHERE expires_at_ms <= sqlc.arg('at_ms')
ORDER BY expires_at_ms, id LIMIT sqlc.arg('batch')
FOR UPDATE;

-- name: GetMFAPendingSignIn :one
-- The row of a digest, also after its expiry: the caller checks the expiry.
SELECT * FROM mfa_pending_sign_ins WHERE digest = $1;

-- name: GetPendingTOTPFactor :one
-- The pending factor of a person.
SELECT * FROM mfa_totp_factors WHERE person_id = $1 AND pending = TRUE;

-- name: GetTOTPAttempt :one
-- The reservation with the ID id.
SELECT * FROM mfa_totp_attempts WHERE id = $1;

-- name: GetTOTPFactor :one
-- The factor with the ID id, pending or active.
SELECT * FROM mfa_totp_factors WHERE id = $1;

-- name: LockTOTPFactor :execrows
-- Sets the step-up lock of an active factor.
UPDATE mfa_totp_factors SET locked_until_ms = sqlc.arg('until_ms') WHERE id = sqlc.arg('id') AND pending = FALSE;

-- name: LockTOTPSignIn :execrows
-- Sets the sign-in lock of an active factor.
UPDATE mfa_totp_factors SET sign_in_locked_until_ms = sqlc.arg('until_ms') WHERE id = sqlc.arg('id') AND pending = FALSE;

-- name: ReserveTOTPAttempt :one
-- Counts one step-up failure on an active factor that is not disabled and
-- not locked at the given time. No row is no active factor, a disable or a
-- held lock: the caller reads the factor to tell which.
UPDATE mfa_totp_factors SET failures = failures + 1
WHERE person_id = sqlc.arg('person_id') AND pending = FALSE AND disabled = FALSE AND locked_until_ms <= sqlc.arg('at_ms')
RETURNING *;

-- name: CountNameLocks :one
SELECT COUNT(*) FROM name_locks;

-- name: EnsureNameLock :exec
-- Makes the count of a name and a sub-key in a scope when it does not exist,
-- so the locked read that follows finds a row.
INSERT INTO name_locks (scope, name, sub) VALUES ($1, $2, $3) ON CONFLICT DO NOTHING;

-- name: GetNameLockForUpdate :one
-- Locks the row until the end of the transaction, so concurrent failures of
-- one name count one after the other.
SELECT sub, failures, locked_until_ms, level, last_failure_ms, last_lock_end_ms, reset_after_ms
FROM name_locks WHERE scope = $1 AND name = $2 AND sub = $3 FOR UPDATE;

-- name: SetNameLock :exec
UPDATE name_locks SET failures = sqlc.arg('failures'), locked_until_ms = sqlc.arg('locked_until_ms'),
  level = sqlc.arg('level'), last_failure_ms = sqlc.arg('last_failure_ms'),
  last_lock_end_ms = sqlc.arg('last_lock_end_ms'), reset_after_ms = sqlc.arg('reset_after_ms')
WHERE scope = sqlc.arg('scope') AND name = sqlc.arg('name') AND sub = sqlc.arg('sub');

-- name: ClearNameLockSub :exec
-- Sets the count to 0 and ends the lock. The level stays.
UPDATE name_locks SET failures = 0, locked_until_ms = 0 WHERE scope = $1 AND name = $2 AND sub = $3;

-- name: ClearNameLocks :execrows
-- Sets the count of each sub-key of a name to 0 and ends each lock.
UPDATE name_locks SET failures = 0, locked_until_ms = 0 WHERE scope = $1 AND name = $2;

-- name: ListNameLocks :many
SELECT sub, failures, locked_until_ms, level, last_failure_ms, last_lock_end_ms, reset_after_ms
FROM name_locks WHERE scope = $1 AND name = $2 ORDER BY sub;

-- name: PruneEndedNameLocks :many
-- Deletes at most max_rows counts whose last failure is at or before
-- before_ms, whose lock ended at now_ms and that no attempt saw (their
-- locked_until_ms is not 0), and whose level is 0 or past its reset time. The
-- select skips a row that a failure locks now, and the delete checks the
-- conditions again on the row that it deletes. It returns the scope and the
-- end of the lock of each deleted count.
DELETE FROM name_locks
WHERE (scope, name, sub) IN (
    SELECT p.scope, p.name, p.sub FROM name_locks p
    WHERE p.last_failure_ms <= sqlc.arg('before_ms')::bigint AND p.locked_until_ms <> 0
      AND p.locked_until_ms <= sqlc.arg('now_ms')::bigint
      AND (p.level = 0 OR p.last_lock_end_ms + p.reset_after_ms <= sqlc.arg('now_ms')::bigint)
    LIMIT sqlc.arg('max_rows')::bigint
    FOR UPDATE SKIP LOCKED
)
  AND last_failure_ms <= sqlc.arg('before_ms')::bigint AND locked_until_ms <> 0
  AND locked_until_ms <= sqlc.arg('now_ms')::bigint
  AND (level = 0 OR last_lock_end_ms + reset_after_ms <= sqlc.arg('now_ms')::bigint)
RETURNING scope, locked_until_ms;

-- name: PruneNameLocks :execrows
-- Deletes at most max_rows counts with no lock (locked_until_ms is 0) whose
-- last failure is at or before before_ms and whose level is 0 or past its
-- reset time. A count whose lock ended and that no attempt saw goes through
-- PruneEndedNameLocks, so the end of its lock has an entry. The select skips
-- a row that a failure locks now, and the delete checks the conditions again
-- on the row that it deletes.
DELETE FROM name_locks
WHERE (scope, name, sub) IN (
    SELECT p.scope, p.name, p.sub FROM name_locks p
    WHERE p.last_failure_ms <= sqlc.arg('before_ms')::bigint AND p.locked_until_ms = 0
      AND (p.level = 0 OR p.last_lock_end_ms + p.reset_after_ms <= sqlc.arg('now_ms')::bigint)
    LIMIT sqlc.arg('max_rows')::bigint
    FOR UPDATE SKIP LOCKED
)
  AND last_failure_ms <= sqlc.arg('before_ms')::bigint AND locked_until_ms = 0
  AND (level = 0 OR last_lock_end_ms + reset_after_ms <= sqlc.arg('now_ms')::bigint);

-- name: InsertNameLockKey :exec
INSERT INTO name_lock_key (id, key) VALUES (1, $1) ON CONFLICT DO NOTHING;

-- name: GetNameLockKey :one
SELECT key FROM name_lock_key WHERE id = 1;

-- name: GetPrincipalState :one
-- The state of a principal that each request with an access cookie reads:
-- the owner, its activity by the account rule of the inactivity disable, the
-- policies, and the session generation, from one read. A principal with no
-- row of principal_session_generations has the generation 1.
-- The live check is num_nulls(p.deleted_at_ms) = 1, as in GetSessionByDigest.
SELECT p.id, p.subject, p.display_name, p.kind AS principal_kind,
  p.disabled_at_ms AS principal_disabled_at_ms, p.break_glass AS principal_break_glass,
  GREATEST(p.created_at_ms, p.last_active_at_ms, COALESCE(p.last_sign_in_at_ms, 0), COALESCE((
    SELECT MAX(GREATEST(o.created_at_ms, COALESCE(o.last_used_at_ms, 0))) FROM access_tokens o WHERE o.principal_id = p.id
  ), 0), COALESCE((
    SELECT MAX(x.last_seen_at_ms) FROM sessions x WHERE x.principal_id = p.id
  ), 0))::bigint AS principal_active_at_ms,
  sp.idle_ms AS policy_idle_ms, sp.max_length_ms AS policy_max_length_ms, sp.updated_at_ms AS policy_updated_at_ms,
  sp.token_freshness_ms AS policy_token_freshness_ms,
  ap.inactivity_ms AS accounts_inactivity_ms, ap.disable_accounts AS accounts_disable,
  COALESCE(g.generation, 1)::bigint AS principal_generation
FROM principals p
LEFT JOIN principal_session_generations g ON g.principal_id = p.id
CROSS JOIN session_policy sp
CROSS JOIN access_token_policy ap
WHERE p.id = $1 AND num_nulls(p.deleted_at_ms) = 1 AND sp.id = 1 AND ap.id = 1;

-- Sweep targets and sweeps. A target names a runner pool of its namespace and
-- the account scopes that a sweep reads. A sweep is one run of a target, or one
-- state check of the namespace, and it keeps the name of a target that a person
-- deleted. A row holds the namespace ID, and the reads join the name of the
-- namespace, because a caller names a namespace by its name.

-- name: CancelUnmanagedScansOfTarget :execrows
-- Cancels the sweeps of the target with the stable ID target_id that a cancel
-- event allows: a sweep in the match keeps its status. The caller appends one
-- audit entry for the delete.
UPDATE unmanaged_scans SET status = 'canceled', ended_at_ms = sqlc.arg(ended_at_ms)
WHERE namespace_id = sqlc.arg(namespace_id) AND target_id = sqlc.arg(target_id)
  AND status IN ('queued', 'dispatched', 'running');

-- name: CountOpenUnmanagedScansOfTarget :one
-- The sweeps of the target with the stable ID target_id that did not end. A
-- start of a sweep refuses while one exists.
SELECT COUNT(*) FROM unmanaged_scans
WHERE namespace_id = sqlc.arg(namespace_id) AND target_id = sqlc.arg(target_id) AND kind = sqlc.arg(kind)
  AND status NOT IN ('succeeded', 'failed', 'canceled', 'expired');

-- name: CountUnmanagedTargets :one
-- The targets of a namespace, for the limit of MaxTargets.
SELECT COUNT(*) FROM unmanaged_targets WHERE namespace_id = sqlc.arg(namespace_id);

-- name: CountUnmanagedTargetsOfPool :one
-- The targets that name a runner pool. A delete of the pool refuses while one
-- exists.
SELECT COUNT(*) FROM unmanaged_targets WHERE pool_id = sqlc.arg(pool_id);

-- name: DeleteUnmanagedTarget :one
-- It returns the stable ID of the deleted target, and no row when the target is
-- not there.
DELETE FROM unmanaged_targets WHERE namespace_id = sqlc.arg(namespace_id) AND name = sqlc.arg(name)
RETURNING id;

-- name: GetUnmanagedScan :one
SELECT s.id, n.name AS namespace, s.seq, s.target, s.target_id, s.kind, s.status, s.started_by, s.reason, s.scopes_json,
       s.counts_json, s.report_key, s.created_at_ms, s.ended_at_ms
FROM unmanaged_scans AS s
JOIN namespaces AS n ON n.id = s.namespace_id
WHERE n.name = sqlc.arg(namespace) AND s.id = sqlc.arg(id);

-- name: GetUnmanagedTarget :one
-- The pool of a target and its purpose, for a write of the target and for the
-- kind of the durable operation of a sweep. A target whose pool belongs to
-- another namespace gives no row.
SELECT t.id, t.pool_id, p.purpose, p.namespace_id AS pool_namespace_id
FROM unmanaged_targets AS t
JOIN runner_pools AS p ON p.id = t.pool_id
WHERE t.namespace_id = sqlc.arg(namespace_id) AND t.name = sqlc.arg(name)
  AND p.namespace_id = t.namespace_id;

-- name: InsertUnmanagedScan :exec
INSERT INTO unmanaged_scans (
    id, namespace_id, seq, target, target_id, kind, status, started_by, reason, scopes_json, counts_json, report_key,
    created_at_ms, ended_at_ms
) VALUES (
    sqlc.arg(id), sqlc.arg(namespace_id), sqlc.arg(seq), sqlc.arg(target), sqlc.arg(target_id), sqlc.arg(kind), sqlc.arg(status),
    sqlc.arg(started_by), sqlc.arg(reason), sqlc.arg(scopes_json), sqlc.arg(counts_json), sqlc.arg(report_key),
    sqlc.arg(created_at_ms), sqlc.arg(ended_at_ms)
);

-- name: InsertUnmanagedTarget :execrows
-- The caller checks the fence in the same transaction. A target of the same
-- name in the namespace is not written.
INSERT INTO unmanaged_targets (
    id, namespace_id, name, pool_id, scopes_json, command_json, every_ms, timeout_ms, enabled
) VALUES (
    sqlc.arg(id), sqlc.arg(namespace_id), sqlc.arg(name), sqlc.arg(pool_id), sqlc.arg(scopes_json),
    sqlc.arg(command_json),
    sqlc.arg(every_ms), sqlc.arg(timeout_ms), sqlc.arg(enabled)
)
ON CONFLICT (namespace_id, name) DO NOTHING;

-- name: ListUnmanagedScans :many
-- The sweeps of a namespace for the target name target, newest first, or of
-- every target when target is empty. A name that a live target holds gives the
-- sweeps with the stable ID of that target: a target that a person deleted and
-- created again with the same name takes over no sweep. A name that no live
-- target holds gives the sweeps of the deleted targets with that name. It starts after the sweep whose ID is after, and an unknown
-- after gives no row.
SELECT s.id, n.name AS namespace, s.seq, s.target, s.target_id, s.kind, s.status, s.started_by, s.reason, s.scopes_json,
       s.counts_json, s.report_key, s.created_at_ms, s.ended_at_ms
FROM unmanaged_scans AS s
JOIN namespaces AS n ON n.id = s.namespace_id
WHERE n.name = sqlc.arg(namespace)
  AND (sqlc.arg(target)::text = ''
      OR s.target_id = COALESCE((
          SELECT t.id FROM unmanaged_targets AS t
          WHERE t.namespace_id = s.namespace_id AND t.name = sqlc.arg(target)), '')
      OR (s.target = sqlc.arg(target)
          AND NOT EXISTS (SELECT 1 FROM unmanaged_targets AS t WHERE t.id = s.target_id)
          AND NOT EXISTS (
              SELECT 1 FROM unmanaged_targets AS t
              WHERE t.namespace_id = s.namespace_id AND t.name = sqlc.arg(target))))
  AND (sqlc.arg(after)::text = '' OR s.seq < (
      SELECT c.seq FROM unmanaged_scans AS c
      WHERE c.namespace_id = s.namespace_id AND c.id = sqlc.arg(after)))
ORDER BY s.seq DESC
LIMIT sqlc.arg(page_size);

-- name: ListUnmanagedTargets :many
-- The targets of a namespace with the name of their pool, ordered by name. A
-- target whose pool belongs to another namespace gives no row.
SELECT t.id, n.name AS namespace, t.name, p.name AS pool_name, t.scopes_json, t.command_json, t.every_ms,
       t.timeout_ms, t.enabled
FROM unmanaged_targets AS t
JOIN namespaces AS n ON n.id = t.namespace_id
JOIN runner_pools AS p ON p.id = t.pool_id
WHERE n.name = sqlc.arg(namespace)
  AND p.namespace_id = t.namespace_id
ORDER BY t.name;

-- name: NextUnmanagedScanSeq :one
-- The sequence number of the next sweep of a namespace. The write transaction
-- orders it, and the unique index on (namespace_id, seq) refuses a duplicate.
SELECT (COALESCE(MAX(s.seq), 0) + 1)::bigint AS seq
FROM unmanaged_scans AS s
WHERE s.namespace_id = sqlc.arg(namespace_id);

-- name: UpdateUnmanagedScan :exec
-- It replaces the status, the reason, the scopes, the counts, the report key
-- and the end of the sweep. The caller read the sweep in the same transaction.
UPDATE unmanaged_scans SET status = sqlc.arg(status), reason = sqlc.arg(reason),
    scopes_json = sqlc.arg(scopes_json), counts_json = sqlc.arg(counts_json), report_key = sqlc.arg(report_key),
    ended_at_ms = sqlc.arg(ended_at_ms)
WHERE namespace_id = sqlc.arg(namespace_id) AND id = sqlc.arg(id);

-- name: UpdateUnmanagedTarget :execrows
-- It replaces the target of the same name. It changes no row when the target is
-- not there.
UPDATE unmanaged_targets SET pool_id = sqlc.arg(pool_id), scopes_json = sqlc.arg(scopes_json),
    command_json = sqlc.arg(command_json), every_ms = sqlc.arg(every_ms), timeout_ms = sqlc.arg(timeout_ms),
    enabled = sqlc.arg(enabled)
WHERE namespace_id = sqlc.arg(namespace_id) AND name = sqlc.arg(name);
