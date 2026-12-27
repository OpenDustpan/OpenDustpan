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
order. Both results must match the export. The CLI sends its batches one after the
other, but the entries of one batch can have another order. That is so in some
cases with a refresh, for example `v3.268.0-refresh-links`.

## Record the cases of a release

```sh
make journal-corpus VERSIONS=3.268.0
```

`VERSIONS` holds one or more releases, separated by commas. The target writes the
folders of those releases again, removes the folders of cases that the recorder
does not have now, and then runs the tests of the corpus. It needs
Python 3 with `venv` and a network connection for the CLI and its Python SDK. A
release that is newer than the range that the server accepts can be recorded too.
Remove the folders of a release that leaves the range.

The programs use the provider in `e2e/testdata/journalcorpus`. It makes no real
resource. The cases are in `e2e/journal_corpus_cases_test.go`. They hold no
secret. The recorder writes a fixed address for the server, and `outside` for the
directory of a source file that is not in the project. It refuses a file that
still holds the token, the host name or a directory of this machine, a URL of
another server, `localhost`, an IPv4 address, or a path below a usual root
directory such as `/usr` or `/home`.

It also refuses a case if the two servers had different states at the start of the
update, or if an entry is missing or came two times. The recorder reads a batch
before the server answers, so a batch that the server refused shows in that way.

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
| `failed-replace` | Creates the new resource and fails in the delete of the old one, so the state holds both | each |
| `after-failed-replace` | Deletes the old resource of `failed-replace` | each |
| `failed-replace-delete-first` | Deletes the old resource and fails in the create of the new one | each |
| `after-failed-replace-delete-first` | Creates the new resource of `failed-replace-delete-first` | each |
| `delete` | Deletes one resource | each |
| `destroy` | Deletes all resources | each |
| `refresh` | Finds that a resource is gone and removes it, although another one depends on it | each |
| `refresh-change` | Finds another value of a resource | each |
| `refresh-links` | Finds that a resource is gone that others name as `parent`, `deletedWith` and `replaceWith` | each |
| `refresh-pending` | Refreshes a stack that has a pending create, which stays | each |
| `up-refresh` | Does the same as `refresh` at the start of an update, which creates it again | each |
| `read` | Reads a resource that the program does not own | each |
| `import` | Imports a resource | each |
| `failed-create` | Fails in a create, after another resource is updated | each |
| `failed-update` | Fails in an update | each |
| `failed-start` | Creates a resource whose start fails | each |
| `failed-delete` | Fails in a delete | each |
| `crash` | Stops in a create: the CLI gets SIGKILL, then `pulumi cancel` runs | each |
| `after-crash` | Updates a stack that has a pending create | each |
| `crash-update` | Stops in the update of a resource | each |
| `after-crash-update` | Updates a stack that has a pending update | each |
| `clear-pending` | Refreshes with `--clear-pending-creates`. The CLI removes the pending create and saves the state before the update starts, so the journal and `base.json` hold no pending operation | each |
| `old-state` | Updates a state whose resources name no provider | each |
| `old-state-failed` | Does the same and fails before it reaches the old resource | each |
| `after-integrity-error` | Updates a state with a recorded integrity error | each |
| `taint` | Replaces a resource that is marked with `taint` | each |
| `target-other-than-taint` | Updates one resource with `--target`, and another one keeps its `taint` | each |
| `refresh-before-update` | Updates a resource whose provider asks for a refresh first | each |
| `extension`, `after-extension`, `refresh-extension` | Uses an extension of a package | each |
| `bytes`, `after-bytes` | Has an output that is not valid UTF-8 | 3.254.0 and later |
| `snippet-create`, `snippet-update`, `snippet-delete`, `after-snippet`, `refresh-snippet` | Uses `pulumi do` on one resource | 3.262.0 and later |
| `state-migration` | Migrates the state of a component and its child | 3.264.0 and later |
| `state-migration-failed` | Does the same and fails before the program names the child | 3.264.0 and later |
| `state-migration-after-refresh` | Finds that a resource is gone and fails to create it again, then migrates the component while another resource still depends on the removed one. It uses `--refresh --run-program --continue-on-error` | 3.264.0 and later |

A release can be missing for these reasons:

- `bytes`: CLI 3.250.0 cannot read or write a byte string that is not UTF-8. The
  journal entry has no field for it before 3.254.0.
- The snippet cases: `pulumi do` in 3.250.0 has no flag for an input and does not
  write a snippet. 3.262.0 is the oldest release that was tried and works.
- The cases of a state migration: the Python SDK before 3.264.0 has no state migration.

The cases together hold each kind of journal entry from 0 to 10.

No recorded case holds these forms, because no program was found that makes the
CLI send them. The tests of `internal/pulumijournal` that build their entries by
hand cover them:

- a success that removes a resource which the same update made;
- a refresh that removes or changes such a resource;
- a success that is part of a refresh;
- a state migration that patches the base or the new states;
- a state migration after a mark for a delete or a replacement;
- the outputs of a resource that the update does not touch otherwise;
- an entry that marks a new resource of the same update for a delete or a
  replacement.

## Synthetic cases

`state-migration-replace` and `state-migration-patch` are written by hand. They
cover a state migration that replaces the whole layout, and one with patches of
the base and of the new states. The recorded cases hold only the form that the CLI
picked for their program. The refused shapes are not in the corpus. The tests in
`replay_test.go` and `verify_test.go` of `internal/pulumijournal` cover them.

## Comparison

The comparison leaves out what differs between two runs of the same update:

- the manifest, and the `created` and `modified` times of each resource;
- each ID that the engine assigns: it is replaced with a numbered marker, so a
  reference to another provider still differs;
- the order of the resources: the checkpoint lists them in the order in which the
  engine completed them, and the replay lists them in journal order. The order of
  two resources with one URN must be equal.

It also leaves out two differences between the replay and a checkpoint. The
replayer of the Pulumi CLI has the first one as well:

- A property that depends on no resource. After a refresh, the replay leaves it out
  of `propertyDependencies`. The engine reads a missing property in the same way.
- An empty list of resources. The CLI leaves the member out.

Each other difference fails, also in the version of the deployment and in the
list of its features. `TestNormalize` in `pkg/stack/replayertest` shows it for
another version, another list of features, a lost resource, a lost or changed dependency, a changed output, a lost
pending operation and others.

The replay keeps a member of `metadata` that it does not know. The CLI drops it
when it saves a state. No recorded case has such a member.
