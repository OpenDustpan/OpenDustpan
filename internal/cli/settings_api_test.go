package cli_test

import (
	"errors"
	"strconv"
	"strings"
	"testing"

	"opendustpan.org/opendustpan/internal/cli"
	"opendustpan.org/opendustpan/internal/egress/providernet"
	"opendustpan.org/opendustpan/pkg/access"
	"opendustpan.org/opendustpan/pkg/egress/plainconn"
	"opendustpan.org/opendustpan/pkg/ipallow"
	"opendustpan.org/opendustpan/pkg/setting"
)

func TestSettingDeclarationsAreValidAndCoverTheFileKeys(t *testing.T) {
	t.Parallel()

	decls := cli.SettingDeclarations()

	registry, err := setting.NewRegistry(decls)
	if err != nil {
		t.Fatalf("NewRegistry: %v", err)
	}

	// Only the settings that the API can change have a database layer.
	databaseKeys := map[string]bool{
		"branding.preset":                      true,
		ipallow.SettingEnabled:                 true,
		plainconn.SettingAllowPlainConnections: true,
		providernet.SettingNetworks:            true,
		providernet.SettingCACertificates:      true,
		setting.SettingFreshAuthEnabled:        true,
	}

	for _, s := range cli.ServeSettings() {
		if s.File == "" {
			continue
		}

		d, ok := registry.Lookup(setting.LevelInstallation, s.File)
		if !ok {
			t.Fatalf("no declaration for the file key %s", s.File)
		}

		if d.Secret != s.Sensitive {
			t.Fatalf("%s: secret = %v, want %v", s.File, d.Secret, s.Sensitive)
		}

		if d.Secret && d.Default != "" {
			t.Fatalf("%s: a secret declaration shows a default", s.File)
		}

		if d.Database != databaseKeys[s.File] {
			t.Fatalf("%s: database layer = %v", s.File, d.Database)
		}
	}
}

// TestDatabaseSettingsAreDeclared proves that the server declares each
// setting that the database layer holds, with its default.
func TestDatabaseSettingsAreDeclared(t *testing.T) {
	t.Parallel()

	registry, err := setting.NewRegistry(cli.SettingDeclarations())
	if err != nil {
		t.Fatalf("NewRegistry: %v", err)
	}

	for _, c := range []struct {
		key  string
		want string
	}{
		{key: access.SettingCollectionUnitCap, want: strconv.Itoa(access.DefaultCollectionUnitCap)},
		{key: "branding.preset", want: ""},
	} {
		d, ok := registry.Lookup(setting.LevelInstallation, c.key)
		if !ok || !d.Database || d.Default != c.want {
			t.Fatalf("%s = %+v, %v; want a database setting with the default %q", c.key, d, ok, c.want)
		}
	}
}

// TestAllowPlainConnectionsIsDeclaredAndLockedByTheStaticLayer proves the
// serve setting: the declaration is a bool with the database layer, false by
// default, and a value from the variable locks the key.
func TestAllowPlainConnectionsIsDeclaredAndLockedByTheStaticLayer(t *testing.T) {
	t.Parallel()

	registry, err := setting.NewRegistry(cli.SettingDeclarations())
	if err != nil {
		t.Fatalf("NewRegistry: %v", err)
	}

	d, ok := registry.Lookup(setting.LevelInstallation, plainconn.SettingAllowPlainConnections)
	if !ok || d.Kind != setting.KindBool || d.Default != "false" || !d.Database || d.Apply != setting.ApplyLive {
		t.Fatalf("declaration = %+v, %v; want a bool with the database layer, false by default", d, ok)
	}

	resolved, err := cli.Resolve(serveFlagSet(t), cli.ServeSettings(), mapLookup(map[string]string{
		"DUSTPAN_ALLOW_PLAIN_CONNECTIONS": "false",
	}), cli.ConfigFile{})
	if err != nil {
		t.Fatalf("Resolve: %v", err)
	}

	markAll(resolved)

	layer := cli.NewStaticLayer(resolved)
	checkStatic(t, layer, plainconn.SettingAllowPlainConnections,
		staticWant{setting.SourceEnv, "false", "DUSTPAN_ALLOW_PLAIN_CONNECTIONS"})
}

