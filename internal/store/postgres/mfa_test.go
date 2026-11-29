package postgres_test

import (
	"encoding/hex"
	"errors"
	"fmt"
	"os"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"opendustpan.org/opendustpan/internal/stepup"
	"opendustpan.org/opendustpan/internal/stepup/stepuptest"
	"opendustpan.org/opendustpan/internal/store/postgres"
	"opendustpan.org/opendustpan/pkg/audit"
	"opendustpan.org/opendustpan/pkg/backup/backuptest"
	"opendustpan.org/opendustpan/pkg/mfa"
	"opendustpan.org/opendustpan/pkg/mfa/mfatest"
	"opendustpan.org/opendustpan/pkg/principal"
	"opendustpan.org/opendustpan/pkg/session"
)

// mfaStore is a store with the URL of its schema, so that a case can read the
// rows of the tables with a second connection.
type mfaStore struct {
	*postgres.Store

	url string
}

// openMFA returns a store in a fresh schema of the database at base.
func openMFA(t *testing.T, base string) *mfaStore {
	t.Helper()

	schemaURL := isolatedURL(t, base)

	return &mfaStore{Store: openURL(t, schemaURL), url: schemaURL}
}

// FailAuditAppends implements backuptest.MFARestoreStore: a trigger aborts
// each later insert of an audit entry with the action, inside the transaction
// of the insert.
func (s *mfaStore) FailAuditAppends(t *testing.T, action string) {
	t.Helper()

	// The action goes into the text of the trigger, so it must be plain.
	if !plainAction(action) {
		t.Fatalf("the action %q of the audit fault is not plain", action)
	}

	execRawSQL(t, s.url, `CREATE FUNCTION fail_case_audit_appends() RETURNS trigger LANGUAGE plpgsql AS
		$$ BEGIN RAISE EXCEPTION 'injected audit fault'; END $$`)
	execRawSQL(t, s.url, `CREATE TRIGGER fail_case_audit_appends BEFORE INSERT ON audit_entries
		FOR EACH ROW WHEN (NEW.action = '`+action+`') EXECUTE FUNCTION fail_case_audit_appends()`)
}

// plainAction reports whether action has only lowercase letters, digits, ':'
// and '-'.
func plainAction(action string) bool {
	if action == "" {
		return false
	}

	for _, r := range action {
		if (r < 'a' || r > 'z') && (r < '0' || r > '9') && r != ':' && r != '-' {
			return false
		}
	}

	return true
}

// mfaBase returns the URL of the test database, or skips the test.
func mfaBase(t *testing.T) string {
	t.Helper()

	base := os.Getenv(envURL)
	if base == "" {
		t.Skipf("set %s to run the PostgreSQL conformance suite", envURL)
	}

	return base
}

// TestMFA runs the suite of the recovery codes and the pending sign-ins.
func TestMFA(t *testing.T) {
	t.Parallel()

	base := mfaBase(t)

	mfatest.Run(t, func(t *testing.T) mfatest.Store {
		t.Helper()

		return openMFA(t, base)
	})
}

// TestMFATOTP runs the suite of the TOTP port, with the cases of
// AcceptSignInStep.
func TestMFATOTP(t *testing.T) {
	t.Parallel()

	base := mfaBase(t)

	stepuptest.RunTOTP(t, func(t *testing.T) stepuptest.TOTPStore {
		t.Helper()

		return openMFA(t, base)
	})
}

// TestMFARestore runs the hostile tests of the restore rules of the second
// factor.
func TestMFARestore(t *testing.T) {
	t.Parallel()

	base := mfaBase(t)

	backuptest.RunMFARestore(t, func(t *testing.T) backuptest.MFARestoreStore {
		t.Helper()

		return openMFA(t, base)
	})
}

// mfaEntry returns a valid audit entry in the scope @server.
func mfaEntry(action, object string) audit.Entry {
	return audit.Entry{
		At:            time.Date(2026, time.November, 25, 9, 0, 0, 0, time.UTC),
		Namespace:     audit.ServerScope,
		Subject:       "admin",
		IDPSubject:    "",
		TokenID:       "",
		Action:        action,
		Object:        object,
		Version:       "",
		ValuePath:     "",
		ValueCount:    nil,
		Changes:       nil,
		SourceIP:      "",
		UserAgent:     "",
		Channel:       audit.ChannelAPI,
		Kind:          audit.KindChange,
		Outcome:       audit.OutcomeSuccess,
		RequestID:     "",
		ObjectID:      "",
		PrevHash:      "",
		Hash:          "",
		Sequence:      0,
		FenceVersion:  0,
		PrincipalKind: "",
		JobID:         "",
		Reason:        "",
		Origin:        nil,
	}
}

// mustPerson creates the person prn-1.
func (s *mfaStore) mustPerson(t *testing.T) {
	t.Helper()

	id := "prn-1"
	now := time.Date(2026, time.November, 25, 9, 0, 0, 0, time.UTC)
	p := principal.Principal{
		CreatedAt:   now,
		UpdatedAt:   now,
		DisabledAt:  time.Time{},
		ID:          id,
		Subject:     "subject-" + id,
		DisplayName: "Name of " + id,
		Kind:        principal.KindPerson,
		Source:      principal.SourceLocal,
		Namespace:   "",
		GroupCount:  0,
		BreakGlass:  false,
	}

	if err := s.CreatePrincipal(t.Context(), p, mfaEntry("person:create", principal.Ref(id))); err != nil {
		t.Fatalf("create person %s: %v", id, err)
	}
}

// mfaSelect returns the select of the table that the cases read. It names the
// columns, so that a case reads each value of a row.
func mfaSelect(t *testing.T, table string) string {
	t.Helper()

	switch table {
	case "mfa_recovery_codes":
		return "SELECT person_id, digest FROM mfa_recovery_codes"
	case "mfa_pending_sign_ins":
		return "SELECT digest, id, person_id, method, source_ip, user_agent FROM mfa_pending_sign_ins"
	case "mfa_totp_factors":
		return "SELECT id, person_id, encode(sealed, 'hex') FROM mfa_totp_factors"
	case "mfa_totp_attempts":
		return "SELECT id, person_id, totp_id FROM mfa_totp_attempts"
	default:
		t.Fatalf("no select for the table %s", table)

		return ""
	}
}

