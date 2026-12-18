package sessiontest

import (
	"testing"

	"opendustpan.org/opendustpan/pkg/session"
)

// The suites in this file test the ports of sessions that the server does
// not store and that no adapter implements yet: session.ProofVerifier and
// session.CookieSessions. Each case names one rule and is skipped until the
// adapter exists. The suites of session.Sealer, session.StateSealer and
// session.KeyStore are in sealer.go, statesealer.go and keystore.go. A case that sends
// hostile input tests one defense-in-depth layer alone, as if every other
// layer had failed.

// designOnly is the reason of each skipped case.
const designOnly = "design only: no adapter implements this port yet"

// skipCases runs one skipped subtest for each name.
func skipCases(t *testing.T, names []string) {
	t.Helper()

	for _, name := range names {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			t.Skip(designOnly)
		})
	}
}

// RunProofVerifier runs the conformance suite of a session.ProofVerifier.
// The factory returns a verifier.
func RunProofVerifier(t *testing.T, _ func(t *testing.T) session.ProofVerifier) {
	t.Helper()

	skipCases(t, []string{
		"AGoodProofGivesTheRFC7638Thumbprint",
		"TheThumbprintUsesCrvKtyXAndYOnly",
		"AGoodProofGivesItsNonce",
		// Boundary: the form, the type and the algorithm.
		"AProofLongerThanTheLimitIsMalformed",
		"AProofThatIsNotACompactJWSIsMalformed",
		"AProofOfAnotherTypeIsMalformed",
		"AProofWithAlgNoneIsMalformed",
		"AProofWithAnHMACAlgorithmIsMalformed",
		"AProofWithAnRSAAlgorithmIsMalformed",
		"AProofWithAPrivateKeyInItsJWKIsMalformed",
		"AProofWithAKeyTypeOtherThanECIsMalformed",
		"AProofWithACurveOtherThanP256IsMalformed",
		"AProofWithAPointNotOnTheCurveIsMalformed",
		"AProofWithXOrYNotOf32BytesIsMalformed",
		"AProofWithKidJkuX5uOrX5cIgnoresThemAndOpensNoURL",
		"AProofWithACritHeaderIsMalformed",
		"AProofWithB64FalseIsMalformed",
		"AProofInJSONSerializationIsMalformed",
		"AProofWithADuplicateHeaderKeyIsMalformed",
		"AProofWithADuplicateClaimIsMalformed",
		"AProofWithADERSignatureIsMalformed",
		"AProofWithNoNonceIsRefused",
		"AProofWithANonceThatDoesNotOpenIsRefused",
		"AProofWithACookieValueAsItsNonceIsRefused",
		"TheVerifierAloneRefusesAProofWithAnOldNonce",
		"TheVerifierAloneRefusesAProofWithANonceTooFarAhead",
		"AGoodProofGivesTheTimeOfItsNonce",
		"AProofWithNoJTIIsMalformed",
		"AProofWithAJTIOfLessThan128BitsIsMalformed",
		"AProofWithNoIATIsMalformed",
		// The signature.
		"AProofWithAChangedClaimHasABadSignature",
		"AProofSignedByAnotherKeyHasABadSignature",
		// Limit: the time. The nonce gives the window, the iat a far bound.
		"AProofWithAnIATMoreThan24HoursOffIsStale",
		"AProofWithAnIATTwoMinutesOffPasses",
		// The request that the proof names.
		"AProofForAnotherMethodNamesAnotherRequest",
		"AProofForAnotherPathNamesAnotherRequest",
		"AProofForAnotherOriginNamesAnotherRequest",
		"AProofWithAQueryNamesAnotherRequest",
		"AProofWithATrailingSlashNamesAnotherRequest",
		"AProofWithAnUpperCaseSchemeOrHostMatches",
		"TheHostHeaderNeverChangesTheExpectedURL",
		// Containment: the proof never reaches a log.
		"AnErrorHoldsNoPartOfTheProof",
		// The accepted risk: no list of used proofs.
		"TheSameProofPassesTwiceInsideItsWindow",
	})
}

