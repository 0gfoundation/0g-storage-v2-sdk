package transfer

import (
	"bytes"
	"context"
	"errors"
	"log"
	"net"
	"strings"
	"sync"
	"testing"
	"time"

	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/credentials/insecure"
	"google.golang.org/grpc/status"
	"google.golang.org/protobuf/proto"

	layoutv1 "github.com/0gfoundation/0g-storage-v2-sdk/0g-storage-common/proto/gen/layoutv1"
)

// visAnswer is one answer of visibilityLayout's.
type visAnswer struct {
	set  *layoutv1.SetFileVisibilityResponse
	end  *layoutv1.EndReadGrantsResponse
	stop *layoutv1.StopPayingResponse
	err  error
}

// visibilityLayout answers SetFileVisibility, EndReadGrants and StopPaying
// with answers in turn, the last for every call past them, and records the
// requests.
type visibilityLayout struct {
	layoutv1.UnimplementedLayoutServiceServer
	mu       sync.Mutex
	setReqs  []*layoutv1.SetFileVisibilityRequest
	endReqs  []*layoutv1.EndReadGrantsRequest
	stopReqs []*layoutv1.StopPayingRequest
	answers  []visAnswer
	calls    int
}

func (l *visibilityLayout) StopPaying(_ context.Context, req *layoutv1.StopPayingRequest) (*layoutv1.StopPayingResponse, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.stopReqs = append(l.stopReqs, req)
	a := l.next()
	return a.stop, a.err
}

func (l *visibilityLayout) next() visAnswer {
	l.calls++
	return l.answers[min(l.calls, len(l.answers))-1]
}

func (l *visibilityLayout) SetFileVisibility(_ context.Context, req *layoutv1.SetFileVisibilityRequest) (*layoutv1.SetFileVisibilityResponse, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.setReqs = append(l.setReqs, req)
	a := l.next()
	return a.set, a.err
}

func (l *visibilityLayout) EndReadGrants(_ context.Context, req *layoutv1.EndReadGrantsRequest) (*layoutv1.EndReadGrantsResponse, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.endReqs = append(l.endReqs, req)
	a := l.next()
	return a.end, a.err
}

// serveVisibility serves l plaintext and returns a connection to it.
func serveVisibility(t *testing.T, l layoutv1.LayoutServiceServer) *grpc.ClientConn {
	t.Helper()
	lis, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	gs := grpc.NewServer()
	layoutv1.RegisterLayoutServiceServer(gs, l)
	go func() { _ = gs.Serve(lis) }()
	t.Cleanup(gs.Stop)
	conn, err := grpc.NewClient(lis.Addr().String(), grpc.WithTransportCredentials(insecure.NewCredentials()))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { conn.Close() })
	return conn
}

// SetFileVisibility sends the user, hash, bits and payer, answers the state after
// the call, rides out a layout restart, and maps NotFound to ErrNoSuchFile;
// any other refusal comes back as it is, not retried.
func TestSetFileVisibilityDirect(t *testing.T) {
	hash := bytes.Repeat([]byte{7}, 32)
	l := &visibilityLayout{answers: []visAnswer{
		{err: status.Error(codes.Unavailable, "layout restarting")},
		{set: &layoutv1.SetFileVisibilityResponse{FileId: 9, Public: true, Object: true, AccountId: "11111111-2222-4333-8444-555555555555", PaidBy: "11111111-2222-4333-8444-555555555555"}},
	}}
	v, err := SetFileVisibility(context.Background(), serveVisibility(t, l), "0xabc", hash, true, true, OwnerPays, deleteOpts)
	want := Visibility{FileID: 9, Public: true, Object: true, AccountID: "11111111-2222-4333-8444-555555555555", PaidBy: "11111111-2222-4333-8444-555555555555"}
	if err != nil || v != want {
		t.Fatalf("SetFileVisibility = %+v, %v; want %+v", v, err, want)
	}
	asked := &layoutv1.SetFileVisibilityRequest{User: "0xabc", DataHash: hash, Public: true, Object: true, PaidBy: "owner"}
	if len(l.setReqs) != 2 || !proto.Equal(l.setReqs[1], asked) {
		t.Fatalf("requests = %v, want %v, retried once", l.setReqs, asked)
	}
	for code, want := range map[codes.Code]error{codes.NotFound: ErrNoSuchFile, codes.PermissionDenied: nil} {
		l := &visibilityLayout{answers: []visAnswer{{err: status.Error(code, "refused")}}}
		_, err := SetFileVisibility(context.Background(), serveVisibility(t, l), "0xabc", hash, false, false, ReadersPay, deleteOpts)
		if want != nil && !errors.Is(err, want) || want == nil && status.Code(err) != code || len(l.setReqs) != 1 {
			t.Errorf("%v: err = %v after %d calls; want %v kept, not retried", code, err, len(l.setReqs), code)
		}
	}
}

