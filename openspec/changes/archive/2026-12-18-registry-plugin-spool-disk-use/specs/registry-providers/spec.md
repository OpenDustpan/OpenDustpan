## ADDED Requirements

### Requirement: Document the disk use of the download spools

The reference of the setting that bounds the download spools SHALL state the largest total disk use of the spools as the number of slots times the largest file size, and the value for the default.

#### Scenario: Operator reads the reference
- **WHEN** An operator reads the row of `--max-plugin-spools` in the configuration reference.
- **THEN** The row states that the spools hold up to 4 GiB with the default of 8 slots.

### Requirement: Limit the download spools of one principal

The server SHALL limit the plugin downloads that one principal holds at the same time to the value of `--max-plugin-spools-per-principal` (default 2). A download over the share SHALL answer 503 `registry.spools-busy`, open no stored file and write an audit entry that names the setting. A download that has no principal SHALL count against `--max-plugin-spools` only.

#### Scenario: One principal holds its share
- **WHEN** A principal holds two plugin downloads and starts a third.
- **THEN** The server answers 503 and other principals can still download.

#### Scenario: A slot is freed
- **WHEN** The principal closes one download.
- **THEN** The next download of the principal succeeds.
