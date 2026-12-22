## Context

A restore writes a new state version in several steps. For OpenTofu, the
workspace service creates a pending version, copies the blob and finalizes the
version. For Pulumi, the update service creates, starts and saves an update of
kind `restore`, and then ends it. The new state becomes current in one
transaction: the finalize (OpenTofu) or the end of the update (Pulumi).

## Decisions

1. **The entry commits with the write that makes the state current.** The
   OpenTofu entry goes into the finalize transaction
   (`StateStore.FinalizeRestore`). The Pulumi entry goes into the transaction
   that ends the restore update (`UpdateStore.SaveUpdateWithEntry`). A restore
   without its entry cannot commit.
2. **The handler fills a template.** The adapter builds the entry from the
   request (the facts of the request and the principal), as other change
   entries do, and adds the change `gate-decision` with the record ID from the
   state.write admission. The service adds the time, the stable unit ID, the
   new version and the restore changes.
3. **Three checks, each one alone.**
   - Service: the template must be a `change` with the outcome `success` in
     the namespace of the unit, name no other unit ID, and validate. The check
     runs before the restore writes anything.
   - Store: `workspace.CheckRestoreEntry` and `stack.CheckRestoreEntry` refuse
     an entry that does not name the unit, the new version and the copied
     version of the restore, or that is not a success change. The store also
     validates the entry and its namespace, as every audited transaction does.
   - Handler: the entry comes only from the authorized object and principal.
4. **No entry for a refusal of the restore itself.** The gate refusals keep
   their `denied` entries. A store refusal and a retry write nothing.

## Risks

- The port gains two methods. Every store and fake implements them. The
  storefault adapter uses the fault names of the existing finalize and save,
  so a fault test still reaches a restore.
