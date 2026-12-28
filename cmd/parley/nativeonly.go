//go:build parley_native

package main

import (
	"errors"
	"github.com/luminyra/parley/internal/meeting"
	"net/http"
)

func configureLiveKit(*meeting.Service, *http.ServeMux) error {
	return errors.New("native-only build: set PARLEY_MEDIA=native")
}
