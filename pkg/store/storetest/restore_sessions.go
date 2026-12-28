package storetest

import (
	"crypto/sha256"
	"errors"
	"slices"
	"testing"
	"time"

	"opendustpan.org/opendustpan/pkg/audit"
	"opendustpan.org/opendustpan/pkg/audit/audittest"
	"opendustpan.org/opendustpan/pkg/backup"
	"opendustpan.org/opendustpan/pkg/session"
)

// The sessions of the cases below, all of the person of createKeepSession.
const (
	// sessionEndedAfter is live in the backup and signed out after it.
	sessionEndedAfter = "ses-keep"
	// sessionEndedBefore is signed out before the backup.
	sessionEndedBefore = "ses-ended-before"
	// sessionLive is live in the backup and has no end after it.
	sessionLive = "ses-live"
	// sessionStaged starts between the stage of the backup and the swap.
	sessionStaged = "ses-staged"
)

// testReplaceRestoreEndsSessions proves that a restore that replaces the
// access tables brings no session back to life: also not a session that ended
// after the backup.
func testReplaceRestoreEndsSessions(t *testing.T, newStore RestoreFactory) {
	t.Helper()

	s := newStore(t)
	ports := keepAccessStores(t, s)
	signOut := stageBackupWithSessions(t, s, ports)

	if err := s.ApplyStaging(t.Context()); err != nil {
		t.Fatalf("apply replacing the access tables: %v", err)
	}

	wantSessionEnd(t, ports.sessions, sessionEndedAfter, session.ReasonRestore, time.Time{})
	wantSessionEnd(t, ports.sessions, sessionLive, session.ReasonRestore, time.Time{})
	wantSessionEnd(t, ports.sessions, sessionEndedBefore, session.ReasonSignOut, signOut)
	wantSessionGone(t, ports.sessions, sessionStaged)
	wantSessionEndEntry(t, s)
}

// testKeepRestoreEndsSessions proves that a restore that keeps the access
// tables ends the live sessions, also a session that started after the stage
// of the backup, and keeps the time and the reason of an earlier end.
func testKeepRestoreEndsSessions(t *testing.T, newStore RestoreFactory) {
	t.Helper()

	s := newStore(t)
	ports := keepAccessStores(t, s)
	signOut := stageBackupWithSessions(t, s, ports)

	if _, err := ports.keeper.ApplyStagingKeepingAccess(t.Context()); err != nil {
		t.Fatalf("apply keeping the access tables: %v", err)
	}

	wantSessionEnd(t, ports.sessions, sessionLive, session.ReasonRestore, time.Time{})
	wantSessionEnd(t, ports.sessions, sessionStaged, session.ReasonRestore, time.Time{})
	wantSessionEnd(t, ports.sessions, sessionEndedAfter, session.ReasonSignOut, signOut)
	wantSessionEnd(t, ports.sessions, sessionEndedBefore, session.ReasonSignOut, signOut)
	wantSessionEndEntry(t, s)
}

// testRestoreEndsNoSession proves that a restore with no console session and no
// sign-in request to end writes no audit entry about ended sessions, both when
// it replaces the access tables and when it keeps them.
func testRestoreEndsNoSession(t *testing.T, newStore RestoreFactory) {
	t.Helper()

	s := newStore(t)
	ports := keepAccessStores(t, s)
	sink, sum, files := exportPortable(t, ports.stager)

	stageKeepBackup(t, ports.stager, sink, sum, files)

	if err := s.ApplyStaging(t.Context()); err != nil {
		t.Fatalf("apply replacing the access tables: %v", err)
	}

	wantSessionEndEntries(t, s)

	stageKeepBackup(t, ports.stager, sink, sum, files)

	if _, err := ports.keeper.ApplyStagingKeepingAccess(t.Context()); err != nil {
		t.Fatalf("apply keeping the access tables: %v", err)
	}

	wantSessionEndEntries(t, s)
}

