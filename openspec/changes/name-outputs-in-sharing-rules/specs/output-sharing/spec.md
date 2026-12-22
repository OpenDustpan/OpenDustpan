## ADDED Requirements

### Requirement: A rule limits the outputs that it shares
A sharing rule SHALL share each root output that is not secret when it has no list of outputs, and only the outputs of its list when it has one. An output that the rules do not share MUST NOT be in an answer to a job, not even its name.

#### Scenario: Rule with no list
- **WHEN** a rule has no list of outputs and somebody adds a plain output to the producer
- **THEN** the next read of a job of the consumer holds the new output

#### Scenario: Rule with a list
- **WHEN** a rule lists `vpc_id` and the producer also has the plain output `zone`
- **THEN** a job of the consumer gets `vpc_id`, and no answer names `zone`

#### Scenario: Each outputs route
- **WHEN** a job reads the outputs of the producer through the inventory API or through the TFE-compatible API
- **THEN** each answer holds only what the rules share

#### Scenario: Two rules
- **WHEN** a rule of the unit lists `vpc_id` and a rule of its collection lists `zone`, and both name the consumer
- **THEN** the job gets both outputs

### Requirement: A secret output needs its name in the rule
A sharing rule SHALL cover a secret output only when its list of secret outputs has the name. An output that turns from plain to secret MUST stop being shared at the next read, unless the list of secret outputs has it.

#### Scenario: Plain output turns secret
- **WHEN** a rule lists `token` in `outputs` and a new state marks `token` as secret
- **THEN** the next read of a job does not hold `token`
- **AND** the answer of the rule shows its state `secret` and a warning

#### Scenario: Named secret output
- **WHEN** a rule lists `db_password` in `secretOutputs`
- **THEN** a job gets the name and the secret mark, and no value

### Requirement: The answer of a rule shows each name
When a caller saves, changes or reads a rule of a unit, the server SHALL show for each name if the present state has it as a plain output, as a secret output or not at all. A save that names a secret output SHALL say so in a warning.

#### Scenario: Name that is not an output
- **WHEN** a caller saves a rule with a name that the state does not have
- **THEN** the save answers 201 and shows the state `not-found` for the name

#### Scenario: Caller who cannot read the outputs
- **WHEN** the caller holds `unit:manage-sharing` and not `unit:read-outputs`
- **THEN** each name has the state `unknown`

### Requirement: Change of a rule in place
When a caller with `unit:manage-sharing` changes the outputs of a rule, the server SHALL replace both lists in one transaction and refuse a change that is based on an older version.

#### Scenario: Two changes at one time
- **WHEN** two callers read a rule and both change it
- **THEN** the second change answers 412 and changes nothing

#### Scenario: Audit of a change
- **WHEN** a caller changes the lists of a rule
- **THEN** the audit entry names the outputs before and after

### Requirement: Invalid output names
The server SHALL refuse a rule whose lists hold an empty name, a name of more than 256 bytes, a name with a control character, more than 100 names in one list, one name two times, or no name at all when both lists are present.

#### Scenario: Name in both lists
- **WHEN** a caller saves a rule with `token` in `outputs` and in `secretOutputs`
- **THEN** the save answers 400 and stores no rule
