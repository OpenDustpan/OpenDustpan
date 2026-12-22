# Resolve execution settings

Related to #4843 and [RFC 145](../../../docs/rfc/0145-one-environment-per-operation.md).

## Why

Priya is an application engineer. She wants an existing OpenTofu project to
run on the runner pool of her team with no extra file, and later with a
custom image that the platform team allows.

1. **API.** She reads `GET /api/dustpan/v1/namespaces/acme/units/{unit_id}/settings`.
   The answer shows each effective execution setting and its origin: the tool
   default, the unit, the profile with its ID and revision, or the file at the
   pinned commit. If the selected source cannot be read, a start of a job
   fails with 409 and the error names the source, for example "The execution
   settings profile prof-7 revision 4 cannot be read. Run GET
   /api/dustpan/v1/namespaces/acme/units/{unit_id}/settings to see the
   selected source."
2. **API.** She wants to select the repository with
   `PUT /api/dustpan/v1/namespaces/acme/units/{unit_id}/settings`. The current
   PUT requires read access and `unit:manage` (`internal/api/settings/routes.go`).
   The proposed refusal for a reader without permission is 403 with an
   audit entry. The actions for the new controls remain open (finding 4).
3. **CLI.** She checks that the pool exists with
   `opendustpan runner pools list --namespace acme`. A pool that the platform
   limits do not allow gives an error that names the pool and this command.
4. **Docs page.** `docs/guides/runners.md` gets a section "Execution settings"
   with the fields, the sources and each error.
5. **Console.** The unit settings page shows the same effective values and
   origins as the API.

## What changes

The owner decided the following points on 19 December 2026 in #4843.
The [final correction](https://github.com/OpenDustpan/OpenDustpan/issues/4843#issuecomment-7871880190)
limits the preview choice to execution settings.

- Each unit selects one source for execution settings and one for gate and
  approval rules. Each choice is independent. Use a pinned profile or a
  repository file. Never merge sources or substitute a missing source.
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
  the trusted source, in every mode." Changed by: none.
- ADR 411 decisions 2 and 4 (owner): "The server reads a rule file only from
  the protected branch, through the forge connection." "One source for each
  unit". Changed by: ADR 417 extends decision 4; ADR 418 extends decision 2.
  Current rule: this ADR, with ADR 417, 418.
  The [owner addendum](https://github.com/OpenDustpan/OpenDustpan/issues/4843#issuecomment-7871835776)
  changes the protected-branch restriction of decision 2 for execution
  settings in previews. After the correction, decision 2 still applies to
  repository rules. The owner requested an ADR when the work is built.
  ADR 417 decision 3 says "Read trusted repository settings at a protected
  revision through the forge." The 21 December decision changes this rule
  for pinned execution settings. Record that change in an ADR at implementation.
- ADR 418 (owner), current rule "this ADR". Decision 1: "Trusted (default)
  uses the trusted settings." Decision 6: "Automatic mode never applies to a
  fork, or to an author without a stored grant on the unit." Decision 3:
  "Include target, directory, commands, image digest, pool and identity."
  Changed by: none. The resolved value of this change is the input of that
  digest.

## Open questions

The owner decides the file path, format and execution fields of a profile.
One file under `.opendustpan/` in the profile document format remains a
proposal. The lead must check the final contract and the disposition of
each finding before closing task 0.1.

The [independent review by Claude Code](https://github.com/OpenDustpan/OpenDustpan/pull/5486#issuecomment-7900998065)
covers the decisions at `e3594222`. The numbers below match that review.
The owner decides questions 2 through 7.

1. **Pinned branch (answered).** The [21 December decision](#what-changes)
   makes protection optional for the settings pin. Task 0.2 remains open.
2. **Ambient credentials (blocking).** [Operation-job, item 6](../archive/2026-12-21-operation-job/proposal.md#risks)
   assigns this risk here. Which steps may use the service account's cloud
   identity, and how must other steps, including hooks, be isolated from
   tokens that the cluster adds (ADR 434)?
3. **Move command.** What exact command moves stored steps into a profile?
4. **Authority.** Which action controls each selector, the branch pin, the
   setting "require a protected branch" and the preview mode? ADR 417
   decision 2 reserves selectors for administrators.
   ADR 418 decision 5 requires a named unit action for the mode. Does the
   rules selector need more than `unit:manage` because changing it can
   change who writes the gate rules?
5. **Move target.** Which profile receives the steps if the unit has no
   profile or selects a file? How will command output warn that the steps
   run only when that profile is selected? A move alone could stop the
   steps from running even when the next start succeeds.
6. **Profile size.** Does 64 KiB cover a stored profile? Which bytes count,
   the whole profile or its execution settings? Must the profile write
   refuse excess bytes so that every subsequent start does not fail?
7. **Branch movement.** If the branch moves after the plan, does apply use
   the plan SHA or read the branch again? How should each job record its
   settings commit SHA and the API show a change? ADR 411 already requires
   the rule source in each decision record (profile revision or file path
   and commit SHA).
8. **Related changes.** The [lifecycle draft](https://github.com/OpenDustpan/OpenDustpan/pull/5485)
   puts cancel grace on the pool, outside proposed timeouts under ADR 417
   decision 4. [Preview question 1](../operation-preview/proposal.md#open-questions)
   still lists existing custom steps. The lead decides how to reconcile
   that text in a separate follow-up with the start refusal above.
