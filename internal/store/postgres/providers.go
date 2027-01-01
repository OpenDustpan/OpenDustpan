package postgres

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"

	"opendustpan.org/opendustpan/internal/dirrebind"
	"opendustpan.org/opendustpan/internal/signinpath"
	"opendustpan.org/opendustpan/internal/store/codec"
	"opendustpan.org/opendustpan/internal/store/postgres/internal/db"
	"opendustpan.org/opendustpan/pkg/access"
	"opendustpan.org/opendustpan/pkg/audit"
	"opendustpan.org/opendustpan/pkg/identity"
	"opendustpan.org/opendustpan/pkg/maintenance"
	"opendustpan.org/opendustpan/pkg/notify"
	"opendustpan.org/opendustpan/pkg/principal"
	"opendustpan.org/opendustpan/pkg/secret"
	"opendustpan.org/opendustpan/pkg/session"
	"opendustpan.org/opendustpan/pkg/setting"
)

var (
	_ secret.InstallationKeyStore = (*Store)(nil)
	_ session.ProviderConfigStore = (*Store)(nil)
)

// CreateInstallationKey implements secret.InstallationKeyStore. It stores
// k unless a key for its scope exists, and returns the stored key either
// way.
func (s *Store) CreateInstallationKey(ctx context.Context, k secret.WrappedKey) (secret.WrappedKey, error) {
	if k.Scope.Namespace != "" {
		return secret.WrappedKey{}, fmt.Errorf("%w: installation key with the namespace %q",
			secret.ErrInvalidScope, k.Scope.Namespace)
	}

	var stored secret.WrappedKey

	err := s.inTx(ctx, func(q *db.Queries) error {
		_, err := q.CreateInstallationSecretKey(ctx, db.CreateInstallationSecretKeyParams{
			ScopeID:     k.Scope.ID,
			WrapperID:   k.WrapperID,
			Ciphertext:  k.Ciphertext,
			CreatedAtMs: codec.Millis(k.CreatedAt),
		})
		if err != nil {
			return fmt.Errorf("insert installation key: %w", err)
		}

		row, getErr := q.GetInstallationSecretKey(ctx, k.Scope.ID)
		if getErr != nil {
			return fmt.Errorf("select stored installation key: %w", getErr)
		}

		stored = installationKeyOf(row)

		return nil
	})
	if err != nil {
		return secret.WrappedKey{}, err
	}

	return stored, nil
}

// GetInstallationKey implements secret.InstallationKeyStore.
func (s *Store) GetInstallationKey(ctx context.Context, id string) (secret.WrappedKey, error) {
	row, err := s.queries.GetInstallationSecretKey(ctx, id)
	if errors.Is(err, pgx.ErrNoRows) {
		return secret.WrappedKey{}, secret.ErrKeyNotFound
	}

	if err != nil {
		return secret.WrappedKey{}, fmt.Errorf("select installation key: %w", err)
	}

	return installationKeyOf(row), nil
}

// ListInstallationWrapperIDs implements secret.InstallationKeyStore.
func (s *Store) ListInstallationWrapperIDs(ctx context.Context) ([]string, error) {
	ids, err := s.queries.ListInstallationWrapperIDs(ctx)
	if err != nil {
		return nil, fmt.Errorf("select installation wrapper IDs: %w", err)
	}

	if ids == nil {
		return []string{}, nil
	}

	return ids, nil
}

// installationKeyOf maps a stored installation key to the wrapped key.
func installationKeyOf(row db.InstallationSecretKey) secret.WrappedKey {
	return secret.WrappedKey{
		CreatedAt:  codec.FromMillis(row.CreatedAtMs),
		Scope:      secret.Scope{Namespace: "", ID: row.ScopeID},
		WrapperID:  row.WrapperID,
		Ciphertext: row.Ciphertext,
	}
}

// txBinder is the session.ProviderStore of one transaction, so a provider and
// the binding of its ID commit together.
type txBinder struct{ q *db.Queries }

