### A refused phase goes to another runner first

- When a runner refuses a phase, the runners that refused it do not get the
  phase for 2 minutes, if another online runner of the pool can take it.
- Each phase of `GET /api/dustpan/v1/namespaces/{namespace}/jobs/{job}` has the
  new field `refusals`, with the runner, the reason and the time of each refusal.
