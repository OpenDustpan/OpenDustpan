## Design

1. **A list of agent emails.** `scripts/check-ai-pr-spec.sh` holds a bash
   array `agent_emails` with `noreply@anthropic.com` and `codex@openai.com`.
   The commit check builds one extended regular expression from the array:
   each email with each `.` escaped, joined with `|`, inside
   `^[[:space:]]*(...)[[:space:]]*$`. Reason: one `grep` call keeps the
   existing fail-closed handling of an unreadable file, and a new email is one
   line in the array.
2. **No other change.** The body signal, the link rules and the CI step stay.
