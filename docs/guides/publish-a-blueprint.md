# Publish a blueprint

A platform team writes a blueprint as a draft, and publishes it as a version.
A requester uses only a published version. This guide uses the HTTP API. The
routes are in the [self-service API reference](../reference/self-service-api.md).

To try the commands on your machine, see [Start a local server for these guides](local-server.md).

Grants apply at namespace level today: the token needs `blueprint:publish` on
the namespace that holds the blueprint. The role `admin` on the namespace holds
it. Each built-in role that reads units can read the blueprints, when the grant is
on the namespace. A grant on the installation also works, unless
`access.installationGrantsReachNamespaces` is `false`. A grant on one blueprint
comes in a later change.

Use your own token in `$TOKEN`, not the bootstrap token. See
[Make a personal token](access-tokens.md#make-a-personal-token). Put the name of
the namespace in `$NAMESPACE`.

A person with no access to the namespace gets `404` with the message
`self-service object not found`, on a read and on a write. The blueprint can
exist. Ask an administrator of the namespace for a
[role](roles-and-grants.md#built-in-roles).

## 1. Write the first draft

A new blueprint has no draft, so a read of its draft answers `404` with the
code `self-service.blueprint-not-found`. Make the first draft with a write.
The version of a blueprint that has no draft is `0`, so send `If-Match: "0"`.

Each stack and workspace is in one collection. The field `collectionID` names
the collection that gets the new units of the blueprint. It holds the stable ID
of the collection, not its name. A collection that someone deletes and makes
again with the same name has another ID, so the blueprint does not use it. List
the collections of the namespace to find the `id`:

```sh
curl -sS -H "Authorization: Bearer $TOKEN" \
  "$SERVER/api/dustpan/v1/namespaces/$NAMESPACE/collections"
```

The list needs `collection:read` on the namespace. If you can read only one
collection, put its name in `$COLLECTION` and read it. The answer has the `id`
too:

```sh
curl -sS -H "Authorization: Bearer $TOKEN" \
  "$SERVER/api/dustpan/v1/namespaces/$NAMESPACE/collections/$COLLECTION"
```

If the namespace has no collection for these units, make one first. See
[Collections and placement](collections-and-placement.md).

Write the document to `database.json`, for example:

```json
{
  "schemaVersion": 1, "name": "database", "title": "PostgreSQL", "tool": "opentofu",
  "collectionID": "col-databases",
  "program": {"module": {"source": "registry.example.com/platform/database/aws", "version": "1.2.3"}},
  "unitName": "'databases-' + request.name",
  "inputs": [{"name": "size", "type": "integer", "maps": "size"}],
  "delivery": {"homes": ["opendustpan"], "default": "opendustpan"}
}
```

Send the whole document as the body:

```sh
printf 'Authorization: Bearer %s\n' "$TOKEN" | curl -sS -X PUT -H @- -H 'If-Match: "0"' \
  -H 'Content-Type: application/json' --data-binary @database.json \
  "$SERVER/api/dustpan/v1/self-service/blueprints/$NAMESPACE/database/draft"
```

The answer is `200` with `{"version": 1}` and the `ETag` header `"1"`.

The `name` in the document must be the same as the blueprint name in the path
(`database` in this example). If the two differ, the answer is `400` with the
code `self-service.blueprint-invalid`. The same code answers any other
document that is not valid. The answer does not name the field that failed, so
check the document against the rules in the
[self-service API reference](../reference/self-service-api.md) and write it
again.

A write with no `If-Match` header answers `428`. A write with a version that is
not the current version answers `409`.

## 2. Change the draft

To change a draft that exists, read it first. Then write it with its version.

```sh
printf 'Authorization: Bearer %s\n' "$TOKEN" | curl -sS -i -H @- \
  "$SERVER/api/dustpan/v1/self-service/blueprints/$NAMESPACE/database/draft"
```

The answer holds the document in the field `blueprint`. Send only that document
in the write. The `ETag` header holds the draft version, in quotes. Send that version in the
`If-Match` header of the write:

```sh
printf 'Authorization: Bearer %s\n' "$TOKEN" | curl -sS -X PUT -H @- -H 'If-Match: "1"' \
  -H 'Content-Type: application/json' --data-binary @database.json \
  "$SERVER/api/dustpan/v1/self-service/blueprints/$NAMESPACE/database/draft"
```

Each successful write adds 1 to the draft version. A draft that changed since
you read it answers `409`. Read the draft again, then write it again.

## 3. Publish the draft version

Send the draft version that you want to publish. In this example, it is `2`.

```sh
printf 'Authorization: Bearer %s\n' "$TOKEN" | curl -sS -X POST -H @- \
  -H 'Content-Type: application/json' -d '{"draftVersion": 2}' \
  "$SERVER/api/dustpan/v1/self-service/blueprints/$NAMESPACE/database/versions"
```

The server compiles every expression before it stores the version. If an
expression does not compile, the answer is `400` with the code
`self-service.blueprint-invalid`, and nothing is stored. A draft version that
is already published answers `409`: change the draft first.

To publish, you also need `collection:read` on the collection that the draft
names. If the namespace has no collection with the ID, or if you cannot read it,
the answer is `400` with the code `self-service.blueprint-collection-not-found`.
The audit log has the cause. Read the `id` of the collection again, and correct `collectionID` in the draft.

You can publish a draft with no `collectionID`. The answer then has the warning
`no-collection`: a request cannot make a unit from that version.

## 4. Check the version

```sh
printf 'Authorization: Bearer %s\n' "$TOKEN" | curl -sS -H @- \
  "$SERVER/api/dustpan/v1/self-service/blueprints/$NAMESPACE/database/versions/1"
```

The answer shows the number, the draft version it came from, who published it,
and the Expr version that compiled it. It also shows the ID of the collection in
`collectionID` and its name in `collectionName`. If the name is missing, the
collection does not exist, or you cannot read it.

## Retire a version

A retired version stays in the history. A publish after a retire is allowed.

```sh
printf 'Authorization: Bearer %s\n' "$TOKEN" | curl -sS -X POST -H @- \
  "$SERVER/api/dustpan/v1/self-service/blueprints/$NAMESPACE/database/versions/1/retire"
```

## Related guides

Profiles and blueprints stay the recommended path for new setups, including
for teams that already use Terragrunt. See [Why profiles and blueprints stay
the recommended path](../explanation/profiles-and-blueprints.md).
