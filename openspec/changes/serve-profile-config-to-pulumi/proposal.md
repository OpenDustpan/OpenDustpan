Issue: #1013. Part of step 4 of the exit test of Milestone 5.

## Why

**Persona: developer.** A developer keeps the config and the secrets of a Pulumi
stack in a profile. The Pulumi CLI reads the list `environment:` of
`Pulumi.<stack>.yaml` from the server. Main has no route for it, so the stack
cannot use a profile, on a workstation or in a job.

The user path:

1. Add `environment: [payments/aws-prod]` to `Pulumi.dev.yaml`.
2. Run `pulumi config`. The CLI shows the keys of `exports.pulumi` and hides each
   secret.
3. Run `pulumi up`. The program reads the config. The state holds each secret as
   ciphertext.
4. In a runner job, the same file gives the revision that the job fixed at its
   start.

Errors that the person may hit, and the command that helps:

| Error | What the CLI shows | The command that helps |
| --- | --- | --- |
| The caller cannot open a profile of the list | `[403]` and the name of the profile that the caller typed. The text is the same when no such profile exists. | A namespace administrator grants `profile:open` with `POST .../grants` |
| A value of `exports.pulumi` is marked never store | `[422]` and the path | `PUT` a revision that gives the value in `exports.files` |
| The stack does not attach the profile (in a job) | `[422]` and the attachment to make | `POST .../profile-attachments` |
| The list names another revision than the job fixed | `[422]`, the fixed revision and the asked revision | Remove the `@` part from the list |
| The list holds `values` or another key | `[400]`: OpenDustpan reads profiles in their own format | Put the values in a profile |

## Evidence

- No route exists. Proof: `git grep -n 'esc/environments' origin/main -- internal pkg`
  prints nothing.
- What the CLI sends, recorded with Pulumi CLI 3.262.0 against a local server that
  writes each request to a file:

  ```text
  POST /api/esc/environments/acme/yaml/check?showSecrets=false
    body={"imports":["payments/aws-prod","shared@stable"]}      pulumi config
  POST /api/esc/environments/acme/yaml/open?duration=2h0m0s
    body={"imports":["payments/aws-prod","shared@stable"]}      pulumi config --open, config get, preview, up
  GET /api/esc/environments/acme/yaml/open/pos-1
  ```

  The body is JSON with the header `Content-Type: application/json`. This answers
  the open item of ADR 209. The versions 3.200.0 and 3.282.0 send the same body. The
  e2e step checks each version of the matrix.
- What the CLI does with a refusal, recorded in the same way:

  | Answer to `yaml/open` | `pulumi config --open` | `pulumi preview`, `pulumi up` |
  | --- | --- | --- |
  | 400 with `diagnostics` | exit 0, no message, the config without the profile | exit 1, prints the summary |
  | 403 with `message` | exit 1, prints the message | exit 1, prints the message |

  So a refusal of a profile has no `diagnostics`. With them, `pulumi config --open`
  would hide the refusal.

## What Changes

- Three NEW routes of the Pulumi Cloud-compatible API: `POST
  /api/esc/environments/{org}/yaml/open`, `GET
  /api/esc/environments/{org}/yaml/open/{id}` and `POST
  /api/esc/environments/{org}/yaml/check`.
- NEW `profile.Service.OpenForPulumi`, `CheckForPulumi` and `ReadPulumiSession`.
  They map `exports.pulumi` to `pulumiConfig`, `exports.variables` to
  `environmentVariables` and `exports.files` to `files`.
- With a job token, the two lists `environmentVariables` and `files` are empty, and
  only the revisions that the job fixed open.
- The pin of a job keeps the tag of the attachment.
- An open session can belong to a job. The owner kind `job` joins `principal`.
- NEW guide `docs/guides/profiles-in-pulumi.md`.

Out of scope:

- The `pulumi env` commands (`open`, `run`, `ls`, `init`, `get`, `edit`). Step 4 of
  the exit test does not use them.
- The proxy session route. ADR 484 keeps it disabled until a real consumer exists
  and the tests of its rules pass. This change adds no route for the job proxy.
- The refusal of the prefix `/api/preview/environments` (ADR 261 decision 2). It
  belongs to the change that adds `pulumi env`.
