### The forced delete of a workspace checks its resources

- `DELETE /api/v2/organizations/{organization}/workspaces/{workspace}` counts the
  resources of the current state. A workspace that still holds resources, or
  whose state the server cannot read, needs the action `unit:delete-forced`. Of
  the namespace roles, only `admin` holds it. Earlier builds needed `unit:manage` only.
- Without the action, the answer is 403 with `workspace.delete-override`. When the
  state changes during the delete, the answer is 409 with
  `workspace.state-changed`.
- In the Go SDK, `workspace.Service.Delete` is now `SafeDelete` and `ForceDelete`,
  and `workspace.Store.DeleteWorkspace` gets the counted state and a delete mode.
- What to do: run `tofu destroy` before `tofu workspace delete`. A script that uses
  `-force` for a workspace with resources needs a principal with
  `unit:delete-forced`.
