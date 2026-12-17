# Trigger limits

A namespace administrator can [save a trigger](run-triggers.md) on a stack or workspace. The server checks two installation settings on each save.

| Setting | Default | What counts |
| --- | ---: | --- |
| `triggers.maxPerUnit` | 20 | All triggers on the destination unit. |
| `triggers.maxFollowersPerSource` | 50 | All `follows` triggers that name the same source unit. |

Each saved trigger counts, even when it is off. To free a slot, delete a trigger. To free a follower slot, you can also move a trigger to another source.

If a save would exceed a limit, the server answers 422 with `trigger.invalid` and the limit in the message. A refused move leaves the old source in place. The audit log keeps a `denied` entry with the action `unit:manage` and the limit that refused the save. A loop gives [a separate error](run-triggers.md#a-loop-of-units).

## Change a limit

An installation administrator can read the two values with `GET /api/dustpan/v1/settings`. Use the current `ETag` as `If-Match` on a merge patch to the same route. For example, this body allows 25 triggers per unit and 60 followers per source.

```json
{"triggers.maxPerUnit":25,"triggers.maxFollowersPerSource":60}
```

Use positive whole numbers. The next save reads the new limits. A lower limit keeps existing triggers. You can still edit one without adding a trigger or a follower. A move checks the new source.
