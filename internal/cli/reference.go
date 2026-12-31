package cli

import (
	"strings"
)

// Reference returns the settings reference: the full text of
// docs/reference/configuration.md generated from Settings. The drift test
// fails when the file and the declarations differ; regenerate it with
// go test ./internal/cli/ -run TestConfigurationReference -update (also in
// make generate).
func Reference() string {
	var out strings.Builder

	writeServeSettings(&out)
	writeLibraryLines(&out)
	writeConfigFile(&out)
	writeSecrets(&out)
	writeStepInputs(&out)
	writeClients(&out)
	writeDev(&out)
	writeHost(&out)

	return out.String()
}

// writeServeSettings writes the title and the server settings table from
// the serve declarations.
func writeServeSettings(out *strings.Builder) {
	out.WriteString("# Configuration\n")
	out.WriteString("\n")
	out.WriteString("`opendustpan serve` reads each setting from a flag, from an environment\n")
	out.WriteString("variable or from the configuration file. A flag wins over its variable, and\n")
	out.WriteString("a variable wins over the file. A variable that is empty or holds only\n")
	out.WriteString("spaces is not set, so the next layer wins. `opendustpan serve --help` prints\n")
	out.WriteString("the same list.\n")
	out.WriteString("\n")
	out.WriteString("## Server settings\n")
	out.WriteString("\n")
	out.WriteString("| Flag | Environment | File key | Default |\n")
	out.WriteString("| --- | --- | --- | --- |\n")

	for _, s := range ServeFlags() {
		file := "(none)"
		if s.File != "" {
			file = "`" + s.File + "`"
		}

		env := "(none)"
		if s.Env != "" {
			env = "`" + s.Env + "`"
		}

		out.WriteString("| `--" + s.Flag + "` | " + env + " | " + file + " | " + s.Reference + " |\n")
	}

	out.WriteString("\n")
	out.WriteString("With journaling on, the server refuses to complete an update with\n")
	out.WriteString("`succeeded` while the server has not stored a journal batch of the update. The\n")
	out.WriteString("server does not detect a missing last batch: if the last journal batch of an\n")
	out.WriteString("update is never sent, complete does not refuse it. Cancel the update when its\n")
	out.WriteString("batches stop arriving.\n")
	out.WriteString("\n")
}

// writeLibraryLines writes the section about the records that take the place of
// the lines of a library.
func writeLibraryLines(out *strings.Builder) {
	out.WriteString("### A record with no text of a library\n")
	out.WriteString("\n")
	out.WriteString("The Go libraries of the server and of the commands write some lines to a log of\n")
	out.WriteString("their own. Such a line can hold bytes of a request or of an answer, and these\n")
	out.WriteString("bytes can hold a token. The server and the commands do not write that text. They\n")
	out.WriteString("write one warning in its place:\n")
	out.WriteString("\n")
	out.WriteString("- the message `a library wrote a line to the default log, and this record leaves out its text`.\n")
	out.WriteString("- `library_line`: the file and the line of the Go source, for example `transport.go:2668`.\n")
	out.WriteString(
		"- `dropped`: the count of the lines before it that got no record. The limit is 10 records in one minute.\n",
	)
	out.WriteString("\n")
	out.WriteString("A TLS handshake that fails at the server gives this record too. The record does\n")
	out.WriteString("not hold the reason. Read the reason in the log of the client.\n")
	out.WriteString("\n")
	out.WriteString("When a request handler panics, the server writes the ERROR line `a request handler panicked`.\n")
	out.WriteString("The line has the request ID, the type of the panic value and the stack. It does not\n")
	out.WriteString("hold the value.\n")
	out.WriteString("\n")
}

