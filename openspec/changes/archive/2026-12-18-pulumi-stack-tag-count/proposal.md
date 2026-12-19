Issue: #3770.

## Why

**Persona: platform engineer.** A platform engineer tags a stack with `pulumi stack tag set <name> <value>` for each team, cost center and owner that a report reads. Each `pulumi up` also sends the built-in tags of the CLI (`pulumi:*`, `vcs:*`, `gitHub:*`). The server refuses a tag map of more than 64 tags with 400 `stack.invalid-tags`, so with about 55 user tags the next `stack tag set` or `up` fails. The CLI accepts the same tags, so the person has no command that helps.

## Problem

`pkg/stack/stack.go` (`maxTags = 64`) and `internal/api/pulumi/pulumi.go` (`maxTagCount = 64`) refuse more than 64 tags. The Pulumi CLI sets no limit on the number of tags.

## Evidence

The tag rules of the Pulumi CLI are in `pkg/util/validation/stack.go` of the module `github.com/pulumi/pulumi/pkg/v3`. The file is the same in v3.200.0 and v3.268.0, the oldest and the newest version of the e2e matrix (only the copyright line differs). `ValidateStackTags` checks each name (1 to 40 characters, `^[a-zA-Z0-9-_.:]{1,40}$`) and each value (at most 256 characters). It has no count check:

```go
func ValidateStackTags(tags map[apitype.StackTagName]string) error {
	const maxTagValue = 256

	for t, v := range tags {
		if err := validateStackTagName(t); err != nil {
			return err
		}
		if len(v) > maxTagValue {
			return fmt.Errorf("stack tag %q value is too long (max length %d characters)", t, maxTagValue)
		}
	}

	return nil
}
```

The audit entry of a tag replace has one change for each changed key, and an entry holds at most `audit.MaxChanges` (256) changes. Without a count limit, a replace can change more keys than one entry holds, and `Validate` then refuses the entry.

## Fix boundary

- Remove the count check from `stack.CheckTags` and from the handler check `checkTagBoundary`. Keep the name and value checks in each layer.
- The body limit of the handler (`maxBodyBytes`, 1 MiB) bounds the number of tags of one request. The handler reads at most 1 MiB, so one request holds at most about 120,000 tags: a tag takes at least 8 bytes of JSON, and names are unique.
- `stack.TagChangeBatches` splits the changes of a replace into batches of at most `audit.MaxChanges` changes. Both stores append one entry for each batch, in the transaction of the update, so every changed key is recorded and no valid replace fails its audit check.
- The e2e suite sets 70 tags with `pulumi stack tag set` and lists them.

## Check

- `TestTagBoundaryAgreesWithStackLimits` accepts 65, 100 and 1000 tags in the handler and in `stack.CheckTags`.
- `TestUpdateTagsAcceptsManyTags` passes 100 tags through the service to the store.
- `TestTagChangeBatchesFitOneEntry` proves that each batch fits one entry and the batches keep each change.
- The store suite case "a tags update of more keys than one entry holds records each key" runs on SQLite and PostgreSQL: 100 tags, then a replace with 256 new keys, and the entries name each key.
- The e2e step "stack tag set 70 tags" runs against the real CLI.

## ADR check

- ADR 73 decision 2 (not owner-tagged; current rule: ADR 73 with ADR 322, which changes decisions 4 and 6 only): "The Pulumi Cloud-compatible API, the TFE-compatible API and the OpenTofu HTTP backend must match what each supported version of the real CLI sends and expects." The change removes a refusal of tags that the CLI sends. Conflict: none.
- ADR 12 (current rule: ADR 12 with ADR 13, 15, 35, 209, 248, 305): the change stays in `pkg/stack` and the Pulumi adapter. Conflict: none.
- Owner decision on the issue (2026-12-17): "If the CLI sets no count limit, remove the 64-tag count check (keep the name and value checks) and add a test with 100 tags." The change follows it.

## Open questions

none

- Does the CLI set a count limit? Answered: no, see the evidence above.
- Must the audit record name each key of a large replace? Answered: yes. "No magic" in `CLAUDE.md` asks for a record of each change, so the stores split the changes into several entries and drop none.
- Is one request still bounded? Answered: yes, by the 1 MiB body limit of the handler.
