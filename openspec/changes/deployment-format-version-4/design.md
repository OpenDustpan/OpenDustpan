## Context

The CLI saves a state in four ways: a full save, a sequenced full save, a delta save and journal entries. An import and a restore write a state too.

## Decisions

1. **The CLI decides, the server keeps.** The server advertises version 4, stores the list and answers it. It does not compare the list with the version of a CLI.

2. **The envelope of a sequenced save.** This save sends the state as one text with its version and its features. The shape check already streams that text once, so it also returns the features. The save stores them in the row. The stored bytes do not change, because the next delta counts bytes in them. When the text repeats the member, the last one wins, as in the CLI.

3. **Bounds.** A list has at most 64 names, and each name is not empty and has at most 128 bytes and no NUL character. The CLI knows 8 features, and the longest name has 25 bytes. The service checks the bounds for each save, import and restore, and for a state that the server built from a journal.

4. **The byte strings of a journaled update.** The replay computes the features from the resources that it writes. It cannot do this for `byteString`: a byte string inside a secret is encrypted, and only the journal entry of the resource names it. A resource with no entry in the update has only the list of the base state. So the replay keeps `byteString` while a resource or a pending operation of the base stays that no entry replaced. The replayer of the CLI drops the feature there.

## Contract

- `GET /api/capabilities` has the entry `{"capability":"deployment-schema-version","version":1,"configuration":{"version":4}}`.
- `GET /api/stacks/{org}/{project}/{stack}/export` and `.../export/{version}` answer `features`, a list of strings, when the state has some.
- A list that breaks a rule is answered 400, as each other state that the CLI cannot read.

## Risks

- A team with a CLI older than v3.254.0 can meet the refusal of the CLI after an update of the server. The guide and the release note say so.
- A full save that repeats the bytes of the save before it writes nothing, also when only its list differs. The CLI computes the list from the same bytes, so it does not send such a save.
- The version comes from the request, and the features of a sequenced save come from its envelope. The CLI writes one version in both places. The server does not compare them. A client that sends a list with version 3 gets both back as it sent them, and the CLI reads the list from version 4 on.
- A journaled state can name `byteString` longer than a state without journaling: when an update replaces the only resource with a byte string and gives no entry for another resource, for example with a target. The server cannot tell which resource of the base had the byte string. An update that writes each resource removes the name.
- A state that an earlier build saved with no list can hold a byte string in a secret. The server cannot see it. A journaled update that gives no entry for its resource leaves the state without `byteString`, until an update writes that resource. The release note names `pulumi up` without `--target` as the step that gives the full list.
