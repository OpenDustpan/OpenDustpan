package main

// Recovery of a lost administrator through the host: the host command makes
// a temporary administrator for one named person, with a fixed expiry and a
// personal access token. It opens the database named by --database itself,
// like serve does: it needs no listener, no identity provider and no DNS.
// This is the one command besides serve that opens the database: host shell
// access already controls the key and the database. The person comes from
// the command line, never from a configuration file, and the command reads
// no token from one either: host access is the credential, and the command
// prints the new secret once.
//
//	opendustpan host create-temp-admin --database sqlite:<path> --reason <text> <person>
//
// The command refuses when DUSTPAN_DISABLE_HOST_RECOVERY turns it off, when
// that variable holds a value that is not a bool, when the recovery mode of
// the installation is none, and while a restore checks or applies: the
// restore can replace the access tables. It needs a reason: --reason, or a
// prompt on a terminal. It applies no migration: it refuses a database with a pending
// migration, so the server stays the one process that changes the schema.
// In one store transaction it makes a new person principal, grants it the
// site-administrator role on the installation, records the temporary
// administrator with the reason, and issues its token, each with its audit
// entry. The person must name no principal that exists: the
// command never reuses one, so an expiry never ends a normal account. The
// exit code is 0 on success and 1 on any refusal.

import (
	"bufio"
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"log/slog"
	"os"
	"os/user"
	"strings"
	"time"

	"opendustpan.org/opendustpan/internal/cli"
	"opendustpan.org/opendustpan/pkg/access"
	"opendustpan.org/opendustpan/pkg/accesstoken"
	"opendustpan.org/opendustpan/pkg/audit"
	"opendustpan.org/opendustpan/pkg/dustpan"
	"opendustpan.org/opendustpan/pkg/principal"
	"opendustpan.org/opendustpan/pkg/setting"
	"opendustpan.org/opendustpan/pkg/tempadmin"
)

// Sentinel errors of the host command. Each error text names what failed
// and the one command that helps.
var (
	// errHostNeedsPerson reports a host run without exactly one person
	// name on the command line.
	errHostNeedsPerson = errors.New(
		"host create-temp-admin needs one person name: opendustpan host create-temp-admin --reason <text> <person>",
	)
	// ErrPersonExists reports a host run that names a person that a
	// principal already holds.
	ErrPersonExists = errors.New("person already exists")
	// errHostOff reports a host run while the operator turned the command
	// off.
	errHostOff = errors.New(
		"host create-temp-admin is off: unset DUSTPAN_DISABLE_HOST_RECOVERY on the host, then run the command again",
	)
	// errHostModeNone reports a host run on an installation with no
	// break-glass.
	errHostModeNone = errors.New(
		"host create-temp-admin is off: the recovery mode is none (no break-glass): " +
			"set DUSTPAN_RECOVERY_MODE=bootstrap on the host, then run the command again",
	)
	// errHostBadMode reports a recovery mode that the command does not know.
	errHostBadMode = errors.New("unknown recovery mode: set DUSTPAN_RECOVERY_MODE to bootstrap, signed-request or none")
	// errHostMigrationsPending reports a host run on a database with a
	// pending migration.
	errHostMigrationsPending = errors.New("host create-temp-admin applies no migration")
	// errHostNeedsReason reports a host run with no reason.
	errHostNeedsReason = errors.New(
		"host create-temp-admin needs a reason: opendustpan host create-temp-admin --reason <text> <person>",
	)
)

// Recovery modes of the installation. The host command runs in the modes
// bootstrap and signed-request, and refuses in the mode none.
const (
	modeBootstrap     = "bootstrap"
	modeSignedRequest = "signed-request"
	modeNone          = "none"
)

// hostSweepNote is the line that the host command writes to standard error
// when the sweep of ended temporary administrators does not end every record.
const hostSweepNote = "some ended temporary administrators did not expire: " +
	"run the command again, then check the server log"