// BindProvider implements session.ProviderStore.
func (b txBinder) BindProvider(ctx context.Context, id, issuer string, at time.Time) (string, error) {
	// The first binding of a stored provider must not take people whose
	// provider record was lost. Count them in the transaction of the write.
	if err := insertBinding(ctx, b.q, id, issuer, at); err != nil {
		return "", err
	}

	recorded, err := b.q.GetOIDCProviderIssuer(ctx, id)
	if err != nil {
		return "", fmt.Errorf("select sign-in provider: %w", err)
	}

	return recorded, nil
}

// bindProvider binds the ID of p to what identifies its people, in the
// transaction of q. It returns session.ErrIssuerChanged when the ID has another
// binding.
func bindProvider(ctx context.Context, q *db.Queries, p *session.ProviderConfig) error {
	return session.BindProviders(ctx, txBinder{q: q}, []session.Provider{p.Binding()}, p.UpdatedAt)
}

// CreateProviderConfig implements session.ProviderConfigStore.
func (s *Store) CreateProviderConfig(
	ctx context.Context, p session.ProviderConfig, e audit.Entry, reach providerCheck,
) error {
	// An enabled provider turns the password sign-in of the local users off.
	return s.inGuardedServerAuditTx(ctx, func(tx serverAuditTx) error {
		return createProviderConfig(ctx, tx, p, e, reach)
	})
}

// createProviderConfig stores the provider p, in the transaction of tx.
func createProviderConfig(
	ctx context.Context, tx serverAuditTx, p session.ProviderConfig, e audit.Entry, reach providerCheck,
) error {
	row, rowErr := providerRowOf(p)
	if rowErr != nil {
		return rowErr
	}

	if err := validServerEntry(e); err != nil {
		return err
	}

	if err := recordFree(ctx, tx.q, p.ID, row.DirectoryURL); err != nil {
		return err
	}

	if err := bindProvider(ctx, tx.q, &p); err != nil {
		return err
	}

	// An ID can have people with no stored provider: an administrator made
	// them, or the provider was one of the configuration.
	if err := runProviderReach(ctx, tx.q, p.ID, reach); err != nil {
		return err
	}

	n, insertErr := tx.q.CreateSignInProvider(ctx, createProviderConfigParams(row))
	if insertErr != nil {
		return fmt.Errorf("insert sign-in provider: %w", insertErr)
	}

	if n == 0 {
		return existingProvider(ctx, tx.q, p.ID, row.DirectoryURL)
	}

	if err := appendProviderEntry(ctx, tx, e); err != nil {
		return err
	}

	mode, modeErr := providerMode(ctx, tx.q, p.ID)
	if modeErr != nil {
		return modeErr
	}

	return alertProviderChange(ctx, tx.q, dirrebind.Change{Mode: mode, Kind: dirrebind.ChangeCreated, ID: p.ID}, e)
}

// createProviderConfigParams returns the parameters of the insert of row.
func createProviderConfigParams(row codec.ProviderConfigRow) db.CreateSignInProviderParams {
	return db.CreateSignInProviderParams{
		ProviderID:           row.ProviderID,
		Issuer:               row.Issuer,
		DisplayName:          row.DisplayName,
		ClientID:             row.ClientID,
		ClientSecret:         row.ClientSecret,
		Scopes:               row.Scopes,
		AutoCreate:           row.AutoCreate,
		Enabled:              row.Enabled,
		CreatedAtMs:          row.CreatedAtMs,
		UpdatedAtMs:          row.UpdatedAtMs,
		Version:              row.Version,
		Mode:                 row.Mode,
		AuthorizationUrl:     row.OAuth.AuthorizationURL,
		TokenUrl:             row.OAuth.TokenURL,
		UserinfoUrl:          row.OAuth.UserinfoURL,
		NameClaim:            row.OAuth.NameClaim,
		UsernameClaim:        row.OAuth.UsernameClaim,
		EmailClaim:           row.OAuth.EmailClaim,
		CasServerUrl:         row.CASServerURL,
		CasSubjectAttribute:  row.CASSubjectAttribute,
		HeaderPreset:         row.HeaderPreset,
		HeaderName:           row.HeaderName,
		HeaderIssuer:         row.HeaderIssuer,
		HeaderAudience:       row.HeaderAudience,
		HeaderKeyUrl:         row.HeaderKeyURL,
		HeaderSignerArn:      row.HeaderSignerARN,
		HeaderClientID:       row.HeaderClientID,
		HeaderTrustedProxies: row.HeaderTrustedProxies,
		DirectoryUrl:         row.DirectoryURL,
		DirectorySettings:    row.DirectorySettings,
	}
}