// rawRows returns the text of each value of each row of the table. It reads
// with a second connection, so it sees what the schema holds.
func (s *mfaStore) rawRows(t *testing.T, table string) []string {
	t.Helper()

	conn, err := pgx.Connect(t.Context(), s.url)
	if err != nil {
		t.Fatalf("connect: %v", err)
	}

	defer func() {
		if closeErr := conn.Close(t.Context()); closeErr != nil {
			t.Errorf("close the raw connection: %v", closeErr)
		}
	}()

	rows, err := conn.Query(t.Context(), mfaSelect(t, table))
	if err != nil {
		t.Fatalf("select %s: %v", table, err)
	}

	defer rows.Close()

	var out []string

	for rows.Next() {
		values, valuesErr := rows.Values()
		if valuesErr != nil {
			t.Fatalf("values of %s: %v", table, valuesErr)
		}

		for _, v := range values {
			out = append(out, fmt.Sprint(v))

			if b, isBytes := v.([]byte); isBytes {
				out = append(out, string(b))
			}
		}
	}

	if rowsErr := rows.Err(); rowsErr != nil {
		t.Fatalf("rows of %s: %v", table, rowsErr)
	}

	return out
}

// execRaw runs the statement on a second connection and returns its error.
func (s *mfaStore) execRaw(t *testing.T, query string, args ...any) error {
	t.Helper()

	conn, err := pgx.Connect(t.Context(), s.url)
	if err != nil {
		t.Fatalf("connect: %v", err)
	}

	defer func() {
		if closeErr := conn.Close(t.Context()); closeErr != nil {
			t.Errorf("close the raw connection: %v", closeErr)
		}
	}()

	if _, err := conn.Exec(t.Context(), query, args...); err != nil {
		return fmt.Errorf("exec: %w", err)
	}

	return nil
}

// TestMFAKeepsNoSecret reads each row of two tables, mfa_recovery_codes and
// mfa_pending_sign_ins: no row holds a plain code or a plain pending secret.
func TestMFAKeepsNoSecret(t *testing.T) {
	t.Parallel()

	s := openMFA(t, mfaBase(t))
	s.mustPerson(t)

	plainCode, plainSecret := "plain-recovery-code-0", "plain-pending-secret"

	ds := make([]mfa.Digest, 0, mfa.RecoveryCodeCount)
	for i := range mfa.RecoveryCodeCount {
		ds = append(ds, mfa.DigestOf([]byte(fmt.Sprintf("plain-recovery-code-%d", i))))
	}

	replace := mfaEntry("person:codes", "recovery-codes:prn-1")

	if err := s.ReplaceRecoveryCodes(t.Context(), "prn-1", ds, replace); err != nil {
		t.Fatalf("replace the codes: %v", err)
	}

	now := time.Date(2026, time.November, 25, 9, 0, 0, 0, time.UTC)
	pending := mfa.Pending{
		CreatedAt: now, ExpiresAt: now.Add(mfa.PendingLifetime), FirstAt: now, ID: "psi-1", PersonID: "prn-1",
		Method: mfa.FirstPassword, SourceIP: "192.0.2.1", UserAgent: "agent", Failures: 0, EnrollsOnly: false,
	}

	if err := s.CreatePending(t.Context(), pending, mfa.DigestOf([]byte(plainSecret))); err != nil {
		t.Fatalf("create the pending sign-in: %v", err)
	}

	plainTOTP, sealed := "plain-totp-secret", []byte("sealed-value-of-the-totp-secret")
	enrollSealedFactor(t, s, now, sealed)

	assertNoPlainSecret(t, s, plainCode, plainSecret, plainTOTP, hex.EncodeToString([]byte(plainTOTP)))

	// The raw read gives the sealed value as hex.
	if !slices.Contains(s.rawRows(t, "mfa_totp_factors"), hex.EncodeToString(sealed)) {
		t.Fatalf("the factor row does not hold the sealed value unchanged: %q", s.rawRows(t, "mfa_totp_factors"))
	}
}

// assertNoPlainSecret fails the test unless each table of the three ports has
// a row, and no value of a row holds one of the plain secrets.
func assertNoPlainSecret(t *testing.T, s *mfaStore, secrets ...string) {
	t.Helper()

	for _, table := range []string{"mfa_recovery_codes", "mfa_pending_sign_ins", "mfa_totp_factors", "mfa_totp_attempts"} {
		rows := s.rawRows(t, table)
		if len(rows) == 0 {
			t.Fatalf("no row of %s to read", table)
		}

		for _, v := range rows {
			for _, secret := range secrets {
				if strings.Contains(v, secret) {
					t.Fatalf("a row of %s holds a plain secret: %q", table, v)
				}
			}
		}
	}
}

// enrollSealedFactor enrolls and confirms the factor tot-1 of prn-1 with the
// sealed value sealed, and reserves one attempt for it.
func enrollSealedFactor(t *testing.T, s *mfaStore, now time.Time, sealed []byte) {
	t.Helper()

	f := stepup.TOTP{
		ID: "tot-1", PersonID: "prn-1", Sealed: sealed, Pending: true, PendingUntil: now.Add(time.Hour),
		LastStep: 0, Failures: 0, LockedUntil: time.Time{}, Disabled: false,
		SignInFailures: 0, SignInLockedUntil: time.Time{},
	}

	if err := s.EnrollTOTP(t.Context(), f, mfaEntry("person:enroll-totp", "totp:tot-1")); err != nil {
		t.Fatalf("enroll: %v", err)
	}

	confirm := mfaEntry("person:confirm-totp", "totp:tot-1")

	if err := s.ConfirmTOTP(t.Context(), "prn-1", "tot-1", now, confirm); err != nil {
		t.Fatalf("confirm: %v", err)
	}

	attempt, lockout := mfaEntry("person:totp-attempt", "totp:tot-1"), mfaEntry("person:totp-lockout", "totp:tot-1")

	if _, err := s.BeginTOTPAttempt(t.Context(), "prn-1", now, attempt, lockout); err != nil {
		t.Fatalf("begin: %v", err)
	}
}

