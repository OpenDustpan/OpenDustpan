# Design

## Decisions

1. **One reader for each tool, behind one port.** The handler picks the reader by the tool of the unit. It never parses a plan.
2. **A masked value cannot carry its content.** `PlanValue` has unexported fields. `MaskedValue(reason)` takes no content, so no log line, error or answer can leak a value that the reader masked. `PlanReader` and `PlanRevealer` are two ports. The masked route holds a `PlanReader` only.
3. **Classify, then show.** A value is shown only when the marks of the tool are present, have the shape of the value, and mark no part of it. A value that is equal to a value that the plan marks elsewhere is masked too: OpenTofu 1.12.12 writes a sensitive input of `terraform_data` a second time as `output`, with no mark. The copies of a value count in all parts of the plan that have marks: the changes, the drift, the outputs, the variables, the prior state and the planned values. In one resource, a copy of any length counts, and so does a key of a sensitive map. In the whole plan, only a copy of 4 characters or more counts, or a copy of a whole list or object. Each other case is masked: `sensitive` when the tool marks it, `unclassified` when the server cannot tell. When one side of a path is masked, both sides are.
4. **Check the content before the answer.** The reader reads the part to its end, so that the store checks its SHA-256, before the handler writes a byte.
5. **Attention first.** The changes with `needsAttention` come first over all pages: `delete`, `replace`, `forget`, `move`, `import`, `unknown`, and each change with `movedFrom` or `importing`. A page never hides that a later page holds one.
   A tool can say that a resource does not change while its values say that one does. Then the change has the kind `unknown`, and `toolAction` holds the word of the tool (`no-op` or `same`).
   In a change, unknown values come first, and then the values that the plan does not hold, because they can also be unknown. `unknownValues` counts them before any limit, for the change and for the plan.
6. **The binding comes from the plan record that was read.** The answer has the shape that the approval takes.
7. **Bounded work.** The part is at most 64 MiB. The reader decodes one resource change at a time, with at most 250,000 values. It refuses a document above 5,000,000 values or 100 levels before it decodes it. A node keeps a hash and not the text of a masked or a long value. A summary lists at most 500,000 values and 64 MiB of names, paths and values. A page ends early after 4 MiB of texts, so a page can hold fewer changes than `pageSize`. At most 2 reads for each principal and 4 for the server run at one time. A read ends when its page is encoded, before the write of the answer. So a client that does not read its answer holds its page, and never the plan or a read. At most 4 requests for each principal and 32 for the server are open at one time, and a write has a limit of 30 seconds. A value above 16 KiB answers `omitted` with its size. A change lists at most 200 value paths and counts the rest in `valuesOmitted`.
8. **What Pulumi does not store.** `pulumi preview --json` writes `[secret]` in place of each secret, also with `--show-secrets` (tested on 3.262.0). Such a value has the reason `not-stored`, also in a reveal. The CLI can also write `[secret]` for a secret that is not known before the apply: it does so for `fn::secret` in a Pulumi YAML program (tested on 3.262.0). So the summary lists a `not-stored` value before each known one, up to the limit of 200 values for a change, and the text beside it says that it can also be open. The reader compares the inputs of a resource, because they are what the program asks for and what `pulumi up --plan` checks. The runner must pass `--show-sames` and `--show-replacement-steps`. A preview lists a renamed resource only with the first one. Only with the second one does it list the delete of an old copy that an interrupted replacement left behind, and `changeSummary` does not count that delete. So the reader cannot detect a preview that lacks it. A path starts at the state of the resource (`/inputs/length`), because options such as `/protect` are beside the inputs.

9. **Only the plan of a phase that succeeded.** A tool can write a part of its plan and then fail. The Pulumi CLI 3.262.0 did this for a provider with an invalid property: exit code 1, no diagnostic of the severity `error`, and a document with no changes. So the handler answers `job.plan-not-available` until the plan phase ends with success, and also when it failed. The log of the phase tells why.

## Structure

`plansummary.PlanValue` has unexported fields, and only its constructors make one. The zero value is masked. No structure can prove that a reader classifies each value well, so the conformance suite gives each reader hostile plans and searches the whole summary for the secret.

## Contract

```go
// internal/plansummary
type PlanReader interface {
    Tool() string
    // Errors: ErrPlanFormat, ErrPlanTooLarge, or the error of display.
    Summarize(ctx context.Context, display io.Reader) (UnitSummary, error)
}

type PlanRevealer interface {
    Tool() string
    // The same errors.
    Reveal(ctx context.Context, display io.Reader) (UnitSummary, error)
}
```

`GET /api/dustpan/v1/namespaces/{namespace}/jobs/{job_id}/plan/summary?pageSize=&pageToken=`

- Actions: `namespace:read`, `job:read`, `job:read-plans`. A caller without `job:read` gets 404. A caller without `job:read-plans` gets 403.
- `pageSize` is 1 to 200, with the default 50. The page token binds the plan ID. A token of another plan answers 400 `request.page-token-invalid`.
- `Cache-Control: no-store`.

