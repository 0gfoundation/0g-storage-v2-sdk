package transfer

import (
	"context"
	"errors"
	"fmt"
	"reflect"
	"strings"
	"testing"
	"time"

	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	"github.com/0gfoundation/0g-storage-v2-sdk/0g-storage-common/placement"
	layoutv1 "github.com/0gfoundation/0g-storage-v2-sdk/0g-storage-common/proto/gen/layoutv1"
	storagev1 "github.com/0gfoundation/0g-storage-v2-sdk/0g-storage-common/proto/gen/storagev1"
	"github.com/0gfoundation/0g-storage-v2-sdk/0g-storage-common/rpcdetail"
)

// reconfigPendingMsg is the message the layout's seal-wave refusal carries,
// which no client reads.
const reconfigPendingMsg = "reconfiguration in progress; retry shortly — if it is stuck, resume or abort via layoutctl"

// reconfigPendingErr builds the layout's transient seal-wave refusal as
// placement.Refuse builds it, wrapped exactly as placement.Client.Tokens wraps
// it ("placement: NextTokens: %w").
func reconfigPendingErr() error {
	return fmt.Errorf("placement: NextTokens: %w", placement.Refuse(codes.FailedPrecondition,
		layoutv1.RefusalReason_REFUSAL_REASON_RECONFIG_PENDING, reconfigPendingMsg))
}

// layoutRefusalErr is the layout's refusal for reason under code, as
// placement.Refuse builds it.
func layoutRefusalErr(code codes.Code, reason layoutv1.RefusalReason) error {
	return placement.Refuse(code, reason, "fake: refused, "+reason.String())
}

// V-11: the seal wave is told by its Refusal alone: a status saying
// "reconfiguration in progress" without one is no seal wave.
func TestIsReconfigPending(t *testing.T) {
	if !isReconfigPending(reconfigPendingErr()) {
		t.Fatal("wrapped reconfig-pending FailedPrecondition should be detected")
	}
	if isReconfigPending(status.Error(codes.FailedPrecondition, reconfigPendingMsg)) {
		t.Fatal("the phrase without the Refusal must not be treated as reconfig-pending")
	}
	// An account refusal is a PERSISTENT FailedPrecondition — it must not be
	// ridden through.
	funds := fmt.Errorf("placement: NextTokens: %w",
		placement.RefuseAccount(codes.FailedPrecondition, "no_funds", 0, "", "the account has no funds"))
	if isReconfigPending(funds) {
		t.Fatal("an account's no_funds refusal must not be treated as reconfig-pending")
	}
	if isReconfigPending(status.Error(codes.Unavailable, "reconfiguration in progress")) {
		t.Fatal("a non-FailedPrecondition code must not match even with the phrase")
	}
	if isReconfigPending(nil) {
		t.Fatal("nil must not match")
	}
}

// refusalErr is a node's refusal for reason under code: a storage.v1.Refusal
// as the status's one detail.
func refusalErr(code codes.Code, reason storagev1.RefusalReason) error {
	return rpcdetail.Status(code, "refused", &storagev1.Refusal{Reason: reason})
}

// verdict is which way the client goes with a node's answer.
type verdict struct {
	wrongEpoch bool // wait for the epoch, then restart the chain
	full       bool // the node is full (IsNodeFull): re-token at once
	busy       bool // read another copy; back off only when every copy is busy
	overwrite  bool // read the entry back
	// capability is the reason a hard error names: a capability no re-token
	// can make good.
	capability storagev1.RefusalReason
}

func verdictOf(err error) verdict {
	return verdict{wrongEpoch: isWrongEpoch(err), full: isCapacityExhausted(err), busy: isNodeBusy(err),
		overwrite: isOverwrite(err), capability: permanentCapabilityRefusal(err)}
}

