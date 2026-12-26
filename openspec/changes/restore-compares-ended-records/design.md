# Design

## Structure

**One list of kinds, one read, two callers.** `internal/store/restorecompare` holds the kinds. Each kind has a name, the set it belongs to (each restore, or only a restore that replaces the access tables), and the two conditions in SQL that both dialects accept. `Count(ctx, db, schemas, replacesAccess)` builds one statement from the list and gives a `backup.LiveComparison`. The check and the swap call the same function. So a kind cannot be in the check and missing in the swap.

**The pattern is the one of the runners.** `internal/store/runnercarry` already holds one SQL text for both stores behind a small `Database` interface, with the names of the schemas before and after the swap. The result goes through `KeepAccessResult`, the result of the swap step, `DevStripReport` and the answer. The comparison uses the same way. It adds no second report and no second route.

**A value that cannot lie.** `backup.LiveComparison` has unexported fields. `NewLiveComparison(takenAt, kinds)` and `NoLiveData(takenAt)` are the only constructors. `NewLiveComparison` refuses a negative count, an unknown kind and a kind that is there twice. `NoLiveData` has no kind. So no caller can report a zero for an installation with no live data. The decoder of the stored result uses the same constructors.

**The state after the restore in one place.** `ipallow.AfterRestore(live, backup, lock)` gives the switch and the list that apply after the restore. Today it takes both from the backup and applies the lock. The warnings read only its result and the live list. After a yes to question 5 of ADR 461, it takes both from the live data, and no other code changes.

**Ranges, not text.** `ipallow.List` gets one method, `AllowsBeyond(other List) bool`: it reports whether the list allows an address that the other does not. It works on the merged ranges. The caller tells what an empty list means, because the scopes differ: for a namespace or a token it is all addresses, and for the installation it is no address. The two directions are two calls of the same method, so they cannot use different rules.

## Where the counts are taken

| Moment | Restored side | Live side | Place in the step |
| --- | --- | --- | --- |
| Check | The staged data | The live data | At the end of the stage step, after the removal of dev data |
| Swap, PostgreSQL | The schema that becomes live | The schema before the swap | In the swap transaction, after the last step that keeps a live end, before the drop of the old schema |
| Swap, SQLite | The staged file | The live file, attached | In the transaction on the staged file, after the last step that keeps a live end |

The count at the end of the swap is exact also for an access that somebody ended in maintenance mode: that end stays, so it does not count.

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

The counts tell a holder of `server:restore` how many tokens, grants and rules differ. This holder can already restore the data. The answer has no name, no ID, no address and no value. The warnings never print the list or the address.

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

The conformance suite of `RestoreStaging` runs each case on both stores.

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
  "warnings": [
    {"code": "restored-ended-records", "text": "..."},
    {"code": "restored-without-stops", "text": "..."}
  ]
}
```

- `comparison` is missing until the check of the server is complete, and for a restore from before this change.
- `state` is `compared` or `no-live-data`. With `no-live-data`, `kinds` and `ipAllowlists` are `[]`.
- `ipAllowlists` holds one line for each scope that the restore replaces, also with two zeros. The counts are lists, not addresses.
- `takenAt` is `check` or `swap`. A check-only restore and a restore that failed before the swap have `check`.
- `kinds` holds each kind that the restore replaces, in the order of the proposal, also with two zeros.

### Texts of the warnings

| Code | Text |
| --- | --- |
| `restored-ended-records` | "Records that ended or changed after the backup work again as the backup holds them. See the counts, and end each one again." In a check-only restore: "would work again" |
| `restored-without-stops` | "Freezes, manual locks or gates that somebody set after the backup are gone. See the counts, and set each one again before you start the runners." In a check-only restore: "would be gone" |
| `ip-allowlist-no-common-address` | "The IP allowlist of the backup and the live IP allowlist have no address in common. No address that can use the API now can use it after the restore. To get in again, start the server with --ip-allowlists=false. The lists stay stored and do not apply." |
| `ip-allowlist-excludes-caller` | "The IP allowlist of the backup does not hold the address of this request. After the restore, the API refuses this address. To get in again, start the server with --ip-allowlists=false. The lists stay stored and do not apply." |
| `ip-allowlist-excludes-everyone` | "The IP allowlist of the backup is on, and it is empty or does not decode. After the restore, the API refuses each address. To get in again, start the server with --ip-allowlists=false, then store a list." |

### When each allowlist warning applies

The first row that is true gives the one warning. "After" is the result of `ipallow.AfterRestore`.

| Condition | Warning |
| --- | --- |
| The switch is off after | None |
| The list after is empty or does not decode | `ip-allowlist-excludes-everyone` |
| The live switch is on, the live list decodes and is not empty, and the two lists have no address in common | `ip-allowlist-no-common-address` |
| The list after does not hold the address of the caller, or the address is unknown | `ip-allowlist-excludes-caller` |
| Otherwise | None |

Two lists have an address in common when one entry of the first contains one entry of the second, or the reverse. `ipallow.List` gets the method `Overlaps(other List) bool` for this.

### Audit entry

Action `restore:compare-with-live-data`, object `@server`, actor the server, with the ID of the restore. The changes hold the state and, for each kind and each scope of the IP allowlists with a count above zero, the two counts. The server writes it one time for each swap, also when each count is zero. A check-only restore writes none.

### Output of `opendustpan restore`

```text
ended after the backup, works again: 1 output-sharing-rules, 2 triggers
set after the backup, gone: 2 freezes
IP allowlists: the backup allows more in 1 installation; the live data allows more in 3 namespaces
to see the live addresses, you need server:read-settings; for a namespace, namespace:read-settings and namespace:manage-ip-allowlist
```

With `--check-only`, "would work again" and "would be gone". With no live data: `compared with the live data: not possible, the installation was empty`. The command prints each warning when it first appears in the answer, so the lines of the check come before the swap.
