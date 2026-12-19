## Structure

The walk is one more pass of `ArtifactSweeper.run`, with the filter of all jobs and `After` set to the stored place. `sweepPass` returns the ID of the last job of its last page when it stopped at the page cap, and "" when it reached the end of the list. The first two passes turn a non-empty value into `Capped`. The walk stores it.

The place is behind two methods of `job.ArtifactKeyStore`, the port that the sweep already reads the names through. The job store of each SQL adapter forwards them to its Runner, and fails closed with `job.ErrUnsupported` for a Runner that keeps no place. The place is one row of `job_artifact_sweep_cursor (id = 1, after_job_id, updated_at_ms)`. The write runs in the minimum-version transaction of the store, as the writes of other housekeeping state do, so a worker of an old binary cannot write it.

## Bug class

A place is a job ID or nothing. `job.ValidID` is the one check of the form. Each layer checks it on its own:

1. `SetArtifactSweepCursor` refuses a bad value before the write.
2. `ArtifactSweepCursor` reads a stored bad value as `job.ErrDamaged`.
3. The walk checks the place again before it lists, and starts at the newest job for a bad place.

The list query takes the place as a placeholder, so a bad value cannot change the SQL.
