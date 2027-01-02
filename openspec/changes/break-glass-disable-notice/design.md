## Context

A break-glass account is a recovery path. The disable of one is a change that every administrator needs to know. Main stores an audit entry of the disable and sends no notice.

ADR 145 decision 7 says that the store of each domain appends the notifications of a change in the transaction of the change. Main already does this for the session alert. The design applies the same pattern to the disable of a break-glass account.

## Decisions

1. **Channel.** The notification outbox of the server scope. For a namespace account, also the outbox of that namespace. The sinks that the operator configured deliver the notice. No new channel kind exists.
2. **Recipients.** `notify.Recipient{Admins: true}` in @server: the administrators of the installation. For a namespace account, a second notice with `notify.Recipient{Admins: true}` in `notify.NewNamespaceScope` (main): the administrators of that namespace. Both notices have the same dedupe key. The sets are stored as the administrator grants. No code rule names a person.
3. **One transaction.** The principal store writes the disable, its audit entry and the notice in one transaction. Both commit or neither does.
4. **Failure.** Any failure in the transaction rolls back the disable, its audit entry and the notice. The account stays enabled, and the caller gets an error.
5. **The port.** The NEW port `principal.BreakGlassNoticeStore` holds one method. It follows the session alert port (main): `pkg/session/service.go:125 (type AlertStore)`.
6. **The service fails closed.** `DisableBreakGlass` type-asserts the store to the NEW port. A store that does not meet it refuses the disable before any write, as `createWithAlert` does (main, `pkg/session/service.go:333`).
7. **The service reads the account.** `DisableBreakGlass` reads the account by stable ID and refuses an account that is not break-glass. The store reads the flag again in the transaction. The store read is the read that decides. The service read gives an early refusal only.
8. **The count is the working count.** The store counts the working break-glass accounts after the disable. It counts in the same transaction, under the server audit scope lock. A working account is enabled and has a passkey and a grant. For an installation account, the store calls `countWorkingBreakGlass` (main). For a namespace account, it calls `countWorkingBreakGlassInNamespace` (main) with the namespace of the row. The floor guard keeps `ErrNoWorkingBreakGlass` for both.
9. **The summary is a fixed template.** It holds the account ID, the actor kind and the stable principal ID of the actor. It never holds a display name, a subject or other free text.
10. **No new wiring.** The handler already holds the principal service. The principal store and the outbox are the same SQL store. No field of `server.Config` changes.
11. **No separate notice audit action.** The audit entry of the disable commits with the notice. It is the record of both.
12. **Dedupe key.** The key holds the account ID and the disable time in milliseconds. The store refuses the disable when the outbox already holds the key. A skipped append can then never leave a disable without its notice.
13. **Disable with notice.** Manual disable uses `DisableBreakGlassWithNotice`. Temporary administrator expiry uses its own conditional disable. Restore replays `RevokedPrincipal` and `RevokedTempAdmin`. Only a disable that changes an enabled break-glass account produces a notice. Each appends the notice in its own transaction. `Service.DisablePrincipal` and `Store.DisablePrincipal` refuse a break-glass target with `ErrBreakGlassNeedsNotice`. Each refusal is its own layer.
14. **The audit entry names the notice.** The store uses `inRevokingTxOf` (main). The function of the transaction adds the changes `notice.type`, `notice.dedupe-key` and `working.remaining` before the append of the entry.
15. **The actor is a stable ID.** For manual disable, `actor.id` is the principal ID of the actor, read with `GetPrincipalBySubject` (main, `pkg/principal/store.go:55`). The subject is a name, so it never enters the notice. For automatic expiry, the scheduled sweep, first use after expiry and host sweep use the service identity of the catalog purpose `temp-admin-expiry`. Read the ID with `purpose.ID()`. Keep the original audit subject. A failed append rolls back the transaction. The authentication decorator denies expired use even when the write fails.
16. **The bootstrap actor is explicit.** The bootstrap token has no record. The service names it only when each of these is true: the mark that only the static token sets (`identity.Principal.IsBootstrap`), `caller.Admin`, an empty `caller.Kind`, an empty `caller.TokenID`, and `GetPrincipalBySubject` returns ErrNotFound. The check is `principal.IsBootstrapIdentity`, the one definition that `firstadminsvc.IsBootstrap` also calls. The write transaction checks again each bootstrap fact that the audit entry carries: a bootstrap subject, no token, no job, no principal kind and no IdP subject (`notifystore.CheckActor`). Grant reach and the proof are checked before the transaction, so a grant can change between that check and the commit. The actor is then `actor.kind` `bootstrap-token` and `actor.id` `bootstrap-token`, from NEW constants. Every other caller with an empty kind or no record is refused with `ErrBreakGlassActorRefused`. A deleted record is not found, so a caller with a known kind and a deleted record is refused.
17. **Namespace accounts.** The store reads the namespace of the row in the transaction and reads its ID with `GetNamespaceID` (main). The adapter translates no rows (`pgx.ErrNoRows`, `sql.ErrNoRows`) into `namespace.ErrNotFound`. Main does the same in `internal/store/postgres/issuer.go:169` and `internal/store/sqlite/issuer.go:177`. A missing namespace row then refuses the disable with an error that wraps ErrBreakGlassNoticeFailed and namespace.ErrNotFound (`fmt.Errorf("%w: %w", ...)`). Any other read error wraps ErrBreakGlassNoticeFailed and the cause. The notice and the audit entry carry `namespace.id`. An installation account has no `namespace.id`.
    - Second layer, independent of the read: the NEW helper `appendBreakGlassNamespaceNotice` builds and appends the namespace copy, in each dialect (`internal/store/postgres/principals.go`, `internal/store/sqlite/principals.go`). Main has no such helper. It has two callers: `DisableBreakGlassWithNotice` (live) and `replayRevocations` (replay, decision 18). It is `func appendBreakGlassNamespaceNotice(ctx context.Context, q *db.Queries, nsID namespace.ID, nsName namespace.Name, n notify.Notification) error`.
    - The helper sets the scope `notify.NewNamespaceScope(nsID, nsName)` (main, `pkg/notify/scope.go:28`) and the attribute `namespace.id` on a copy of n. Then it calls `n.Validate` on the copy, and then `appendNotifications` (main).
    - `Notification.Validate` calls `Scope.Validate` (main, `pkg/notify/scope.go:84`). `Scope.Validate` refuses an empty namespace ID with a non-empty name with notify.ErrInvalid, through `namespace.ParseID` (line 96). This layer does not rely on the error check after `GetNamespaceID`.
    - Each dialect tests the helper in a disable transaction, through a seam in `export_test.go` (main has this file in both dialects). Task 1.4 gives the row.
    - Without the first layer, the error wraps notify.ErrInvalid and not namespace.ErrNotFound. So the rows of task 1.4 assert `errors.Is(err, namespace.ErrNotFound)`, `errors.Is(err, ErrBreakGlassNoticeFailed)` and `!errors.Is(err, notify.ErrInvalid)`. Task 1.1 tests the second layer alone in `pkg/notify`.
