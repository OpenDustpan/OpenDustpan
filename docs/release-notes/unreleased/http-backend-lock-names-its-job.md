### A lock of the HTTP backend stores its job

- A job token that takes the lock of a workspace through the OpenTofu HTTP
  backend now stores its job on the lock. A job token writes state only under
  a lock that names its job. It cannot end the lock of another job, or a lock
  that its own person holds without that job.
- A lock from an earlier build names no job. A job that holds such a lock
  during the upgrade cannot write its state or end the lock. OpenTofu shows
  `Error saving state: HTTP error: 423`, and then
  `Error releasing the state lock` with
  `Unexpected HTTP response code 409`.
- OpenTofu then writes the state to the file `errored.tfstate` in the working
  directory of the command. The server does not have this state. If the runner
  deletes the directory, the state is lost.
- What to do: wait until each job that uses the HTTP backend ends, and then
  upgrade. If a job failed in this way, do these steps as the person who
  started the job. Run `tofu force-unlock <lock-id>`, and then
  `tofu state push errored.tfstate`. The next `LOCK` that fails shows the lock
  ID.