// ConfigExample is the example configuration file of the reference: the
// JSON shape with # comments, which is valid YAML (ADR 63 decision 2). A
// test decodes it with ParseConfig.
const ConfigExample = `# opendustpan serve --config /etc/opendustpan/config.yaml
{
  # The name of this installation.
  "installation": "eu-west",
  "listen": ":8443",
  "public-url": "https://dustpan.example",
  "tls-cert": "/etc/opendustpan/tls.crt",
  "tls-key": "/etc/opendustpan/tls.key",
  "log-level": "info",
  "log-format": "json",
  # A bool is only true or false.
  "disable-pulumi-journaling": false,
  # An int is a decimal integer. 0 means the built-in limit.
  "max-state-bytes": 0,
  # The file holds the name of the token file, never a token.
  "admin-token-file": "/run/secrets/dustpan-admin-tokens"
}
`

// writeConfigRefusals writes what the error of a refused setting holds.
func writeConfigRefusals(out *strings.Builder) {
	out.WriteString("When a command refuses a setting, the error names the flag, the variable, the\n")
	out.WriteString("layer and what to set. It never holds the value, a fragment of the value or a\n")
	out.WriteString("hash of the value, because each setting can hold a secret that was put in the\n")
	out.WriteString("wrong place. For example:\n")
	out.WriteString("\n")
	out.WriteString("```text\n")
	out.WriteString("invalid --log-level (DUSTPAN_LOG_LEVEL), set by the variable: use debug, info, warn or error\n")
	out.WriteString("```\n")
	out.WriteString("\n")
	out.WriteString("In a password in the database URL, encode each character that is not a letter\n")
	out.WriteString("or a digit, for example `@` as `%40` and `/` as `%2F`. In the settings after\n")
	out.WriteString("the `?`, write `;` as `%3B` and `#` as `%23`. A command refuses a database\n")
	out.WriteString("URL in which the user part, the host, the port or a setting is not clear.\n")
	out.WriteString("\n")
}

// writeConfigFile writes the configuration file section: the rules of the
// decoder, the start log and the example.
func writeConfigFile(out *strings.Builder) {
	out.WriteString("## Configuration file\n")
	out.WriteString("\n")
	out.WriteString("`--config` (`DUSTPAN_CONFIG`) names one YAML file. Each key in the file is\n")
	out.WriteString("the file key of a setting in the table above, or `admin-token-file` for\n")
	out.WriteString("`DUSTPAN_ADMIN_TOKEN_FILE`. A secret is never in the file: the file can\n")
	out.WriteString("only name the file that holds it.\n")
	out.WriteString("\n")
	out.WriteString("The server refuses a file that:\n")
	out.WriteString("\n")
	out.WriteString("- is larger than 64 KiB,\n")
	out.WriteString("- has an anchor or an alias,\n")
	out.WriteString("- has a key two times,\n")
	out.WriteString("- has a key that no setting declares,\n")
	out.WriteString("- has a value of the wrong type.\n")
	out.WriteString("\n")
	out.WriteString("A bool is only `true` or `false`. A string setting takes only a string, so\n")
	out.WriteString("`no` stays the string `no`. An int setting takes only a decimal integer of\n")
	out.WriteString("0 or more. A refused file stops the start. The error names the key and the\n")
	out.WriteString("rule, never the value. For a key that no setting declares, it names the line.\n")
	out.WriteString("\n")
	out.WriteString("A bool environment variable takes `true`, `false`, `1`, `0`, `t` or `f`, in any\n")
	out.WriteString("letter case. An empty value is the same as an unset variable. Any other value,\n")
	out.WriteString("for example `yes` or `on`, stops the start. Each other command, for example\n")
	out.WriteString("`backup` or `host create-temp-admin`, stops too, before it sends a request or\n")
	out.WriteString("opens a store. The error names the variable and the accepted values, never\n")
	out.WriteString("the value.\n")
	out.WriteString("\n")
	writeConfigValues(out)

	writeConfigLog(out)
	writeConfigReload(out)
	writeConfigExample(out)
}