// GetProviderConfig implements session.ProviderConfigStore.
func (s *Store) GetProviderConfig(ctx context.Context, id string) (session.ProviderConfig, error) {
	row, err := s.queries.GetSignInProvider(ctx, id)
	if errors.Is(err, pgx.ErrNoRows) {
		return session.ProviderConfig{}, fmt.Errorf("%w: %s", session.ErrProviderNotFound, id)
	}

	if err != nil {
		return session.ProviderConfig{}, fmt.Errorf("select sign-in provider: %w", err)
	}

	return providerOf(&row), nil
}

// ListProviderConfigs implements session.ProviderConfigStore.
func (s *Store) ListProviderConfigs(ctx context.Context) ([]session.ProviderConfig, error) {
	rows, err := s.queries.ListSignInProviders(ctx)
	if err != nil {
		return nil, fmt.Errorf("select sign-in providers: %w", err)
	}

	out := make([]session.ProviderConfig, 0, len(rows))

	for i := range rows {
		out = append(out, providerOf(&rows[i]))
	}

	return out, nil
}

// UpdateProviderConfig implements session.ProviderConfigStore.
func (s *Store) UpdateProviderConfig(
	ctx context.Context, p session.ProviderConfig, e audit.Entry, guard setting.Guard, reach providerCheck,
) error {
	row, err := providerRowOf(p)
	if err != nil {
		return err
	}

	update := providerUpdate{guard: guard, reach: reach, entry: e, row: row, provider: p}

	return s.inGuardedServerAuditTx(ctx, func(tx serverAuditTx) error {
		return keepSoundProvider(ctx, s.facts(), func(*db.Queries) error {
			return update.run(ctx, tx)
		}, nil)(tx.q)
	})
}

// providerUpdate is one change of a stored provider: the provider with its
// columns row, the rule of the settings, the audit entry and the check of the
// caller.
type providerUpdate struct {
	guard    setting.Guard
	reach    providerCheck
	entry    audit.Entry
	row      codec.ProviderConfigRow
	provider session.ProviderConfig
}

// run checks the caller and writes the provider in the transaction of tx.
func (u *providerUpdate) run(ctx context.Context, tx serverAuditTx) error {
	if err := validServerEntry(u.entry); err != nil {
		return err
	}

	if err := checkProviderReach(ctx, tx.q, &u.provider, u.reach); err != nil {
		return err
	}

	n, err := tx.q.UpdateSignInProvider(ctx, db.UpdateSignInProviderParams{
		Issuer:               u.row.Issuer,
		DisplayName:          u.row.DisplayName,
		ClientID:             u.row.ClientID,
		ClientSecret:         u.row.ClientSecret,
		Scopes:               u.row.Scopes,
		AutoCreate:           u.row.AutoCreate,
		Enabled:              u.row.Enabled,
		UpdatedAtMs:          u.row.UpdatedAtMs,
		Version:              u.row.Version,
		ProviderID:           u.row.ProviderID,
		AuthorizationUrl:     u.row.OAuth.AuthorizationURL,
		TokenUrl:             u.row.OAuth.TokenURL,
		UserinfoUrl:          u.row.OAuth.UserinfoURL,
		NameClaim:            u.row.OAuth.NameClaim,
		UsernameClaim:        u.row.OAuth.UsernameClaim,
		EmailClaim:           u.row.OAuth.EmailClaim,
		CasServerUrl:         u.row.CASServerURL,
		CasSubjectAttribute:  u.row.CASSubjectAttribute,
		HeaderPreset:         u.row.HeaderPreset,
		HeaderName:           u.row.HeaderName,
		HeaderIssuer:         u.row.HeaderIssuer,
		HeaderAudience:       u.row.HeaderAudience,
		HeaderKeyUrl:         u.row.HeaderKeyURL,
		HeaderSignerArn:      u.row.HeaderSignerARN,
		HeaderClientID:       u.row.HeaderClientID,
		HeaderTrustedProxies: u.row.HeaderTrustedProxies,
		DirectorySettings:    u.row.DirectorySettings,
	})
	if err != nil {
		return fmt.Errorf("update sign-in provider: %w", err)
	}

	if n == 0 {
		return missingOrChanged(ctx, tx.q, u.provider.ID)
	}

	return finishProviderUpdate(ctx, tx, &u.provider, u.guard, u.entry)
}

