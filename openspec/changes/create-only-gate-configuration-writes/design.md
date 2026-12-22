## Context

The four kinds share the helper `expectedVersion` in `internal/api/server/gate_config.go`. The store compares the version in the transaction of the write.

## Decisions

1. **One helper for the four kinds.** `expectedVersion` returns the unexported type `putVersion`: the version that the put replaces, and whether the request only makes an object. Its method `failure` turns the conflict of a create-only write into the 412. So no handler has a rule of its own.
2. **The store decides.** The handler reads the object first only to give an early answer. A create-only put gives the store version 0. The store refuses it in the transaction of the write when the object exists, also when another request made it after the read.
3. **Only the value `*`, one time.** Each other value, a second header and an `If-Match` beside it answer 400. A precondition that the server does not understand must never be ignored, because the write would then replace the object.

## Contract

`PUT` of these paths, below `/api/dustpan/v1`, at the installation, a namespace, a collection and a unit: `gates/{id}`, `access-limits/{id}`, `approval-rules/{id}`. `PUT` of `approval-default` at the same scopes without the installation.

- Request header: `If-None-Match: *`. The body and the authorization action do not change.
- 200 with the object and `ETag: "1"`: the object is new.
- 412 with the `errorCode` `gate.object-exists`: the object exists, and nothing changed.
- 400 with the `errorCode` `request.if-none-match-invalid`: another value, more than one value, or an `If-Match` header too.
- API description: `components.parameters.IfNoneMatch`, an optional string.
- Go client: the call option `WithCreateOnly() CallOption`. It returns `ErrOption` for an operation that does not take the header, and together with `WithIfMatch`.
- TypeScript client: the input member `createOnly?: boolean`.

## Layers (defense in depth)

| Layer | Guard | Hostile test |
| --- | --- | --- |
| HTTP handler | An allowlist of one value for the header | `TestCreateOnlyPutRefusesAnUnclearPrecondition` |
| Store | The version check in the transaction of the write | `TestCreateOnlyPutIsCheckedInTheWrite` hides the object from the read of the handler |
| Idempotency | The header is part of the request digest | `TestIfNoneMatchIsPartOfTheRequest` |

## Risks

- A proxy that removes `If-None-Match` turns a create-only put into a put that replaces. The reference tells a caller nothing about this, because a proxy that removes request headers also breaks `If-Match`.
