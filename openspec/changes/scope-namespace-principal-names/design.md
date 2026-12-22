## Context

The server finds a principal by its subject in the authorizer, the tokens, the job approvals and the locks. The subject is also the only identity in many stored records. A subject that is a stable ID makes each of these correct without a change.

## Structure

- `principal.Principal` keeps its name in an unexported field. Only the create of the service and the read of a stored row (`principal.WithStoredName`) set it. The store checks the subject against the ID on each insert (`principal.CheckNamespaceSubject`). So no code stores a service principal of a namespace with a chosen subject.
- The table constraint `principals_name` refuses each row that breaks the rule. A restore and a direct write meet it too.
- The audit store fills the name and the namespace of the subject in the transaction of the append, from the row of the principal. The writers of entries do not pass them, so no writer can forget or forge them. The fields are unexported in `audit.Entry`.

## Contract

```go
// package principal
const NamespaceSubjectPrefix = "namespace-principal:"
func IsNamespaceSubject(subject string) bool // ASCII letters ignore case
func ValidateName(name string) error         // ErrInvalid, ErrReservedSubject
func CheckNamespaceSubject(p Principal) error // ErrInvalid, ErrReservedSubject; each store insert calls it
func (p Principal) WithStoredName(name string) Principal // for a store that reads a row
func (p Principal) Name() string             // empty for each other principal
func (p Principal) ListKey() string          // the name, or the subject of a principal with no name
var ErrAmbiguousSubject error                // two principals have the subject

// CreateNamespacePrincipal returns ErrAlreadyExists when a principal that
// exists in the namespace has the name.
// ListNamespacePrincipals orders and filters by the name.

// package audit
func (e Entry) SubjectName() string
func (e Entry) SubjectNamespace() namespace.Name
```

| Dialect | Table | Change |
| --- | --- | --- |
| SQLite | `principals` | column `name TEXT`, constraint `principals_name`, unique index `principals_namespace_name (namespace_id, COALESCE(name, subject)) WHERE deleted_at_ms IS NULL AND namespace_id IS NOT NULL` |
| PostgreSQL | `principals` | the same, with `COLLATE "C"` |
| both | `audit_entries` | columns `subject_name` and `subject_namespace`, `TEXT NOT NULL DEFAULT ''` |

The unique index `principals_subject` stays. The new index uses the key of the list: the name, or the subject of a person of the namespace. So two rows never have one key, and a cursor never skips a principal in a walk over the grants.

`POST /api/server/namespaces/{namespace}/principals` takes `subject` (the short name: 1 to 128 characters, `^[A-Za-z0-9][A-Za-z0-9._@+-]*$`) and `displayName`. The action stays `namespace:manage-principals`. The answer 201 is:

```json
{"id": "prn-...", "subject": "namespace-principal:prn-...", "name": "ci-deploy", "namespace": "acme", "kind": "service"}
```

`name` is empty for a principal of the installation. Each entry of the audit routes gets `subjectName` and `subjectNamespace`. The query `prefix` of the list matches the start of the name.

## Layers (defense in depth)

| Layer | Guard | Test that sends hostile input to it |
| --- | --- | --- |
| HTTP handler | the form of the short name | a name with `:`, `/`, a space, and the prefix |
| service | `ValidateName`, `ValidateSubject`, and the sign-in methods refuse the prefix | each letter case of the prefix |
| store | the insert compares the subject with the ID | a row with the ID of another principal |
| database | `principals_name`, `principals_subject`, `principals_namespace_name` | a direct insert |
| authorizer | two rows for one subject are an error | a read port that gives two principals |

## Risks

- A raw subject is an ID. A person needs the name next to it. The API and the audit log give it.
- Each audit append of such a principal reads one row by its primary key.