18. **Restore replay.** When the replay of a `RevokedPrincipal` or `RevokedTempAdmin` entry changes a break-glass row, it appends one `break-glass.disabled` notice in the replay transaction, in both dialects. The dedupe key is `break-glass.disabled/<account ID>/<journal time in Unix milliseconds>`. The journal time is the time of the original entry, so the key equals the key of the original notice. `appendNotifications` (main) skips a key that the restored outbox holds, so the replay never stores a second notice. The notice holds the working count after the replay, read in the restored data. For a namespace account, the replay also builds and appends the namespace copy with `appendBreakGlassNamespaceNotice`, in the replay transaction. SQLite calls it with `db.New(tx)` (`internal/store/sqlite/maintenance_revocations.go:343`). PostgreSQL calls it with `db.New(tx)` on the transaction of `finishSwap`. The actor is the fixed `actor.kind` `restore-replay` and `actor.id` `restore-replay`, from NEW constants. The journal holds the subject only, and a subject never enters the notice. The notice and the replay audit entry also hold the restore operation ID (`restore.id`) and the journal entry ID (`journal.id`, the `ID` of `maintenance.Revocation`, in decimal), so that an operator can find the original disable. The swap gives the restore ID to the replay. A replay that changes a break-glass row with an empty or a refused restore ID (`backup.ParseRestoreID`) fails, and the swap rolls back. A sink can get the notice two times: the lead accepts a duplicate over a lost notice. Sinks dedupe on the dedupe key.
    - A missing namespace row in the restored data gives the error of decision 17: it wraps ErrBreakGlassNoticeFailed and namespace.ErrNotFound. `replayRevocations` returns this error directly, and the swap rolls back. The error is never the `invalid` argument of `checkedReplayEntry` (main, `internal/store/postgres/maintenance_revocations.go:604`, `internal/store/sqlite/maintenance_revocations.go:456`). That argument makes a denied replay entry, and the swap then commits.
19. **Maintenance mode.** The disable with notice works in maintenance mode (ADR 306 decision 5). `appendNotifications` commits in the `inRevokingTxOf` transaction there, as outside maintenance mode.

## Contract

