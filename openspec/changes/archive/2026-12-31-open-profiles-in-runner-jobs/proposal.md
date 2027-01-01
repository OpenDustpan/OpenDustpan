Issue: #2525. Part of the milestone 5 exit test, step 4 ("Profiles").

## Why

**Persona: platform engineer** (a namespace administrator). The engineer keeps
the cloud region and a database password in the profile `payments/aws-prod`, and
wants each job of a workspace to read them. Today no job can read a profile:

- no route attaches a profile to a unit;
- the planner starts each job with no profile;
- the launcher refuses each tool step that names a profile.

The user path after this change:

1. `POST /api/dustpan/v1/namespaces/{namespace}/profile-attachments` attaches a
   profile to the namespace, a collection or a unit. The errors:
   - no `profile:open` on the profile, or on a profile that it imports: 403
     `access.denied`. The fix: a grant of a role with `profile:open`.
   - no `profile:attach` or no `unit:manage`: 403 `access.denied`.
   - an unknown profile, tag, unit or collection: 404. The one command that
     helps: `GET .../profiles` or `GET .../units`.
   - the same profile twice on one object: 409 `profile.conflict`.
2. `POST .../jobs` starts a plan. The answer names each profile and the fixed
   revision. The errors:
   - the ref of the job is not a protected branch: 409
     `job.secrets-withheld`. The fix: start the job from a protected branch.
   - the job names a repository that the settings of the unit do not name: 409
     `job.secrets-withheld`. The fix: start the job with no
     `location`, or set the code location of the unit first when it has none.
   - the attachment authority lost an action: 403
     `profile.attachment-authority`. The error names the attachment and the
     action. The one command that helps: `POST
     .../profile-attachments/{attachment}/reauthorize`.
3. The runner runs the tool with the files, the variables and the OpenTofu
   variable values of the profile. The job log shows `[masked]` for each secret.
4. The engineer saves a new revision. The next job reads it. A job that already
   started keeps its revision.

The docs page `docs/guides/profiles-in-jobs.md` walks this path. The console and
the CLI do not change.

## Evidence (main at 6726d8f)

- `rg -n 'profile-attachments' internal pkg --glob '*.go'` answers nothing.
- (read only) `pkg/dustpan/jobservice.go`, `jobPlanner.Plan` returns
  `Profile: ""` for each job.
- `pkg/launcher/run/step.go`, `refuseStep`: "this launcher release cannot deliver
  the credentials of profile".
- `internal/api/runnerapi/session_credentials.go`, `credentials` answers
  `Files: nil`.

## What changes

- `profile.Attachments`, a new port with its conformance suite, and the SQLite
  and PostgreSQL adapters.
- The routes of ADR 203 decision 12 for attachments, and the actions
  `profile:attach` and `profile:open` on them.
- The job spec holds the profiles at fixed revisions, in place of one name.
- `profile.Service.OpenForJob`: an open with the consumer `launcher`.
- The credentials route answers the files, the variables and the OpenTofu values
  of the profiles. The launcher writes them and masks each secret.
- A delete of a profile that an attachment or a running job names is refused.
- A job of a unit with an attachment starts only from the repository of the settings
  of the unit. No ADR asks for this rule. `design.md` gives the attack.

Not in this change:

- Provider blocks and the renew route (ADR 203 decision 7). An open of a profile
  with a provider block still fails with `profile.ErrProvider`.
- `exports.pulumi` and the `api/esc` paths of ADR 209 decision 5. The next change
  builds them. No runner runs the Pulumi CLI on main (`checkRunnerTool`). Files
  and variables do not depend on the tool.
