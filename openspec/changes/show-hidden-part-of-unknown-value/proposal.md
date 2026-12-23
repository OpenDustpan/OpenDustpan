# Say that an unknown value of a plan is also masked

Issue: #6183.

## Why

**Persona: developer.** A developer reads the plan of a job before they approve it. For a sensitive object with an unknown part, the summary says only `unknown`. The developer does not learn that the plan holds a secret there, and the console offers no reveal when no other value is masked.

1. **API.** `GET /api/dustpan/v1/namespaces/{namespace}/jobs/{job_id}/plan/summary` answers such a side with `state` `unknown`, `reason` `sensitive` and `hiddenPart` `true`.
2. **CLI.** `opendustpan job plan` shows `(masked: sensitive, and a part is unknown until the apply)`.
3. **Docs page.** `docs/reference/jobs-api.md` and `docs/guides/jobs.md` explain the fields and the texts.
4. **Console.** The run page can offer the reveal when a side has `hiddenPart`. That is work in `OpenDustpan/console`.

## What changes

- `internal/plansummary` and `internal/planread` keep the reason of an unknown value, and whether the plan holds a part of it.
- `internal/tofuplan` and `internal/pulumiplan` tell apart a value that is unknown in full and a value with an unknown part.
- `internal/api/jobs` adds the optional field `hiddenPart` and sets `reason` also for the state `unknown`.
- `internal/cli` shows both facts.

The state stays `unknown`, and the order and the counts of the unknown values stay the same. No answer shows more of a value than before. For a value that the server cannot classify and that has an unknown part, the other side now has the reason `unclassified` in place of `sensitive`. In a reveal, the two fields come only beside a value that Pulumi left out of the plan, because the reveal cannot show it.

## Out of scope

- The reveal in the console.
- Paths below a masked object. A path can give a part of a secret away.

## ADR check

- **ADR 102 decision 8.** Not owner-tagged. The summary shows the plan "with the values that the tool marks as sensitive masked". The change shows no value. It names the mask.
- **ADR 41 decisions 2 and 8.** A masked read "replaces each secret value with a marker". The marker of an unknown value now gives its reason.

No conflict.

## Open questions

Open questions: none