```json
{
  "planBinding": {"plan": "pln-", "displaySha256": "", "applySha256": "", "stateVersion": ""},
  "tool": "opentofu",
  "revealed": false,
  "createdAt": "2026-12-21T10:00:00Z",
  "expiresAt": "2028-01-25T10:00:00Z",
  "counts": {"create": 0, "update": 1, "replace": 0, "delete": 0, "read": 0, "forget": 0, "move": 0, "import": 0, "unknown": 0},
  "needsAttention": 0,
  "unknownValues": 0,
  "notListed": {"outputs": 0, "drift": 0},
  "changes": [{
    "address": "aws_instance.web",
    "type": "aws_instance",
    "kind": "update",
    "needsAttention": false,
    "values": [{
      "path": "/password",
      "before": {"state": "masked", "reason": "sensitive"},
      "after": {"state": "masked", "reason": "sensitive"}
    }],
    "unknownValues": 0,
    "valuesOmitted": 0
  }],
  "nextPageToken": ""
}
```

`replaceOrder` is `create-first` or `delete-first`, on a replace whose order the tool gives. `movedFrom` is the previous address. `deposed` is the key of an old copy of the resource that a failed replacement left behind: the change is about that copy. A count of `notListed` is missing when the plan does not tell: a Pulumi preview tells neither. `importing` is true on a change that also imports. `toolAction` is the action word of the tool, on the kind `unknown` only. The reasons of a mask are `sensitive`, `unclassified` and `not-stored`. The states of a value are `value` (with `value`), `masked` (with `reason`), `unknown`, `absent` and `omitted` (with `size`, in bytes).

`POST /api/dustpan/v1/namespaces/{namespace}/jobs/{job_id}/plan/reveal?pageSize=50&pageToken=` with `{"plan": "pln-"}`

- Actions: `namespace:read`, `job:read`, `job:read-plans`, `unit:read-secrets`, and a fresh authentication when the installation asks for one.
- It answers the same document with `revealed: true`. A `plan` that is not the stored plan answers 409 `job.plan-changed`.
- The audit entry has the kind `reveal`, the action `unit:read-secrets`, the plan ID as the version, and an empty value path, which is the whole document.

CLI: `opendustpan job plan --namespace <namespace> [--output json] <job_id>`. The command reads each page. It stops with an error when the plan changes between two pages, and when the changes do not match the counts, the order or the marks. The text output has the texts of the plan as ASCII, puts an unusual name in quotes, and prints each space of the plan as an escape. It shows 200 characters of a long value, from the first difference of its two sides. It ends with the counts. So a runner cannot make a text of the plan look like a line of the command, also when a terminal folds the lines. The JSON output has the whole values.

## Layers (defense in depth)

| Layer | Guard | Hostile test |
| --- | --- | --- |
| Handler | Actions of the route row, on the unit of the job | A caller without each action gets no byte of the plan |
| Handler | The body, then a time limit for the body, the actions again and the fresh authentication, then the read, then the audit entry, then the answer | With the setting on, an access token and an old sign-in get no value. A body that takes more than 10 seconds, or that ends after the caller lost an action or after the step is too old, gets no value. A failed append gets no value |
| Reader | Classification, as in decision 3 | Missing marks, marks of another shape, an unmarked copy of a marked value, a duplicate key and a mark above the value show no secret |
| Reader | Size, depth and count limits | A plan above each limit is refused |
| Port type | `MaskedValue` holds no content | The text and the JSON of a masked value hold the marker only |
| Store | SHA-256 at the end of the part | A changed part gives an error and no summary |
| CLI | Quotes, escapes and no space in each text of the plan, and a length limit for a value. A check that the pages hold the whole plan | An address with an escape sequence, with a run of spaces or with letters that look like another line prints in quotes, with escapes |

## Risks

- The summary cannot tell whether a secret property of a Pulumi plan is open. Only the part `plan-apply` could, and no person reads that part.
- A value that the tool does not mark shows in the summary. ADR 102 accepts this ("Consequences"). An unmarked text that only contains a marked value also shows. So does a copy of a marked value below 4 characters in another resource, and a marked value in an address.
- A key of a sensitive map shows in another resource when the program copies it there without the mark, for example with `keys(nonsensitive(...))`. Masking each such key in the whole plan would hide usual names, for example `username`.
- A Pulumi step with the operation `same` and a `[secret]` on both sides is not listed. The preview does not tell whether that secret changes or is open, and each unchanged resource with a secret looks like this.
- A Pulumi preview without `--show-replacement-steps` hides the delete of an old copy, and nothing in the document shows it.
- One read of a large plan can take about 560 MiB, so the server runs 4 at one time. Two principals that read large plans again and again can use all 4. Another person then gets 429 until a read ends.
- Eight principals that do not read their answers can hold all 32 open requests for 30 seconds. One page takes about 16 MiB at most, so a limit on the open requests must stay.
- A fresh authentication for a reveal is a passkey, a second factor or single sign-on, as for an approval. The state reveals also accept a recent password. This change does not unify the two rules.
- The runner is not trusted. A hostile runner can store a plan with no mark on a secret that it holds. It can also print that secret to its log. The binding to the hash and ADR 353 cover a plan that differs from the applied plan.
