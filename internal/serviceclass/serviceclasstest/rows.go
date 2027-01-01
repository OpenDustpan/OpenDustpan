package serviceclasstest

// ClassifiedSQL returns the statements that store the service principal
// principalID with a classification. Both SQL dialects take them. A suite of
// another package uses them when it needs a classified principal alone.
func ClassifiedSQL(principalID string) []string {
	return append([]string{
		`INSERT INTO principals (id, subject, display_name, kind, source, created_at_ms, updated_at_ms)
			VALUES ('` + principalID + `', 'corp:` + principalID + `', 'x', 'person', 'oidc', 1, 1)`,
	}, ClassifySQL(principalID)...)
}

// ClassifySQL returns the statements that classify the stored person
// principalID. Both SQL dialects take them.
func ClassifySQL(principalID string) []string {
	return []string{
		`UPDATE principals SET kind = 'service' WHERE id = '` + principalID + `'`,
		`INSERT INTO external_principals
			(principal_id, username, classification_rule_id, classified_at_ms, classified_by, owner_id)
			VALUES ('` + principalID + `', 'svc-x', 'scr-one', 1, 'admin', '')`,
	}
}
