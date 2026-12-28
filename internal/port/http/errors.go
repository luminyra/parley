// Package http implements the inbound HTTP transport adapters for Parley's
// backend, guest, and Ward-authenticated admin endpoints.
package http

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"time"

	"github.com/luminyra/parley/internal/domain/meeting"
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
	case meeting.ErrMediaUnavailable, meeting.ErrIdentityUnavailable, meeting.ErrDirectoryUnavailable:
		return http.StatusServiceUnavailable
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
			var domErr *meeting.Error
			if errors.As(err, &domErr) {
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
	d := json.NewDecoder(r.Body)
	d.DisallowUnknownFields()
	if err := d.Decode(v); err != nil {
		return meeting.ErrInvalidArgument
	}
	if d.Decode(new(any)) != io.EOF {
		return meeting.ErrInvalidArgument
	}
	return nil
}
