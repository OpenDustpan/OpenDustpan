# Tasks

- [x] 1.1 SECURITY. The handler refuses the claim of a job with no apply phase and writes a denied entry. Check: `TestClaimNeedsAnApplyPhase`.
- [x] 1.2 SECURITY. The registry refuses it alone. Check: `TestRegistryRefusesAClaimOfAJobThatDoesNotApply`, `TestApplyJobs`.
- [x] 1.3 A real server refuses the claim of a plan job and accepts the claim of a job that applies. Check: `TestJobTokenClaimsEndWithTheirJobs`.
- [x] 1.4 The guide and the catalog of code rules say it. Check: `make docs-lint`.
