package papercuts_test

import (
	"testing"

	"github.com/tgrunnagle/papercuts-mcp/internal/papercuts"
)

// TestEmbeddedText covers #73 AC1.6 and AC1.7: the root cause comes right
// after the title, and a papercut without one embeds exactly the text it did
// before the root_cause kind existed.
func TestEmbeddedText(t *testing.T) {
	w := "restart the daemon"
	rc := "the daemon leaks a lock file"
	empty := ""
	for _, tc := range []struct {
		name       string
		rootCause  *string
		workaround *string
		want       string
	}{
		{"with a workaround", nil, &w, "Docker hangs\n\nbuild stalls at step 3\n\nWorkaround: restart the daemon"},
		{"without a workaround", nil, nil, "Docker hangs\n\nbuild stalls at step 3"},
		{"with an empty workaround", nil, &empty, "Docker hangs\n\nbuild stalls at step 3"},
		{"with a root cause", &rc, nil, "Docker hangs\n\nRoot cause: the daemon leaks a lock file\n\nbuild stalls at step 3"},
		{"with a root cause and a workaround", &rc, &w,
			"Docker hangs\n\nRoot cause: the daemon leaks a lock file\n\nbuild stalls at step 3\n\nWorkaround: restart the daemon"},
		{"with an empty root cause", &empty, &w, "Docker hangs\n\nbuild stalls at step 3\n\nWorkaround: restart the daemon"},
	} {
		if got := papercuts.EmbeddedText("Docker hangs", "build stalls at step 3", tc.rootCause, tc.workaround); got != tc.want {
			t.Errorf("%s: %q, want %q", tc.name, got, tc.want)
		}
	}
}