// TestTLSVersionKeysAreStaticAndShowTheirSource proves that the two TLS version
// settings are static: the database layer does not hold them, so a write
// through the API is refused with ErrStaticOnly, which the API answers as 409
// settings.static-only. It also proves that a variable gives each setting its
// effective value and its source.
func TestTLSVersionKeysAreStaticAndShowTheirSource(t *testing.T) {
	t.Parallel()

	registry, err := setting.NewRegistry(cli.SettingDeclarations())
	if err != nil {
		t.Fatalf("NewRegistry: %v", err)
	}

	for _, key := range []string{"tls.allowTLS12", "tls.tls12Destinations"} {
		d, ok := registry.Lookup(setting.LevelInstallation, key)
		if !ok || d.Database || d.Apply != setting.ApplyRestart {
			t.Fatalf("%s: declaration = %+v, %v; want a static setting that applies at the restart", key, d, ok)
		}
	}

	resolved, err := cli.Resolve(serveFlagSet(t), cli.ServeSettings(), mapLookup(map[string]string{
		"DUSTPAN_ALLOW_TLS12":        "true",
		"DUSTPAN_TLS12_DESTINATIONS": "ldap.corp.example:636",
	}), cli.ConfigFile{})
	if err != nil {
		t.Fatalf("Resolve: %v", err)
	}

	markAll(resolved)

	layer := cli.NewStaticLayer(resolved)
	checkStatic(t, layer, "tls.allowTLS12",
		staticWant{setting.SourceEnv, "true", "DUSTPAN_ALLOW_TLS12"})
	checkStatic(t, layer, "tls.tls12Destinations",
		staticWant{setting.SourceEnv, "ldap.corp.example:636", "DUSTPAN_TLS12_DESTINATIONS"})
}

// TestPasswordHashBudgetIsStaticAndShowsItsValue proves that the memory budget
// of the password hashes is a static whole number: the database layer does
// not hold it, so a write through the API is refused with ErrStaticOnly. The
// resource shows the default, and a variable gives the effective value and its
// source.
func TestPasswordHashBudgetIsStaticAndShowsItsValue(t *testing.T) {
	t.Parallel()

	const key = "password.hashMemoryBudgetKiB"

	registry, err := setting.NewRegistry(cli.SettingDeclarations())
	if err != nil {
		t.Fatalf("NewRegistry: %v", err)
	}

	d, ok := registry.Lookup(setting.LevelInstallation, key)
	if !ok || d.Database || d.Kind != setting.KindInt || d.Default != "81920" || d.Apply != setting.ApplyRestart {
		t.Fatalf("declaration = %+v, %v; want a static whole number, 81920 by default, applied at the restart", d, ok)
	}

	resolved, err := cli.Resolve(serveFlagSet(t), cli.ServeSettings(), mapLookup(map[string]string{
		"DUSTPAN_PASSWORD_HASH_MEMORY_BUDGET_KIB": "131072",
	}), cli.ConfigFile{})
	if err != nil {
		t.Fatalf("Resolve: %v", err)
	}

	markAll(resolved)

	checkStatic(t, cli.NewStaticLayer(resolved), key,
		staticWant{setting.SourceEnv, "131072", "DUSTPAN_PASSWORD_HASH_MEMORY_BUDGET_KIB"})
}

// TestIPAllowlistsFlagIsTheStaticLockOfTheSwitch proves that the flag
// --ip-allowlists is the static lock of the switch of the IP allowlists: its
// file key is the key of the setting, a value that a variable gives locks the
// switch to that value, and a start that sets nothing locks nothing.
func TestIPAllowlistsFlagIsTheStaticLockOfTheSwitch(t *testing.T) {
	t.Parallel()

	for _, s := range cli.ServeSettings() {
		if s.Name() == "ip-allowlists" && s.File != ipallow.SettingEnabled {
			t.Fatalf("the file key of --ip-allowlists = %q, want %q", s.File, ipallow.SettingEnabled)
		}
	}

	for _, value := range []string{"true", "false"} {
		resolved, err := cli.Resolve(serveFlagSet(t), cli.ServeSettings(), mapLookup(map[string]string{
			"DUSTPAN_IP_ALLOWLISTS": value,
		}), cli.ConfigFile{})
		if err != nil {
			t.Fatalf("Resolve: %v", err)
		}

		checkStatic(t, cli.NewStaticLayer(resolved), ipallow.SettingEnabled,
			staticWant{setting.SourceEnv, value, "DUSTPAN_IP_ALLOWLISTS"})
	}

	resolved, err := cli.Resolve(serveFlagSet(t), cli.ServeSettings(), mapLookup(nil), cli.ConfigFile{})
	if err != nil {
		t.Fatalf("Resolve: %v", err)
	}

	if _, ok := cli.NewStaticLayer(resolved).Lookup(ipallow.SettingEnabled); ok {
		t.Fatal("a start that sets nothing locks the switch of the IP allowlists")
	}
}

