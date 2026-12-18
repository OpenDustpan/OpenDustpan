## Contract

`AppendEvents` keeps its port contract: the lease check, the fence check and the skip of a stored sequence stay in the same transaction.

- PostgreSQL: one statement, `INSERT INTO update_events ... SELECT ... FROM unnest(sequences) WITH ORDINALITY JOIN unnest(timestamps) ... JOIN unnest(payloads) ...`, with `ON CONFLICT DO NOTHING`. The three arrays join on their position, so the rows keep the order of the batch.
- SQLite: `INSERT ... VALUES (?, ?, ?, ?, ?), ...` with `ON CONFLICT DO NOTHING`, built by code and run through `statementOf`. One statement holds at most 100 rows (500 placeholders).
- Both dialects skip a sequence that is stored, also when an earlier row of the same batch wrote it: the first write wins.

## Layers

The service limits a batch to 1000 events and each payload to 1 MiB. The store still checks the fence and the lease before the insert. The insert uses placeholders only. The conformance suite has a case for a batch larger than one SQLite chunk, with a repeated sequence.
