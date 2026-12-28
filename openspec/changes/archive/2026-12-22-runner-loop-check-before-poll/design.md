# Design

The polling goroutine calls the function after it took a slot and before it signs the poll. A proof has a short life, so a slow check must not run between the signature and the request.

Decisions:

- **An error does not end the loop.** A host can recover, for example after a restart of its container runtime. The wait is the backoff of a failed poll, and the running claims and the heartbeats go on.
- **A drain ends the context.** The loop does not poll after the drain, also when the function returned no error.
- **No time limit.** The loop cannot know how long a check takes. The function sets its own limit.
