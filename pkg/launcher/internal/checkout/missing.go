package checkout

import (
	"bytes"
	"fmt"
	"io"
)

const (
	// MaxNotes is the largest number of lines that Write returns.
	MaxNotes = maxNamed + 2
	// maxNamed is the largest number of paths that the lines name.
	maxNamed = 50
	// pointerStart is the start of a Git LFS pointer file.
	pointerStart = "version https://git-lfs.github.com/spec/v1\n"
)

// missing returns the lines that name each submodule and each Git LFS file whose content
// is not in the pack, or nil. The caller writes the files first.
func (p *plan) missing() []string {
	var lines []string

	count := map[kind]int{}
	names := map[kind]string{kindModule: "submodule", kindPointer: "Git LFS file"}

	for i := range p.entries {
		name, ok := names[p.entries[i].kind]
		if !ok {
			continue
		}

		count[p.entries[i].kind]++

		if len(lines) < maxNamed {
			lines = append(lines, fmt.Sprintf("no content: %s %s", name, quote(p.path(i))))
		}
	}

	all := count[kindModule] + count[kindPointer]
	if all == 0 {
		return nil
	}

	if all > len(lines) {
		lines = append(lines, fmt.Sprintf("no content: %d more", all-len(lines)))
	}

	return append([]string{fmt.Sprintf("the code of this job is not complete: %d submodule(s) and %d Git LFS file(s) "+
		"have no content. The source filter of the namespace does not allow them, or the server cannot get them. "+
		"The field failOnDenied of the filter makes such a job fail. In this release it fails each job of the "+
		"namespace that gets code", count[kindModule], count[kindPointer])}, lines...)
}

// headWriter writes to w and keeps the start of the text, as long as pointerStart.
type headWriter struct {
	w    io.Writer
	head []byte
}

func (h *headWriter) Write(b []byte) (int, error) {
	if left := len(pointerStart) - len(h.head); left > 0 {
		h.head = append(h.head, b[:min(left, len(b))]...)
	}

	n, err := h.w.Write(b)
	if err != nil {
		return n, fmt.Errorf("write: %w", err)
	}

	return n, nil
}

// pointer reports whether the text starts as a Git LFS pointer file does.
func (h *headWriter) pointer() bool { return bytes.Equal(h.head, []byte(pointerStart)) }
