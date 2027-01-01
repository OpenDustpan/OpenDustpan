## Context

The proposal gives the recorded requests of the CLI and the decisions that apply.
`Service.Open` opens one root profile for a principal and answers values by path.
`Service.OpenForJob` opens the pins of a job and answers files, variables and the
OpenTofu values. The CLI needs a third answer: the exports of a list of profiles.

## Decisions

### One computation of the exports

`jobEval` already merges the exports of a list of roots, with the marks of each
leaf and with a mask for each text that an expression makes from a secret. The
Pulumi open uses it too. It adds no second merge.

- For a principal, the roots are the imports of the list, at the revision that
  each name gives now. `authorize` checks `profile:open` on each profile before the
  open decrypts it.
- For a job, the roots are pins of the job. The rules of `openPins` apply: the
  authority of each attachment, the retraction and the fixed revisions.

The two sources make a value of the unexported type `pulumiRoots`. Only
`rootsOfCaller` and `rootsOfJob` make one, and each does its checks first. The
computation takes `pulumiRoots` only, so no caller can compute a list that nobody
checked.

### An import of a job

| The list names | The answer |
| --- | --- |
| A profile with no `@` that an attachment of the job fixed | The fixed revision |
| The same profile with the tag of the attachment | The fixed revision |
| The same profile with the number of the fixed revision | The fixed revision |
| The same profile with another tag or number | 422 `profile.invalid`, with both revisions |
| A profile that no attachment fixed as its root, also when another pin imports it | 422 `profile.not-attached`. The text names the profile of the list and the route that attaches it. It is the same when no such profile exists. |

Two attachments can fix the same profile at two revisions. Then a name with no `@`
is not clear, and the open refuses it and names both revisions.

### The session of a job

`SessionOwner` gets the kind `job`, with the ID of the job. `NewSession`, the store
and the baseline each check the kind. A read compares the kind and the ID, so a
principal whose subject is the text of a job ID reads nothing.

The person who started a job cannot read the session of the job, and one job cannot
read the session of another job. Each read by a job checks again that the job is
live, that its phase is the phase of the open and that each authority holds. A read
that fails a check deletes the session and writes a denied entry.

The phase is in the sealed payload. An apply phase never reads the session of the
plan phase.

### Answers

- `pulumiConfig` holds the maps, the lists and the scalars of `exports.pulumi`. A
  key with no `:` belongs to the project, as in `Pulumi.<stack>.yaml`. The server
  does not change a key.
- A secret leaf has `"secret": true`. A text that an expression makes from a secret
  has the mark too.
- `yaml/check` refuses a job token and decrypts nothing. A secret leaf is `"[secret]"` with the mark. A leaf
  that an expression computes from a secret is the same.
- `exprs` and `schema` are empty objects.
- A refusal of a profile has no `diagnostics`, because `pulumi config --open` drops
  the answer 400 with `diagnostics` and exits 0. The one exception is a body with a
  key that is not `imports`: ADR 209 decision 5 asks for a diagnostic there. The
  `message` of that answer has the same text.

### Files and variables for a person

The CLI writes each file of `files` to a temporary file and does not delete it. The
guide says so, next to the example with `exports.files`.

## Layers of security

| Input | Boundary | Service | Store or answer |
| --- | --- | --- | --- |
| The body | At most 64 KiB, one document, only `imports`, 1 to 32 texts, no alias, no unknown key | `ParseRef` for each import again, 32 at most | placeholders in SQL |
| `duration` | An allowed form, 1 minute to 12 hours | `checkDuration` again | `NewSession` checks the end |
| The session ID | `ParseSessionID` | `ParseSessionID` again | the primary key with the namespace |
| The caller | the wrapper signs in and refuses a caller with no access to the namespace | `profile:open` for each profile, or the pins and the authorities of a job | the owner in the `WHERE` of the read |
| The job | the claim of the job token | the service reads the job and its phase again | the owner kind `job` |
| The answer | `Cache-Control: no-store` | at most 4 MiB, 10 seconds of compute | no value in a log, an error or an audit entry |

Each cell has a hostile test that calls its layer directly.

