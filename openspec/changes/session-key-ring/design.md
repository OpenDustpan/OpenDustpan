## Decisions

- One ring for every cookie kind. The associated data names the kind, so a value of one kind never opens as another.
- The ring is read from SQL at the start, each minute and on an unknown key ID (at most each 10 seconds).

Numbered decisions (2026-12-07):

1. **The ring goes in `apiserver.Config`.** internal/api/server/server.go `Config` gets the NEW field `SessionKeys *session.Ring`. The routes `GET /api/server/session-keys` and `POST /api/server/session-keys/rotate` read it. A nil ring mounts neither route, as other optional fields of `Config` do. The ring is not a field of `apiserver.SignIn`, because many handlers run with `SignIn` nil, and the session-key routes are installation routes, not sign-in routes. So the 9 keyed `SignIn{` literals do not change. `pkg/dustpan/area_installation.go` sets the field from the ring that `pkg/dustpan` makes at the start (task 2.5). The 47 keyed `Config{` literals set the field: 46 set nil, and pkg/dustpan/area_installation.go sets the ring. The NEW test file internal/api/server/sessionkeys_test.go sets a ring in its own literal. (lead-approved 2026-12-07)

## Contract

```go
// pkg/session/keyring.go (NEW)
type Ring struct{ /* unexported */ }

func NewRing(store KeyStore, wrapper secret.Wrapper, clock func() time.Time, audit AuditTemplate) (*Ring, error)
func (r *Ring) Sealer() Sealer           // the seal of the access and the refresh cookie
func (r *Ring) StateSealer() StateSealer // the state of a sign-in and the nonces
func (r *Ring) Rotate(ctx context.Context, retireAll bool, e audit.Entry) error
```

Fields are unexported. `NewRing` checks that each stored version unwraps and refuses to start otherwise.

## Layers

| Layer | Check | Hostile case |
|---|---|---|
| Sealer open | kind, version, key ID, length, strict JSON | value of another kind, 4097 bytes, unknown key ID, changed byte |
| Ring | seal only after `SealsFrom`, retired never opens | version sealing early, retired version |
| Store | the append writes its audit entry in one transaction | entry that fails validation |
| Retirement | superseded version retires after longest maximum length plus reload interval | leaked old key: no forged cookie after the bound |
| Backup and output | no table, no log, error or audit field holds key material | export of a ring, failed unwrap |
| Route | read needs `installation:manage-sign-in`, shows no key; `retireAll` asks the fresh step through `freshstep.Guard` | token without the action |

## Risks

- A nonce collision after 2^32 seals of one version. The seal count of ADR 297 decision 9 adds a version at 2^27 on a replica.
