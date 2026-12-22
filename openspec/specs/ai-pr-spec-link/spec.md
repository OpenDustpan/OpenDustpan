# ai-pr-spec-link Specification

## Purpose
CI checks that an AI-authored pull request names a change with no open questions. An archived change also counts. Maintenance can give evidence instead. Pull requests without an AI signal are exempt.

## Requirements

### Requirement: An AI-authored pull request links a spec-ready change

CI SHALL fail an AI-authored pull request whose body names no spec-ready OpenSpec change and lacks a valid maintenance exemption, and SHALL NOT check a person's pull request. A pull request is AI-authored when a commit has an author email from the list of agent emails (`noreply@anthropic.com`, `codex@openai.com`), or when its body has a line that starts with `Tool:` or `AI tool:`. The line can be a list item, for example `- Tool: <name>`. A list item with no value or with the value `None` is not a signal.

#### Scenario: Agent pull request with a spec-ready link
- **WHEN** a pull request with a commit by `noreply@anthropic.com` names `openspec/changes/<id>` and that proposal says "Open questions: none"
- **THEN** the check passes

#### Scenario: Codex pull request with no link
- **WHEN** a pull request with a commit by `codex@openai.com` and no `Tool:` line names no change and gives no maintenance evidence
- **THEN** the check fails and prints the line that names the fix

#### Scenario: Tool line as a list item
- **WHEN** a pull request has the line `- Tool: OpenAI Codex`, has no commit by an agent email, names no change and gives no maintenance evidence
- **THEN** the check fails and prints the line that names the fix

#### Scenario: Template of a person
- **WHEN** a pull request has the line `- Tool:` or `- Tool: None` and no other AI signal
- **THEN** the check passes with no link

#### Scenario: Agent pull request with no link
- **WHEN** an AI-authored pull request names no change and gives no maintenance evidence
- **THEN** the check fails and prints the line that names the fix

#### Scenario: Linked change is not spec-ready
- **WHEN** an AI-authored pull request names a change whose open questions are not "none"
- **THEN** the check fails and names that change

#### Scenario: Person's pull request
- **WHEN** a pull request has no AI signal
- **THEN** the check passes with no link

### Requirement: Maintenance evidence

For an AI-authored pull request without a change link, CI SHALL accept one visible Exemption field with a category from CONTRIBUTING.md and nonempty Failure, Fix and Check fields. Reviewers SHALL require a ready change for any new or changed capability.

#### Scenario: CI repair
- **WHEN** a pull request gives the ci exemption, the failure, the fix and the check without a change link
- **THEN** the check passes

#### Scenario: Incomplete evidence
- **WHEN** a maintenance pull request has no link and its check appears only in an HTML comment
- **THEN** the check fails
