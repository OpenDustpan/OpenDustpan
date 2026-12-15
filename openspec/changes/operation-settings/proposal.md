# Resolve execution settings

Related to #4843 and [RFC 145](../../../docs/rfc/0145-one-environment-per-operation.md).

## Why

Priya is an application engineer. She wants an existing OpenTofu project to
run on the runner pool of her team with no extra file, and later with a
custom image that the platform team allows.

1. **API.** She reads `GET /api/dustpan/v1/namespaces/acme/units/{unit_id}/settings`.
   The answer shows each effective execution setting and its origin: the tool
   default, the unit, the profile with its ID and revision, or the file at the
   protected commit. If the selected source cannot be read, a start of a job
   fails with 409 and the error names the source, for example "The execution
   settings profile prof-7 revision 4 cannot be read. Run GET
   /api/dustpan/v1/namespaces/acme/units/{unit_id}/settings to see the
   selected source."
2. **API.** She selects the repository as the source with
   `PUT /api/dustpan/v1/namespaces/acme/units/{unit_id}/settings`. The call
   needs `unit:manage`. A caller without it gets 403 and an audit entry.
3. **CLI.** She checks that the pool exists with
   `opendustpan runner pools list --namespace acme`. A pool that the platform
   limits do not allow gives an error that names the pool and this command.
4. **Docs page.** `docs/guides/runners.md` gets a section "Execution settings"
   with the fields, the sources and each error.
5. **Console.** The unit settings page shows the same effective values and
   origins as the API.

## What changes

Construct a private resolvedSettings value from unit settings and one pinned source. Reuse unitsettings.Resolve for defaults. Read profile metadata without a login. Retain the origin of each field. Reject competing stored custom steps instead of silently choosing precedence. Decode a file of a proposed revision into a type that has only the fields that a proposed revision can change, and refuse each other field.

## Impact

Publish the resolution contract before operation-preview and operation-job.
Show the outcome and reason in the API and console. Link the decision record
for a refusal. Keep secret values out of the result.

## ADR check

- ADR 417 (owner), the current rule is "this ADR". Decision 2: "Use one source per category. Never merge competing sources or fall back if an explicit source is missing." Decision 3: "Resolve settings without opening credentials." Decision 4 (owner, 15 December 2026): "A proposed revision can change only the image, the commands of the operation kind and the timeouts. The pool, the identity, the network access and the credential references come only from the trusted source, in every mode." Changed by: none.
- ADR 411 decision 4 (owner): "One source for each unit". Changed by: ADR 417 extends decision 4; ADR 418 extends decision 2. Current rule: this ADR, with ADR 417, 418. This change follows the extension and adds no conflict.
- ADR 418 decision 3 (owner): "Include target, directory, commands, image digest, pool and identity." Changed by: none. The resolved value of this change is the input of that digest.

## Open questions

1. The path of the repository file, the profile fields of execution settings
   and the treatment of existing custom steps. Decides: the owner.
2. The size limit of a proposed file. Decides: the owner, after the lead
   proposes a value.
3. The adversarial second pass by a model of another provider
   (`openspec/project.md`, proposal rule 6) has not run. Decides: the lead
   runs it and records each answer here.
