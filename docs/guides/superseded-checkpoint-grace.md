# Superseded checkpoint grace period

This guide tells you how long the server keeps a Pulumi checkpoint blob that a
later save replaced, and how to change that time.

To try the commands on your machine, see [Start a local server for these guides](local-server.md).

## What the server keeps

The Pulumi CLI saves a checkpoint many times in one update. Each save after the
first replaces the stored checkpoint. The save does not delete the blob of the
checkpoint that it replaced. It marks that blob as superseded, in the same
transaction as the save.

A sweep runs about every 15 minutes. It deletes a marked blob only when the
mark is older than the grace period, and only when no checkpoint row and no
journal batch row of the stack names the blob again. A reader that started
before the save, for example an export, has the whole grace period to read
the old blob.

A running backup or restore stops the sweep: the run deletes nothing, and the
marks stay for the next run.

## The grace setting

The installation setting `stack.supersededGraceMinutes` holds the grace period
in whole minutes.

| Value | Meaning |
| --- | --- |
| `60` | Keep a superseded blob for 1 hour. This is the default and the minimum. |
| `61` to `10080` | Keep a superseded blob for this many minutes (up to 7 days). |

The server refuses any other value with 400: a sign, a space, a leading zero, a
fraction, an exponent, a text, or a number below 60 or above 10080. The minimum
of 60 minutes is longer than the longest read of a checkpoint blob.

Read the effective value and its source:

```sh
printf 'Authorization: Bearer %s\n' "$TOKEN" | curl -H @- https://dustpan.example.com/api/dustpan/v1/settings
```

The item `stack.supersededGraceMinutes` has the value `60` and the source
`default` until someone changes it. Change it with a merge patch. The value is
a JSON number. Send the revision of your read in `If-Match`, and a new
`Idempotency-Key`:

```sh
printf 'Authorization: Bearer %s\n' "$TOKEN" | curl -X PATCH -H @- \
  -H "Content-Type: application/merge-patch+json" \
  -H "If-Match: $ETAG" -H "Idempotency-Key: $(uuidgen)" \
  -d '{"stack.supersededGraceMinutes":180}' \
  https://dustpan.example.com/api/dustpan/v1/settings
```

The sweep reads the value at each run, so a change applies at the next run.
Each change writes one audit entry that names the key, the old value and the
new value. A change to a shorter period gives a reader less time, so it counts
as a change that reduces security. See
[A change that reduces security](../reference/settings-api.md#a-change-that-reduces-security).
A change to a longer period does not.

A longer period keeps more blobs in the blob store for longer. Each update
of a large stack can leave one blob for each checkpoint save until the period
ends.

## Errors

| Answer | Cause | What to do |
| --- | --- | --- |
| 400 `settings.value-invalid` | The value is not a whole number from 60 to 10080. | Send a whole number of minutes in that range. |
| 403 `mfa.fresh-step-required` | A shorter period needs a fresh authentication, and an access token never gives one. | Make the change from a console session after a fresh sign-in step. |
| 412 `settings.revision-stale` | The revision in `If-Match` is not the current one. | Read the settings again and send the new `ETag`. |

If the sweep cannot read the setting, the run deletes nothing and the next run
tries again.