// hostTokenService returns the access token service of the host command. Its
// fresh step guard is the guard of the server, so the setting freshAuthEnabled
// decides the step for a token change of the host command too. Its reach
// config has no store of grants: a host command makes a token and reads no
// reach. It holds the settings reader, as each reach config does.
func hostTokenService(st store) (*accesstoken.Service, error) {
	fresh, err := dustpan.FreshGuard(st.builtin())
	if err != nil {
		return nil, fmt.Errorf("fresh step guard: %w", err)
	}

	settings, err := hostSettings(st)
	if err != nil {
		return nil, err
	}

	tokens, err := accesstoken.NewService(accesstoken.Config{
		Makers: nil,
		Reach: access.ReachConfig{
			Grants:      nil,
			Roles:       nil,
			Callers:     nil,
			Principals:  nil,
			Collections: nil,
			Units:       nil,
			Settings:    settings,
			Now:         nil,
		},
		Store:      st,
		Principals: st,
		Audit:      st,
		TempAdmins: st,
		Guard:      fresh,
		Authorizer: nil,
		Logger:     nil,
		Now:        nil,
		NewID:      nil,
	})
	if err != nil {
		return nil, fmt.Errorf("access token service: %w", err)
	}

	return tokens, nil
}

// hostReviewNote is the line that the host command writes to standard error
// after a create: no store keeps break-glass reviews yet, so no review opens
// at the expiry.
const hostReviewNote = "note: no break-glass review opens for this temporary administrator yet: " +
	"review its audit entries by hand after the expiry"

// hostGuideNote is the line that the host command writes to standard error
// after hostReviewNote: it names the guide with the steps that come next.
const hostGuideNote = "next: follow docs/guides/nobody-can-sign-in.md to bring an administrator back"

// maxReasonBytes caps the reason that the host command reads from the
// prompt, so the read never takes all memory.
const maxReasonBytes = 4096

// hostSubject is the subject of the audit entries of the host command: the
// host itself acted, through no sign-in.
const hostSubject = tempadmin.HostSubject

// hostEntry returns the audit entry of one host step: the host as the
// subject, through the API channel, with the action of the caller. The
// service of the step sets the time, the scope, the kind, the outcome and
// the object.
func hostEntry(action string) audit.Entry {
	return audit.Entry{
		FenceVersion:  0,
		At:            time.Time{},
		Namespace:     "",
		Subject:       hostSubject,
		IDPSubject:    "",
		TokenID:       "",
		Action:        action,
		Object:        "",
		Version:       "",
		ValuePath:     "",
		ValueCount:    nil,
		Changes:       nil,
		SourceIP:      "",
		UserAgent:     "",
		Channel:       audit.ChannelAPI,
		Kind:          "",
		Outcome:       "",
		RequestID:     "",
		ObjectID:      "",
		PrevHash:      "",
		Hash:          "",
		Sequence:      0,
		Reason:        "",
		PrincipalKind: "",
		JobID:         "",
		Origin:        nil,
	}
}

// hostFlags holds the settings of the host command.
type hostFlags struct {
	common

	// nameSource adds the source of the value to a refusal. setUpStore sets it.
	nameSource func(error) error
	reason     string
	mode       string
	// resetLimit asks for a reset of the stored session limit, with no person.
	resetLimit bool
	// allowTLS12 and tls12Destinations build the TLS version policy of the
	// database connection, with the same rule as serve.
	allowTLS12        bool
	tls12Destinations string
	// allowInsecureDatabase lets the command open a PostgreSQL store with a
	// transport below verify-full, with the same rule as serve.
	allowInsecureDatabase bool
	// storeOptions are the options of the open of the store, built from the
	// flags after the parse.
	storeOptions []dustpan.StoreOption
}

// errHostResetWithPerson reports a reset of the session limit together with a
// person name: the two actions run apart.
var errHostResetWithPerson = errors.New(
	"host create-temp-admin --reset-session-limit takes no person name: " +
		"opendustpan host create-temp-admin --reset-session-limit --reason <text>",
)

