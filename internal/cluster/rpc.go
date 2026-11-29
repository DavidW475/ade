package cluster

import (
	"errors"

	"github.com/DavidW475/ade/internal/apperr"
)

// ErrNodeOffline is returned for calls and streams to a node that isn't connected.
var ErrNodeOffline = apperr.Conflict("node offline")

// errorKind maps an error to the kind sent in a Result.
func errorKind(err error) string {
	switch {
	case errors.Is(err, apperr.ErrNotFound):
		return "not_found"
	case errors.Is(err, apperr.ErrInvalid):
		return "invalid"
	case errors.Is(err, apperr.ErrConflict):
		return "conflict"
	}
	return ""
}

// resultError turns a Result's error back into an error of the same apperr kind.
func resultError(r *Result) error {
	if r.Error == "" {
		return nil
	}
	switch r.Kind {
	case "not_found":
		return apperr.NotFound("%s", r.Error)
	case "invalid":
		return apperr.Invalid("%s", r.Error)
	case "conflict":
		return apperr.Conflict("%s", r.Error)
	}
	return errors.New(r.Error)
}
