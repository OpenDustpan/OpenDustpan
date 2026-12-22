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
	"opendustpan.org/opendustpan/pkg/maintenance"
	"opendustpan.org/opendustpan/pkg/secret"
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
	if err := a.CreateAgentHMACKey(ctx, []byte("valid"), time.Time{}); !errors.Is(err, agent.ErrHMACKey) {
		t.Fatal("accepted zero time")
	}
	if err := a.CreateAgentHMACKey(ctx, nil, keyTime()); !errors.Is(err, agent.ErrHMACKey) {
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
	broken := keySecrets(t, failedWrappingRead{InstallationKeyStore: a})
	err = agentsvc.EnsureHMACKey(ctx, a, broken, keyTime())
	if err == nil || !errors.Is(err, agent.ErrHMACKey) ||
		err.Error() != agent.ErrHMACKey.Error() {
		t.Fatal("wrapping key read error ignored or disclosed")
	}
	CheckKeyRestart(t, b, sealed)
	keyState(t, a, maintenance.StateNormal)
	checkKeyHidden(t, items(s))
	return sealed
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
	if err := agentsvc.EnsureHMACKey(ctx, f, s, keyTime()); !errors.Is(err, agent.ErrHMACKey) || f.writes != 0 {
		t.Fatal("read error disclosed or retried as insert")
	}
	exec("ALTER TABLE agent_hmac_key RENAME TO inaccessible_key")
	if err := agentsvc.EnsureHMACKey(ctx, st, s, keyTime()); !errors.Is(err, agent.ErrHMACKey) {
		t.Fatal("failed read did not stop startup")
	}
	if _, err := st.GetInstallationKey(ctx, agent.HMACKeyID); !errors.Is(err, secret.ErrKeyNotFound) {
		t.Fatal("failed read created a wrapping key")
	}
	exec("ALTER TABLE inaccessible_key RENAME TO agent_hmac_key")
	exec("ALTER TABLE audit_entries RENAME TO inaccessible_audit")
	if err := st.CreateAgentHMACKey(ctx, []byte("synthetic"), keyTime()); !errors.Is(err, agent.ErrHMACKey) {
		t.Fatal("audit failure")
	}
	if _, err := st.ReadAgentHMACKey(ctx); !errors.Is(err, agent.ErrHMACKeyMissing) {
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
	if err = agentsvc.EnsureHMACKey(ctx, st, s, keyTime()); !errors.Is(err, agent.ErrHMACKey) {
		t.Fatal("accepted short key")
	}
	got, err := st.ReadAgentHMACKey(ctx)
	if err != nil || !bytes.Equal(got, sealed) {
		t.Fatal("replaced short key")
	}
	checkKeyAudit(t, st, 1)
	checkInvalidRows(t, st, exec)
}

var errReadCanary = errors.New("synthetic read canary")

type failedWrappingRead struct {
	secret.InstallationKeyStore
}

func (failedWrappingRead) GetInstallationKey(context.Context, string) (secret.WrappedKey, error) {
	return secret.WrappedKey{}, errReadCanary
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
		if got, err := st.ReadAgentHMACKey(t.Context()); !errors.Is(err, agent.ErrHMACKey) || got != nil {
			t.Fatal("invalid row accepted")
		}
	}
	exec("UPDATE agent_hmac_key SET ref = 'other'")
	check()
	exec("UPDATE agent_hmac_key SET ref = 'agent-hmac-key', ciphertext = ''")
	check()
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
		if err == nil || !errors.Is(err, agent.ErrHMACKey) || err.Error() != agent.ErrHMACKey.Error() {
			t.Fatal("accepted or disclosed an uncertain state")
		}
	}
	keyState(t, st, maintenance.StateMaintenance)
	if err := agentsvc.EnsureHMACKey(ctx, st, secrets, keyTime()); !errors.Is(err, agent.ErrHMACKeyDeferred) {
		t.Fatal("expected deferred creation")
	}
	if err := st.CreateAgentHMACKey(ctx, []byte("synthetic"), keyTime()); !errors.Is(err, agent.ErrHMACKey) {
		t.Fatal("store accepted a write in maintenance mode")
	}
	if _, err := st.GetInstallationKey(ctx, agent.HMACKeyID); !errors.Is(err, secret.ErrKeyNotFound) {
		t.Fatal("created a wrapping key")
	}
	if _, err := st.ReadAgentHMACKey(ctx); !errors.Is(err, agent.ErrHMACKeyMissing) {
		t.Fatal("created an agent key")
	}
	checkKeyAudit(t, st, 0)
	keyState(t, st, maintenance.StateNormal)
}