// TestMFAAdapterRefusesHostileInput sends hostile values straight to the
// adapter, as if the service had not checked them. Each is refused, and no
// row changes.
func TestMFAAdapterRefusesHostileInput(t *testing.T) {
	t.Parallel()

	s := openMFA(t, mfaBase(t))
	s.mustPerson(t)

	now := time.Date(2026, time.November, 25, 9, 0, 0, 0, time.UTC)
	good := stepup.TOTP{
		ID: "tot-1", PersonID: "prn-1", Sealed: []byte("sealed"), Pending: true, PendingUntil: now.Add(time.Hour),
		LastStep: 0, Failures: 0, LockedUntil: time.Time{}, Disabled: false,
		SignInFailures: 0, SignInLockedUntil: time.Time{},
	}

	hostile := map[string]func(f *stepup.TOTP){
		"an ID with a quote":      func(f *stepup.TOTP) { f.ID = "tot-1'; DROP TABLE mfa_totp_factors; --" },
		"an ID with a newline":    func(f *stepup.TOTP) { f.ID = "tot-1\nx" },
		"an ID of 129 characters": func(f *stepup.TOTP) { f.ID = "tot-" + strings.Repeat("a", 125) },
		"an ID with no prefix":    func(f *stepup.TOTP) { f.ID = "x-1" },
		"a sealed secret too big": func(f *stepup.TOTP) { f.Sealed = make([]byte, 4097) },
		"an empty sealed secret":  func(f *stepup.TOTP) { f.Sealed = nil },
		"a factor not pending":    func(f *stepup.TOTP) { f.Pending = false },
		"a zero end of the wait":  func(f *stepup.TOTP) { f.PendingUntil = time.Time{} },
		"a person that is absent": func(f *stepup.TOTP) { f.PersonID = "prn-absent" },
		"a person with a quote":   func(f *stepup.TOTP) { f.PersonID = "prn-1' OR '1'='1" },
		"a preset step":           func(f *stepup.TOTP) { f.LastStep = 1 << 40 },
		"a preset disable":        func(f *stepup.TOTP) { f.Disabled = true },
		"a preset lock":           func(f *stepup.TOTP) { f.LockedUntil = now.Add(time.Hour) },
		"a preset failure count":  func(f *stepup.TOTP) { f.Failures = 1 },
		"a preset sign-in count":  func(f *stepup.TOTP) { f.SignInFailures = 1 },
		"a preset sign-in lock":   func(f *stepup.TOTP) { f.SignInLockedUntil = now.Add(time.Hour) },
	}

	// Each refusal commits exactly one entry as the record of the denial.
	for name, change := range hostile {
		f := good
		change(&f)

		entries := s.entriesOf(t, enrollAction)

		err := s.EnrollTOTP(t.Context(), f, mfaEntry(enrollAction, "totp:tot-1"))
		if !errors.Is(err, stepup.ErrInvalid) {
			t.Errorf("an enroll with %s: err = %v, want ErrInvalid", name, err)
		}

		if got := s.entriesOf(t, enrollAction) - entries; got != 1 {
			t.Errorf("an enroll with %s: new entries of %s = %d, want 1", name, enrollAction, got)
		}
	}

	if rows := s.rawRows(t, "mfa_totp_factors"); len(rows) != 0 {
		t.Fatalf("the refused enrolls left rows: %v", rows)
	}

	// A completion that NewCompletion did not make.
	_, err := s.CompletePending(t.Context(), mfa.DigestOf([]byte("x")), now, mfa.Completion{})
	if !errors.Is(err, mfa.ErrInvalid) {
		t.Fatalf("a zero completion: err = %v, want ErrInvalid", err)
	}
}

// TestMFAAdapterRefusesHostileRecoveryCodes sends hostile sets of recovery
// codes straight to the adapter, as if the service had not checked them.
// Each is refused, and no row changes.
func TestMFAAdapterRefusesHostileRecoveryCodes(t *testing.T) {
	t.Parallel()

	s := openMFA(t, mfaBase(t))
	s.mustPerson(t)

	// A set of codes with a hostile person.
	ds := make([]mfa.Digest, mfa.RecoveryCodeCount)
	for i := range ds {
		ds[i] = mfa.DigestOf([]byte(strconv.Itoa(i)))
	}

	// The text "person ID" comes only from the identifier guard: a person
	// that does not exist gives another text, so the test fails without
	// the guard.
	for name, person := range map[string]string{
		"a quoted person ID":       "prn-1' OR '1'='1",
		"a person ID of 129 chars": "prn-" + strings.Repeat("a", 125),
	} {
		err := s.ReplaceRecoveryCodes(t.Context(), person, ds, mfaEntry("person:codes", "recovery-codes:x"))
		if !errors.Is(err, mfa.ErrInvalid) {
			t.Errorf("%s: err = %v, want ErrInvalid", name, err)

			continue
		}

		if !strings.Contains(err.Error(), "person ID") {
			t.Errorf("%s: err = %q, want the text %q", name, err, "person ID")
		}
	}

	if rows := s.rawRows(t, "mfa_recovery_codes"); len(rows) != 0 {
		t.Fatalf("the refused replace left rows: %v", rows)
	}

	// A use of a code with a hostile person. The text "person ID" comes only
	// from the identifier guard of UseRecoveryCode, not from the lookup of
	// the person.
	useEntry := mfaEntry("person:use-code", "recovery-codes:x")
	_, useErr := s.UseRecoveryCode(t.Context(), "prn-1' OR '1'='1", ds[0], useEntry)
	if !errors.Is(useErr, mfa.ErrInvalid) || !strings.Contains(useErr.Error(), "person ID") {
		t.Fatalf("a use with a quoted person ID: err = %v, want ErrInvalid with the text %q", useErr, "person ID")
	}

	// A short set and a set with a repeated digest.
	repeated := append([]mfa.Digest(nil), ds...)
	repeated[1] = repeated[0]

	sets := map[string][]mfa.Digest{
		"a short set":             ds[:mfa.RecoveryCodeCount-1],
		"a set with a repeat":     repeated,
		"an empty set of digests": nil,
	}

	for name, set := range sets {
		setErr := s.ReplaceRecoveryCodes(t.Context(), "prn-1", set, mfaEntry("person:codes", "recovery-codes:x"))
		if !errors.Is(setErr, mfa.ErrInvalid) {
			t.Errorf("codes with %s: err = %v, want ErrInvalid", name, setErr)
		}
	}

	if rows := s.rawRows(t, "mfa_recovery_codes"); len(rows) != 0 {
		t.Fatalf("the refused sets left rows: %v", rows)
	}
}

// TestMFAEnrollNamesTheBadPersonID sends a factor with a hostile person ID
// straight to EnrollTOTP. The refusal must come from the person ID guard, not
// from the lookup of the person: the error names the person ID, and the lookup
// of a missing person gives other text. Each refusal commits its entry.
func TestMFAEnrollNamesTheBadPersonID(t *testing.T) {
	t.Parallel()

	s := openMFA(t, mfaBase(t))
	s.mustPerson(t)

	now := time.Date(2026, time.November, 25, 9, 0, 0, 0, time.UTC)
	persons := map[string]string{
		"a quoted person ID":       "prn-1' OR '1'='1",
		"a person ID of 129 chars": "prn-" + strings.Repeat("a", 125),
	}

	for name, person := range persons {
		f := pendingTOTP("tot-1", now)
		f.PersonID = person

		err := s.EnrollTOTP(t.Context(), f, mfaEntry(enrollAction, "totp:tot-1"))
		if !errors.Is(err, stepup.ErrInvalid) {
			t.Errorf("%s: err = %v, want ErrInvalid", name, err)

			continue
		}

		if !strings.Contains(err.Error(), "person ID") {
			t.Errorf("%s: err = %q, want the text %q", name, err, "person ID")
		}
	}

	if rows := s.rawRows(t, "mfa_totp_factors"); len(rows) != 0 {
		t.Fatalf("the refused enrolls left rows: %v", rows)
	}

	s.wantEntries(t, map[string]int{enrollAction: len(persons)})
}