The routes do not check `profile:open` in the wrapper. A list names more than one
object, and the body holds it. So each route has a check of its own that runs before
the handler and writes the denial, as the attachment routes do. The route test holds
an exact list of the routes with such a check.

## What `unit:encrypt` gives to the code of a plan

This section records the evidence of the question that ADR 462 decision 2 answers.
Nothing in this change depends on it yet.

- It gets ciphertext of a text that it already has, for the stack of its job. The
  ciphertext does not open in another stack (`TestCiphertextIsBoundToItsScope`).
- It opens no value. A plan that ADR 213 decision 2 refuses `unit:decrypt` still
  gets no secret.
- It writes no state, no checkpoint and no config. It can cause one write: the first
  encryption of a stack makes the data key of that stack. The first apply makes the
  same key.
- The encrypt routes write no audit entry.
- It can use memory. The server limits the bytes of a batch and not the number of
  values. A body of 8 MiB with 3,000,000 empty values made about 500 MiB of live
  memory in a measurement. Each holder of `unit:encrypt` can do this today. A limit
  on the number of values must land before a plan gets the action.

## Contract

```go
// PulumiOpen is the input of OpenForPulumi and CheckForPulumi.
type PulumiOpen struct {
	Namespace namespace.Name
	Imports   []string
	// Duration is the life of the session. Zero means DefaultSessionDuration.
	Duration time.Duration
	// Job is the live job of a job token. Nil means a principal.
	Job *JobOpen
}

// PulumiLeaf is a scalar, a list or a map of the config.
type PulumiLeaf struct {
	Value  any // string, bool, float64, nil, []PulumiLeaf or map[string]PulumiLeaf
	Secret bool
}

// PulumiValues is what the Pulumi CLI gets.
type PulumiValues struct {
	Config    map[string]PulumiLeaf
	Variables map[string]PulumiLeaf
	Files     map[string]PulumiLeaf
}

func (s *Service) OpenForPulumi(ctx context.Context, a *Actor, in PulumiOpen) (Opened, error)
func (s *Service) CheckForPulumi(ctx context.Context, a *Actor, in PulumiOpen) (PulumiValues, error)
func (s *Service) ReadPulumiSession(ctx context.Context, a *Actor, ns namespace.Name, id string, job *JobOpen) (PulumiValues, error)
func JobOwner(id string) SessionOwner
```

Errors: `ErrInvalid`, `ErrNotFound`, `ErrNotAttached` (NEW), `ErrNeverStore`,
`ErrFinal`, `ErrReference`, `ErrImportCycle`, `ErrProvider`, `ErrRetracted`,
`ErrAttachmentAuthority`, `ErrSecretVariable`, `ErrLimit` and `identity.ErrDenied`.

| Route | Answer | Errors |
| --- | --- | --- |
| `POST /api/esc/environments/{org}/yaml/open?duration=2h0m0s`, body `{"imports": ["payments/aws-prod@3"]}` | 200 `{"id": "pos-..."}` | 400 body or duration, 403 denied, 413 too large, 422 refused, 503 busy |
| `GET /api/esc/environments/{org}/yaml/open/{id}` | 200, the shape below | 403, 404 |
| `POST /api/esc/environments/{org}/yaml/check?showSecrets=false`, the same body | 200, the shape below | as `yaml/open` |

```json
{
  "exprs": {},
  "properties": {
    "pulumiConfig": {"value": {
      "aws:region": {"value": "eu-west-1"},
      "payments:dbPassword": {"value": "...", "secret": true}
    }},
    "environmentVariables": {"value": {}},
    "files": {"value": {}}
  },
  "schema": {}
}
```

An error has the shape of this API: `{"code": 422, "message": "..."}`. Each time in
the API is a Go duration text, as the CLI sends it.

Schema: `profile_open_sessions.owner_kind` accepts `principal` and `job` in both
baselines. No column is new. The table stays out of the backup.

The audit entry of an open has the kind `access` and the action `profile:open`, with
the consumer `pulumi`, each profile and revision, and the session ID. For a job it
also has the job, the phase, the attachments and the authorities. A check writes the
same entry with the consumer `pulumi-check`.