// NR-06: the client acts on a node refusal's reason, under its table code or
// any other; a status without a Refusal names no reason, whatever its code.
func TestNodeRefusalsAreReadByReason(t *testing.T) {
	const (
		wrongEpoch = storagev1.RefusalReason_REFUSAL_REASON_WRONG_EPOCH
		capacity   = storagev1.RefusalReason_REFUSAL_REASON_CAPACITY_EXHAUSTED
		outOfSpace = storagev1.RefusalReason_REFUSAL_REASON_OUT_OF_SPACE
		busy       = storagev1.RefusalReason_REFUSAL_REASON_NODE_BUSY
		missing    = storagev1.RefusalReason_REFUSAL_REASON_WRITE_CAPABILITY_MISSING
		invalid    = storagev1.RefusalReason_REFUSAL_REASON_WRITE_CAPABILITY_INVALID
		expired    = storagev1.RefusalReason_REFUSAL_REASON_WRITE_CAPABILITY_EXPIRED
		mismatch   = storagev1.RefusalReason_REFUSAL_REASON_WRITE_CAPABILITY_USER_MISMATCH
		outOfRange = storagev1.RefusalReason_REFUSAL_REASON_WRITE_CAPABILITY_OUT_OF_RANGE
		overwrite  = storagev1.RefusalReason_REFUSAL_REASON_OVERWRITE
	)
	for _, tc := range []struct {
		name string
		err  error
		want verdict
	}{
		{"WRONG_EPOCH", refusalErr(codes.FailedPrecondition, wrongEpoch), verdict{wrongEpoch: true}},
		{"WRONG_EPOCH under Unavailable", refusalErr(codes.Unavailable, wrongEpoch), verdict{wrongEpoch: true}},
		{"bare FailedPrecondition", status.Error(codes.FailedPrecondition, "no details"), verdict{}},
		{"CAPACITY_EXHAUSTED", refusalErr(codes.ResourceExhausted, capacity), verdict{full: true}},
		{"CAPACITY_EXHAUSTED under FailedPrecondition", refusalErr(codes.FailedPrecondition, capacity), verdict{full: true}},
		{"OUT_OF_SPACE", refusalErr(codes.ResourceExhausted, outOfSpace), verdict{full: true}},
		{"OUT_OF_SPACE under Internal", refusalErr(codes.Internal, outOfSpace), verdict{full: true}},
		{"bare ResourceExhausted", status.Error(codes.ResourceExhausted, "overloaded"), verdict{}},
		{"NODE_BUSY", refusalErr(codes.ResourceExhausted, busy), verdict{busy: true}},
		{"NODE_BUSY under Unavailable", refusalErr(codes.Unavailable, busy), verdict{busy: true}},
		{"WRITE_CAPABILITY_MISSING", refusalErr(codes.PermissionDenied, missing), verdict{capability: missing}},
		{"WRITE_CAPABILITY_INVALID", refusalErr(codes.PermissionDenied, invalid), verdict{capability: invalid}},
		{"WRITE_CAPABILITY_USER_MISMATCH", refusalErr(codes.PermissionDenied, mismatch), verdict{capability: mismatch}},
		{"WRITE_CAPABILITY_OUT_OF_RANGE under Internal", refusalErr(codes.Internal, outOfRange), verdict{capability: outOfRange}},
		{"WRITE_CAPABILITY_EXPIRED re-tokens", refusalErr(codes.PermissionDenied, expired), verdict{}},
		{"OVERWRITE", refusalErr(codes.AlreadyExists, overwrite), verdict{overwrite: true}},
		{"OVERWRITE under Internal", refusalErr(codes.Internal, overwrite), verdict{overwrite: true}},
		{"CAPACITY_EXHAUSTED under AlreadyExists", refusalErr(codes.AlreadyExists, capacity), verdict{full: true}},
		{"bare AlreadyExists", status.Error(codes.AlreadyExists, "exists"), verdict{}},
		{"plain", errors.New("plain"), verdict{}},
		{"nil", nil, verdict{}},
	} {
		if got := verdictOf(tc.err); got != tc.want {
			t.Errorf("%s: %+v, want %+v", tc.name, got, tc.want)
		}
	}
}

