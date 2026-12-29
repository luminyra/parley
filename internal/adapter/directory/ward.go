// Package directory implements the outbound Ward user-directory adapter used
// when operators link Parley application identities to Ward users.
package directory

import (
	"context"
	"net/http"
	"net/url"
	"strings"
	"time"

	"github.com/luminyra/parley/internal/application/meetings"
	"github.com/luminyra/parley/internal/domain/meeting"
	"github.com/luminyra/trans"
)

var _ meetings.Directory = (*WardClient)(nil)

// WardClient verifies that a Ward user exists under a specific Ward application
// using the operator's own bearer token.
type WardClient struct {
	issuer string
	client *http.Client
}

// NewWardClient creates a directory client pointing at the trusted Ward issuer.
func NewWardClient(issuer string) *WardClient {
	return &WardClient{
		issuer: strings.TrimRight(issuer, "/"),
		client: &http.Client{
			Timeout: 5 * time.Second,
			CheckRedirect: func(*http.Request, []*http.Request) error {
				return http.ErrUseLastResponse
			},
		},
	}
}

// VerifyAppUser asks the trusted issuer about appID/wardUserID with authHeader.
func (w *WardClient) VerifyAppUser(ctx context.Context, appID, wardUserID, authHeader string) error {
	// Ward app IDs are UUIDs.
	if !meeting.ValidUUID(appID) {
		return meeting.ErrInvalidArgument
	}
	req, err := http.NewRequestWithContext(
		ctx,
		http.MethodGet,
		w.issuer+"/v1/apps/"+url.PathEscape(appID)+"/users/"+url.PathEscape(wardUserID),
		nil,
	)
	if err != nil {
		return meeting.ErrDirectoryUnavailable
	}
	req.Header.Set("Authorization", authHeader)
	res, err := w.client.Do(req)
	if err != nil {
		return meeting.ErrDirectoryUnavailable
	}
	defer res.Body.Close()
	switch res.StatusCode {
	case http.StatusUnauthorized, http.StatusForbidden:
		return meeting.ErrForbidden
	case http.StatusNotFound:
		return meeting.ErrNotFound
	case http.StatusOK:
	default:
		return meeting.ErrDirectoryUnavailable
	}
	var result struct {
		UserID string `json:"userId"`
	}
	body := trans.JSONBody{MaxBytes: 64 << 10}
	if body.Decode(res.Body, &result) != nil || result.UserID == "" || !strings.EqualFold(result.UserID, wardUserID) {
		return meeting.ErrDirectoryUnavailable
	}
	return nil
}
