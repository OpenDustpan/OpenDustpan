# Make one workspace follow another

**Automatic starts are unavailable.** An apply on the `net` workspace does
not start a plan on `app`. You can save the dependency, check it and delete
it. You can also start a plan on `app` by hand.

## Before you start

Use two OpenTofu test workspaces in the same namespace, here `acme`.
Send each request over HTTPS with your personal access token in the
`Authorization: Bearer <token>` header. Use an active person account with
`namespace:read` on `acme`, `unit:read` on both workspaces and
`unit:manage` and `unit:run-plan` on `app`.

Use a namespace with at least one [runner pool](runner-pools.md#make-a-pool) for
`jobs`. The server checks for at least one such pool when you save a
trigger that is on and again when you fire it. Without one, you get 409
`runner.pool-required`. A save with `"enabled": false` needs no pool. Ask someone with `namespace:read` and
`namespace:manage-runners` on `acme` to make a pool with
`POST /api/dustpan/v1/namespaces/acme/runner-pools` and the body
`{"name":"jobs","purpose":"jobs"}`. Then retry the request. The server has this
route only when it has a public URL.

If the namespace has more than one pool for `jobs`, the start by hand below
can get 422 `job.unsupported`, because the request selects no pool.

## Find the workspace IDs

```http
GET /api/dustpan/v1/namespaces/acme/units
```

In the 200 response, find both entries in `units` by `tool` and `name`.
If a workspace is not on the page and the response has `nextPageToken`,
send the request again with that value in the `pageToken` query parameter.
Use their `unitID` values in place of the example IDs below.

| Workspace | Role | Example ID |
| --- | --- | --- |
| `net` | Source | `ws-1` |
| `app` | Workspace that follows the source | `ws-2` |

Check that `app` has no triggers.

```http
GET /api/dustpan/v1/namespaces/acme/units/ws-2/triggers
```

Expect 200 and `{"triggers":[]}`. If the list has entries, use a different
test workspace.

## Save and check the dependency

Put the ID of `app` in the path and the ID of `net` in the body.

```http
POST /api/dustpan/v1/namespaces/acme/units/ws-2/triggers
Content-Type: application/json

{"kind":"follows","source":{"id":"ws-1"}}
```

Expect 201. Keep the `Location` path and the response `id`.
Use that ID in place of `trg-1` in all subsequent requests.
If you lose the response, check the list before you send another POST.

Read the trigger at the path from `Location`.

```http
GET /api/dustpan/v1/namespaces/acme/units/ws-2/triggers/trg-1
```

Expect 200. Check that `id` matches the saved ID, `kind` is `follows`,
`unit.id` is `ws-2` and `source.id` is `ws-1`. Check that `enabled` is
`true`, `lastSaver` is your sign-in subject and `needsNewSave` is `false`.
The save request omits `runAsPrincipal`, so the trigger has no automatic identity.

If the server finds no proof that you can read the source, this GET returns
`"deliveryHidden": true`. Then you do not have `unit:read` on the source, the
source no longer exists, or the server could not do the check. The answer does
not tell which one. For a check that failed, the server log has the message
`cannot check the read of the source of a trigger`. You still get the ID and
tool of the source. Its name is an empty string. The flag does not tell you if a delivery exists.
The server does not yet read deliveries, even if you can read the source.
In that case, it omits the flag. List and save responses also omit the flag.

## Start a plan by hand (optional)

To start a plan by hand, you also need `unit:define-steps` on `app`.
To read the result of the plan, you also need `job:read` on `app`.
Use a runner that can read the trusted test code for `app`. Substitute
its repository, ref and directory below. Use a new key for this plan.
Keep the same key and body if you retry the request.

```http
POST /api/dustpan/v1/namespaces/acme/units/ws-2/triggers/trg-1/fire
Content-Type: application/json
Idempotency-Key: app-plan-01

{"location":{"repository":"acme/infra","ref":"main","directory":"app"}}
```

The server checks the last saver's access again. The plan runs as the
caller. Status 201 gives you `job.id` and the job path in `Location`.
Check the [job](../reference/jobs-api.md) there for the result.
Status 201 alone does not mean the plan succeeded.

## Delete the dependency

Check the trigger ID and both workspace IDs again before you delete the
trigger. Delete only the trigger you created. Switching the trigger off
keeps the dependency.

```http
DELETE /api/dustpan/v1/namespaces/acme/units/ws-2/triggers/trg-1
```

Expect 204. List the triggers of `app` again. Check for 200 and an empty
`triggers` list. Do not rely on a 404. You also
get 404 if you lose read access.

See [Run triggers](run-triggers.md) for the rules on access, loops and
the last saver.