// NR-07: isTransient retries a node's refusal on its retry alone, under
// whatever code it arrives — a full node, a wrong epoch or a refused
// capability is never retried as it is, however transient its code — and a
// status without a refusal by its code: a bare ResourceExhausted is generic
// overload worth a backoff, unless it is the layout's refusal of a limit.
func TestIsTransientFollowsTheRefusalsRetry(t *testing.T) {
	refused := func(code codes.Code, reason storagev1.RefusalReason, retry bool) error {
		return rpcdetail.Status(code, "refused", &storagev1.Refusal{Reason: reason, Retry: retry})
	}
	cases := []struct {
		name string
		err  error
		want bool
	}{
		{"NODE_BUSY", nodeBusyErr(), true},
		{"WRONG_EPOCH", wrongEpochErr(3), false},
		{"CAPACITY_EXHAUSTED", capacityExhaustedErr(100, 100), false},
		{"OUT_OF_SPACE", outOfSpaceErr(), false},
		{"WRITE_CAPABILITY_EXPIRED", capabilityRefusalErr(storagev1.RefusalReason_REFUSAL_REASON_WRITE_CAPABILITY_EXPIRED), false},
		{"OVERWRITE", refusalErr(codes.AlreadyExists, storagev1.RefusalReason_REFUSAL_REASON_OVERWRITE), false},
		{"retry under FailedPrecondition", refused(codes.FailedPrecondition, storagev1.RefusalReason_REFUSAL_REASON_WRONG_EPOCH, true), true},
		{"no retry under Unavailable", refused(codes.Unavailable, storagev1.RefusalReason_REFUSAL_REASON_NODE_BUSY, false), false},
		{"layout retry budget", fmt.Errorf("placement: NextTokens: %w", layoutRefusalErr(codes.ResourceExhausted, layoutv1.RefusalReason_REFUSAL_REASON_RETRY_BUDGET)), false},
		{"layout pending cap", layoutRefusalErr(codes.ResourceExhausted, layoutv1.RefusalReason_REFUSAL_REASON_PENDING_CAP), false},
		{"layout stream unknown", layoutRefusalErr(codes.NotFound, layoutv1.RefusalReason_REFUSAL_REASON_STREAM_UNKNOWN), false},
		{"layout refusal under Unavailable", layoutRefusalErr(codes.Unavailable, layoutv1.RefusalReason_REFUSAL_REASON_NOT_A_WRITER), false},
		{"layout stripe down", layoutRefusalErr(codes.Unavailable, layoutv1.RefusalReason_REFUSAL_REASON_STRIPE_DOWN), true},
		{"layout seal wave", reconfigPendingErr(), true},
		{"bare ResourceExhausted", status.Error(codes.ResourceExhausted, "overloaded"), true},
		{"Unavailable", status.Error(codes.Unavailable, "down"), true},
		{"DeadlineExceeded", status.Error(codes.DeadlineExceeded, "slow"), true},
		{"Aborted", status.Error(codes.Aborted, "conflict"), true},
		{"Internal", status.Error(codes.Internal, "broken"), false},
		{"nil", nil, false},
	}
	for _, tc := range cases {
		if got := isTransient(tc.err); got != tc.want {
			t.Errorf("%s: isTransient(%v) = %v, want %v", tc.name, tc.err, got, tc.want)
		}
	}
}

