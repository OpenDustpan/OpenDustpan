### A workspace lock keeps the job that took it

- The workspace service records the job even when the server chooses the lock
  ID. The HTTP backend also checks the job when a client repeats a lock
  request. A lock bound to an access token cannot be a repeat of that request.
- Before upgrading from a build that did not record the job, let running jobs
  finish and release their locks. A job cannot write under an older lock
  that names no job. The HTTP backend refuses the write with 423 and the
  attempted force-unlock by the job with 403.
- If OpenTofu saves state to `errored.tfstate`, preserve that file before
  cleaning up the working directory. Check which job holds the lock and
  reconcile the saved state with the current state before retrying.