// hostIO holds what the host command reads besides its arguments: the
// standard input of the reason prompt, whether it is a terminal, and the
// environment.
type hostIO struct {
	stdin    io.Reader
	terminal bool
	lookup   cli.LookupFunc
}

// hostCreateTempAdmin runs the host command: it opens the database and
// makes the person a temporary administrator, then prints the secret of
// the new token once with its fixed expiry.
func hostCreateTempAdmin(ctx context.Context, args []string, stdout, stderr io.Writer) error {
	in := hostIO{stdin: os.Stdin, terminal: isTerminal(os.Stdin, stderr), lookup: os.LookupEnv}

	return hostCreateTempAdminWithIO(ctx, args, in, stdout, stderr)
}

// registerHost registers the flags of host create-temp-admin. The recovery
// mode reads its variable with lookup. It returns the error of each bool
// variable (--allow-insecure-database, --allow-tls12) that holds a value that
// is not a bool, so the command stops before it opens the store.
func (f *hostFlags) registerHost(fs *flag.FlagSet, lookup cli.LookupFunc) error {
	f.register(fs)
	cli.ByFlag("reason").String(fs, &f.reason)
	fs.BoolVar(&f.resetLimit, "reset-session-limit", false,
		"delete the stored temporary administrator session limit, so the default of 1 hour applies; needs --reason")

	cli.ByFlag("recovery-mode").StringWith(fs, &f.mode, lookup)
	cli.ByFlag("tls12-destinations").String(fs, &f.tls12Destinations)
	insecureErr := cli.ByFlag(cli.AllowInsecureDatabaseFlag).Bool(fs, &f.allowInsecureDatabase)

	return errors.Join(insecureErr, cli.ByFlag("allow-tls12").Bool(fs, &f.allowTLS12))
}

// parseHostFlags registers and parses the flags of host create-temp-admin,
// checks that the host command is allowed, and builds the options of the
// store. It answers the flags and the arguments after them.
func parseHostFlags(args []string, in hostIO, stderr io.Writer) (*hostFlags, []string, error) {
	var f hostFlags

	fs := flag.NewFlagSet("host create-temp-admin", flag.ContinueOnError)
	fs.SetOutput(stderr)
	setHostUsage(fs)

	if err := f.registerHost(fs, in.lookup); err != nil {
		return nil, nil, fmt.Errorf("read settings: %w", err)
	}

	if err := cli.Parse(fs, args); err != nil {
		return nil, nil, fmt.Errorf("parse flags: %w", err)
	}

	if err := hostAllowed(in.lookup, f.mode); err != nil {
		return nil, nil, err
	}

	if err := f.setUpStore(fs); err != nil {
		return nil, nil, err
	}

	return &f, fs.Args(), nil
}

// hostCreateTempAdminWithIO is hostCreateTempAdmin with an explicit
// standard input, terminal flag and environment, so tests drive each.
func hostCreateTempAdminWithIO(
	ctx context.Context, args []string, in hostIO, stdout, stderr io.Writer,
) error {
	f, rest, parseErr := parseHostFlags(args, in, stderr)
	if parseErr != nil {
		return parseErr
	}

	if f.resetLimit {
		return hostResetSessionLimit(ctx, hostReset{flags: f, rest: rest, in: in}, stdout, stderr)
	}

	if len(rest) != 1 || strings.TrimSpace(rest[0]) == "" {
		return errHostNeedsPerson
	}

	person := strings.TrimSpace(rest[0])

	if err := principal.ValidateSubject(person); err != nil {
		return err
	}

	reason, err := hostReason(f.reason, in, stderr)
	if err != nil {
		return err
	}

	made, err := runHostCreate(ctx, f, hostInput{person: person, reason: reason}, stderr)
	if err != nil {
		return err
	}

	_, err = fmt.Fprintf(stdout, "person: %s\ntoken: %s\nexpires: %s\n",
		made.subject, made.secret, made.expires.UTC().Format(time.RFC3339Nano))
	if err != nil {
		return fmt.Errorf("write host output: %w", err)
	}

	if _, err := fmt.Fprintf(stderr, "%s\n%s\n", hostReviewNote, hostGuideNote); err != nil {
		return fmt.Errorf("write host note: %w", err)
	}

	return nil
}

