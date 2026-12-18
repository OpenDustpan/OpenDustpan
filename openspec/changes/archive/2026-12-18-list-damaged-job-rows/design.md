## Design

`scanJobs` (`internal/api/jobs/list.go`) collects the wire entries of the damaged rows that `mayListDamaged` allows, in place of a count. `mayListDamaged` returns the resolved unit, so each entry names the unit that the inventory holds for the unit ID column. `answerJobList` writes `damaged` as the length of the list, so the count and the list cannot differ.

The type `damagedJobResponse` has no field for a value of the body: the store type `job.DamagedRow` has none.
