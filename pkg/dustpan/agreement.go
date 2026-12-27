package dustpan

import (
	"context"
	"crypto/rand"
	"encoding/base64"
	"errors"
	"fmt"
	"log/slog"
	"strings"
	"time"

	serverapi "opendustpan.org/opendustpan/internal/api/server"
	"opendustpan.org/opendustpan/pkg/audit"
	"opendustpan.org/opendustpan/pkg/identity"
	"opendustpan.org/opendustpan/pkg/installation"
	"opendustpan.org/opendustpan/pkg/localuser"
	"opendustpan.org/opendustpan/pkg/localuser/argon2id"
)

// Names of the settings that a refused start names.
const (
	verifyKeysSettingName = "--audit-verify-keys-file (DUSTPAN_AUDIT_VERIFY_KEYS_FILE)"
	adminListSettingName  = "DUSTPAN_ADMIN_TOKEN or DUSTPAN_ADMIN_TOKEN_FILE"
)

// recordRepair ends the error of a record that a start cannot use. Only a
// change in the database repairs it, and the guide has the statements.
const recordRepair = "the section \"Repair the record\" of the guide \"Run several instances\" " +
	"has the SQL statements for the repair"

// tokenHashingTries is the count of the comparisons of one start. Another start
// can store its salt first, and then this start hashes its tokens again. The
// salt changes at most once, so the second comparison has the stored salt.
const tokenHashingTries = 3

// WithAgreementStore sets the record of the audit signing keys and the
// bootstrap admin tokens of the installation. With it, Start compares the
// signer of WithAuditCheckpoints and the tokens of an authenticator with a
// Verifiers method, such as *identity.StaticTokens, with the record, adds a
// new key and a new token, and fails when they do not agree. The installation
// API lists the record and lets an administrator delete a row. Without it, the
// server compares nothing and mounts none of these routes.
//
// The record is no list of instances: each start reads and writes only the
// record.
func WithAgreementStore(store installation.AgreementStore) Option {
	return func(o *settings) { o.agreementStore = store }
}

// tokenVerifiers is met by an authenticator that keeps a list of bootstrap
// admin tokens. See identity.StaticTokens.
type tokenVerifiers interface {
	Verifiers(derive func(digest string) (string, error)) ([]string, error)
}

// keepBootstrapTokens keeps the list of tokens of the configured authenticator
// for the start, when it has one.
func (o *settings) keepBootstrapTokens() {
	if tokens, ok := o.authenticator.(tokenVerifiers); ok {
		o.bootstrapTokens = tokens
	}
}

// agreementStart is what a start needs to compare its signing key and its
// admin tokens with the record of the installation.
type agreementStart struct {
	// store keeps the record, or is nil for a server that compares nothing.
	store installation.AgreementStore
	// audit takes the entry of a refused start, or is nil.
	audit audit.ServerStore
	// signer signs the audit checkpoints, or is nil when they are off.
	signer *audit.Signer
	// tokens is nil when the authenticator keeps no list of tokens.
	tokens tokenVerifiers
	// compared is what compareAgreement compared, or nil. The last step of the
	// start uses it, so that a start hashes its tokens one time.
	compared  *installation.StartUse
	budgetKiB uint32
}

// newAgreementStart returns the record that a server of cfg compares itself
// with.
func newAgreementStart(cfg *settings) agreementStart {
	server, ok := cfg.namespaceStore.(audit.ServerStore)
	if !ok {
		server = nil
	}

	return agreementStart{
		store: cfg.agreementStore, audit: server, signer: cfg.auditSigner, tokens: cfg.bootstrapTokens,
		compared: nil, budgetKiB: cfg.passwordHashBudgetKiB,
	}
}

// agreementRecord returns the record for the installation API with the ID of the
// key that this server signs with, or nil for a server that compares nothing.
func agreementRecord(cfg *settings) *serverapi.Agreement {
	if cfg.agreementStore == nil {
		return nil
	}

	record := serverapi.Agreement{Store: cfg.agreementStore, SigningKeyID: ""}
	if cfg.auditSigner != nil {
		record.SigningKeyID = cfg.auditSigner.KeyID()
	}

	return &record
}

