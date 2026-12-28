# One extra preview approval

## Agent decisions

These are implementation choices. They have no separate owner approval.

- Start with one principal in a named class per rule binding. Compare stable
  IDs exactly. Require a current class match for every linked pusher from
  protected base to head. Reject mixed principals even in one class. This
  can withhold an exemption on incomplete history. It keeps reruns, comments
  and commit author text out of identity proof, as in 8e4836437.
- Require explicit trusted policy, the exact namespace, unit, rule, class
  and policy revision, and fresh evidence for the same head. The private
  record in Exemption prevents edits after validation. The caller must
  construct current facts from authorized reads, never decode them from a
  request. No read means no positive evidence. Use the independent checks
  of the parent. Denial wins over waiting, as in
  [IAM policy evaluation](https://docs.aws.amazon.com/IAM/latest/UserGuide/reference_policies_evaluation-logic.html).
  Even a waiver cannot select settings, sign a review or authorize dispatch.
- Keep a visible expiry choice, as in
  [GitHub token management](https://docs.github.com/en/authentication/keeping-your-account-and-data-secure/managing-your-personal-access-tokens).
  Require a positive notice interval from the caller. A short grant can
  need immediate notice. Lapse wins at the exact end, even after downtime.
  Due records repeat until the future writer deduplicates them. Never
  depend on the notice worker for expiry enforcement.
- Keep the reason only in the protected record. Bound it to 512 bytes of valid UTF-8
  text without hidden characters. Refusals carry a fixed code only. The authorized caller
  must scope a refusal to its own target, never to a mismatched row.

## Contract

- `New(r Record) (Exemption, error)` returns ErrInvalid for a malformed
  creation or restored record. All instants are time.Time. End is exclusive.
- `(e Exemption) Check(f Facts, now time.Time) Decision` returns one
  decision with a fixed reason and the record only for a waiver.
- `(e Exemption) Due(now time.Time, lead time.Duration) Event` returns
  a notice, a lapse or no event. The interval is in nanoseconds.
  Neither method returns an error or performs I/O.

## Authority and integration limits

The policy check covers one extra requirement at change.plan. PlanPolicy
must include all other applicable requirements. Pending means wait.
A missing value or failed read blocks the waiver. Verified requires
authenticated pusher evidence for the entire current range. Set it to
false for suspected forgery. Compare both protected base and head.
Use namespace.ParseID and principal.ValidID. Limit the other opaque
IDs to 128 ASCII ID characters. Exclude dots in unit IDs as in
pkg/gate/scope.go. A more restrictive spelling can withhold a waiver.
Do not normalize case, look up a name instead or retry with weaker facts.

At the start of this change, `git grep internal/previewexemption HEAD -- '*.go'`
returned no lines. The manual start in internal/api/jobs/start.go and
the trigger path in pkg/trigger/jobstarter/jobstarter.go cannot use this
helper yet. A retry of a claimed delivery needs new evidence. The immediate
path in pkg/job/dispatch_now.go and scheduled and background reconciliation
in pkg/dustpan/schedules.go and pkg/job/reconcile.go need the same check.
Between evaluation and use, the policy, owner, claim, grant, links, head
or time can change. Bind the decision to the current fence and recheck
all of them before use. A due event can race revocation or renewal.
The writer must check the same binding and deduplicate by grant and event.
Keep the returned record and codes inside the protected boundary.

## ADR check

The [proposal](proposal.md#adr-check) gives the applicable text, owner
tags and current rules for ADRs 413, 418 and 438. ADR 418 decision 4
(owner) requires "Keep all independent requirements." The later
extension in ADR 438 changes decision 5 only.

## Storage decisions by the agent

These choices have no separate owner approval.

- Treat the rows as access data. Follow [ADR 70, decision 7](../../../docs/adr/0070-act-as-reach-idp-groups-and-break-glass.md)
  and the live grant precedent in [ADR 389, decisions 1 and 3](../../../docs/adr/0389-a-restore-that-keeps-the-access-tables-keeps-temp-admins.md).
  Keep live rows unless the restore replaces access. Check each unrevoked
  target against the staged namespace and unit IDs. This can block a restore
  until an administrator revokes an expired grant. Strip development creators
  and recipients. Use the existing [portable format](../../../docs/adr/0042-a-portable-backup-format.md)
  and the [baseline rules](../../../docs/adr/0362-owner-decisions-of-8-november-2026-stable-ids-store-order-mysql-baseline-hashes-and-portable-backups.md).
- Give each creation a random ID. Keep one unrevoked row per exact scope
  and principal. Use a [SQLite partial index](https://www.sqlite.org/partialindex.html)
  and a [PostgreSQL partial index](https://www.postgresql.org/docs/18/indexes-partial.html).
  List expired grants for inspection and lapse processing. Require explicit
  revocation before replacement. This costs a management step and keeps
  an old request from removing a new grant. No timer changes access.
- Store UTC milliseconds. Reject precision loss. Preserve the full protected
  snapshot after revocation. Link it to one success entry by grant ID in
  the same transaction. Keep the free text out of general audit metadata,
  consistent with the [OWASP logging guidance](https://cheatsheetseries.owasp.org/cheatsheets/Logging_Cheat_Sheet.html#data-to-exclude).
  The protected history consumes space. The authorized service must supply
  the refusal audit because only it knows the safe scope and reason.
- The port requires a trusted clock and an operation-specific authority
  check under the fence. Check the current actor for each operation and the
  recipient at creation. Allow management of a disabled recipient's record.
  A list result gives no authority. PostgreSQL holds shared row locks on
  matching dependencies until commit. SQLite uses its fenced transaction.
  A callback cannot make external facts atomic. Recheck authority, time,
  owner, claim and the same grant at use. No caller supplies these facts yet.
