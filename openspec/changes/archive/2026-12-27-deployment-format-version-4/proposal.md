---
version: 1
---

Issue: #6220.

## Why

Persona: developer in a team that uses more than one version of the Pulumi CLI on one stack.

A program can use a feature, for example `replaceWith`, that a CLI must know to read the state. The CLI then writes format version 4 and a list of these features. An older CLI reads the list and refuses the stack before it changes a resource. The CLI does this only when the server advertises the capability `deployment-schema-version` with version 4. OpenDustpan does not. The CLI then writes version 3 with no list, and an older CLI runs the update with a state that it does not understand.

A journaled update is different today. The server builds that state, and it writes version 4 with the list. So the same program gives another export with journaling on than with journaling off.

The path after this change:

1. **Update.** `pulumi up` on a program with such a feature saves version 4 with the list, with journaling on and off.
2. **Older CLI.** `pulumi up` with a CLI that does not know the feature stops. The state does not change.
3. **Export and import.** `pulumi stack export` shows the list, and `pulumi stack import` keeps it.
4. **Guide.** `docs/guides/state-versions.md` names the features and the CLI version that reads them all.

| What the person may hit | What helps |
| --- | --- |
| `the stack '...' uses features that are not supported by this version of the Pulumi CLI: replaceWith.` | Update the Pulumi CLI. The message of the CLI says so. |
| `this stack's deployment needs support for the following features: replaceWith` | The same. |

## Evidence

- The service of the vendor answers `{"capability":"deployment-schema-version","version":1,"configuration":{"version":4}}` in its public `GET /api/capabilities`.
- `downgradeDeploymentVersionIfNeeded` in `backend/httpstate/backend.go` of the CLI lowers a version above 3 to 3, and drops the features, only when the capability of the server is 3 or lower. Its comment gives an old self-hosted service as the example. v3.200.0 has the same code.
- The CLI tests `TestCreateStackDeploymentSchemaVersion`, `TestImportDeploymentSchemaVersion` and `TestCloudSnapshotPersisterDeploymentSchemaVersion` cover both cases.
- `exportedDeployment` in `internal/api/pulumi/updates.go` has no `features` member, so an export drops the list of a journaled update today.

## Fix boundary

- `GET /api/capabilities` advertises version 4.
- The export of a stack and of one version answers `features` when the state has some.
- A sequenced save takes the features from its envelope, so its row holds them as the row of each other save does.
- A list that is not a list of strings, or that is over a limit, is refused. A name that the server does not know is kept.

Out of scope:

- A refusal by the server of an older CLI. The CLI reads the list and refuses.
- The version range of journaling.

## ADR check

**ADR 43: Pulumi journaling support.** Decision 11.4: "Both runs must give the same normalized `stack export`, as ADR 37 asks for delta uploads." Effect: this change makes the version and the features equal too, with one exception for `byteString`. The replay cannot compute one feature, `byteString`, from the resources, because a byte string inside a secret is encrypted. It takes this feature from the base state, so a journaled state can name it longer than a state without journaling. The feature can be missing only from a state that an earlier build saved with no list, until an update writes each resource with a byte string. No conflict: the resources stay equal.

**ADR 37: Checkpoints in blobs and delta uploads.** Decision 4 keeps the exact bytes of a full save and of a delta save. Effect: no conflict. The bytes stay as they are, and the server only reads the list. Decision 8 is "The server does not read state". Effect: no conflict. The server reads the envelope around the state, and its shape check already reads that envelope.

**ADR 211: Optional modules and the capabilities document.** Effect: no conflict. `/api/capabilities` is a route of the Pulumi Cloud-compatible API and not the document of that ADR.

`rg -n 'deployment-schema-version' docs/adr docs/rfc` gives no line.

## Open questions

Open questions: none.

Considered and answered:

- Does a stack that uses no such feature change? No. The CLI writes version 4 only when the state has a feature.
- What happens to a state from before the change? A checkpoint save stored version 3 with no list, and the next `pulumi up` without `--target` writes the full list. A journaled update already stored version 4 with the list, so the export shows it directly after the update of the server.
- Can the server drop a name that it does not know? No. It keeps the name, and the CLI decides.
