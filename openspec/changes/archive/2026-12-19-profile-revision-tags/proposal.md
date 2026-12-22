Issue: #1006 (part 1 of 4: tags).

## Why

**Persona: Namespace administrator.** A namespace administrator keeps
`payments/aws-prod` as a profile with many revisions. They want a stable name
for a revision that other profiles import, for example
`payments/aws-prod@stable`, and they want to move that name when a new
revision is ready, without a change of each importer. Today a profile has
only `latest`, and a save refuses an import of any other tag. The user path:

1. `PUT /api/dustpan/v1/namespaces/{namespace}/profiles/{profile}/tags/stable`
   with `{"revision": 3}`. Errors:
   - a tag name that is not valid, or `latest`: 400 `profile.invalid`. The one
     command that helps: `GET .../profiles/{profile}/tags` to see the tags.
   - a revision that does not exist: 404 `profile.not-found`. The fix:
     `GET .../profiles/{profile}/revisions`.
   - a move that is a routing change, without `profile:open`: 403
     `profile.routing-change-needs-open`, with the blocks and paths, and a
     denied audit entry. The fix: a grant of a role with `profile:open`.
   - a 33rd tag: 422 `profile.limit`. The fix: `DELETE .../tags/{tag}`.
2. `GET .../profiles/{profile}/tags` and `GET .../tags/{tag}` read the tags.
   `GET .../revisions/stable` reads the revision of the tag.
3. `DELETE .../profiles/{profile}/tags/stable?reason=...` deletes the tag.
4. A save of a profile that imports `payments/aws-prod@stable` resolves the tag
   to its revision. A tag that does not exist answers 400 `profile.invalid`.
5. The docs page `docs/reference/profiles-api.md`, section "Tags", gives each
   route and each answer.

No console screen and no CLI command change in this part.

## Evidence

- (read only) `pkg/profile/store.go` on the base branch: `At` has only
  `Number`, and the port has no tag method:
  `rg -n "Tag" pkg/profile/store.go` answers nothing.
- (read only) `pkg/profile/service_reads.go` `resolveRead` on the base branch
  refuses each tag other than `latest` ("profile %s has no tag %q").
- `rg -n "profile_tags" internal/store` on the base branch answers nothing.

## What changes

- `pkg/profile`: `TagName`, `TagLatest`, `MaxTags`, `ParseTagName`, `Tag`,
  `TagMove`; `At` gets `Tag`; `Store` gets `Tags` and `SetTag`; `Written` gets
  `Tag`; `ReadOptions` gets `Tag`.
- `pkg/profile` service: `Tags`, `Tag`, `SetTag`, with the routing check of a
  tag move, a denied audit entry for a refusal of `profile:open`, an audit
  entry with the revision before and after, and the notification
  `profile.tag-changed`. A save resolves an import of a tag.
- The conformance cases first, then the SQLite and PostgreSQL adapters, the
  table `profile_tags` in both baselines, `backup.Tables`, the portable spec and
  the backup round trip.
- The routes of the tags, the route test with `%2F`, the docs page and an e2e
  step.

## ADR check

- ADR 202 decision 3 (not owner-tagged; Changed by: ADR 222, 224 and 225
  change decisions 6 and 7, ADR 341 changes decision 2; none changes decision
  3; Current rule: this ADR with ADR 222, 224, 225, 341): "`latest` always names
  the newest revision that is not retracted. Nobody moves or deletes it." "A
  profile has at most 32 other tags. A name has 1 to 63 characters of `a-z`,
  `0-9`, `.`, `_` and `-`, and starts with a letter". "A person with
  `profile:write` creates, moves and deletes a tag. Each change writes an audit
  entry, with the revision before and after. A tag move that is a routing
  change also needs `profile:open` (decision 2)". The change does each. The
  part "also when only an import of another profile names the tag" is the taint
  over referrers, out of scope in the issue (it needs the referrer walk).
- ADR 202 decision 2 as changed by ADR 341 decision 1 (owner, 2026-11-07):
  "Any change whose taint reaches a secret source, in any export key, is a
  routing change. ... This holds for a save, a rollback, a tag move and the
  apply of a draft." The tag move uses `RoutingChanges`, which already holds
  the rule of ADR 341. No conflict.
- ADR 203 decision 12 (not owner-tagged; Changed by ADR 210 on decision 12,
  ADR 286, 300, 392, 222, 225 on other decisions; Current rule: this ADR with
  ADR 210, 222, 225, 241, 286, 300, 353, 392, 413): "`GET /profiles/{profile}/tags`
  | `profile:read`" and "`GET`, `PUT`, `DELETE /profiles/{profile}/tags/{tag}` |
  `profile:read`, `profile:write`. A `PUT` creates or moves the tag, whose
  whole body is the revision." The body is `{"revision": N}` with an optional
  `reason`, as each other write of this API takes a reason. "A route test
  checks this for each profile route: it sends a name with `%2F`". Done.
- ADR 145 decision 5 as extended by ADR 203: notifications are events with a
  type in the catalog; `profile.tag-changed` joins `notify.Types`.
- ADR 362 decision 1 and ADR 391 (owner): a stored reference is the stable ID.
  `profile_tags` keys on the profile ID.
- ADR 322: the baseline of each dialect changes in place.
- ADR 250: hostile tables at the store, the service and the HTTP layer.

## Open questions

none

Considered: (1) a new tag and the routing rule: it compares with an empty
document, as a create does, so it fails closed; (2) a delete of a tag is not a
routing change: it points no block anywhere, and an import of a deleted tag
fails at the next save; (3) the body of the `PUT`: `{"revision": N}` with an
optional `reason`, because every other write of the API carries a reason for
the audit entry; (4) a `PUT` to the revision that the tag names already changes
nothing and writes no entry, so a retry is safe; (5) the taint over referrers
when a tag moves is out of scope in the issue; (6) where the notification goes:
the outbox of the sink store, as other notices of the server.