// IsNodeFull finds a node's refusal for want of room, CAPACITY_EXHAUSTED or
// OUT_OF_SPACE, anywhere in an error's chain: under the ErrNotCommitted and
// the wrapping an upload's error carries, and in either branch of an error
// that wraps two. Anything else, a bare ResourceExhausted included, is not a
// full node.
func TestIsNodeFull(t *testing.T) {
	notCommitted := func(cause error) error {
		return fmt.Errorf("transfer: upload chunk 0: not committed after 4 attempts (last pos 3): %w",
			ErrNotCommitted{Pos: 3, Replica: "n1:9000", Cause: cause})
	}
	cases := []struct {
		name string
		err  error
		want bool
	}{
		{"capacity", capacityExhaustedErr(100, 100), true},
		{"out of space", outOfSpaceErr(), true},
		{"capacity under an upload's error", notCommitted(capacityExhaustedErr(100, 100)), true},
		{"out of space under an upload's error", notCommitted(outOfSpaceErr()), true},
		{"second of two wrapped errors", fmt.Errorf("%w (after %w)", status.Error(codes.Unavailable, "layout down"), notCommitted(outOfSpaceErr())), true},
		{"down node", notCommitted(status.Error(codes.Unavailable, "down")), false},
		{"broken node", notCommitted(status.Error(codes.Internal, "broken")), false},
		{"bare ResourceExhausted", status.Error(codes.ResourceExhausted, "overloaded"), false},
		{"no cause", ErrNotCommitted{Pos: 1, Replica: "n1:9000"}, false},
		{"plain", errors.New("plain"), false},
		{"nil", nil, false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := IsNodeFull(tc.err); got != tc.want {
				t.Errorf("IsNodeFull(%v) = %v, want %v", tc.err, got, tc.want)
			}
		})
	}
}

// CompleteUpload keeps the shared classifier except for ResourceExhausted: there
// it is gRPC refusing a positions list above the receive limit, which every
// retry meets again, so it is permanent with or without the capacity detail. A
// transport blip during Complete is still ridden out.
func TestIsCompleteTransient(t *testing.T) {
	cases := []struct {
		name string
		err  error
		want bool
	}{
		{"bare ResourceExhausted", status.Error(codes.ResourceExhausted, "grpc: received message larger than max"), false},
		{"capacity-detailed ResourceExhausted", capacityExhaustedErr(100, 100), false},
		{"Unavailable", status.Error(codes.Unavailable, "down"), true},
		{"DeadlineExceeded", status.Error(codes.DeadlineExceeded, "slow"), true},
		{"Aborted", status.Error(codes.Aborted, "conflict"), true},
		{"Internal", status.Error(codes.Internal, "broken"), false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := isCompleteTransient(tc.err); got != tc.want {
				t.Errorf("isCompleteTransient(%v) = %v, want %v", tc.err, got, tc.want)
			}
		})
	}
}

func TestRetokenRidesThroughSealWave(t *testing.T) {
	opts := Options{EpochWaitTimeout: 2 * time.Second, EpochWaitPoll: time.Millisecond}
	calls := 0
	next := func(context.Context) (uint64, error) {
		calls++
		if calls < 3 {
			return 0, reconfigPendingErr()
		}
		return 42, nil
	}
	pos, err := retoken(context.Background(), next, opts)
	if err != nil {
		t.Fatalf("retoken: unexpected error: %v", err)
	}
	if pos != 42 {
		t.Fatalf("retoken pos = %d, want 42", pos)
	}
	if calls != 3 {
		t.Fatalf("retoken called next %d times, want 3 (2 transient + 1 success)", calls)
	}
}

func TestRetokenReturnsNonTransientImmediately(t *testing.T) {
	opts := Options{EpochWaitTimeout: time.Hour, EpochWaitPoll: time.Millisecond}
	funds := fmt.Errorf("placement: NextTokens: %w",
		placement.RefuseAccount(codes.FailedPrecondition, "no_funds", 0, "", "the account has no funds"))
	calls := 0
	next := func(context.Context) (uint64, error) { calls++; return 0, funds }
	if _, err := retoken(context.Background(), next, opts); err == nil {
		t.Fatal("retoken should return the non-transient error, not ride through")
	}
	if calls != 1 {
		t.Fatalf("retoken called next %d times, want 1 (no ride-through for a persistent error)", calls)
	}
}