// writeConfigLog writes the rules of the start log and of a refusal.
func writeConfigLog(out *strings.Builder) {
	out.WriteString("At start, the server writes one INFO line for each setting, with its key,\n")
	out.WriteString("its value and its layer: `flag`, `env`, `file` or `default`. The startup\n")
	out.WriteString("record describes the startup inputs and the layer that won. It does not\n")
	out.WriteString("include a value that only the database holds: such a setting has the layer\n")
	out.WriteString("`default` as a database default. The [settings API](settings-api.md) shows\n")
	out.WriteString("the effective value and its source. The record holds each declared setting,\n")
	out.WriteString("including the six direct secret variables and the six variables that name\n")
	out.WriteString("their files.\n")
	out.WriteString("\n")
	out.WriteString("When more than one of `flag`, `env` and `file` sets a key, the server writes\n")
	out.WriteString("one WARN line for that key, also when the values are equal. The line names\n")
	out.WriteString("the winning layer and each layer that lost. For a sensitive setting, a\n")
	out.WriteString("line shows only `set` or `not set`, never the value. The sensitive settings\n")
	out.WriteString("are the database URL and the secrets. Each other URL setting refuses a URL\n")
	out.WriteString("with a user name, a password, a query or a fragment, so the log can show its\n")
	out.WriteString("value. A setting that holds a file path also shows only `set` or `not set`,\n")
	out.WriteString("for example `--key-encryption-key-file` or `--tls-key`. The WARN line shows\n")
	out.WriteString("only the value that applies. Each losing value shows as `set`. For a\n")
	out.WriteString("setting that may show and compare a value, `values` says whether the values\n")
	out.WriteString("are `equal` or `different`. A sensitive setting and a file path show no\n")
	out.WriteString("comparison.\n")
	out.WriteString("\n")
	out.WriteString("A process shows the value only of a setting that it checked. Any other\n")
	out.WriteString("setting shows as `set` with its layer, for example `--oidc-provider` in a\n")
	out.WriteString("process with only the worker component, or the path of a key file that\n")
	out.WriteString("changed at a reload. A setting that accepts every text, other than a file\n")
	out.WriteString("path, shows its value with no check, for example `--console-csp`.\n")
	out.WriteString("`--console-hsts`, `--console-frame-options`,\n")
	out.WriteString("`--console-content-type-options` and `--s3-region` show a value of a known\n")
	out.WriteString("form, and `set` for any other. `--oidc-client-id` always shows as `set`,\n")
	out.WriteString("because a client secret in its place looks the same.\n")
	out.WriteString("\n")
	writeConfigRefusals(out)

	out.WriteString("At the log level `warn` or `error`, the server does not write these INFO\n")
	out.WriteString("lines: the level that the operator sets wins. The start audit entry (see\n")
	out.WriteString("\"Reload\") records the whole configuration at each level.\n")
	out.WriteString("\n")
}

// writeConfigReload writes the reload part of the configuration file
// section (ADR 63 decisions 5, 9 and 10).
func writeConfigReload(out *strings.Builder) {
	out.WriteString("### Reload\n")
	out.WriteString("\n")
	out.WriteString("The server reloads the file on SIGHUP, and when its content changes. It\n")
	out.WriteString("reads the file every 10 seconds and compares the SHA-256 of the content.\n")
	out.WriteString("A flag and a variable change only at a restart. A reload checks the whole\n")
	out.WriteString("file with the rules of the start. When the file fails a rule, the server\n")
	out.WriteString("keeps the old configuration and writes one ERROR line that names the key\n")
	out.WriteString("and the rule. The server writes one INFO line for each changed value, and\n")
	out.WriteString("one audit entry with the channel `config-file` for the reload, with each\n")
	out.WriteString(
		"changed key. A setting that the settings API shows with `apply: live`, for example `freshAuthEnabled`,\n",
	)
	out.WriteString("applies at once. Each other setting applies at the next start. The log lines and the\n")
	out.WriteString("audit entry show which one. The metrics `dustpan_config_reloads_total` and\n")
	out.WriteString("`dustpan_config_last_reload_success` count the reloads.\n")
	out.WriteString("\n")
	out.WriteString("A ConfigMap volume mounted with `subPath` never updates. Mount the whole\n")
	out.WriteString("volume, so the poll sees the change.\n")
	out.WriteString("\n")
	out.WriteString("At each start, the server also writes one audit entry with the channel\n")
	out.WriteString("`startup` and each setting, with the rule for sensitive settings. The\n")
	out.WriteString("entry is the startup record: it describes the startup inputs and the layer\n")
	out.WriteString("that won, not the effective value of a setting that the database holds.\n")
	out.WriteString("For a setting that only the database sets, the layer is `default` as a\n")
	out.WriteString("database default. The [settings API](settings-api.md) shows the effective\n")
	out.WriteString("value. The\n")
	out.WriteString("[audit guide](../guides/audit-log.md) shows these entries.\n")
	out.WriteString("\n")
}

