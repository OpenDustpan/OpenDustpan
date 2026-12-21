## Context

The install routes read `{namespace}` from the path as a name. This change lets the same place hold the namespace ID.

## Decisions

1. **The slug is the ID.** There is no column, no port and no write.
2. **The form decides, not a search.** A value that `namespace.HasIDForm` accepts is an ID. Each other value is a name. There is no fallback from one to the other, so an address has one meaning.
3. **One resolver.** `resolveRegistryNamespace` serves each install route. It gives the object that the authorization and the handler use, so no handler reads the path value.
4. **File URLs stay as they are.** A document that is read under the ID holds signed URLs with the name. They end after minutes.

## Structure

The handler gets the namespace only from the authorized object. A route cannot authorize one namespace and serve another.

## Contract

`internal/api/tfe`:

```go
type RegistryNamespaces interface {
	NamespaceByID(ctx context.Context, id namespace.ID) (namespace.Namespace, error)
}
```

It returns `namespace.ErrNotFound` for an ID that no namespace has. `RegistryConfig.Namespaces` is required: `NewHandler` returns `ErrMissingDependency` without it, and the server does not start when the registry has a public URL and no issuer store.

`pkg/namespace`: `func HasIDForm(s string) bool`.

The routes, the documents, the action `registry:read` and the error codes do not change. An unknown ID is 404 `registry.not-found`. A failed read of the namespace is 500 `server.internal`.

## Layers (defense in depth)

| Layer | Guard | Hostile test |
| --- | --- | --- |
| boundary | The value has the form of an ID or passes the rule of a name. | Dot segments and an ID in capital letters: 404. |
| resolver | An unknown ID never becomes a name. | A namespace has an unknown ID as its name: not found. |
| resolver | The row must have the ID of the path. | A store that answers with another namespace: 404. |
| authorization | `registry:read` on the namespace that has the ID. | A caller with no grant: 403 and one denied entry for that namespace. |
| fail closed | An error of the store serves nothing. | A store that fails: 500 without its text. |

## Quality attributes

| Attribute | Target | Unit | Scope |
| --- | --- | --- | --- |
| namespace lookup | 1 | store reads for each request with an ID, 0 with a name | install routes |