// stageBackupWithSessions makes a backup of s with three sessions, signs one
// of them out after the backup, stages the backup, and then starts another
// session. It returns the time of each sign-out.
func stageBackupWithSessions(t *testing.T, s RestoreStore, ports keepAccessPorts) time.Time {
	t.Helper()

	signOut := now().Add(time.Hour)

	seedBackupStore(t, s)
	createKeepSession(t, ports)
	startPersonSession(t, ports.sessions, sessionEndedBefore)
	startPersonSession(t, ports.sessions, sessionLive)
	signOutSession(t, ports.sessions, sessionEndedBefore, signOut)

	sink, sum, files := exportPortable(t, ports.stager)

	signOutSession(t, ports.sessions, sessionEndedAfter, signOut)
	stageKeepBackup(t, ports.stager, sink, sum, files)
	startPersonSession(t, ports.sessions, sessionStaged)

	return signOut
}

// sessionSecretDigest returns the digest of the secret of the session id.
func sessionSecretDigest(id string) session.Digest {
	return session.Digest(sha256.Sum256([]byte("secret of " + id)))
}

// startPersonSession starts the session id of the person of createKeepSession.
func startPersonSession(t *testing.T, sessions session.Store, id string) {
	t.Helper()

	ses := session.Session{
		CreatedAt: now(), LastSeenAt: now(), AuthTime: now(), EndedAt: time.Time{}, ID: id, PrincipalID: "prn-ses",
		Provider: "corp-idp", EndReason: "", SourceIP: "192.0.2.12", UserAgent: "storetest", Generation: 1,
		SignInReason: "",
	}

	entry := ServerChange(now(), "session:"+id)
	if _, err := sessions.CreateSession(t.Context(), ses, sessionSecretDigest(id), entry); err != nil {
		t.Fatalf("create session %s: %v", id, err)
	}
}

// signOutSession ends the session id at at, as a sign-out does.
func signOutSession(t *testing.T, sessions session.Store, id string, at time.Time) {
	t.Helper()

	entry := ServerChange(at, "session:"+id)
	if err := sessions.EndSession(t.Context(), id, session.ReasonSignOut, entry); err != nil {
		t.Fatalf("sign out session %s: %v", id, err)
	}
}

// wantSessionEnd proves that the session id has an end with reason. The
// time of the end is at, unless at is zero.
func wantSessionEnd(t *testing.T, sessions session.Store, id string, reason session.EndReason, at time.Time) {
	t.Helper()

	got, err := sessions.GetSession(t.Context(), id)
	if err != nil {
		t.Fatalf("get session %s: %v", id, err)
	}

	if got.EndedAt.IsZero() || got.EndReason != reason || (!at.IsZero() && !got.EndedAt.Equal(at)) {
		t.Errorf("session %s after the restore = ended %v for %q, want an end for %q", id, got.EndedAt,
			got.EndReason, reason)
	}
}

// wantSessionGone proves that the secret of the session id finds no session.
func wantSessionGone(t *testing.T, sessions session.Store, id string) {
	t.Helper()

	_, err := sessions.GetSessionByDigest(t.Context(), sessionSecretDigest(id))
	if !errors.Is(err, session.ErrNotFound) {
		t.Errorf("GetSessionByDigest of %s after the restore = %v, want %v", id, err, session.ErrNotFound)
	}
}

// wantSessionEndEntry proves that the restore wrote one audit entry for the
// two sessions and the two pending sign-ins that it ended: the request of
// seedBackupStore and the request of createKeepSession.
func wantSessionEndEntry(t *testing.T, s RestoreStore) {
	t.Helper()

	wantSessionEndEntries(t, s, "restore ended 2 console sessions and 2 pending sign-ins")
}

// wantSessionEndEntries proves that the audit entries about ended sessions
// have the objects want, and that no other one exists.
func wantSessionEndEntries(t *testing.T, s RestoreStore, want ...string) {
	t.Helper()

	log, ok := any(s).(audit.Store)
	if !ok {
		t.Fatal("the store keeps no audit log")
	}

	var objects []string

	entries := audittest.All(t, log, audit.ServerScope)
	for i := range entries {
		if entries[i].Action == backup.ActionEndedSessions {
			objects = append(objects, entries[i].Object)
		}
	}

	if !slices.Equal(objects, want) {
		t.Errorf("audit entries of the ended sessions = %q, want %q", objects, want)
	}
}
