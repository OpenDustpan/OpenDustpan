# Preview proposed settings in a sandbox

Related to #4843 and [RFC 145](../../../docs/rfc/0145-one-environment-per-operation.md).

## Status

Deferred. The owner deferred this change on 19 December 2026. Nobody builds it
until the owner opens it again. The direction for that time: a sandbox mode only
for previews, which never applies, and stateless checks with no review unit.

## Why

Kai reviews a pull request that changes the image of a unit. Kai wants to
test the image without production credentials and without an apply.

1. **API.** The preview of the review unit shows the sandbox profile with
   its ID and revision in `GET /api/dustpan/v1/namespaces/acme/jobs/{job_id}`.
   A missing sandbox gives "The sandbox profile prof-9 cannot be read. The
   preview did not start. Run GET /api/dustpan/v1/namespaces/acme/jobs/{job_id}
   to see the profile."
2. **CLI.** Kai checks the pools with
   `opendustpan runner pools list --namespace acme`.
3. **Docs page.** `docs/guides/runners.md` gets a section "Sandbox previews"
   with each refusal and the command that helps.
4. **Console.** The review page shows the sandbox, the preview and its end.

## What changes

Reuse the review unit for a PR that needs isolated state. Mint only a sandbox preview grant. The private sandbox context carries no source credential reference. Keep one fresh environment per invocation. Close the review unit on review closure.

## Impact

Follow-up only. Check ephemeral-units and review-units-for-review-requests
including their gates. Do not block ordinary previews. Show the outcome and
reason in the API and console. Link the decision record for a refusal. Keep
secret values out of the result.

## ADR check

- ADR 418 decision 2 (owner): "Each mode retains trusted policy, platform limits, fork restrictions and the credential rules of ADRs 409 and 413." Decision 7 (owner, 15 December 2026): "A preview of an untrusted ref runs only with an identity that carries the equivalent of "allowed for untrusted previews", or with no identity." Changed by: ADR 438 extends decision 5. Current rule: this ADR, with ADR 438.
- ADR 413 decision 2 (owner, 2026-12-05): "A write entry never reaches a plan". Decision 7 (owner) couples sandbox credentials to the apply mode of a review unit. Changed by: ADR 418 extends decision 2. Current rule: this ADR, with ADR 418. A new owner decision must permit sandbox reads in a preview-only mode.
- ADR 409 decision 1 (owner): an unprotected ref "opens no profile" under none. Changed by: ADR 410. Current rule: this ADR, with ADR 410.

## Open questions

1. A sandbox-only read mode, and whether stateless tests need a review unit.
   Decides: the owner, when the owner opens this change again. The section
   "Status" gives the direction.
2. The adversarial second pass by a model of another provider
   (`openspec/project.md`, proposal rule 6) has not run. Decides: the lead
   runs it and records each answer here.
