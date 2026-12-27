package sandboxroute_test

import (
	"errors"
	"reflect"
	"slices"
	"strings"
	"testing"

	"opendustpan.org/opendustpan/internal/fakecred"
	"opendustpan.org/opendustpan/pkg/runner"
	"opendustpan.org/opendustpan/pkg/runner/runneronly/sandboxroute"
)

// proxyEnvValue is the session credential of the proxy variables of the
// tests. The tests assert that no error text holds it.
const proxyEnvValue = "s3cr3t-claim-credential-0123456789abcdef"

// fourProxyVars returns the four variables of a proxied claim, with the
// address of a job proxy and the session credential of the tests.
func fourProxyVars() []string {
	v := "http://claim:" + proxyEnvValue + "@10.200.0.1:3128"

	return []string{"HTTP_PROXY=" + v, "HTTPS_PROXY=" + v, "http_proxy=" + v, "https_proxy=" + v}
}

// specWith returns a spec of a claim with args and env.
func specWith(args, env []string) runner.SandboxSpec {
	return runner.SandboxSpec{
		Name: "claim-a", Image: "img", Args: args, Env: env, ProxySocket: "",
		Deadline: 0, Grace: 0, MemoryVolumeSize: 0, CPU: 0, Memory: 0, StepUID: 0, StepGID: 0,
	}
}

// TestAdapterReadsSpecEnv checks the read of the field Env of the sandbox
// spec: an adapter of the runner.Sandbox port gets the four proxy variables
// for the environment of the steps, refuses a spec with another variable,
// and refuses a spec whose arguments hold the session credential.
func TestAdapterReadsSpecEnv(t *testing.T) {
	t.Parallel()

	tests := map[string]struct {
		spec runner.SandboxSpec
		want []string
		err  error
	}{
		"four proxy variables": {
			spec: specWith([]string{"run"}, fourProxyVars()),
			want: fourProxyVars(), err: nil,
		},
		"no proxy rules": {
			spec: specWith([]string{"run"}, nil),
			want: nil, err: sandboxroute.ErrNoProxyEnv,
		},
		"another variable": {
			spec: specWith([]string{"run"}, append(slices.Clone(fourProxyVars()), "TEAM=acme")),
			want: nil, err: sandboxroute.ErrProxyEnv,
		},
		"only another variable": {
			spec: specWith([]string{"run"}, []string{"TEAM=acme"}),
			want: nil, err: sandboxroute.ErrProxyEnv,
		},
		// Guard under test: the name check for a variable with no "=".
		"variable with no value separator": {
			spec: specWith([]string{"run"}, []string{"HTTP_PROXY"}),
			want: nil, err: sandboxroute.ErrProxyEnv,
		},
		// Guard under test: the check of the password of each variable, not
		// only the last: the first variable holds the credential that Args
		// holds, and the last one holds another.
		"credential of the first variable in Args": {
			spec: specWith([]string{"run", "--token=" + proxyEnvValue}, []string{
				"HTTP_PROXY=http://claim:" + proxyEnvValue + "@10.200.0.1:3128",
				"HTTPS_PROXY=" + fakecred.URL("http", "claim", "another-credential-0123456789", "10.200.0.1:3128", ""),
			}),
			want: nil, err: sandboxroute.ErrProxyEnv,
		},
		// Guard under test: the check of every password. The credential of
		// the last variable is in Args, and the first holds another.
		"credential of the last variable in Args": {
			spec: specWith([]string{"run", "--token=" + proxyEnvValue}, []string{
				"HTTP_PROXY=" + fakecred.URL("http", "claim", "another-credential-0123456789", "10.200.0.1:3128", ""),
				"HTTPS_PROXY=http://claim:" + proxyEnvValue + "@10.200.0.1:3128",
			}),
			want: nil, err: sandboxroute.ErrProxyEnv,
		},
		// Guard under test: `password != ""`. An empty password is no
		// credential, and it must not match every argument.
		"empty password": {
			spec: specWith([]string{"run"}, []string{"HTTP_PROXY=http://claim:@10.200.0.1:3128"}),
			want: []string{"HTTP_PROXY=http://claim:@10.200.0.1:3128"}, err: nil,
		},
		"credential in Args": {
			spec: specWith([]string{"run", "--token=" + proxyEnvValue}, fourProxyVars()),
			want: nil, err: sandboxroute.ErrProxyEnv,
		},
	}

	for name, tt := range tests {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			got, err := sandboxroute.ProxyEnv(tt.spec)
			if !errors.Is(err, tt.err) {
				t.Fatalf("ProxyEnv = %v, %v; want error %v", got, err, tt.err)
			}

			if tt.err != nil {
				return
			}

			if !reflect.DeepEqual(got, tt.want) {
				t.Errorf("ProxyEnv = %v, want %v", got, tt.want)
			}
		})
	}
}

// TestAdapterErrorHoldsNoCredential checks that the error of a refused spec
// never holds the credential: the coordinator logs the error of a failed
// start, and the job log of a claim must not carry it.
func TestAdapterErrorHoldsNoCredential(t *testing.T) {
	t.Parallel()

	spec := specWith([]string{"run", "--token=" + proxyEnvValue}, fourProxyVars())

	_, err := sandboxroute.ProxyEnv(spec)
	if err == nil {
		t.Fatal("ProxyEnv = nil error, want one")
	}

	if strings.Contains(err.Error(), proxyEnvValue) {
		t.Errorf("the error %q holds the credential", err)
	}
}
