## Structure

The diff service holds no store and no authorizer of its own: it reads each
side with `profile.Service.Read`, so the checks of a read and of a reveal stay
in one place. It opens sealed values only to compare them, with the sealer of
the profile service, and clears them after the compare. The types are in
`internal/profilediff`, so no new type joins the public SDK surface.

The line diff is a pure function with a bound on the edit count, so a large
or hostile document cannot make the diff slow or large in memory.

## Contract

```go
// internal/textdiff
type Op byte // Keep ' ', Remove '-', Add '+'
type Line struct { Op Op; Text string }
const MaxEdits = 1000
func Lines(a, b string) []Line
func Unified(a, b string) string

// internal/profilediff
type Change string // "unchanged", "changed", "added", "removed"
type Side struct {
	Target   profile.Target
	Revision int
	Tag      profile.TagName
}
type Request struct {
	From, To Side
	Reveal   bool
	Fresh    func() error
}
type SecretChange struct {
	Path     string
	Change   Change
	From, To *string
}
type Result struct {
	From, To profile.View
	Text     string
	Secrets  []SecretChange
}
var ErrMissingDependency error
func New(profiles *profile.Service, sealer profile.Sealer) (*Service, error)
func (s *Service) Diff(ctx context.Context, a *profile.Actor, req Request) (Result, error)
```

- `Diff` returns `profile.ErrInvalid` for two namespaces, and the errors of
  `profile.Service.Read`: an error that wraps `identity.ErrDenied`,
  `profile.ErrFreshRequired`, `profile.ErrNotFound`, `profile.ErrInvalid`
  (`internal/profilediff/profilediff_test.go`, `TestDiffRefusals`).

API (prefix `/api/dustpan/v1/namespaces/{namespace}`):

| Method and path | Action | Query | Answer |
| --- | --- | --- | --- |
| `GET /profiles/{profile}/diff` | `profile:read`; `profile:open` with `showSecrets` | `from` (required), `to` (default `latest`), `toProfile`, `showSecrets` | 200 `{"from":{"profile","name","revision"},"to":{...},"text":"...","secrets":[{"path","change","from"?,"to"?}]}`; 400; 403; 404 |

A reveal answers `Cache-Control: no-store`. No stored schema changes.