// compareAgreement compares the signing key and the admin tokens of this process
// with the record of the installation and records nothing. It is the first step
// of a start, so a start that does not agree changes nothing that other
// instances use. Its only write is the denied entry of the refusal. A record
// that cannot be read stops the start.
func (s *Server) compareAgreement(ctx context.Context) error {
	s.agreement.compared = nil

	return s.tryAgreement(ctx, func(use installation.StartUse) error {
		_, err := s.agreement.store.CompareStart(ctx, use)
		if err == nil {
			s.agreement.compared = &use
		}

		return err
	})
}

// checkAgreement compares the signing key and the admin tokens of this process
// with the record of the installation again, and records what is new. One call
// of the store compares both under a lock before it writes, so a refused start
// leaves the record as it was. Only this step decides: another start can change
// the record after compareAgreement. It runs before the server answers a
// request and before it signs a checkpoint. A record that does not agree, or
// that cannot be read, stops the start.
func (s *Server) checkAgreement(ctx context.Context) error {
	return s.tryAgreement(ctx, func(use installation.StartUse) error {
		plan, err := s.agreement.store.RecordStart(ctx, use, s.startEntries())
		if err == nil {
			s.logStartPlan(ctx, plan)
		}

		return err
	})
}

// tryAgreement calls compare with what this start compares with the record. It
// hashes the tokens again when another start stored its salt first. It returns
// the error of the refused start.
func (s *Server) tryAgreement(ctx context.Context, compare func(use installation.StartUse) error) error {
	if s.agreement.store == nil {
		return nil
	}

	// A start that no try accepts is refused.
	err := installation.ErrTokenHashingStale

	for range tokenHashingTries {
		var use installation.StartUse

		if use, err = s.nextStartUse(ctx); err != nil {
			break
		}

		if use.SigningKey == nil && use.Tokens == nil {
			return nil
		}

		if err = compare(use); err == nil {
			return nil
		}

		if !errors.Is(err, installation.ErrTokenHashingStale) {
			break
		}
	}

	return s.refuseAgreement(ctx, err)
}

// nextStartUse returns what compareAgreement compared, one time, and then a new
// one from startUse.
func (s *Server) nextStartUse(ctx context.Context) (installation.StartUse, error) {
	compared := s.agreement.compared
	if compared == nil {
		return s.startUse(ctx)
	}

	s.agreement.compared = nil

	use := *compared
	use.At = s.now()

	return use, nil
}

// startUse returns what this start compares with the record.
func (s *Server) startUse(ctx context.Context) (installation.StartUse, error) {
	use := installation.StartUse{At: s.now(), SigningKey: s.signingKeyUse(), Tokens: nil}

	if s.agreement.tokens == nil {
		return use, nil
	}

	tokens, err := s.tokenUse(ctx)
	if err != nil {
		return use, err
	}

	if len(tokens.Verifiers) > 0 {
		use.Tokens = &tokens
	}

	return use, nil
}

// signingKeyUse returns the public keys of the signer, or nil with signed
// checkpoints off.
func (s *Server) signingKeyUse() *installation.SigningKeyUse {
	signer := s.agreement.signer
	if signer == nil {
		return nil
	}

	use := installation.SigningKeyUse{
		PublicKey: base64.StdEncoding.EncodeToString(signer.PublicKey()), Instance: s.instances.id, Accepts: nil,
	}
	for _, key := range signer.PublicKeys() {
		use.Accepts = append(use.Accepts, base64.StdEncoding.EncodeToString(key))
	}

	return &use
}

// tokenUse returns the verifiers of the admin tokens with their salt and cost.
func (s *Server) tokenUse(ctx context.Context) (installation.TokenUse, error) {
	use := installation.TokenUse{
		Instance: s.instances.id, Verifiers: nil,
		Hashing: installation.TokenHashing{Salt: nil, MemoryKiB: 0, Iterations: 0, Parallelism: 0},
	}

	hashing, err := s.tokenHashing(ctx)
	if err != nil {
		return use, fmt.Errorf("read the salt of the bootstrap admin tokens: %w", err)
	}

	verifiers, err := s.agreement.tokens.Verifiers(s.tokenDeriver(ctx, hashing))
	if err != nil {
		return use, fmt.Errorf("hash the bootstrap admin tokens: %w", err)
	}

	use.Verifiers, use.Hashing = verifiers, hashing

	return use, nil
}

