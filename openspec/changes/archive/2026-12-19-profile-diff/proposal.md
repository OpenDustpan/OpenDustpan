Issue: #1006 (part 4 of 4: diff).

## Why

**Persona: Namespace administrator.** A namespace administrator reviews what
changed between revision 6 and revision 8 of `payments/aws-prod`, or between
two profiles, before they move a tag or roll back. They must see which
secrets changed without seeing a value, unless they may open the profile. The
user path:

1. `GET /api/dustpan/v1/namespaces/{namespace}/profiles/{profile}/diff?from=6&to=8`.
   The answer holds the changed lines and, for each secret path, `changed`,
   `unchanged`, `added` or `removed`, with no value. Errors:
   - no `from`, or a `from` or `to` that is not a revision or a tag: 400. The
     one command that helps: `GET .../profiles/{profile}/revisions`.
   - a profile, revision or tag that does not exist: 404.
   - no `profile:read`: 403 `access.denied`.
2. `?toProfile=payments%2Faws-staging` compares with another profile of the
   namespace.
3. `&showSecrets=true` also answers the values. It needs `profile:open` and a
   fresh sign-in, and writes a reveal audit entry for each side; without them
   it answers 403.
4. The docs page `docs/reference/profiles-api.md`, section "Diff".

No console screen and no CLI command change in this part.

## Evidence

- `rg -n "diff" internal/api/profile/routes.go` on the base branch answers
  nothing.
- `rg -il "myers|unified diff" --type go` on the base branch answers nothing:
  the module has no line diff.

## What changes

- `internal/textdiff`: a line diff (Myers) with a bound on the edits, so the
  time and memory of a diff stay bounded for any document.
- `internal/profilediff`: the diff service. It reads each side through the
  profile service (`profile:read`, and the reveal checks with `showSecrets`),
  compares the secrets in memory in constant time with no reveal, and answers
  the values only with a reveal. It is an internal package, so the public SDK
  surface does not grow.
- The route `GET /profiles/{profile}/diff`, its declaration, the route test,
  the docs page and an e2e step.

## ADR check

- ADR 202 decision 5 (not owner-tagged; Changed by: ADR 222, 224, 225 change
  decisions 6 and 7, ADR 341 changes decision 2; none changes decision 5;
  Current rule: this ADR with ADR 222, 224, 225, 341): "**Diff** compares two
  revisions of one profile or of two profiles of one namespace. It answers the
  change of the text and, for each path of a static secret, `changed` or
  `unchanged`, with no value. With `showSecrets` and `profile:open`, it also
  gives the values." Done. `added` and `removed` name a path that only one side
  has. "The diff also names each block whose `use`, `login` or destination host
  changed ... It compares the evaluated hosts": out of scope in the issue (it
  needs the provider port); the docs say that the diff compares the text.
- ADR 202 decision 1: "A read with `showSecrets` ... needs `profile:open`, as an
  open does ... It writes an audit entry." The diff reads each side with the
  profile read, so the same checks and entries apply.
- ADR 203 decision 12 (Current rule: this ADR with ADR 210, 222, 225, 241, 286,
  300, 353, 392, 413): "`GET /profiles/{profile}/diff` | `profile:read`, and
  `profile:open` with `showSecrets`". Done.
- ADR 272 (the public SDK surface): the new types are in an internal package.
- ADR 250: hostile tables at the diff service and the HTTP layer; the profile
  service checks stay the layer of the reads.

## Open questions

none

Considered: (1) the compare of secrets with no reveal: the server opens both
values in memory and compares them in constant time, so a value set again to
the same text, and the same value in two profiles, answer `unchanged`; no value
leaves, and the buffers are cleared; (2) a diff of a retracted revision: the
text is readable, so the diff works; a reveal of it is refused, as for a read;
(3) the size: documents are at most 256 KiB, and the line diff stops at 1000
edits and then shows each old line removed and each new line added; (4) the
cross-profile side: `toProfile` in the same namespace only; (5) the default of
`to`: `latest`.