// writeConfigExample writes the example configuration file in the JSON
// shape with # comments.
func writeConfigExample(out *strings.Builder) {
	out.WriteString("This example uses the JSON shape with `#` comments. That text is valid\n")
	out.WriteString("YAML.\n")
	out.WriteString("\n")
	out.WriteString("```yaml\n")
	out.WriteString(ConfigExample)
	out.WriteString("```\n")
	out.WriteString("\n")
}

// writeConfigValues writes the rules for quoted strings and for a database
// URL with a password.
func writeConfigValues(out *strings.Builder) {
	out.WriteString("A string value that YAML reads as a number, a bool or a date needs quotes,\n")
	out.WriteString("for example `\"8080\"`, `\"true\"` or `\"2026-10-14\"`. The JSON shape of\n")
	out.WriteString("the example below quotes each string.\n")
	out.WriteString("\n")
	out.WriteString("The file refuses a `database` URL with a password. Set such a URL in\n")
	out.WriteString("`DUSTPAN_DATABASE`, because a secret comes only from a variable or from a\n")
	out.WriteString("file that a `*_FILE` key names. The `--database` flag refuses a URL with a\n")
	out.WriteString("password too: `serve` stops with an error before it opens the database.\n")
	out.WriteString("Use `DUSTPAN_DATABASE` instead.\n")
	out.WriteString("\n")
}

// secretSettings holds the secret rows of the reference in row order: the
// declarations of the values no flag takes.
//
//nolint:gochecknoglobals // The reference keeps one fixed row order; passing it as a parameter adds nothing.
var secretSettings = []*Setting{
	mustEnv("DUSTPAN_ADMIN_TOKEN"),
	mustEnv("DUSTPAN_ADMIN_TOKEN_FILE"),
	mustEnv("DUSTPAN_KEY_ENCRYPTION_KEY"),
	mustEnv("DUSTPAN_KEY_ENCRYPTION_KEY_FILE"),
	mustEnv("DUSTPAN_OIDC_CLIENT_SECRET"),
	mustEnv("DUSTPAN_OIDC_CLIENT_SECRET_FILE"),
	mustEnv("DUSTPAN_LDAP_BIND_PASSWORD"),
	mustEnv("DUSTPAN_LDAP_BIND_PASSWORD_FILE"),
	mustEnv("DUSTPAN_AUDIT_WEBHOOK_SECRET"),
	mustEnv("DUSTPAN_AUDIT_WEBHOOK_SECRET_FILE"),
	mustEnv("DUSTPAN_LOG_WEBHOOK_SECRET"),
	mustEnv("DUSTPAN_LOG_WEBHOOK_SECRET_FILE"),
	mustEnv("DUSTPAN_AUDIT_OTLP_HEADERS"),
	mustEnv("DUSTPAN_AUDIT_OTLP_HEADERS_FILE"),
	mustEnv("DUSTPAN_LOG_OTLP_HEADERS"),
	mustEnv("DUSTPAN_LOG_OTLP_HEADERS_FILE"),
}

// mustEnv answers the declaration of the environment variable. It panics
// when no declaration names it: the reference lists only declared secrets,
// so a typo fails fast.
func mustEnv(name string) *Setting {
	setting := ByEnv(name)
	if setting == nil {
		panic("cli: secret " + name + " has no setting declaration")
	}

	return setting
}

