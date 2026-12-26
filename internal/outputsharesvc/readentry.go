package outputsharesvc

import (
	"crypto/sha256"
	"encoding/hex"
	"iter"
	"strconv"
	"strings"

	"opendustpan.org/opendustpan/pkg/audit"
	"opendustpan.org/opendustpan/pkg/outputshare"
)

const (
	// maxEntryName is the longest name of an output that an audit entry holds in
	// full, in bytes.
	maxEntryName = 256
	// entryNameStart is how much of a longer name the entry holds, in bytes.
	entryNameStart = 200
	// maxEntryLists is how many changes of the entry list outputs. A state can
	// hold more names than an entry may have.
	maxEntryLists = 4
)

// outputChanges returns the outputs that a job got, as changes of the audit
// entry: one line for each output, with its name and the ID of each rule that
// shares it. It holds no value. A list that is longer than one change can hold
// continues in the next change, because the names come from the state and a long
// list must not make the append fail. After maxEntryLists changes, one more
// change holds the number of the other outputs and the SHA-256 of their lines.
func outputChanges(shared iter.Seq2[string, []outputshare.ID]) []audit.Change {
	var (
		changes []audit.Change
		text    strings.Builder
		more    int
	)

	rest := sha256.New()

	flush := func() {
		key := "outputs"
		if len(changes) > 0 {
			key += "-" + strconv.Itoa(len(changes)+1)
		}

		changes = append(changes, audit.Change{Key: key, Old: nil, New: text.String(), Layer: "", TakesEffect: ""})
		text.Reset()
	}

	for name, rules := range shared {
		line := entryName(name) + " " + strings.ReplaceAll(joinIDs(rules), "\n", ",")

		if len(changes) < maxEntryLists && text.Len() > 0 && text.Len()+1+len(line) > audit.MaxChangeValueLen {
			flush()
		}

		if len(changes) == maxEntryLists {
			more++

			rest.Write([]byte(line + "\n"))

			continue
		}

		if text.Len() > 0 {
			text.WriteByte('\n')
		}

		text.WriteString(line)
	}

	if len(changes) == 0 || text.Len() > 0 {
		flush()
	}

	if more > 0 {
		changes = append(changes, audit.Change{
			Key: "outputs-more", Old: nil,
			New:   strconv.Itoa(more) + " more outputs, sha256:" + hex.EncodeToString(rest.Sum(nil)),
			Layer: "", TakesEffect: "",
		})
	}

	return changes
}

// entryName returns the name of an output in the form that an audit entry can
// hold. The state gives the name, so it can have a hidden character, and an
// entry refuses one.
func entryName(name string) string {
	if len(name) <= maxEntryName {
		return strconv.QuoteToASCII(name)
	}

	sum := sha256.Sum256([]byte(name))

	return strconv.QuoteToASCII(name[:entryNameStart]) + " sha256:" + hex.EncodeToString(sum[:])
}
