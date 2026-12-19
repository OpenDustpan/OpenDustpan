---
rfc: 147
title: An entries API to edit one value of a profile
status: draft
created: 2026-12-18
---

# RFC 147. An entries API to edit one value of a profile

Status: draft.

## Problem

To change one value of a profile, a client must send the whole document. A
script that rotates one database password, or a person who fixes one region,
reads the newest revision, edits the YAML, and saves it again with
`If-Match`. This has costs:

- The client must parse and write YAML and keep the comments and the order of
  keys. Each client does this again.
- The client handles the whole document, also the `$sealed` values of other
  secrets and the blocks of `providers` and `rotators`, when it changes one
  value.
- A tool that knows only one secret (for example a password rotation script
  outside the server) must have `profile:read` on the whole document to make
  the edit.

The first commit of the profiles slice 1 pull request had four routes:
`GET .../profiles/{profile}/entries`, and `GET`, `PUT` and `DELETE
.../profiles/{profile}/entries/{entry}`, with domain code to edit one entry.
The review removed them, because no ADR decides them, and the route table of
ADR 203 decision 12 has no `/entries` route. RFC 5, "Slice 1 deviations",
says that the routes "return in a later slice only after an RFC accepts
them". This RFC is that RFC.

Facts on main today:

- A save is `POST /profiles/{profile}/revisions` with the whole document and
  `If-Match` on the newest revision (ADR 203 decision 12).
- A revision read answers the document and its `entries`, read only.
- An **entry** is a map under `values` whose keys start with `$` (ADR 201
  decision 6). It holds exactly one of `$value`, `$secret` and `$sealed`.
- The server already writes the document again from its tree when the
  document has a `$secret`. Comments and the order of keys stay, and the
  spacing can change.

## Constraints from accepted ADRs

Each option must keep these rules. None of them is decided again here.

1. **Each save makes a revision (ADR 202 decision 2).** A revision never
   changes. A write names the revision that it read, and a write on a stale
   read fails with `profile.ErrConflict` (`412` on the wire).
2. **The routing-change rule (ADR 202 decision 2).** A change of a path in
   the taint set of a block, a change of `providers`, `rotators`, `imports`
   or `exports`, needs `profile:open` as well as `profile:write`. The taint
   follows the referrers. The server decides this from the two documents,
   with no provider call.
3. **The change rule (ADR 202 decision 6).** With a change rule, a save
   becomes a profile draft. A revision exists only after approval and an
   apply. Each principal has at most one open draft for each profile.
4. **The replay rule (ADR 210 decision 6).** Each mutating route takes
   `Idempotency-Key`. The replay record holds a keyed hash of the body,
   never the body, because a body can hold a `$secret` in plain text. When
   the answer of a route holds a secret, a replay answers `409` with
   `request.idempotency-key-replayed-secret`.
5. **The path syntax (ADR 203 decision 12).** `{profile}` is one path
   segment. A name of two segments is sent as one escaped segment with
   `%2F`. No route parses a path by hand.
6. **`pulumi env set --secret` (ADR 209 decision 7).** The Pulumi CLI writes
   an `fn::secret` map into the YAML before it sends it, so the server
   refuses it. The docs show `pulumi env edit` with `$secret`, and the REST
   API, instead.

## Options

### Option A. Do nothing

The whole-document save stays the only write. The CLI of the project can add
a helper (for example `opendustpan profile set <profile> <path> --secret`)
that does the read, the edit and the save with `If-Match` on the client.

- Gives: no new route, no new domain code on the server, no new audit kind.
  All rules above apply with no change, because the write is an ordinary
  save.
- Costs: each client that is not the project CLI does the YAML edit again.
  The client must hold `profile:read` and handle the whole document. Two
  edits of different values at the same time conflict, and the second
  client must read again and retry.

### Option B. Entry routes, each write is a save

Bring back the four routes of the first commit, and define each write as a
save of a new revision:

| Method and path | Action |
| --- | --- |
| `GET /profiles/{profile}/entries` | `profile:read` |
| `GET /profiles/{profile}/entries/{entry}` | `profile:read`, and `profile:open` with `showSecrets` |
| `PUT /profiles/{profile}/entries/{entry}` | `profile:write`, and `profile:open` for a routing change |
| `DELETE /profiles/{profile}/entries/{entry}` | `profile:write`, and `profile:open` for a routing change |

- **A save.** The server reads the newest revision, edits the tree at the
  path, checks the whole result with the rules of a save, and stores a new
  revision. The revision records the principal, the time and the optional
  reason, as each save does.