All names in this section are NEW, except the names that say "(main)".

```go
// pkg/notify
const BreakGlassDisabled Type = "break-glass.disabled" // NEW, listed in Types()

// pkg/principal (NEW attribute keys of the notice)
const (
	NoticeAttrPrincipalID      = "principal.id"
	NoticeAttrActorKind        = "actor.kind"
	NoticeAttrActorID          = "actor.id"
	NoticeAttrDisabledAt       = "disabled.at"
	NoticeAttrWorkingRemaining = "working.remaining"
	NoticeAttrNamespaceID      = "namespace.id" // a namespace account only
	NoticeAttrRestoreID        = "restore.id"   // the restore replay only
	NoticeAttrJournalID        = "journal.id"   // the restore replay only
)

// pkg/principal (NEW fixed actors of the notice)
const (
	NoticeActorBootstrap     = "bootstrap-token" // actor.kind and actor.id of the bootstrap token
	NoticeActorRestoreReplay = "restore-replay"  // actor.kind and actor.id of the restore replay
)

// pkg/principal (NEW errors)
var (
	// ErrNotBreakGlass reports a principal that is not a break-glass account.
	ErrNotBreakGlass = errors.New("the principal is not a break-glass account")
	// ErrBreakGlassNoticeFailed reports a notice that the store could not append.
	ErrBreakGlassNoticeFailed = errors.New("the break-glass disable notice could not be stored")
	// ErrBreakGlassNoticeUnavailable reports a store that cannot write the
	// disable and the notice in one transaction.
	ErrBreakGlassNoticeUnavailable = errors.New("the store cannot write the break-glass disable notice")
	// ErrBreakGlassNeedsNotice reports a plain disable of a break-glass
	// account. Manual disable uses DisableBreakGlassWithNotice.
	ErrBreakGlassNeedsNotice = errors.New("a break-glass account is disabled only with its notice")
	// ErrBreakGlassActorRefused reports a caller with an empty kind that is
	// not the bootstrap token, or a caller with no stored record.
	ErrBreakGlassActorRefused = errors.New("the actor of the break-glass disable is not known")
)

// NEW audit change keys of the disable entry
const (
	ChangeNoticeType      = "notice.type"
	ChangeNoticeDedupeKey = "notice.dedupe-key"
	ChangeWorkingRemaining = "working.remaining"
	ChangeNamespaceID      = "namespace.id" // a namespace account only
	ChangeRestoreID        = "restore.id"   // the replay entry only
	ChangeJournalID        = "journal.id"   // the replay entry only
)

// BreakGlassNoticeStore is a Store that disables a break-glass account and
// appends its notice in one transaction. Both SQL stores meet it.
type BreakGlassNoticeStore interface {
	// DisableBreakGlassWithNotice disables the break-glass account id, writes
	// the audit entry e and appends the notification n to the outbox of
	// @server, in one transaction. It sets the attribute working.remaining on
	// a copy of n to the working count after the disable. For an account of a
	// namespace, the count is the count of that namespace, the copy gets the
	// attribute namespace.id, and a second copy goes to the outbox of that
	// namespace with the same dedupe key. It adds the audit changes
	// notice.type, notice.dedupe-key and working.remaining, and namespace.id
	// for a namespace account, to e in the transaction, before the append of e.
	//
	// It returns notify.ErrInvalid (main) and changes nothing when n fails
	// n.Validate or its scope is not notify.ServerScope().
	// It returns ErrNotFound (main), ErrNotBreakGlass, ErrDisabled (main) or
	// ErrNoWorkingBreakGlass (main) and changes nothing when the guard refuses.
	// It returns an error that wraps ErrBreakGlassNoticeFailed and the cause
	// when the append fails, the outbox of a scope already holds the dedupe
	// key of n, or the namespace of the account has no row. For a missing
	// namespace row the error also wraps namespace.ErrNotFound (main).
	// Each error rolls back the disable, the audit entry and the notice.
	DisableBreakGlassWithNotice(ctx context.Context, id string, e audit.Entry, n notify.Notification) error
}

// DisableBreakGlass checks its input, reads the account id by stable ID,
// guards it with loadGuardedPrincipal (main), refuses an account that is not
// break-glass with ErrNotBreakGlass, builds the notice and calls
// DisableBreakGlassWithNotice. It returns ErrInvalid (main) for an input that
// fails the checks, ErrBreakGlassActorRefused for an actor that it cannot
// name, and ErrBreakGlassNoticeUnavailable when the store does not meet the port.
func (s *Service) DisableBreakGlass(ctx context.Context, e audit.Entry, caller identity.Principal, id string) error

// DisablePrincipal (main, changed) returns an error that wraps
// ErrBreakGlassNeedsNotice for a break-glass target, after
// loadGuardedPrincipal and before the store write.
// Store.DisablePrincipal (main, changed) returns ErrBreakGlassNeedsNotice
// for a break-glass row that it reads in its transaction.

// WritesBreakGlassNotice reports whether the store meets BreakGlassNoticeStore.
func (s *Service) WritesBreakGlassNotice() bool

// internal/errcode (catalog_principal.go)
const (
	PrincipalBreakGlassNoticeFailed      = "principal.break-glass-notice-failed"      // NEW
	PrincipalBreakGlassNoticeRefused     = "principal.break-glass-notice-refused"     // NEW
	PrincipalBreakGlassNoticeUnavailable = "principal.break-glass-notice-unavailable" // NEW
)
```