// RunCookieSessions runs the rules of session.CookieSessions: the check of
// each request and the refresh. The factory returns a service with a clock
// that the suite sets, and stores that the suite can read.
func RunCookieSessions(t *testing.T, _ func(t *testing.T) session.CookieSessions) {
	t.Helper()

	t.Run("Authenticate", func(t *testing.T) {
		t.Parallel()
		skipCases(t, []string{
			"AGoodCookieAuthenticates",
			"NoCookieIsUnauthenticated",
			"AMalformedCookieIsUnauthenticated",
			"ARefreshValueInTheAccessCookieIsUnauthenticated",
			"AnExpiredCookieIsUnauthenticated",
			// Origin and CSRF.
			"AnotherOriginIsRefused",
			"ACrossSiteFetchIsRefused",
			"AChangeWithNoFetchMetadataAndNoOriginIsRefused",
			"AChangeWithNoCSRFValueIsRefused",
			"AChangeWithAWrongCSRFValueIsRefused",
			"ACSRFValueOfTheWrongLengthIsRefused",
			"AReadNeedsNoCSRFValue",
			"AnOriginWithCROrLFIsRefusedAndLoggedWithoutThem",
			// Authorize at use: the principal read of each request.
			"AnUnknownPrincipalIsUnauthenticated",
			"ADisabledPrincipalIsUnauthenticated",
			"APrincipalThatIsNotAPersonIsUnauthenticated",
			"AnOlderGenerationIsUnauthenticated",
			"ANewerGenerationIsUnauthenticated",
			"ABumpEndsTheNextRequest",
			"AnIssueThatRacesABumpFailsAtTheNextRequest",
			"AReplicaClockAheadCannotKeepASessionAfterABump",
			"AnIdleDeadlineThatPassedIsUnauthenticated",
			"AnAbsoluteDeadlineThatPassedIsUnauthenticated",
			"AShorterMaximumLengthAppliesAtTheNextRequest",
			"AnInactiveAccountIsUnauthenticated",
			"ADevSubjectOnAServerThatIsNotDevIsRefusedAndRecorded",
			"TheNamespaceServicePrincipalIsRefused",
			"ARequestNeverExtendsADeadline",
			"AnEnrollOnlySessionCannotCallOtherRoutes",
			"AnEnrollOnlySessionCanEnrollReadRefreshAndSignOut",
			"NoRequestValueReachesALogWithCROrLF",
			"AStoreErrorFailsClosed",
		})
	})

	t.Run("Refresh", func(t *testing.T) {
		t.Parallel()
		skipCases(t, []string{
			"AGoodRefreshSetsBothCookies",
			"ARefreshMovesTheIdleDeadlineToNowPlusTheIdleLimit",
			"ARefreshNeverMovesTheAbsoluteDeadline",
			"ARefreshKeepsTheSignInIDTheKeyAndTheCSRFValue",
			"ARefreshKeepsTheRestriction",
			"ARefreshKeepsTheFreshTimeAndKind",
			"ARefreshSendsANewNonce",
			"AProofFromABrowserWithAClockTwoMinutesOffRefreshes",
			"AProofWithNoNonceGetsUseDPoPNonceAndNoEntry",
			"AProofWithAnOldNonceGetsUseDPoPNonceAndNoEntry",
			"TheRefreshChecksTheNonceAgainAfterTheVerifier",
			"ANonceFromAReplicaWithAClockAheadBy1SecondRefreshes",
			"EachReplicaSendsOneNonceFor5Seconds",
			"NonceRequestsDoNotUseUpTheSealBudget",
			"UseDPoPNonceAnswersCountInTheSourceBudget",
			"TwoRefreshCookiesUseTheFirstThatOpensAndMatches",
			"MoreThanTwoRefreshCookiesAreRefused",
			"TheAccessExpiryIsTheEarliestOfFiveMinutesAndTheDeadlines",
			"TheEarlierRefreshCookieStaysValidUntilItsIdleDeadline",
			// Each step, in order, refuses, sets no cookie and records.
			"AnotherOriginIsRefusedFirst",
			"NoCookieIsRefused",
			"AnAccessValueInTheRefreshCookieIsRefused",
			"NoProofIsRefused",
			"AProofOfAnotherKeyIsRefused",
			"AnUnknownPrincipalIsRefused",
			"ADisabledPrincipalIsRefused",
			"AnOlderGenerationIsRefused",
			"AnIdleDeadlineThatPassedIsRefused",
			"AnAbsoluteDeadlineThatPassedIsRefused",
			"TheSignInTimePlusTheCurrentMaximumLengthIsRefused",
			"ADevSubjectOnAServerThatIsNotDevIsRefused",
			"TheStepsRunInTheirOrder",
			"ARefusalSetsNoCookie",
			// Fail closed and record.
			"EachRefusalWritesOneEntryWithItsStep",
			"RefusalEntriesOfOneSourceAndStepAreLimitedToOneAMinute",
			"ARefusalEntryHoldsNoCookieNoProofAndNoToken",
			"AStoreErrorFailsClosed",
			// Limit.
			"ARefreshUpdatesTheActivityTimeAtMostOnceAnHour",
			"ARefreshNeverMovesTheSignInTime",
			"ARefreshWithTheAccessCookieOnlyIsRefused",
			"TheSourceBudgetRefusesARefreshFlood",
			"TheProofNeverReachesALog",
		})
	})

	t.Run("KeyBinding", func(t *testing.T) {
		t.Parallel()
		skipCases(t, []string{
			"AnIdentityProviderSignInBindsTheKeyOfItsStart",
			"APasswordSignInBindsTheKeyOfItsRequest",
			"APasswordSignInWithMFABindsTheKeyOfThePendingSignIn",
			"APasskeySignInBindsTheKeyOfItsChallenge",
			"TheDemoSignInBindsTheKeyOfItsRequest",
			"ABreakGlassSignInBindsTheKeyOfItsRequest",
			"ASignInWithNoProofIssuesNoCookie",
			"ASignInWithAnOldNonceIssuesNoCookie",
			"TheCallbackNeverReadsAKeyFromItsRequest",
			"TheIdentityProviderCallbackReceivesTheSignInRequestCookie",
			"ThePendingSignInCookieIsStrict",
			"WrongFactorsCountInTheFactorLockOfThePerson",
			"ACopiedPendingCookieStopsAtTheFactorLock",
			"AGoodFactorExpiresThePendingCookie",
			"ACopiedSignInRequestCookieCannotUseACodeTwice",
			"TheCallbackExpiresTheSignInRequestCookie",
			"TheCallbackRefusesAStateThatDoesNotMatchTheCookie",
			"TheCallbackRefusesAMissingState",
			"TheCallbackComparesTheStateDigestInConstantTime",
			"ACopiedPendingCookieAfterAGoodFactorStillNeedsTheKey",
			"AFactorStepWithNoProofIsRefused",
			"AFactorStepWithAProofOfAnotherKeyIsRefused",
			"APasskeySignInFinishWithNoProofIsRefused",
			"APasskeySignInFinishWithAProofOfAnotherKeyIsRefused",
			"AFreshStepWithNoProofIsRefused",
			"AFreshStepWithAProofOfAnotherKeyIsRefused",
			"AnEnrollmentWithNoProofIsRefused",
			"AnEnrollmentWithAProofOfAnotherKeyIsRefused",
			"AStolenCallbackURLAndRequestCookieGiveNoRefresh",
			"AFreshStepWithANewKeyKeepsTheOldThumbprint",
			"AChangeThatKeepsTheSessionKeepsTheThumbprint",
			"AnEnrollmentKeepsTheThumbprint",
			"AStolenAccessCookieAndThePasswordCannotBindANewKey",
			"TheSignInEntryRecordsTheThumbprint",
		})
	})

	t.Run("Restriction", func(t *testing.T) {
		t.Parallel()
		skipCases(t, []string{
			"APersonWithNoFactorAfterTheGraceGetsAnEnrollOnlySession",
			"AnEnrollmentBumpsAndIssuesCookiesWithNoRestriction",
			"TheFreshKindIsThePathOfTheStep",
		})
	})

	t.Run("SignOut", func(t *testing.T) {
		t.Parallel()
		skipCases(t, []string{
			"AnExpiredAccessCookieSignsOutAndEndsTheRuns",
			"ARefreshCookieAloneSignsOutAndEndsTheRuns",
			"AnOlderGenerationStillSignsOut",
			"ADisabledPrincipalCanStillSignOut",
			"NoCookieThatOpensEndsNothing",
			"AnotherOriginEndsNothing",
			"AWrongCSRFValueEndsNothing",
			"ASignOutEndsOnlyTheRunsOfItsSignIn",
			"EachCookieExpiresAtItsNameAndPath",
			"TheAnswerNeverClearsTheCookiesOfOtherHosts",
			"ASignOutDoesNotBumpTheGeneration",
		})
	})

	t.Run("Runs", func(t *testing.T) {
		t.Parallel()
		skipCases(t, []string{
			"ARunEndsAtItsIdleDeadline",
			"AReadOfTheRunMovesItsIdleDeadline",
			"TheIdleDeadlineOfARunMovesAtMostOnceAMinute",
			"ARequestOfAnotherSignInDoesNotMoveTheIdleDeadline",
			"ARunEndsAtTheAbsoluteDeadline",
			"ARunEndsAtABump",
			"ARunEndsAtASignOutOfItsSignIn",
			"ARunRecordWithAZeroDeadlineEndsTheRun",
			"ARunRecordWithASignInIDOfTheWrongFormEndsTheRun",
			"APollWithAnExpiredAccessCookieDoesNotMoveTheIdleDeadline",
		})
	})

	t.Run("Administration", func(t *testing.T) {
		t.Parallel()
		skipCases(t, []string{
			"EndSessionsNeedsPrincipalManageAReasonAndAFreshAuthentication",
			"EndSessionsBumpsAndWritesTheEntry",
			"AReasonLongerThan512BytesIsRefused",
			"AReasonThatIsNotValidUTF8IsRefused",
			"ABodyWithAnUnknownFieldIsRefused",
			"RetireAllThatIsNotABooleanIsRefused",
			"RetireAllNeedsInstallationManageSignInAndAFreshAuthentication",
			"RetireAllEndsEverySession",
			"SignOutEverywhereBumpsOnlyTheOwnGeneration",
			"ARefusedAdministrationWritesADenialEntry",
		})
	})

	t.Run("ForgeToken", func(t *testing.T) {
		t.Parallel()
		skipCases(t, []string{
			"TheTokenWorksWithAnAccessCookieOfTheSameSignIn",
			"TheTokenIsRefusedWithAnAccessCookieOfAnotherSignIn",
			"TheTokenIsRefusedWithNoAccessCookie",
			"TheTokenIsRefusedAfterABump",
			"AChangeThatKeepsTheSessionEndsTheTokenCookies",
			"TheTokenIsRefusedForAnAccountThatIsNotTheLinkedAccount",
			"ARefusedTokenCookieIsClearedAndTheActionIsOffWithTheReason",
			"TheTokenIsRefusedAfterItsExpiry",
			"TheTokenCookieEndsAtTheAbsoluteDeadline",
			"TheRefreshTokenOfTheGitHostIsDiscarded",
			"MoreThanFourTokenCookiesAreRefused",
			"ASignOutClearsEachTokenCookie",
			"TheTokenNeverReachesALogAnAuditEntryOrAnError",
		})
	})
}

// RunNoSessionAtRest runs the checks that no session and no Git host token
// reaches the database or a backup. The factory returns a server with a
// database and a backup that the suite can read.
func RunNoSessionAtRest(t *testing.T, _ func(t *testing.T) session.CookieSessions) {
	t.Helper()

	skipCases(t, []string{
		"ADatabaseDumpHoldsNoCookieValue",
		"ADatabaseDumpHoldsNoGitHostToken",
		"ADatabaseDumpHoldsNoUnwrappedSessionKey",
		"ADatabaseDumpHoldsNoSessionRow",
		"ADatabaseDumpHoldsNoNonce",
		"ADatabaseDumpHoldsNoSignInRequestAndNoPendingSignIn",
		"ABackupHoldsNoSessionKey",
		"ABackupHoldsNoCookieValueAndNoGitHostToken",
		"ARestoreMakesANewKeyRingAndEndsEverySession",
		"ACookieOfAnotherInstallationDoesNotOpen",
	})
}
