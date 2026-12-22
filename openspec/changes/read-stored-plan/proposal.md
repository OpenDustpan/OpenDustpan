# Read the stored plan of a job

Issue: #5571. Needed by #4136.

## Why

**Persona: developer.** A developer waits at an approval gate and must see what the run will change before they approve it. The runner stores the readable plan, and only the runner API reads it. Proof: `rg -n "OpenPlanPart" internal/api --glob '!*_test.go'` on main gives one line, `internal/api/runnerapi/plan.go:280`.

1. **API.** The developer reads `GET /api/dustpan/v1/namespaces/{namespace}/jobs/{job_id}/plan/summary`. The answer lists each resource change, with sensitive values masked and marked.
2. **API.** The developer sends the `planBinding` of the answer with `POST .../jobs/{job_id}/approvals`. The approval binds to the plan that they saw.
3. **API.** A developer who must see a masked value calls `POST .../jobs/{job_id}/plan/reveal`. The server writes an audit entry before it answers.
4. **CLI.** The developer runs `opendustpan job plan --namespace acme <job_id>` and reads the same summary.
5. **Docs page.** `docs/guides/jobs.md` gets the section "Read the plan of a job".
6. **Console.** The run page (#4136, in `OpenDustpan/console`) shows the summary and then offers approve and reject.

Errors on the path:

| Case | Answer | What helps |
| --- | --- | --- |
| The job stored no plan, its plan phase still runs, or its plan phase failed | 404 `job.plan-not-available` | `GET .../jobs/{job_id}/logs/plan` |
| The plan was redacted or expired | 410 `job.plan-redacted` | Start a new job with `POST .../jobs` |
| The readable plan is above 64 MiB | 422 `job.plan-too-large` | `GET .../jobs/{job_id}/logs/plan` |
| The server cannot read the plan | 422 `job.plan-unreadable` | `GET .../jobs/{job_id}/logs/plan` |
| A reveal without a fresh sign-in, when the installation asks for one | 403 `mfa.fresh-step-required` | A new sign-in |
| Too many plan reads run | 429 `job.limit` | Send the request again later |

## What changes

- The NEW package `internal/plansummary` holds the types `UnitSummary`, `ResourceChange` and `PlanValue`, the ports `PlanReader` and `PlanRevealer`, and the suite `plansummarytest.RunPlanReader`.
- `internal/tofuplan` and the NEW package `internal/pulumiplan` implement the port for each tool.
- `internal/api/jobs` serves the summary and the reveal.
- `internal/cli` gets `job plan`.

## Out of scope

- The other proposals of RFC 91: the kind `refresh`, change groups, risk rules, causes and the error section. The answer counts output changes and drift in `notListed`.
- A strict option that refuses a plan with unknown properties (owner, 21 December 2026).
- The review view of a change order (ADR 194 decisions 1, 2 and 5 to 8), and the stored analysis of ADR 194 decision 6. This change reads the plan at each request.
- The redaction of a plan (ADR 102 decision 9, `plan/redact`).
- The part `policy-report`. No runner stores one.

## Decisions of the lead

- 21 December 2026: the summary has the kinds `forget`, `move` and `import`, with the names and the "needs attention" rule of RFC 91 section A. An action that no kind covers shows as `unknown` under "needs attention" and never disappears. RFC 91 marks such a plan unreadable. This decision replaces that point only. The rest of RFC 91 stays open.

## ADR check

- **ADR 102 decision 8.** Not owner-tagged. "`job:read-plans` on the unit allows a read of the readable plan, with the values that the tool marks as sensitive masked, with the masking rules of ADR 41 for the tool." "An unmasked read of the readable plan also needs `unit:read-secrets`, and writes an audit entry of the kind `reveal` before the answer." "The part `plan-apply` has no route for a person." Decision 9: "The paths are proposals, and the e2e step of each route sets the final path". Changed by ADR 190, 194, 210, 220, 299, 307, 353, 378. ADR 299 changes decision 8 for the plan comment only.
- **ADR 194 decision 3.** "Each tool package implements the port `changeorder.PlanReader` for its readable plan". "The core never parses the plan of a tool." The change kinds are `create`, `update`, `replace`, `delete` and `read`, and "A resource with no change is not in the summary." Decision 4 (owner): "Each `replace` and each `delete` is in the section "Needs attention", one by one". Decision 6: a reader "that fails, for example on a plan format that it does not know, marks the summary of that unit `unreadable`". Changed by ADR 222 and 226, for facts only.
- **ADR 272 decision 4.** "Any other package moves to `internal/`." Nothing that `pkg/dustpan` exports reaches the port, so it is not SDK. "A path that an earlier ADR names is the location at that time. This ADR decides the location now." So the port is `plansummary.PlanReader`, and not the `changeorder.PlanReader` of ADR 194 and 196.
- **ADR 196 decision 4.** `Summarize` "never answers an unmasked value", and "a summary holds at most 100,000 resource changes". So the unmasked read is another port, `PlanRevealer`. The parameter `report` is left out until a runner stores a policy report. Changed by ADR 222 and 230, for decisions 1 and 5.
- **ADR 41 decisions 2, 5 and 8.** A masked read "replaces each secret value with a marker", and "If the write fails, the call fails and answers no value." With no marks, the read masks all values. Changed by ADR 60, 103, 146, 151, 238, 240 and 352, none for these rules.
- **ADR 210 decisions 3, 5 and 10.** The paths are under `/api/dustpan/v1/namespaces/{namespace}/`, a custom method is a `POST` on a sub-path, and a list pages with `pageSize` and `pageToken`. Changed by ADR 247 and 286, not for these.
- **ADR 227 decisions 2 and 6.** Decision 2 (owner): the one window covers "a secret reveal". Decision 6: "An access token never gives a fresh authentication." ADR 385 (owner) changes both: the server asks for a fresh authentication only when the setting `freshAuthEnabled` of the installation is on, and it is off by default. So an access token with the grants can reveal while the setting is off. ADR 390: with a window of 0, one fresh authentication passes one step once.
- **ADR 299 decisions 9 and 10 (owner), 37 (PM).** "L2 binds it to the exact plan". The answer gives the binding of the plan that it read. "Each order of a replace is its own kind", so a replace also names its order. Changed by ADR 328, 359 and 368, not for these.
- **ADR 437 (pull request #5572, not merged), decisions 3 and 5.** Owner: "The approval of a Pulumi plan shows each property that the plan leaves unknown, with its resource." The summary lists unknown values first and counts them for each change and for the whole plan, so that no limit hides one. A plan that the server cannot read answers an error, and never an unknown count of 0.

No conflict.

## Open questions

none

Considered:

- Raw JSON or summary? ADR 194 decision 3 decides the summary. The raw JSON also holds the configuration, the variables and the prior state, which have no marks that cover them.
- `?reveal=true` or a route? A route declares its own actions, and `?reveal=true` would hide a second set of actions in one row. ADR 102 decision 9 leaves the path open.
- Which value is masked when the marks do not fit the value? The value. ADR 41 decision 8 fails closed in the same way.

The adversarial second pass by a model of another provider was not run. Such a model is not available in the session that wrote this change. The security review of each pull request is independent of its author.
