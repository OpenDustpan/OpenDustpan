# observability Specification

## Purpose
Define the labels that the server puts on its request metrics. The adapter label of a request comes from the adapter that registered the route, so the in-flight gauge and the request counter always agree.

## Requirements

### Requirement: The adapter label follows the route registration

The server SHALL give each request the adapter label of the adapter that registered its route pattern, from the fixed set `pulumi`, `opentofu`, `inventory` and `server`, and SHALL NOT derive the label from the path.

#### Scenario: A server route under the v1 prefix
- **WHEN** a request reaches a backup route under `/api/dustpan/v1/`
- **THEN** the request metrics and the request log give it the adapter label `server`

#### Scenario: A request that matches no route
- **WHEN** a request matches no registered pattern
- **THEN** the request metrics and the request log give it the adapter label `server`

### Requirement: The in-flight gauge and the request counter share one adapter label

The server SHALL give the in-flight gauge and the request counter the same adapter label for each request. The server SHALL take the label of the gauge from the root mux pattern before the handler runs, from the same label map as the counter. The label map SHALL hold the path of each source pattern with the method removed.

#### Scenario: A v1 route of each adapter
- **WHEN** a request reaches one v1 route of an adapter
- **THEN** the in-flight gauge and the request counter give it the same adapter label

### Requirement: A path with two different adapter labels stops the server

The server SHALL NOT start if two adapters register the same path with different adapter labels. The server SHALL NOT pick one of the labels by a rule.

#### Scenario: A duplicate path with different labels
- **WHEN** two adapters register the same path with different adapter labels
- **THEN** building the label map fails with an error that names the path and both adapters, and the server does not start

#### Scenario: A duplicate path with the same label
- **WHEN** two adapters register the same path with the same adapter label
- **THEN** building the label map succeeds

### Requirement: The metrics show the last good backup

The server SHALL export `dustpan_backup_last_success_timestamp_seconds` with no label. Its value SHALL come from the stored backups: the end time of the newest backup that succeeded and that no restore started. The value SHALL be 0 when no such backup exists or when the read fails. A failed read SHALL count in `dustpan_backup_read_errors_total`.

#### Scenario: A restarted server
- **WHEN** a server starts and the store holds a good backup
- **THEN** the first scrape shows the end time of that backup

#### Scenario: No backup ran
- **WHEN** the store holds no good backup
- **THEN** the gauge is 0 and the alert rule of the guide fires

### Requirement: The metrics count failed backups by cause

The server SHALL count each failed backup in `dustpan_backup_failures_total` with the label `cause`, from the fixed list of causes. No label SHALL hold an ID or a name. Each cause SHALL have its series from the start of the server.

#### Scenario: A failed backup
- **WHEN** a backup fails
- **THEN** the counter of its cause rises by one
