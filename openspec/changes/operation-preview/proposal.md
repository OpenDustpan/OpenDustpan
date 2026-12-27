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

- ADR 418 (owner), the current rule is "this ADR". Decision 1: "Trusted (default) uses the trusted settings." Decision 2: "Each mode retains trusted policy, platform limits, fork restrictions and the credential rules of ADRs 409 and 413." and "A preview never authorizes an apply." Decision 5 (owner, 15 December 2026): "A named action on the unit sets the mode." Decision 6 (owner, 15 December 2026): "Automatic mode never applies to a fork, or to an author without a stored grant on the unit." Decision 7 (owner, 15 December 2026): "The default service account of the pool is never a fallback for such a preview." Decision 8 (owner, 15 December 2026): "Each change of a static secret value is material and voids consent." Changed by: ADR 438 extends decision 5. Current rule: this ADR, with ADR 438. Decision 4 (exemptions) is out of scope.
- ADR 417 decision 4 (owner, 15 December 2026): "The pool, the identity, the network access and the credential references come only from the trusted source, in every mode." Changed by: ADR 438 changes decision 3 and extends decision 2. Current rule: this ADR, with ADR 438.
- ADR 353 decision 4 (owner): the controls of an untrusted plan are opt-in settings. Changed by: ADR 418 extends decision 4. Current rule: this ADR, with ADR 418.
- ADR 411 decision 2 (owner): "It never reads a rule file from the branch under review." Changed by: ADR 417 extends decision 4; ADR 418 extends decision 2; ADR 438 changes decision 2. Current rule: this ADR, with ADR 417, 418, 438.
- ADR 413 decision 2 (owner, 2026-12-05): "A write entry never reaches a plan". Changed by: ADR 418 extends decision 2. Current rule: this ADR, with ADR 418.
- ADR 409 decision 1 (owner): an unprotected ref "opens no profile" under none. Changed by: ADR 410. Current rule: this ADR, with ADR 410.
- ADR 373 decision 3 (owner): a break-glass pass has "one use". Changed by: none. Current rule: this ADR. A break-glass pass has no effect on a preview.
- ADR 224 decision 16 (owner): the job token of a plan phase "gets no state write except the lock or the update lease of its plan". The design rules of this change keep that lock. Changed by: ADR 241, 335, 342 and 395 for decision 16, none of them for this lock. Current rule: this ADR, with ADR 241, 335, 342, 395.

## Scope of this change

Implement the internal decision and the second check over verified inputs, and
the stored preview mode. This change ships the three modes. It has no
exemption: the exemption of ADR 418 decision 4 is a [separate change](../preview-exemption/proposal.md). The owner
decided on 19 December 2026 that the creator picks the expiry date, that an
exemption with no expiry is allowed and shown loudly, that the server sends a
notice before the end, and that a reason is required. That change records the
decision.
This change adds no emergency route and no bypass.

## Open questions

none

| Question | Answer |
| --- | --- |
| 1. The settings file and the stored steps | ADR 438 decisions 1 and 7 (owner, 21 December 2026). |
| 2 and 3. The scope and the expiry of an exemption | A separate change (lead, 21 December 2026). |
| 4. The stored form of the mode | The field `previewMode` of the unit settings, with the values `trusted`, `approval` and `automatic`. The action is `unit:manage` (ADR 438 decision 6). |