// The actions of the entries of an enroll and of a confirm of a factor.
const (
	enrollAction  = "person:enroll-totp"
	confirmAction = "person:confirm-totp"
)

// pendingTOTP returns a new pending factor of the person prn-1 whose wait ends
// one hour after now.
func pendingTOTP(id string, now time.Time) stepup.TOTP {
	return stepup.TOTP{
		ID: id, PersonID: "prn-1", Sealed: []byte("sealed"), Pending: true, PendingUntil: now.Add(time.Hour),
		LastStep: 0, Failures: 0, LockedUntil: time.Time{}, Disabled: false,
		SignInFailures: 0, SignInLockedUntil: time.Time{},
	}
}

// TestMFAEnrollAndConfirmRefusalsCommitTheirEntry sends an enroll and a
// confirm that the transaction refuses, after the checks of the input. Each
// refusal returns its error and commits exactly one entry as the record of
// the denial, and changes no factor.
func TestMFAEnrollAndConfirmRefusalsCommitTheirEntry(t *testing.T) {
	t.Parallel()

	base := mfaBase(t)
	now := time.Date(2026, time.November, 25, 9, 0, 0, 0, time.UTC)

	cases := []struct {
		name   string
		action string
		want   error
		call   func(s *mfaStore) error
	}{
		{
			name: "an enroll with a factor ID in use", action: enrollAction, want: stepup.ErrInvalid,
			call: func(s *mfaStore) error {
				f := pendingTOTP("tot-1", now)
				f.Sealed = []byte("sealed-other")

				return s.EnrollTOTP(t.Context(), f, mfaEntry(enrollAction, "totp:tot-1"))
			},
		},
		{
			name: "an enroll of a person that is absent", action: enrollAction, want: stepup.ErrInvalid,
			call: func(s *mfaStore) error {
				f := pendingTOTP("tot-2", now)
				f.PersonID = "prn-absent"

				return s.EnrollTOTP(t.Context(), f, mfaEntry(enrollAction, "totp:tot-2"))
			},
		},
		{
			name: "a confirm of a factor that does not exist", action: confirmAction, want: stepup.ErrNotFound,
			call: func(s *mfaStore) error {
				return s.ConfirmTOTP(t.Context(), "prn-1", "tot-none", now, mfaEntry(confirmAction, "totp:tot-none"))
			},
		},
		{
			name: "a confirm after the end of the wait", action: confirmAction, want: stepup.ErrExpired,
			call: func(s *mfaStore) error {
				return s.ConfirmTOTP(t.Context(), "prn-1", "tot-1", now.Add(2*time.Hour),
					mfaEntry(confirmAction, "totp:tot-1"))
			},
		},
	}

	for _, c := range cases {
		s := openMFA(t, base)
		s.mustPerson(t)

		seed := mfaEntry(enrollAction, "totp:tot-1")

		if err := s.EnrollTOTP(t.Context(), pendingTOTP("tot-1", now), seed); err != nil {
			t.Fatalf("%s: enroll tot-1: %v", c.name, err)
		}

		before := s.rawRows(t, "mfa_totp_factors")
		entries := s.entriesOf(t, c.action)

		if err := c.call(s); !errors.Is(err, c.want) {
			t.Errorf("%s: err = %v, want %v", c.name, err, c.want)
		}

		if got := s.entriesOf(t, c.action) - entries; got != 1 {
			t.Errorf("%s: new entries of %s = %d, want 1", c.name, c.action, got)
		}

		if after := s.rawRows(t, "mfa_totp_factors"); strings.Join(after, "|") != strings.Join(before, "|") {
			t.Errorf("%s: the factors changed from %v to %v", c.name, before, after)
		}
	}
}

// The actions of the denial entries of TestMFAAdapterRefusesHostileReferences,
// one for each method, so that the test counts the entries of each.
const (
	hostileConfirm = "person:hostile-confirm"
	hostileAccept  = "person:hostile-accept"
	hostileFail    = "person:hostile-fail"
	hostileLockout = "person:hostile-lockout"
	hostileReset   = "person:hostile-reset"
	hostileBegin   = "person:hostile-begin"
)

// TestMFAAdapterRefusesHostileReferences sends person IDs and factor IDs
// that are not identifiers straight to the adapter, as if the service had
// not checked them. Each is refused, and each refusal of a TOTP method commits
// its entry as the record of the denial.
func TestMFAAdapterRefusesHostileReferences(t *testing.T) {
	t.Parallel()

	s := openMFA(t, mfaBase(t))
	s.mustPerson(t)

	now := time.Date(2026, time.November, 25, 9, 0, 0, 0, time.UTC)

	// A person ID or a factor ID that is not an identifier.
	const quoted = "prn-1' OR '1'='1"

	refs := []struct{ name, person, factor string }{
		{"a person with a quote", quoted, "tot-1"},
		{"a person of 129 characters", "prn-" + strings.Repeat("a", 125), "tot-1"},
		{"a factor with no prefix", "prn-1", "x-1"},
		{"a factor with a quote", "prn-1", "tot-1' OR '1'='1"},
	}

	for _, r := range refs {
		confirmErr := s.ConfirmTOTP(t.Context(), r.person, r.factor, now, mfaEntry(hostileConfirm, "totp:tot-1"))
		if !errors.Is(confirmErr, stepup.ErrInvalid) {
			t.Errorf("a confirm with %s: err = %v, want ErrInvalid", r.name, confirmErr)
		}

		st := stepup.SignInStep{At: now, PersonID: r.person, TOTPID: r.factor, Step: 1}

		wantSignInRefused(t, s, r.name, st)
	}

	_, err := s.UseRecoveryCode(t.Context(), quoted, mfa.DigestOf([]byte("x")), mfaEntry("person:use-code", "codes:x"))
	if !errors.Is(err, mfa.ErrInvalid) {
		t.Errorf("a use of a code with a hostile person: err = %v, want ErrInvalid", err)
	}

	persons := []string{quoted, "prn-" + strings.Repeat("a", 125), ""}

	for _, person := range persons {
		wantPersonRefused(t, s, person, now)
	}

	s.wantEntries(t, map[string]int{
		hostileConfirm: len(refs), hostileAccept: len(refs), hostileFail: len(refs), hostileLockout: 0,
		hostileReset: len(persons), hostileBegin: len(persons),
	})
}

