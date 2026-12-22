## Context

One window, two names. The fix is a rename, so the bug class (two names for
one concept) goes away with the old name. No check is added.

## Contract

`GET /api/server/session-policy` and the answer of `PATCH` (action
`server:read-tokens` to read, `server:manage-sign-in` to change):

```json
{"updatedAt": null, "idleSeconds": 900, "maxLengthSeconds": 43200,
 "freshAuthSeconds": 900, "freshAuthDefault": true}
```

`PATCH` body: one or more of `idleSeconds`, `maxLengthSeconds`,
`freshAuthSeconds` (seconds: 0, or 60 to 900). An unknown field, the old
`tokenFreshnessSeconds` included, answers 400.

Go (`pkg/session`):

```go
const MinFreshAuth, MaxFreshAuth, DefaultFreshAuth time.Duration
func ValidFreshAuth(d time.Duration) error // ErrInvalid
type Policy struct{ UpdatedAt time.Time; Limits Limits; FreshAuth time.Duration; FreshAuthDefault bool }
type PolicyChange struct{ Idle, MaxLength, FreshAuth *time.Duration }
```

Stored schema: no change (`token_freshness_ms` stays).

## Decisions

- The rename is mechanical (a `sed` with word boundaries over the Go files,
  then `gofmt` and `go run ./cmd/sdksurface -write`).