func TestRetokenTimesOut(t *testing.T) {
	opts := Options{EpochWaitTimeout: 30 * time.Millisecond, EpochWaitPoll: 5 * time.Millisecond}
	calls := 0
	next := func(context.Context) (uint64, error) { calls++; return 0, reconfigPendingErr() }
	_, err := retoken(context.Background(), next, opts)
	if err == nil {
		t.Fatal("retoken should fail once the window is exhausted")
	}
	want := fmt.Sprintf("transfer: re-token: reconfiguration still pending after waiting %v", opts.EpochWaitTimeout)
	if !strings.Contains(err.Error(), want) {
		t.Fatalf("timeout error %q should carry the decoration %q", err, want)
	}
	// The %w chain preserves the gRPC status, so the wrapped timeout error
	// still reads as the transient seal-wave rejection.
	if !isReconfigPending(err) {
		t.Fatalf("wrapped timeout error should still satisfy isReconfigPending, got %v", err)
	}
	if calls < 2 {
		t.Fatalf("retoken should have polled at least twice before the window closed, got %d", calls)
	}
}

// Caller cancellation mid-poll: retoken must honor ctx promptly instead of
// waiting out the (deliberately generous) EpochWaitTimeout window.
func TestRetokenCallerCancelMidPoll(t *testing.T) {
	opts := Options{EpochWaitTimeout: time.Hour, EpochWaitPoll: 5 * time.Millisecond}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	calls := 0
	next := func(context.Context) (uint64, error) {
		calls++
		if calls == 2 {
			cancel() // caller gives up while the wave is still pending
		}
		return 0, reconfigPendingErr()
	}
	start := time.Now()
	_, err := retoken(ctx, next, opts)
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("retoken after cancel: err = %v, want context.Canceled", err)
	}
	if calls != 2 {
		t.Fatalf("retoken called next %d times, want 2 (cancel lands in the wait after the second call)", calls)
	}
	if elapsed := time.Since(start); elapsed > time.Second {
		t.Fatalf("retoken took %v to honor the cancel; must not wait out the %v window", elapsed, opts.EpochWaitTimeout)
	}
}

// Poll pacing: the ride-through is paced by EpochWaitPoll, so the window
// admits at most EpochWaitTimeout/EpochWaitPoll waits — the loop cannot spin
// hot against the layout while the wave is pending.
func TestRetokenPollPacingBounded(t *testing.T) {
	opts := Options{EpochWaitTimeout: 100 * time.Millisecond, EpochWaitPoll: 20 * time.Millisecond}
	calls := 0
	next := func(context.Context) (uint64, error) { calls++; return 0, reconfigPendingErr() }
	if _, err := retoken(context.Background(), next, opts); err == nil {
		t.Fatal("retoken should fail once the window is exhausted")
	}
	// 100ms window / 20ms poll = 5 waits, so at most 6 calls (initial + one per
	// wait); allow one more for scheduling slop.
	if calls > 7 {
		t.Fatalf("retoken called next %d times in a 100ms/20ms window, want <= 7 (poll-paced, not hot)", calls)
	}
	if calls < 2 {
		t.Fatalf("retoken called next %d times, want >= 2 (the window must admit at least one paced retry)", calls)
	}
}

// 1. The zero-value Options resolves to exactly the documented defaults.
func TestOptions_WithDefaults_ZeroValue(t *testing.T) {
	got, err := Options{}.withDefaults()
	if err != nil {
		t.Fatalf("withDefaults: unexpected error: %v", err)
	}
	want := Options{
		RPCTimeout:             DefaultRPCTimeout,
		MinTransferRate:        DefaultMinTransferRate,
		RetriesPerReplica:      DefaultRetriesPerReplica,
		ReTokenAttempts:        DefaultReTokenAttempts,
		DownloadConcurrency:    DefaultDownloadConcurrency,
		UploadConcurrency:      DefaultUploadConcurrency,
		CompleteAttempts:       DefaultCompleteAttempts,
		CompleteRetryBackoff:   DefaultCompleteRetryBackoff,
		EpochWaitTimeout:       DefaultEpochWaitTimeout,
		EpochWaitPoll:          DefaultEpochWaitPoll,
		ControlPlaneWait:       DefaultControlPlaneWait,
		ControlPlaneBackoff:    DefaultControlPlaneBackoff,
		ControlPlaneMaxBackoff: DefaultControlPlaneMaxBackoff,
		RetryBackoff:           DefaultRetryBackoff,
		RetryMaxBackoff:        DefaultRetryMaxBackoff,
		RetryWindow:            DefaultRetryWindow,
		IdleConnTimeout:        DefaultIdleConnTimeout,
		UnreachableCooldown:    DefaultUnreachableCooldown,
	}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("withDefaults() = %+v, want %+v", got, want)
	}
}