// startEntries returns the audit entries of a start that changes the record.
func (s *Server) startEntries() *installation.StartEntries {
	return &installation.StartEntries{
		SigningKey: agreementEntry(identity.ActionServerManageAudit, "audit-signing-keys", s.instances.id, s.now()),
		Tokens:     agreementEntry(identity.ActionServerManageSettings, "bootstrap-tokens", s.instances.id, s.now()),
	}
}

// logStartPlan logs what a start changed in the record, and each listed token
// that is not the newest one of its position: during a planned change such a
// token is normal, and after it the instance still has the old token.
func (s *Server) logStartPlan(ctx context.Context, plan installation.StartPlan) {
	if plan.SigningKey != nil {
		s.logger.InfoContext(ctx, "audit signing key recorded for the installation",
			slog.String("key_id", plan.SigningKey.ID))
	}

	if !plan.Tokens.Empty() {
		s.logger.InfoContext(ctx, "bootstrap admin tokens recorded for the installation",
			slog.Int("added", len(plan.Tokens.Add)), slog.Int("dropped", len(plan.Tokens.Drop)))
	}

	for _, row := range plan.Tokens.Older {
		s.logger.WarnContext(ctx, "a listed bootstrap admin token is not the newest one of its position: "+
			"after the last instance has the new token, remove the old one",
			slog.Int("position", row.Position), slog.String("record_id", row.ID))
	}
}

// refuseAgreement returns the error of a start that err stopped. It writes the
// denied entry of a record that does not agree or that is damaged. A store that
// fails is no refusal, so it writes none.
func (s *Server) refuseAgreement(ctx context.Context, err error) error {
	entries := s.startEntries()

	if unknown, ok := errors.AsType[*installation.UnknownKeysError](err); ok {
		s.recordRefusedStart(ctx, entries.SigningKey, unknown)

		return unknownKeysError(unknown)
	}

	if moved, ok := errors.AsType[*installation.MovedTokenError](err); ok {
		s.recordRefusedStart(ctx, entries.Tokens, moved)

		return fmt.Errorf("%s: %w, so it would have two subjects: use the recorded order, or delete the record "+
			"with DELETE /api/dustpan/v1/bootstrap-tokens/%s, and start again", adminListSettingName, moved, moved.ID)
	}

	if lost, ok := errors.AsType[*installation.LostHashingError](err); ok {
		s.recordRefusedStart(ctx, entries.Tokens, lost)

		return fmt.Errorf("%s: %w: make sure that each instance has the same tokens in the same order, "+
			"then delete all rows of both tables and start again: %s", adminListSettingName, lost, recordRepair)
	}

	if errors.Is(err, installation.ErrInvalidAgreement) {
		s.recordRefusedStart(ctx, damagedEntry(entries), err)

		return fmt.Errorf("compare this start with the record of the installation: %w: %s", err, recordRepair)
	}

	return fmt.Errorf("compare this start with the record of the installation: %w", err)
}

// damagedEntry returns the entry of a refused start with a damaged record. The
// record is one object for both parts of the start.
func damagedEntry(entries *installation.StartEntries) audit.Entry {
	e := entries.Tokens
	e.Object = "start-record"

	return e
}

// unknownKeysError returns the error of a start that does not know a recorded
// signing key. It ends with the public keys, each in the form of a line of the
// verify keys file, so that the operator can copy it. It asks for a comparison
// first: a person who can write to the database can add a key.
func unknownKeysError(unknown *installation.UnknownKeysError) error {
	shown := unknown.Shown()

	keys := make([]string, 0, len(shown))
	for _, key := range shown {
		keys = append(keys, key.PublicKey)
	}

	more := ""
	if len(shown) < len(unknown.Keys) {
		more = " (the next start shows more keys)"
	}

	return fmt.Errorf("%s: %w: compare each key ID with the line \"audit checkpoints are on\" in the start log of "+
		"the named instance before you trust the key, then add each public key at the end of this text as a line of "+
		"that file, and start again%s: %s", verifyKeysSettingName, unknown, more, strings.Join(keys, " "))
}

