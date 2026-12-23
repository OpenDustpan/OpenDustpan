# Resolve execution settings

Related to #4843 and [RFC 145](../../../docs/rfc/0145-one-environment-per-operation.md).

## Why

Priya is an application engineer. She wants an existing OpenTofu project to
run on the runner pool of her team with no extra file, and later with
custom commands.

1. **API.** She reads `GET /api/dustpan/v1/namespaces/acme/units/{unit_id}/settings`.
   The answer shows each effective execution setting and its origin: the tool
   default, the unit, the profile with its ID and revision, or the file on the
   pinned branch. If the selected source cannot be read, a start of a job
   fails with 409 and the error names the source, for example "The execution
   settings profile prof-7 revision 4 cannot be read. Run GET
   /api/dustpan/v1/namespaces/acme/units/{unit_id}/settings to see the
   selected source."
2. **API.** She wants to select the repository with
   `PUT /api/dustpan/v1/namespaces/acme/units/{unit_id}/settings`. The current
   PUT requires read access and `unit:manage` (`internal/api/settings/routes.go`).
   The refusal for a reader without permission is 403 with an audit entry. The
   source and the pinned branch also need `unit:define-steps`. The refusal names
   the missing action. The preview mode needs only `unit:manage` (ADR 438).
3. **CLI.** She checks that the pool exists with
   `opendustpan runner pools list --namespace acme`.
4. **Docs page.** `docs/guides/runners.md` gets a section "Execution settings"
   with the fields, the sources and each error.
5. **Console.** The unit settings page shows the same effective values and
   origins as the API.

## What changes

The owner decided the following points on 19 December 2026 in #4843.
The [final correction](https://github.com/OpenDustpan/OpenDustpan/issues/4843#issuecomment-7871880190)
limits the preview choice to execution settings.

- Each unit selects one source for execution settings: the tool default, a
  profile or a repository file. Never merge sources or substitute a missing
  source.
- The source of the gate and approval rules is a separate choice (ADR 411). A
  change of its own adds it, because no decision gives the format of a rule
  file. Until then the server uses the stored rules of the gates, as now.
- A block can name an image. The server refuses the start until the change for
  the Kubernetes dispatch gives the image to the runner and adds the image
  limits of a pool.
- [Pin the settings branch](https://github.com/OpenDustpan/OpenDustpan/issues/4843#issuecomment-7871796656).
  The default pin is the protected branch. For a preview, the unit can also
  allow [settings from the branch under review](https://github.com/OpenDustpan/OpenDustpan/issues/4843#issuecomment-7871835776).
  Rules always come from a trusted profile or the protected branch.
- Show each [effective setting and its source](https://github.com/OpenDustpan/OpenDustpan/issues/4843#issuecomment-7871853177)
  in the API. Audit each change.
- [Limit each settings document to 64 KiB](https://github.com/OpenDustpan/OpenDustpan/issues/4843#issuecomment-7871862151).
  Refuse an operation start if the unit still stores custom steps and selects
  another settings source. Name the unit and give one command to move the
  steps into its profile. Never move them automatically.

On 21 December 2026, the owner [answered finding 1 in item 1](https://github.com/OpenDustpan/OpenDustpan/issues/4843#issuecomment-7911121388).
Some forge plans do not offer branch protection. The unit setting
"require a protected branch" for pinned execution settings defaults to off.
The API shows its effective value and whether the pinned branch is protected.
Gate and approval rules still come only from the trusted source.

## Impact

Publish the resolution contract before operation-preview and operation-job.
Show the outcome and reason in the API and console. Link the decision record
for a refusal. Keep secret values out of the result.

## ADR check

- ADR 417 (owner), the current rule is "this ADR". Decision 2: "Use one
  source per category. Never merge competing sources or fall back if an
  explicit source is missing." Decision 3: "Resolve settings without opening
  credentials." "Rules always come from the trusted source." Decision 4
  (owner, 15 December 2026): "A proposed revision can change only the image,
  the commands of the operation kind and the timeouts. The pool, the
  identity, the network access and the credential references come only from
  the trusted source, in every mode." Changed by: ADR 438 changes decision 3
  and extends decision 2. Current rule: this ADR, with ADR 438.
- ADR 202 decision 2: "A routing change needs `profile:open`." Changed by: ADR 341
  adds a taint that reaches an export key. Current rule: ADR 202 with ADR 341. Its list
  does not name an execution block. The lead extended it to the block on 23 December
  2026. An ADR records the extension with the pull request of the block.
- ADR 411 decisions 2 and 4 (owner): "The server reads a rule file only from
  the protected branch, through the forge connection." "One source for each
  unit". Changed by: ADR 417 extends decision 4; ADR 418 extends decision 2;
  ADR 438 changes decision 2. Current rule: this ADR, with ADR 417, 418, 438.
  The [owner addendum](https://github.com/OpenDustpan/OpenDustpan/issues/4843#issuecomment-7871835776)
  changes the protected-branch restriction of decision 2 for execution
  settings in previews. After the correction, decision 2 still applies to
  repository rules. ADR 438 records this change
  and the change to ADR 417 decision 3.
- ADR 101 decision 8 and ADR 103 decision 8: a change of the custom steps of a
  unit needs `unit:define-steps`. ADR 438 changes ADR 101 decision 8: the
  commands can also come from the settings file or from a selected profile. This change asks for the same action for each
  choice that decides which commands run.
- ADR 418 (owner), current rule "this ADR". Decision 1: "Trusted (default)
  uses the trusted settings." Decision 6: "Automatic mode never applies to a
  fork, or to an author without a stored grant on the unit." Decision 3:
  "Include target, directory, commands, image digest, pool and identity."
  Changed by: ADR 438 extends decision 5. The resolved value of this change is the input of that
  digest.

## Open questions

none

The owner answered questions 1 to 7 of the
[independent review](https://github.com/OpenDustpan/OpenDustpan/pull/5486#issuecomment-7900998065)
on 21 December 2026. ADR 438 records the answers. The lead answered question 8.

| Question | Answer |
| --- | --- |
| 1. Pinned branch | Protection is optional and off by default (ADR 438 decision 3). |
| 2. Ambient credentials | The cloud identity of the pod reaches each step, also a hook. The guide says so (ADR 438 decision 8). |
| 3 and 5. Move command and its target | The command names its target profile. It gives a warning when the unit does not select that profile (ADR 438 decision 7). |
| 4. Authority | `unit:manage` and `unit:define-steps` for the execution source and the pinned branch, `unit:manage` for the preview mode, and `namespace:manage-gates` for the source of the rules (ADR 438 decision 6). The part for the rules moves to another change. |
| 6. Size | 64 KiB for the execution block only, also checked at the write of the profile (ADR 438 decision 2). |
| 7. Branch movement | An apply uses the commit SHA of its plan (ADR 438 decision 5). |
| Revision of a profile | The unit names the profile. Each start pins the newest revision in its job, and an apply uses the revision of its plan (lead, 23 December 2026, from ADR 417 decision 3 and ADR 438). |
| Change of the block in a profile | It needs `profile:write` and `profile:open`, because a command can send a secret to another place (lead, 23 December 2026, from ADR 202 decision 2). |
| Source of the rules | A change of its own (lead, 23 December 2026). |
| 8. Related changes | The grace of a cancel is a setting of the runner pool (ADR 439 decision 9). |

