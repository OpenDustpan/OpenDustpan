package cli

import (
	"context"
	stdjson "encoding/json"
	"encoding/json/v2"
	"errors"
	"flag"
	"fmt"
	"io"
	"net/http"
	"strings"
	"time"

	"opendustpan.org/opendustpan/internal/changehold"
	"opendustpan.org/opendustpan/pkg/accesstoken"
	"opendustpan.org/opendustpan/pkg/audit"
	"opendustpan.org/opendustpan/pkg/namespace"
)

const holdUsage = "--namespace NAME UNIT_ID --reason TEXT [--deleted-at TIME] [--yes] [--server URL] [--ca-file FILE] [--allow-tls12]"

const holdAccessHelp = "Set DUSTPAN_ADMIN_TOKEN or DUSTPAN_ADMIN_TOKEN_FILE to a personal access token."

var errHoldUnavailable = fmt.Errorf(
	"%s: %w: check the namespace, unit ID and your access. For a deleted unit, verify --deleted-at against deleted inventory. Run opendustpan units release-hold --help",
	holdCommand,
	ErrInventoryRequest,
)

// ReleaseHoldCommand declares the client flags for a unit hold release.
func ReleaseHoldCommand(run RunFunc) Command {
	return Command{
		Path:     []string{"units", "release-hold"},
		Synopsis: "Show and release the change holds on one unit.",
		Settings: SettingsFor("server", "ca-file", "allow-tls12", "namespace", "reason", "deleted-at", "yes"),
		Run:      run,
	}
}

// ReleaseHold builds a command with an explicit confirmation input. The
// server checks that the access token belongs to a person with permission
// to see the jobs and release the holds.
func ReleaseHold(input io.Reader) RunFunc {
	return func(ctx context.Context, args []string, stdout, stderr io.Writer) error {
		conn, p, err := parseHoldCommand(ctx, args, stderr)
		if errors.Is(err, flag.ErrHelp) {
			return nil
		}
		if err != nil {
			return err
		}

		preview, err := conn.previewHolds(ctx, p)
		if err != nil {
			return err
		}
		err = conn.releaseHolds(ctx, p, preview, input, stdout)
		if errors.Is(err, errHoldUnavailable) {
			return errHoldUnavailable
		}
		if errors.Is(err, ErrInventoryRequest) {
			// A refusal can quote the request. A lost answer can also mean
			// the release committed. Never print the reply or repeat the POST.
			return fmt.Errorf("%s: %w: check the current holds before trying again", holdCommand, ErrInventoryRequest)
		}
		return err
	}
}

func parseHoldCommand(ctx context.Context, args []string, stderr io.Writer) (inventoryConn, HoldPrompt, error) {
	var conn inventoryConn
	var p HoldPrompt
	var server serverFlags
	fs := flag.NewFlagSet(holdCommand, flag.ContinueOnError)
	fs.SetOutput(io.Discard)
	if err := server.register(fs); err != nil {
		return conn, p, err
	}
	ByFlag("namespace").String(fs, &p.Namespace)
	deleted := ByFlag("deleted-at")
	fs.Func(deleted.Flag, deleted.Help, func(value string) error { return setHoldDeletion(&p, value) })
	fs.StringVar(&p.Reason, "reason", "", "why it is safe to release the holds, recorded in the audit log")
	if err := ByFlag("yes").Bool(fs, &p.Yes); err != nil {
		return conn, p, err
	}
	id, err := holdOperand(fs, args)
	if err != nil {
		helpErr := writeLine(stderr, holdCommand, "Usage: opendustpan %s %s\n%s\n"+
			"You need namespace:read, unit:read, job:read and unit:write-forced.\n"+
			"Use the stable unit ID. For a deleted unit, copy deletedAt exactly from deleted inventory.\n"+
			"Check the infrastructure before you confirm. Type yes to release the displayed holds.\n", holdCommand, holdUsage, holdAccessHelp)
		if helpErr != nil {
			return conn, p, helpErr
		}
		fs.SetOutput(stderr)
		PrintDefaults(fs, ReleaseHoldCommand(nil).Settings)
		return conn, p, err
	}
	p.UnitID = id
	if _, nameErr := namespace.ParseName(p.Namespace); nameErr != nil {
		return conn, p, argumentError(holdCommand, "a valid namespace", holdUsage)
	}
	if strings.TrimSpace(p.Reason) == "" || audit.ValidateReason(p.Reason) != nil {
		return conn, p, argumentError(holdCommand, "a valid nonempty reason", holdUsage)
	}
	conn.server, err = server.checkServer(holdCommand)
	if err != nil {
		return conn, p, err
	}
	conn.caFile, conn.allowTLS12 = server.caFile, server.allowTLS12
	token, err := inventoryToken(ctx, holdCommand)
	if err != nil || !accesstoken.LooksLikeSecret(token) {
		return conn, p, fmt.Errorf("%s: %w: %s", holdCommand, ErrInventoryNoToken, holdAccessHelp)
	}
	conn.token = token
	return conn, p, nil
}