// setUpStore checks that the database URL is set and that its transport
// passes the rule of serve, and builds the options of the open of
// the store from the TLS flags, with the same rules as serve. It opens no
// store.
func (f *hostFlags) setUpStore(fs *flag.FlagSet) error {
	f.nameSource = func(err error) error {
		return cli.NameSource(err, func(s *cli.Setting) cli.Source { return s.SourceIn(fs) })
	}

	if strings.TrimSpace(f.database) == "" {
		return errNoDatabase
	}

	if err := checkSQLitePath(f.database); err != nil {
		return fmt.Errorf("host create-temp-admin: %w", f.nameSource(err))
	}

	if err := checkDatabaseTransport(f.database, f.allowInsecureDatabase); err != nil {
		return fmt.Errorf("host create-temp-admin: %w", f.nameSource(err))
	}

	policy, err := buildTLSPolicy(f.allowTLS12, f.tls12Destinations)
	if err != nil {
		return fmt.Errorf("host create-temp-admin: %w", f.nameSource(err))
	}

	f.storeOptions = []dustpan.StoreOption{dustpan.WithStoreTLSPolicy(policy)}
	if f.allowInsecureDatabase {
		f.storeOptions = append(f.storeOptions, dustpan.WithStoreInsecureTransport())
	}

	return nil
}

// hostAllowed returns why the host command must not run: the off switch
// in the environment that lookup reads is on or holds a value that is not
// a bool, or the recovery mode is none or unknown. It opens no store.
func hostAllowed(lookup cli.LookupFunc, mode string) error {
	off, err := cli.HostRecoveryOff(lookup)
	if err != nil {
		return fmt.Errorf("host create-temp-admin: %w", err)
	}

	if off {
		return errHostOff
	}

	switch strings.TrimSpace(mode) {
	case modeBootstrap, modeSignedRequest:
		return nil
	case modeNone:
		return errHostModeNone
	default:
		// The value can be a secret that was put in the wrong variable, so the
		// error does not show it.
		return errHostBadMode
	}
}

// hostReason answers the reason of the run: the flag value, or a line that
// the operator types at a prompt on a terminal. A run with no reason, or
// with a reason that tempadmin.ValidateReason refuses, fails.
func hostReason(flagValue string, in hostIO, stderr io.Writer) (string, error) {
	reason := strings.TrimSpace(flagValue)

	if reason == "" && in.terminal {
		if _, err := fmt.Fprint(stderr, "Reason for the temporary administrator: "); err != nil {
			return "", fmt.Errorf("write the reason prompt: %w", err)
		}

		line, err := bufio.NewReader(io.LimitReader(in.stdin, maxReasonBytes)).ReadString('\n')
		if err != nil && !errors.Is(err, io.EOF) {
			return "", fmt.Errorf("read the reason: %w", err)
		}

		reason = strings.TrimSpace(line)
	}

	if reason == "" {
		return "", errHostNeedsReason
	}

	if err := tempadmin.ValidateReason(reason); err != nil {
		return "", fmt.Errorf("host create-temp-admin: %w", err)
	}

	return reason, nil
}

// hostReset is the input of one reset of the stored session limit.
type hostReset struct {
	flags *hostFlags
	rest  []string
	in    hostIO
}

