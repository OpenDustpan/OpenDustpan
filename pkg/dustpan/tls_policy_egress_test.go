package dustpan_test

import (
	"context"
	"crypto/tls"
	"crypto/x509"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"testing"

	"opendustpan.org/opendustpan/internal/cli"
	"opendustpan.org/opendustpan/internal/egress/egresshttp"
	"opendustpan.org/opendustpan/pkg/dustpan"
	"opendustpan.org/opendustpan/pkg/egress"
	"opendustpan.org/opendustpan/pkg/notify"
	"opendustpan.org/opendustpan/pkg/setting"
	"opendustpan.org/opendustpan/pkg/setting/settingtest"
	"opendustpan.org/opendustpan/pkg/tlspolicy"
)

type localWebhook struct {
	client *http.Client
	url    string
	result chan error
}

func (*localWebhook) Kind() notify.SinkKind { return notify.SinkWebhook }

func (w *localWebhook) Send(ctx context.Context, _ notify.Message) error {
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, w.url, http.NoBody)
	if err != nil {
		return fmt.Errorf("new webhook request: %w", err)
	}
	resp, err := w.client.Do(req)
	w.result <- err
	if err != nil {
		return fmt.Errorf("%w: %w", notify.ErrTemporary, err)
	}
	if err := resp.Body.Close(); err != nil {
		return fmt.Errorf("close response: %w", err)
	}
	return nil
}

func TestServerEgressUsesPolicy(t *testing.T) {
	t.Parallel()
	checkServerEgress(t, "flag", tls.VersionTLS12)
}

func TestEgressTLSPolicyShowsInSettings(t *testing.T) {
	t.Parallel()
	checkServerEgress(t, "default", tls.VersionTLS12)
	checkServerEgress(t, "flag", tls.VersionTLS12)
}

func checkServerEgress(t *testing.T, source string, version uint16) {
	t.Helper()
	receiver := httptest.NewUnstartedServer(
		http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusNoContent) }),
	)
	receiver.TLS = &tls.Config{MinVersion: version, MaxVersion: version}
	receiver.StartTLS()
	t.Cleanup(receiver.Close)
	roots := x509.NewCertPool()
	roots.AddCert(receiver.Certificate())
	result := make(chan error, 1)
	build := func(p tlspolicy.Policy) notify.Sender {
		c := egresshttp.ClientWith(
			egress.Rules{Allow: nil, LoopbackForTests: true},
			egress.NoRedirect,
			egress.HTTPSOnly,
			egresshttp.Options{RootCAs: roots, Resolver: nil, TLS: p},
		)
		t.Cleanup(c.CloseIdleConnections)
		return &localWebhook{client: c, url: receiver.URL, result: result}
	}
	static := settingtest.StaticMap{}
	var keys []string
	var key string
	if source == "flag" {
		key = receiver.Listener.Addr().String()
		static["tls.tls12Destinations"] = setting.StaticValue{
			Source: setting.SourceFlag,
			Value:  key,
			By:     "--tls12-destinations",
		}
		keys = []string{key}
	}
	st := openSinkDatabase(t)
	f := startSinkServer(
		t,
		st,
		dustpan.WithSinkStore(st.NotificationSinks()),
		dustpan.WithSettings(st.SettingStore(), cli.SettingDeclarations(), static),
		dustpan.WithTLSPolicy(policyOf(t, false, keys...)),
		dustpan.WithWebhookFactoryForTest(build),
	)
	doc, _ := readSettings(t, f.server.URL)
	all := itemOf(t, doc, "tls.allowTLS12")
	dest := itemOf(t, doc, "tls.tls12Destinations")
	enabled, ok := all.Value.(bool)
	if !ok || enabled || all.Source != "default" || dest.Value != key || dest.Source != source {
		t.Fatalf("unexpected settings %+v and %+v", all, dest)
	}
	checkWebhookResult(t, f, result, source)
}

func checkWebhookResult(t *testing.T, f fixture, result <-chan error, source string) {
	t.Helper()
	allow := source == "flag"
	var made, res sinkWire
	created := f.doInto(
		t,
		http.MethodPost,
		sinkBase,
		`{"kind":"webhook","name":"Ops","target":"https://hooks.example.invalid/dustpan"}`,
		&made,
	)
	if created != http.StatusCreated {
		t.Fatalf("create webhook = %d", created)
	}
	code := f.doInto(t, http.MethodPost, sinkBase+"/"+made.ID+"/test", "", &res)
	if code != http.StatusOK || res.Delivered != allow {
		t.Fatalf("send = %d %+v, want delivered %v", code, res, allow)
	}
	select {
	case err := <-result:
		if allow && err != nil || !allow && !errors.Is(err, tlspolicy.ErrVersionRefused) {
			t.Fatalf("unexpected webhook error: %v", err)
		}
	default:
		t.Fatal("webhook did not run")
	}
}
