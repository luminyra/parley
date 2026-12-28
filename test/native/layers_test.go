package native_test

import (
	_ "embed"
	"net/http"
	"os"
	"testing"
	"time"
)

//go:embed layers-probe.html
var layersProbe []byte

func TestBrowserManagedVideoLayers(t *testing.T) {
	chrome := os.Getenv("PARLEY_TEST_CHROME")
	if chrome == "" {
		t.Skip("run test/native/run.sh for Chromium media tests")
	}
	runMeetingProbe(t, chrome, "direct", nil, layersProbe, http.NewServeMux(), []string{"host", "member", "viewer"}, 50*time.Second)
}