- The evaluation of the gate `profile.open` (#1035). Until then an enforced gate
  refuses the job, and does not make it wait (ADR 300 decision 2).
- The setting `reviewRequestPlans.profiles` (ADR 405).
- The check of `$type` after the merge (ADR 201 decision 10). No open on main has it.
  A computed value of another type reaches the job. #5841 holds it.
- Attachments that the server makes for a blueprint, the daily authority check and
  its notification.
- The filter `authority=invalid` of the list (ADR 203 decision 4). A job start and an
  open name an invalid authority.
- The access of a computed value in the read of a revision, and the flags of an entry
  (ADR 413, #4788). A flag gives nothing in this change: an unprotected ref opens no
  profile, and no review unit applies on a runner.
- An apply and a destroy on a runner. Main starts plans and drift checks only
  (`checkPlanRequest`). Service and launcher tests cover the access `write` and the
  flags of `apply` and `destroy`. The e2e step covers a plan.

## ADR check

- ADR 203 decision 5 (not owner-tagged; changed by ADR 222, 225 and 300 for the
  open rule only): "A **profile attachment** names a profile, an object (a
  namespace, a collection or a unit, ADR 51 decision 8), a revision tag (`latest`
  by default) and a position." "They merge as imports do: a later one wins." "At
  the start of a job, the server resolves the attachments of the unit to fixed
  revisions and stores them in the spec". The change does each.
- ADR 203 decision 4 (not owner-tagged):
  "A job open ... opens only the profiles that the spec of the job fixed, at the
  revisions that the spec fixed." "The server checks the authority again at each
  open of a job". The change checks at the job start and at each tool step.
- ADR 451 (owner; changes ADR 203 decision 4 for the source of the job): the server
  takes the job from the live claim of the job session. "The server checks the claim
  and the job again after the open." The credentials route does both.
- ADR 484 (owner; extends ADR 451 to a proxy session): a proxy session takes the job
  from its live claim too. This change adds no proxy session route, and that route
  stays disabled per ADR 484. The runner credentials route takes the job from the job
  session alone.
- ADR 203 decision 6 (extended by ADR 413): `exports.files`, `exports.variables`
  and `exports.opentofu` reach the runner. "The plan phase opens with the access
  `read`, and the apply phase with `write`."
- ADR 405 decision 1 and ADR 409 decision 1 (owner): "An unprotected ref, or a
  start by hash or file set, opens no profile under `none`." The setting does
  not exist on main, so its default `none` applies to each job. The error of ADR
  405 names this setting. The error of this change does not, until the setting
  exists.
- Another branch or commit of the repository of the unit: ADR 409 decision 1
  decides this case. "The ref decides for every source kind. An unprotected ref, or a
  start by hash or file set, opens no profile under `none`." The code of a protected
  branch counts as reviewed, so it can read the secrets. This holds for each directory
  of that branch.
- Another connection or repository (lead, 2026-12-22): no ADR has this rule. The start
  and each open refuse the job. Without the rule, the ref rule of ADR 409 decision 1
  has no effect: a caller names their own repository, and its branch `main` has the
  name of a protected branch. The layer of the job start adds the rule to the catalog of
  code rules (`docs/reference/code-rules.md`).
- A change of the location of a covered unit (lead, 2026-12-22): no ADR has this rule.
  The change needs the profile actions of an attach, and the server keeps the approved
  location. ADR 203 decision 4 accepts that a person who can make a unit in an attached
  collection gets the profile, so such a person can set the first location of a unit.
- ADR 413 decisions 1, 2 and 6: a plan never gets a write-only secret, and an apply
  gets no read-only one. The phase of the live claim decides. The open does not decrypt
  a secret that the phase does not get, and leaves out each file that needs one. The start and the open refuse
  a variable of OpenTofu that needs a secret with an access, because the saved plan carries
  it to the apply. This is stricter than the ADR for a job that only plans.
- ADR 201 decisions 3, 4 and 12: the merge, the own tree and the marks. `design.md`
  applies them to the attachments of a job.
- ADR 300 decision 2 and ADR 225 decision 10: a job of a unit with an open rule
  waits. The server cannot evaluate the rule yet (#1035), so this change refuses the
  job. No profile opens without its gate.
- ADR 300 decision 8: "A job with no profile may run." A unit with no attachment
  behaves as today.
- ADR 201 decision 9: a secret in `exports.variables` is refused. ADR 209
  decision 3: a value marked never store in `exports.opentofu` is refused.
- ADR 362 decision 1 (owner): each stored reference is a stable ID.
- ADR 322: the baseline changes in place.
- ADR 250: the layers and their hostile tests are in `design.md`.

No conflict.

## Open questions

none

Considered:

1. The error for a job on an unprotected ref. ADR 405 names `job.ErrSecretsWithheld`
   for "a plan that needs a credential". The server cannot know if a plan needs
   one, so a unit with an attachment needs it. A silent start with no profile
   would be a hidden rule.
2. The authority of an attachment: the stable principal ID, as `job.StartedByID`
   is. A new principal with the same subject is another principal.
3. A position that two attachments of one object share: refused with 409, so the
   merge order never depends on a hidden rule.
4. A retracted revision at job start: the open refuses it on main
   (`refuseRetracted`), and the start does the same.
5. The second pass of `openspec/project.md` by a model of another provider was not
   possible in this session. An independent review reads the change instead.
