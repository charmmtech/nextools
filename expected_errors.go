package nextools

import (
	"context"
	"errors"
	"net"
	"strings"

	"connectrpc.com/connect"
)

type alwaysReported struct{ error }

func (e alwaysReported) Unwrap() error { return e.error }

// AlwaysReport marks an error that looks like an ordinary refusal but needs someone's attention,
// such as a payout to a person who has no wallet. The message and the answer's code don't change:
//
//	connect.NewError(connect.CodeNotFound, nextools.AlwaysReport(err))
func AlwaysReport(err error) error {
	if err == nil {
		return nil
	}
	return alwaysReported{err}
}

// Services often answer "not found" when they really couldn't reach their database, and the
// original error only survives as text.
var brokenDependency = []string{
	"failed to connect",
	"connection refused",
	"connection reset",
	"broken pipe",
	"bad connection",
	"dial tcp",
	"server misbehaving",
	"no such host",
	"timeout",
	"deadline exceeded",
	"unexpected eof",
	"too many clients",
	"too many connections",
	"sqlstate",
}

// isOrdinaryRefusal says whether a failed RPC is a normal answer rather than a fault: something
// doesn't exist or already does, the caller may not do this, or they left before the answer.
//
// Invalid arguments and failed preconditions stay reported, because here they often mean that one
// of our own services or apps sent something wrong or that a setting is missing.
func isOrdinaryRefusal(ctx context.Context, err error, byClient bool) bool {
	if marked := (alwaysReported{}); errors.As(err, &marked) {
		return false
	}
	code := connect.CodeOf(err)
	if code == connect.CodeCanceled || errors.Is(err, context.Canceled) || errors.Is(ctx.Err(), context.Canceled) {
		return true
	}

	switch code {
	case connect.CodeNotFound, connect.CodeAlreadyExists:
	case connect.CodePermissionDenied, connect.CodeUnauthenticated:
		// Refused by another service: our own credentials or roles are wrong.
		if byClient {
			return false
		}
	default:
		return false
	}

	text := strings.ToLower(err.Error())
	if strings.Contains(text, "context canceled") {
		return true
	}
	var network net.Error
	if errors.As(err, &network) {
		return false
	}
	for _, sign := range brokenDependency {
		if strings.Contains(text, sign) {
			return false
		}
	}
	return true
}
