# Choose settings before a preview

Related to #4843 and [RFC 145](../../../docs/rfc/0145-one-environment-per-operation.md).

## Why

Sam runs a small platform alone and wants each preview of a branch to try the
proposed image with no second person. Rui reviews for a larger team and must
tell "may this code preview?" apart from "may this preview use a new image?".

1. **API.** Sam sets the preview mode of a unit to automatic with
   `PUT /api/dustpan/v1/namespaces/acme/units/{unit_id}/settings`. The call
   needs `unit:manage`. A caller without it gets 403 and an audit entry with
   the outcome denied. `GET /api/dustpan/v1/namespaces/acme/units/{unit_id}/settings`
   shows the effective mode, who set it and when.
2. **API.** A preview that waits shows each outstanding requirement in
   `GET /api/dustpan/v1/namespaces/acme/jobs/{job_id}`, for example "The
   proposed image waits for approval: the branch comes from a fork. Run POST
   /api/dustpan/v1/namespaces/acme/jobs/{job_id}/approvals to approve it."
3. **CLI.** An operator checks the pools that the platform limits allow with
   `opendustpan runner pools list --namespace acme`. A refused pool names the
   pool and this command.
4. **Docs page.** `docs/guides/runners.md` gets a section "Preview modes"
   with the three modes, each wait, each refusal and the command that helps.
5. **Console.** The job page shows both choices, the exact difference of the
   settings, the requested authority and each outstanding requirement, as the
   API does.

## What changes

Build a private previewDecision before dispatch. Compare canonical resolved fields and source head, record policy provenance and recheck under the current fence before a grant. Evaluate trusted rules even for automatic mode. A reviewer sees both revisions, the exact settings difference, requested authority and each outstanding requirement. Never load a candidate rule or accept a mode from a branch. Store the preview mode as a unit setting with who set it and when.

## Impact

Use operation-settings. Test the decision before work becomes claimable and
again before launch. The existing jobgate adapter handles later approvals.
Show the outcome and reason in the API and console. Link the decision record
for a refusal. Keep secret values out of the result.

## ADR check

- ADR 418 (owner), the current rule is "this ADR". Decision 1: "Trusted (default) uses the trusted settings." Decision 2: "Each mode retains trusted policy, platform limits, fork restrictions and the credential rules of ADRs 409 and 413." and "A preview never authorizes an apply." Decision 5 (owner, 15 December 2026): "A named action on the unit sets the mode." Decision 6 (owner, 15 December 2026): "Automatic mode never applies to a fork, or to an author without a stored grant on the unit." Decision 7 (owner, 15 December 2026): "The default service account of the pool is never a fallback for such a preview." Decision 8 (owner, 15 December 2026): "Each change of a static secret value is material and voids consent." Changed by: none.
- ADR 417 decision 4 (owner, 15 December 2026): "The pool, the identity, the network access and the credential references come only from the trusted source, in every mode." Changed by: none. Current rule: this ADR.
- ADR 353 decision 4 (owner): the controls of an untrusted plan are opt-in settings. Changed by: ADR 418 extends decision 4. Current rule: this ADR, with ADR 418.
- ADR 411 decision 2 (owner): "It never reads a rule file from the branch under review." Changed by: ADR 417 extends decision 4; ADR 418 extends decision 2. Current rule: this ADR, with ADR 417, 418.
- ADR 413 decision 2 (owner, 2026-12-05): "A write entry never reaches a plan". Changed by: ADR 418 extends decision 2. Current rule: this ADR, with ADR 418.
- ADR 409 decision 1 (owner): an unprotected ref "opens no profile" under none. Changed by: ADR 410. Current rule: this ADR, with ADR 410.
- ADR 225 decision 4 (owner): an exemption covers "that default only". Changed by: ADR 286, 299, 385, 409. Current rule: this ADR, with ADR 286, 299, 385, 409.
- ADR 373 decision 3 (owner): a break-glass pass has "one use". Changed by: none. Current rule: this ADR. Neither ADR 225 nor ADR 373 supplies a blanket preview bypass.

## Scope of this change

Implement the internal decision and recheck over verified inputs, and the
stored preview mode of owner decision 3. The caller must supply a verified
exemption for this rule or none. Default to none. The identity adapter that
produces that proof and any emergency route need separate review before
exposure. This change adds no bypass.

## Open questions

1. operation-settings has open questions: the file path, the profile fields
   and the existing custom steps. `TestPreviewAccess` needs that file format.
   Decides: the owner.
2. ADR 418 consequences: "A preview needs the equivalent scope at
   `change.plan`. ... A future change must define that scope before use."
   The exemption rows of the design table and `TestPreviewExemption` use
   that scope. Decides: the owner.
3. Whether an exemption of ADR 418 decision 4 has an expiry (open owner
   question 4 of RFC 145). Decides: the owner.
4. The stored form and the API field name of the preview mode. Decides: the
   owner, after the lead proposes them in the contract.
5. The adversarial second pass by a model of another provider
   (`openspec/project.md`, proposal rule 6) has not run. Decides: the lead
   runs it and records each answer here.

ADR 418 decides the default, the automatic choice, independent restrictions
and the effect of a changed context. Unavailable identity evidence never
qualifies for exemption. The internal decision accepts no emergency pass.
