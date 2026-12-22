# Design: runner key rotation in the runner loop

## Order of the steps

1. The heartbeat answer has `rotateKey`.
2. The loop makes a key and calls `SaveNext`. After an error it sends nothing and tries again after the next heartbeat.
3. The loop sends the rotation, signed with the old key.
4. The first success with the new key makes it the current key in memory. A 204 to the rotation counts as a success.
5. After the next heartbeat that succeeds, the loop calls `Promote`, and the store removes the old key. After an error it tries again after each heartbeat.

## A crash at each step

| Crash | Keys on the disk | Key of the server | What the loop does after the restart |
| --- | --- | --- | --- |
| Before the end of `SaveNext` | old | old | Starts a new rotation |
| After `SaveNext` | old, new | old | Repeats the rotation |
| After the write of the server | old, new | new | Repeats the rotation. After 5 minutes the server refuses the old key, and the loop uses the new one |
| Before the end of `Promote` | old, new | new | The same |

`TestLoopRotationSurvivesEachCrash` runs the last three rows with a restart at once, after more than 5 minutes and after 2 hours. Its server uses the proof and rotation rules of `pkg/runner`.

## Which key signs a request

Each request uses the current key. When the server refuses its proof, the loop sends the request one more time with the other key: the current key when it changed after the first try, else the next key of an open rotation. When no key works, the loop ends as before.

The loop decides with one copy of its state. A poll can end a rotation at each time. With a second look, the loop could make a third key before it promoted the second one, and a crash would then lose the runner.

## Security

| Layer | Test |
| --- | --- |
| No rotation before the key is stored | `TestLoopRotationWithABrokenStore` |
| Only a success ends a rotation | `TestLoopKeepsBothKeysAfterARefusal`, `TestPostKeepsTheKeysAfterAFailedSecondTry` |
| At most two keys at a time | `TestCheckKeysPromotesBeforeANewKey` |
| No private key in the log | `checkOneRotation` in each rotation test |
| A next key needs a valid size and a key store | `TestLoopRefusesANextKey` |

The key store of the program protects the file of the keys. This change does not make a store.
