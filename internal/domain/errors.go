package domain

import "errors"

var (
	ErrOrderNotFound     = errors.New("order not found")
	ErrOrderNotConfirmed = errors.New("order is not confirmed yet")
	ErrJobNotFound       = errors.New("order has not been submitted for sync")
)

// ValidationError means the order data is wrong. Retrying cannot fix it.
// The message is shown to order takers, so it must not leak internals.
type ValidationError struct{ Msg string }

func (e *ValidationError) Error() string { return e.Msg }