// writeSecretFileRules writes the paragraph that gives the rules of the read
// of a secret file: a regular file of 64 KiB or less, in the directory of its
// name.
func writeSecretFileRules(out *strings.Builder) {
	out.WriteString("The server reads the files of `DUSTPAN_OIDC_CLIENT_SECRET_FILE`,\n")
	out.WriteString("`DUSTPAN_LDAP_BIND_PASSWORD_FILE`, `DUSTPAN_AUDIT_WEBHOOK_SECRET_FILE`,\n")
	out.WriteString("`DUSTPAN_LOG_WEBHOOK_SECRET_FILE`, `DUSTPAN_AUDIT_OTLP_HEADERS_FILE` and\n")
	out.WriteString("`DUSTPAN_LOG_OTLP_HEADERS_FILE` with these rules. The file must be a regular\n")
	out.WriteString("file of 64 KiB or less. A named pipe or a directory stops the start. A link in\n")
	out.WriteString("the name of the file must point to a file in the same directory, for example\n")
	out.WriteString("the links of a Kubernetes secret volume. A link to a file in another directory\n")
	out.WriteString("stops the start.\n\n")
}

// writeClearedEnv writes the paragraph that says which variables serve clears.
// The names of the external secrets come from ExternalSecretEnvs, so that the
// text and the clear cannot differ.
func writeClearedEnv(out *strings.Builder) {
	names := make([]string, 0, len(ExternalSecretEnvs()))

	for _, name := range ExternalSecretEnvs() {
		names = append(names, "`"+name+"`")
	}

	out.WriteString("After the start reads its settings, `serve` clears these variables from its own\n")
	out.WriteString("environment, so that a child process does not inherit them: each variable in the\n")
	out.WriteString("table above, each other sensitive setting, and the variables that a library or\n")
	out.WriteString("a tool of the project reads and no setting declares (" + strings.Join(names, ", ") + ").\n")
	out.WriteString("`serve` logs at Info the count and the names of the variables that it cleared,\n")
	out.WriteString("never a value. If `serve` cannot clear a variable, it does not start.\n")
	out.WriteString("`serve` does not clear `HTTP_PROXY`, `HTTPS_PROXY` and `ALL_PROXY`: the HTTP\n")
	out.WriteString("client reads them at its first outbound request, which can come after the\n")
	out.WriteString("clear. Keep a proxy password out of the environment of `serve`.\n")
}

// writeSecrets writes the secrets section from the secret declarations:
// values no flag takes, because flags show in process listings.
func writeSecrets(out *strings.Builder) {
	out.WriteString("## Secrets\n")
	out.WriteString("\n")
	out.WriteString("No flag takes these values, because flags show in process lists.\n")
	out.WriteString("\n")
	out.WriteString("| Environment | Value |\n")
	out.WriteString("| --- | --- |\n")
	out.WriteString("| `AWS_ACCESS_KEY_ID`, `AWS_SECRET_ACCESS_KEY`, `AWS_SESSION_TOKEN` | The S3 credentials. |\n")

	for _, setting := range secretSettings {
		out.WriteString("| `" + setting.Env + "` | " + setting.Doc + " |\n")
	}

	out.WriteString("\n")
	writeSecretFileRules(out)
	writeClearedEnv(out)
	out.WriteString("\n")
	out.WriteString("Make a key-encryption key with this command:\n")
	out.WriteString("\n")
	out.WriteString("```sh\n")
	out.WriteString("opendustpan key generate --out <path>\n")
	out.WriteString("```\n")
	out.WriteString("\n")
	out.WriteString("`serve` needs a key from the variable, or from the file in\n")
	out.WriteString("`--key-encryption-key-file` (`DUSTPAN_KEY_ENCRYPTION_KEY_FILE`). It has\n")
	out.WriteString("no default key file and makes no key. Without a key, `serve` stops before\n")
	out.WriteString("it opens the database. Each start logs the path of the key file in use,\n")
	out.WriteString("never the key. A key file in the directory of the SQLite file or of the\n")
	out.WriteString("blobs makes `serve` log a warning, because a backup of the data holds that\n")
	out.WriteString("key too. An operator who loses the key file loses every secret that the\n")
	out.WriteString("key encrypts, and nobody can recover them.\n")
	out.WriteString("\n")
}

