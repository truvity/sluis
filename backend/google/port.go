package google

// The library's driver is not called directly: it is served as the
// directory port (atoom.directory.v1alpha1) in this process and read
// through the port's client, so the adapter holds the reader to the
// contract any reader of that port is held to. Nothing listens anywhere.

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"strconv"
	"strings"

	"atoom.id/common/call"
	"atoom.id/directory"
	"atoom.id/directory/gen/atoom/directory/v1alpha1/directoryv1alpha1connect"
	"atoom.id/socket"
	"connectrpc.com/connect"

	"github.com/truvity/sluis/backend"
)

// What the provider answered, carried beside a refusal. The port itself
// says only what kind of failure it was, and a person fixing a grant needs
// the status and the provider's code.
const (
	statusHeader = "Sluis-Provider-Status"
	causeHeader  = "Sluis-Provider-Error-Bin"
)

// adminNotFound is the driver's own words for a configured account the
// directory answers 404 for.
const adminNotFound = "the configured account was not found"

// serve puts a driver behind the port and returns its client and the
// function that stops it. Each read has a server of its own, which costs
// nothing beside a call to Google and leaves nothing to close when a
// backend is replaced or disconnected.
func serve(d directory.Directory) (directoryv1alpha1connect.DirectoryServiceClient, func()) {
	path, handler := directory.NewHandler(d, directory.HandlerOptions{
		OnError: noteCause,
		Connect: []connect.HandlerOption{connect.WithInterceptors(carryCause{})},
	})
	client, stop := socket.InProcess(path, handler)
	return directoryv1alpha1connect.NewDirectoryServiceClient(client, "http://directory", call.ClientOptions()...), stop
}

type causeKey struct{}

// noteCause is the handler's report of the driver's error, which holds no
// credential and no token.
func noteCause(ctx context.Context, _ string, err error) {
	if held, ok := ctx.Value(causeKey{}).(*error); ok {
		*held = err
	}
}

// carryCause puts the driver's error of a call into the metadata of its
// refusal.
type carryCause struct{}

func (carryCause) WrapUnary(next connect.UnaryFunc) connect.UnaryFunc {
	return func(ctx context.Context, request connect.AnyRequest) (connect.AnyResponse, error) {
		var cause error
		response, err := next(context.WithValue(ctx, causeKey{}, &cause), request)
		return response, withCause(err, cause)
	}
}

func (carryCause) WrapStreamingClient(next connect.StreamingClientFunc) connect.StreamingClientFunc {
	return next
}

func (carryCause) WrapStreamingHandler(next connect.StreamingHandlerFunc) connect.StreamingHandlerFunc {
	return func(ctx context.Context, conn connect.StreamingHandlerConn) error {
		var cause error
		err := next(context.WithValue(ctx, causeKey{}, &cause), conn)
		return withCause(err, cause)
	}
}

func withCause(err, cause error) error {
	var refusal *connect.Error
	if cause == nil || !errors.As(err, &refusal) {
		return err
	}
	refusal.Meta().Set(causeHeader, connect.EncodeBinaryHeader([]byte(cause.Error())))
	var provider *directory.Error
	if errors.As(cause, &provider) {
		refusal.Meta().Set(statusHeader, strconv.Itoa(provider.Status))
	}
	return err
}

// reason marks what a retry may help with and says what a human can act
// on. A refusal with the code unavailable is a directory that could not be
// asked, or did not give a full answer.
func reason(err error) error {
	var refusal *connect.Error
	if !errors.As(err, &refusal) {
		return err
	}
	cause, decodeErr := connect.DecodeBinaryHeader(refusal.Meta().Get(causeHeader))
	if decodeErr == nil && len(cause) > 0 {
		err = fmt.Errorf("%w: %s", err, cause)
	}
	// The directory answered, and what it said is that the account this
	// backend acts as is not there. That is a fault a person fixes, not a
	// directory that could not be asked.
	if strings.Contains(string(cause), adminNotFound) {
		return fmt.Errorf("the admin account this key acts as was not found in the Workspace: %w", err)
	}
	if refusal.Code() == connect.CodeUnavailable {
		return fmt.Errorf("%w: %w", backend.ErrUnavailable, err)
	}
	switch refusal.Meta().Get(statusHeader) {
	case strconv.Itoa(http.StatusUnauthorized):
		return fmt.Errorf("unauthorized (401): the Workspace has not granted this key's client id the directory scopes, "+
			"or the impersonated admin does not exist in this tenant: %w", err)
	case strconv.Itoa(http.StatusForbidden):
		return fmt.Errorf("forbidden (403): the impersonated admin lacks the Admin console privileges to read "+
			"users and groups, or the Admin SDK API is not enabled: %w", err)
	default:
		return err
	}
}
