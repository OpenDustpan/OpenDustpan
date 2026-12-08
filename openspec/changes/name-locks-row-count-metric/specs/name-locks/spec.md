## ADDED Requirements

### Requirement: The row count of the name counts is a metric

The server SHALL export the number of rows in `name_locks`, all scopes, as the gauge `dustpan_name_locks` on the metrics route, when the store implements `authgate.NameLockRowCounter`. The gauge SHALL have no label. A read of the store SHALL stay valid for 2 seconds. A failed read SHALL give 0 and SHALL add 1 to `dustpan_name_locks_read_errors_total`. A store that does not implement the port SHALL add neither family.

#### Scenario: Count of the rows

- **WHEN** three counts exist in `name_locks` and the administrator scrapes the metrics route
- **THEN** the scrape shows `dustpan_name_locks 3`

#### Scenario: Count after the prune

- **WHEN** the prune deletes two of three counts and the next read happens
- **THEN** `dustpan_name_locks` is 1

#### Scenario: One read for two scrapes

- **WHEN** two scrapes happen within 2 seconds of the first read
- **THEN** the store gets one read

#### Scenario: Failed read

- **WHEN** the read of the store fails
- **THEN** the scrape answers 200 with `dustpan_name_locks 0`
- **AND** `dustpan_name_locks_read_errors_total` is 1

#### Scenario: Store without the port

- **WHEN** the store does not implement `authgate.NameLockRowCounter`
- **THEN** the scrape shows neither `dustpan_name_locks` nor `dustpan_name_locks_read_errors_total`

#### Scenario: No token

- **WHEN** a scrape has no token
- **THEN** the answer is 401 and no family is shown

### Requirement: The guide shows the alert rule

The observe guide SHALL list both families and SHALL show a Prometheus alert rule for `dustpan_name_locks` and one for `dustpan_name_locks_read_errors_total`. It SHALL say that the operator sets the threshold above the normal count.

#### Scenario: The guide lists the families

- **WHEN** a reader opens `docs/guides/observe.md`
- **THEN** its family table holds both names
- **AND** its text holds the two alert rules
