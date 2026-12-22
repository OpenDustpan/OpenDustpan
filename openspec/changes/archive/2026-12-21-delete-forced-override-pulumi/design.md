## Decisions

1. **One action, data family.** `identity.ActionUnitDeleteForced = "unit:delete-forced"`, in the catalog and in the data family of `pkg/access`. No built-in role below `admin` holds it.
2. **The handler checks at the point of use.** `deleteStack` with `force` asks `stack.Service.HasResources`. With resources, it authorizes `unit:delete-forced` on the stack through the refusal recorder (a refusal writes a denied entry and answers 403), then calls `ForceDelete` with the audit entry action `unit:delete-forced`. Without resources, it calls `ForceDelete` with `unit:manage`, as before.
3. **The service refuses alone.** `ForceDelete` counts the resources when the entry does not name `unit:delete-forced`, and returns `ErrDeleteOverride` for a stack with resources. A read failure fails the delete. No structure makes the check unneeded: the stack service holds no authorizer, so the entry action is the proof that the handler checked.
4. **Error answer.** `ErrDeleteOverride` answers `403` `{"code":403,"message":"Forbidden: ..."}` with the error code `access.denied`.

## Contract

```go
package identity
const ActionUnitDeleteForced Action = "unit:delete-forced"

package stack
var ErrDeleteOverride error
func (s *Service) HasResources(ctx context.Context, ref Ref) (bool, error)
// ForceDelete returns ErrDeleteOverride for a stack with resources when e.Action is not "unit:delete-forced".
func (s *Service) ForceDelete(ctx context.Context, ref Ref, e audit.Entry) error
```

`DELETE /api/stacks/{namespace}/{project}/{stack}?force=true` of a stack with resources: needs `unit:manage` and `unit:delete-forced`. A refusal answers `403` with `errorCode` `access.denied`. No stored schema changes.