// hostResetSessionLimit runs the reset of the stored session limit: it
// deletes the stored value and writes an audit entry with the reason. It
// takes no person name.
func hostResetSessionLimit(ctx context.Context, r hostReset, stdout, stderr io.Writer) error {
	f := r.flags

	if len(r.rest) != 0 {
		return errHostResetWithPerson
	}

	reason, err := hostReason(f.reason, r.in, stderr)
	if err != nil {
		return err
	}

	st, err := openStore(ctx, f.database, slog.New(slog.DiscardHandler), openNoMigrate, "", f.storeOptions...)
	if err != nil {
		return f.openError(err)
	}

	defer st.close()

	err = tempadmin.ResetSessionLimit(ctx, st.builtin().SettingStore(), tempadmin.ResetInput{
		Mode: strings.TrimSpace(f.mode), Reason: reason, Audit: st, Entry: hostEntry(""), Now: nil,
	})
	if err != nil {
		return fmt.Errorf("host create-temp-admin: %w", err)
	}

	_, err = fmt.Fprintf(stdout, "setting: %s\nstored value: deleted\neffective value: %s\n",
		tempadmin.SettingSessionLimit, tempadmin.DefaultSessionLimit)
	if err != nil {
		return fmt.Errorf("write host output: %w", err)
	}

	return nil
}

// openError answers the error of the open of the database for a person: with no
// path, and with the step that helps.
func (f *hostFlags) openError(err error) error {
	return hostOpenError(f.nameSource(databaseOpenError(f.database, err)))
}

// hostOpenError says what a person does after the open of the database
// with no migration failed with err. It does not show the database URL, which can
// hold a password.
func hostOpenError(err error) error {
	if errors.Is(err, dustpan.ErrStoreMigrationsPending) {
		return fmt.Errorf(
			"%w: the database has pending migrations: back up the database, start opendustpan serve with the same "+
				"--database (DUSTPAN_DATABASE) and this binary to apply them, then run the command again: %w",
			errHostMigrationsPending, err,
		)
	}

	if errors.Is(err, dustpan.ErrStoreInUse) {
		return fmt.Errorf(
			"host create-temp-admin: the database is in use: stop the server that uses this file, then run the command again: %w",
			err,
		)
	}

	return err
}

// runHostCreate opens the database with no migration and makes the
// temporary administrator of in.
func runHostCreate(ctx context.Context, f *hostFlags, in hostInput, stderr io.Writer) (hostMade, error) {
	st, err := openStore(ctx, f.database, slog.New(slog.DiscardHandler), openNoMigrate, "", f.storeOptions...)
	if err != nil {
		return hostMade{}, f.openError(err)
	}

	defer st.close()

	return createTempAdmin(ctx, st, in, stderr)
}

// hostInput names one run: the person and the reason.
type hostInput struct {
	person string
	reason string
}

// hostMade is the result of a host create: the person, the secret of the
// new token shown once, and its fixed expiry.
type hostMade struct {
	subject string
	secret  string
	expires time.Time
}

