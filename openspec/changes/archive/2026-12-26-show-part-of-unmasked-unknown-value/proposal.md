# Say that the plan holds a part of an unknown value that nobody masks

Issue: #6393.

## Why

**Persona: developer.** A developer reads the plan of a job before they approve it. A value changes from a text to an object. The plan holds one field of the object, and the tool knows another field only after the apply. The summary says only `unknown`, so the developer reads that nothing is known. The plan holds more.

1. **API.** `GET /api/dustpan/v1/namespaces/{namespace}/jobs/{job_id}/plan/summary` answers such a side with `state` `unknown` and `hiddenPart` `true`, with no `reason`.
2. **CLI.** `opendustpan job plan` shows `(a part is unknown until the apply, and the plan holds the other part)`.
3. **Docs page.** `docs/reference/jobs-api.md` and `docs/guides/jobs.md` explain the field and the text.
4. **Console.** The run page shows the same fact. That is work in `OpenDustpan/console`.

## What changes

- `internal/planread` gives `hiddenPart` also when no side of the value is masked. Before, it gave the field only with a `reason`.
- `internal/cli` has a text for it.

No answer shows more of a value than before. A masked value keeps its reason and its text.

## Out of scope

- To show the part that the plan holds.

## ADR check

- **ADR 102 decision 8.** Not owner-tagged. The summary masks the values that the tool marks as sensitive. The change shows no value and removes no mask.

No conflict.

## Open questions

Open questions: none
