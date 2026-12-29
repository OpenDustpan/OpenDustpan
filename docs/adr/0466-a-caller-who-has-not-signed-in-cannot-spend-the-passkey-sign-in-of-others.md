# 466. A caller who has not signed in cannot spend the passkey sign-in of others

Status: accepted · 2026-12-22. Decided by the project lead on 22 December 2026

Changes:

- Changes ADR 333: the last consequence. This ADR sets the limits on the starts and on the failed finishes of a passkey sign-in.

## Context

A passkey sign-in has a start and a finish. Each source address has two budgets: 30 starts, and 20 failed finishes in 15 minutes. All callers behind one address share them, and a caller needs no account to spend them. A spent budget of failures refuses the start and the finish.

So 20 bad requests from one address shut out each passkey sign-in from that address for 15 minutes, a break-glass sign-in included. The caller can renew this without end. When a reverse proxy is not in the list of trusted proxies, all callers have the address of the proxy. Then one caller shuts out the installation (#5965).

Three facts limit the design:

- The start is usernameless. The server cannot know who starts.
- The start gives a valid sealed challenge to each caller. A valid challenge is no proof of a person.
- A passkey signature cannot be guessed. The budget of failures protects the CPU and the log, not the account.

One signature check is cheap. The benchmarks `BenchmarkVerifyAssertion` and `BenchmarkSignature` of `pkg/mfa/gowebauthn` give these times for one core of a 4-core build machine (Intel Xeon, 2.1 GHz, Go 1.27.5):

| Work | Time |
| --- | --- |
| The complete check of a response with an ECDSA P-256 key | 83 µs |
| Only the signature, ECDSA P-256 | 66 µs |
| Only the signature, Ed25519 | 40 µs |
| Only the signature, RSA 2048 | 24 µs |

## Decision

1. **A spent budget never refuses a finish that has a valid, unused challenge.** The server opens the challenge cookie first. It refuses a finish with no valid challenge without a signature check, and such a finish spends the budget. When the budget is spent, that refusal is 429. A finish with a valid challenge goes on to the signature check, whatever the budget says.
2. **A bad finish uses its challenge up.** The process keeps the ID of the challenge in memory until the challenge expires, at most 5 minutes. It keeps at most 10,000 IDs and then forgets the oldest one. It writes no database row, so bad finishes cannot fill a table. With more than one server process, one challenge gives at most one try for each process. A forgotten ID gives one more try. Both are harmless, because a try costs one signature check and a signature cannot be guessed. This rule is for bad finishes only. A successful finish still uses its challenge up in the database, in one step for all processes, as ADR 333 decision 2 says. So no response works two times.
3. **Signature checks run in two lanes.** The server looks up the credential ID before the check.
   - The break-glass lane has one place of its own. Only a finish that names the credential of a break-glass account goes there. A credential ID is random and stays unknown to a stranger (decision 4), so a stranger cannot enter this lane.
   - The common lane has one place for each two CPU cores, and at least one. An unknown credential ID goes there too.

   The lookup itself has a queue too, because a slow database makes it the longest step. One address has at most 8 lookups at the same time, and all addresses together have 16. This limit is only for the lookups. The entries and the counts of the refusals also use the database. A PostgreSQL pool has 4 connections by default, so a flood can use all of them for a moment. A larger pool makes the waits shorter.
4. **No caller who has not signed in gets the credential ID of a break-glass account.** The start sends no list of allowed credentials. No answer, error or public page holds such an ID. The break-glass lane depends on this rule.
5. **A full lane makes a finish wait, and the addresses take turns.** A finish waits at most 5 seconds and then gets 503 with `Retry-After`. The wait is outside each database transaction. The server reads the complete body before the wait. The body has a limit of 16 KiB: a response to a sign-in has less than 3 KiB.
6. **An unknown credential ID looks like a wrong signature.** The server checks the signature against a fixed decoy key. The key has the kind of the most usual passkey (ECDSA P-256). The answer and the work up to the refusal are the same. The time is about the same, not equal. A key of another kind takes another time. The server counts the failures of a break-glass account after the answer (decision 11), so the count takes no time of the answer.
7. **The start has its own limit and is slowed down, not refused.** Failed finishes never count for it. Over 30 starts, with one more each 2 seconds, each start of the address waits 1 second. The start reads nothing about an account. It writes no database row. A delayed start writes no audit entry of its own. The limiter writes one entry for each address and minute, with the count of the others.
8. **The server warns about an untrusted proxy.** A request can have a forwarded-for header while its peer is not a trusted proxy. Then the server may see all callers as one address. It writes a warning to the log, at most one in an hour, with the address of the peer. The settings API shows the time and the peer address of the last such request next to the list of the trusted proxies. The text says "may", because each caller can send this header. The server never shows or logs the value of the header, and it never trusts a peer because of it. It shows only the last such peer, so a caller can hide the proxy behind its own address for a time.
9. **A known break-glass passkey has its own queue for the lookup.** Each process keeps the SHA-256 digests of the credential IDs of all break-glass accounts. They are in memory only. The process loads them at the start and each minute. A finish that names such an ID does not wait behind the other finishes of its address.
   - Reason: before the lookup, the server cannot know the lane of a finish. Without this rule, a flood fills the lookups of an address, and a break-glass finish from that address waits behind it and gets 503.
   - The digests are only a hint for the queue. The database decides the account, the lane and the result. An old or wrong digest gives nobody a right.
   - After a failed load, the process keeps the last set and writes the error to the log. With no set, each finish takes the common queue.
   - The queue has one place for each passkey, and the finish holds it until its check is done. So a person who knows one ID has one lookup of this queue at a time, and another break-glass account keeps its own queue. The queue holds at most 64 finishes, and 8 for each address. One more takes the common queue.
   - The process that stores a new break-glass passkey knows it at once. Each other process knows it after its next load, so after one minute at most.
   - The answer is the same with and without the hint. A caller cannot guess a credential ID: it is random and has at least 16 bytes.
   - The time has one exception, which the project lead accepted. During a flood from its own address, a caller who already has an ID can see that it does not wait. So the caller learns that this ID is one of a break-glass account. This comes from the rule itself: each queue that a flood does not fill shows it. It gives no sign-in.
10. **The number of waiting finishes has a limit.** The common queue holds at most 1,000 finishes of one address. It holds at most 4,000 of all addresses. One more gets 503 with `Retry-After` at once.
   - Reason: each waiting finish uses memory. A measurement with 900 waiting finishes gave 58 KB for each one with a usual body, and 76 KB with a body at the limit. So 4,000 finishes use about 300 MB. Request headers at their limit of 64 KB come on top.
   - The finishes in the queue of a known break-glass passkey do not count.
   - A slowed start waits 1 second. No limit counts these starts. A start has no body, and its wait uses no database connection.
11. **The failures of a break-glass account are counted outside of the requests.** The request only leaves its failure in memory. One worker for each process writes the counts, at most one time each second, with one database connection. For one account it makes at most 10 writes in one run, because 10 failures raise the alert. A stop of the server writes the rest after the last answer, in 10 seconds at most. A crash of the process can lose the failures of about one second. A write that fails, or that takes more than 5 seconds, loses its failures too, and the log has a line for it.
   - Reason: a count needs about seven round trips to the database and the lock of the audit log. A person who knows one ID could send many bad finishes. With one count in each request, they took the connections, and another break-glass account waited 7 to 10 seconds.
12. **Requests that arrive together share one read of the IP allowlist settings.** The server reads these settings before it knows the caller. A request gets only a read that began after the request came, so a change of the settings holds at once, as before. One read runs at a time, and a failed read refuses each of its requests.
   - Reason: each request had its own read, before each queue. A flood then took the four connections of the default pool, and a break-glass finish waited 8 to 21 seconds.

## Rejected options

- **Only a larger budget.** One caller can still spend it.
- **A database row for each bad finish.** It would also hold between processes. But each bad finish then costs a write. A write costs more than the signature check that it saves. The table also needs a cap that a flood can fill.
- **An immediate refusal when the places are full.** The places are then a new limit that callers with no sign-in share.
- **A start that says "break-glass".** Each caller can say it.
- **No limit for the lookups.** A flood then takes each connection of the database, and all other work of the server waits.
- **A break-glass finish behind the flood, with a text in the guide.** One address could then stop a break-glass sign-in without end.

## Consequences

- Bad requests from one address no longer shut out a sign-in from the same address. The sign-in can take some seconds more during an attack.
- A person can try a wrong passkey one time for each start. The browser starts again without help from the person.
- A flood that uses all the network or all the CPU still stops the server. That needs a limit in front of the server, and the guide says so.
- The numbers are constants in the code. The settings API shows them. A later decision can make them settings.
- A stolen credential ID of a break-glass account lets a caller fill the break-glass lane and the queue of that passkey. Eight finishes fill the queue for one address, and 64 for all addresses. A finish of that account then takes the common queue and waits as each other finish does. Another break-glass account is not affected, apart from the shared lane. The ID alone gives no sign-in.
- A flood from very many addresses still slows each sign-in, a break-glass sign-in included. Each new address has a budget of its own, and its first refusals write to the database. A measurement had 200 clients, a new IPv6 /64 range for each request and 20 ms for each query. A break-glass finish then took 11 to 23 seconds and passed. The code before this ADR had a delay of the same order. When the requests of the flood had no valid challenge, two of three break-glass finishes got 503 there. This ADR limits the callers of one address and does not solve this.
- A few addresses can fill the 4,000 places of the common queue. Then a person with no break-glass account gets 503 and tries again. Only a limit in front of the server prevents this.
- The start of a passkey as a second factor has a budget of its own, with the numbers of decision 7. It refuses a start over the budget, because such a start writes a database row. Only a person whose password passed can spend it.
- Each process reads all persons of the installation one time in a minute, 1,000 in each query.

## Tests that prove it

- E2e: 1,000 bad finishes from one address, with and without a valid challenge, and then a break-glass sign-in from the same address passes.
- E2e: 1,000 starts from one address, and then a start and a break-glass sign-in from the same address pass.
- Each place of the common lane is held, and a break-glass finish passes without a wait.
- Over HTTP and with a slow database, on both stores: 1,200 clients flood the finish from one address. Each break-glass finish from the same address ends in less than 3 seconds of the slow database. PostgreSQL has its default pool and 20 ms for each message. The test counts the calls to the slow database and not the time of the machine, so a busy machine does not change the result.
- The same, with 300 clients that send the credential ID of one break-glass account. Each finish of another break-glass account ends in less than 3 seconds of the slow database.
- 1,000 failures at one time cause no write in their requests, and 10 writes after one second.
- 100 requests during a read of the IP allowlist settings share one later read.
- A known passkey and an unknown one give the same answer to a wrong signature.
- The start gives no list of allowed credentials. With a break-glass account in the store, no answer of the start or of a refused finish holds its credential ID.
- A successful finish that is sent again to a second server process gives no session.
- An unknown credential ID and a wrong signature give the same answer and each run one signature check.
- The second finish with a used challenge runs no signature check.
- A forged forwarded-for header changes neither the address of the budget nor the list of the trusted proxies. Its value is in no log line.
