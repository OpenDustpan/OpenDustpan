## ADDED Requirements

### Requirement: Denial entry carries request fields

When the server refuses an output read, the server SHALL write SourceIP, UserAgent and RequestID in the denial audit entry.

#### Scenario: Denied read without rule records request fields
- **WHEN** the server refuses an output read with 403 for no sharing rule
- **THEN** the denial audit entry holds the SourceIP, UserAgent and RequestID of the request

#### Scenario: Denied read of client-encrypted state records request fields
- **WHEN** the server refuses an output read with 409 for client-encrypted state
- **THEN** the denial audit entry holds the SourceIP, UserAgent and RequestID of the request

### Requirement: Bounded request fields

When the server writes the denial audit entry, the server SHALL store the observed request fields within the existing audit bounds.

#### Scenario: Empty fields stay empty
- **WHEN** the observed request fields are empty
- **THEN** the denial audit entry holds empty values and the read stays refused

#### Scenario: Overlong user agent stays bounded
- **WHEN** the observed user agent exceeds the audit bounds
- **THEN** the denial audit entry holds the bounded values and the read stays refused

### Requirement: Denial flood is limited

When denied output reads exceed the recorder budget, the server SHALL stop denial audit writes through the limiter.

#### Scenario: Flood of denied reads is limited
- **WHEN** denied output reads exceed the recorder budget
- **THEN** further denial entries stop while reads stay refused

### Requirement: Dropped denials are counted

If the limiter drops the denial audit entry, then the server SHALL still refuse the output read, write no entry for that denial, and carry the number of dropped denials in a later entry.

#### Scenario: A dropped denial writes no entry of its own
- **WHEN** the limiter drops the denial audit entry
- **THEN** the server writes no entry for that denial and the read stays refused

#### Scenario: A later entry carries the count
- **WHEN** the window of a caller ends with dropped denials
- **THEN** the next denial entry of that caller, or a separate entry of the limiter, holds the number of dropped denials

### Requirement: Append failure stays refused

If the denial audit append fails, then the server SHALL still refuse the output read.

#### Scenario: Audit append failure stays refused
- **WHEN** a personal read denial audit append fails for a reason other than the limiter
- **THEN** the read answers 403 or 409 with no output values

#### Scenario: Job denial audit cannot be saved
- **WHEN** the sharing check denies a read of a job, and the job has exhausted its denial budget or the denial append fails
- **THEN** the server returns 429 for the exhausted budget or 500 for the failed append and releases no outputs

### Requirement: Allowed read after rule writes no denial

When a sharing rule allows the output read, the server SHALL return the outputs without a denial audit entry.

#### Scenario: Read allowed after sharing rule
- **WHEN** a sharing rule names the consumer after an earlier refusal
- **THEN** the server returns the outputs and writes no denial entry
