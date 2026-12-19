Issue: #1006 (part 3 of 4: rollback and retract).

## Why

**Persona: Namespace administrator.** A namespace administrator finds that
revision 7 of `payments/aws-prod` holds a secret in a plain value. They want
to go back to the document of revision 6 at once, and make sure that nobody
opens, imports or tags revision 7 again. The user path:

1. `POST /api/dustpan/v1/namespaces/{namespace}/profiles/{profile}/rollback`
   with `If-Match` and `{"revision": 6}`. It saves the document of revision 6
   as revision 8. Errors:
   - the newest revision, a revision that does not exist or is retracted: 400
     `profile.invalid`. The one command that helps:
     `GET .../profiles/{profile}/revisions`.
   - a routing change or a new read without `profile:open`: 403, with a denied
     audit entry. The fix: a grant of a role with `profile:open`.
   - a stale `If-Match`: 412. The fix: `GET .../profiles/{profile}`.
2. `POST .../profiles/{profile}/revisions/7/retract` with
   `{"replacement": 8, "reason": "..."}`. Errors:
   - no reason, the newest revision, a retracted replacement: 400
     `profile.invalid`; a retract of the newest revision says "roll back
     first".
   - a tag move that is a routing change without `profile:open`: 403
     `profile.routing-change-needs-open`.
   - a revision that is retracted already: 409 `profile.conflict`.
3. `GET .../revisions/7` answers the text with `retracted`. A read with
   `showSecrets`, an import of `payments/aws-prod@7`, a tag on 7 and a rollback
   to 7 answer 400.
4. The docs page `docs/reference/profiles-api.md`, sections "Rollback" and
   "Retract".

No console screen and no CLI command change in this part.

## Evidence

- (read only) `pkg/profile/service.go` on the base branch has no rollback and
  no retract: `rg -n "Rollback|Retract" pkg/profile` answers nothing.
- `rg -n "profile_retractions" internal/store` on the base branch answers
  nothing.

## What changes

- `pkg/profile`: `Retraction`, `Retract` with `Check`; `Revision.Retracted`;
  `RevisionStore.Retract`. A tag never names a retracted revision.
- Service: `Rollback` (a save of an earlier document) and `Retract`; a
  retracted revision is refused by the import resolution, the tag write, the
  rollback and a reveal. The notification `profile.revision-retracted`.
- The conformance cases first, then the memory store, SQLite and PostgreSQL,
  the table `profile_retractions` in both baselines, `backup.Tables`, the
  portable spec, the dev strip decision and the backup round trip.
- The routes, the docs page and an e2e step.

## ADR check

- ADR 202 decision 5 (not owner-tagged; Changed by: ADR 222, 224, 225 change
  decisions 6 and 7, ADR 341 changes decision 2; none changes decision 5;
  Current rule: this ADR with ADR 222, 224, 225, 341): "**Rollback** saves the
  document of an earlier revision as a new revision. It is a save, so the rules
  of decision 2 apply" and "**Retract** marks a revision that nobody can open
  or import. Its tags move to the replacement that the request names, or to the
  newest earlier revision that is not retracted. `latest` is never retracted,
  so to retract the newest revision, a person rolls back first. A retract
  needs a reason, and writes an audit entry." The change does each. "under a
  change rule it is a draft (decision 6)": no change rule exists yet; the
  drafts are a later slice. "The state of each rotator stays the current
  state": no rotator exists yet.
- ADR 202 decision 2 as changed by ADR 341 decision 1 (owner, 2026-11-07):
  "This holds for a save, a rollback, a tag move and the apply of a draft."
  The rollback runs the routing check of a save. A retract moves tags, so a
  move that is a routing change needs `profile:open` (decision 3: "A tag move
  that is a routing change also needs `profile:open`").
- ADR 202 decision 3: "`latest` always names the newest revision that is not
  retracted." The newest revision is never retracted, so `latest` stays
  `Profile.Latest`.
- ADR 203 decision 12 (Current rule: this ADR with ADR 210, 222, 225, 241, 286,
  300, 353, 392, 413): "`POST /profiles/{profile}/revisions/{rev}/retract` |
  `profile:manage`", "`POST /profiles/{profile}/rollback` | `profile:write`".
  Done.
- ADR 391 and ADR 362 decision 1 (owner): the retraction keys on the profile
  ID and revision numbers.
- ADR 322 and ADR 250 as for the parts before.

## Open questions

none

Considered: (1) the error of a retract of the newest revision: 400
`profile.invalid` that says "roll back first", the one action that helps; (2)
a retracted revision stays readable as text with `profile:read`, because the
ADR says nobody can open or import it, and a reader needs the history; a
reveal is an open, so it is refused; (3) a rollback to a retracted revision is
refused, because it would bring back the text that the retract removed from
use; (4) a retract that moves no tag needs no `profile:open`, because no
pointer changes; (5) `If-Match` on a retract is optional, as on a delete; (6)
the error codes reuse `profile.invalid` and `profile.conflict`, so no new code
is needed.
