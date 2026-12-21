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
2. **API.** She selects the repository as the source with
   `PUT /api/dustpan/v1/namespaces/acme/units/{unit_id}/settings`. The call
   needs `unit:manage` in addition to read access. A reader without
   `unit:manage` gets 403 and an audit entry.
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
  The default is the protected branch. For a preview, the unit can also
  allow [settings from the branch under review](https://github.com/OpenDustpan/OpenDustpan/issues/4843#issuecomment-7871835776).
  Rules always come from a trusted profile or the protected branch.
- Show each [effective setting and its source](https://github.com/OpenDustpan/OpenDustpan/issues/4843#issuecomment-7871853177)
  in the API. Audit each change.
- [Limit each settings document to 64 KiB](https://github.com/OpenDustpan/OpenDustpan/issues/4843#issuecomment-7871862151).
  Refuse an operation start if the unit still stores custom steps and selects
  another settings source. Name the unit and give one command to move the
  steps into its profile. Never move them automatically.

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
  Current rule: this ADR, with ADR 417, 418. This change follows the
  extension and adds no conflict.
- ADR 418 (owner), current rule "this ADR". Decision 1: "Trusted (default)
  uses the trusted settings." Decision 6: "Automatic mode never applies to a
  fork, or to an author without a stored grant on the unit." Decision 3:
  "Include target, directory, commands, image digest, pool and identity."
  Changed by: none. The resolved value of this change is the input of that
  digest.

## Open questions

1. What are the repository file path and format and the execution settings
   fields of a profile? The owner decides. One file under `.opendustpan/`
   in the profile document format remains a proposal.
2. What is the exact command to move stored steps into a profile? Specify
   it with the remaining contract before implementation.
3. The adversarial second pass by a model of another provider
   (`openspec/project.md`, proposal rule 6) has not run. Decides: the lead
   runs it and records each answer here.