// 2. Every explicitly set field is preserved unchanged (no default applied).
func TestOptions_WithDefaults_CustomValuesPreserved(t *testing.T) {
	custom := Options{
		RPCTimeout:             7 * time.Second,
		MinTransferRate:        1 << 20,
		RetriesPerReplica:      1,
		ReTokenAttempts:        1,
		DownloadConcurrency:    9,
		UploadConcurrency:      7,
		CompleteAttempts:       5,
		CompleteRetryBackoff:   30 * time.Millisecond,
		EpochWaitTimeout:       3 * time.Second,
		EpochWaitPoll:          100 * time.Millisecond,
		ControlPlaneWait:       2 * time.Second,
		ControlPlaneBackoff:    50 * time.Millisecond,
		ControlPlaneMaxBackoff: 400 * time.Millisecond,
		RetryBackoff:           10 * time.Millisecond,
		RetryMaxBackoff:        80 * time.Millisecond,
		RetryWindow:            -1,
		IdleConnTimeout:        -1,
		UnreachableCooldown:    -1,
		PrivateEndpoints:       map[uint64]string{4: "10.0.0.14:9000"},
	}
	got, err := custom.withDefaults()
	if err != nil {
		t.Fatalf("withDefaults: unexpected error: %v", err)
	}
	if !reflect.DeepEqual(got, custom) {
		t.Errorf("withDefaults() = %+v, want unchanged %+v", got, custom)
	}
}

// 3. A negative field is rejected with a clear "transfer: ..." error naming
// the field, and every other default is still zero-cost to reason about
// (the whole call fails, no partial resolution is returned).
func TestOptions_WithDefaults_NegativeRejected(t *testing.T) {
	cases := []struct {
		name string
		opts Options
	}{
		{"RPCTimeout", Options{RPCTimeout: -1}},
		{"MinTransferRate", Options{MinTransferRate: -1}},
		{"RetriesPerReplica", Options{RetriesPerReplica: -1}},
		{"ReTokenAttempts", Options{ReTokenAttempts: -1}},
		{"DownloadConcurrency", Options{DownloadConcurrency: -1}},
		{"UploadConcurrency", Options{UploadConcurrency: -1}},
		{"CompleteAttempts", Options{CompleteAttempts: -1}},
		{"EpochWaitTimeout", Options{EpochWaitTimeout: -1}},
		{"EpochWaitPoll", Options{EpochWaitPoll: -1}},
		{"RetryBackoff", Options{RetryBackoff: -1}},
		{"RetryMaxBackoff", Options{RetryMaxBackoff: -1}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			_, err := tc.opts.withDefaults()
			if err == nil {
				t.Fatalf("withDefaults(%+v): want error, got nil", tc.opts)
			}
			if !strings.HasPrefix(err.Error(), "transfer:") {
				t.Errorf("error %q should be prefixed \"transfer:\"", err)
			}
			if !strings.Contains(err.Error(), tc.name) {
				t.Errorf("error %q should name the offending field %s", err, tc.name)
			}
		})
	}
}

// ── control-plane retry ──────────────────────────────────────────────────────

// A transient control-plane failure is retried and the call succeeds, which is
// the whole point: a supervised layout restart takes a couple of seconds, and
// without this a two-second blip failed an upload that waiting would have
// completed.
func TestRetryControlPlaneRidesOutATransientOutage(t *testing.T) {
	opts, err := Options{ControlPlaneWait: 2 * time.Second, ControlPlaneBackoff: 5 * time.Millisecond}.withDefaults()
	if err != nil {
		t.Fatalf("withDefaults: %v", err)
	}
	calls := 0
	rerr := retryControlPlane(context.Background(), opts, "test", isTransient, func(context.Context) error {
		calls++
		if calls < 3 {
			return status.Error(codes.Unavailable, "layout restarting")
		}
		return nil
	})
	if rerr != nil {
		t.Fatalf("retryControlPlane: %v", rerr)
	}
	if calls != 3 {
		t.Errorf("call count = %d, want 3 (two failures then success)", calls)
	}
}