// wantPersonRefused fails t unless each method that takes a person ID refuses
// the hostile person ID with ErrInvalid.
func wantPersonRefused(t *testing.T, s *mfaStore, person string, now time.Time) {
	t.Helper()

	resetErr := s.ResetTOTP(t.Context(), person, mfaEntry(hostileReset, "totp:tot-1"))
	if !errors.Is(resetErr, stepup.ErrInvalid) {
		t.Errorf("a reset of the person %q: err = %v, want ErrInvalid", person, resetErr)
	}

	if _, leftErr := s.RecoveryCodesLeft(t.Context(), person); !errors.Is(leftErr, mfa.ErrInvalid) {
		t.Errorf("a count of the codes of the person %q: err = %v, want ErrInvalid", person, leftErr)
	}

	if _, readErr := s.TOTP(t.Context(), person); !errors.Is(readErr, stepup.ErrInvalid) {
		t.Errorf("a read of the factor of the person %q: err = %v, want ErrInvalid", person, readErr)
	}

	_, beginErr := s.BeginTOTPAttempt(t.Context(), person, now,
		mfaEntry(hostileBegin, "totp:tot-1"), mfaEntry(hostileLockout, "totp:tot-1"))
	if !errors.Is(beginErr, stepup.ErrInvalid) {
		t.Errorf("an attempt of the person %q: err = %v, want ErrInvalid", person, beginErr)
	}
}

// wantEntries fails t unless the log holds, for each action of want, the
// given count of entries.
func (s *mfaStore) wantEntries(t *testing.T, want map[string]int) {
	t.Helper()

	for action, n := range want {
		if got := s.entriesOf(t, action); got != n {
			t.Errorf("entries of %s = %d, want %d", action, got, n)
		}
	}
}

// wantSignInRefused fails t unless both sign-in methods refuse the hostile
// reference of st with ErrInvalid.
func wantSignInRefused(t *testing.T, s *mfaStore, name string, st stepup.SignInStep) {
	t.Helper()

	acceptErr := s.AcceptSignInStep(t.Context(), st, mfaEntry(hostileAccept, "totp:tot-1"))
	if !errors.Is(acceptErr, stepup.ErrInvalid) {
		t.Errorf("an accept with %s: err = %v, want ErrInvalid", name, acceptErr)
	}

	failure := stepup.SignInFailure{At: st.At, PersonID: st.PersonID, TOTPID: st.TOTPID}

	failErr := s.FailSignInStep(t.Context(), failure,
		mfaEntry(hostileLockout, "totp:tot-1"), mfaEntry(hostileFail, "totp:tot-1"))
	if !errors.Is(failErr, stepup.ErrInvalid) {
		t.Errorf("a failed check with %s: err = %v, want ErrInvalid", name, failErr)
	}
}

// TestMFAAdapterRefusesHostileEntries sends a lockout or a refusal entry with
// no action straight to the methods that append it inside their transaction,
// as if the service had not built it. Each call fails with
// audit.ErrInvalidEntry before any write: no attempt, no count and no step
// changes.
func TestMFAAdapterRefusesHostileEntries(t *testing.T) {
	t.Parallel()

	s := openMFA(t, mfaBase(t))
	s.mustPerson(t)

	now := time.Date(2026, time.November, 25, 9, 0, 0, 0, time.UTC)
	s.mustActiveFactor(t, now)

	good := mfaEntry("person:totp", "totp:tot-1")
	bad := mfaEntry("", "totp:tot-1")
	failure := stepup.SignInFailure{At: now, PersonID: "prn-1", TOTPID: "tot-1"}

	calls := map[string]func() error{
		"an attempt with a lockout entry with no action": func() error {
			_, err := s.BeginTOTPAttempt(t.Context(), "prn-1", now, good, bad)

			return err
		},
		"a sign-in step with a refusal entry with no action": func() error {
			st := stepup.SignInStep{At: now, PersonID: "prn-1", TOTPID: "tot-1", Step: 1}

			return s.AcceptSignInStep(t.Context(), st, bad)
		},
		"a step accept with a refusal entry with no action": func() error {
			a := stepup.Attempt{
				ID: "tra-none", PersonID: "prn-1", TOTPID: "tot-1", Count: 0, At: now, ExpiresAt: now.Add(time.Minute),
			}

			return s.AcceptStep(t.Context(), a, 1, now, bad)
		},
		"a failed check with a lockout entry with no action": func() error {
			return s.FailSignInStep(t.Context(), failure, bad, good)
		},
		"a failed check with a refusal entry with no action": func() error {
			return s.FailSignInStep(t.Context(), failure, good, bad)
		},
	}

	for name, call := range calls {
		if err := call(); !errors.Is(err, audit.ErrInvalidEntry) {
			t.Errorf("%s: err = %v, want ErrInvalidEntry", name, err)
		}
	}

	f, err := s.TOTP(t.Context(), "prn-1")
	if err != nil {
		t.Fatalf("read the factor: %v", err)
	}

	if f.LastStep != 0 || f.Failures != 0 || f.SignInFailures != 0 {
		t.Fatalf("the factor after the refused calls is %+v, want no step and no count", f)
	}

	if rows := s.rawRows(t, "mfa_totp_attempts"); len(rows) != 0 {
		t.Fatalf("the refused calls left attempts: %v", rows)
	}
}

// mustActiveFactor makes tot-1 the active factor of the person prn-1.
func (s *mfaStore) mustActiveFactor(t *testing.T, now time.Time) {
	t.Helper()

	f := stepup.TOTP{
		ID: "tot-1", PersonID: "prn-1", Sealed: []byte("sealed"), Pending: true, PendingUntil: now.Add(time.Hour),
		LastStep: 0, Failures: 0, LockedUntil: time.Time{}, Disabled: false,
		SignInFailures: 0, SignInLockedUntil: time.Time{},
	}

	if err := s.EnrollTOTP(t.Context(), f, mfaEntry("person:enroll-totp", "totp:tot-1")); err != nil {
		t.Fatalf("enroll: %v", err)
	}

	confirm := mfaEntry("person:confirm-totp", "totp:tot-1")

	if err := s.ConfirmTOTP(t.Context(), "prn-1", "tot-1", now, confirm); err != nil {
		t.Fatalf("confirm: %v", err)
	}
}

// entriesOf returns the count of the entries of the action in the scope
// @server.
func (s *mfaStore) entriesOf(t *testing.T, action string) int {
	t.Helper()

	listing, err := s.List(t.Context(), audit.ServerScope, audit.Page{Size: audit.MaxPageSize, Before: 0})
	if err != nil {
		t.Fatalf("list the entries: %v", err)
	}

	n := 0

	for i := range listing.Entries {
		if listing.Entries[i].Action == action {
			n++
		}
	}

	return n
}

