package trigger

import "opendustpan.org/opendustpan/pkg/accesstoken"

// BindingForTest returns the decision of a save of row that check makes. A
// store test uses it to send a bound row straight to the store.
func BindingForTest(row Trigger, check accesstoken.IssueCheck) Binding {
	return Binding{row: row, check: check}
}
