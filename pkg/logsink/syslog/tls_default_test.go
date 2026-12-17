package syslog_test

import (
	"crypto/tls"
	"strings"
	"testing"
	"time"

	"opendustpan.org/opendustpan/pkg/logsink"
	"opendustpan.org/opendustpan/pkg/logsink/syslog"
)

func TestSyslogTLSDefault(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name             string
		version, minimum uint16
		allow            bool
	}{
		{"default", tls.VersionTLS12, 0, false},
		{"floor", tls.VersionTLS11, tls.VersionTLS10, false},
		{"raise to 1.2", tls.VersionTLS12, tls.VersionTLS10, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			server, roots := selfSigned(t)
			server.MinVersion, server.MaxVersion = tc.version, tc.version
			r := listenStream(t, server)
			cfg := config(syslog.TLS, r.addr)
			if tc.minimum != 0 {
				cfg.TLSConfig = &tls.Config{RootCAs: roots, MinVersion: tc.minimum}
			}
			sink := testSink(t, cfg, r).Sink
			closeOnCleanup(t, sink)
			rec := logsink.Record{Time: time.Unix(0, 0), Level: logsink.LevelInfo, Message: "check", Attrs: nil}
			err := sink.Write(t.Context(), []logsink.Record{rec})
			if tc.allow {
				if err != nil {
					t.Fatal(err)
				}
				return
			}
			if err == nil || !strings.Contains(err.Error(), "protocol version") {
				t.Fatalf("want version refusal, got %v", err)
			}
		})
	}
}