The input checks of `DisableBreakGlass` are allowlists. An input that fails is refused, never changed:

- `id`: starts with `principal.IDPrefix` (pkg/principal/principal.go:184), and `ident.Valid(id, 64)` is true (internal/ident/ident.go:64).
- `caller.Kind`: one of `person`, `service`, `workload`, `agent` or the empty value. Any other value is refused with ErrInvalid. The empty value passes only the bootstrap check of decision 16.
- `caller.Subject` (pkg/identity/identity.go:46): 1 to 256 bytes of valid UTF-8 with no control character. The service reads the record of the actor with it.
- The actor ID: the `ID` of the record that `GetPrincipalBySubject` returns. It must pass `ident.Valid(id, 64)` with the prefix `prn-`.
- The bootstrap actor: `caller.Admin` true, `caller.Kind` empty, `caller.TokenID` empty, and the lookup returns ErrNotFound. The actor is then `bootstrap-token` for the kind and the ID.
- Refused with ErrBreakGlassActorRefused: an empty kind with `Admin` false, an empty kind with a `TokenID`, an empty kind with a stored record, and a known kind with ErrNotFound (no record, or a deleted record). Any other lookup error refuses the disable and wraps the error.

The notice:

- Type `break-glass.disabled`, severity warning, recipients `Recipient{Admins: true}`, scope @server, ObjectID the account ID. A namespace account adds one copy in the scope of its namespace.
- Dedupe key: `break-glass.disabled/<account ID>/<disable time in Unix milliseconds>`.
- Summary: `fmt.Sprintf("Break-glass account %s was disabled by %s %s.", id, actorKind, actorID)`. No other value enters it.
- Each value of the summary passes an allowlist of IDs and kinds. A sink that renders HTML must still encode the summary.
- Attributes: `principal.id`, `actor.kind`, `actor.id`, `disabled.at` (the time of the entry, RFC 3339), `working.remaining` (written by the store) and `namespace.id` (written by the store, a namespace account only).

The store adapters, in each dialect:

- They check `n.Validate` and the scope before the transaction.
- In the transaction (`inRevokingTxOf` with `guardSiteAdministrator`, main), they read the row of the account and refuse a row that is not break-glass.
- They run the same disable logic as `DisablePrincipal` (main), with its floor guard.
- They call `countWorkingBreakGlass` (main) for an installation account, or `countWorkingBreakGlassInNamespace` (main) for a namespace account, after the disable write.
- For a namespace account, they read the namespace ID with `GetNamespaceID` (main). The NEW helper `appendBreakGlassNamespaceNotice` builds the namespace copy, checks it with `n.Validate` and appends it.
- They append the notice with `appendNotifications` (main) and refuse a dedupe key that the outbox already holds.
- They add the three audit changes to the entry. `inRevokingTxOf` then appends the entry in the same transaction.
- The revocation journal of maintenance mode records the disable, as for `DisablePrincipal`.

The restore replay, in each dialect:

