package nextools

import (
	"context"
	"errors"
	"fmt"
	"io"
	"testing"

	"connectrpc.com/connect"
	"google.golang.org/protobuf/types/known/emptypb"
)

type recordingReporter struct{ reports []ErrorReport }

func (r *recordingReporter) Capture(_ context.Context, report ErrorReport) {
	r.reports = append(r.reports, report)
}

func (r *recordingReporter) Close() error { return nil }

func TestLoggingInterceptorReports(t *testing.T) {
	left, leave := context.WithCancel(context.Background())
	leave()
	refuse := func(code connect.Code, text string) error { return connect.NewError(code, errors.New(text)) }

	for _, tc := range []struct {
		name string
		ctx  context.Context
		err  error
		want bool
	}{
		{name: "success", err: nil},
		{name: "not found", err: refuse(connect.CodeNotFound, "user not found")},
		{name: "already exists", err: refuse(connect.CodeAlreadyExists, "category already exists")},
		{name: "not allowed", err: refuse(connect.CodePermissionDenied, "approved agent access is required")},
		{name: "signed out", err: refuse(connect.CodeUnauthenticated, "invalid token")},
		{name: "the caller left", ctx: left, err: refuse(connect.CodeInternal, "query failed")},
		{name: "a cancelled query", err: connect.NewError(connect.CodeInternal, context.Canceled)},
		{name: "a cancelled query kept as text", err: refuse(connect.CodeNotFound, "category not found: context canceled")},

		{name: "internal", err: refuse(connect.CodeInternal, "boom"), want: true},
		{name: "unavailable", err: refuse(connect.CodeUnavailable, "we can't check bank accounts right now"), want: true},
		{name: "a plain error", err: errors.New("boom"), want: true},
		{name: "invalid argument", err: refuse(connect.CodeInvalidArgument, "state: value is required"), want: true},
		{name: "failed precondition", err: refuse(connect.CodeFailedPrecondition, "token verification is not configured"), want: true},
		{name: "a database outage answered as not found", err: refuse(connect.CodeNotFound, "category not found: failed to connect to `user=charmm`"), want: true},
		{name: "a slow database answered as not found", err: connect.NewError(connect.CodeNotFound, fmt.Errorf("find: %w", context.DeadlineExceeded)), want: true},
		{name: "marked", err: connect.NewError(connect.CodeNotFound, AlwaysReport(errors.New("no wallet to pay into"))), want: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx := tc.ctx
			if ctx == nil {
				ctx = context.Background()
			}
			recorder := &recordingReporter{}
			logger := NewLoggerBuilder().WithOutput(io.Discard).WithErrorReporter(recorder).Build()
			logging := NewMiddlewareBuilder().WithLogger(logger).Build().UnaryLoggingInterceptor()

			_, err := logging(func(context.Context, connect.AnyRequest) (connect.AnyResponse, error) {
				return connect.NewResponse(&emptypb.Empty{}), tc.err
			})(ctx, connect.NewRequest(&emptypb.Empty{}))

			if err != tc.err {
				t.Fatalf("answer changed to %v", err)
			}
			if got := len(recorder.reports) > 0; got != tc.want {
				t.Fatalf("reported = %v, want %v", got, tc.want)
			}
		})
	}
}

func TestRefusedByAnotherService(t *testing.T) {
	ctx := context.Background()
	for code, ordinary := range map[connect.Code]bool{
		connect.CodeNotFound:         true,
		connect.CodeAlreadyExists:    true,
		connect.CodePermissionDenied: false,
		connect.CodeUnauthenticated:  false,
	} {
		if got := isOrdinaryRefusal(ctx, connect.NewError(code, errors.New("no")), true); got != ordinary {
			t.Errorf("%v: ordinary = %v, want %v", code, got, ordinary)
		}
	}
}

func TestAlwaysReportKeepsTheError(t *testing.T) {
	cause := errors.New("no wallet")
	marked := AlwaysReport(cause)
	if marked.Error() != "no wallet" || !errors.Is(marked, cause) || AlwaysReport(nil) != nil {
		t.Fatalf("AlwaysReport changed the error: %v", marked)
	}
}
