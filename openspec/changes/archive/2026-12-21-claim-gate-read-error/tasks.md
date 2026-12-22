## 1. Claimer

- [x] 1.1 Log the guard error with the job ID and the unit. Check: `TestPollKeepsThePhaseWhenTheGatesCannotBeRead` fails when the log call is removed.
- [x] 1.2 Give the phase back on a guard error and keep the cause out of the returned error. Check: the conformance case "claim gates: a guard that cannot read the gates gives the phase back" passes on the memory, SQLite and PostgreSQL stores.

## 2. Definition of done

- [x] 2.1 Run `make test-changed` and the lint of the changed packages. Check: zero findings.
- [x] 2.2 Run `make check` with zero findings. Confirmed by CI. All 34 jobs passed in [merge queue run 50260532285](https://github.com/OpenDustpan/OpenDustpan/actions/runs/50260532285) for #5201 at `4606d2683`.