- `replayRevocation` reports whether the disable step changed a break-glass row. The end of a temporary record alone does not count.
- When it did, `replayRevocations` reads the namespace of the row and counts the working accounts in the restored data, in the replay transaction.
- It appends the notice with `appendNotifications` (main) and the queries of the replay transaction. A held key is skipped, not refused.
- For a namespace account, it also builds and appends the namespace copy with `appendBreakGlassNamespaceNotice`, with the same queries. SQLite: `db.New(tx)`, the `q` of `replayRevocations` (line 343). PostgreSQL: `db.New(tx)` on the transaction of `finishSwap`.
- The notice gets `restore.id` and `journal.id`. The replay audit entry gets the changes `restore.id` and `journal.id`, also when the outbox skips a held key.
- The restore ID comes from the swap. PostgreSQL: a NEW field `restore backup.RestoreID` of `swapPlan`, set by the durable restore operation (`internal/store/postgres/restore_operation.go:842`) and given through `swapNames` and `finishSwap` to `replayRevocations`. SQLite: a NEW field `restore backup.RestoreID` of `swapPlan` (`internal/store/sqlite/restore.go:132`). `ApplyRestoreArea` (`internal/store/sqlite/restore_operation.go:811`) sets it from `a.Restore` in its `swapPlan` literal (line 831). `swapStaged` gives it through `fenceStagedFile` and `applyStagedFence` to `replayStagedRevocations` (`internal/store/sqlite/breakglass_floor.go:100`, called at `internal/store/sqlite/restore.go:537`) and `replayRevocations`.
- The production source of the restore ID is `ApplyRestoreArea` of the durable restore operation, in both dialects. `ApplyStaging` and `ApplyStagingKeepingAccess` set no restore ID. A replay through them that changes a break-glass row fails, and the live data and the outbox do not change.
- Defense in depth: the replay parses the restore ID with `backup.ParseRestoreID` before it appends the notice. An empty or refused ID fails the replay. It does not rely on the restore operation that set it.
- PostgreSQL: `replayRevocations` (main, `internal/store/postgres/maintenance_revocations.go:483`) runs in `finishSwap` (`internal/store/postgres/restore.go:376`). SQLite: `replayRevocations` (main, `internal/store/sqlite/maintenance_revocations.go:337`).

The error chain of the swap, read on main (2ed38da89). Each step returns the error of the replay unchanged, or joins it with `errors.Join`. So `errors.Is` finds ErrBreakGlassNoticeFailed and namespace.ErrNotFound on the error of `ApplyRestoreArea` in both dialects:

- PostgreSQL: `ApplyRestoreArea` (`internal/store/postgres/restore_operation.go:810`) returns the error of `swapStaging` (line 877) unchanged.
- PostgreSQL: `swapStaging` (`internal/store/postgres/restore.go:154`) runs `inLongTx` (line 169). `inLongTx` returns `errors.Join(err, rollback(...))` (`internal/store/postgres/long_path.go:215`).
- PostgreSQL: `swapTx` (`internal/store/postgres/restore.go:183`) returns the error of `runServerAuditTx` unchanged (line 188). `runServerAuditTx` (`internal/store/postgres/audit.go:140`) returns the error of its function unchanged.
- PostgreSQL: `swapLockedTx` (`internal/store/postgres/restore.go:195`) returns the error of `swapInWithBreakGlassFloor` unchanged (line 232).
- PostgreSQL: `swapInWithBreakGlassFloor` (`internal/store/postgres/restore.go:248`) returns the error of `swapIn` unchanged (line 266).
- PostgreSQL: `swapIn` (`internal/store/postgres/restore.go:287`) returns the error of `finishSwap` unchanged (line 317). `finishSwap` (line 360) returns the error of `replayRevocations` unchanged (line 376). `replayRevocations` returns the error of `replayRevocation` unchanged.
- SQLite: `ApplyRestoreArea` (`internal/store/sqlite/restore_operation.go:811`) returns the error of `swapStaged` unchanged (line 862).
- SQLite: `swapStaged`, `fenceStagedFile` and `replayStagedRevocations` (`internal/store/sqlite/breakglass_floor.go:100`) return the error unchanged. `applyStagedFence` returns `errors.Join(err, tx.Rollback())` (`internal/store/sqlite/restore.go:538`).
- No step formats the error with `%v`. A new step that this change adds on the path keeps `%w` or `errors.Join`. The replay rows of task 1.4 fail when a step drops the chain.

`Store.DisablePrincipal`, in each dialect, reads the row of the account at the start of its transaction. A break-glass row returns `ErrBreakGlassNeedsNotice`. A comment names it as a defense-in-depth layer that does not rely on the service or the handler.

HTTP:

- The disable handler reads the target before the store write. A failed read refuses the disable. A kind that `principal.ParseKind` refuses (pkg/principal/principal.go:127) refuses the disable with 500 and the reason `principal.invalid`.
- A break-glass target goes to `DisableBreakGlass`. Any other target goes to `DisablePrincipal` (main).
- Each refusal writes the one failure entry of `servePrincipalChange`. Its action is `server:manage-principals` (pkg/identity/identity.go:302).
- The reason of that entry: `principal.break-glass-notice-failed` for ErrBreakGlassNoticeFailed, `principal.break-glass-notice-refused` for ErrNotBreakGlass, ErrBreakGlassNeedsNotice and ErrBreakGlassActorRefused, `principal.break-glass-notice-unavailable` for ErrBreakGlassNoticeUnavailable.
- Each refusal of a break-glass target writes one Warn log line with the account ID and the cause.

