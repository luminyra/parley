package meeting

import (
	"errors"
	"strings"
)

// Error represents a domain-level refusal or boundary condition with a stable
// machine-readable code. Transports map sentinel values to HTTP statuses or
// gRPC codes; private causes are never exposed through Error.
type Error struct {
	Code    string
	refusal bool
}

// Error returns the stable Parley error code.
func (e *Error) Error() string { return e.Code }

// IsRefusal reports whether e represents a caller-side refusal (invalid input,
// authorization, state conflict, quota) rather than a service failure.
func (e *Error) IsRefusal() bool { return e.refusal }

var (
	ErrInvalidArgument = &Error{Code: "PARLEY_INVALID_ARGUMENT", refusal: true}
	ErrUnauthenticated = &Error{Code: "PARLEY_UNAUTHENTICATED", refusal: true}
	ErrForbidden       = &Error{Code: "PARLEY_FORBIDDEN", refusal: true}
	ErrNotFound        = &Error{Code: "PARLEY_NOT_FOUND", refusal: true}
	ErrFull            = &Error{Code: "PARLEY_FULL", refusal: true}
	ErrConflict        = &Error{Code: "PARLEY_CONFLICT", refusal: true}
	ErrSessionEnded    = &Error{Code: "PARLEY_SESSION_ENDED", refusal: true}
	ErrQuotaExceeded   = &Error{Code: "PARLEY_QUOTA_EXCEEDED", refusal: true}
	// ErrNoCapacity means that no RTC node has room for the seats asked for.
	ErrNoCapacity           = &Error{Code: "PARLEY_NO_CAPACITY", refusal: false}
	ErrMediaUnavailable     = &Error{Code: "PARLEY_MEDIA_UNAVAILABLE", refusal: false}
	ErrIdentityUnavailable  = &Error{Code: "PARLEY_IDENTITY_UNAVAILABLE", refusal: false}
	ErrDirectoryUnavailable = &Error{Code: "PARLEY_DIRECTORY_UNAVAILABLE", refusal: false}
	// ErrSpeechUnsupported means that the room's RTC node has no address to
	// deliver speech to. Trying again does not help.
	ErrSpeechUnsupported = &Error{Code: "PARLEY_SPEECH_UNSUPPORTED", refusal: false}
)

// IsRefusal classifies domain errors for writ.Log so caller refusals log at
// info level while internal or dependency failures log at error level.
func IsRefusal(err error) bool {
	if e, ok := errors.AsType[*Error](err); ok {
		return e.refusal
	}
	return strings.HasPrefix(err.Error(), "PARLEY_")
}
