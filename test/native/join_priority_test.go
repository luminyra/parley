package native_test

import (
	_ "embed"
	"fmt"
	"net/http"
	"os"
	"testing"
	"time"
)

//go:embed join-priority-probe.html
var joinPriorityProbe []byte

func TestBrowserManagedJoinPriority(t *testing.T) {
	chrome := os.Getenv("PARLEY_TEST_CHROME")
	if chrome == "" {
		t.Skip("run test/native/run.sh for Chromium media tests")
	}
	mux := http.NewServeMux()
	mode := "priority"
	// For a local A/B measurement, run the same node and probe with a frozen FIFO SDK.
	if file := os.Getenv("PARLEY_TEST_FIFO_SDK"); file != "" {
		sdk, err := os.ReadFile(file)
		if err != nil {
			t.Fatal(err)
		}
		mode = "fifo"
		mux.HandleFunc("GET /meeting.js", func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Type", "text/javascript")
			w.Write(sdk)
		})
	}
	var identities []string
	for i := 1; i <= 8; i++ {
		identities = append(identities, fmt.Sprintf("camera-%02d", i))
	}
	identities = append(identities, "z-speaker", "zz-viewer")
	runMeetingProbe(t, chrome, mode, nil, joinPriorityProbe, mux, identities, 60*time.Second)
}