// providerCheck decides whether the caller of a create or a change of a sign-in
// provider may act for the principals and the groups that give the people of the
// provider their reach. The store runs it in the transaction of the write, with
// the reads of that transaction. An error refuses the write.
type providerCheck = func(ctx context.Context, r principal.GroupReads, principals, groups []string) error

// checkProviderReach runs reach for the change of the stored provider to p when the
// change needs it. It reads the stored provider in the transaction of q, so it never
// relies on the read of the caller. It refuses a provider that is missing or has another
// version, so that the update never writes a row that this check did not see.
func checkProviderReach(ctx context.Context, q *db.Queries, p *session.ProviderConfig, reach providerCheck) error {
	row, err := q.GetSignInProvider(ctx, p.ID)
	if errors.Is(err, pgx.ErrNoRows) {
		return fmt.Errorf("%w: %s", session.ErrProviderNotFound, p.ID)
	}

	if err != nil {
		return fmt.Errorf("select sign-in provider: %w", err)
	}

	old := providerOf(&row)

	// Defense in depth: the update compares the version again in its WHERE clause. This
	// check stays so that the reach check never approves settings that the change did
	// not read. It does not rely on that comparison.
	if old.Version != p.Version-1 {
		return fmt.Errorf("%w: %s", session.ErrProviderChanged, p.ID)
	}

	if !p.NeedsReach(old) {
		return nil
	}

	return runProviderReach(ctx, q, p.ID, reach)
}

// runProviderReach runs reach with each holder of the reach of the people of the provider
// id, in the transaction of q. It refuses a caller that gives no check.
func runProviderReach(ctx context.Context, q *db.Queries, id string, reach providerCheck) error {
	if reach == nil {
		return fmt.Errorf("%w: this change of a sign-in provider needs a check of the caller", identity.ErrDenied)
	}

	holders, err := reachHolders(ctx, q, id)
	if err != nil {
		return err
	}

	return reach(ctx, grantReads{q: q}, holders.principals, holders.groups)
}

// finishProviderUpdate checks the record of the updated provider p in the transaction
// of tx, ends the sessions of a disabled one, and appends e.
func finishProviderUpdate(
	ctx context.Context, tx serverAuditTx, p *session.ProviderConfig, guard setting.Guard, e audit.Entry,
) error {
	if err := bindProvider(ctx, tx.q, p); err != nil {
		return err
	}

	if !p.Enabled {
		if err := endDisabledProvider(ctx, tx, p.ID, guard, &e); err != nil {
			return err
		}
	}

	if err := appendProviderEntry(ctx, tx, e); err != nil {
		return err
	}

	mode, err := providerMode(ctx, tx.q, p.ID)
	if err != nil {
		return err
	}

	return alertProviderChange(ctx, tx.q, dirrebind.Change{Mode: mode, Kind: dirrebind.ChangeUpdated, ID: p.ID}, e)
}

