## ADDED Requirements

### Requirement: Redact body limit

The server SHALL accept a redact request body that holds each field at its limit with each byte in its longest JSON form, and SHALL refuse a larger body with 413. A match SHALL be UTF-8 text.

#### Scenario: Largest valid request
- **WHEN** a redact request holds 100 substitutions of 4096 bytes each, each byte as a `\u00XX` escape
- **THEN** the server accepts the body and redacts the log

#### Scenario: Body over the limit
- **WHEN** a redact request body is one byte longer than the derived limit
- **THEN** the server answers 413 `request.body-too-large` with the limit and keeps the log unchanged

#### Scenario: Match that is not UTF-8
- **WHEN** a match holds a byte that is not valid UTF-8 or a lone surrogate escape
- **THEN** the server answers 400 `request.body-invalid` and keeps the log unchanged
