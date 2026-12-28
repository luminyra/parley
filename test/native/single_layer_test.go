package native_test

import (
	_ "embed"
	"net/http"
	"os"
	"testing"
	"time"
)

//go:embed single-layer-probe.html
var singleLayerProbe []byte

func TestBrowserManagedSingleLayerFallback(t *testing.T) {
	chrome := os.Getenv("PARLEY_TEST_CHROME")
	if chrome == "" {
		t.Skip("run test/native/run.sh for Chromium media tests")
	}
	for _, scenario := range []string{"unsupported", "small-camera"} {
		t.Run(scenario, func(t *testing.T) {
			runMeetingProbe(t, chrome, scenario, nil, singleLayerProbe, http.NewServeMux(), []string{"host", "member"}, 25*time.Second)
		})
	}
}
