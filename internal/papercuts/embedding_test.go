package papercuts_test

import (
	"testing"

	"github.com/tgrunnagle/papercuts-mcp/internal/papercuts"
)

func TestEmbeddedText(t *testing.T) {
	w := "restart the daemon"
	empty := ""
	for _, tc := range []struct {
		name       string
		workaround *string
		want       string
	}{
		{"with a workaround", &w, "Docker hangs\n\nbuild stalls at step 3\n\nWorkaround: restart the daemon"},
		{"without a workaround", nil, "Docker hangs\n\nbuild stalls at step 3"},
		{"with an empty workaround", &empty, "Docker hangs\n\nbuild stalls at step 3"},
	} {
		if got := papercuts.EmbeddedText("Docker hangs", "build stalls at step 3", tc.workaround); got != tc.want {
			t.Errorf("%s: %q, want %q", tc.name, got, tc.want)
		}
	}
}
