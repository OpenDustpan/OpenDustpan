package agenttest

import (
	"bytes"
	"context"
	"errors"
	"testing"
	"time"

	"opendustpan.org/opendustpan/internal/agent"
	"opendustpan.org/opendustpan/internal/agentsvc"
	"opendustpan.org/opendustpan/pkg/audit"
	"opendustpan.org/opendustpan/pkg/backup"
	"opendustpan.org/opendustpan/pkg/maintenance"
	"opendustpan.org/opendustpan/pkg/notify"
	"opendustpan.org/opendustpan/pkg/secret"
	"opendustpan.org/opendustpan/pkg/session"
)

// KeyStore combines the ports for installation key tests.
type KeyStore interface {
	agent.HMACKeyStore
	SetState(ctx context.Context, state maintenance.State) error

	secret.InstallationKeyStore
	audit.Store
}

func keyTime() time.Time { return time.Unix(4070908800, 0).UTC() }

func keySecrets(t *testing.T, st secret.InstallationKeyStore) *secret.InstallationSecrets {
	t.Helper()
	w, err := secret.NewBuiltinWrapper(bytes.Repeat([]byte{7}, 32))
	if err != nil {
		t.Fatal("wrapper")
	}
	s, err := secret.NewInstallationSecrets(secret.InstallationConfig{Keys: st, Wrapper: w, Now: keyTime})
	if err != nil {
		t.Fatal("installation secrets")
	}
	return s
}

// HMACKeySuite starts two instances on one installation.
func HMACKeySuite(t *testing.T, a, b KeyStore, items func(agent.SecretSealer) agent.SecretItems) []byte {
	t.Helper()
	ctx := t.Context()
	s := keySecrets(t, a)
	if _, err := a.ReadAgentHMACKey(ctx); !errors.Is(err, agent.ErrHMACKeyMissing) {
		t.Fatal("expected an empty store")
	}
	if err := a.CreateAgentHMACKey(ctx, []byte("valid"), time.Time{}); !errors.Is(err, agent.ErrHMACKeyInvalid) {
		t.Fatal("accepted zero time")
	}
	if err := a.CreateAgentHMACKey(ctx, nil, keyTime()); !errors.Is(err, agent.ErrHMACKeyInvalid) {
		t.Fatal("accepted empty ciphertext")
	}
	checkDeferredKey(t, a, s)
	startInstances(t, a, b)
	sealed, err := a.ReadAgentHMACKey(ctx)
	if err != nil {
		t.Fatal(err)
	}
	plain, err := s.Open(ctx, agent.HMACKeyID, sealed)
	defer clear(plain)
	if err != nil || len(plain) != 32 || bytes.Contains(sealed, plain) {
		t.Fatal("invalid sealed key")
	}
	// Exercise the conflict even when the second instance read the winner.
	if err = b.CreateAgentHMACKey(ctx, []byte("discard"), keyTime()); err != nil {
		t.Fatal(err)
	}
	keyState(t, a, maintenance.StateMaintenance)
	CheckKeyRestart(t, b, sealed)
	broken := keySecrets(t, lostWrappingKey{InstallationKeyStore: a})
	// Maintenance mode defers an unusable key, so that recovery stays available.
	err = agentsvc.EnsureHMACKey(ctx, a, broken, keyTime())
	wantKeyError(t, err, agent.ErrHMACKeyDeferred.Error()+": "+agent.ErrHMACKeyOpen.Error())
	if !errors.Is(err, agent.ErrHMACKeyDeferred) || !errors.Is(err, agent.ErrHMACKeyOpen) {
		t.Fatal("maintenance mode did not defer an unusable key")
	}
	CheckKeyRestart(t, b, sealed)
	keyState(t, a, maintenance.StateNormal)
	wantKeyError(t, agentsvc.EnsureHMACKey(ctx, a, broken, keyTime()), agent.ErrHMACKeyOpen.Error())
	// A failed read of the installation key is no mismatch of the keys.
	unread := keySecrets(t, failedWrappingRead{InstallationKeyStore: a})
	wantKeyError(t, agentsvc.EnsureHMACKey(ctx, a, unread, keyTime()), agent.ErrHMACKeyRead.Error())
	checkKeyHidden(t, items(s))
	return sealed
}

// wantKeyError compares the whole text, so an error of the database or of the
// key wrapper in it fails the test.
func wantKeyError(t *testing.T, err error, want string) {
	t.Helper()
	if err == nil || err.Error() != want {
		t.Fatalf("error = %v, want %q", err, want)
	}
}

