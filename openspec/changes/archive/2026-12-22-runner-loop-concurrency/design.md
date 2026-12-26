# Design

One goroutine polls. It takes a slot before each poll, and gives the slot to the claim that the poll brings. So the loop never gets a claim that it has no room for, and the server sees one open poll.

Decisions:

- **A new claim of a running operation.** The server gives an operation again only when the claim before lapsed or was released. Two runs of one operation would share files, so the loop stops the first and waits for its end. The renewals of the new claim run during the wait.
- **A refused heartbeat.** The answer does not say which claim it is about. The loop stops each claim that the heartbeat named. A claim that started later goes on.
- **A refused poll.** The answer says nothing about the running claims, and the end of an apply in the middle can damage the infrastructure. The loop takes no more work, and lets the claims end. After `retired`, `bad-proof` and `key-expired`, the server accepts no renewal, so the work stops at once.
- **A drain and the open poll.** The server can have given a claim to the open poll. The loop waits for the poll and runs that claim. A drain can take the longest wait of a poll and 10 seconds more. A poll with no answer ends then.

Limits:

- The end of a lease stops the work only at the next renewal that fails. A renewal with no answer can hold it longer. The code before this change has the same limit, and the next change fixes it.
- A handler that does not end after its context ends keeps its slot, and the loop does not end.
- The loop does not check that `Config.Concurrency` is the value of the join answer. The program passes it.
