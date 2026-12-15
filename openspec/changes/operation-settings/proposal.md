# Resolve execution settings

Related to #4843 and [RFC 145](../../../docs/rfc/0145-one-environment-per-operation.md).

## Why

An engineer wants an existing project to run without an extra file. A platform team wants central policy while teams own their commands.

## What changes

Construct a private resolvedSettings value from unit settings and one pinned source. Reuse unitsettings.Resolve for defaults. Read profile metadata without a login. Retain the origin of each field. Reject competing stored custom steps instead of silently choosing precedence.

## Impact

Publish the resolution contract before operation-preview and operation-job. Show the outcome and reason in the API and console. Let an operator
check pool availability with `opendustpan runner pools list --namespace acme`.
Link the decision record for a refusal. Keep secret values out of the result.

## ADR check

- ADR 417 decisions 1–3 (owner), “Separate sources” and “Provenance”, extends ADR 411 decision 4 (owner), “One source for each unit”. ADR 418 extends decision 2 for execution settings only.

## Open questions

The API owner must specify the file path, profile fields and treatment of existing custom steps.