// endDisabledProvider ends the sessions of the provider id, which an update
// disabled in the transaction of tx, records their count in e, and checks with
// guard that a sign-in path remains.
func endDisabledProvider(ctx context.Context, tx serverAuditTx, id string, guard setting.Guard, e *audit.Entry) error {
	ended, err := tx.q.EndSessionsWithSubjectPrefix(ctx, db.EndSessionsWithSubjectPrefixParams{
		AtMs: codec.Millis(e.At), EndReason: string(session.ReasonEnded), Prefix: session.SubjectPrefix(id),
	})
	if err != nil {
		return fmt.Errorf("end sessions of sign-in provider: %w", err)
	}

	*e = session.WithSessionsEnded(*e, ended)

	if err := signinpath.CheckWrite(ctx, guard, signInPathReader{q: tx.q}); err != nil {
		return fmt.Errorf("disable sign-in provider %s: %w", id, err)
	}

	return nil
}

// DisableProviderConfig implements session.ProviderConfigStore. It runs on the
// control path, so it works in maintenance mode, and the transaction
// journals it there. It cannot enable a provider or change its issuer or
// client: it sets one flag.
//
// A temporary administrator can disable the provider of the last site
// administrator that can sign in, and the last sound provider beside a damaged
// one: the provider can be broken or in wrong hands, and no other person can
// then repair the installation.
func (s *Store) DisableProviderConfig(
	ctx context.Context, p session.ProviderConfig, e audit.Entry, guard setting.Guard,
) (bool, error) {
	id, version := p.ID, p.Version-1

	rev := revocation{kind: maintenance.RevokedProvider, target: id, endReason: string(session.ReasonEnded)}

	noneLeft := false

	facts := s.facts()
	disable := func(q *db.Queries) error {
		n, err := q.DisableSignInProvider(ctx, db.DisableSignInProviderParams{
			UpdatedAtMs: codec.Millis(p.UpdatedAt), Version: version, ProviderID: id,
		})
		if err != nil {
			return fmt.Errorf("disable sign-in provider: %w", err)
		}

		if n == 0 {
			return missingOrChanged(ctx, q, id)
		}

		ended, err := q.EndSessionsWithSubjectPrefix(ctx, db.EndSessionsWithSubjectPrefixParams{
			AtMs: codec.Millis(e.At), EndReason: string(session.ReasonEnded), Prefix: session.SubjectPrefix(id),
		})
		if err != nil {
			return fmt.Errorf("end sessions of sign-in provider: %w", err)
		}

		e = session.WithSessionsEnded(e, ended)

		if pathErr := signinpath.CheckWrite(ctx, guard, signInPathReader{q: q}); pathErr != nil {
			return fmt.Errorf("disable sign-in provider %s: %w", id, pathErr)
		}

		mode, err := providerMode(ctx, q, id)
		if err != nil {
			return err
		}

		return alertProviderChange(ctx, q, dirrebind.Change{Mode: mode, Kind: dirrebind.ChangeDisabled, ID: id}, e)
	}
	keepSound := keepSoundProvider(ctx, facts, disable, func(q *db.Queries) error {
		return checkTempAdminCaller(ctx, q, e, signinpath.ErrOnlyDamagedLeft)
	})

	allowed := func(q *db.Queries) error {
		if err := checkTempAdminCaller(ctx, q, e, access.ErrLastSiteAdministrator); err != nil {
			return err
		}

		e.Reason, noneLeft = session.ReasonNoAdministratorLeft, true

		return nil
	}

	err := s.inRevokingTxOf(ctx, &e, rev, onQueries(guardSiteAdministratorExcept(ctx, facts, keepSound, allowed)))
	if err != nil {
		return false, err
	}

	return noneLeft, nil
}

// checkTempAdminCaller returns nil when the caller of e is a temporary
// administrator that did not end, with the role and its own live access token.
// It returns refusal for each other caller.
func checkTempAdminCaller(ctx context.Context, q *db.Queries, e audit.Entry, refusal error) error {
	n, err := q.CountTempAdminCallers(ctx, db.CountTempAdminCallersParams{
		Subject: e.Subject, TokenID: e.TokenID, AtMs: codec.Millis(e.At), Role: access.RoleSiteAdministrator,
	})
	if err != nil {
		return fmt.Errorf("read the temporary administrator: %w", err)
	}

	if n != 1 {
		return refusal
	}

	return nil
}

