# Strict claims take turns

Two applies on one workspace can run at the same time when they change
different resource instances. A plan that reads a data source is different: the
data source can read a thing that the other apply changes, and the addresses do
not show it. The claim of such a plan is a strict claim. It takes turns with
every other claim of the workspace.

## See the case of a claim

List the claims of the workspace:

```sh
printf 'Authorization: token %s\n' "$TOKEN" | curl -s -H @- -H "Dustpan-Release: $RELEASE" \
  https://dustpan.example.com/runner/v1/workspaces/$WS/claims
```

The field `strictCase` has one of these values:

| Value | What it means |
| --- | --- |
| empty | The server compares the claim by its addresses. |
| `data-source` | The plan reads a data source. |
| `data-source-unproven` | The server cannot read the plan of the job, or the job has no plan. |
| `whole-workspace` | The server claimed the whole workspace for a job that applies. See [The claim of an apply job](claims.md#the-claim-of-an-apply-job). |

## Wait for the other apply

The server refuses a strict claim while another claim is accepted, and every
other claim while a strict claim is accepted. It answers 409 `claim-overlap`,
and the message names the blocking claim and the case. The job ends as
`blocked`. It does not start again by itself: start a new job after the blocking
claim ends. [Read a refused claim](refused-claims.md) shows how to find the
blocking job.

The base of a strict claim must be the current state version. For 422
`claim-stale-base`, plan again from the current state.

## Upload the state

The job of a strict claim uploads its state as each other job does. The server
stores the data resources, the outputs and the managed instances of the claim,
and sets the serial. It refuses these uploads and stores no state version:

| Upload | Answer |
| --- | --- |
| It changes a managed instance outside the claim. | 422 `state-version.invalid` |
| It has another lineage, another provider for a managed resource, or an encrypted state. | 423 `state-version.whole-unit-locked` |
| Another version became current after the base. | 409 `state-version.base-superseded` |
| The claim ended. | 409 `claim.ended` |

While the strict claim is live, the server answers 423 to every state write of
another caller: an upload with no claim, a write through the HTTP backend, and a
restore. Wait until the job ends.

The answer to a restore and to a write through the HTTP backend names the claim,
its job and its case. The answer to an upload does not: the upload URL gives no
permission to read the claims. List the claims of the workspace to see which job
holds it. The log of the server names the claim, its job and its case.

The job of the claim can also write its state through the HTTP backend. The
server then stores the state as the job sent it, and does not compare it with the
addresses of the claim. The history shows that version with no claim and no case.
If another version became current after the base, the server answers 409.

A refused upload comes after the apply made its changes. One possible cause is a
managed resource outside the claim that changed outside OpenTofu: the plan can
hold its new values, and then the upload holds them too. Start a new job on the
workspace. Its plan reads the real resources again. The new claim must also name
each resource that changed outside OpenTofu. If it does not, the server refuses
the next upload for the same reason. Alternatively, first change that resource
back to the values in the state. A resource that the refused apply created is not
in the state: import it, or delete it.

Do not force-unlock the workspace while the job applies. A force-unlock can write
a state version that replaces the base. The server then refuses the upload of
the job with 409 `state-version.base-superseded`.

## Read the case in the history

Read the history of the workspace, as
[Read the history of merged state versions](merge-history-and-audit.md) shows.
The item of the version has the case in `strictCase`:

```sh
printf 'Authorization: Bearer %s\n' "$TOKEN" | curl -s -H @- \
  "https://dustpan.example.com/api/dustpan/v1/namespaces/$NS/units?at=$TIME&history=$WS"
```
