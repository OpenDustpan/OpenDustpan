# text-checks Specification

## Purpose
This capability covers the check of hidden characters in text that the server reads. One set of functions in `internal/ident` decides which characters are hidden, and the lint configuration refuses a second copy of the check in server code. It does not cover the client generator, which keeps its own copy, or the choice of which fields get the check.

## Requirements

### Requirement: One check of hidden characters

Every check of the server that refuses, changes or drops a hidden character (a control character, a format character, a line separator or a paragraph separator) SHALL use a function of `internal/ident`, and the golangci-lint configuration SHALL refuse a direct use of `unicode.IsControl` or of those category tables outside `internal/ident` and tests.

#### Scenario: A multi-line text with a right-to-left override
- **WHEN** a text that may hold line breaks holds U+202E
- **THEN** the check refuses it, and a line break alone passes

#### Scenario: An emoji password
- **WHEN** a password holds an emoji sequence with U+200D
- **THEN** the password check accepts it, as before the change
