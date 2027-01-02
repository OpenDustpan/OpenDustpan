# Embed the server

`pkg/dustpan` is the Go SDK of the server. A program can build a server with
`dustpan.NewServer` and serve it with `Run`. `Run` returns when the caller
cancels the context. `Close` then closes the built-in store that `WithSQLite`
or `WithPostgreSQL` opened.

This program starts a server on `127.0.0.1:18080` with one store and its settings. Make a
token with `openssl rand -hex 32` and set it in `EXAMPLE_TOKEN`. Run the
program with one argument, a directory that exists:
`EXAMPLE_TOKEN=<token> go run . /var/lib/example`. Stop it with Ctrl-C. A
request to `/api/user` with the header `Authorization: token <token>` shows the
administrator. A token shorter than 32 bytes fails at start with the command
that makes one.

```go
package main

import (
	"context"
	"crypto/rand"
	"fmt"
	"os"
	"os/signal"

	"opendustpan.org/opendustpan/pkg/blob/fs"
	"opendustpan.org/opendustpan/pkg/dustpan"
	"opendustpan.org/opendustpan/pkg/identity"
	"opendustpan.org/opendustpan/pkg/secret"
)

func run(ctx context.Context, dir string) error {
	store, err := dustpan.OpenStore(ctx, "sqlite:"+dir+"/dustpan.db")
	if err != nil {
		return err
	}

	defer store.Close()

	blobs, err := fs.Open(dir + "/blobs")
	if err != nil {
		return err
	}

	authn, err := identity.NewStaticToken("admin", os.Getenv("EXAMPLE_TOKEN"))
	if err != nil {
		return err
	}

	key := make([]byte, 32)
	if _, err := rand.Read(key); err != nil {
		return err
	}

	wrapper, err := secret.NewBuiltinWrapper(key)
	if err != nil {
		return err
	}

	server, err := dustpan.NewServer(
		dustpan.WithBuiltinStore(store),
		dustpan.WithSettings(store.SettingStore(), store.SettingDeclarations(), nil),
		dustpan.WithInstallation("eu-west"),
		dustpan.WithBlobStore(blobs),
		dustpan.WithAuthenticator(authn),
		dustpan.WithSecretWrapper(wrapper),
		dustpan.WithListenAddr("127.0.0.1:18080"),
	)
	if err != nil {
		return err
	}

	defer server.Close()

	return server.Run(ctx)
}

func main() {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt)
	defer stop()

	if err := run(ctx, os.Args[1]); err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
}
```

`OpenStore` opens the built-in SQLite or PostgreSQL store and answers a
`*dustpan.BuiltinStore`. The database takes the forms `sqlite:<path>`,
`postgres://...` and `postgresql://...`. `WithBuiltinStore` sets every store
option of the server from the handle. The caller closes a store that it
opened with `OpenStore`. The server does not close it. `WithSQLite(path)` and
`WithPostgreSQL(dsn)` open the store in one option and the server closes it.

`OpenStore` opens a PostgreSQL store only when each host of the URL uses
`sslmode=verify-full`. It refuses another mode with
`dustpan.ErrStoreTransportNotVerified` before it connects. The option
`dustpan.WithStoreInsecureTransport()` lets it open with `sslmode=verify-ca`,
`require` or `disable`, or on a Unix socket. Log a warning when you use it.
`OpenStore` always refuses `sslmode=allow`, `sslmode=prefer` and a URL with
no `sslmode`, with `dustpan.ErrStoreTransportFallback`: these modes can fall
back to plain text.

A write through the ports of the handle (`secret.KeyStore`,
`localuser.PasswordStore`, `access.GrantStore`) skips the checks and the
audit entries of the services. Use the API for writes. Do not use these ports
in place of the API.

A third-party store uses the `With...Store` options and the conformance
suites of the ports. The store options of a built-in store apply after all
other options, so they replace a `With...Store` option for the same port.

When you pass a non-nil target to `dustpan.WithBackupTarget`, your namespace
store must implement the restore ports, including `dustpan.RestoreStagingStore`.
Both built-in stores do.
Without a backup target, the server skips the restore service and needs no
restore ports.

When staging a restore, read the expected blob references from
`backup.StageWant.Blobs`. Its `Visit` method gives you one page at a time
in key order. Use each page during the callback only. The summary in
`backup.StageWant.Summary` omits those references. Use `backup.CompareBlobs`
to compare the staged references with the pages. It sorts the staged slice
in place and returns an error if a page fails or the references differ.

## Gate rules and schema 1.1

