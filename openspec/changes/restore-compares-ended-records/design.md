# Design

## Structure

**One list of kinds, one read, two callers.** `internal/store/restorecompare` holds the kinds. Each kind has a name, the set it belongs to (each restore, or only a restore that replaces the access tables), and the two conditions in SQL that both dialects accept. `Count(ctx, db, schemas, replacesAccess)` builds one statement from the list and gives a `backup.LiveComparison`. The check and the swap call the same function. So a kind cannot be in the check and missing in the swap.

**The pattern is the one of the runners.** `internal/store/runnercarry` already holds one SQL text for both stores behind a small `Database` interface, with the names of the schemas before and after the swap. The result goes through `KeepAccessResult`, the result of the swap step, `DevStripReport` and the answer. The comparison uses the same way. It adds no second report and no second route.

**A value that cannot lie.** `backup.LiveComparison` has unexported fields. `NewLiveComparison(takenAt, kinds)` and `NoLiveData(takenAt)` are the only constructors. `NewLiveComparison` refuses a negative count, an unknown kind and a kind that is there twice. `NoLiveData` has no kind. So no caller can report a zero for an installation with no live data. The decoder of the stored result uses the same constructors.

**Effective state.** `ipallow.AfterRestore(live, backup, lock)` uses the live switch and list with the start option applied (ADR 461 decision 13). Compare backup and live ranges independently. Only the effective list can cause a warning.

**Ranges, not text.** `ipallow.List` gets one method, `AllowsBeyond(other List) bool`: it reports whether the list allows an address that the other does not. It works on the merged ranges. The caller tells what an empty list means, because the scopes differ: for a namespace or a token it is all addresses, and for the installation it is no address. The two directions are two calls of the same method, so they cannot use different rules.

## Where the counts are taken

| Moment | Restored side | Live side | Place in the step |
| --- | --- | --- | --- |
| Check | The staged data | The live data | At the end of the stage step, after the removal of dev data |
| Swap, PostgreSQL | Original staged schema | Current live schema | In the swap transaction before applying preservation rules |
| Swap, SQLite | Original staged file | Current live file, attached | In the same transaction before applying preservation rules |

Keep the counts in that transaction and publish them only with a successful swap. A revocation during maintenance counts as a difference and stays effective. Count mismatched collection IDs even when the workspace stays in the live collection. Quarantine the membership when replacing grants. Keep the restricted repair list separate. A surviving namespace keeps its freeze. An object absent after restore loses its stop with it.

The check and the swap can disagree on whether the access tables are replaced, because the setting can change between them. Each count uses the decision of its own moment. The answer holds the decision of the swap.

## Cost

- The read joins on the primary keys. It adds one statement to the check and one to the swap, and one read of the IP allowlists to each. The second read gives only the pairs whose text differs, one row at a time. The round trips do not grow with the data.
- The swap transaction holds its locks during the read. The task 4.4 measures the time with 100,000 records of the largest kind, and the pull request gives the number.

## Security: the layers

A backup is input from outside. A person who can write to the backup target can change it.

| Layer | Rule | Hostile case |
| --- | --- | --- |
| Read | The database counts. No text of a row comes back, except the values of the IP allowlists | A name with control characters in each kind: the result holds only numbers |
| Read of a list value | The read returns the value only when its length is at most the bound of a full list. A longer value counts as a list that does not decode | A list value of 10 MB |
| Decode | `ipallow.DecodeList`. A value that does not decode gives an empty list, which denies each address | A list with a bad entry, with 65 entries, with the range of all addresses |
| Constructor | `NewLiveComparison` checks the kind and the count | A stored result with a negative count, an unknown kind, a double kind, or `no-live-data` with kinds |
| Answer | The handler writes the kind from the fixed list, never from the stored text | A stored report with a kind that holds markup |
| Input | The stored address of the caller must parse as an address, or be empty | An input with a text that is not an address |
| Authorization | The route needs `server:restore`, as today | A caller without it gets 403 and no count |

The counts tell a holder of `server:restore` how many tokens, grants and rules differ. This holder can already restore the data. The aggregate comparison has no name, ID, address or value. Only the separate restricted repair list identifies records. The warnings never print the list or the address.

## Contract

### Go