// writeStepInputs writes the section of the variables that the launcher sets
// for the process of a step, from the declarations that carry the step mark.
func writeStepInputs(out *strings.Builder) {
	out.WriteString("## Variables of a step\n")
	out.WriteString("\n")
	out.WriteString("The launcher sets these variables for the process of each step of a job. The\n")
	out.WriteString("server does not read them, and no flag or file key sets them. A step cannot\n")
	out.WriteString("set a variable with the prefix `DUSTPAN_`: the launcher refuses it.\n")
	out.WriteString("\n")
	out.WriteString("| Environment | Value |\n")
	out.WriteString("| --- | --- |\n")

	for _, setting := range Settings {
		if setting.StepInput {
			out.WriteString("| `" + setting.Env + "` | " + setting.Doc + " |\n")
		}
	}

	out.WriteString("\n")
}

// writeClients writes the client commands section with one flags row per
// command spec, so the reference lists the same flags as the commands take.
func writeClients(out *strings.Builder) {
	out.WriteString("## Client commands\n")
	out.WriteString("\n")
	out.WriteString("`opendustpan namespace create`, the `opendustpan collection` and\n")
	out.WriteString("`opendustpan placement` commands, `opendustpan backup`, `opendustpan backup\n")
	out.WriteString("check`, `opendustpan upgrade check`, `opendustpan restore`, the\n")
	out.WriteString("`opendustpan audit-chain` commands, `opendustpan runner pools list`,\n" +
		"`opendustpan job plan` and `opendustpan units release-hold` call\n")
	out.WriteString("a running server. They read the\n")
	out.WriteString("server URL from `--server` or\n")
	out.WriteString("`DUSTPAN_SERVER`, and the token from `DUSTPAN_ADMIN_TOKEN` or\n")
	out.WriteString("`DUSTPAN_ADMIN_TOKEN_FILE`. `--ca-file` adds a PEM bundle of CA certificates\n")
	out.WriteString("to the system store.\n")
	out.WriteString("Client commands use TLS 1.3. To allow TLS 1.2, set `--allow-tls12` or\n")
	out.WriteString("`DUSTPAN_ALLOW_TLS12=true`. See [TLS versions](tls.md).\n")
	out.WriteString("\n")
	out.WriteString("Each client command takes only the flags in its row:\n")
	out.WriteString("\n")
	out.WriteString("| Command | Flags |\n")
	out.WriteString("| --- | --- |\n")

	for _, row := range clientRows() {
		out.WriteString("| `" + row.command + "` | " + row.flags + " |\n")
	}

	out.WriteString("\n")
	writePlacementCommands(out)
	out.WriteString("`opendustpan runner pools list` prints one line for each runner pool of the namespace,\n")
	out.WriteString("with the columns name, id, purpose, concurrency and isolation separated by one tab,\n")
	out.WriteString("sorted by name. `--output json` prints the server answer unchanged. The\n")
	out.WriteString("[runner pools guide](../guides/runner-pools.md) shows the command.\n")
	out.WriteString("\n")
	out.WriteString("`opendustpan job plan` prints what the stored plan of a job will change, with the\n" +
		"changes that need attention first and with the sensitive values masked. `--output json`\n" +
		"prints the summary of the jobs API with all of its changes. The\n" +
		"[jobs guide](../guides/jobs.md#read-what-a-job-will-change) shows the command.\n\n")
	out.WriteString("`opendustpan units release-hold` needs a personal access token. Check the infrastructure\n" +
		"before you release the holds. The command shows the jobs and asks you to type `yes`.\n" +
		"`--yes` skips the question. The server records the reason in the audit log. If the jobs\n" +
		"change, check them again before you run the command again.\n\n" +
		"For a deleted unit, copy the exact UTC `deletedAt` value from the deleted units list.\n" +
		"For example, add `--deleted-at 2026-12-01T10:00:00.123Z`. The command sends the same\n" +
		"time with the preview and release. The preview must return that exact time.\n" +
		"Omit this flag for a live unit. If the server cannot\n" +
		"find that deletion, check the list again before you proceed.\n\n")
	out.WriteString("`opendustpan key generate` calls no server and opens no database. It writes a\n")
	out.WriteString("new key-encryption key file to the path in `--out` and refuses a file that\n")
	out.WriteString("exists.\n")
	out.WriteString("\n")
	out.WriteString("`opendustpan doctor` takes each flag of `serve`, and `--server` and `--ca-file`.\n")
	out.WriteString("It reads them through the same layers, and calls a server only when you set\n")
	out.WriteString("`--server`. The [doctor guide](../guides/doctor.md) lists the checks.\n")
	out.WriteString("\n")
	out.WriteString("`opendustpan health` reads `--listen`, `--tls-cert` and their variables, as\n")
	out.WriteString("`serve` does. The [observe guide](../guides/observe.md) shows the probes.\n")
	out.WriteString("The [backup guide](../guides/backup-restore-upgrade.md) shows the flags of\n")
	out.WriteString("the backup commands. The [audit log guide](../guides/audit-log.md) shows\n")
	out.WriteString("the audit chain commands.\n")
}

