## Design

Each new read of `checkSwapDoesNotQueueReads` runs on a connection of its own. The connection sets `lock_timeout` to 50 times the swap lock timeout (5 s), and then starts a snapshot read with the same options as the store (`snapshotOptions`). After the read, the connection closes, so the setting does not go back to the pool.

The server starts the lock timeout when the read starts to wait for a lock, and only for that wait. CPU load on the test process does not count. A read that arrives during one attempt of the swap waits at most one swap lock timeout (100 ms), because the attempt then leaves the lock queue. A swap that queues new reads makes them wait until the long read ends. The test keeps the long read open until all the new reads end, so such a swap makes the lock timeout fire at any value. The value of the timeout is only a margin for a slow server.

The order of the test stays the same: the long read holds the lock, the swap waits (seen in `pg_stat_activity`), the new reads run, the swap has not ended, the long read ends, and the swap succeeds.
