# ai-pr-spec-link Specification

## Purpose
CI checks that an AI-authored pull request names a change with no open questions. An archived change also counts. Pull requests without an AI signal are exempt.

## Requirements

### Requirement: An AI-authored pull request links a spec-ready change

CI SHALL fail an AI-authored pull request whose body names no spec-ready OpenSpec change, and SHALL NOT check a person's pull request. A pull request is AI-authored when a commit has an author email from the list of agent emails (`noreply@anthropic.com`, `codex@openai.com`), or when its body has a line that starts with `Tool:` or `AI tool:`.

#### Scenario: Agent pull request with a spec-ready link
- **WHEN** a pull request with a commit by `noreply@anthropic.com` names `openspec/changes/<id>` and that proposal says "Open questions: none"
- **THEN** the check passes

#### Scenario: Codex pull request with no link
- **WHEN** a pull request with a commit by `codex@openai.com` and no `Tool:` line names no change
- **THEN** the check fails and prints the line that names the fix

#### Scenario: Agent pull request with no link
- **WHEN** an AI-authored pull request names no change
- **THEN** the check fails and prints the line that names the fix

#### Scenario: Linked change is not spec-ready
- **WHEN** an AI-authored pull request names a change whose open questions are not "none"
- **THEN** the check fails and names that change

#### Scenario: Person's pull request
- **WHEN** a pull request has no AI signal
- **THEN** the check passes with no link
