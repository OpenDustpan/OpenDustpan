## Design

### The shape of a stored plan

| Where | Shape |
| --- | --- |
| Job | `Phase.Plan`: the ID `pln-...`, the state version, and the parts with kind, size and SHA-256. Unchanged. |
| Step | `Outputs: [{Kind, Path}]`. The kinds are `plan-display` and `plan-apply`. The path is relative to the checkout. |
| Assignment | `plan: {id, parts: [{kind, size, sha256}], applyPath}`. |

The server already seals each part with the item key of the plan, stores it in
the blob store, and lets only the session of the apply phase of the same job read
`plan-apply`. This change does not touch that code.

### Plan phase

`storePlan` runs after the last step that declares an output, when no process of
the step is left. For each output, it opens the file, reads it one time for the
hash and a second time for the upload. The proof of the request signs the hash,
and the server compares the bytes with it, so a file that changed between the two
reads is refused.

### Apply phase

`ensurePlan` runs before the program of each step. It opens the file at
`applyPath` and compares size and SHA-256. When no file exists, it creates one
with `O_EXCL`, streams the part into it, compares the hash of the received bytes,
and then opens the file by its name again for the same check. A failure empties
the file.

The check runs before each step, and not one time, because an earlier step (for
example `tofu init`) runs code of the checkout as the same user. The launcher ends
the processes of a step before the next check. In the cleanup mode
`process-group`, a process that left its group can stay and could change the file
after the check. The design does not close that gap; the guide on step processes
states the mode.

### Step user

The launcher has no right to read a file of the step user. The step child runs
as that user, opens the file in an `os.Root` of the checkout, and sends one
descriptor over its socket. A path that the launcher opened itself would need more
rights than the two capabilities that it keeps.

### Hostile input, by layer

| Input | Layers, each alone |
| --- | --- |
| Path out of the checkout | `applyPath` on the server; `checkOutputs` and `planToApply`; `planFile`; the step child; `os.Root` |
| Link, pipe, device or directory | `os.Root` and `O_NONBLOCK`; the check of the step child; `checkPlanFile` on the received descriptor |
| Wrong content | SHA-256 of the received bytes; SHA-256 of the file before each step |
| Too much content | `io.LimitReader` in the transport; the size check of the file |
| Answer of a changed step child | exactly one message, one byte and one descriptor; owner and file type again |
| Text in a kind or an ID | allowlist; CR and LF removed before a log or a reason |
