Issues: #3802, #3803, #3804.

## Why

**Persona: operator.** An operator sets the server with environment variables and puts the SQLite database on a volume. Three gaps let a wrong setting pass without a sign: a bool variable with a value such as `yes` reads as false, a second hard link to the database keeps a readable path to the data, and some start errors print the database path with raw line breaks.

## What Changes

- A bool environment variable that `strconv.ParseBool` does not accept stops the start. The error names the variable and the accepted values. The check runs also when a flag has the final say.
- The SQLite file check refuses a database, `-wal` or `-shm` file with more than one hard link. The opt-out for a wide file mode does not relax it.
- The start errors of the SQLite store quote the database path.
- A docs section in `docs/reference/configuration.md` lists the accepted bool values.

Decisions: the accepted values are those of `strconv.ParseBool` (the rule for a flag value), with the case folded as before. An empty or blank variable stays "not set".

## Open questions

none