// TestMFAAdapterRefusesHostilePending sends hostile pending sign-ins and a
// hostile session straight to the adapter, as if the service and the domain
// constructor had not checked them. Each is refused, and no row changes.
func TestMFAAdapterRefusesHostilePending(t *testing.T) {
	t.Parallel()

	s := openMFA(t, mfaBase(t))
	s.mustPerson(t)

	now := time.Date(2026, time.November, 25, 9, 0, 0, 0, time.UTC)
	good := mfa.Pending{
		CreatedAt: now, ExpiresAt: now.Add(mfa.PendingLifetime), FirstAt: now, ID: "psi-1", PersonID: "prn-1",
		Method: mfa.FirstPassword, SourceIP: "192.0.2.1", UserAgent: "agent", Failures: 0, EnrollsOnly: false,
	}

	hostile := map[string]func(p *mfa.Pending){
		"an ID with no prefix":                  func(p *mfa.Pending) { p.ID = "x-1" },
		"a user agent with a control character": func(p *mfa.Pending) { p.UserAgent = "agent\r\nX-Injected: 1" },
	}

	for name, change := range hostile {
		p := good
		change(&p)

		err := s.CreatePending(t.Context(), p, mfa.DigestOf([]byte(name)))
		if !errors.Is(err, mfa.ErrInvalid) {
			t.Errorf("a pending sign-in with %s: err = %v, want ErrInvalid", name, err)
		}
	}

	if rows := s.rawRows(t, "mfa_pending_sign_ins"); len(rows) != 0 {
		t.Fatalf("the refused pending sign-ins left rows: %v", rows)
	}

	// A session that fails its Validate, in a completion of a live pending
	// sign-in.
	d := mfa.DigestOf([]byte("pending-secret"))

	if err := s.CreatePending(t.Context(), good, d); err != nil {
		t.Fatalf("create the pending sign-in: %v", err)
	}

	ss := session.Session{
		CreatedAt: now, LastSeenAt: now, AuthTime: now, EndedAt: time.Time{}, ID: "x-1", PrincipalID: "prn-1",
		Provider: "local", EndReason: "", SourceIP: "192.0.2.1", UserAgent: "agent", Generation: 0,
	}

	c, err := mfa.NewCompletion(ss, session.Digest{1}, mfaEntry("person:sign-in", "session:x-1"))
	if err != nil {
		t.Fatalf("make the completion: %v", err)
	}

	if _, err = s.CompletePending(t.Context(), d, now, c); !errors.Is(err, session.ErrInvalid) {
		t.Fatalf("a completion with a session ID with no prefix: err = %v, want session.ErrInvalid", err)
	}

	if _, err = s.PendingByDigest(t.Context(), d, now); err != nil {
		t.Fatalf("the refused completion ended the pending sign-in: %v", err)
	}

	// A valid session of another person than the pending sign-in.
	other := ss
	other.ID = "ses-1"
	other.PrincipalID = "prn-2"

	c, err = mfa.NewCompletion(other, session.Digest{1}, mfaEntry("person:sign-in", "session:ses-1"))
	if err != nil {
		t.Fatalf("make the completion of another person: %v", err)
	}

	if _, err := s.CompletePending(t.Context(), d, now, c); !errors.Is(err, mfa.ErrInvalid) {
		t.Fatalf("a completion with a session of another person: err = %v, want ErrInvalid", err)
	}

	if _, err := s.PendingByDigest(t.Context(), d, now); err != nil {
		t.Fatalf("the completion of another person ended the pending sign-in: %v", err)
	}
}

// TestMFAAdapterRefusesHostileStoredPending writes pending sign-ins that the
// CHECK clauses of the table accept but Pending.Validate refuses, with a
// second handle, as if the write path had not checked them. The read of each
// fails with ErrInvalid.
func TestMFAAdapterRefusesHostileStoredPending(t *testing.T) {
	t.Parallel()

	s := openMFA(t, mfaBase(t))
	s.mustPerson(t)

	now := time.Date(2026, time.November, 25, 9, 0, 0, 0, time.UTC)
	created := now.UnixMilli()
	expires := now.Add(mfa.PendingLifetime).UnixMilli()

	cases := []struct {
		name      string
		id        string
		userAgent string
		failures  int
		expiresMs int64
	}{
		{name: "an ID with a line break", id: "psi-1\n", userAgent: "agent", failures: 0, expiresMs: expires},
		{
			name: "a user agent with a line break", id: "psi-1", userAgent: "agent\r\nX: 1", failures: 0,
			expiresMs: expires,
		},
		{
			name: "a lifetime above PendingLifetime", id: "psi-1", userAgent: "agent", failures: 0,
			expiresMs: now.Add(mfa.PendingLifetime + time.Millisecond).UnixMilli(),
		},
		{
			name: "a failure count above the limit", id: "psi-1", userAgent: "agent",
			failures: mfa.PendingMaxFailures + 1, expiresMs: expires,
		},
		{
			name: "a negative failure count", id: "psi-1", userAgent: "agent", failures: -1, expiresMs: expires,
		},
	}

	// The CHECK clause on the failure count refuses the two failure-count rows
	// at the write, so this test drops it in its own database. The adapter must
	// refuse those rows on its own. TestMFASchemaRefusesHostileRows tests the
	// clause.
	err := s.execRaw(t, "ALTER TABLE mfa_pending_sign_ins DROP CONSTRAINT mfa_pending_sign_ins_failures_check")
	if err != nil {
		t.Fatalf("drop the CHECK clause on the failure count: %v", err)
	}

	for _, c := range cases {
		d := mfa.DigestOf([]byte(c.name))

		err := s.execRaw(t, "INSERT INTO mfa_pending_sign_ins (digest, id, person_id, method, source_ip, user_agent, "+
			"first_at_ms, failures, created_at_ms, expires_at_ms) VALUES ($1, $2, 'prn-1', 'password', '192.0.2.1', $3, "+
			"$4, $5, $6, $7)", d.String(), c.id, c.userAgent, created, c.failures, created, c.expiresMs)
		if err != nil {
			t.Fatalf("%s: write the row: %v", c.name, err)
		}

		if _, err := s.PendingByDigest(t.Context(), d, now); !errors.Is(err, mfa.ErrInvalid) {
			t.Errorf("a read of a pending sign-in with %s: err = %v, want ErrInvalid", c.name, err)
		}
	}
}

// TestMFASchemaRefusesHostileRows writes hostile rows with a second
// connection, as if the adapter had not checked them. The CHECK clauses and
// the foreign keys of the schema refuse each of them, so the schema is a layer
// of its own.
func TestMFASchemaRefusesHostileRows(t *testing.T) {
	t.Parallel()

	s := openMFA(t, mfaBase(t))
	s.mustPerson(t)

	// The attempt rows need a factor for their foreign key.
	if err := s.execRaw(t, baseFactorInsert, []byte("sealed")); err != nil {
		t.Fatalf("insert the factor of the attempt rows: %v", err)
	}

	// A valid row of each table, so that a refused row of a case is refused by
	// its CHECK clause and not by a column that the case did not set.
	valid := []struct {
		query string
		args  []any
	}{
		{query: hostilePendingRow, args: []any{strings.Repeat("b", 64), "psi-valid", "", "", int64(1)}},
		{query: hostileAttemptRow, args: []any{"tra-valid", 0, int64(1), int64(2), nil}},
	}
	for _, v := range valid {
		if err := s.execRaw(t, v.query, v.args...); err != nil {
			t.Fatalf("a valid row: %v", err)
		}
	}

	for _, c := range hostileSchemaRows() {
		err := s.execRaw(t, c.query, c.args...)
		if err == nil {
			t.Errorf("the schema accepts %s", c.name)

			continue
		}

		pgErr, ok := errors.AsType[*pgconn.PgError](err)
		if !ok || pgErr == nil {
			t.Errorf("%s: err = %v, want a PostgreSQL error with SQLSTATE %s", c.name, err, c.state)

			continue
		}

		if pgErr.Code != c.state {
			t.Errorf("%s: SQLSTATE = %s (%v), want %s", c.name, pgErr.Code, err, c.state)
		}
	}
}

