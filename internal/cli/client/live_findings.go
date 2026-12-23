package client

import (
	"fmt"
	"io"
	"slices"
	"strings"

	"opendustpan.org/opendustpan/internal/ident"
	"opendustpan.org/opendustpan/pkg/backup"
)

// LiveFindings is what a backup before a restore found missing or damaged at
// the live files: the counts and the first files, lost state first.
type LiveFindings struct {
	Named   int               `json:"named"`
	Missing int               `json:"missing"`
	Damaged int               `json:"damaged"`
	Files   []backup.LiveFile `json:"files"`
}

// lostStateHelp names what a person can do about a lost state.
const lostStateHelp = "Put the lost state back at its key from a copy of the blob store before you restore %s. " +
	"Without it, that restore brings back a stack or a workspace with no state for this version."

// heldBy names the backup id in a text, or gives other when the answer names no
// backup: a restore that stopped before its apply names none.
func heldBy(id, other string) string {
	if id = strings.TrimSpace(id); id != "" {
		return "backup " + cleanLiveText(id)
	}

	return other
}

// writeLiveFindings prints the files that holder, a backup, holds no copy of:
// the counts, one line for each file, and the help for a lost state. It prints
// nothing for nil.
func writeLiveFindings(stdout io.Writer, holder string, found *LiveFindings) error {
	if found == nil {
		return nil
	}

	var b strings.Builder

	fmt.Fprintf(&b, "warning: %s holds no copy of %d of %d live files: it found %d missing and %d damaged\n",
		holder, found.Missing+found.Damaged, found.Named, found.Missing, found.Damaged)

	files := found.Files[:min(len(found.Files), backup.MaxReportedLiveFiles)]
	for i := range files {
		file := &files[i]
		fmt.Fprintf(&b, "  %s %s: %s%s\n",
			liveState(file), cleanLiveText(file.Text), cleanLiveText(file.Key), copyText(file.RestoredBackup))
	}

	if rest := found.Missing + found.Damaged - len(files); rest > 0 {
		fmt.Fprintf(&b, "  and %d more\n", rest)
	}

	if slices.ContainsFunc(files, func(f backup.LiveFile) bool {
		return f.Kind == backup.LiveFileState || f.Kind == backup.LiveFileCheckpoint
	}) {
		fmt.Fprintf(&b, lostStateHelp+"\n", holder)
	}

	if _, err := io.WriteString(stdout, b.String()); err != nil {
		return fmt.Errorf("write output: %w", err)
	}

	return nil
}

// liveState returns the state of file with the reason of the damage.
func liveState(file *backup.LiveFile) string {
	state := cleanLiveText(string(file.State))
	if reason := cleanLiveText(string(file.Reason)); reason != "" && file.State != backup.DamageMissing {
		state += " (" + reason + ")"
	}

	return state
}

// copyText says whether the backup that the restore restores holds a copy of
// a file. It returns "" when the answer does not say it.
func copyText(state backup.CopyState) string {
	switch state {
	case backup.CopyHeld:
		return " (the backup that you restore holds a copy)"
	case backup.CopyNotHeld:
		return " (the backup that you restore holds no copy)"
	default:
		return ""
	}
}

// cleanLiveText removes line breaks and hidden characters from a text of the
// server. Defense in depth: the server quotes the names of the text too. This
// stays so that a hostile server cannot write a line of its own.
func cleanLiveText(value string) string {
	return strings.Map(func(r rune) rune {
		if r < ' ' || r == 0x7f || ident.IsHiddenRune(r) {
			return -1
		}

		return r
	}, value)
}
