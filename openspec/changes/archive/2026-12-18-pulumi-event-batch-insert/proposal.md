Issue: #2225.

## Why

**Persona: developer.** A developer runs the Pulumi CLI against the server. The CLI sends the engine events of an update in batches of up to 1000 events. The store wrote each event with its own insert, so a batch of 1000 events cost 1010 round trips on PostgreSQL. The write holds the fence and the lease row lock for that time.

## What Changes

- The store writes the rows of one batch with one statement for each dialect. PostgreSQL uses one `INSERT ... SELECT` over `unnest`. SQLite uses a multi-row `VALUES` insert, in chunks of 100 rows.
- A row whose sequence the update already has is skipped, as before. A batch that repeats a sequence keeps its first row.
- The round-trip budget of the flow "pulumi event batch of 1000 events" goes from 1010 to 11 (plus the shared reads of the gates).
- No API, wire shape or schema changes. No error text changes.

## Usability

The person sees no difference, except that a large batch commits faster.

## ADR check

No ADR or RFC speaks about the write of the events of an update. Conflict: none.

## Open questions

none
