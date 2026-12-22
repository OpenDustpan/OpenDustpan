package jobstore_test

import (
	"os"
	"path/filepath"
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

	var want []string

	for _, s := range job.States() {
		if s.Terminal() {
			want = append(want, string(s))
		}
	}

	slices.Sort(want)

	// The second form is the text that PostgreSQL gives for the index.
	list := regexp.MustCompile(`(?:j\.state NOT IN \(|INDEX jobs_open ON jobs[^;]*?(?:NOT IN \(|ALL \(ARRAY\[))([^)\]]*)`)
	value := regexp.MustCompile(`'([^']*)'`)

	for _, dialect := range []string{"sqlite", "postgres"} {
		for file, count := range map[string]int{
			"queries.sql": 5, "inventory_query.go": 1, filepath.Join("migrations", "0168_baseline.sql"): 1,
		} {
			path := filepath.Join("..", dialect, file)

			text, err := os.ReadFile(path)
			if err != nil {
				t.Fatalf("read the SQL: %v", err)
			}

			found := list.FindAllStringSubmatch(string(text), -1)
			if len(found) != count {
				t.Errorf("%s has %d lists of end states, want %d", path, len(found), count)
			}

			for _, m := range found {
				var got []string
				for _, v := range value.FindAllStringSubmatch(m[1], -1) {
					got = append(got, v[1])
				}

				slices.Sort(got)

				if !slices.Equal(got, want) {
					t.Errorf("%s has the end states %q, want %q", path, got, want)
				}
			}
		}
	}
}
