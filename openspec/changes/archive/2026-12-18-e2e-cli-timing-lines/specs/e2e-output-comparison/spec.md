## ADDED Requirements

### Requirement: Ignore timing lines

The e2e comparison of CLI output SHALL ignore each whole line that the CLI prints only because of elapsed time, and SHALL report every other difference.

#### Scenario: Timing line in one run
- **WHEN** one of two outputs has the line "Acquiring state lock. This may take a few moments..." and the other has not
- **THEN** the comparison finds the two outputs equal

#### Scenario: Other difference
- **WHEN** two outputs differ by a line that is not a timing line
- **THEN** the comparison finds the two outputs different
