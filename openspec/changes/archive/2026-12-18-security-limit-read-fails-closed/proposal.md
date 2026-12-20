---
version: 1
---

## Why

**Persona: a site administrator who sets the security limits.** The administrator sets `session.breakGlassMaxLength` to 10 minutes and the removal alert to 3 members in 1 hour. Then a read of the settings fails (a store error), or the reader answers a value outside the bounds.

On main, three places hide this failure:

- `Sessions.BreakGlassMaxLength` (`pkg/session/breakglass.go`) answers `DefaultBreakGlassMaxLength` (1 hour) on a reader error or a value outside the bounds. A break-glass session then lasts 1 hour, not 10 minutes.
- `Service.limits` (`internal/removalalertsvc/removalalertsvc.go`) answers `principal.DefaultRemovalAlertLimits()` (10 members or 20 percent in 15 minutes). The alert then fires later than the administrator set.
- `removalAlertServiceOf` (`pkg/dustpan/localusers.go`) turns the alert off, with no log line, when the store does not implement `principal.RemovalLog`, `removalalertsvc.MemberCounter` or `notify.Outbox`.

None of the three writes a log line, a metric or an audit entry. The administrator cannot see that a weaker limit applies. This is issue #3550.

## What Changes

- Break-glass session limit: a failed read fails closed. `Sessions.BreakGlassMaxLength` returns an error that wraps the new `ErrBreakGlassLimitUnread`. `Authenticate` refuses a break-glass session with `ErrUnauthenticated` (401) while the limit is unknown. The passkey sign-in of a break-glass account answers 503 with the new code `break-glass.limit-unavailable` and sets no cookie. The sessions of other people do not read the limit and are not refused.
- `SetBreakGlassLimit(read, failed)` takes a recorder of a failed read, and refuses a reader with no recorder (`ErrMissingDependency`). The server wiring gives a recorder that writes one ERROR log line with the error and one audit entry (scope `@server`, action `session:break-glass-limit-unread`, object `setting:session.breakGlassMaxLength`, kind `security`, outcome `failure`, fixed reason text). A failed append writes a second ERROR line and counts in `dustpan_audit_append_failures_total`.
- Removal alert limits: a failed read fails closed. `Record` still stores each removal, over the longest window (24 hours), so that an alert can follow when the read works again. It decides no alert, writes one ERROR log line and one audit entry (scope `@server`, action `principal:mass-removal-alert`, object `setting:principal.removalAlertCount`, kind `security`, outcome `failure`, fixed reason text), and returns an error that wraps the new `ErrLimitsUnread`. The sign-in caller then records the failed alert, as before.
- The removal alert that is off for a store without its ports writes one WARN line at start that names each missing port.
- Docs: `docs/guides/break-glass-accounts.md`, `docs/guides/principals-and-groups.md` and `docs/reference/passkeys-api.md`.

Out of scope: any change of the setting bounds, the defaults or the routes.

## Policy

The issue offers two policies: keep the stricter of the stored and the default value, or refuse. No ADR and no owner comment settles the choice (ADR 306 sets the values only). `tempadmin.ResolveSessionLimit` (`pkg/tempadmin/session_limit.go`) is the precedent for the read of a stored security limit: it fails closed and writes a failure audit entry. CLAUDE.md "Security code", step 5, says: "Fail closed. On an error or an unknown value, deny. Write the denial to the audit log." The stricter of the two values cannot be computed when the stored value is unknown, so this change follows the precedent:

- The break-glass limit refuses the session.
- The removal alert decides no alert, and still counts the removals, so that no removal is lost and the failed read is recorded at each removal.

A nil reader (no settings service) keeps the default: then no setting exists, and the default is the effective value that the settings API shows.

The removal alert with no store ports stays off with a WARN line, and does not stop the start. A store of the SDK may leave these ports out. The built-in SQLite and PostgreSQL stores implement them (`TestRemovalAlertOnForTheBuiltInStore`).

## Usability

- The administrator reads the audit log and finds the entry `session:break-glass-limit-unread` or the failure entry of `principal:mass-removal-alert`, with the setting as the object. The break-glass guide and the principals guide name both entries and the one command that helps: `GET /api/dustpan/v1/settings`.
- A person who signs in with a break-glass account gets 503 `break-glass.limit-unavailable`, whose message names the setting and that command.

## ADR check

- ADR 306 (accepted, owner decisions 1 and 2): "The break-glass session limit is 1 hour (owner, 2026-10-18) ... as a setting" and "The mass-suspension alert has settings (owner, 2026-10-18)". Owner-tagged. Changed by: none (`docs/adr/INDEX.md` row 306: "-"). The change keeps both values and both settings. It changes only what happens when the setting cannot be read, which ADR 306 does not state. No conflict.
- ADR 250 (defense in depth), step 5: "Fail closed. On an error or an unknown value, deny. Write the denial to the audit log." The change follows it.

## Open questions

none

Questions considered:

- Refuse, or keep the stricter value? Answered in "Policy": the precedent `tempadmin.ResolveSessionLimit` and step 5 of the security rules.
- Does a refusal of the break-glass session lock out the last path in? Only while the setting cannot be read. The guide tells the operator to read the setting. The static layer can set a valid value.
- Does the count of removals stop during the failure? No. The service counts over 24 hours, the longest window.
- Can the audit entries flood? Each request of a break-glass session reads the limit, and the holder of the session can repeat it. So the audit entries of the failed reads go through a denial limiter of their own, with the window of the shared one: one entry for each window, and the next entry carries the count. This is the rule for a refusal that a caller can repeat. The removal alert writes one entry for each removal call of a sign-in, which the removals of people bound.
