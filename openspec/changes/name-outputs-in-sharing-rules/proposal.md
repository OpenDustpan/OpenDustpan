Issue: #4123. Part of the milestone 5 exit test, step 13 (output sharing in both directions).

## Why

**Persona: namespace administrator.** The administrator shares the outputs of the
workspace `network` with the stack `app`. The stack needs only `vpc_id`. Today a rule
shares each root output that is not secret, also one that somebody adds later. The
administrator cannot limit the rule, and cannot say that a secret output is shared.

The user path after this change:

1. **API.** `POST /api/dustpan/v1/namespaces/{namespace}/units/{unit_id}/sharing-rules`
   with `{"consumer": "pulumi:acme/app/prod", "outputs": ["vpc_id"], "secretOutputs": ["db_password"]}`.
   The answer shows the names, and says which one is a secret and which one the state
   does not have now.
2. **API.** `GET` on the same path shows the same facts for each rule.
3. **API.** `PUT .../sharing-rules/{rule_id}` changes the names. The rule never stops to
   exist between two versions.
4. A job of `app` reads the outputs of `network` and gets `vpc_id` only.
5. **Docs page.** `docs/guides/output-sharing.md` walks this path.

| Error the person may hit | Answer | The command that helps |
| --- | --- | --- |
| A name that is empty, too long, in both lists, or two times in one | 400 `request.body-invalid`, with the name of the field | `GET .../units/{unit_id}/outputs` |
| No `unit:manage-sharing` on the producer | 403 `access.denied` | `GET .../sharing-rules` |
| A `PUT` with an old `ETag` | 412 | `GET .../sharing-rules/{rule_id}` |

## Evidence (main at 92e59b03)

- `go doc ./pkg/outputshare Rule`: `CreatedAt`, `ID`, `CreatedBy`, `Producer`, `Consumer`.
  A rule has no output.
- `go doc ./pkg/outputshare Store`, `Find`: "Of several matches it returns the one with the
  lowest ID." With names in a rule, this answer would hide the names of the other rules.
- `internal/api/tfe/output_read.go`, `authorizeOutputRead`: `if _, err :=
  h.outputs.CheckRead(...)`. The TFE-compatible API drops the decision, so it would answer
  an output that the rule does not share.
- `rg -n 'MethodPut' internal/api/inventory/sharingrules.go` answers nothing. A change of a
  rule needs a delete and a save, and a job between them gets 403.

## What changes

- A sharing rule can limit the plain outputs that it shares, and can name secret outputs.
- When more than one rule covers a read, the job gets the union of what they share.
- Each route that answers outputs to a job of another unit applies the names.
- A job no longer sees the name of a secret output that no rule names. On main it gets the
  name and the mark. It can also probe for such a name: 403 for a secret, 404 for an
  unknown name.
- NEW `PUT` and `GET` on one rule, with an `ETag`.
- The answer of a rule shows each name with its present state.

Not in this change:

- **The value of a secret output still reaches no job.** A rule can name a secret output,
  and a job then gets its name and its secret mark. The change that delivers the value
  waits for a decision of the owner on ADR 393 decision 6. The answer and the guide say so.
- A reader of another namespace, a linked unit, and the access review (ADR 393 decisions 4
  and 7).
- The console page.

## ADR check

- **ADR 393 decision 5** (owner): "By default, a rule shares each root output that is not
  secret, also an output that someone adds later. The producer can limit a rule to chosen
  fields. A secret output is shared only when the rule names it." The change does each.
- **ADR 393 decision 6** (owner): each shared secret is encrypted to the key of the reader.
  This change sends no secret value, so it does not touch the decision.
- **ADR 273 decision 5** (not owner-tagged; ADR 286 changes words, ADR 391 changed decision 3,
  ADR 393 superseded decision 3 and changed decision 5 for another namespace only): "The job
  gets the intersection of the two checks, never more." The names limit check 1. Check 2 stays.
- **ADR 391 decision 2** (ADR 393 supersedes decisions 1 and 3 for output sharing, ADR 424
  extends decision 2) and **ADR 362 decision 1** (owner; extended by ADR 424): a stored
  reference to an entity is its stable ID. ADR 393 says it for this case: "A rule never stores a
  name for a match". That sentence is about the reader. An output of a state has no ID, and
  "chosen fields" of ADR 393 decision 5 can only be names. So the rule stores the name of an
  output, and the stable ID of each unit and collection, as before.
- **ADR 322** (changed by ADR 325, 326 and 362): "until the first tag, each dialect keeps one
  numbered baseline. A change to the schema edits it in place."
- **ADR 250** (owner; see the ADRs 382 and 396 in its list "Changed by"): the layers and one hostile test for each are in `design.md`.

No conflict.

## Open questions

none

Considered:

1. One list or two. With one list, a plain output that turns secret would stay shared, because
   the rule names it. With two lists, it stops at once until a person puts it in
   `secretOutputs`. So a person always decides that a secret is shared. This is stricter than
   the words of ADR 393 decision 5 and does not contradict them.
2. A name that the state does not have. The save accepts it, because a rule can come before the
   first apply. The answer shows `not-found` (lead, 2026-12-22).
3. The state of a name tells a fact of the state. A caller with `unit:manage-sharing` and no
   `unit:read-outputs` gets `unknown` for each name.
4. A rule of a collection or a namespace covers many units. The answer gives no state for its
   names, because each unit can have another one.
5. A secret that a rule names today and that a later release delivers. The answer says that the
   value is not delivered yet, and the save is the consent of the producer. The later change
   names this in its release note.
6. The second pass of `openspec/project.md` by a model of another provider was not possible in
   this session. An independent review reads the change instead.
