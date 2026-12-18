## Design

The batch reads match the single reads: the version read returns each stored row, the workspace read returns the live rows with the namespace ID, and the key read returns each key of the named scopes. A missing row is not an error; the caller matches each row by its ID or scope. The PostgreSQL statement for keys matches the namespaces and the stack IDs apart, so the adapter and the key page both keep only the rows of the scopes that the caller named.

The page of `workspace.Service` holds maps of the rows and a function that opens state with the keys that one read loaded. `openLoadedState` is the one place that checks that the key names the workspace and the version that it resolves to, so a single open and a page open apply the same check. `Sealer` gets `LoadStateKeys`, which never creates a key.

The copy loop of the backup prepares a page when it reaches a blob that is past the last page. A page holds the sealed blobs of the next 500 references, so the number of reads is 3 for each page and does not depend on the number of state versions.