// tokenDeriver returns the function that makes the verifier of one token from
// the SHA-256 of the token: a memory-hard hash with the salt of the
// installation. The server cannot know that a token is random, so the record
// never holds a hash that a reader of the database can test guesses with fast.
func (s *Server) tokenDeriver(
	ctx context.Context, hashing installation.TokenHashing,
) func(digest string) (string, error) {
	return func(digest string) (string, error) {
		budget, err := argon2id.NewBudget(s.agreement.budgetKiB)
		if err != nil {
			return "", err
		}

		hasher, err := argon2id.New(budget)
		if err != nil {
			return "", err
		}

		params := localuser.HashParams{
			Algorithm: localuser.AlgorithmArgon2id, MemoryKiB: hashing.MemoryKiB, Iterations: hashing.Iterations,
			Parallelism: hashing.Parallelism, SaltBytes: saltBytes(hashing.Salt), KeyBytes: localuser.DefaultKeyBytes,
		}

		verifier, err := hasher.HashWithSalt(ctx, digest, hashing.Salt, params)
		if errors.Is(err, localuser.ErrInvalid) {
			// The default cost is valid, so this one comes from the table.
			return "", fmt.Errorf("%w: the row 1 of the table bootstrap_token_hashing is damaged: %w",
				installation.ErrInvalidAgreement, err)
		}

		return string(verifier), err
	}
}

// saltBytes returns the length of a salt. It returns 0 for a salt over the
// limit, which the hasher refuses.
func saltBytes(salt []byte) uint32 {
	n := len(salt)
	if n > installation.MaxTokenSaltBytes {
		return 0
	}

	return uint32(n)
}

// tokenHashing returns the stored salt and cost of the installation, or a new
// random salt with the default cost when the installation has none. The store
// writes the new salt only together with the first tokens.
func (s *Server) tokenHashing(ctx context.Context) (installation.TokenHashing, error) {
	stored, err := s.agreement.store.GetTokenHashing(ctx)
	if !errors.Is(err, installation.ErrNoTokenHashing) {
		return stored, err
	}

	defaults := localuser.DefaultHashParams()

	salt := make([]byte, defaults.SaltBytes)
	// crypto/rand.Read never returns an error: it panics when the system
	// source fails.
	_, _ = rand.Read(salt)

	return installation.TokenHashing{
		Salt: salt, MemoryKiB: defaults.MemoryKiB, Iterations: defaults.Iterations, Parallelism: defaults.Parallelism,
	}, nil
}

// recordRefusedStart writes the entry of a start that the server refused, as
// far as it can. The refusal never depends on it: a missing audit store or a
// failed append does not turn it into a start, and the log has a warning.
func (s *Server) recordRefusedStart(ctx context.Context, entry audit.Entry, reason error) {
	if s.agreement.audit == nil {
		s.logger.WarnContext(ctx, "the refused start has no audit entry: the server has no audit store",
			slog.String("reason", reason.Error()))

		return
	}

	entry.Outcome = audit.OutcomeDenied
	entry.Reason = "the start was refused: " + reason.Error()

	if len(entry.Reason) > audit.MaxReasonLen {
		entry.Reason = entry.Reason[:audit.MaxReasonLen]
	}

	if _, err := s.agreement.audit.AppendServer(ctx, entry); err != nil {
		s.logger.WarnContext(ctx, "record the refused start", slog.String("error", err.Error()))
	}
}

// agreementEntry returns the audit entry of a start that changes the record
// object. The subject is the instance: no principal acts at a start.
func agreementEntry(action identity.Action, object, instanceID string, at time.Time) audit.Entry {
	return audit.Entry{
		At:            at.UTC(),
		Namespace:     audit.ServerScope,
		Subject:       instanceID,
		IDPSubject:    "",
		TokenID:       "",
		Action:        string(action),
		Object:        object,
		ObjectID:      "",
		Version:       "",
		ValuePath:     "",
		ValueCount:    nil,
		Changes:       nil,
		SourceIP:      "",
		UserAgent:     "",
		Channel:       audit.ChannelStartup,
		Kind:          audit.KindSecurity,
		Outcome:       audit.OutcomeSuccess,
		RequestID:     "",
		PrevHash:      "",
		Hash:          "",
		Sequence:      0,
		FenceVersion:  0,
		Reason:        "",
		PrincipalKind: "",
		JobID:         "",
		Origin:        nil,
	}
}
