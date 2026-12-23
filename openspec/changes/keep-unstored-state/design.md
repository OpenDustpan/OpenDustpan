## Design

### The launcher

Before each step that changes resources, the launcher opens `errored.tfstate` in
the directory of the step. When the file exists, the launcher keeps its size and
SHA-256. After the step, it opens the file again, also when the step failed, was
stopped at its timeout, was canceled or lost its claim. A file with the same
size and hash as before is not a new one, and the launcher does nothing.

The open uses the code of a plan file: the step child opens the file as the step
user in an `os.Root` of the checkout, and passes one descriptor. A link, a pipe, a
directory and a file of another user are refused. The launcher reads the file one
time for its hash and one time for the upload, and the proof of the request signs
the hash.

The upload runs after all processes of the step ended, and before the step end.
The finish names one of three facts:

| Fact | Meaning |
| --- | --- |
| absent | No new file. |
| `kept`, with size and SHA-256 | The server has the file. |
| `lost`, with size, SHA-256 and a fixed reason | The file is above the limit, not readable, or the server did not accept it. |

`lost` never reads as absent. An answer that the launcher did not get is `lost`.

After a lost lease, the launcher uses the late window of ADR 439 decision 16. The
window names each route that it opens, and this upload is one of them.

### The server

The route is `PUT /runner/v1/session/unstored-state/{step}`. The server takes it
only from the session of the claim that recorded the start of the step. It seals
the bytes with an item key of the namespace, as for a plan part. One claim has at
most one file. The same bytes again change nothing, and other bytes get `conflict`.

The hold does not depend on the launcher alone. The server also holds the lock when
it refused the last state upload of the job, or when the finish says `lost`.

### The release

`force-unlock` of a workspace with a kept file needs a choice:

| Choice | Effect in one transaction |
| --- | --- |
| `store` | The next version has the content of the file, a new lineage and serial 1 more than the current serial. Then the lock is released. |
| `refuse` | The release of today, with its fence. |
| absent | `409` with the text below. |

The release needs `unit:write-forced` and a fresh authentication. The choice `store`
also needs `unit:write`, because it writes a state version.

A person reads the `409` in the terminal of OpenTofu, so the text has the exact
commands:

```
The apply of job <job> did not store its last state. The server kept it.
Read it:           opendustpan workspace unstored-state <namespace>/<workspace>
Store it, unlock:  opendustpan workspace force-unlock <namespace>/<workspace> --unstored-state store
Refuse it, unlock: opendustpan workspace force-unlock <namespace>/<workspace> --unstored-state refuse
```

These commands are new and use only the REST API. A test runs each command of the text.

`tofu force-unlock` sends no choice, so it gets the `409`. A silent default would
remove the only record of the resources from the path of the person.

`store` checks that the current version is the last one that the job read or wrote.
It also checks the format, the size and the hash of the file again. 

A client-encrypted file has a lineage and a serial in plain text, but the server
cannot change them inside the encrypted part. So `store` writes the file as it is,
with no new lineage. The checks of ADR 26 decision 3 apply: the same lineage and a
higher serial. The release of a client-encrypted state writes no fence today either
(ADR 239 decision 4).

When a check fails, `store` answers 409 and says what to do instead. The command that
OpenTofu shows does not work here. Tried with OpenTofu 1.12.12, an HTTP backend and
`pbkdf2` encryption:

| Step | Result |
| --- | --- |
| `tofu state push errored.tfstate` | Fails: "This state file is encrypted and can not be read without an encryption configuration" |
| In a new directory with the `encryption` block and no backend: save the file as `terraform.tfstate`, then `tofu init` and `tofu state pull > plain.tfstate` | Gives the state in plain text |
| In the directory of the workspace: `tofu state push plain.tfstate` | Works. The backend gets an encrypted state, and `tofu plan` shows no change |

The person first releases the lock with `refuse`. The lineage stays, so the push needs
no `-force`. It needs `-force` only when a newer version exists. `plain.tfstate` holds
secret values, so the guide tells the person to delete it. The end-to-end test repeats
these steps against OpenDustpan.

The file stays readable after both choices, until the job goes away.

### A state in the output

When OpenTofu cannot write `errored.tfstate`, for example on a full disk, it prints
the state to its error output (`EmergencyDumpState`). This output goes to the job
log. The launcher masks only the secret values that it got. This behavior exists
today. This change does not fix it: the launcher cannot tell a state from other
output in a safe way, because the marker text of OpenTofu comes after the state. The
launcher reference names the risk, and issue #6105 records it.

### Layers

Each layer refuses alone.

| Hostile input | Layers |
| --- | --- |
| A link, a pipe or a file of another user | `os.Root`; the check of the step child; the check of the launcher on the descriptor |
| A file above the limit | the size check of the launcher; the limit of the route; the limit of the store |
| Another claim, an ended claim after the window, or a step that did not start | the session check; the check of the step in the service; the condition of the SQL statement |
| Other bytes than the signed hash | the proof of the request; the hash of the received bytes |
| A read with a job token | the route table; the service |
| A read with no fresh authentication or without the right | the route table; the service |
| A `store` over a newer version | the service; the condition of the SQL statement |
| A name or a text of the step in a log | the file name is a constant; the reasons are constants |

### Alternatives

- **Push the file from the launcher again.** The server refused that upload for a
  reason, for example an ended claim. A second try would hide the reason.
- **Outcome unknown.** It would hide the exit code, and decision 3 of ADR 439 keeps
  the result.
- **Push first, then release.** The lock belongs to the job, so the server refuses
  the push of the person.
