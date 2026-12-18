## Context

The job stored the subject of its starter and each layer resolved the subject again. Each layer therefore agreed with the others, also when the principal behind the subject was a new one.

## Decisions

1. **The job body holds the ID.** `jobBody.startedByID` is new. It is empty for a starter with no record. No column and no schema change: the body is JSON.
2. **The start reads the ID once.** `Service.Start` calls `PrincipalIDs.IDOf` for the subject of the actor and stores the answer. A read error fails the start (fail closed).
3. **Three layers, each with its own test.** The credentials route reads the principal by ID and compares the ID of the record with the ID of the job. The token store resolves the job starter by ID at the issue (`jobStarterOf`) and in the read query (`GetJobToken` joins `principals` by ID). The token service compares the ID of the token with the ID of the job starter at the use of the token.

## Risks

- A job that was stored before this change has no ID and gets no token. No tag shipped such a job.
