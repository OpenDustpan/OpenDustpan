# Design

The job stores the hold: the wait reason and the ID of the freeze. The store writes the hold and the denied entry in one transaction. So a job that shows exactly the freeze of the refusal already has the entry.

Decisions:

- **Compare the whole hold.** The reconcile compares the reason and the freeze ID. A freeze with an ID that is not valid gives a hold with no ID, which is not equal to the hold of the freeze before it. That refusal writes its entry.
- **No entry without the hold.** When the write of the hold fails or is not permitted, the job shows nothing, so each pass writes an entry.
- **A new plan phase clears the hold.** When the job waits again in the same freeze, the reconcile writes one entry again.
