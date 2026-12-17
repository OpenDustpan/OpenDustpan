# unit-settings-api Specification

## Purpose

The unit settings API protects updates and deletes from overwriting a newer version. A caller reads the current ETag and sends it back with the write.

## Requirements

### Requirement: Match one unit settings version

A unit settings PUT or DELETE and a namespace unit defaults PUT SHALL require one If-Match value in the exact quoted decimal form returned by GET. A refusal SHALL leave the record unchanged.

#### Scenario: Missing header
- **WHEN** a caller omits If-Match
- **THEN** the server returns 428 with `request.precondition-required`

#### Scenario: Malformed version
- **WHEN** a caller sends repeated fields, an empty value, a sign or leading zeros
- **THEN** the server returns 400 with `request.if-match-invalid`

#### Scenario: Stale version
- **WHEN** one correctly formatted version differs from the stored version
- **THEN** the server returns 412 with `request.precondition-failed`
