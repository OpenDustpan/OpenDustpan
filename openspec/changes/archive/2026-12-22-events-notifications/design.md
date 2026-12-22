## Context

The outbox, the subscriptions, the dispatcher and the signed webhook sender are on main. The missing part is the producer. The job store has one shared core for both dialects, `internal/store/jobstore`, and each change of a job state goes through it.

## Decisions

1. **Append in the job store, in the transaction of the change.** A service that appends after the write can lose the notification in a crash. The four paths that store a state (`Create`, `applyIn`, `closeRow`, `RequireDefaults`) append after they store the job. The dialect adapter sets the scope from the live namespace of the transaction, so a caller cannot name another scope.
2. **A closed list of fields.** The notification holds the job ID, the operation, the purpose, the state, the subject that started the job, the agent and the unit. It never holds `Job.Reason`.
3. **The dedupe key.** `<job ID>/<state>`, and for a wait for approval also the version of the job.
4. **The actor.** `subject` is the subject of the first audit entry of the change, or `@server`.
5. **The states come from the job machine.** This change reads the state after a change and does not change how a state is written.
6. **Access follows the stable ID.** A job can be days old, and a new workspace can have the name of the old one. The reader of the dispatcher checks `unit:read` with the ID of the unit in the notification, not with its name, and refuses a notification with no ID.

## Layers (defense in depth)

| Layer | Guard | Hostile test |
| --- | --- | --- |
| job store | The notification is built from a closed list of fields, with no free text of a tool | A job fails with a secret in its reason; no field of the notification holds it |
| dialect adapter | The scope comes from the namespace row of the transaction, and `Validate` runs before the insert | A job of one namespace gives no notification in another namespace |
| fence | The append is in the fenced transaction of the job | A change with a stale fence leaves no notification |
| dispatcher | The creator of the subscription can read the unit with the stable ID of the event | A grant on a new unit with the old name opens nothing |
| receiver | The signature covers the ID, the time and the body | The e2e receiver refuses a request whose signature does not match its key |

## Risks

- Each change of state that gives a notification adds queries to the write. The round trip test holds the number.
- A person who can read the notifications of a namespace learns the job IDs and unit names of the namespace. The dispatcher checks the reach of the creator of the subscription before each send, as for each other type.
- A namespace row with a damaged ID refuses each change of a job that needs a notification, a cancel too. Only an edit of the database outside the server gives such a row. The change fails with an error, because a row that the outbox cannot read would stop the routing of the whole namespace.
- The outbox has no retention, so its rows stay. Another issue holds this.