// A NON-transient failure is returned on the first attempt. Retrying a
// PermissionDenied or a FailedPrecondition such as an account refusal would
// only delay an answer the caller needs immediately, and would multiply a
// deliberate rejection into seconds of pointless waiting.
func TestRetryControlPlaneDoesNotRetryDeliberateRejections(t *testing.T) {
	opts, err := Options{ControlPlaneWait: time.Minute}.withDefaults()
	if err != nil {
		t.Fatalf("withDefaults: %v", err)
	}
	for _, code := range []codes.Code{
		codes.PermissionDenied,   // caller auth
		codes.FailedPrecondition, // an account refusal
		codes.InvalidArgument,    // malformed request
		codes.NotFound,
	} {
		calls := 0
		start := time.Now()
		rerr := retryControlPlane(context.Background(), opts, "test", isTransient, func(context.Context) error {
			calls++
			return status.Error(code, "deliberate")
		})
		if status.Code(rerr) != code {
			t.Errorf("%v: returned %v, want the original code", code, status.Code(rerr))
		}
		if calls != 1 {
			t.Errorf("%v: called %d times, want exactly 1", code, calls)
		}
		if elapsed := time.Since(start); elapsed > time.Second {
			t.Errorf("%v: took %v — a deliberate rejection must not wait", code, elapsed)
		}
	}
}

// The budget is a real ceiling: a permanently unavailable control plane fails
// rather than retrying forever, and the error names both the budget and the
// attempt count so an operator can see it was waited on.
func TestRetryControlPlaneGivesUpAtTheBudget(t *testing.T) {
	opts, err := Options{ControlPlaneWait: 150 * time.Millisecond, ControlPlaneBackoff: 10 * time.Millisecond}.withDefaults()
	if err != nil {
		t.Fatalf("withDefaults: %v", err)
	}
	calls := 0
	start := time.Now()
	rerr := retryControlPlane(context.Background(), opts, "reserve tokens", isTransient, func(context.Context) error {
		calls++
		return status.Error(codes.Unavailable, "layout down")
	})
	if rerr == nil {
		t.Fatal("retryControlPlane against a permanently down control plane succeeded")
	}
	if elapsed := time.Since(start); elapsed > 3*time.Second {
		t.Errorf("took %v, want the call bounded near the 150ms budget", elapsed)
	}
	if calls < 2 {
		t.Errorf("called %d times, want more than one attempt inside the budget", calls)
	}
	for _, want := range []string{"reserve tokens", "still unavailable"} {
		if !strings.Contains(rerr.Error(), want) {
			t.Errorf("error %q should contain %q", rerr, want)
		}
	}
	// The gRPC status must survive the wrapping, so callers can still classify it.
	if status.Code(rerr) != codes.Unavailable {
		t.Errorf("wrapped error lost its status: code = %v, want Unavailable", status.Code(rerr))
	}
}

// A negative budget disables retrying — the escape hatch for a caller that wants
// the first failure immediately.
func TestRetryControlPlaneNegativeBudgetDisablesRetry(t *testing.T) {
	opts, err := Options{ControlPlaneWait: -1}.withDefaults()
	if err != nil {
		t.Fatalf("withDefaults: %v", err)
	}
	calls := 0
	rerr := retryControlPlane(context.Background(), opts, "test", isTransient, func(context.Context) error {
		calls++
		return status.Error(codes.Unavailable, "down")
	})
	if status.Code(rerr) != codes.Unavailable {
		t.Errorf("returned %v, want Unavailable", status.Code(rerr))
	}
	if calls != 1 {
		t.Errorf("called %d times with retrying disabled, want 1", calls)
	}
}

