## ADDED Requirements

### Requirement: A restore that stops at its backup of the live data says why

When the backup of the live data fails, the restore SHALL end as failed with a text that names this step, gives the text of that backup, and says that the live data did not change. The server SHALL say that the live data did not change only for a stop before the first change of the live data.

#### Scenario: The backup of the live data fails
- **WHEN** a restore stops because its backup of the live data fails
- **THEN** the API and the CLI show the step, the cause and that the live data did not change, and the live data is equal to the data before the restore

#### Scenario: A stop after the swap
- **WHEN** a restore fails after the swap
- **THEN** no text says that the live data did not change