Startup:

```go
// pkg/dustpan/area_installation.go, in newServerHandler:
if in.principals != nil && !in.principals.WritesBreakGlassNotice() {
	in.logger.Warn("break-glass disable notice: the principal store cannot write the notice " +
		"in the transaction of the disable, so each disable of a break-glass account is refused")
}
```

## Structure

- `pkg/notify/notify.go`: NEW const `BreakGlassDisabled` and its line in `Types()`.
- `pkg/principal/`: NEW port `BreakGlassNoticeStore`, NEW errors, NEW attribute keys, NEW methods `DisableBreakGlass` and `WritesBreakGlassNotice`. The package imports `pkg/notify`; `pkg/notify` does not import `pkg/principal`.
- NEW `pkg/principal/principaltest/breakglass_notice.go`: the conformance suite `RunBreakGlassNoticeStore`.
- `internal/store/postgres/principals.go` and `internal/store/sqlite/principals.go`: NEW method `DisableBreakGlassWithNotice` and NEW helper `appendBreakGlassNamespaceNotice`. `DisablePrincipal` refuses a break-glass row. Each runs the conformance suite.
- `pkg/principal/service.go`: `DisablePrincipal` (line 457) refuses a break-glass target.
- The conformance tests on main that disable a break-glass account with `DisablePrincipal` call `DisableBreakGlassWithNotice` instead. Task 1.8 names each one.
- `internal/store/postgres/maintenance_revocations.go` and `internal/store/sqlite/maintenance_revocations.go`: the replay appends the notice, with `restore.id` and `journal.id`.
- `internal/store/postgres/restore.go`, `internal/store/postgres/restore_operation.go`, `internal/store/sqlite/restore.go`, `internal/store/sqlite/restore_operation.go` and `internal/store/sqlite/breakglass_floor.go`: the swap gives the restore ID to the replay.
- NEW `internal/signinsvc/breakglass_disable_test.go`: the store refusal on the sign-in path.
- `internal/errcode/catalog_principal.go`: the three NEW codes and their specs.
- `internal/api/server/principals.go`: `disablePrincipal` gets its own body, and the enable keeps `switchPrincipal`. `classifyBreakGlass` (line 1382) maps the NEW errors.
- `internal/api/server/audit.go`: `refusalReason` (line 57) maps the NEW errors to their codes, ErrBreakGlassActorRefused to `principal.break-glass-notice-refused`, and the unknown kind to `principal.invalid`.
- `pkg/dustpan/area_installation.go`: the Warn line in `newServerHandler`.
- The generated files of the error catalog come from their generators (`make generate`): `internal/api/apidesc/openapi.json`, `internal/clientgen/golang/testdata/golden/models.go.golden` and `internal/errcode/testdata/catalog/principal.txt`.
- `e2e/break_glass_test.go`: the step that reads the notice from the outbox after a disable.
- `docs/guides/break-glass-accounts.md`: the notice.
- `docs/reference/notification-destinations-api.md`: sinks dedupe on the dedupe key, and a restore can deliver a notice again.

## Risks

- A notice flood: one disable gives one notice, and the guard of keep-two-working-break-glass limits the count of disables.
- The notice text names the actor. The text holds the stable ID of the account and the stable ID of the actor. A subject or a display name never enters it.
- A down outbox table blocks each disable of a break-glass account. This is the intended fail-closed result. The administrator can try again.
- A duplicate dedupe key could skip the append. The store refuses the disable in that case, so the skip can never commit a disable alone.

## Layers

