// Package service holds the business logic behind the API. Services
// return *apperror.AppError for anything the client should see.
package service

import (
	"errors"

	"gosync/internal/api/apperror"
)

// wrapInternal passes AppErrors through and wraps anything else as a 500
// with msg, keeping err as the logged cause.
func wrapInternal(err error, msg string) error {
	if err == nil {
		return nil
	}
	var ae *apperror.AppError
	if errors.As(err, &ae) {
		return ae
	}
	return apperror.Internal(msg, err)
}