The fact schemas of `change.propose`, `change.planned` and `change.apply` have
version 1.1. The group `change` has the flag `available`, and the changed paths
are in `context.paths.changed` with the flag `context.paths.available`.
`change.available` and `paths.available` stay `false` and the sets stay empty
until a producer fills them.

An embedder that holds saved gates checks each rule against schema 1.1 before
it upgrades a server. Rewrite each rule that reads a field of a group with a
flag so that the flag guards the read on every branch that evaluates it:

- `context.change.paths.contains("modules/net/main.tf")` becomes
  `context.paths.available && context.paths.changed.contains("modules/net/main.tf")`.
- `context.change.inputKeys.contains("cidr")` becomes
  `!context.change.available || context.change.inputKeys.contains("cidr")` for a
  fail-closed deny or approval gate, or
  `context.change.available && context.change.inputKeys.contains("cidr")` when
  unknown keys pass.
- `!context.change.inputKeys.contains("cidr")` becomes
  `!context.change.available || !context.change.inputKeys.contains("cidr")` for
  a fail-closed deny or approval gate, or
  `context.change.available && !context.change.inputKeys.contains("cidr")` when
  unknown keys do not match.

A rule that uses `context` as a whole value, also in a negation or a
short-circuit branch, fails the check. Name one fact or group directly after
`context` instead.

Check each saved rule with the engine and the schema of its decision point:

```go
schema := gate.Schema{Version: gate.SchemaVersion{
	Subject: string(g.DecisionPoint), Major: 1, Minor: 1,
}}
diags, err := engine.Check(ctx, schema, []gate.Policy{{
	ID: g.PolicyID(), Version: g.Version, Kind: gate.PolicyGate,
	Point: g.DecisionPoint, Condition: g.Condition, Unless: g.Unless,
}})
```

For a gate at a change point, set `Schema.PathSets` to the path sets that the
rule reads. A diagnostic means that the rule fails the new check. Save the
rewritten rule again before the upgrade. The server also checks each stored
gate again against schema 1.1 before it evaluates the gate, and a gate that
fails counts as a gate in error.

## Your own authenticator

`identity.NewStaticToken` and `identity.NewStaticTokens` make the bootstrap
administrator of the installation. Your program then decides who has that
token. `dustpan.WithAuthenticator` also takes your own authenticator. An
administrator that it makes, a principal with `Admin` set, is not the
bootstrap administrator, also when it leaves `Kind` and `Credential` empty:

- It cannot make the one-time code of the first administrator. The route
  answers 403.
- It can end a break-glass account, with either of the two routes, only when
  its `Subject` and `Kind` are those of an enabled principal record. For an
  empty `Kind`, the routes answer 500 with the code
  `principal.break-glass-notice-refused`.

To keep the two rights, put a static token before your authenticator in an
`identity.Chain`.

## Profile provider and rotator adapters

Package `pkg/profile/provider` holds two ports. A `Provider` gets a login,
secrets or outputs for one block of a profile. A `Rotator` makes a new
credential in one slot and retires an old one. `provider.NewRegistry` holds
the adapters of an installation. It refuses two providers with one kind and
one name, and two rotators with one name. The server then does not start.

Each adapter runs its conformance suite in its tests, with a fake of its
remote system:

- `providertest.RunProvider` checks a provider.
- `providertest.RunRotator` checks a rotator. The fake implements
  `providertest.Remote`: it tells the suite if the remote system accepts a
  credential, and how many credentials it made.

A provider whose outputs depend on the inputs of the block implements
`provider.DynamicOutputs`. Its method `Outputs` declares each output of the block
with its path and its secret mark, and calls no network. The result must then have
each declared output, no other value, and exactly the declared marks. If not, the
block fails and the profile gives no value.

`Request.Origin` says for whom the open runs: a job with its attachment, or a
principal. It also has the source units of the block. An adapter that needs it
refuses the zero value with `profile.ErrMissingDependency`. Set `NeedsOrigin` in the
harness of such an adapter.

The rules that `RunRotator` checks:

- `Rotate` writes the slot of the request only. The credentials of the other
  slots stay valid at the remote system.
- A second `Rotate` with the same rotation ID returns the credential of the
  first call and makes no second credential.
- When the spec names server-made outputs, `Rotate` uses the credential of the
  request and makes no other one.
- A `Rotate` that fails returns no rotation and does not change the request
  or the credentials of the remote system.
- `Retire` of a credential that is already gone returns nil.
- An error message holds no secret input and no credential.

`Registry.Rotate` and `Registry.Retire` check each request before the call
and each result after it. They stop a call after 30 seconds and remove each
secret from the error message.

The outbound calls of a provider follow the installation settings
`profileProviderNetworks` and `profileCACertificates`. See
[Configuration](configuration.md).