func checkKeyHidden(t *testing.T, items agent.SecretItems) {
	t.Helper()
	ctx := t.Context()
	list, err := items.List(ctx)
	if err != nil || len(list) != 0 {
		t.Fatal("installation key visible in secret items")
	}
	if _, err = items.Get(ctx, agent.SecretRef(agent.HMACKeyID)); !errors.Is(err, agent.ErrSecretNotFound) {
		t.Fatal("installation key lookup")
	}
}

func startInstances(t *testing.T, a, b KeyStore) {
	t.Helper()
	ctx := t.Context()
	results := make(chan error, 2)
	for _, st := range []KeyStore{a, b} {
		sealer := keySecrets(t, st)
		go func() { results <- agentsvc.EnsureHMACKey(ctx, st, sealer, keyTime()) }()
	}
	for range 2 {
		if err := <-results; err != nil {
			t.Error(err)
		}
	}
}

// CheckKeyRestart verifies the stored key and its creation record.
func CheckKeyRestart(t *testing.T, st KeyStore, want []byte) {
	t.Helper()
	ctx := t.Context()
	if err := agentsvc.EnsureHMACKey(ctx, st, keySecrets(t, st), keyTime()); err != nil {
		t.Fatal(err)
	}
	got, err := st.ReadAgentHMACKey(ctx)
	if err != nil || !bytes.Equal(got, want) {
		t.Fatal("key changed")
	}
	checkKeyAudit(t, st, 1)
}

func checkKeyAudit(t *testing.T, st KeyStore, want int) {
	t.Helper()
	log, err := st.List(t.Context(), audit.ServerScope, audit.Page{Size: audit.MaxPageSize, Before: 0})
	count := 0
	for i := range log.Entries {
		entry := &log.Entries[i]
		if entry.Action == "agent:hmac-key:create" {
			checkCreationEntry(t, entry)
			count++
		}
	}
	if err != nil || count != want {
		t.Fatalf("cannot confirm %d creation entries", want)
	}
}

func checkCreationEntry(t *testing.T, e *audit.Entry) {
	t.Helper()
	if e.Subject != "@server" || e.Namespace != audit.ServerScope ||
		e.Outcome != audit.OutcomeSuccess || e.Channel != audit.ChannelStartup || e.Kind != audit.KindChange ||
		e.Object != agent.HMACKeyID ||
		!e.At.Equal(keyTime()) {
		t.Fatal("wrong creation entry")
	}
}

// HMACKeyFailures checks the store after a failed audit and a failed read.
func HMACKeyFailures(t *testing.T, st KeyStore, exec func(string)) {
	t.Helper()
	ctx := t.Context()
	s := keySecrets(t, st)
	f := &failedRead{HMACKeyStore: st, writes: 0}
	wantKeyError(t, agentsvc.EnsureHMACKey(ctx, f, s, keyTime()), agent.ErrHMACKeyRead.Error())
	if f.writes != 0 {
		t.Fatal("read error retried as insert")
	}
	checkFailedCreate(t, st)
	checkUnconfirmedMaintenance(t, st)
	exec("ALTER TABLE agent_hmac_key RENAME TO inaccessible_key")
	_, err := st.ReadAgentHMACKey(ctx)
	wantKeyError(t, err, agent.ErrHMACKeyRead.Error())
	wantKeyError(t, agentsvc.EnsureHMACKey(ctx, st, s, keyTime()), agent.ErrHMACKeyRead.Error())
	if _, err = st.GetInstallationKey(ctx, agent.HMACKeyID); !errors.Is(err, secret.ErrKeyNotFound) {
		t.Fatal("failed read created a wrapping key")
	}
	exec("ALTER TABLE inaccessible_key RENAME TO agent_hmac_key")
	exec("ALTER TABLE audit_entries RENAME TO inaccessible_audit")
	err = st.CreateAgentHMACKey(ctx, []byte("synthetic"), keyTime())
	wantKeyError(t, err, agent.ErrHMACKeyCreate.Error())
	if _, err = st.ReadAgentHMACKey(ctx); !errors.Is(err, agent.ErrHMACKeyMissing) {
		t.Fatal("unaudited insert")
	}
	exec("ALTER TABLE inaccessible_audit RENAME TO audit_entries")
	sealed, err := s.Seal(ctx, agent.HMACKeyID, []byte("short"))
	if err != nil {
		t.Fatal("seal short key")
	}
	if err = st.CreateAgentHMACKey(ctx, sealed, keyTime()); err != nil {
		t.Fatal(err)
	}
	wantKeyError(t, agentsvc.EnsureHMACKey(ctx, st, s, keyTime()), agent.ErrHMACKeyInvalid.Error())
	got, err := st.ReadAgentHMACKey(ctx)
	if err != nil || !bytes.Equal(got, sealed) {
		t.Fatal("replaced short key")
	}
	checkKeyAudit(t, st, 1)
	checkInvalidRows(t, st, exec)
}