// TestFreshAuthOptionIsTheStaticLockOfTheSetting proves the static layers of
// freshAuthEnabled: the flag wins over the variable, the variable wins over the
// file, each gives the lock with its source, a value that is not a boolean
// stops the start, and a start that sets nothing locks nothing.
func TestFreshAuthOptionIsTheStaticLockOfTheSetting(t *testing.T) {
	t.Parallel()

	const variable = "DUSTPAN_FRESH_AUTH_ENABLED"

	resolve := func(args []string, env map[string]string, file cli.ConfigFile) (*cli.StaticLayer, error) {
		resolved, err := cli.Resolve(serveFlagSet(t, args...), cli.ServeSettings(), mapLookup(env), file)

		return cli.NewStaticLayer(resolved), err
	}

	flagOff := []string{"--fresh-auth-enabled=false"}
	fileOn := cli.ConfigFile{setting.SettingFreshAuthEnabled: "true"}

	for name, tc := range map[string]struct {
		args []string
		env  map[string]string
		file cli.ConfigFile
		want staticWant
	}{
		"flag": {
			flagOff,
			map[string]string{variable: "true"},
			fileOn,
			staticWant{setting.SourceFlag, "false", "--fresh-auth-enabled"},
		},
		"variable": {nil, map[string]string{variable: "false"}, fileOn, staticWant{setting.SourceEnv, "false", variable}},
		"file":     {nil, nil, fileOn, staticWant{setting.SourceFile, "true", setting.SettingFreshAuthEnabled}},
	} {
		layer, err := resolve(tc.args, tc.env, tc.file)
		if err != nil {
			t.Fatalf("%s: Resolve: %v", name, err)
		}

		checkStatic(t, layer, setting.SettingFreshAuthEnabled, tc.want)
	}

	layer, err := resolve(nil, nil, nil)
	if err != nil {
		t.Fatalf("Resolve: %v", err)
	}

	if _, ok := layer.Lookup(setting.SettingFreshAuthEnabled); ok {
		t.Fatal("a start that sets nothing locks freshAuthEnabled")
	}

	if _, err := resolve(nil, map[string]string{variable: "maybe"}, nil); err == nil ||
		!strings.Contains(err.Error(), variable) {
		t.Fatalf("Resolve of a value that is not a boolean = %v, want an error that names %s", err, variable)
	}
}

func TestBrandingPresetDeclaration(t *testing.T) {
	t.Parallel()

	registry, err := setting.NewRegistry(cli.SettingDeclarations())
	if err != nil {
		t.Fatalf("NewRegistry: %v", err)
	}

	d, ok := registry.Lookup(setting.LevelInstallation, "branding.preset")
	if !ok {
		t.Fatal("no declaration for branding.preset")
	}

	for _, good := range []string{"", "high-contrast", "a", "p1"} {
		if err := d.CheckValue(good); err != nil {
			t.Fatalf("CheckValue(%q) = %v", good, err)
		}
	}

	for _, bad := range []string{"High", "-x", "a b", "a_b", strings.Repeat("a", 33), "a\nb"} {
		if err := d.CheckValue(bad); !errors.Is(err, setting.ErrInvalidValue) {
			t.Fatalf("CheckValue(%q) = %v, want ErrInvalidValue", bad, err)
		}
	}
}

