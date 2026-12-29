package directory

import (
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/luminyra/parley/internal/domain/meeting"
)

func TestVerifyAppUserResponse(t *testing.T) {
	const app = "10101010-1111-4111-8111-111111111111"
	const user = "aaaaaaaa-2222-4222-8222-222222222222"
	valid := `{"userId":"` + strings.ToUpper(user) + `","future":true}`
	atLimit := valid + strings.Repeat(" ", (64<<10)-len(valid))
	for _, tc := range []struct {
		name   string
		status int
		body   string
		length string
		want   error
	}{
		{"at limit", 200, atLimit, "", nil},
		{"over limit", 200, atLimit + " ", "", meeting.ErrDirectoryUnavailable},
		{"second value", 200, valid + "{}", "", meeting.ErrDirectoryUnavailable},
		{"short read", 200, valid, "65536", meeting.ErrDirectoryUnavailable},
		{"null", 200, "null", "", meeting.ErrDirectoryUnavailable},
		{"other user", 200, `{"userId":"someone-else"}`, "", meeting.ErrDirectoryUnavailable},
		{"unauthorized", 401, valid, "", meeting.ErrForbidden},
		{"forbidden", 403, valid, "", meeting.ErrForbidden},
		{"missing", 404, valid, "", meeting.ErrNotFound},
		{"unavailable", 503, valid, "", meeting.ErrDirectoryUnavailable},
	} {
		t.Run(tc.name, func(t *testing.T) {
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if tc.length != "" {
					w.Header().Set("Content-Length", tc.length)
				}
				w.WriteHeader(tc.status)
				_, _ = io.WriteString(w, tc.body)
			}))
			defer srv.Close()
			err := NewWardClient(srv.URL).VerifyAppUser(t.Context(), app, user, "Bearer test")
			if !errors.Is(err, tc.want) {
				t.Fatalf("VerifyAppUser = %v, want %v", err, tc.want)
			}
		})
	}
}
