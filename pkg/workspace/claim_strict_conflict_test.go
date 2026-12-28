package workspace_test

import "testing"

func TestStrictConflictReplay(t *testing.T) {
	t.Parallel()

	f := newClaimFixture()
	holder := f.registryWith(t, planAnswer("pln-1", true, nil))
	first := f.register(t, holder, "job-1", "aws_instance.a")
	r := f.registryWith(t, planAnswer("pln-2", false, nil))
	refused := f.refuse(t, r, "job-2", "aws_instance.a").Refused
	retry := f.refuse(t, r, "job-2", "aws_instance.a").Refused
	entries := f.store.Entries()
	if refused.ID == "" || retry.ID != refused.ID || len(entries) != 2 || len(f.list(t, r)) != 2 {
		t.Fatal("retry must return the same refusal without another claim or audit entry")
	}

	wantRefusalEntry(t, &entries[1], &refused, first.ID)
}
