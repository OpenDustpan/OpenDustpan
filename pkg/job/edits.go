package job

import (
	"maps"
	"slices"
	"strconv"
	"strings"

	"opendustpan.org/opendustpan/pkg/audit"
)

// editChanges returns the changes of the audit entry of the start of a job with
// edits: the delivery, the branch, and the keys of each file. It never has a
// value of an edit.
func editChanges(j *Job) []audit.Change {
	if len(j.Spec.Edits) == 0 {
		return nil
	}

	loc := &j.Spec.Location
	changes := []audit.Change{
		{Key: "delivery", Old: nil, New: string(j.Spec.Delivery), Layer: "", TakesEffect: ""},
		{Key: "repository", Old: nil, New: loc.Repository, Layer: "", TakesEffect: ""},
		{Key: "ref", Old: nil, New: loc.Ref, Layer: "", TakesEffect: ""},
		{Key: "revision", Old: nil, New: loc.Revision, Layer: "", TakesEffect: ""},
	}

	// The path is a value: a key of a change is shorter than a path can be.
	for i := range j.Spec.Edits {
		e := &j.Spec.Edits[i]
		n := strconv.Itoa(i + 1)
		changes = append(changes,
			audit.Change{Key: "file " + n, Old: nil, New: e.Path, Layer: "", TakesEffect: ""},
			audit.Change{
				Key: "keys of file " + n, Old: nil, New: strings.Join(slices.Sorted(maps.Keys(e.Keys)), ","), Layer: "",
				TakesEffect: "",
			})
	}

	return changes
}