var errReadCanary = errors.New("synthetic read canary")

// checkFailedCreate covers a write that fails or stores nothing, and
// maintenance mode that starts after the first read of the state.
func checkFailedCreate(t *testing.T, st KeyStore) {
	t.Helper()
	ctx := t.Context()
	memory := keySecrets(t, noWrappingKeys{InstallationKeyStore: st})
	for _, tc := range []struct {
		name  string
		store *failedCreate
		want  string
		calls int
	}{
		{"error", newFailedCreate(st, errReadCanary, false), agent.ErrHMACKeyCreate.Error(), 1},
		{"nothing stored", newFailedCreate(st, nil, false), agent.ErrHMACKeyCreate.Error(), 1},
		{
			"late maintenance",
			newFailedCreate(st, errReadCanary, true),
			agent.ErrHMACKeyDeferred.Error() + ": " + agent.ErrHMACKeyCreate.Error(), 1,
		},
	} {
		wantKeyError(t, agentsvc.EnsureHMACKey(ctx, tc.store, memory, keyTime()), tc.want)
		if tc.store.writes != tc.calls {
			t.Fatalf("%s: %d writes, want %d", tc.name, tc.store.writes, tc.calls)
		}
	}
	broken := keySecrets(t, failedWrappingRead{InstallationKeyStore: st})
	seal := newFailedCreate(st, nil, false)
	wantKeyError(t, agentsvc.EnsureHMACKey(ctx, seal, broken, keyTime()), agent.ErrHMACKeyCreate.Error())
	if seal.writes != 0 {
		t.Fatal("stored a key after a failed seal")
	}
}

// checkUnconfirmedMaintenance checks that a key that cannot be read stops the
// start unless the store confirms maintenance mode.
func checkUnconfirmedMaintenance(t *testing.T, st KeyStore) {
	t.Helper()
	read := agent.ErrHMACKeyRead.Error()
	for _, tc := range []struct {
		err   error
		state maintenance.State
		want  string
	}{
		{nil, maintenance.StateMaintenance, agent.ErrHMACKeyDeferred.Error() + ": " + read},
		{nil, maintenance.StateNormal, read},
		{nil, "synthetic", read},
		{errReadCanary, maintenance.StateMaintenance, read},
	} {
		f := &unreadableKey{HMACKeyStore: st, err: tc.err, state: tc.state}
		wantKeyError(t, agentsvc.CheckHMACKey(t.Context(), f, keySecrets(t, st)), tc.want)
	}
}

// unreadableKey fails the read of the key and gives a fixed answer for the
// state.
type unreadableKey struct {
	agent.HMACKeyStore

	err   error
	state maintenance.State
}

func (u *unreadableKey) ReadAgentHMACKey(context.Context) ([]byte, error) {
	return nil, errReadCanary
}

func (u *unreadableKey) GetState(context.Context) (maintenance.State, error) {
	return u.state, u.err
}

// failedCreate stores nothing. With late set, maintenance mode starts after the
// first read of the state.
type failedCreate struct {
	agent.HMACKeyStore

	err    error
	writes int
	reads  int
	late   bool
}

func newFailedCreate(st KeyStore, err error, late bool) *failedCreate {
	return &failedCreate{HMACKeyStore: st, err: err, writes: 0, reads: 0, late: late}
}

func (f *failedCreate) GetState(context.Context) (maintenance.State, error) {
	f.reads++
	if f.late && f.reads > 1 {
		return maintenance.StateMaintenance, nil
	}
	return maintenance.StateNormal, nil
}

func (f *failedCreate) CreateAgentHMACKey(context.Context, []byte, time.Time) error {
	f.writes++
	return f.err
}

// noWrappingKeys accepts a new wrapping key and does not store it.
type noWrappingKeys struct {
	secret.InstallationKeyStore
}

