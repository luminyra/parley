// Package http implements the inbound HTTP transport adapters for Parley's
// backend, guest, and Ward-authenticated admin endpoints.
package http

import (
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"net/http"
	"time"

	"github.com/luminyra/parley/internal/domain/meeting"
	"github.com/luminyra/trans"
)

type endpoint func(*http.Request) (any, error)

func httpStatus(err *meeting.Error) int {
	switch err {
	case meeting.ErrInvalidArgument:
		return http.StatusBadRequest
	case meeting.ErrUnauthenticated:
		return http.StatusUnauthorized
	case meeting.ErrForbidden:
		return http.StatusForbidden
	case meeting.ErrNotFound:
		return http.StatusNotFound
	case meeting.ErrFull, meeting.ErrConflict:
		return http.StatusConflict
	case meeting.ErrSessionEnded:
		return http.StatusGone
	case meeting.ErrQuotaExceeded:
		return http.StatusTooManyRequests
	case meeting.ErrNoCapacity, meeting.ErrMediaUnavailable, meeting.ErrIdentityUnavailable, meeting.ErrDirectoryUnavailable:
		return http.StatusServiceUnavailable
	case meeting.ErrSpeechUnsupported:
		return http.StatusNotImplemented
	default:
		return http.StatusInternalServerError
	}
}

func serve(f endpoint) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Cache-Control", "no-store")
		w.Header().Set("Content-Type", "application/json")
		ctx, cancel := context.WithTimeout(r.Context(), 8*time.Second)
		defer cancel()
		r = r.WithContext(ctx)
		r.Body = http.MaxBytesReader(w, r.Body, 8192)
		result, err := f(r)
		if err != nil {
			status := http.StatusInternalServerError
			code := "PARLEY_INTERNAL"
			if domErr, ok := errors.AsType[*meeting.Error](err); ok {
				status = httpStatus(domErr)
				code = domErr.Code
			} else {
				slog.Error("request failed", "route", r.Pattern, "type", "internal error")
			}
			w.WriteHeader(status)
			result = map[string]string{"code": code}
		}
		_ = json.NewEncoder(w).Encode(result)
	}
}

func decodeBody(r *http.Request, v any) error {
	body := trans.JSONBody{DisallowUnknownFields: true}
	if body.Decode(r.Body, v) != nil {
		return meeting.ErrInvalidArgument
	}
	return nil
}