| Layer | Check | Test that fails when the check is removed |
| --- | --- | --- |
| Store adapter, step 1 (boundary) | Refuses a notification that fails `Validate` or is not in the server scope, before the transaction. | Conformance rows: an invalid notice and an other-scope notice store no disable. |
| Store adapter, step 4 (object check) | Reads the flag of the row in the transaction and refuses an account that is not break-glass. | Conformance row: a person account is refused with ErrNotBreakGlass, and nothing is stored. |
| Store adapter `DisablePrincipal`, step 4 (object check) | Reads the row in the transaction and refuses a break-glass row with `ErrBreakGlassNeedsNotice`. | Conformance row: a plain disable of one of two working accounts is refused, and nothing is stored. |
| Store adapter, step 3 (limit) | The audit entry of the disable names the notice type, the dedupe key and the working count. | Conformance row: read the stored entry and check the three changes. |
| Store adapter, step 5 (fail closed) | A failed append, audit write or disable write rolls back the whole transaction. A held dedupe key refuses the disable. | Adapter tests on both dialects: a trigger breaks each insert. Conformance row: a dedupe-key collision. |
| Service, step 1 (boundary) | Refuses an ID that is not a principal ID, an unknown caller kind, and an empty or control-character subject. | Rows of the `DisableBreakGlass` table, one for each field. |
| Service, step 2 (encode) | The summary is a fixed template of IDs. A display name with CR, LF or markup never reaches it. | Row: the store returns a display name with CR, LF and `<b>`. The summary equals the template. |
| Service, step 3 (limit) | One notice for each call. The attribute values are IDs, a kind and a time. | Row: the store fake gets one notification with the four service keys only. |
| Service, step 4 (object check) | Reads the account by stable ID and refuses an account that is not break-glass. | Row: the store returns a record with `BreakGlass` false. The store write is not called. |
| Service, step 5 (fail closed) | A store that does not meet the port refuses with ErrBreakGlassNoticeUnavailable before any write. | Row: a store without the method. No write is called. |
| Service `DisablePrincipal`, step 4 (object check) | Refuses a break-glass target with `ErrBreakGlassNeedsNotice` after `loadGuardedPrincipal`. | Row: the fake store returns a break-glass record. The store write is not called. |
| Sign-in service (store caller) | Gets the store refusal for a break-glass account and stores nothing. | Row: the lookup returns a break-glass record. The store refuses, and the account stays enabled. |
| Service, step 1 (actor) | Names the bootstrap token only after the explicit check, and refuses every other empty kind or missing record. | Rows: the bootstrap caller gives `bootstrap-token`; an empty kind with `Admin` false, with a `TokenID` or with a record is refused; a known kind with a deleted record is refused. |
| Store adapter, namespace account | Counts the namespace, names the namespace ID and appends the namespace copy. | Conformance rows: the floor, the count and the two notices with their recipients. |
| Store adapter, step 5 (missing namespace) | Translates no rows of `GetNamespaceID` into namespace.ErrNotFound and refuses with ErrBreakGlassNoticeFailed. | Adapter rows of task 1.4 in both dialects, live and replay. Each asserts namespace.ErrNotFound, ErrBreakGlassNoticeFailed and not notify.ErrInvalid. |
| Store adapter helper `appendBreakGlassNamespaceNotice`, step 1 (scope). Callers: `DisableBreakGlassWithNotice` (live) and `replayRevocations` (replay). | The helper calls `n.Validate` on the namespace copy before `appendNotifications`. `Scope.Validate` refuses a namespace scope with an empty ID. This layer does not rely on the read of the namespace. | Row of task 1.1: `NewNamespaceScope("", name)` and a notification in it each fail `Validate` with notify.ErrInvalid. Adapter row of task 1.4 in both dialects, through the `export_test.go` seam, which tests the helper in a disable transaction. The helper gets an empty namespace ID and no read error. It returns notify.ErrInvalid, no notification row exists, and the account stays enabled. The helper writes no audit entry. Live: the handler writes the one audit entry of `servePrincipalChange`, with the outcome `failure`; a task 1.6 row asserts it. Replay: the failed restore writes its failure entry (`pkg/backup/restore_steps.go:1115`). Storetest row 1.12, namespace account: the replayed namespace copy has the scope ID of the namespace. |
| Store replay, step 5 (fail closed) | The replay of a disable of a break-glass row appends the notice in its transaction. | Storetest row: disable in maintenance mode, restore, and exactly one notice in the restored outbox. |
| Store replay, step 1 (restore ID) | The replay parses the restore ID before it appends the notice, and refuses an empty or refused ID. | Adapter rows in both dialects: an empty ID and an ID that `ParseRestoreID` refuses. Each row asserts an error, no notice and no replay entry. Storetest row: a restore through `ApplyStaging` of a journaled break-glass disable fails, and the live data and the outbox do not change. |
| Store replay, step 3 (trace) | The notice and the replay entry name the restore ID and the journal entry ID. | Storetest row: read `restore.id` and `journal.id` on the notice and on the replay entry. |
| HTTP handler, step 1 (boundary) | A failed read of the target, or a kind that `ParseKind` refuses, refuses the disable before the store write. | Rows: the store read fails; the stored kind is `robot`. Each row asserts no stored disable and one failure entry. |
| HTTP handler, step 4 (object check) | Sends a break-glass target to `DisableBreakGlass` and any other target to `DisablePrincipal`. | Rows: a person disable stores no notice; a break-glass disable stores one. |
| HTTP handler, step 5 (fail closed) | Each NEW error answers 500 with its code and writes one failure entry. | Rows: the store fake returns each NEW error. Each row asserts the code, the reason and no stored disable. |

