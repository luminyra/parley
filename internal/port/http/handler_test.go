package http

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/luminyra/parley/internal/application/meetings"
	"github.com/luminyra/parley/internal/domain/meeting"
)

func TestRejectWrongCredentialTypes(t *testing.T) {
	h := Handler(&meetings.Commands{}, meetings.Queries{})
	for _, path := range []string{"/v1/backend/meetings", "/v1/guest/redeem", "/v1/guest/ticket", "/v1/guest/leave"} {
		r := httptest.NewRequest(http.MethodPost, path, nil)
		r.Header.Set("Authorization", "Bearer arbitrary")
		w := httptest.NewRecorder()
		h.ServeHTTP(w, r)
		if w.Code != http.StatusUnauthorized {
			t.Fatalf("%s: got %d, want 401", path, w.Code)
		}
		if w.Header().Get("Cache-Control") != "no-store" {
			t.Fatalf("%s: missing no-store header", path)
		}
		var payload map[string]string
		if err := json.Unmarshal(w.Body.Bytes(), &payload); err != nil || payload["code"] != "PARLEY_UNAUTHENTICATED" {
			t.Fatalf("%s: unexpected body %s", path, w.Body.String())
		}
	}
}

func TestHTTPStatusMapping(t *testing.T) {
	cases := []struct {
		err  *meeting.Error
		want int
	}{
		{meeting.ErrInvalidArgument, http.StatusBadRequest},
		{meeting.ErrUnauthenticated, http.StatusUnauthorized},
		{meeting.ErrForbidden, http.StatusForbidden},
		{meeting.ErrNotFound, http.StatusNotFound},
		{meeting.ErrFull, http.StatusConflict},
		{meeting.ErrConflict, http.StatusConflict},
		{meeting.ErrSessionEnded, http.StatusGone},
		{meeting.ErrQuotaExceeded, http.StatusTooManyRequests},
		{meeting.ErrMediaUnavailable, http.StatusServiceUnavailable},
		{meeting.ErrIdentityUnavailable, http.StatusServiceUnavailable},
		{meeting.ErrDirectoryUnavailable, http.StatusServiceUnavailable},
	}
	for _, tc := range cases {
		if got := httpStatus(tc.err); got != tc.want {
			t.Errorf("%s: got %d, want %d", tc.err.Code, got, tc.want)
		}
	}
}

func TestDecodeBodyRejectsUnknownFieldsAndTrailingData(t *testing.T) {
	type payload struct {
		Name string `json:"name"`
	}
	for _, raw := range []string{`{"name":"ok","extra":1}`, `{"name":"ok"}{"name":"two"}`} {
		r := httptest.NewRequest(http.MethodPost, "/", strings.NewReader(raw))
		var dst payload
		if err := decodeBody(r, &dst); err != meeting.ErrInvalidArgument {
			t.Fatalf("body %s: got %v, want ErrInvalidArgument", raw, err)
		}
	}
}