func writePlacementCommands(out *strings.Builder) {
	out.WriteString("`collection create` takes `<namespace>/<name>` and prints the stable collection ID.\n")
	out.WriteString("`collection list` prints the ID and `<namespace>/<name>`, separated by a tab.\n")
	out.WriteString("`placement add` needs `--tool`, `--project`, `--stack` and `--collection`.\n")
	out.WriteString("Use the tool code `pulumi` or `opentofu`. For OpenTofu, set `--project '*'`.\n")
	out.WriteString("The `--stack` pattern matches stack names or workspace names. Quote each `*`\n")
	out.WriteString("so the shell does not expand it. `--collection` takes a name or a stable ID.\n")
	out.WriteString("The command reads the collection list and sends only the stable ID in the rule.\n")
	out.WriteString("An unknown name makes no rule. Run `opendustpan collection list` to see the names.\n")
	out.WriteString("`--position` starts at 1. Omit it to append the rule. The first matching rule wins.\n")
	out.WriteString("`placement list` prints tab-separated position, rule ID, tool code, project pattern,\n")
	out.WriteString("stack pattern and collection ID. `placement delete` takes the namespace and rule ID.\n")
	out.WriteString("Deleting a rule does not move stacks or workspaces that it already placed.\n")
	out.WriteString("The [quickstart](../guides/quickstart.md) shows the create and add commands.\n")
	out.WriteString("\n")
}

// clientRow is one row of the client flags table: the command and its flags
// in backtick form.
type clientRow struct {
	command string
	flags   string
}

// clientRows answers the client flags table from the command specs, so the
// reference lists the same flags as the commands take.
func clientRows() []clientRow {
	specs := []struct {
		usage string
		cmd   Command
	}{
		{"opendustpan namespace create <name>", NamespaceCreateCommand(nil)},
		{"opendustpan collection create <namespace>/<name>", CollectionCreateCommand(nil)},
		{"opendustpan collection list <namespace>", CollectionListCommand(nil)},
		{"opendustpan placement add <namespace>", PlacementAddCommand(nil)},
		{"opendustpan placement list <namespace>", PlacementListCommand(nil)},
		{"opendustpan placement delete <namespace> <rule-id>", PlacementDeleteCommand(nil)},
		{"opendustpan runner pools list --namespace <namespace>", RunnerPoolsListCommand(nil)},
		{"opendustpan job plan --namespace <namespace> <job-id>", JobPlanCommand(nil)},
		{"opendustpan units release-hold --namespace <namespace> <unit-id> --reason <text>", ReleaseHoldCommand(nil)},
		{"opendustpan backup", BackupCommand(nil)},
		{"opendustpan backup check --backup <id>", BackupCheckCommand(nil)},
		{"opendustpan restore --backup <id>", RestoreCommand(nil)},
		{"opendustpan store check --target <blobs|backup>", StoreCheckCommand(nil)},
		{
			"opendustpan job steps validate <file>",
			Command{
				Path: []string{"job", "steps", "validate"}, Synopsis: "Check a local steps file.", Settings: nil,
				Run: nil,
			},
		},
		{"opendustpan upgrade check", UpgradeCheckCommand(nil)},
		{"opendustpan audit-chain status", AuditChainStatusCommand(nil)},
		{"opendustpan audit-chain approve", AuditChainApproveCommand(nil)},
		{"opendustpan health", HealthCommand(nil)},
		{"opendustpan key generate", KeyGenerateCommand()},
	}

	rows := make([]clientRow, 0, len(specs))

	for _, spec := range specs {
		flags := make([]string, 0, len(spec.cmd.Settings))

		for _, s := range spec.cmd.Settings {
			flags = append(flags, "`--"+s.Flag+"`")
		}

		list := strings.Join(flags, ", ")
		if list == "" {
			list = referenceNone
		}

		rows = append(rows, clientRow{command: spec.usage, flags: list})
	}

	return rows
}

