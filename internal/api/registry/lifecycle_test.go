package registry_test

import (
	"net/http"
	"strings"
	"testing"
)

const lifecyclePath = base + "/releases/plugin/" + pluginName + "/" + providerVersion

func TestRegistryYankRevoke(t *testing.T) {
	t.Parallel()
	p := newPublishedPlugin(t)
	reason := []byte(`{"reason":"unsafe"}`)
	for _, op := range []string{"deprecate", "yank", "revoke"} {
		path := lifecyclePath + "/" + op
		wantCode(t, "reader", p.f.call(t, "reader", http.MethodPost, path, reason), http.StatusForbidden)
		wantCode(
			t,
			"long reason",
			p.f.call(t, "admin", http.MethodPost, path, js(t, map[string]string{"reason": strings.Repeat("x", 501)})),
			http.StatusBadRequest,
		)
		for range 2 {
			wantCode(t, op, p.f.call(t, "admin", http.MethodPost, path, reason), http.StatusNoContent)
		}
		got := p.f.call(t, "reader", http.MethodGet, p.target, nil)
		if op != "revoke" {
			wantCode(t, op, got, http.StatusOK)
			continue
		}
		wantCode(t, op, got, http.StatusConflict)
		if !strings.Contains(got.body, "registry.version-revoked") || !strings.Contains(got.body, providerVersion) {
			t.Fatalf("download: %s", got.body)
		}
	}
	wantCode(
		t,
		"yank revoked",
		p.f.call(t, "admin", http.MethodPost, lifecyclePath+"/yank", reason),
		http.StatusConflict,
	)
}

func TestRegistryList(t *testing.T) {
	t.Parallel()
	p := newPublishedPlugin(t)
	list := base + "/releases"
	wantCode(t, "publisher", p.f.call(t, "publisher", http.MethodGet, list, nil), http.StatusForbidden)
	got := p.f.call(t, "reader", http.MethodGet, list, nil)
	wantCode(t, "list", got, http.StatusOK)
	if !strings.Contains(got.body, pluginName) {
		t.Fatalf("list: %s", got.body)
	}
	wantCode(
		t,
		"yank",
		p.f.call(t, "admin", http.MethodPost, lifecyclePath+"/yank", []byte(`{"reason":"bad"}`)),
		http.StatusNoContent,
	)
	if got = p.f.call(t, "reader", http.MethodGet, list, nil); strings.Contains(got.body, pluginName) {
		t.Fatalf("list after yank: %s", got.body)
	}
	for _, path := range []string{lifecyclePath, list + "?include=true"} {
		got = p.f.call(t, "reader", http.MethodGet, path, nil)
		wantCode(t, path, got, http.StatusOK)
		if !strings.Contains(got.body, "retracted") || !strings.Contains(got.body, pluginName) {
			t.Fatalf("read: %s", got.body)
		}
	}
}

func TestRegistryVersionIsolation(t *testing.T) {
	t.Parallel()
	p := newPublishedPlugin(t)
	path := strings.Replace(lifecyclePath, "/acme/", "/beta/", 1)
	got := p.f.call(t, "reader", http.MethodGet, path, nil)
	wantCode(t, "other namespace", got, http.StatusNotFound)
	if !strings.Contains(got.body, "registry.not-found") {
		t.Fatalf("show unknown: %s", got.body)
	}
	otherList := strings.Replace(base, "/acme", "/beta", 1) + "/releases?include=true"
	got = p.f.call(t, "reader", http.MethodGet, otherList, nil)
	wantCode(t, "list of the other namespace", got, http.StatusOK)
	if strings.TrimSpace(got.body) != `{"releases":[]}` {
		t.Fatalf("list of the other namespace: %s", got.body)
	}
	for _, action := range []string{"deprecate", "yank", "revoke"} {
		response := p.f.call(t, "admin", http.MethodPost, path+"/"+action, []byte(`{"reason":"wrong namespace"}`))
		wantCode(t, action, response, http.StatusNotFound)
		if !strings.Contains(response.body, "registry.not-found") {
			t.Fatalf("%s unknown: %s", action, response.body)
		}
	}
	got = p.f.call(t, "reader", http.MethodGet, lifecyclePath, nil)
	wantCode(t, "unchanged", got, http.StatusOK)
	if !strings.Contains(got.body, "published") {
		t.Fatalf("release changed: %s", got.body)
	}
}