// Another account's agreement goes out with the payer it names
// (paid-by-design.md §4), and StopPaying sends the user, owner and hash and
// answers whether there was anything to stop, riding out a layout restart;
// a refusal comes back as it is.
func TestAnotherPayerDirect(t *testing.T) {
	hash := bytes.Repeat([]byte{7}, 32)
	agreed := Payer{Account: "0193a8f0-6c1e-7a00-8000-00000000000b", SignedAt: 1_800_000_000, Signature: bytes.Repeat([]byte{9}, 65)}
	l := &visibilityLayout{answers: []visAnswer{{set: &layoutv1.SetFileVisibilityResponse{FileId: 9, Public: true, PaidBy: agreed.Account}}}}
	if v, err := SetFileVisibility(context.Background(), serveVisibility(t, l), "0xabc", hash, true, false, agreed, deleteOpts); err != nil || v.PaidBy != agreed.Account {
		t.Fatalf("SetFileVisibility = %+v, %v; want it paid by %s", v, err, agreed.Account)
	}
	asked := &layoutv1.SetFileVisibilityRequest{User: "0xabc", DataHash: hash, Public: true, PaidBy: agreed.Account, PayerSignedAt: agreed.SignedAt, PayerSignature: agreed.Signature}
	if len(l.setReqs) != 1 || !proto.Equal(l.setReqs[0], asked) {
		t.Fatalf("requests = %v, want %v", l.setReqs, asked)
	}

	const owner = "11111111-2222-4333-8444-555555555555"
	l = &visibilityLayout{answers: []visAnswer{{err: status.Error(codes.Unavailable, "layout restarting")}, {stop: &layoutv1.StopPayingResponse{Stopped: true}}}}
	stopped, err := StopPaying(context.Background(), serveVisibility(t, l), "0xabc", owner, hash, deleteOpts)
	if want := (&layoutv1.StopPayingRequest{User: "0xabc", Owner: owner, DataHash: hash}); err != nil || !stopped || len(l.stopReqs) != 2 || !proto.Equal(l.stopReqs[1], want) {
		t.Fatalf("StopPaying = %v, %v, requests %v; want it stopped, asked %v twice", stopped, err, l.stopReqs, want)
	}
	l = &visibilityLayout{answers: []visAnswer{{err: status.Error(codes.PermissionDenied, "limit_publish")}}}
	if stopped, err := StopPaying(context.Background(), serveVisibility(t, l), "0xabc", owner, hash, deleteOpts); stopped || status.Code(err) != codes.PermissionDenied || len(l.stopReqs) != 1 {
		t.Errorf("refused: %v, %v after %d calls; want it kept, not retried", stopped, err, len(l.stopReqs))
	}
}

// A Client sets visibility over its own layout connection, as a relayer
// does for any user, carrying the user's statement.
func TestClient_SetFileVisibilityCarriesTheAuthorization(t *testing.T) {
	hash := bytes.Repeat([]byte{0xab}, 32)
	l := &visibilityLayout{answers: []visAnswer{{set: &layoutv1.SetFileVisibilityResponse{FileId: 4109, AccountId: "acct"}}}}
	c := newTestClient(t, serveVisibility(t, l), deleteOpts)
	auth := &layoutv1.RelayAuthorization{DataHash: hash, SignedAt: 1_793_354_400, Signature: make([]byte, 65)}
	v, err := c.SetFileVisibility(context.Background(), auth, "0xabc", hash, false, false, ReadersPay)
	if want := (Visibility{FileID: 4109, AccountID: "acct"}); err != nil || v != want {
		t.Fatalf("SetFileVisibility = %+v, %v; want %+v", v, err, want)
	}
	if req := l.setReqs[0]; req.GetUser() != "0xabc" || !bytes.Equal(req.GetDataHash(), hash) || !proto.Equal(req.GetAuthorization(), auth) {
		t.Errorf("request = %v, want the user, the hash and the authorization", req)
	}
}

