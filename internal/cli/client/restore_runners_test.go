package client_test

import (
	"bytes"
	"strings"
	"testing"

	"opendustpan.org/opendustpan/internal/cli/client"
)

// TestRestorePrintsTheRunners proves that the command prints what the restore
// did with the runners and the join tokens of the backup, and the next step
// when some came back active. The test sets the admin token, so it cannot run
// in parallel.
func TestRestorePrintsTheRunners(t *testing.T) {
	t.Setenv(client.AdminTokenEnvVar, "test-token")

	const (
		ended = "not brought back from the backup: 1 runners (retired), 2 runner keys (the key from before stays), " +
			"6 runners (still drained), 3 join tokens"
		active = "active again from the backup: 4 runners, 5 open join tokens\nRetire the runners and revoke " +
			"the join tokens that ended after the backup now."
	)

	cases := []struct {
		name, more string
		want, not  []string
	}{
		{name: "no runners", more: "", want: nil, not: []string{"join tokens"}},
		{
			name: "ended", want: []string{ended}, not: []string{"active again"},
			more: `,"runners":{"retiredRunners":1,"keptRunnerKeys":2,"drainingRunners":6,` +
				`"endedJoinTokens":3,"activeRunners":0,"openJoinTokens":0}`,
		},
		{
			name: "active", want: []string{active}, not: []string{"not brought back"},
			more: `,"runners":{"retiredRunners":0,"keptRunnerKeys":0,"drainingRunners":0,` +
				`"endedJoinTokens":0,"activeRunners":4,"openJoinTokens":5}`,
		},
		{
			name: "notifications", not: []string{"join tokens"},
			want: []string{
				"not sent again: 2 deliveries and 3 notifications with no delivery that waited in the backup",
			},
			more: `,"notifications":{"waitingDeliveries":2,"unroutedNotifications":3}`,
		},
	}

	for _, tc := range cases {
		srv := serveRestoreAnswer(t, "succeeded", tc.more)

		var stdout, stderr bytes.Buffer

		err := client.RestoreCommand(
			t.Context(),
			[]string{"--server", srv.URL, "--backup", "bkp-aaa"},
			&stdout,
			&stderr,
		)
		if err != nil {
			t.Fatalf("%s: restore = %v", tc.name, err)
		}

		for _, want := range tc.want {
			if !strings.Contains(stdout.String(), want) {
				t.Errorf("%s: the output lacks %q:\n%s", tc.name, want, stdout.String())
			}
		}

		for _, not := range tc.not {
			if strings.Contains(stdout.String(), not) {
				t.Errorf("%s: the output holds %q:\n%s", tc.name, not, stdout.String())
			}
		}
	}
}
