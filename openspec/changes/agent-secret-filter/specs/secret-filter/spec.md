## ADDED Requirements

### Requirement: The secret filter is always on
`agent.SecretFilter` SHALL remove secret-like text from the text that it gets, and SHALL answer the count of removals. `agent.FilterModel` SHALL pass the prompt of a person and each tool result through the filter before they reach the model. It SHALL pass each model answer (text and tool call arguments) through the filter before the caller gets it. No setting, flag or field SHALL turn the filter off.

#### Scenario: A canary in an answer
- **WHEN** a model answer holds the exact value of a secret item of the connection
- **THEN** the answer that `FilterModel` gives holds `[removed: secret-like text]` in place of the value, and `Filter` on that text answers a count of 1

#### Scenario: A canary in a tool call argument
- **WHEN** a tool call argument holds a secret-like text
- **THEN** the argument holds the marker where the text was

### Requirement: The filter keeps identifiers and hashes
The pattern list SHALL have no rule on entropy alone. The filter SHALL keep a resource ID, a content hash and a state version that appear in a corpus from state checks.

#### Scenario: A hash in an answer
- **WHEN** a model answer holds a SHA-256 hash of a blob
- **THEN** the text is unchanged and the count is 0

### Requirement: The filter fails closed
A text above 4 MiB SHALL be replaced by the marker as a whole, with a count of 1. A scan SHALL take time linear in the text length.

#### Scenario: A very large text
- **WHEN** a model answer is above 4 MiB
- **THEN** `Filter` answers the marker only, with a count of 1

### Requirement: A document field never holds a secret value
`agent.CheckNoSecretValue` SHALL refuse a document where a field holds the value of a secret item, and the error SHALL name the field.

#### Scenario: A value in a header field
- **WHEN** a header field of the document holds the exact value of a secret item
- **THEN** `CheckNoSecretValue` answers an error that names the field

### Requirement: The filter never changes an opaque part
The filter SHALL NOT read or change an opaque reasoning part.

#### Scenario: A canary in an opaque part
- **WHEN** an opaque part holds the canary
- **THEN** the part is unchanged and no readable record holds the canary

#### Scenario: A canary in a readable reasoning part
- **WHEN** the readable copy of a reasoning part holds the canary
- **THEN** the transcript holds `[removed: secret-like text]` in place of the canary