// writeHost writes the host command section from the settings of the host
// row, so the reference lists the same settings as the command reads.
func writeHost(out *strings.Builder) {
	out.WriteString("\n")
	out.WriteString("## Host command\n")
	out.WriteString("\n")
	out.WriteString("`opendustpan host create-temp-admin` opens the database itself, as `serve`\n")
	out.WriteString("does, and makes a temporary administrator for one named person. It reads\n")
	out.WriteString("these settings. The [host recovery guide](../guides/host-recovery.md) shows\n")
	out.WriteString("the steps.\n")
	out.WriteString("\n")
	out.WriteString("| Flag | Environment | Default |\n")
	out.WriteString("| --- | --- | --- |\n")

	for _, s := range HostCreateTempAdminCommand(nil).Settings {
		flag, env := referenceNone, referenceNone

		// The off switch of the host command is read from the environment
		// only (HostRecoveryOff), so it has no flag. Every other setting of
		// the command has its flag.
		if s.Flag != ByFlag("disable-host-recovery").Flag {
			flag = "`--" + s.Flag + "`"
		}

		if s.Env != "" {
			env = "`" + s.Env + "`"
		}

		out.WriteString("| " + flag + " | " + env + " | " + s.Reference + " |\n")
	}
}

// writeDev writes the dev command section from the dev declarations, so the
// reference lists the same flags as the command takes.
func writeDev(out *strings.Builder) {
	out.WriteString("\n")
	out.WriteString("## Dev command\n")
	out.WriteString("\n")
	out.WriteString("`opendustpan dev` runs a server for a trial or for CI, with no setup. It reads\n")
	out.WriteString("each setting from a flag only. No variable of `serve` and no configuration\n")
	out.WriteString("file sets a flag of `dev`, also when `serve` has a flag with the same name.\n")
	out.WriteString("The [dev server guide](../guides/dev-server.md) shows the steps.\n")
	out.WriteString("\n")
	out.WriteString("| Flag | Default |\n")
	out.WriteString("| --- | --- |\n")

	for _, s := range DevFlags() {
		out.WriteString("| `--" + s.Flag + "` | " + s.Reference + " |\n")
	}

	out.WriteString("\n")
	out.WriteString("`dev` reads only these two variables:\n")
	out.WriteString("\n")
	out.WriteString("| Environment | Description |\n")
	out.WriteString("| --- | --- |\n")

	for _, s := range DevEnvs() {
		out.WriteString("| `" + s.Env + "` | " + s.Doc + " |\n")
	}

	out.WriteString("\n")
	out.WriteString("At start, `dev` clears each variable of a secret setting of `serve` from its\n")
	out.WriteString("environment, and never reads `DUSTPAN_ADMIN_TOKEN` or\n")
	out.WriteString("`DUSTPAN_ADMIN_TOKEN_FILE`.\n")
}
