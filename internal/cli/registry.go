package cli

import (
	"context"
	"encoding/json"
	"flag"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"

	"opendustpan.org/opendustpan/internal/api/apidesc"
	"opendustpan.org/opendustpan/pkg/namespace"
	"opendustpan.org/opendustpan/pkg/registry"
)

// RegistryCommand builds a command from a registry operation. Read the
// embedded description only for the selected command.
func RegistryCommand(path, id, synopsis string) Command {
	command := "registry " + path
	return Command{
		Path: strings.Fields(command), Synopsis: synopsis, Settings: SettingsFor("server", "ca-file", "allow-tls12"),
		Run: func(ctx context.Context, args []string, stdout, stderr io.Writer) error {
			ops, err := apidesc.Read(apidesc.Document())
			if err != nil {
				return fmt.Errorf("read API description: %w", err)
			}
			for i := range ops {
				if ops[i].ID == id {
					var f registryFlags
					if err := f.parse(command, &ops[i], args, stderr); err != nil {
						return err
					}
					return f.run(ctx, command, &ops[i], stdout)
				}
			}
			return fmt.Errorf("%w: missing operation %s", ErrInventoryRequest, id)
		},
	}
}

type registryFlags struct {
	serverFlags

	ns, kind, name, system, version, reason string
	include                                 bool
}

func (f *registryFlags) parse(command string, op *apidesc.Operation, args []string, stderr io.Writer) error {
	fs := flag.NewFlagSet(command, flag.ContinueOnError)
	fs.SetOutput(stderr)
	fs.Usage = func() { PrintUsage(fs, RegistryCommand("", "", "").Settings) }

	if err := f.register(fs); err != nil {
		return fmt.Errorf("read settings: %w", err)
	}

	fs.StringVar(&f.ns, "namespace", "", "Namespace name")
	if strings.Contains(op.Path, "{version}") {
		fs.StringVar(&f.kind, "kind", "", "provider, module or plugin")
		fs.StringVar(&f.name, "name", "", "Release name")
		fs.StringVar(&f.version, "version", "", "Release version")
	}
	for _, param := range op.Query {
		switch param.Name {
		case "system":
			fs.StringVar(&f.system, param.Name, "", param.Description)
		case "include":
			fs.BoolVar(&f.include, param.Name, false, param.Description)
		default:
			return fmt.Errorf("%w: unknown query parameter %s", ErrInventoryRequest, param.Name)
		}
	}
	if op.Method == http.MethodPost {
		fs.StringVar(&f.reason, "reason", "", "Reason for this change")
	}
	if err := Parse(fs, args); err != nil {
		return fmt.Errorf("parse flags: %w", err)
	}
	if fs.NArg() != 0 {
		return argumentError(command, "takes no arguments", "--help")
	}
	return nil
}

func (f *registryFlags) requestPath(op *apidesc.Operation) (string, error) {
	ns, err := namespace.ParseName(f.ns)
	if err != nil {
		return "", fmt.Errorf("%w: %w", ErrInventoryArguments,
			flagSetting("namespace").Refuse(SourceFlag, errNamespace, err))
	}
	path := strings.ReplaceAll(op.Path, "{namespace}", url.PathEscape(ns.String()))
	if strings.Contains(path, "{version}") {
		addr := registry.Address{Namespace: ns, Kind: registry.Kind(f.kind), Name: f.name, System: f.system}
		if err = addr.Validate(); err != nil {
			return "", fmt.Errorf("%w: check --kind, --name and --system: %w", ErrInventoryArguments,
				flagSetting("name").Refuse(SourceFlag, errRelease, err))
		}
		if err = registry.ValidateVersion(f.version); err != nil {
			return "", fmt.Errorf("%w: %w", ErrInventoryArguments,
				flagSetting("version").Refuse(SourceFlag, errVersion, err))
		}
		path = strings.NewReplacer("{name}", url.PathEscape(f.name), "{kind}", f.kind, "{version}", url.PathEscape(f.version)).
			Replace(path)
	}
	if f.system != "" {
		path += "?system=" + url.QueryEscape(f.system)
	}
	if f.include {
		path += "?include=true"
	}
	return path, nil
}

func (f *registryFlags) run(
	ctx context.Context,
	command string,
	op *apidesc.Operation,
	stdout io.Writer,
) error {
	path, err := f.requestPath(op)
	if err != nil {
		return err
	}
	server, err := f.checkServer(command)
	if err != nil {
		return err
	}
	token, err := inventoryToken(ctx, command)
	if err != nil {
		return err
	}
	var answer json.RawMessage
	call := inventoryCall{
		command: command,
		method:  op.Method,
		path:    path,
		want:    op.Statuses[0],
		body:    nil,
		out:     &answer, maxAnswer: 0,
	}
	if op.Method == http.MethodPost {
		if strings.TrimSpace(f.reason) == "" {
			return argumentError(command, "needs --reason", "--help")
		}
		call.body = map[string]string{"reason": f.reason}
		call.out = nil
	}
	conn := inventoryConn{server: server, caFile: f.caFile, allowTLS12: f.allowTLS12, token: token}
	if err := inventoryDo(ctx, conn, call); err != nil {
		return err
	}
	if call.out == nil {
		return writeLine(stdout, command, "%s\n", f.changeLine(op.ID))
	}
	if op.ID == "listRegistryReleases" {
		return writeReleaseList(stdout, command, answer)
	}
	return writeLine(stdout, command, "%s\n", answer)
}

type registryListRow struct {
	Kind    string `json:"kind"`
	Name    string `json:"name"`
	System  string `json:"system"`
	Version string `json:"version"`
	State   string `json:"state"`
}

func writeReleaseList(out io.Writer, command string, answer json.RawMessage) error {
	var doc struct {
		Releases []registryListRow `json:"releases"`
	}
	if err := json.Unmarshal(answer, &doc); err != nil {
		return fmt.Errorf("decode releases: %w", err)
	}
	if err := writeLine(out, command, "KIND\tNAME\tSYSTEM\tVERSION\tSTATE\n"); err != nil {
		return err
	}
	for _, r := range doc.Releases {
		err := writeLine(
			out,
			command,
			"%s\t%s\t%s\t%s\t%s\n",
			cleanInventoryText(r.Kind),
			cleanInventoryText(r.Name),
			cleanInventoryText(r.System),
			cleanInventoryText(r.Version),
			cleanInventoryText(r.State),
		)
		if err != nil {
			return err
		}
	}
	return nil
}

// stateChangeVerb names the result of the state change operation opID. An
// operation that is not a state change gives "Changed".
func stateChangeVerb(opID string) string {
	switch opID {
	case "deprecateRegistryRelease":
		return "Deprecated"
	case "yankRegistryRelease":
		return "Yanked"
	case "revokeRegistryRelease":
		return "Revoked"
	default:
		return "Changed"
	}
}

// changeLine returns the line that a state change prints, for example
// "Revoked provider payments 1.0.0.". A module names its target system after
// its name, for example "Deprecated module vpc/aws 1.0.0.".
func (f *registryFlags) changeLine(opID string) string {
	name := f.name
	if f.system != "" {
		name += "/" + f.system
	}

	return fmt.Sprintf("%s %s %s %s.", stateChangeVerb(opID), f.kind, name, f.version)
}