## Diagrams

```mermaid
sequenceDiagram
  participant A as Administrator
  participant H as Disable handler
  participant S as Principal service
  participant D as Principal store
  A->>H: POST /api/server/principals/{id}/disable
  H->>S: GetPrincipal (kind, break-glass flag)
  H->>S: DisableBreakGlass(entry, caller, id)
  S->>D: GetPrincipal(id)
  S->>D: DisableBreakGlassWithNotice(id, entry, notice)
  Note over D: One transaction under the server audit scope lock: read flag, floor guard, disable, count, append notice, add audit changes, append audit entry
  D-->>S: committed, or rolled back with an error
  S-->>H: result
  H-->>A: 200, or 500 with the code
```

## Quality attributes

- Observability: the notice and the audit entry of the disable name the account and the actor. The notice names the working count. A refusal writes a failure entry and a Warn log line.
- Reliability: the disable and its notice commit together. A disable never exists without its notice.
- Security: no free text from the caller or from the record enters the summary.

## Threat model

| STRIDE | Threat | Control |
| --- | --- | --- |
| Spoofing | A caller names another actor. | The actor comes from the session of the request, not from the body. |
| Spoofing | A caller marks an account as break-glass that is not one. | The service and the store read the stored record by stable ID. |
| Tampering | A crafted attribute or name breaks the notice. | The attribute keys are constants. The inputs pass allowlists. The summary is a fixed template. |
| Repudiation | An administrator denies the disable. | The notice and the audit entry name the actor, and they commit together. |
| Repudiation | A disable is stored without its notice. | The store writes both in one transaction. The service and the store refuse every other disable of a break-glass account. |
| Tampering | A caller puts markup in the subject. | The notice holds the stable ID of the actor, never the subject. |
| Information disclosure | The notice leaks account data. | The notice holds the stable ID, the actor and a count. |
| Denial of service | Many disables flood the outbox. | The floor guard limits the disables. The outbox has its own limits. |
| Elevation of privilege | A non-administrator reads the notice. | The recipients are the administrators. |
| Spoofing | A caller with no record claims the bootstrap actor. | The explicit bootstrap check of decision 16. Every other empty kind or missing record is refused. |
| Repudiation | A restore drops the notice of a disable from maintenance mode. | The replay appends the notice with the same dedupe key. |

## Failure modes

All failures roll back. Nothing is stored, and the caller gets an error.

| Failure | Result |
| --- | --- |
| The append to the outbox fails. | The disable and its audit entry are not stored. The caller gets 500 with `principal.break-glass-notice-failed`. A failure entry and a Warn log line exist. |
| The outbox already holds the dedupe key. | The same result as a failed append. |
| The disable write or the audit write fails. | No notice is stored. The caller gets 500. A failure entry exists when the audit store can write it. When it cannot, the Warn log line is the record. |
| A plain disable reaches a break-glass account. | The service or the store refuses it with `ErrBreakGlassNeedsNotice`. Nothing is stored. |
| The floor guard refuses the disable. | No notice is stored. The caller gets the code of the guard. |
| The account is not a break-glass account. | The handler calls `DisablePrincipal`. A direct call of `DisableBreakGlass` is refused with ErrNotBreakGlass. |
| The stored kind of the target is not known, or the read fails. | The disable is not stored. The caller gets 500 or the code of the read error. A failure entry exists. |
| The caller is not the bootstrap token and has an empty kind, or has no record. | The disable is not stored. The caller gets 500 with `principal.break-glass-notice-refused`. A failure entry exists. |
| The namespace of a namespace account has no row. | The error wraps ErrBreakGlassNoticeFailed and namespace.ErrNotFound. The disable is not stored. The caller gets 500 with `principal.break-glass-notice-failed`. |
| The replay notice cannot be appended. | The restore fails and rolls back, as for any replay error. |
| The replay changes a break-glass row and has no valid restore ID. | The replay fails and the swap rolls back. |
| The replay changes a break-glass row of a namespace account, and the restored data has no row for its namespace. | The replay returns an error that wraps ErrBreakGlassNoticeFailed and namespace.ErrNotFound. `ApplyRestoreArea` returns it, and the restore rolls back. No replay notice and no replay audit entry is stored. The live outbox and the live principals do not change. |
| A sink gets the same notice two times after a restore. | Accepted (lead, 2026-12-05). The sink dedupes on the dedupe key. The reference page says so. |
| The store does not meet the port. | A Warn log line at startup. The disable of a break-glass account is not stored. The caller gets 500 with `principal.break-glass-notice-unavailable`. |