func (noWrappingKeys) CreateInstallationKey(_ context.Context, k secret.WrappedKey) (secret.WrappedKey, error) {
	return k, nil
}

type failedWrappingRead struct {
	secret.InstallationKeyStore
}

func (failedWrappingRead) GetInstallationKey(context.Context, string) (secret.WrappedKey, error) {
	return secret.WrappedKey{}, errReadCanary
}

// lostWrappingKey is a store whose installation key is not there any more.
type lostWrappingKey struct {
	secret.InstallationKeyStore
}

func (lostWrappingKey) GetInstallationKey(context.Context, string) (secret.WrappedKey, error) {
	return secret.WrappedKey{}, secret.ErrKeyNotFound
}

type failedRead struct {
	agent.HMACKeyStore

	writes int
}

func (*failedRead) ReadAgentHMACKey(context.Context) ([]byte, error) {
	return nil, errReadCanary
}

func (f *failedRead) CreateAgentHMACKey(context.Context, []byte, time.Time) error {
	f.writes++
	return nil
}

func checkInvalidRows(t *testing.T, st KeyStore, exec func(string)) {
	t.Helper()
	exec("ALTER TABLE agent_hmac_key RENAME TO valid_key")
	exec("CREATE TABLE agent_hmac_key AS SELECT ref, ciphertext FROM valid_key")
	check := func() {
		t.Helper()
		got, err := st.ReadAgentHMACKey(t.Context())
		wantKeyError(t, err, agent.ErrHMACKeyInvalid.Error())
		err = agentsvc.CheckHMACKey(t.Context(), st, keySecrets(t, st))
		wantKeyError(t, err, agent.ErrHMACKeyInvalid.Error())
		if got != nil {
			t.Fatal("invalid row returned")
		}
	}
	exec("UPDATE agent_hmac_key SET ref = 'other'")
	check()
	exec("UPDATE agent_hmac_key SET ref = 'agent-hmac-key', ciphertext = ''")
	check()
	// The store returns a value of a wrong length, and the service refuses it.
	exec("UPDATE agent_hmac_key SET ciphertext = (SELECT ciphertext || ciphertext FROM valid_key)")
	err := agentsvc.CheckHMACKey(t.Context(), st, keySecrets(t, st))
	wantKeyError(t, err, agent.ErrHMACKeyInvalid.Error())
	exec("DELETE FROM agent_hmac_key")
	exec(
		"INSERT INTO agent_hmac_key SELECT ref, ciphertext FROM valid_key UNION ALL SELECT ref, ciphertext FROM valid_key",
	)
	check()
}

func keyState(t *testing.T, st KeyStore, state maintenance.State) {
	t.Helper()
	if err := st.SetState(t.Context(), state); err != nil {
		t.Fatal(err)
	}
}

type uncertainState struct {
	agent.HMACKeyStore

	state maintenance.State
	err   error
}

func (s uncertainState) GetState(context.Context) (maintenance.State, error) { return s.state, s.err }

func checkDeferredKey(t *testing.T, st KeyStore, secrets *secret.InstallationSecrets) {
	t.Helper()
	ctx := t.Context()
	for _, bad := range []uncertainState{
		{HMACKeyStore: st, state: maintenance.StateMaintenance, err: errReadCanary},
		{HMACKeyStore: st, state: "unknown", err: nil},
	} {
		err := agentsvc.EnsureHMACKey(ctx, bad, secrets, keyTime())
		wantKeyError(t, err, agent.ErrHMACKeyState.Error())
	}
	keyState(t, st, maintenance.StateMaintenance)
	if err := agentsvc.EnsureHMACKey(ctx, st, secrets, keyTime()); !errors.Is(err, agent.ErrHMACKeyDeferred) {
		t.Fatal("expected deferred creation")
	}
	err := st.CreateAgentHMACKey(ctx, []byte("synthetic"), keyTime())
	wantKeyError(t, err, agent.ErrHMACKeyCreate.Error())
	if _, err := st.GetInstallationKey(ctx, agent.HMACKeyID); !errors.Is(err, secret.ErrKeyNotFound) {
		t.Fatal("created a wrapping key")
	}
	if _, err := st.ReadAgentHMACKey(ctx); !errors.Is(err, agent.ErrHMACKeyMissing) {
		t.Fatal("created an agent key")
	}
	checkKeyAudit(t, st, 0)
	keyState(t, st, maintenance.StateNormal)
}