// createTempAdmin makes in.person a temporary administrator through the
// store st. It refuses while a restore checks or applies. It sweeps the
// records that ended first, then makes the person,
// its site-administrator grant, its record and its token in one store
// transaction, so a crash leaves all of them or none. The record and the
// token share one lifetime: the token policy maximum when that is below
// the fixed temporary administrator lifetime, or that lifetime otherwise.
func createTempAdmin(ctx context.Context, st store, in hostInput, stderr io.Writer) (hostMade, error) {
	// Defense in depth: the issuer and the store refuse a recovery during a
	// restore too; this check stays so that the sweep below writes nothing
	// while a restore runs.
	if err := refuseHostDuringRestore(ctx, st); err != nil {
		return hostMade{}, err
	}

	temps, err := tempadmin.NewService(tempadmin.Config{Store: st, Reviews: nil, Now: nil, Logger: nil})
	if err != nil {
		return hostMade{}, fmt.Errorf("temporary administrator service: %w", err)
	}

	if _, sweepErr := temps.Sweep(ctx, hostEntry(tempadmin.Action)); sweepErr != nil {
		if !errors.Is(sweepErr, tempadmin.ErrSweepIncomplete) {
			return hostMade{}, fmt.Errorf("sweep ended temporary administrators: %w", sweepErr)
		}

		if _, werr := fmt.Fprintln(stderr, hostSweepNote); werr != nil {
			return hostMade{}, fmt.Errorf("write sweep note: %w", werr)
		}
	}

	if _, readErr := st.GetPrincipalBySubject(ctx, in.person); readErr == nil {
		return hostMade{}, personExists(in.person)
	} else if !errors.Is(readErr, principal.ErrNotFound) {
		return hostMade{}, fmt.Errorf("read principal %q: %w", in.person, readErr)
	}

	tokens, err := hostTokenService(st)
	if err != nil {
		return hostMade{}, err
	}

	issuer, err := accesstoken.NewHostIssuer(tokens, st, st)
	if err != nil {
		return hostMade{}, fmt.Errorf("host token issuer: %w", err)
	}

	// The check fails closed on a stored limit outside the range.
	limit, err := tempadmin.ResolveSessionLimit(ctx, tempadmin.SessionLimitSource{
		Settings: st.builtin().SettingStore(), Audit: st, Entry: hostEntry(""), At: time.Now(),
	})
	if err != nil {
		return hostMade{}, fmt.Errorf("host create-temp-admin: %w", err)
	}

	got, err := issuer.Recover(ctx, hostEntry(""), accesstoken.HostInput{
		Subject: in.person, Reason: in.reason, CreatedBy: hostOperator(),
		SessionLimit: limit,
	})
	if err != nil {
		return hostMade{}, recoverError(err, in.person)
	}

	return hostMade{subject: in.person, secret: got.Secret.Reveal(), expires: got.Token.ExpiresAt}, nil
}

// recoverError returns the error of a failed recovery of person, with the
// step that helps for a known refusal.
func recoverError(err error, person string) error {
	switch {
	case errors.Is(err, principal.ErrAlreadyExists):
		return personExists(person)
	case errors.Is(err, accesstoken.ErrRestoreRunning):
		return restoreRunning(err)
	default:
		return err
	}
}

// refuseHostDuringRestore refuses the host command while a restore checks or
// applies: the restore can replace the access tables, and the temporary
// administrator would then be lost when the restore ends. It fails closed:
// an error of the read refuses the command too.
func refuseHostDuringRestore(ctx context.Context, st store) error {
	ids, err := st.RunningRestores(ctx)
	if err != nil {
		return fmt.Errorf("host create-temp-admin: read running restores: %w", err)
	}

	if len(ids) > 0 {
		return restoreRunning(fmt.Errorf("%w: %s", accesstoken.ErrRestoreRunning, strings.Join(ids, ", ")))
	}

	return nil
}

// restoreRunning returns the refusal of a host run during a restore, with
// the step that helps.
func restoreRunning(err error) error {
	return fmt.Errorf("host create-temp-admin: %w: wait until the restore ends, then run the command again", err)
}

// hostSettings returns the settings reader of a host command: the stored value
// of each setting over the declarations of the server. A host command has no
// flags of the serve command, so it has no static layer.
func hostSettings(st store) (*setting.Service, error) {
	builtin := st.builtin()

	registry, err := setting.NewRegistry(append(cli.SettingDeclarations(), builtin.SettingDeclarations()...))
	if err != nil {
		return nil, fmt.Errorf("settings registry: %w", err)
	}

	return setting.NewService(builtin.SettingStore(), registry, nil, nil, nil), nil
}

// personExists returns the refusal of a person name that a principal
// already holds. Reusing it would end a normal account at the expiry of the
// record, and a later enable would hand its grants back.
func personExists(person string) error {
	return fmt.Errorf(
		"person %q already exists: pass a name that no principal holds: "+
			"opendustpan host create-temp-admin --reason <text> <person>: %w",
		person,
		ErrPersonExists,
	)
}

// hostOperator names the OS user that runs the host command, for the
// CreatedBy of the temporary administrator record.
func hostOperator() string {
	if u, err := user.Current(); err == nil && u.Username != "" {
		return u.Username
	}

	if name := os.Getenv("USER"); name != "" {
		return name
	}

	return "unknown"
}