// holdOperand accepts a single unit ID before, between or after flags.
// Reject repeated flags and ambiguous missing values without echoing any
// command-line text, including the private reason.
func holdOperand(fs *flag.FlagSet, args []string) (string, error) {
	bad := argumentError(holdCommand, "one unit ID and the release flags", holdUsage)
	var id string
	for len(args) > 0 {
		arg := args[0]
		args = args[1:]
		if arg == "--help" || arg == "-h" {
			return "", flag.ErrHelp
		}
		if !strings.HasPrefix(arg, "-") {
			if id != "" || !changehold.KnownUnitID(arg) {
				return "", bad
			}
			id = arg
			continue
		}
		n, ok := setHoldFlag(fs, arg, args)
		if !ok {
			return "", bad
		}
		args = args[n:]
	}
	if id == "" {
		return "", bad
	}
	return id, nil
}

func setHoldFlag(fs *flag.FlagSet, arg string, rest []string) (int, bool) {
	name, value, inline := strings.Cut(strings.TrimPrefix(strings.TrimPrefix(arg, "-"), "-"), "=")
	count := fs.NFlag()
	n := 0
	if !inline {
		switch name {
		case "yes", "allow-tls12":
			value = "true"
		default:
			if len(rest) == 0 || strings.HasPrefix(rest[0], "-") {
				return 0, false
			}
			n, value = 1, rest[0]
		}
	}
	return n, fs.Set(name, value) == nil && fs.NFlag() > count
}

type holdViewRow struct {
	Job      string              `json:"job"`
	Reason   changehold.OpenCode `json:"reason"`
	OpenedAt time.Time           `json:"openedAt"`
}

// previewHolds reads the private view once with the same token, redirect
// refusal, timeout and response bound as other inventory commands.
func (conn inventoryConn) previewHolds(ctx context.Context, p HoldPrompt) (HoldPreview, error) {
	var raw stdjson.RawMessage
	var preview HoldPreview
	err := inventoryDo(ctx, conn, inventoryCall{
		command: holdCommand, method: http.MethodGet,
		path: inventoryPath("namespaces", p.Namespace, "units", p.UnitID, "change-hold") + p.deletionQuery(),
		body: nil, want: http.StatusOK, out: &raw, maxAnswer: inventoryMaxAnswerBytes,
	})
	if errors.Is(err, errHoldUnavailable) {
		return preview, errHoldUnavailable
	}
	if err != nil {
		return preview, fmt.Errorf("%s: %w: cannot read holds, check the server and token",
			holdCommand, ErrInventoryRequest)
	}
	var wire struct {
		Namespace string             `json:"namespace"`
		UnitID    string             `json:"unit"`
		Holds     []holdViewRow      `json:"changeHolds"`
		DeletedAt stdjson.RawMessage `json:"deletedAt"`
	}
	if json.Unmarshal(raw, &wire, json.RejectUnknownMembers(true)) != nil || wire.Holds == nil ||
		!p.matchesDeletion(wire.DeletedAt) {
		return preview, fmt.Errorf("%s: %w: invalid hold preview", holdCommand, ErrInventoryRequest)
	}
	preview.Namespace, preview.UnitID = wire.Namespace, wire.UnitID
	preview.Holds = make([]HoldOpening, 0, len(wire.Holds))
	for _, row := range wire.Holds {
		preview.Holds = append(preview.Holds, HoldOpening(row))
	}
	return preview, nil
}

// setHoldDeletion runs only for an explicit flag. Never let a blank or rounded
// selector retarget the request to a live unit or another deletion.
func setHoldDeletion(p *HoldPrompt, value string) error {
	at, err := time.Parse(time.RFC3339Nano, value)
	if err != nil || at.IsZero() || at.UTC().Format(time.RFC3339Nano) != value ||
		!at.Equal(time.UnixMilli(at.UnixMilli())) {
		return argumentError(holdCommand, "the exact UTC deletedAt value from deleted inventory", holdUsage)
	}
	p.DeletedAt = at
	return nil
}

// matchesDeletion distinguishes an omitted field from null or a blank
// timestamp. A server that ignores the selector cannot confirm a deletion.
func (p HoldPrompt) matchesDeletion(raw stdjson.RawMessage) bool {
	if p.DeletedAt.IsZero() {
		return raw == nil
	}
	var stamp string
	return json.Unmarshal(raw, &stamp) == nil && stamp == p.DeletedAt.UTC().Format(time.RFC3339Nano)
}