// KeyRestoreStore adds the portable restore to KeyStore.
type KeyRestoreStore interface {
	KeyStore

	StagePortable(
		ctx context.Context, open backup.PortableOpener, want backup.StageWant, files []backup.PortableFile,
		stage backup.StageOptions,
	) (backup.Summary, error)
	ApplyStaging(ctx context.Context) error
	ApplyStagingKeepingAccess(ctx context.Context) (backup.KeepAccessResult, error)
}

// KeyRestore restores the backup of one installation into another one that has
// its own key, with and without the access tables. stage stages the backup of
// src in dst. The key that the restore leaves must open at the next start.
func KeyRestore(t *testing.T, open func() KeyRestoreStore, stage func(src, dst KeyRestoreStore)) {
	t.Helper()
	for _, keep := range []bool{false, true} {
		src, dst := open(), open()
		want, own := newRestoreKey(t, src), newRestoreKey(t, dst)
		restored, live := sealScopes(t, src), sealScopes(t, dst)
		stage(src, dst)
		if keep {
			want = own
		}
		apply := dst.ApplyStaging
		if keep {
			apply = func(ctx context.Context) error {
				_, err := dst.ApplyStagingKeepingAccess(ctx)
				return err
			}
		}
		if err := apply(t.Context()); err != nil {
			t.Fatalf("apply with keep=%t: %v", keep, err)
		}
		if err := agentsvc.CheckHMACKey(t.Context(), dst, keySecrets(t, dst)); err != nil {
			t.Fatalf("next start with keep=%t: %v", keep, err)
		}
		got, err := dst.ReadAgentHMACKey(t.Context())
		if err != nil || !bytes.Equal(got, want) {
			t.Fatalf("keep=%t left another key: %v", keep, err)
		}
		checkScopes(t, dst, scopeSides{restored: restored, live: live, kept: keep})
	}
}

// sealScopes seals one value under an installation key of each kind of scope.
func sealScopes(t *testing.T, st KeyRestoreStore) scopeValues {
	t.Helper()
	out := scopeValues{}
	for _, scope := range []string{
		agent.SecretItemsScope, notify.SinkIDPrefix + "one", notify.SinkIDPrefix,
		session.SecretScope("corp"), "x" + notify.SinkIDPrefix, agent.SecretItemsScope + "-other", "SNK-one",
	} {
		sealed, err := keySecrets(t, st).Seal(t.Context(), scope, []byte("synthetic"))
		if err != nil {
			t.Fatalf("seal under %q: %v", scope, err)
		}
		out[scope] = sealed
	}
	return out
}

// scopeValues holds a sealed value for each scope of an installation key.
type scopeValues map[string][]byte

// scopeSides holds the values of the backup and of the live server, and
// whether the restore kept the access tables.
type scopeSides struct {
	restored, live scopeValues
	kept           bool
}

// checkScopes proves which values open after a restore. Only the values of one
// side open for each scope.
func checkScopes(t *testing.T, dst KeyRestoreStore, sides scopeSides) {
	t.Helper()
	for scope := range sides.restored {
		fromBackup := !sides.kept || backup.IsRestoredKeyScope(scope)
		if got := opens(t, dst, scope, sides.restored[scope]); got != fromBackup {
			t.Fatalf(
				"keep=%t: the value of the backup under %q opens = %t, want %t",
				sides.kept,
				scope,
				got,
				fromBackup,
			)
		}
		if got := opens(t, dst, scope, sides.live[scope]); got == fromBackup {
			t.Fatalf("keep=%t: the live value under %q opens = %t, want %t", sides.kept, scope, got, !fromBackup)
		}
	}
}

func opens(t *testing.T, st KeyRestoreStore, scope string, sealed []byte) bool {
	t.Helper()
	plain, err := keySecrets(t, st).Open(t.Context(), scope, sealed)
	return err == nil && string(plain) == "synthetic"
}

func newRestoreKey(t *testing.T, st KeyRestoreStore) []byte {
	t.Helper()
	if err := agentsvc.EnsureHMACKey(t.Context(), st, keySecrets(t, st), keyTime()); err != nil {
		t.Fatal(err)
	}
	sealed, err := st.ReadAgentHMACKey(t.Context())
	if err != nil || len(sealed) != agent.SealedHMACKeySize {
		t.Fatalf("read the key: %d bytes, %v", len(sealed), err)
	}
	return sealed
}