// The rows of hostileSchemaRows that test one CHECK clause each. Each other
// value of a row is valid, so that only the clause of the case can refuse it.
const (
	baseFactorInsert  = "INSERT INTO mfa_totp_factors (id, person_id, sealed) VALUES ('tot-base', 'prn-1', $1)"
	hostilePendingRow = "INSERT INTO mfa_pending_sign_ins (digest, id, person_id, method, source_ip, user_agent, " +
		"first_at_ms, created_at_ms, expires_at_ms) VALUES ($1, $2, 'prn-1', 'password', $3, $4, $5, 1, 2)"
	hostileAttemptRow = "INSERT INTO mfa_totp_attempts (id, person_id, totp_id, count, at_ms, expires_at_ms, " +
		"consumed_at_ms) VALUES ($1, 'prn-1', 'tot-base', $2, $3, $4, $5)"
)

// schemaRow is one hostile row of TestMFASchemaRefusesHostileRows and the
// SQLSTATE that the schema gives for it.
type schemaRow struct {
	name  string
	query string
	args  []any
	state string
}

// hostileSchemaRows returns the hostile rows of TestMFASchemaRefusesHostileRows.
func hostileSchemaRows() []schemaRow {
	// The wanted SQLSTATE is part of each case: a typo or a missing table
	// gives another code and fails the test.
	const (
		checkViolation      = "23514"
		foreignKeyViolation = "23503"
		pendingRow          = hostilePendingRow
		attemptRow          = hostileAttemptRow
	)

	return []schemaRow{
		{
			name:  "a recovery code digest that is not hex",
			query: "INSERT INTO mfa_recovery_codes (person_id, digest) VALUES ($1, $2)",
			args:  []any{"prn-1", strings.Repeat("Z", 64)},
			state: checkViolation,
		},
		{
			name:  "a recovery code digest of a plain code",
			query: "INSERT INTO mfa_recovery_codes (person_id, digest) VALUES ($1, $2)",
			args:  []any{"prn-1", "ABCD-EFGH-IJKL-MNOP"},
			state: checkViolation,
		},
		{
			name: "a factor ID with no prefix",
			query: "INSERT INTO mfa_totp_factors (id, person_id, sealed, pending, pending_until_ms) " +
				"VALUES ($1, $2, $3, TRUE, 1)",
			args:  []any{"x-1", "prn-1", []byte("sealed")},
			state: checkViolation,
		},
		{
			name: "an empty sealed secret",
			query: "INSERT INTO mfa_totp_factors (id, person_id, sealed, pending, pending_until_ms) " +
				"VALUES ($1, $2, $3, TRUE, 1)",
			args:  []any{"tot-1", "prn-1", []byte{}},
			state: checkViolation,
		},
		{
			name:  "a failure count above the disable limit",
			query: "INSERT INTO mfa_totp_factors (id, person_id, sealed, failures) VALUES ($1, $2, $3, $4)",
			args:  []any{"tot-failures", "prn-1", []byte("sealed"), stepup.TOTPDisableLimit + 1},
			state: checkViolation,
		},
		{
			name:  "a sign-in count above the sign-in limit",
			query: "INSERT INTO mfa_totp_factors (id, person_id, sealed, sign_in_failures) VALUES ($1, $2, $3, $4)",
			args:  []any{"tot-sign-in", "prn-1", []byte("sealed"), stepup.TOTPSignInMaxFailures + 1},
			state: checkViolation,
		},
		{
			name: "a pending sign-in with a method that is not on the list",
			query: "INSERT INTO mfa_pending_sign_ins (digest, id, person_id, method, first_at_ms, created_at_ms, " +
				"expires_at_ms) VALUES ($1, 'psi-1', 'prn-1', 'saml', 1, 1, 2)",
			args:  []any{strings.Repeat("a", 64)},
			state: checkViolation,
		},
		{
			name: "a pending sign-in with a failure count above the limit",
			query: "INSERT INTO mfa_pending_sign_ins (digest, id, person_id, method, first_at_ms, failures, " +
				"created_at_ms, expires_at_ms) VALUES ($1, 'psi-1', 'prn-1', 'password', 1, $2, 1, 2)",
			args:  []any{strings.Repeat("a", 64), mfa.PendingMaxFailures + 1},
			state: checkViolation,
		},
		{
			name: "a pending sign-in with a negative failure count",
			query: "INSERT INTO mfa_pending_sign_ins (digest, id, person_id, method, first_at_ms, failures, " +
				"created_at_ms, expires_at_ms) VALUES ($1, 'psi-1', 'prn-1', 'password', 1, -1, 1, 2)",
			args:  []any{strings.Repeat("a", 64)},
			state: checkViolation,
		},
		{
			name: "a pending sign-in that expires before it is made",
			query: "INSERT INTO mfa_pending_sign_ins (digest, id, person_id, method, first_at_ms, created_at_ms, " +
				"expires_at_ms) VALUES ($1, 'psi-1', 'prn-1', 'password', 1, 5, 2)",
			args:  []any{strings.Repeat("a", 64)},
			state: checkViolation,
		},
		{
			name: "a pending sign-in of a person that is absent",
			query: "INSERT INTO mfa_pending_sign_ins (digest, id, person_id, method, first_at_ms, created_at_ms, " +
				"expires_at_ms) VALUES ($1, 'psi-1', 'prn-absent', 'password', 1, 1, 2)",
			args:  []any{strings.Repeat("a", 64)},
			state: foreignKeyViolation,
		},
		{
			name:  "a pending sign-in ID with no prefix",
			query: pendingRow,
			args:  []any{strings.Repeat("a", 64), "x-1", "", "", int64(1)},
			state: checkViolation,
		},
		{
			name:  "a pending sign-in ID that is too long",
			query: pendingRow,
			args:  []any{strings.Repeat("a", 64), "psi-" + strings.Repeat("a", 125), "", "", int64(1)},
			state: checkViolation,
		},
		{
			name:  "a pending sign-in source address that is too long",
			query: pendingRow,
			args:  []any{strings.Repeat("a", 64), "psi-1", strings.Repeat("1", 129), "", int64(1)},
			state: checkViolation,
		},
		{
			name:  "a pending sign-in user agent that is too long",
			query: pendingRow,
			args:  []any{strings.Repeat("a", 64), "psi-1", "", strings.Repeat("a", 513), int64(1)},
			state: checkViolation,
		},
		{
			name:  "a pending sign-in with a negative first time",
			query: pendingRow,
			args:  []any{strings.Repeat("a", 64), "psi-1", "", "", int64(-1)},
			state: checkViolation,
		},
		{
			name:  "a pending sign-in digest that is not hex",
			query: pendingRow,
			args:  []any{strings.Repeat("Z", 64), "psi-1", "", "", int64(1)},
			state: checkViolation,
		},
		{
			name: "a factor ID that is too long",
			query: "INSERT INTO mfa_totp_factors (id, person_id, sealed, pending, pending_until_ms) " +
				"VALUES ($1, $2, $3, TRUE, 1)",
			args:  []any{"tot-" + strings.Repeat("a", 125), "prn-1", []byte("sealed")},
			state: checkViolation,
		},
		{
			name: "a sealed secret above 4096 bytes",
			query: "INSERT INTO mfa_totp_factors (id, person_id, sealed, pending, pending_until_ms) " +
				"VALUES ($1, $2, $3, TRUE, 1)",
			args:  []any{"tot-large", "prn-1", make([]byte, 4097)},
			state: checkViolation,
		},
		{
			name:  "a negative pending end",
			query: "INSERT INTO mfa_totp_factors (id, person_id, sealed, pending_until_ms) VALUES ($1, $2, $3, $4)",
			args:  []any{"tot-pending", "prn-1", []byte("sealed"), int64(-1)},
			state: checkViolation,
		},
		{
			name:  "a negative last step",
			query: "INSERT INTO mfa_totp_factors (id, person_id, sealed, last_step) VALUES ($1, $2, $3, $4)",
			args:  []any{"tot-step", "prn-1", []byte("sealed"), int64(-1)},
			state: checkViolation,
		},
		{
			name:  "a negative failure count",
			query: "INSERT INTO mfa_totp_factors (id, person_id, sealed, failures) VALUES ($1, $2, $3, $4)",
			args:  []any{"tot-failures", "prn-1", []byte("sealed"), -1},
			state: checkViolation,
		},
		{
			name:  "a negative lock end",
			query: "INSERT INTO mfa_totp_factors (id, person_id, sealed, locked_until_ms) VALUES ($1, $2, $3, $4)",
			args:  []any{"tot-lock", "prn-1", []byte("sealed"), int64(-1)},
			state: checkViolation,
		},
		{
			name:  "a negative sign-in count",
			query: "INSERT INTO mfa_totp_factors (id, person_id, sealed, sign_in_failures) VALUES ($1, $2, $3, $4)",
			args:  []any{"tot-sign-in", "prn-1", []byte("sealed"), -1},
			state: checkViolation,
		},
		{
			name: "a negative sign-in lock end",
			query: "INSERT INTO mfa_totp_factors (id, person_id, sealed, sign_in_locked_until_ms) " +
				"VALUES ($1, $2, $3, $4)",
			args:  []any{"tot-sign-in-lock", "prn-1", []byte("sealed"), int64(-1)},
			state: checkViolation,
		},
		{
			name:  "an attempt ID with no prefix",
			query: attemptRow,
			args:  []any{"x-1", 0, int64(1), int64(2), nil},
			state: checkViolation,
		},
		{
			name:  "an attempt ID that is too long",
			query: attemptRow,
			args:  []any{"tra-" + strings.Repeat("a", 125), 0, int64(1), int64(2), nil},
			state: checkViolation,
		},
		{
			name:  "an attempt with a negative count",
			query: attemptRow,
			args:  []any{"tra-1", -1, int64(1), int64(2), nil},
			state: checkViolation,
		},
		{
			name:  "an attempt with a negative time",
			query: attemptRow,
			args:  []any{"tra-1", 0, int64(-2), int64(1), nil},
			state: checkViolation,
		},
		{
			name:  "an attempt that expires before it is made",
			query: attemptRow,
			args:  []any{"tra-1", 0, int64(5), int64(2), nil},
			state: checkViolation,
		},
		{
			name:  "an attempt with a negative consume time",
			query: attemptRow,
			args:  []any{"tra-1", 0, int64(1), int64(2), int64(-1)},
			state: checkViolation,
		},
	}
}

