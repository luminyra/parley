package rtc

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"net"
	"net/http"
	"net/url"
	"time"

	"github.com/luminyra/parley/internal/media"
)

// validCallback reports whether the node may send key to an address of the
// application. It leaves the host only encrypted.
func validCallback(endpoint, key string) bool {
	u, err := url.Parse(endpoint)
	return err == nil && u.Hostname() != "" && u.User == nil && u.RawQuery == "" && !u.ForceQuery && u.Fragment == "" && len(key) >= 32 &&
		(u.Scheme == "https" || u.Scheme == "http" && (u.Hostname() == "localhost" || net.ParseIP(u.Hostname()).IsLoopback()))
}

func callbackClient(timeout time.Duration) *http.Client {
	return &http.Client{Timeout: timeout, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
}

// SetManagedAdmission configures the business permission check for a dedicated
// node. Configure it before starting either listener.
func (n *Node) SetManagedAdmission(endpoint, key string) error {
	if endpoint == "" && key == "" {
		n.authorizeManaged = nil
		return nil
	}
	if !validCallback(endpoint, key) {
		return errors.New("invalid managed admission URL or key")
	}
	client := callbackClient(4 * time.Second)
	n.authorizeManaged = func(ctx context.Context, j media.Join) bool {
		b, err := json.Marshal(struct {
			SessionID, Identity string
			Generation          int64
		}{j.SessionID, j.Identity, j.Generation})
		if err != nil {
			return false
		}
		req, err := http.NewRequestWithContext(ctx, http.MethodPost, endpoint, bytes.NewReader(b))
		if err != nil {
			return false
		}
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("Authorization", "Bearer "+key)
		res, err := client.Do(req)
		if err != nil {
			return false
		}
		defer res.Body.Close()
		return res.StatusCode == http.StatusNoContent
	}
	return nil
}