// DeleteProviderConfig implements session.ProviderConfigStore. It runs on the
// control path, so it works in maintenance mode, and the transaction journals
// it there as the disable of the provider: a restore applies that disable
// again to the restored provider.
//
// The count of principals and the delete run at READ COMMITTED, so a first
// sign-in through the provider that is in progress can create a principal
// of the prefix between them. That principal is not an orphan of another
// identity: the sign-in found this provider enabled, and the delete keeps
// the issuer of the ID in oidc_providers. A new provider with the ID must
// use the same issuer, so the subject names the same person at the same
// identity provider, and a delete of the new provider counts it.
func (s *Store) DeleteProviderConfig(
	ctx context.Context, id string, e audit.Entry, guard setting.Guard,
) error {
	rev := revocation{kind: maintenance.RevokedProvider, target: id, endReason: string(session.ReasonEnded)}

	return s.inRevokingTxOf(ctx, &e, rev, onQueries(keepSoundProvider(ctx, s.facts(), func(q *db.Queries) error {
		principals, err := q.CountPrincipalsWithSubjectPrefix(ctx, session.SubjectPrefix(id))
		if err != nil {
			return fmt.Errorf("count principals of sign-in provider: %w", err)
		}

		// The mode comes first: after the delete, nothing says which kind of
		// provider it was.
		mode, err := providerMode(ctx, q, id)
		if err != nil {
			return err
		}

		if principals > 0 {
			return session.InUse(id, principals)
		}

		if _, err := q.DeleteSignInProvider(ctx, id); err != nil {
			return fmt.Errorf("delete sign-in provider: %w", err)
		}

		if pathErr := signinpath.CheckWrite(ctx, guard, signInPathReader{q: q}); pathErr != nil {
			return fmt.Errorf("delete sign-in provider %s: %w", id, pathErr)
		}

		return alertProviderChange(ctx, q, dirrebind.Change{Mode: mode, Kind: dirrebind.ChangeDeleted, ID: id}, e)
	}, nil)))
}

// existingProvider returns the reason why the provider id was not inserted:
// session.ErrDirectoryInUse when another provider has the directory URL
// directory, and else session.ErrProviderExists.
func existingProvider(ctx context.Context, q *db.Queries, id, directory string) error {
	if err := directoryFree(ctx, q, id, directory); err != nil {
		return err
	}

	return fmt.Errorf("%w: %s", session.ErrProviderExists, id)
}

// directoryFree returns session.ErrDirectoryInUse when another stored provider
// than id has the directory URL directory. The error names both IDs. An empty URL
// is always free.
func directoryFree(ctx context.Context, q *db.Queries, id, directory string) error {
	if directory == "" {
		return nil
	}

	other, err := q.GetOtherDirectoryProvider(ctx, db.GetOtherDirectoryProviderParams{
		DirectoryUrl: directory, ProviderID: id,
	})
	if errors.Is(err, pgx.ErrNoRows) {
		return nil
	}

	if err != nil {
		return fmt.Errorf("select the sign-in provider with the directory URL: %w", err)
	}

	return session.DirectoryInUse(id, other)
}

// recordFree returns session.ErrDirectoryInUse when another provider ID with no
// stored provider has people of the directory URL directory: a provider of the
// configuration of this or another server. The error names both IDs. An empty URL
// is always free.
func recordFree(ctx context.Context, q *db.Queries, id, directory string) error {
	if directory == "" {
		return nil
	}

	other, err := q.GetOtherDirectoryRecord(ctx, db.GetOtherDirectoryRecordParams{
		Binding: session.DirectoryRecord(directory), Prefix: session.DirectoryRecordPrefix(directory), ProviderID: id,
	})
	if errors.Is(err, pgx.ErrNoRows) {
		return nil
	}

	if err != nil {
		return fmt.Errorf("select the record with the directory URL: %w", err)
	}

	return session.DirectoryInUse(id, other)
}

// bindingFree is directoryFree for the directory of a record. The record of
// another kind of provider is always free.
func bindingFree(ctx context.Context, q *db.Queries, id, binding string) error {
	directory, ok := session.RecordedDirectory(binding)
	if !ok {
		return nil
	}

	return directoryFree(ctx, q, id, directory)
}

