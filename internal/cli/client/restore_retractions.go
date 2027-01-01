package client

import (
	"fmt"
	"io"
	"strconv"
	"strings"

	"opendustpan.org/opendustpan/pkg/backup"
	"opendustpan.org/opendustpan/pkg/namespace"
	"opendustpan.org/opendustpan/pkg/profile"
)

// RetractionChanges is what a restore did with the profile revisions that
// somebody retracted after the backup.
type RetractionChanges struct {
	Kept                int64                     `json:"kept"`
	ChangedReplacements int64                     `json:"changedReplacements"`
	RefusedTags         int64                     `json:"refusedTags"`
	OtherDocuments      int64                     `json:"otherDocuments"`
	Revisions           []backup.RetractionChange `json:"revisions"`
}

// moveTagCommand is the command that moves one tag of a profile. It uses the
// file access.header and the variable server of the restore guide.
const moveTagCommand = `curl -q -fsS -H @access.header -X PUT -d '{"revision": %s}' ` +
	`"$server/api/dustpan/v1/namespaces/%s/profiles/%s/tags/%s"`

// writeRetractions prints the counts, one line for each revision, the tags
// that the server refuses now and the next step. It prints nothing for nil.
func writeRetractions(stdout io.Writer, changes *RetractionChanges) error {
	if changes == nil {
		return nil
	}

	var b strings.Builder

	fmt.Fprintf(
		&b,
		"retracted after the backup: %d profile revisions stay retracted (%d with another replacement or none), "+
			"%d tags are refused, %d revisions are not retracted\n",
		changes.Kept,
		changes.ChangedReplacements,
		changes.RefusedTags,
		changes.OtherDocuments,
	)

	shown := changes.Revisions[:min(len(changes.Revisions), backup.MaxReportedRetractions)]
	for i := range shown {
		writeRetraction(&b, &shown[i])
	}

	if rest := changes.Kept + changes.OtherDocuments - int64(len(shown)); rest > 0 {
		fmt.Fprintf(&b, "  and %d more, see the audit log\n", rest)
	}

	if _, err := io.WriteString(stdout, b.String()); err != nil {
		return fmt.Errorf("write output: %w", err)
	}

	return nil
}

// writeRetraction prints one revision of a restore.
func writeRetraction(b *strings.Builder, r *backup.RetractionChange) {
	name := fmt.Sprintf("revision %d of profile %s (%s) in %s",
		r.Revision, cleanLiveText(r.Profile), cleanLiveText(r.ProfileID), cleanLiveText(r.Namespace))

	if !r.Retracted {
		fmt.Fprintf(b, "  %s is not retracted: the backup holds another document with this number. "+
			"Read the revision, and retract it again if it must not open\n", name)

		return
	}

	if r.RevisionBefore > 0 {
		name += fmt.Sprintf(", which was revision %d before the restore,", r.RevisionBefore)
	}

	replacement := "with no replacement"
	if r.Replacement > 0 {
		replacement = "replacement " + strconv.FormatInt(r.Replacement, 10)
	}

	if r.ReplacementChanged && r.ReplacementBefore > 0 && r.ReplacementBefore != r.Replacement {
		replacement += " in place of " + strconv.FormatInt(r.ReplacementBefore, 10)
	}

	fmt.Fprintf(b, "  %s stays retracted, %s\n", name, replacement)
	writeRetractionHelp(b, r)
}

// writeRetractionHelp prints what a person must do before the profile and its
// tags open again.
func writeRetractionHelp(b *strings.Builder, r *backup.RetractionChange) {
	target := "<revision>"

	switch {
	case r.Replacement > 0:
		target = strconv.FormatInt(r.Replacement, 10)

		if r.Newest {
			fmt.Fprintf(b, "    each open of the profile fails: roll back to revision %s\n", target)
		}
	case r.Newest || len(r.Tags) > 0:
		b.WriteString("    no other revision can be used: save a new revision\n")
	default:
		// No open and no tag names the revision, so there is no next step.
	}

	if len(r.Tags) == 0 {
		return
	}

	fmt.Fprintf(b, "    refused tags: %s\n", cleanLiveText(strings.Join(r.Tags, ", ")))

	// The texts come from the answer of a server, and a person can paste this
	// line into a shell. So the line has only names that hold no character
	// with a meaning for a shell.
	for _, tag := range r.Tags {
		if validTagPath(r, tag) {
			fmt.Fprintf(b, "    move a tag: "+moveTagCommand+"\n", target, r.Namespace, r.ProfileID, tag)

			return
		}
	}
}

// validTagPath reports whether the namespace, the ID of the profile and the tag
// have the form that the server gives them.
func validTagPath(r *backup.RetractionChange, tag string) bool {
	_, nsErr := namespace.ParseName(r.Namespace)
	_, idErr := profile.ParseID(r.ProfileID)
	_, tagErr := profile.ParseTagName(tag)

	return nsErr == nil && idErr == nil && tagErr == nil
}