// TestMFAReservationsEndWithTheirFactor deletes a factor with a second
// connection: the foreign key ends its reservations, so that no reservation of
// a factor that is gone stays.
func TestMFAReservationsEndWithTheirFactor(t *testing.T) {
	t.Parallel()

	s := openMFA(t, mfaBase(t))
	s.mustPerson(t)

	now := time.Date(2026, time.November, 25, 9, 0, 0, 0, time.UTC)
	f := stepup.TOTP{
		ID: "tot-1", PersonID: "prn-1", Sealed: []byte("sealed"), Pending: true, PendingUntil: now.Add(time.Hour),
		LastStep: 0, Failures: 0, LockedUntil: time.Time{}, Disabled: false,
		SignInFailures: 0, SignInLockedUntil: time.Time{},
	}

	if err := s.EnrollTOTP(t.Context(), f, mfaEntry("person:enroll-totp", "totp:tot-1")); err != nil {
		t.Fatalf("enroll: %v", err)
	}

	confirm := mfaEntry("person:confirm-totp", "totp:tot-1")

	if err := s.ConfirmTOTP(t.Context(), "prn-1", "tot-1", now, confirm); err != nil {
		t.Fatalf("confirm: %v", err)
	}

	attempt, lockout := mfaEntry("person:totp-attempt", "totp:tot-1"), mfaEntry("person:totp-lockout", "totp:tot-1")

	if _, err := s.BeginTOTPAttempt(t.Context(), "prn-1", now, attempt, lockout); err != nil {
		t.Fatalf("begin: %v", err)
	}

	if len(s.rawRows(t, "mfa_totp_attempts")) == 0 {
		t.Fatal("no reservation row")
	}

	if err := s.execRaw(t, "DELETE FROM mfa_totp_factors WHERE id = $1", "tot-1"); err != nil {
		t.Fatalf("delete the factor: %v", err)
	}

	if rows := s.rawRows(t, "mfa_totp_attempts"); len(rows) != 0 {
		t.Fatalf("reservations of a deleted factor stay: %v", rows)
	}
}

var (
	_ mfatest.Store        = (*mfaStore)(nil)
	_ stepuptest.TOTPStore = (*mfaStore)(nil)
	_ session.Store        = (*mfaStore)(nil)
)
