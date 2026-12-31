# Historical deviations and replacement acceptance gate

Status: replacement gate pending evidence (owner decision, 31 December 2026).

## Historical deviation

The pre-queue security review required by task 5.2 was missed for five code
pull requests in this change: #5732, #6109, #6149, #6174 and #6175. The
retrospective review of those historical heads is recorded in the landing
evidence as BLOCKED; those verdicts do not claim the historical gate passed.
The corrective pulls #6531, #6533 and #6534 are on main. They do not replace
the missed historical process.

## Replacement acceptance gate

The owner accepted this replacement procedure on 31 December 2026:

1. Independent security review of the integrated implementation.
2. All six authentication methods through the real server binary, including
   CAS and trusted headers.
3. Negative cases and audit attribution on SQLite and PostgreSQL.
4. Multi-instance coverage.
5. Minimal anonymous health probes that read no sign-in provider.
6. Ordinary authenticated requests fail closed.

Evidence entries will be added here after all checks pass. No historical review
is backdated.