- **`If-Match`.** A `PUT` and a `DELETE` require `If-Match` with the `ETag`
  of the profile, which names the newest revision. So an edit on a stale
  read answers `412`, as a save does. A variant can accept `If-Match` on
  the `ETag` of the entry (a hash of the entry text) to let two edits of
  different values both succeed. That variant weakens decision 2 ("a save
  names the revision that it read"), so it needs an owner decision of its
  own.
- **The routing-change rule.** The server compares the document before and
  after with the same rule as a save. An edit of a path that no taint set
  holds needs `profile:write` only. An edit of a path that a taint set holds
  (for example a value that feeds `with.url`) needs `profile:open` too, and
  the refusal names the block. The routes edit `values` only. A path under
  `providers`, `rotators`, `imports`, `exports` or `checks` answers `400`,
  so the routes never edit a block directly.
- **The replay rule.** A `PUT` body can hold `{"$secret": "..."}`. The
  replay record holds the keyed hash of the body, as for a save. The answer
  holds the revision number and the entry with `"secret": true` and no
  value, so the answer holds no secret, and a replay answers the stored
  answer.
- **The path syntax.** `{entry}` is one path segment that holds a JSON
  Pointer (RFC 6901) into `values`, escaped as one segment. For example
  `db/password` is sent as `%2Fdb%2Fpassword`. JSON Pointer escapes `/` and
  `~` in a key, so a key with a dot or a slash is not ambiguous. The route
  test sends each form with `%2F` and with a plain `/` (`404`), as for
  `{profile}`. A dotted form (`db.password`) is shorter, but a YAML key can
  hold a dot, so the dotted form needs an escape rule of its own.
- **Drafts.** With a change rule, a `PUT` or a `DELETE` edits the open
  draft of the principal, or makes one on the newest revision. It answers
  `202` with the draft ID. No revision exists until the apply.

- Gives: a small client writes one value with one call, with no YAML on the
  client. A tool can write a value with `profile:write` and never read the
  other values. The server keeps comments and the order of keys in one
  place.
- Costs: four routes, a domain function that edits the tree, route tests,
  docs and an e2e step. A new route family for the console and the clients.
  A batch of edits is many revisions, one for each call.

### Option C. One patch route with a list of edits

Add one operation that takes a list of edits and makes one save:
`POST /profiles/{profile}/revisions` with a body of the form
`{"base": 12, "edits": [{"op": "set", "path": "/db/password", "entry":
{"$secret": "..."}}, {"op": "delete", "path": "/old"}]}`, or a `PATCH` on
the newest revision with JSON Patch (RFC 6902) on `values`.

- Gives: one revision for many edits. One route, so no new route family.
  The same rules as Option B for the routing change, the replay and drafts.
- Costs: a second body form on the save route, or a `PATCH` on a revision,
  which reads as a change of a revision that never changes. JSON Patch has
  `move`, `copy` and `test`, which the server must refuse or support. The
  path is in the body, so the `%2F` rule does not apply.

### Comparison with `pulumi env set`

`pulumi env set <env> <path> <value>` of the Pulumi CLI reads the whole YAML
through the ESC-compatible routes, edits it on the client, and writes the
whole YAML again. So an entries API of the server does not change what the
Pulumi CLI sends, and `pulumi env set --secret` stays refused, because the
CLI writes `fn::secret` (ADR 209 decision 7). An entries API helps the
project CLI, the console, scripts and workflow engines. It does not help the
Pulumi CLI. Option A gives the project CLI the same effect with no server
change.

## Proposal

Option B, with `If-Match` on the `ETag` of the profile only, and with
writes in `values` only. Reasons:

- Each write is an ordinary save, so the rules of revisions, routing
  changes, drafts and replays apply with no new rule.
- The routes are in the shape of the other sub-resources of ADR 203
  decision 12 (`tags/{tag}`, `labels`), so a client learns one shape.
- A client that is not the project CLI does not need a YAML library.

Option C can come later for a batch of edits, if users ask for it. It does
not block Option B.

## Open questions

1. Option A, B or C.
2. With Option B: `If-Match` on the profile only, or also on the entry
   (two edits of different values both succeed)?
3. With Option B: the entry path as an escaped JSON Pointer, or as a dotted
   path with an escape rule?
4. With Option B: may an entry write that is a routing change go through
   the entries routes, or must such a change use the whole-document save?
5. Does `GET .../entries` answer the entries of the newest revision only,
   or take `?revision=` and `?tag=` (after tags ship)?

## Checklist

- [x] Tolerates asynchronous replication between installations: each namespace writes only its own half, under its own fence, and no write waits for another installation (ADR 248 decisions 3, 6 and 9). Each option writes a revision of one profile in one namespace, under the fence of that namespace, as a save does.

## Outcome

Empty until the RFC is accepted (link the ADR) or dropped (say why).
