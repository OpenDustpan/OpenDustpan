package registry_test

import (
	"net/http"
	"strings"
	"testing"

	"opendustpan.org/opendustpan/internal/bodygate"
	"opendustpan.org/opendustpan/internal/errcode"
	"opendustpan.org/opendustpan/internal/registry/service"
	"opendustpan.org/opendustpan/pkg/audit"
	"opendustpan.org/opendustpan/pkg/identity"
	"opendustpan.org/opendustpan/pkg/registry"
)

// holdPluginSpools opens n downloads of the archive of p through the service
// and keeps them open until the test ends, so they hold n spool slots.
func holdPluginSpools(t *testing.T, p publishedPlugin, n int) []*service.PluginArchive {
	t.Helper()

	var (
		by     audit.Entry
		reader identity.Principal
	)

	by.Channel = audit.ChannelAPI
	reader.Subject = "reader"

	caller := &service.Caller{Principal: reader, By: by}
	req := service.PluginRequest{
		Namespace: "acme", Name: pluginName, Version: providerVersion, OS: "linux", Arch: "amd64",
	}

	held := make([]*service.PluginArchive, 0, n)

	for i := range n {
		ref, err := p.f.service.ResolvePluginArchive(t.Context(), caller, req)
		if err != nil {
			t.Fatalf("resolve %d: %v", i+1, err)
		}

		archive, err := p.f.service.StreamPluginArchive(t.Context(), caller, ref)
		if err != nil {
			t.Fatalf("stream %d: %v", i+1, err)
		}

		t.Cleanup(func() {
			if closeErr := archive.Close(); closeErr != nil {
				t.Errorf("close: %v", closeErr)
			}
		})

		held = append(held, archive)
	}

	return held
}

// checkSpoolsBusyAnswer checks the 503 of a download over the spool bound: the
// Retry-After of a full body budget, the code with its wait argument, the text
// that names the setting, and no archive byte.
func checkSpoolsBusyAnswer(t *testing.T, p publishedPlugin, got response) {
	t.Helper()

	wantCode(t, "download over the spool bound", got, http.StatusServiceUnavailable)

	if ra := got.header.Get("Retry-After"); ra != bodygate.RetryAfterSeconds {
		t.Errorf("Retry-After = %q, want %q, the wait of a full body budget", ra, bodygate.RetryAfterSeconds)
	}

	for _, want := range []string{
		errcode.RegistrySpoolsBusy, `"retryAfterSeconds":1`, registry.ErrSpoolsBusy.Error(), "--max-plugin-spools",
	} {
		if !strings.Contains(got.body, want) {
			t.Errorf("body %q lacks %q", got.body, want)
		}
	}

	if strings.Contains(got.body, string(p.archive)) {
		t.Error("the refusal holds archive bytes")
	}
}

// spoolDenials counts the denied entries of reader in the installation scope
// with the reason of a download over the spool bound.
func spoolDenials(t *testing.T, p publishedPlugin) int {
	t.Helper()

	page, err := p.f.store.List(t.Context(), audit.ServerScope, audit.Page{Size: 100, Before: 0})
	if err != nil {
		t.Fatalf("list audit: %v", err)
	}

	denied := 0

	for i := range page.Entries {
		e := page.Entries[i]
		if e.Outcome == audit.OutcomeDenied && e.Subject == "reader" &&
			strings.HasPrefix(e.Reason, "plugin download capacity is in use (max-plugin-spools)") {
			denied++
		}
	}

	return denied
}

// TestPluginRoutes_SpoolsBusy proves the answer of the download route when all
// download spools of the server are in use: 503 with Retry-After, the code
// registry.spools-busy and the text that names the setting, no archive byte,
// and a denied entry in the installation scope. A closed download frees its
// slot, and the next download gets the archive. It fails when the 503 branch
// of the handler is removed (the answer is then 500 with no Retry-After).
func TestPluginRoutes_SpoolsBusy(t *testing.T) {
	t.Parallel()

	p := newPublishedPlugin(t)
	held := holdPluginSpools(t, p, service.DefaultMaxPluginSpools)

	got := p.f.call(t, "reader", http.MethodGet, p.target, nil)
	checkSpoolsBusyAnswer(t, p, got)

	if denied := spoolDenials(t, p); denied != 1 {
		t.Errorf("denied spool entries in the installation scope = %d, want 1", denied)
	}

	if closeErr := held[0].Close(); closeErr != nil {
		t.Fatalf("close: %v", closeErr)
	}

	got = p.f.call(t, "reader", http.MethodGet, p.target, nil)
	wantCode(t, "download after a slot is free", got, http.StatusOK)

	if got.body != string(p.archive) {
		t.Errorf("body is %d bytes, want the %d bytes of the archive", len(got.body), len(p.archive))
	}
}

// TestPluginSpoolsBusy_Answer proves that a repeated refusal, whose entry the
// denial limiter holds back, gets the same answer: 503, Retry-After and the
// code with the text of the sentinel.
func TestPluginSpoolsBusy_Answer(t *testing.T) {
	t.Parallel()

	p := newPublishedPlugin(t)
	holdPluginSpools(t, p, service.DefaultMaxPluginSpools)

	for range 3 {
		checkSpoolsBusyAnswer(t, p, p.f.call(t, "reader", http.MethodGet, p.target, nil))
	}

	// The limiter writes the entry of the first refusal of the window only.
	if denied := spoolDenials(t, p); denied != 1 {
		t.Errorf("denied spool entries in the installation scope = %d, want 1", denied)
	}
}
