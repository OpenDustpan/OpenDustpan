package jobstore_test

import (
	"io/fs"
	"os"
	"regexp"
	"slices"
	"testing"

	"opendustpan.org/opendustpan/pkg/job"
)

// TestTerminalStateListsInSQL proves that each list of end states in the SQL of
// the job store holds the states of job.State.Terminal and no other. A partial
// index cannot take the list from a parameter, so the list is in the text of
// the index and of each query that reads it.
func TestTerminalStateListsInSQL(t *testing.T) {
	t.Parallel()

	want := slices.DeleteFunc(job.States(), func(s job.State) bool { return !s.Terminal() })
	slices.Sort(want)

	for _, dialect := range []string{"sqlite", "postgres"} {
		for file, least := range map[string]int{
			"queries.sql": 6, "inventory_query.go": 1, "migrations/0168_baseline.sql": 1,
		} {
			path := dialect + "/" + file

			lists := endStateLists(t, path)
			if len(lists) < least {
				t.Errorf("%s has %d lists of end states, want at least %d", path, len(lists), least)
			}

			for _, got := range lists {
				if !slices.Equal(got, want) {
					t.Errorf("%s has the end states %q, want %q", path, got, want)
				}
			}
		}
	}
}

// endStateLists returns each list of end states of a job in the file at path
// below the directory of the stores, sorted. The index has two forms: the one
// of SQLite and the one that PostgreSQL prints.
func endStateLists(t *testing.T, path string) [][]job.State {
	t.Helper()

	text, err := fs.ReadFile(os.DirFS(".."), path)
	if err != nil {
		t.Fatalf("read the SQL: %v", err)
	}

	list := regexp.MustCompile(
		`(?:j\.state NOT IN \(|ListExpiredJobPlans :many[^;]*?j\.state IN \(|INDEX jobs_open ON jobs[^;]*?(?:NOT IN \(|ALL \(ARRAY\[))([^)\]]*)`,
	)
	value := regexp.MustCompile(`'([^']*)'`)

	found := list.FindAllStringSubmatch(string(text), -1)
	lists := make([][]job.State, 0, len(found))

	for _, m := range found {
		values := value.FindAllStringSubmatch(m[1], -1)
		states := make([]job.State, 0, len(values))

		for _, v := range values {
			states = append(states, job.State(v[1]))
		}

		slices.Sort(states)
		lists = append(lists, states)
	}

	return lists
}
