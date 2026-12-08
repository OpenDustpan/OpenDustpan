Roadmap: `docs/roadmap.md:284` (An access limit, a Cedar `forbid` policy, refuses an apply, and the decision).

Issue: #4127

## Why

**Persona: namespace administrator.** A namespace administrator wants an apply to run only from the protected branch, for example the default branch. The administrator writes an access limit on the ref of the job. The limit needs a fact that the server fixed when the job started. Main fixes no such fact.

The user path this change must make work:

1. **API.** Set the protected branches in the source filter of the namespace
2. **API.** Start a job from a ref and read, in the job record, whether the ref was protected
3. **CLI.** None in this change: the CLI has no command that shows a job record. The job answer of the REST API shows the ref, the protected flag and the source of the start.
4. **E2e.** Start one job from a protected ref and one from another ref, and read both flags
5. **Docs page.** Read which job facts the server fixes at start

Errors the person may hit, and the one command that helps:

| Error | What the answer says | The command that helps |
| --- | --- | --- |
| The source filter cannot be read at start | Server answers 503 and the job is not created. Message: Source filter of <namespace> is not available. Retry the start. | `dustpan job start` |
| A request names the protected flag | Server answers 400 with the code job.invalid and the message Unknown field refProtected. The server sets this fact. | `dustpan job start` |

Evidence for the claims above:

- Main keeps the ref of the code location and the source of the start in the job record, and keeps no protected flag. Proof: `rg -n "RefProtected|ref_protected" pkg/job internal/store/jobstore` prints no line on main. The only names are the claim keys of the profile issuer in `pkg/profile/issuer_names.go` and the facts of `pkg/gate/facts.go`.
- The source filter lists protected branches by exact name and is empty by default, so no branch is protected. Proof: `pkg/source/filter.go` (Filter.ProtectedBranches): "A name is not a pattern. It is empty by default, so no branch is protected."
- The job body is one JSON text in the column `body` of the table `jobs`, so a new field of the spec needs no column. Proof: `internal/store/jobstore/body.go` (specBody) holds every field of the spec, and the baseline schema of both dialects has `body TEXT NOT NULL` in `jobs`.

## What Changes

- NEW: the job spec holds `RefProtected`. The server sets it at start and fixes it with the rest of the spec: a later change of the source filter does not change a job that exists.
- NEW: the job service reads the protected branches of the namespace at start, through one small port, and sets `RefProtected` from the ref of the code location.
- NEW: the job record stores the field in the job body. A record with no field reads as `false`.
- NEW: the job answer of the REST API shows `refProtected`, so a person can see the fact that an access limit reads.
- The ref and the source of the start are in the job record already (`Spec.Location.Ref`, `Job.Source`). This change adds no second copy of them.

Out of scope:

- The access limit that reads these facts, covered by access-facts-token-claims
- Any claim that a token of the issuer carries
- A job that has no code location: its ref is empty and its flag is `false`

## Usability

Where the path still costs the person time or surprises them:

- A person must learn that the flag is fixed at start. A later change of the source filter does not change a running job. The docs page says so.
- A branch name with a glob does not match. The docs page says that a name is exact.

## What main already does

Each fact names its file, line and function on main. The change specifies only the difference.

- The job spec holds the unit, the location, the pool and the profile, and the server fixes it at start. (`pkg/job/job.go:302 (type Spec)`)
- The job holds the source of the start. (`pkg/job/job.go:439 (type Job)`, field `Source`)
- The start sets the defaulted values and the location source after the planner, and before the authorization. (`pkg/job/service.go:339 (service.StartOnce)`)
- The job body encodes and decodes the spec with explicit fields. (`internal/store/jobstore/body.go:238 (encodeSpec)`)
- The source filter lists the protected branches of a namespace. (`pkg/source/filter.go:30 (type Filter)`, field `ProtectedBranches`)
- The source filters port returns the filter of a namespace and fails closed for a bad stored value. (`pkg/source/filters.go:22 (type Filters)`, method `Filter`)
- The job answer of the REST API shows the profile and the defaulted values of the spec. (`internal/api/jobs/serve.go:341 (toJobResponse)`)

## ADR check

Each quote is copied from the file in `docs/adr/`. Code adds the owner tags, the "Changed by" chain and the "Current rule" from `docs/adr/INDEX.md`. A decision is owner-tagged when its text carries "(owner)" or "(owner, ADR N)", or when the ADR records decisions of the project owner.

**ADR 369: The actor of a job: trust rules, conditions on token claims, and external service principals** (owner-tagged (all decisions)).

- Decisions that apply: 1 (current), 2 (current).
- Changed by: ADR 370 changes; ADR 378 extends decision 1. Chain to the end: ADR 370, ADR 378, ADR 394.
- Current rule: this ADR, with ADR 370, 378.
- Quote: "The credential carries the verified claims of the token that started it."
- Quote: "Conditions: the access limits and the gates read the verified claims of the token: `ref`, `ref_protected` and the event source."
- Effect: The job record keeps the verified facts of the start. The server resolves them at start, and a request cannot set them. The ref and the event source are in the record already. This change adds the protected flag.
- Conflict: none.

## Open questions

none

Questions considered and answered:

- Where does a verified claim of the starter come from? On main no code puts `ref` or `ref_protected` in a token, and an access token has no such claim (proof above). The server resolves the ref from the code location that it checked at start, and the source from the start itself. These are the values that a job token must carry (ADR 369 decision 1). So the record holds them, not a token claim of the person.
- Which ref counts as protected? A ref that equals a name in the protected branches of the source filter of the namespace. The filter says that a name is not a pattern. A ref with the prefix `refs/heads/` is not a name in the list, so it is not protected. This fails closed.
- What if the source filter cannot be read? The start fails and no job is created. A job that started with a guess would let an access limit allow an unprotected ref.
- What does a job with no ref get? An empty ref and `false`. An access limit on `refProtected` then refuses it, which is the safe side.
- Is a migration needed? No. The body is JSON and no tag shipped. A record with no field decodes to `false`.
- Does a retry of a start with the same idempotency key change the flag? No. A retry returns the job that exists, with the flag that it got at its first start.
