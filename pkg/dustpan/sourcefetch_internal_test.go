package dustpan

import (
	"context"
	"errors"
	"testing"
	"time"

	"opendustpan.org/opendustpan/internal/source"
	"opendustpan.org/opendustpan/pkg/job"
)

// oneJob is a job store with one job.
type oneJob struct{ j *job.Job }

func (o oneJob) Get(context.Context, job.ID) (job.Job, error) { return *o.j, nil }

// TestSourceGetterRefusesAJobOfAnotherNamespace sends such an input straight to the
// getter, as if the start of the job had written it.
func TestSourceGetterRefusesAJobOfAnotherNamespace(t *testing.T) {
	t.Parallel()

	var j job.Job

	j.NamespaceID = "ns-other"
	g := sourceGetter{jobs: oneJob{j: &j}, git: nil, now: time.Now}

	got, err := g.of(t.Context(), source.FetchInput{NamespaceID: "ns-acme", Snapshot: "", Job: ""})
	if got != nil || !errors.Is(err, source.ErrFetchFailed) {
		t.Errorf("of = %v, %v; want a refusal", got, err)
	}
}
