package cli

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
	"time"

	"opendustpan.org/opendustpan/internal/changehold"
	"opendustpan.org/opendustpan/internal/ident"
	"opendustpan.org/opendustpan/pkg/job"
	"opendustpan.org/opendustpan/pkg/namespace"
)

const holdCommand = "units release-hold"

var errHoldNotConfirmed = errors.New("release not confirmed")

// HoldPreview belongs to the authorized read for release. Ordinary unit
// documents omit job IDs and cannot be used to construct this list.
type HoldPreview struct {
	Namespace string
	UnitID    string
	Holds     []HoldOpening
}

// HoldOpening names a single opening. Several phases can name the same job.
type HoldOpening struct {
	Job      string
	Reason   changehold.OpenCode
	OpenedAt time.Time
}

// HoldPrompt binds the target in the command line to the displayed openings.
type HoldPrompt struct {
	DeletedAt time.Time
	Namespace string
	UnitID    string
	Reason    string
	Yes       bool
}

// Confirm returns only the jobs the person saw. A changed set at publication
// requires a fresh preview and confirmation, never an automatic retry.
func (p HoldPrompt) Confirm(preview HoldPreview, input io.Reader, output io.Writer) (changehold.ReleaseRequest, error) {
	var zero changehold.ReleaseRequest
	if !p.matches(preview) {
		return zero, changehold.ErrChanged
	}
	rows := append([]HoldOpening(nil), preview.Holds...)
	req, err := p.request(rows)
	if err != nil {
		return zero, err
	}
	var text strings.Builder
	if !p.DeletedAt.IsZero() {
		fmt.Fprintf(&text, "Unit deleted at %s\n", p.DeletedAt.UTC().Format(time.RFC3339Nano))
	}
	fmt.Fprintf(&text, "Open holds on %s/%s:\n", p.Namespace, p.UnitID)
	for _, h := range rows {
		fmt.Fprintf(&text, "  %s  %s  %s\n", h.Job, h.OpenedAt.UTC().Format(time.RFC3339Nano), h.Reason)
	}
	if !p.Yes {
		// The CLI credential filter buffers partial lines until the command exits.
		text.WriteString("Check the infrastructure before releasing these holds. Type yes to release.\n")
	}
	if output == nil {
		return zero, errHoldNotConfirmed
	}
	n, writeErr := io.WriteString(output, text.String())
	if writeErr != nil {
		return zero, fmt.Errorf("%s: display holds: %w", holdCommand, writeErr)
	}
	if n != text.Len() {
		return zero, io.ErrShortWrite
	}
	if !p.Yes && !confirmHolds(input) {
		return zero, errHoldNotConfirmed
	}

	return req, nil
}

func (p HoldPrompt) request(rows []HoldOpening) (changehold.ReleaseRequest, error) {
	var zero changehold.ReleaseRequest
	if len(rows) == 0 {
		return zero, changehold.ErrNone
	}
	seen := make(map[string]bool)
	req := changehold.ReleaseRequest{Jobs: nil, Reason: p.Reason}
	for _, h := range rows {
		if !job.ValidID(job.ID(h.Job)) || h.OpenedAt.IsZero() ||
			(!h.Reason.Valid() && h.Reason != changehold.PreviewUnknown) {
			return zero, changehold.ErrInvalid
		}
		if !seen[h.Job] {
			req.Jobs = append(req.Jobs, h.Job)
			seen[h.Job] = true
		}
	}
	if err := req.Validate(); err != nil {
		return zero, err
	}

	return req, nil
}

func confirmHolds(input io.Reader) bool {
	if input == nil {
		return false
	}
	const limit = 6
	line, err := bufio.NewReader(io.LimitReader(input, limit)).ReadString('\n')

	return err == nil && (line == "yes\n" || line == "yes\r\n")
}

func (p HoldPrompt) matches(preview HoldPreview) bool {
	return p.Namespace == preview.Namespace && p.UnitID == preview.UnitID &&
		ident.Valid(p.Namespace, namespace.MaxNameLength) && changehold.KnownUnitID(p.UnitID)
}

// releaseHolds sends the confirmed list once. A 409 must return to the
// operator, even if a second read could give a matching list.
func (conn inventoryConn) releaseHolds(
	ctx context.Context,
	p HoldPrompt,
	preview HoldPreview,
	input io.Reader,
	output io.Writer,
) error {
	req, err := p.Confirm(preview, input, output)
	if err != nil {
		return err
	}
	body := struct {
		Jobs   []string `json:"jobs"`
		Reason string   `json:"reason"`
	}{Jobs: req.Jobs, Reason: req.Reason}
	return inventoryDo(ctx, conn, inventoryCall{
		command: holdCommand, method: http.MethodPost,
		path: inventoryPath("namespaces", p.Namespace, "units", p.UnitID, "change-hold", "release") + p.deletionQuery(),
		body: body, want: http.StatusNoContent, out: nil, maxAnswer: 0,
	})
}

func (p HoldPrompt) deletionQuery() string {
	if p.DeletedAt.IsZero() {
		return ""
	}
	return "?deletedAt=" + url.QueryEscape(p.DeletedAt.UTC().Format(time.RFC3339Nano))
}
