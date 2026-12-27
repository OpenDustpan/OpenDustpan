## Context

RFC 153 and ADR 473 amend ADR 269 decision 4. Keep #5588 install routes.

## Decisions

Agent decisions about implementation follow. The owner decided the address.

- Follow the [provider](https://opentofu.org/docs/internals/provider-registry-protocol/)
  and [module](https://opentofu.org/docs/internals/module-registry-protocol/)
  protocols. Keep the host, artifact and system unchanged. Copy the existing
  ID into the namespace segment. This costs a lookup but avoids new aliases.
- Reserve the existing ID syntax. Never normalize names, allocate slugs,
  reuse IDs or fall back from a missing ID to a name. A safe name and
  the ID share one release key. A grant belongs to the resolved namespace.
- Keep uploads, keys and other management paths on names. Only the version
  PUT selects the publish address. Pulumi keeps its current validation.

## Structure

The route pairs the ID from the path with the canonical object before
authorization and replay. The service checks the pair again before staging.
Stored addresses use the exact namespace name. The existing namespace fence
guards commit. Install reads check the pair before and after release lookup.
A value type cannot freeze store state across those reads. Use exhaustruct
to keep request constructors explicit.

## Contract

- PUT /api/dustpan/v1/namespaces/{namespace}/registry/providers/{name}/versions/{version}
- PUT /api/dustpan/v1/namespaces/{namespace}/registry/modules/{name}/{system}/versions/{version}

The namespace also accepts an ID. The same JSON archive set or module
upload returns the existing release document (200). No paging or ETag
change. The action is registry:publish. An unsafe literal gets 400.
An unknown ID or denied grant gets 403. A failed resolver gets 500.
NamespaceIDs.NamespaceByID(context.Context, namespace.ID) (namespace.Namespace, error)
uses namespace.ErrNotFound for an absent ID. PublishRequest and
ModulePublishRequest carry NamespaceID namespace.ID, empty for names.
registry.SafeNamespaceName(namespace.Name) bool tests the wire subset.

## Risks

A failed reverse read must stop publication. A stale mapping cannot grant
rights on a replacement namespace. Checks cannot detect a name that moves
away and back between reads. There is no rename operation in this change.
The existing read and authorization checks are separate from commit.
