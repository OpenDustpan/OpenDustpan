# Journal corpus

Each folder holds one update. The conformance suite of the replayer port
(`pkg/stack/replayertest`) replays the stored batches of each case on the base
deployment and compares the result with the export.

A folder with the name `v<release>-<case>` was recorded with that release of the
Pulumi CLI. No recorded file is written or changed by hand.

## Files of a case

- `base.json`: the deployment that the server had when the update started.
- `batch-0001.json`, `batch-0002.json`, and so on: the batch bodies in arrival
  order. The file order is the arrival order. Each file holds one body of the
  form `{"entries": [...]}` with the full entry objects.
- `export.json`: the export of the stack after the same commands on a server
  with journaling off.

Each case is replayed in two orders: the suite replays the batches in arrival
order, and `TestCorpusSequenceOrder` replays the same entries in `sequenceID`
order. Both results must match the export. `TestCorpusVersion` checks the version
and the features of the result.

## Record the cases of a release

```sh
make journal-corpus VERSIONS=3.268.0
```

`VERSIONS` holds one or more releases, separated by commas. The target writes the
folders of those releases again and then runs the tests of the corpus. It needs
Python 3 with `venv` and a network connection for the CLI and its Python SDK. A
release that is newer than the range that the server accepts can be recorded too.
Remove the folders of a release that leaves the range.

The programs use the provider in `e2e/testdata/journalcorpus`. It makes no real
resource. The cases are in `e2e/journal_corpus_cases_test.go`. They hold no
secret. The recorder writes a fixed address for the server, and `outside` for the
directory of a source file that is not in the project. It refuses a file that
still holds an address, a directory, the host name or the token of the machine.

When a case differs, find the reason before you change the comparison. A
difference means that the replay builds another state than the CLI.

## Cases

| Case | What the update does | Releases |
|---|---|---|
| `create` | Creates two resources and an output on an empty stack | each |
| `same` | Changes nothing | each |
| `update` | Updates a resource in place | each |
| `change-outputs` | Changes only the outputs of the stack | each |
| `replace` | Creates the new resource, then deletes the old one | each |
| `replace-delete-first` | Deletes the old resource first | each |
| `delete` | Deletes one resource | each |
| `destroy` | Deletes all resources | each |
| `refresh` | Finds that a resource is gone and removes it, although another one depends on it | each |
| `up-refresh` | Does the same at the start of an update, which creates it again | each |
| `read` | Reads a resource that the program does not own | each |
| `import` | Imports a resource | each |
| `failed-create` | Fails in a create, after another resource is updated | each |
| `failed-update` | Fails in an update | each |
| `failed-start` | Creates a resource whose start fails | each |
| `failed-delete` | Fails in a delete | each |
| `crash` | Stops in a create: the CLI gets SIGKILL, then `pulumi cancel` runs | each |
| `after-crash` | Updates a stack that has a pending operation | each |
| `clear-pending` | Refreshes with `--clear-pending-creates` | each |
| `old-state` | Updates a state whose resources name no provider | each |
| `old-state-failed` | Does the same and fails before it reaches the old resource | each |
| `after-integrity-error` | Updates a state with a recorded integrity error | each |
| `taint` | Replaces a resource that is marked with `taint` | each |
| `refresh-before-update` | Updates a resource whose provider asks for a refresh first | each |
| `extension`, `after-extension` | Uses an extension of a package | each |
| `bytes`, `after-bytes` | Has an output that is not valid UTF-8 | 3.254.0 and later |
| `snippet-create`, `snippet-update`, `snippet-delete`, `after-snippet` | Uses `pulumi do` on one resource | 3.262.0 and later |
| `state-migration` | Migrates the state of a component and its child | 3.264.0 and later |
| `state-migration-failed` | Does the same and fails before the program names the child | 3.264.0 and later |

A release can be missing for these reasons:

- `bytes`: CLI 3.250.0 cannot read or write a byte string that is not UTF-8. The
  journal entry has no field for it before 3.254.0.
- The snippet cases: `pulumi do` in 3.250.0 has no flag for an input and does not
  write a snippet. 3.262.0 is the oldest release that was tried and works.
- The cases of a state migration: the Python SDK before 3.264.0 has no state migration.

The cases together hold each kind of journal entry from 0 to 10.

## Synthetic cases

`state-migration-replace` and `state-migration-patch` are written by hand. They
cover a state migration that replaces the whole layout, and one with patches of
the base and of the new states. The recorded cases hold only the form that the CLI
picked for their program. The refused shapes are not in the corpus. The tests in
`replay_test.go` and `verify_test.go` of `internal/pulumijournal` cover them.

## Comparison

The comparison leaves out what differs between two runs of the same update:

- the manifest, the `state` of the secrets provider, and the `created` and
  `modified` times of each resource;
- each ID that the engine assigns: it is replaced with one fixed marker;
- the order of the resources: the checkpoint lists them in the order in which the
  engine completed them, and the replay lists them in journal order.

It also leaves out three differences between the replay and a checkpoint. The
replayer of the Pulumi CLI has the first two as well:

- The version of the deployment. The CLI lowers version 4 to 3 in a checkpoint for
  a server that does not name version 4 in its capabilities. A replay does not
  lower it.
- A property that depends on no resource. After a refresh, the replay leaves it out
  of `propertyDependencies`. The engine reads a missing property in the same way.
- An empty list of resources, and empty metadata. The CLI leaves the member out.
