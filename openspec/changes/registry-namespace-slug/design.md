## Context

The install routes read `{namespace}` from the path as a name. This change lets the same place hold the namespace ID.

## Decisions

1. **The slug is the ID.** There is no column, no port and no write.
2. **The form decides, not a search.** A value that `namespace.HasIDForm` accepts is an ID. Each other value is a name. There is no fallback from one to the other, so an address has one meaning.
3. **One resolver.** `resolveRegistryNamespace` serves each install route. It gives the object that the authorization and the handler use, so no handler reads the path value.
4. **A new name cannot have the form of an ID.** `namespace.ParseNewName` holds the rule. The create handler, `namespace.Service.New` and the access service call it. The stores do not, so a restore and a start accept an old row.
5. **The read compares the ID.** The resolver finds the name of the ID, and the service reads by the name. After its reads of the releases, the service compares the ID of the namespace with the ID of the address. A match shows that the name belongs to this ID at that time. It does not cover a name that went to another namespace and came back between two reads. Main has no code that gives a name away. The download route reads the signing key after the compare. The key must have the fingerprint of the release, so a key of another namespace does not match.
6. **An unknown ID answers as a namespace that the caller cannot read.** The route checks `registry:read` on the installation. A caller without it gets 403 and one denied entry, as for a known ID and as for a name that no namespace has. A caller with it gets 404. The other routes of a namespace answer the same way: 403 for both (`registry/keys`, `units`, `collections`), or 404 for both (the organization routes of the TFE-compatible API).
7. **File URLs stay as they are.** A document that is read under the ID holds signed URLs with the name. They end after minutes.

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

`internal/registry/service`: `ServableReleases`, `ServableRelease`, `IndexedModuleReleases` and `ModuleRelease` take the `namespace.ID` of the address. An empty ID is an address with a name. They return `ErrNamespaceMoved`, which wraps `registry.ErrNotFound`, when the namespace has another ID.

`pkg/namespace`: `func HasIDForm(s string) bool` and `func ParseNewName(s string) (Name, error)`. `Service.New` returns `ErrInvalidName` for a name with the form of an ID. The create route answers 400 `namespace.invalid-name`.

The routes, the documents, the action `registry:read` and the error codes do not change. An unknown ID is 404 `registry.not-found` for a caller with `registry:read` on the installation, and 403 `access.denied` for each other caller. A failed read of the namespace is 500 `server.internal`.

## Layers (defense in depth)

| Layer | Guard | Hostile test |
| --- | --- | --- |
| boundary | The value has the form of an ID or passes the rule of a name. | The resolver alone gets dot segments, a path, a line break and SQL text: refused. |
| resolver | An unknown ID never becomes a name. | A stored namespace has an unknown ID, or the ID of another namespace, as its name: not found, and it hides nothing. |
| resolver | The row must have the ID of the path. | A store that answers with another namespace: 404. |
| create: handler, namespace service, access service | A new name must not have the form of an ID. | Each layer gets such a name directly: `ErrInvalidName`, and no row. |
| host check before sign-in | An ID is not taken as a name. | Another host and an ID: the denied entry is of the server. |
| signature check of a file URL | An ID is not taken as a name. | A bad signature and an ID: the denied entry is of the server. |
| authorization | An unknown ID gets the check of the installation. | A caller with no grant: the answer of a known ID, and one denied entry of the server. |
| service read | The namespace of the name has the ID of the address. | The ID of another namespace: `ErrNamespaceMoved`, 404 and one denied entry. |
| authorization | `registry:read` on the namespace that has the ID. | A caller with no grant: 403 and one denied entry for that namespace. |
| fail closed | An error of the store serves nothing. | A store that fails: 500 without its text. |

## Quality attributes

| Attribute | Target | Unit | Scope |
| --- | --- | --- | --- |
| namespace lookup | 2 | more store reads for each request with an ID, 0 with a name | install routes |
