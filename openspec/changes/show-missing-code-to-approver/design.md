## The scan

The handler of `source.fetch` streams the pack to the blob store today and keeps no copy. A delta can name a base anywhere in the pack, so the scan needs a file that it can read at any offset.

1. The handler writes the pack to a temporary file, and to the blob store, at the same time.
2. After the hash and the size are correct, `gitpack.Read` checks the pack and computes the ID of each object.
3. The scan walks the trees from the commit. A gitlink is a submodule. A blob of at most 1,024 bytes whose content `source.ParsePointer` accepts is a Git LFS file. A link is never one.
4. The handler applies the filter, and makes the snapshot ready with the record.
5. The handler removes the temporary files at each end. A start of the server removes the files that a killed process left.

A pack that the reader refuses fails the fetch for good, with the reason of the reader. The launcher would refuse the same pack later.

## Costs

| Cost | Limit |
| --- | --- |
| Temporary disk of one fetch | the pack (2 GiB) and the results of deltas (8 GiB) |
| Fetches at the same time | 4 for each worker, so at most 40 GiB. The operator guide names the number and the directory |
| Time | inside the 45 minutes of one attempt |
| Memory | one object of a delta or one tree, and about 300 bytes for each object |

Task 1.3 measures the time and the disk for a repository of a usual size and for the limits. If the measured disk of a usual repository is above two times its pack, the scan gets a mode that keeps no result of a delta that is a blob above 1,024 bytes and that no other delta names.

## Layers

The pack comes from a Git host, and its content is from anyone who can push. The paths go to a database, an API and a terminal.

1. **Boundary.** The reader refuses a pack that is not correct or is above a limit, and never gives content that does not match its ID.
2. **Scan.** It has limits of its own for the depth and the number of entries, the same as the launcher has. A tree that names itself or that has too many levels fails the fetch.
3. **Domain.** The type of the record has a constructor. It refuses a negative count, a count above 500,000, more than 50 paths, more paths than the counts say, an unknown kind, and a path that is empty, longer than 4,096 bytes or not UTF-8, or that has a control, format or separator character. The scan quotes such a path first.
4. **Store.** The column has a check for its size and for valid JSON. A read goes through the constructor, so a changed row gives an error and never a notice of "complete".
5. **Use.** The CLI writes a path through its text filter. JSON encodes it in the API.
6. **Authorization.** The counts need the right to read the job. The paths need the right to read the plan.

The scan fails closed: with an error, the snapshot is not ready and no launcher gets the code.

## Storage

`source_snapshots` gets one column for the record, in the baseline of each dialect. The phase in the job row gets the same record. A snapshot or a job from before this change has none, and the API gives `null`.

The end of a phase reads the record of the snapshot that the job is linked to. A phase of a job with no commit has no record.

## The redaction of a plan

The plan summary of a redacted plan answers 410, so it gives no path. The counts stay in the job answer. The transaction of the redaction removes the paths from the phase.