func TestStaticLayerGivesSourceAndHidesSecrets(t *testing.T) {
	t.Parallel()

	const canary = "sqlite:/tmp/canary-static-9c2f.db"

	fs := serveFlagSet(t, "--log-level=debug")
	file := cli.ConfigFile{"branding.preset": "from-file", "log-level": "warn"}

	resolved, err := cli.Resolve(fs, cli.ServeSettings(), mapLookup(map[string]string{
		"DUSTPAN_DATABASE": canary, "DUSTPAN_LOG_FORMAT": "text",
	}), file)
	if err != nil {
		t.Fatalf("Resolve: %v", err)
	}

	markAll(resolved)

	layer := cli.NewStaticLayer(resolved)

	checkStatic(t, layer, "log-level", staticWant{setting.SourceFlag, "debug", "--log-level"})
	checkStatic(t, layer, "log-format", staticWant{setting.SourceEnv, "text", "DUSTPAN_LOG_FORMAT"})
	checkStatic(t, layer, "branding.preset", staticWant{setting.SourceFile, "from-file", "branding.preset"})

	if _, found := layer.Lookup("listen"); found {
		t.Fatal("a default is not a static value")
	}

	// A secret has a source and no text: not in its value and not in its description.
	checkStatic(t, layer, "database", staticWant{setting.SourceEnv, "", "DUSTPAN_DATABASE"})

	db, _ := layer.Lookup("database")
	if strings.Contains(db.By+db.Value, "canary") {
		t.Fatal("the static layer holds a secret")
	}
}

// checkStatic checks the static value of key: its source, its value and a
// part of the text that says which flag, variable or file key set it.
// staticWant is what checkStatic expects of a static value.
type staticWant struct {
	source setting.Source
	value  string
	by     string
}

func checkStatic(t *testing.T, layer *cli.StaticLayer, key string, want staticWant) {
	t.Helper()

	got, found := layer.Lookup(key)
	if !found || got.Source != want.source || got.Value != want.value || !strings.Contains(got.By, want.by) {
		t.Fatalf("%s = %+v, %v; want source %s, value %q and %q in the description",
			key, got, found, want.source, want.value, want.by)
	}
}

func TestStaticLayerReplace(t *testing.T) {
	t.Parallel()

	first, err := cli.Resolve(serveFlagSet(t), cli.ServeSettings(), mapLookup(nil), cli.ConfigFile{"log-level": "warn"})
	if err != nil {
		t.Fatalf("Resolve: %v", err)
	}

	markAll(first)

	layer := cli.NewStaticLayer(first)

	if v, ok := layer.Lookup("log-level"); !ok || v.Value != "warn" {
		t.Fatalf("log-level = %+v, %v", v, ok)
	}

	second, err := cli.Resolve(serveFlagSet(t), cli.ServeSettings(), mapLookup(nil), cli.ConfigFile{})
	if err != nil {
		t.Fatalf("Resolve: %v", err)
	}

	markAll(second)
	layer.Replace(second)

	if _, ok := layer.Lookup("log-level"); ok {
		t.Fatal("a key that the file dropped is still static")
	}
}

func TestEmptyStaticLayerSetsNothing(t *testing.T) {
	t.Parallel()

	var layer cli.StaticLayer

	if _, ok := layer.Lookup("log-level"); ok {
		t.Fatal("a layer that was never filled sets a key")
	}
}

// TestRetentionSettingsShowTheirSource proves that a configured retention is
// the effective value of the settings resource, with the layer that set it: a
// flag, a variable and a file key each give the value and the source.
func TestRetentionSettingsShowTheirSource(t *testing.T) {
	t.Parallel()

	fs := serveFlagSet(t, "--plan-retention=72h")
	file := cli.ConfigFile{"job-log-retention": "96h"}

	resolved, err := cli.Resolve(fs, cli.ServeSettings(), mapLookup(map[string]string{}), file)
	if err != nil {
		t.Fatalf("Resolve: %v", err)
	}

	markAll(resolved)

	layer := cli.NewStaticLayer(resolved)

	checkStatic(t, layer, "plan-retention", staticWant{setting.SourceFlag, "72h", "--plan-retention"})
	checkStatic(t, layer, "job-log-retention", staticWant{setting.SourceFile, "96h", "job-log-retention"})

	envResolved, err := cli.Resolve(serveFlagSet(t), cli.ServeSettings(), mapLookup(map[string]string{
		"DUSTPAN_JOB_LOG_RETENTION": "48h",
	}), cli.ConfigFile{})
	if err != nil {
		t.Fatalf("Resolve: %v", err)
	}

	markAll(envResolved)

	checkStatic(t, cli.NewStaticLayer(envResolved), "job-log-retention",
		staticWant{setting.SourceEnv, "48h", "DUSTPAN_JOB_LOG_RETENTION"})
}