// A cancelled context stops the retry loop promptly rather than sleeping out the
// remaining budget.
func TestRetryControlPlaneHonoursContextCancellation(t *testing.T) {
	opts, err := Options{ControlPlaneWait: time.Minute, ControlPlaneBackoff: 10 * time.Millisecond}.withDefaults()
	if err != nil {
		t.Fatalf("withDefaults: %v", err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	calls := 0
	start := time.Now()
	rerr := retryControlPlane(ctx, opts, "test", isTransient, func(context.Context) error {
		calls++
		if calls == 2 {
			cancel()
		}
		return status.Error(codes.Unavailable, "down")
	})
	if !errors.Is(rerr, context.Canceled) {
		t.Errorf("returned %v, want context.Canceled", rerr)
	}
	if elapsed := time.Since(start); elapsed > 5*time.Second {
		t.Errorf("took %v after cancellation, want a prompt return", elapsed)
	}
}

// A capacity refusal is NOT retried here even though its code is
// ResourceExhausted: a node's CAPACITY_EXHAUSTED carries no retry, and no
// amount of waiting on the control plane frees space. The data plane decides
// the same way, and sharing isTransient is what keeps the two consistent.
func TestRetryControlPlaneDoesNotRetryCapacityExhaustion(t *testing.T) {
	opts, err := Options{ControlPlaneWait: time.Minute}.withDefaults()
	if err != nil {
		t.Fatalf("withDefaults: %v", err)
	}
	calls := 0
	rerr := retryControlPlane(context.Background(), opts, "test", isTransient, func(context.Context) error {
		calls++
		return capacityExhaustedErr(100, 100)
	})
	if rerr == nil {
		t.Fatal("a capacity rejection was swallowed")
	}
	if calls != 1 {
		t.Errorf("called %d times for a capacity rejection, want 1", calls)
	}
}

// V-11: a layout refusal whose retry is false — a limit the caller reached,
// a stream refusal, an account refusal — is returned at once under every
// code it is sent with, ResourceExhausted and Unavailable included: the same
// request is refused the same way until someone acts, so a retry only
// delays the answer and then calls it "still unavailable". The refusal is
// returned as is, its detail intact.
func TestRetryControlPlaneDoesNotRetryLayoutRefusals(t *testing.T) {
	opts, err := Options{ControlPlaneWait: 300 * time.Millisecond, ControlPlaneBackoff: 5 * time.Millisecond}.withDefaults()
	if err != nil {
		t.Fatalf("withDefaults: %v", err)
	}
	for _, refusal := range []error{
		layoutRefusalErr(codes.ResourceExhausted, layoutv1.RefusalReason_REFUSAL_REASON_RETRY_BUDGET),
		layoutRefusalErr(codes.ResourceExhausted, layoutv1.RefusalReason_REFUSAL_REASON_PENDING_CAP),
		layoutRefusalErr(codes.ResourceExhausted, layoutv1.RefusalReason_REFUSAL_REASON_KV_RECORD_CAP),
		layoutRefusalErr(codes.NotFound, layoutv1.RefusalReason_REFUSAL_REASON_STREAM_UNKNOWN),
		placement.RefuseAccount(codes.FailedPrecondition, "no_funds", 0, "https://console.example", "fake: refused, no_funds"),
		layoutRefusalErr(codes.PermissionDenied, layoutv1.RefusalReason_REFUSAL_REASON_NOT_A_WRITER),
		layoutRefusalErr(codes.Unavailable, layoutv1.RefusalReason_REFUSAL_REASON_STREAM_DROPPED),
		// V-11: the seal wave's phrase without its Refusal is no seal wave.
		status.Error(codes.FailedPrecondition, reconfigPendingMsg),
	} {
		calls := 0
		rerr := retryControlPlane(context.Background(), opts, "test", isTransient, func(context.Context) error {
			calls++
			return refusal
		})
		if calls != 1 {
			t.Errorf("%v: called %d times, want 1", refusal, calls)
		}
		if rerr != refusal {
			t.Errorf("%v: returned %v, want the refusal itself", refusal, rerr)
		}
	}
}
