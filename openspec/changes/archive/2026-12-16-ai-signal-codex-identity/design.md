## Design

1. **A list of agent emails.** `scripts/check-ai-pr-spec.sh` holds a bash
   array `agent_emails` with `noreply@anthropic.com` and `codex@openai.com`.
   The commit check compares each commit email, with the blank space around
   it removed, to each entry of the array by exact string equality. Both
   sides are lowercase, because the domain of an email is case-insensitive.
   An empty entry matches nothing. Reason: no pattern is built from the
   list, so no character of an email can match more than itself; a failed
   read of the commits file still stops the check; a new email is one line
   in the array.
2. **No other change.** The body signal, the link rules and the CI step stay.
