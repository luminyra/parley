package meeting

import (
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"strings"
)

const (
	AppKeyPrefix          = "parley_sk_"
	InvitationPrefix      = "parley_inv_"
	GuestCredentialPrefix = "parley_guest_"
	secretSuffixLength    = 43
)

// NewSecret generates a cryptographically random token with prefix.
func NewSecret(prefix string) string {
	b := make([]byte, 32)
	_, _ = rand.Read(b)
	return prefix + base64.RawURLEncoding.EncodeToString(b)
}

// HashSecret returns the SHA-256 digest stored for a credential or invitation.
func HashSecret(secret string) []byte {
	sum := sha256.Sum256([]byte(secret))
	return sum[:]
}

// ExtractBearer extracts a bearer secret with the required prefix and exact length.
func ExtractBearer(header, prefix string) (string, error) {
	k, ok := strings.CutPrefix(header, "Bearer ")
	if !ok || !strings.HasPrefix(k, prefix) || len(k) != len(prefix)+secretSuffixLength {
		return "", ErrUnauthenticated
	}
	return k, nil
}

// ExtractBackendKey requires exactly one Authorization header carrying a valid
// application backend key.
func ExtractBackendKey(headers []string) (string, error) {
	if len(headers) != 1 {
		return "", ErrUnauthenticated
	}
	return ExtractBearer(headers[0], AppKeyPrefix)
}
