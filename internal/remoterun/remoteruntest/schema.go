package remoteruntest

// SchemaViolations returns, by the name of the check, the statements that the
// schema must refuse. They change the configuration version cv-a, which waits
// for its upload, and the run run-a, which did not end.
func SchemaViolations() map[string]string {
	return map[string]string{
		"version, no ID":                        `UPDATE configuration_versions SET id = '' WHERE id = 'cv-a'`,
		"version, no creator":                   `UPDATE configuration_versions SET created_by = '' WHERE id = 'cv-a'`,
		"version, unknown state":                `UPDATE configuration_versions SET state = 'applied' WHERE id = 'cv-a'`,
		"version, short capability digest":      `UPDATE configuration_versions SET upload_digest = substr(upload_digest, 1, 31) WHERE id = 'cv-a'`,
		"version, short body hash":              `UPDATE configuration_versions SET state = 'uploaded', file_set = 'x', body_sha256 = substr(upload_digest, 1, 31) WHERE id = 'cv-a'`,
		"version, uploaded with no body":        `UPDATE configuration_versions SET state = 'uploaded', file_set = 'x' WHERE id = 'cv-a'`,
		"version, pending with a body":          `UPDATE configuration_versions SET body_sha256 = upload_digest WHERE id = 'cv-a'`,
		"version, uploaded with no file set":    `UPDATE configuration_versions SET state = 'uploaded', body_sha256 = upload_digest WHERE id = 'cv-a'`,
		"version, pending with a file set":      `UPDATE configuration_versions SET file_set = 'x' WHERE id = 'cv-a'`,
		"version, errored with no reason":       `UPDATE configuration_versions SET state = 'errored', body_sha256 = upload_digest WHERE id = 'cv-a'`,
		"version, pending with a reason":        `UPDATE configuration_versions SET reason = 'x' WHERE id = 'cv-a'`,
		"version, end more than 15 minutes off": `UPDATE configuration_versions SET upload_expires_at_ms = created_at_ms + 900001 WHERE id = 'cv-a'`,
		"version, end at the create":            `UPDATE configuration_versions SET upload_expires_at_ms = created_at_ms WHERE id = 'cv-a'`,
		"run, no ID":                            `UPDATE remote_runs SET id = '' WHERE id = 'run-a'`,
		"run, no creator":                       `UPDATE remote_runs SET created_by = '' WHERE id = 'run-a'`,
		"run, unknown end":                      `UPDATE remote_runs SET end_state = 'applied', reason = 'x', ended_at_ms = 1 WHERE id = 'run-a'`,
		"run, end with no reason":               `UPDATE remote_runs SET end_state = 'errored', ended_at_ms = 1 WHERE id = 'run-a'`,
		"run, reason with no end":               `UPDATE remote_runs SET reason = 'x' WHERE id = 'run-a'`,
		"run, end with no time":                 `UPDATE remote_runs SET end_state = 'errored', reason = 'x' WHERE id = 'run-a'`,
		"run, time of an end, alone":            `UPDATE remote_runs SET ended_at_ms = 1 WHERE id = 'run-a'`,
	}
}
