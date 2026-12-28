package ident

// maxBrief is the largest number of characters of an error in Brief.
const maxBrief = 300

// Brief returns the text of err for another error text or a log: at most 300
// characters, and none that adds a line to a log. Use it for the error of a
// library that repeats a hostile input, such as a YAML decoder.
func Brief(err error) string {
	out := make([]rune, 0, maxBrief)

	for _, r := range err.Error() {
		if len(out) == maxBrief {
			return string(out) + "... (cut)"
		}

		if IsHiddenRune(r) {
			r = '?'
		}

		out = append(out, r)
	}

	return string(out)
}