- The start of Pulumi jobs on a runner. Other pull requests add it (#5716, #5885).
  Until they land, the e2e step uses the token of a job with the CLI, as
  `TestJobTokenRunsPulumi` does.
- The versions of `stack.environments` in the history of a stack. The server keeps
  the update metadata today. No screen or route reads this field.

## ADR check

- ADR 209 decision 5 (owner; ADR 261 names the versions): "The answer maps
  `exports.pulumi` to `pulumiConfig`, `exports.variables` to `environmentVariables`
  and `exports.files` to `files`, each value with `secret` from its mark." "With a
  job token, `environmentVariables` and `files` are empty." "A body of `yaml/open`
  and `yaml/check` holds `imports` only. A body with any other key ... fails with
  `400` and a diagnostic". The change does each. The ADR gives no answer for a
  caller with no grant or for a refused value. The change answers 403 and 422 with
  no `diagnostics`, for the reason under "Evidence".
- ADR 209 decision 3 (owner): "a value marked never store in `exports.pulumi` fails
  the open with `profile.ErrNeverStore` for the consumer `pulumi`." The change does
  this for an open and for a check.
- ADR 209 decision 4 (owner) gives the rule for a job token and a pin: "A `profile`
  with no `@`, or with the tag that the spec recorded for that profile, opens the
  fixed revision." "Any other `@tag` or `@<number>` ... fails with
  `profile.ErrInvalid`". The change uses the same rule for the list of the CLI. The
  pin of a job does not hold the tag of the attachment, so this change adds it.
- ADR 203 decision 3 (extended by ADR 353): "Only the credential that opened a
  session reads it: the same principal, and for a job token the same job." "For a
  job open, it checks that the job is not terminal, and the attachment authority as
  at the open". "A job has at most 100 sessions that did not end".
- ADR 203 decision 4 (changed by ADR 451): "A job open ... opens only the profiles
  that the spec of the job fixed, at the revisions that the spec fixed". The job
  comes from the claim of the job token. The service reads the job again.
- ADR 201 decision 3: later imports win. The list of the CLI merges in list order.
- ADR 462 decision 5 (owner; accepted) gives a job token `yaml/open` and
  `yaml/open/{id}` only. So `yaml/check` refuses a job token.
- ADR 462 decision 2 (owner; accepted) gives a plan no `unit:encrypt`. The
  CLI encrypts each secret of the config before a preview, so a plan of a job stops
  when its profile has a secret in `exports.pulumi`. ADR 462 decision 2 answers the
  question of `unit:encrypt`, see "Open questions".
- ADR 437 (owner; accepted): an approved Pulumi apply runs `pulumi up --plan` with the
  saved plan and a CLI of 3.262.0 or newer. This change adds no promise about an apply:
  the CLI reads the config through the routes of this change at `preview`, `config`
  and `up`. The saved plan can still hold a secret in plain text, as ADR 437 records.
- ADR 261 decisions 1 and 2: the prefix `/api/esc` only, and the e2e matrix.
- ADR 250: the layers and their hostile tests are in `design.md`.
- ADR 322: the baseline changes in place. ADR 362: the session keeps stable IDs.

ADR 462 decision 2 answers the point about `unit:encrypt`. No other conflict.

Open questions: none.

## Decisions

1. May a plan of a job use `unit:encrypt` on its own stack? ADR 462 decision 2
   (accepted) answers no: a plan gets no `unit:encrypt`. ADR 213 decision 2 says: "If the preview needs
   `unit:encrypt`, this decision changes before the code lands." This change keeps
   the refusal, and the guide says to export the secret in `exports.files`. Evidence,
   with a local server that answers 403 to the encrypt route:

   | Pulumi CLI | The profile has a secret | The profile has no secret |
   | --- | --- | --- |
   | 3.200.0, 3.262.0, 3.282.0 | `pulumi preview` prints "validating stack config: [403]" and does not start the preview | The preview starts |

   `design.md` says what a hostile program in a plan gets with the action.

Considered:

1. The root of a session with more than one import. The session needs one data key.
   It uses the key of the first import, and the payload names each profile, so a
   read checks each one. A read fails when any of them is no longer open to the
   caller.
2. Secrets in `yaml/check`. The route decrypts nothing and answers the text
   `[secret]` with the mark. `pulumi config --show-secrets` calls `yaml/open`, so the
   check never needs a value.
3. A profile that is attached but not in the list. The CLI does not ask for it, so
   its `exports.pulumi` does not reach the program. The guide says so. The server
   cannot add it without a hidden rule.