// EndReadGrants sends the user and hash, rides out a layout restart, and
// answers the cutoff, the layout's clock; a refusal comes back as it is.
func TestEndReadGrantsDirect(t *testing.T) {
	hash := bytes.Repeat([]byte{7}, 32)
	l := &visibilityLayout{answers: []visAnswer{
		{err: status.Error(codes.Unavailable, "layout restarting")},
		{end: &layoutv1.EndReadGrantsResponse{FileId: 9, GrantsCutoff: 1_790_000_000}},
	}}
	g, err := EndReadGrants(context.Background(), serveVisibility(t, l), "0xabc", hash, deleteOpts)
	if want := (GrantsEnded{FileID: 9, Cutoff: time.Unix(1_790_000_000, 0).UTC()}); err != nil || g != want {
		t.Fatalf("EndReadGrants = %+v, %v; want %+v", g, err, want)
	}
	if asked := (&layoutv1.EndReadGrantsRequest{User: "0xabc", DataHash: hash}); len(l.endReqs) != 2 || !proto.Equal(l.endReqs[1], asked) {
		t.Fatalf("requests = %v, want %v, retried once", l.endReqs, asked)
	}
	l = &visibilityLayout{answers: []visAnswer{{err: status.Error(codes.PermissionDenied, "limit_publish")}}}
	if _, err := EndReadGrants(context.Background(), serveVisibility(t, l), "0xabc", hash, deleteOpts); status.Code(err) != codes.PermissionDenied || len(l.endReqs) != 1 {
		t.Fatalf("EndReadGrants refused = %v after %d calls; want PermissionDenied kept, not retried", err, len(l.endReqs))
	}
	l = &visibilityLayout{answers: []visAnswer{{err: status.Error(codes.NotFound, "no file")}}}
	c := newTestClient(t, serveVisibility(t, l), deleteOpts)
	if _, err := c.EndReadGrants(context.Background(), nil, "0xabc", hash); !errors.Is(err, ErrNoSuchFile) {
		t.Fatalf("Client.EndReadGrants of no file = %v; want ErrNoSuchFile", err)
	}
}

// A cutoff ahead of this clock, the layout's clock ahead of it, warns by
// how much; one at or behind it does not.
func TestEndReadGrantsWarnsWhenBehindTheLayout(t *testing.T) {
	const at = 1_790_000_000
	defer func(f func() time.Time) { clockNow = f }(clockNow)
	clockNow = func() time.Time { return time.Unix(at, 0) }
	var out bytes.Buffer
	defer log.SetOutput(log.Writer())
	log.SetOutput(&out)
	hash := bytes.Repeat([]byte{7}, 32)
	for _, cutoff := range []int64{at, at + 1, at - 5} {
		l := &visibilityLayout{answers: []visAnswer{{end: &layoutv1.EndReadGrantsResponse{FileId: 9, GrantsCutoff: cutoff}}}}
		if _, err := EndReadGrants(context.Background(), serveVisibility(t, l), "0xabc", hash, deleteOpts); err != nil {
			t.Fatal(err)
		}
	}
	if got := out.String(); strings.Count(got, "WARN") != 1 || !strings.Contains(got, "this clock is 1s behind the layout's") {
		t.Fatalf("logged %q; want one warning of 1s", got)
	}
}

// A carried EndReadGrants warns of no clock, even with the cutoff ahead of
// this one: the cutoff is the signer's signedAt, not this clock's.
func TestClient_EndReadGrantsCarriedWarnsOfNoClock(t *testing.T) {
	const at = 1_790_000_000
	defer func(f func() time.Time) { clockNow = f }(clockNow)
	clockNow = func() time.Time { return time.Unix(at, 0) }
	var out bytes.Buffer
	defer log.SetOutput(log.Writer())
	log.SetOutput(&out)
	hash := bytes.Repeat([]byte{7}, 32)
	l := &visibilityLayout{answers: []visAnswer{{end: &layoutv1.EndReadGrantsResponse{FileId: 9, GrantsCutoff: at + 5}}}}
	c := newTestClient(t, serveVisibility(t, l), deleteOpts)
	auth := &layoutv1.RelayAuthorization{DataHash: hash, SignedAt: at + 5, Signature: make([]byte, 65)}
	if _, err := c.EndReadGrants(context.Background(), auth, "0xabc", hash); err != nil {
		t.Fatal(err)
	}
	if !proto.Equal(l.endReqs[0].GetAuthorization(), auth) {
		t.Errorf("request = %v, want the authorization carried", l.endReqs[0])
	}
	if got := out.String(); got != "" {
		t.Fatalf("logged %q; want nothing for a carried call", got)
	}
}
