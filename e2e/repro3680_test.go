//go:build e2e

package e2e_test
import ("archive/zip";"bytes";"crypto/rand";"encoding/json";"fmt";"io";"net/http";"testing";"time"
"path/filepath";"opendustpan.org/opendustpan/e2e")

type reproCaller struct {
	t    *testing.T
	base string
}

func (r reproCaller) call(token, method, path, ctype string, body []byte) (int, string) {
	r.t.Helper()
	req, err := http.NewRequestWithContext(r.t.Context(), method, r.base+path, bytes.NewReader(body))
	if err != nil {
		r.t.Fatal(err)
	}
	req.Header.Set("Authorization", "Bearer "+token)
	if ctype != "" {
		req.Header.Set("Content-Type", ctype)
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		r.t.Fatal(err)
	}
	defer resp.Body.Close()
	raw, _ := io.ReadAll(resp.Body)
	return resp.StatusCode, string(raw)
}

func (r reproCaller) must(token, method, path, body string, want int) map[string]any {
	r.t.Helper()
	code, answer := r.call(token, method, path, "application/json", []byte(body))
	if code != want {
		r.t.Fatalf("%s %s = %d %s", method, path, code, answer)
	}
	out := map[string]any{}
	_ = json.Unmarshal([]byte(answer), &out)
	return out
}

func (r reproCaller) wait(token, path string) string {
	for range 600 {
		_, answer := r.call(token, "GET", path, "", nil)
		var d struct{ State string }
		_ = json.Unmarshal([]byte(answer), &d)
		if d.State == "succeeded" || d.State == "failed" {
			return answer
		}
		time.Sleep(100 * time.Millisecond)
	}
	r.t.Fatal("no end")
	return ""
}

func repro3680(t *testing.T, base, admin string) {
	r := reproCaller{t, base}
	const api = "/api/dustpan/v1"
	r.must(admin, "POST", "/api/server/namespaces", `{"name":"acme"}`, 201)
	r.must(admin, "POST", "/api/server/namespaces", `{"name":"victim"}`, 201)
	role := r.must(admin, "POST", "/api/server/roles", `{"name":"publish-only","actions":["registry:publish"]}`, 201)["id"].(string)
	bot := r.must(admin, "POST", "/api/server/principals", `{"subject":"publisher","kind":"service"}`, 201)["id"].(string)
	r.must(admin, "POST", "/api/server/namespaces/acme/grants", `{"subject":"principal:`+bot+`","role":"`+role+`"}`, 201)
	pub := r.must(admin, "POST", "/api/server/principals/"+bot+"/tokens", `{"name":"a"}`, 201)["secret"].(string)

	first := r.must(admin, "POST", api+"/backups", "", 202)["id"].(string)
	t.Logf("BACKUP BEFORE: %.160s", r.wait(admin, api+"/backups/"+first))

	for i := range 5 {
		noise := make([]byte, 500<<10)
		_, _ = rand.Read(noise)
		var buf bytes.Buffer
		zw := zip.NewWriter(&buf)
		w, _ := zw.Create("main.tf")
		_, _ = w.Write([]byte("output \"x\" { value = 1 }\n"))
		w, _ = zw.Create("noise.bin")
		_, _ = w.Write(noise)
		_ = zw.Close()
		code, answer := r.call(pub, "POST", api+"/namespaces/acme/registry/uploads", "application/octet-stream", buf.Bytes())
		if code != 201 {
			t.Fatalf("stage %d %s", code, answer)
		}
		var up struct{ Upload string }
		_ = json.Unmarshal([]byte(answer), &up)
		path := fmt.Sprintf("%s/namespaces/acme/registry/modules/vpc/aws/versions/1.0.%d", api, i)
		code, answer = r.call(pub, "PUT", path, "application/json", []byte(`{"upload":"`+up.Upload+`"}`))
		t.Logf("PUBLISH %d (%d bytes) = %d %.120s", i, buf.Len(), code, answer)
	}

	id := r.must(admin, "POST", api+"/backups", "", 202)["id"].(string)
	t.Logf("BACKUP AFTER: %s", r.wait(admin, api+"/backups/"+id))
	for i := range 5 {
		path := fmt.Sprintf("%s/namespaces/acme/registry/modules/vpc/aws/versions/1.0.%d", api, i)
		code, answer := r.call(admin, "POST", fmt.Sprintf("%s/namespaces/acme/registry/releases/module/vpc/1.0.%d/revoke?system=aws", api, i), "application/json", []byte(`{"reason":"x"}`))
		dcode, _ := r.call(admin, "DELETE", path, "", nil)
		t.Logf("REVOKE %d = %d %.120s; DELETE = %d", i, code, answer, dcode)
	}
	id = r.must(admin, "POST", api+"/backups", "", 202)["id"].(string)
	t.Logf("BACKUP AFTER REVOKE OF ALL: %s", r.wait(admin, api+"/backups/"+id))
	rid := r.must(admin, "POST", api+"/restores", `{"backupID":"`+first+`"}`, 202)["id"].(string)
	t.Logf("RESTORE OF THE GOOD BACKUP: %s", r.wait(admin, api+"/restores/"+rid))
}
func TestRepro3680(t *testing.T) {
	bin := e2e.BuildBinaryWithVersion(t.Context(), t, t.TempDir(), "")
	s := startProduction(t, bin, t.TempDir(), filepath.Join(t.TempDir(), "backups"))
	defer s.stop(t)
	repro3680(t, s.url, serveToken)
	out, err := runBinary(t, bin, "backup", "--server", s.url)
	t.Logf("CLI: err=%v\n%s", err, out)
}
