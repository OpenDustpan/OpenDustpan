# Check stacks and workspaces for queued jobs

Set `SERVER` to the HTTPS URL of your server without a final slash.
Set `TOKEN` to an access token. You need `namespace:read` on `acme`
and `unit:read` on each stack or workspace you want to see.

List the stacks and workspaces with a queued job in `acme`:

```sh
curl -H "Authorization: Bearer $TOKEN" "$SERVER/api/dustpan/v1/namespaces/acme/units?state=queued"
```

Read all entries in `states` for each result in `units`. The filter keeps
the other states. For example, if the workspace `jobs-network` shows both
`queued` and `locked`, a job waits for dispatch and a lock covers the
workspace. Check `lock` and `manualLock`. For a manual lock, read
`manualLock.reason` before you contact the holder.

Use the `since` time in UTC for the state you want to check.

- For `queued`, it gives the start of the oldest current wait for dispatch.
  A job leaves the queue at dispatch.
- For `running`, it gives the start of the current phase. A runner must
  have a live claim on that phase. If the claim expires, the job stops
  contributing to `running`. A takeover of the same phase keeps its start time.
- For `awaiting-approval`, it gives the start of the oldest current wait
  for required approvals. A plan job has no approval gate. An apply or a
  destroy waits when an approval default covers the workspace. See
  [Start an apply that waits for approval](approval-rules.md#start-an-apply-that-waits-for-approval).

No writer sets `failed` or `apply-needed` yet. Their absence cannot tell
you if a change succeeded or if a plan needs an apply.

See [Unit states](../reference/inventory-api.md#unit-states) for the full
list and [the inventory API](../reference/inventory-api.md) for paging.