```go
// Package backup.

// ComparisonKind names a kind of record that a restore compares.
type ComparisonKind string

// KindCount holds the counts of one kind.
type KindCount struct {
	Kind  ComparisonKind
	Ended int64
	Set   int64
}

// NewLiveComparison returns ErrCorrupt for a negative count, an unknown kind
// or a kind that is there twice.
func NewLiveComparison(takenAt ComparisonMoment, kinds []KindCount) (LiveComparison, error)

// NoLiveData is the comparison of a restore into an installation that never
// held a namespace.
func NoLiveData(takenAt ComparisonMoment) LiveComparison

func (c LiveComparison) Kinds() []KindCount
func (c LiveComparison) TakenAt() ComparisonMoment
func (c LiveComparison) HasLiveData() bool
func (c LiveComparison) Allowlists() []AllowlistCount

// AllowlistCount holds the counts of the lists of one scope that differ, in
// both directions.
type AllowlistCount struct {
	Scope            AllowlistScope
	LiveAllowsMore   int64
	BackupAllowsMore int64
}

// RestoreStaging gets one more method. It returns ErrCorrupt when the staging
// area is missing.
CompareStaged(ctx context.Context, area StagingArea, replacesAccess bool) (LiveComparison, AllowlistPair, error)

// AllowlistPair is the switch and the list of the live data and of the
// restored data. A value that is too long is marked, not returned.
type AllowlistPair struct{ Live, Restored AllowlistValue }
```

The conformance suite of `RestoreStaging` runs each case on both stores. Require `errors.Is(err, backup.ErrCorrupt)` (pkg/backup/backup.go:527) for each hostile constructor input (tasks.md:7) and a missing staging area (tasks.md:14). Follow the corruption check in pkg/store/storetest/portable_item_keys.go:167.

### Answer of `GET /api/dustpan/v1/restores/{id}`

Authorization action: `server:restore` on `@server`, as today. No new status code and no new error code. No paging: the list has at most one line for each kind.

```json
{
  "comparison": {
    "state": "compared",
    "takenAt": "swap",
    "kinds": [
      {"kind": "output-sharing-rules", "endedSinceBackup": 1, "setSinceBackup": 0},
      {"kind": "freezes", "endedSinceBackup": 0, "setSinceBackup": 2}
    ],
    "ipAllowlists": [
      {"scope": "installation", "liveAllowsMore": 0, "backupAllowsMore": 1},
      {"scope": "namespace", "liveAllowsMore": 3, "backupAllowsMore": 0}
    ]
  },
  "warnings": []
}
```

- `comparison` is missing until the check of the server is complete, and for a restore from before this change.
- `state` is `compared` or `no-live-data`. With `no-live-data`, `kinds` and `ipAllowlists` are `[]`.
- `ipAllowlists` holds one line for each applicable scope, also with two zeros. The counts are lists, not addresses.
- `takenAt` is `check` or `swap`. A check-only restore and a restore that failed before the swap have `check`.
- `kinds` holds each applicable kind, in the order of the proposal, also with two zeros.

### Texts of the warnings

| Code | Text |
| --- | --- |
| `ip-allowlist-excludes-caller` | "The effective installation list excludes the caller. Start the server with --ip-allowlists=false to disable enforcement temporarily." |
| `ip-allowlist-excludes-everyone` | "The effective installation IP allowlist is on, and it is empty or does not decode. After the restore, the API refuses each address. To get in again, start the server with --ip-allowlists=false, then store a list." |

### When each allowlist warning applies

The first row that is true gives the one warning. "After" is the result of `ipallow.AfterRestore`.

| Condition | Warning |
| --- | --- |
| The switch is off after | None |
| The list after is empty or does not decode | `ip-allowlist-excludes-everyone` |
| The list after does not hold the address of the caller, or the address is unknown | `ip-allowlist-excludes-caller` |
| Otherwise | None |

Two lists have an address in common when one entry of the first contains one entry of the second, or the reverse. `ipallow.List` gets the method `Overlaps(other List) bool` for this.

### Audit entry

Action `restore:compare-with-live-data`, object `@server`, actor the server, with the ID of the restore. The changes hold the state and, for each kind and each scope of the IP allowlists with a count above zero, the two counts. The server writes it one time for each swap, also when each count is zero. A check-only restore writes none.

### Output of `opendustpan restore`

```text
ended or changed since the backup: 1 output-sharing-rules, 2 triggers
set since the backup: 2 freezes
IP allowlists: the backup allows more in 1 installation; the live data allows more in 3 namespaces
to see the live addresses, you need server:read-settings; for a namespace, namespace:read-settings and namespace:manage-ip-allowlist
```

Use the same labels with `--check-only`. With no live data print `compared with the live data: not possible, the installation was empty`. Print each warning when it first appears.
