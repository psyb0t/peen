package telegram

import (
	"context"
	"errors"
	"net/http"
	"strconv"
	"time"

	"github.com/psyb0t/ctxerrors"
	"github.com/psyb0t/ctxerrors/commerr"
)

// Never wrap external errors. net/http embeds the credential-bearing URL in
// url.Error, and bodies and transport errors may contain arbitrary secrets.
func requestFailure(ctx context.Context) error {
	if err := ctx.Err(); err != nil {
		return ctxerrors.Wrap(err, "Telegram request ended")
	}

	return ctxerrors.Wrap(commerr.ErrUnavailable, "Telegram request failed")
}

// APIError is a failure Telegram itself reported, through an HTTP status or
// an `ok: false` envelope. It carries only the integer code and the delay
// Telegram asked for, which hold no secret. The envelope's `description` is
// left out because Telegram may echo request data in it.
type APIError struct {
	// Code is the envelope's error_code, or the HTTP status when the body
	// named none.
	Code int

	// RetryAfter is how long Telegram asked the caller to wait. It is zero
	// unless the response carried parameters.retry_after.
	RetryAfter time.Duration
}

func (e *APIError) Error() string {
	if e.Code <= 0 {
		return "Telegram API error"
	}

	return "Telegram API error code " + strconv.Itoa(e.Code)
}

// Unwrap maps the code to the sentinel a caller branches on: a refused or
// revoked token, another poller or a webhook on the same bot, a rate limit.
// Any other code stays unavailable, as every request failure was.
func (e *APIError) Unwrap() error {
	switch e.Code {
	case http.StatusUnauthorized, http.StatusForbidden:
		return commerr.ErrPermissionDenied
	case http.StatusConflict:
		return commerr.ErrConflict
	case http.StatusTooManyRequests:
		return commerr.ErrRateLimited
	default:
		return commerr.ErrUnavailable
	}
}

// RetryAfter returns the delay Telegram asked for in err, or zero when err
// carries none.
func RetryAfter(err error) time.Duration {
	var apiErr *APIError
	if errors.As(err, &apiErr) {
		return apiErr.RetryAfter
	}

	return 0
}

func apiFailure(response apiResponse, status int) error {
	code := response.ErrorCode
	if code <= 0 && status != http.StatusOK {
		code = status
	}

	failure := &APIError{Code: code}

	if response.Parameters != nil && response.Parameters.RetryAfter > 0 {
		failure.RetryAfter = time.Duration(
			response.Parameters.RetryAfter) * time.Second
	}

	return ctxerrors.Wrap(failure, "Telegram request failed")
}

func invalidInput() error {
	return ctxerrors.Wrap(commerr.ErrValidationFailed,
		"invalid Telegram client input")
}

func invalidResponse() error {
	return ctxerrors.Wrap(commerr.ErrInvalidState,
		"invalid Telegram response")
}

func sizeFailure() error {
	return ctxerrors.Wrap(commerr.ErrOutOfRange,
		"Telegram content exceeds its size limit")
}
