package launcher

import (
	"strings"
	"testing"

	"opendustpan.org/opendustpan/internal/execution"
)

// TestImageOfABlockPassesThePodCheck sends the same references to the check of an
// execution block and to the check of a pod. A block that the server accepts must not
// name an image that the launcher refuses later.
func TestImageOfABlockPassesThePodCheck(t *testing.T) {
	t.Parallel()

	accepted := 0

	for _, ref := range []string{
		"r.example/tofu", "r.example:5000/a/b_c/d-e:1.9", "localhost/tofu", "r-1.example/a__b:x_y.z-1",
		"tofu", "R.example/tofu", "r.example/tofu:Alpine", "r.example/a..b", "r.example/tofu:_x",
	} {
		image := ref + "@sha256:" + strings.Repeat("0a", 32)

		b, err := execution.Parse([]byte("execution: {image: \"" + image + "\"}"))
		if err != nil {
			continue
		}

		accepted++

		if !imageDigest.MatchString(b.Image()) {
			t.Errorf("the block accepts %s and the pod check refuses it", ref)
		}
	}

	if accepted != 5 {
		t.Errorf("the block accepted %d references, want 5", accepted)
	}
}