// missingOrChanged returns ErrProviderNotFound when the provider id does
// not exist, and else ErrProviderChanged.
func missingOrChanged(ctx context.Context, q *db.Queries, id string) error {
	n, err := q.CountSignInProvider(ctx, id)
	if err != nil {
		return fmt.Errorf("count sign-in provider: %w", err)
	}

	if n == 0 {
		return fmt.Errorf("%w: %s", session.ErrProviderNotFound, id)
	}

	return fmt.Errorf("%w: %s", session.ErrProviderChanged, id)
}

// providerMode returns the mode of the stored provider id, or
// session.ErrProviderNotFound.
func providerMode(ctx context.Context, q *db.Queries, id string) (session.ProviderMode, error) {
	row, err := q.GetSignInProvider(ctx, id)
	if errors.Is(err, pgx.ErrNoRows) {
		return "", fmt.Errorf("%w: %s", session.ErrProviderNotFound, id)
	}

	if err != nil {
		return "", fmt.Errorf("select sign-in provider: %w", err)
	}

	return session.ProviderMode(row.Mode), nil
}

// alertProviderChange stores the alert of a change of a stored provider in the
// transaction of the change. e is the audit entry of the change.
func alertProviderChange(ctx context.Context, q *db.Queries, c dirrebind.Change, e audit.Entry) error {
	return appendNotifications(ctx, q, notify.ServerScope(), c.Alerts(e))
}

// appendProviderEntry appends the entry of a provider change in the locked
// transaction tx.
func appendProviderEntry(ctx context.Context, tx serverAuditTx, e audit.Entry) error {
	if _, err := appendServerEntry(ctx, tx, e); err != nil {
		return fmt.Errorf("append audit entry: %w", err)
	}

	return nil
}

// providerRowOf validates p and returns its columns.
func providerRowOf(p session.ProviderConfig) (codec.ProviderConfigRow, error) {
	if err := p.Validate(); err != nil {
		return codec.ProviderConfigRow{}, err
	}

	row, err := codec.ToProviderConfigRow(p)
	if err != nil {
		return codec.ProviderConfigRow{}, fmt.Errorf("encode sign-in provider: %w", err)
	}

	return row, nil
}

// providerOf maps a stored provider row to the provider.
func providerOf(row *db.SignInProvider) session.ProviderConfig {
	return codec.FromProviderConfigRow(codec.ProviderConfigRow{
		ProviderID:   row.ProviderID,
		Issuer:       row.Issuer,
		DisplayName:  row.DisplayName,
		ClientID:     row.ClientID,
		Scopes:       row.Scopes,
		ClientSecret: row.ClientSecret,
		CreatedAtMs:  row.CreatedAtMs,
		UpdatedAtMs:  row.UpdatedAtMs,
		Version:      row.Version,
		AutoCreate:   row.AutoCreate,
		Enabled:      row.Enabled,
		Mode:         row.Mode,
		OAuth: session.OAuthSettings{
			AuthorizationURL: row.AuthorizationUrl, TokenURL: row.TokenUrl, UserinfoURL: row.UserinfoUrl,
			NameClaim: row.NameClaim, UsernameClaim: row.UsernameClaim,
			EmailClaim: row.EmailClaim,
		},
		CASServerURL:         row.CasServerUrl,
		CASSubjectAttribute:  row.CasSubjectAttribute,
		HeaderPreset:         row.HeaderPreset,
		HeaderName:           row.HeaderName,
		HeaderIssuer:         row.HeaderIssuer,
		HeaderAudience:       row.HeaderAudience,
		HeaderKeyURL:         row.HeaderKeyUrl,
		HeaderSignerARN:      row.HeaderSignerArn,
		HeaderClientID:       row.HeaderClientID,
		HeaderTrustedProxies: row.HeaderTrustedProxies,
		DirectoryURL:         row.DirectoryUrl, DirectorySettings: row.DirectorySettings,
	})
}
