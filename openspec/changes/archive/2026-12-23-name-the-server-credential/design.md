## Context

`gate.Subject` gives the policies the principal of a call. `principalSubjects.Subject` builds it from the request principal and its record.

## Structure

The rule about the housekeeping is in one place, `checkLimits` in `pkg/gate/access.go`, which each check of an access limit passes. `Subject.Housekeeping` is set in one place, from the record and the credential, so no caller can claim it.

## Contract

```go
const CredentialServer CredentialKind = "server" // pkg/gate

type Subject struct {
	Housekeeping bool
	// the other fields do not change
}

type Engine interface {
	LimitNamesServer(ctx context.Context, text string) (bool, error)
	// the other methods do not change
}
```

`LimitNamesServer` returns an error for a text that does not parse. The conformance case is `limit-names-server`.

No route, table or column changes. `PUT` of an access limit has one more reason for 422 `gate.invalid`.

## Layers (defense in depth)

| Layer | Guard | Hostile test |
| --- | --- | --- |
| Authenticator | No client credential becomes `server` (it exists on main). | `TestRefuseNamespaceServiceSubjects` in `pkg/principal` |
| Subject, the kind | A principal with the credential `server` that is not a service is refused. | `TestSubjectOfTheServerCredential` ("person", "no kind") |
| Subject, the housekeeping | Only the exact built-in record with the credential `server` counts. | `TestSubjectOfTheServerCredential` ("housekeeping record with a token", "record that looks like housekeeping") |
| Limits | A limit that the engine cannot read is not skipped. | `TestUnreadableLimitHoldsForTheHousekeeping` |
| Limits | An automatic start meets each limit. | `TestLimitsOnTheWorkOfTheServer` ("autostart") |
