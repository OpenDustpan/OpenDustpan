## Contract

`unphasedEndRefusalFacts` returns the namespace and the job for the entry. Its context is `context.WithTimeout(context.WithoutCancel(ctx), 5s)`.

## Layers

The recorder writes the entry on its own context. The detached context keeps a closed client from removing the job and the namespace, and the deadline keeps a silent store from holding the goroutine. The test uses stores that never answer, a canceled request and synctest, and it fails when the deadline is removed.
