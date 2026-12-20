## 1. Tests first

- [x] 1.1 Add the hostile table of `orderBlobs` (order, repeat, another size, MD5 or seal flag), the tests of `recordCopy` and of the blob list view, and the backup tests of a repeated key and of a key with two contents. Check: `go test ./pkg/backup -run 'OrderBlobs|RecordCopy|CopiedBlobs|RepeatedBlobKey|TwoContents|NilList'`.

## 2. Work

- [x] 2.1 Remove the set of added keys from the collector, sort and drop repeats in `orderBlobs`, and build the manifest from the sorted list. Check: `go test -race ./internal/store/blobrefs ./pkg/backup/...` passes, and the benchmarks before and after are in the pull request body.
