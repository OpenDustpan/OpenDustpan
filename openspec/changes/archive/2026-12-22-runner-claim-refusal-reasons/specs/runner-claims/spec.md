## MODIFIED Requirements

### Requirement: Record the reason of a claim release

A claim release with a reason that is not one of the refusal reasons
`step-user-refused`, `launcher-exit`, `operation-pod-refused`,
`image-pull-failed`, `sandbox-start-failed` and `work-refused` SHALL release the claim as a give-back and then write the audit
entry `claim-released` with the action `runner:claim`, the outcome `success`,
the runner as subject, and the changes `event`, `operation` and `reason`. The
reason SHALL be at most 256 bytes of UTF-8 text with only printable characters.
The server SHALL refuse another reason with 400 `invalid` before any release,
SHALL write a denied audit entry that holds no byte of the reason, and SHALL
keep the claim. The record and the log line SHALL hold no CR, LF or other
character that is not printable, also when no check refused the reason.

#### Scenario: A release with a plain reason
- **WHEN** a runner releases its claim with the reason `canceled`
- **THEN** the answer is 204, the claim is released, and the audit log holds one entry `claim-released` with the operation and the reason `canceled`

#### Scenario: A release with a LF in the reason
- **WHEN** a runner releases its claim with a reason that holds a LF
- **THEN** the answer is 400 `invalid`, the claim stays, no entry `claim-released` is written, and one denied entry `runner.claim.release.refused` holds no byte of the reason

#### Scenario: A release with a reason over the limit
- **WHEN** a runner releases its claim with a reason of 257 bytes
- **THEN** the answer is 400 `invalid` and the claim stays

#### Scenario: A record with no check before it
- **WHEN** the record of a release gets a reason with CR, LF and a control character
- **THEN** the entry holds the reason without those characters
