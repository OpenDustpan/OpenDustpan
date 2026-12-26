# Design: runner key rotation in the runner loop

## Order of the steps

1. The heartbeat answer has `rotateKey`.
2. The loop makes a key and calls `SaveNext`. After an error it sends nothing and tries again after the next heartbeat.
3. The loop sends the rotation, signed with the old key.
4. After a 204, the new key signs the first try of each request. The old key stays, because the answer can come from a proxy or from a server that loses its write.
5. A heartbeat that the new key signed and that has a valid answer proves that the server holds the new key. The loop then calls `Promote`, and the store removes the old key. After an error it keeps both keys and tries again after each heartbeat.

## A crash at each step

| Crash | Keys on the disk | Key of the server | What the loop does after the restart |
| --- | --- | --- | --- |
| Before the end of `SaveNext` | old | old | Starts a new rotation |
| After `SaveNext` | old, new | old | Repeats the rotation |
| After the write of the server | old, new | new | Repeats the rotation. After 5 minutes the server refuses the old key, and the loop uses the new one |
| Before the end of `Promote` | old, new | new | The same |

`TestLoopRotationSurvivesEachCrash` runs the last three rows with a restart at once, after more than 5 minutes and after 2 hours. Its server uses the proof and rotation rules of `pkg/runner`.

## Which key signs a request

When the server refuses the proof, the loop sends the request again with the other key, while a rotation is open. There are at most three tries: a rotation can reach the server between the first try with the new key and the second try with the old one. The server checks the proof before it does any work, so a refused request has no effect. The loop repeats no other refusal. When no key works, the loop ends as before.

Only the goroutine of the heartbeats changes the two keys. So no other request can open a third key or drop one.

## Security

| Layer | Test |
| --- | --- |
| No rotation before the key is stored | `TestLoopRotationWithABrokenStore` |
| Only a heartbeat with the new key ends a rotation | `TestOnlyAHeartbeatEndsARotation`, `TestCheckKeysNeedsTheNextKeyAsSigner` |
| A refused or lost rotation keeps the old key | `TestLoopKeepsBothKeysAfterARefusal`, `TestLoopRotationSurvivesALostWrite` |
| At most two keys at a time | `checkOneRotation` in each rotation test |
| Only a refused proof is sent again | `TestPostRepeatsOnlyABadProof` |
| No private key in the log | `checkOneRotation`, `TestStoreErrorHidesTheText`, `TestRotationLogsNoStoreText` |
| A store or a rotation that hangs does not stop the heartbeats | `TestAStuckStoreDoesNotStopTheHeartbeats`, `TestAStuckRotationHasADeadline` |
| A stop of the loop leaves no write behind | `TestAStopWaitsForTheStore` |
| A refusal from before the end of the rotation gets the current key | `TestAnOldRefusalGetsTheCurrentKey` |
| A damaged key signs nothing, and a next key needs a key store | `TestNewDropsADamagedNextKey`, `TestLoopRefusesANextKey` |

The key store of the program protects the file of the keys. This change does not make a store. No program of this repository uses the loop with a key store yet: the runner program does this in its own change.

Limits:

- The loop trusts its server. A false server that accepts a rotation and then a heartbeat makes the loop drop its good key. The runner must then join again.
- A server whose database goes back to a time before the rotation does not have the new key, and the store does not have the old one. The runner must then join again.
- The loop cannot see that a program swapped the two keys. It would then rotate back to the old key. The documentation of `Config` says so.
