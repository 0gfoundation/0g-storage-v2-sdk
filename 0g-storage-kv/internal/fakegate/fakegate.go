// Package fakegate is a guarded KV instance's gate in Go, for the SDK's and
// kvload's tests: it checks a call's four x-0g-* entries, the window and
// the audience, recovers the signer from the statement rebuilt from the
// call's path, and holds the first message back until its SHA-256 is the
// signed one (kv-remote-access-design.md §4.5, §4.6); then it answers each
// method from canned replies. Each attempt is recorded.
package fakegate

import (
	"crypto/sha256"
	"encoding/hex"
	"net"
	"net/http"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/ethereum/go-ethereum/common"
	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/encoding"
	"google.golang.org/grpc/mem"
	"google.golang.org/grpc/metadata"
	"google.golang.org/grpc/status"
	"google.golang.org/protobuf/proto"

	"github.com/0gfoundation/0g-storage-v2-sdk/0g-storage-common/placement"
	kvinstancev1 "github.com/0gfoundation/0g-storage-v2-sdk/0g-storage-common/proto/gen/kvinstancev1"
	kvv1 "github.com/0gfoundation/0g-storage-v2-sdk/0g-storage-common/proto/gen/kvv1"
	layoutv1 "github.com/0gfoundation/0g-storage-v2-sdk/0g-storage-common/proto/gen/layoutv1"
	"github.com/0gfoundation/0g-storage-v2-sdk/0g-storage-common/relayauth"
)

// Gate is one fake instance: its domain, operator and the key it admits.
type Gate struct {
	Domain   relayauth.Domain // the testnet's when zero
	Operator common.Address   // the instance's operator address; DefaultOperator when zero
	Caller   common.Address   // the one key it admits
	Offset   time.Duration    // the instance's clock ahead of the test's
	Open     bool             // admits unsigned calls, as an open instance

	mu     sync.Mutex
	calls  []Call
	refuse map[string][]func(g *Gate) error // a method's next attempts' refusals, after the signer
}

// Call is one attempt as the gate saw it.
type Call struct {
	Method   string
	Signed   bool
	SignedAt uint64
	Salt     []byte // a Commit header's
	Code     codes.Code

	dateAtSignedAt bool // the answer's date is SignedAt's second
}

// saltSize is the bytes of salt a guarded instance requires in a Commit's
// header (kv-remote-access-design.md §4.2).
const saltSize = 16

// rawMsg is a request message's bytes, as they came.
type rawMsg struct{ b []byte }

// rawCodec hands the gate a first message's bytes, and encodes its answers.
type rawCodec struct{}

func (rawCodec) Name() string { return "proto" }
func (rawCodec) Marshal(v any) (mem.BufferSlice, error) {
	return encoding.GetCodecV2("proto").Marshal(v)
}
func (rawCodec) Unmarshal(d mem.BufferSlice, v any) error {
	if r, ok := v.(*rawMsg); ok {
		r.b = d.Materialize()
		return nil
	}
	return encoding.GetCodecV2("proto").Unmarshal(d, v)
}

// DefaultOperator is the operator address of a Gate that names none.
var DefaultOperator = common.HexToAddress("0x5aAeb6053F3E94C9b9A09f33669435E7Ef1BeAed")

// Start serves g on a loopback port, in plaintext unless opts give
// credentials, until t ends, and returns its address.
func Start(t testing.TB, g *Gate, opts ...grpc.ServerOption) string {
	t.Helper()
	if g.Domain == (relayauth.Domain{}) {
		g.Domain = relayauth.Testnet()
	}
	if g.Operator == (common.Address{}) {
		g.Operator = DefaultOperator
	}
	lis, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	s := grpc.NewServer(append(opts, grpc.ForceServerCodecV2(rawCodec{}), grpc.UnknownServiceHandler(g.handle))...)
	go func() { _ = s.Serve(lis) }()
	t.Cleanup(s.Stop)
	return lis.Addr().String()
}

func (g *Gate) now() time.Time {
	g.mu.Lock()
	defer g.mu.Unlock()
	return time.Now().Add(g.Offset)
}

// Shift moves the instance's clock by d.
func (g *Gate) Shift(d time.Duration) {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.Offset += d
}

// RefuseNext makes the next attempt of method, once its signer passed,
// fail with what f returns.
func (g *Gate) RefuseNext(method string, f func(g *Gate) error) {
	g.mu.Lock()
	defer g.mu.Unlock()
	if g.refuse == nil {
		g.refuse = map[string][]func(*Gate) error{}
	}
	g.refuse[method] = append(g.refuse[method], f)
}

func (g *Gate) takeRefusal(method string) func(*Gate) error {
	g.mu.Lock()
	defer g.mu.Unlock()
	fs := g.refuse[method]
	if len(fs) == 0 {
		return nil
	}
	g.refuse[method] = fs[1:]
	return fs[0]
}

// Seen is every attempt so far.
func (g *Gate) Seen() []Call {
	g.mu.Lock()
	defer g.mu.Unlock()
	return append([]Call(nil), g.calls...)
}

// Methods is the method of every attempt, short names.
func (g *Gate) Methods() []string {
	var out []string
	for _, c := range g.Seen() {
		out = append(out, c.Method[strings.LastIndexByte(c.Method, '/')+1:])
	}
	return out
}

// Expired is the refusal of a statement outside the window.
func Expired(*Gate) error {
	return placement.Refuse(codes.Unauthenticated, layoutv1.RefusalReason_REFUSAL_REASON_AUTHORIZATION_EXPIRED, "signature expired; correct the clock from date")
}

// ExpiredAtSignedAt is Expired with the answer's date at the statement's
// own signedAt, so a correction from it moves no signing clock.
func ExpiredAtSignedAt(g *Gate) error { return dateAtSignedAt{Expired(g)} }

// dateAtSignedAt marks a refusal whose answer's date is its statement's
// signedAt.
type dateAtSignedAt struct{ error }

// one is md's single value of key, and whether there was exactly one.
func one(md metadata.MD, key string) (string, bool) {
	v := md.Get(key)
	return strings.Join(v, ""), len(v) == 1
}

func hex0x(s string, n int) ([]byte, bool) {
	if !strings.HasPrefix(s, "0x") || len(s) != 2+2*n {
		return nil, false
	}
	b, err := hex.DecodeString(s[2:])
	return b, err == nil
}

func (g *Gate) handle(_ any, ss grpc.ServerStream) (err error) {
	method, _ := grpc.MethodFromServerStream(ss)
	call := Call{Method: method}
	defer func() {
		date := g.now()
		if call.dateAtSignedAt {
			date = time.Unix(int64(call.SignedAt), 0)
		}
		ss.SetTrailer(metadata.Pairs("date", date.UTC().Format(http.TimeFormat),
			"x-0g-instance", strings.ToLower(g.Operator.Hex()),
			"x-0g-domain", strconv.FormatUint(g.Domain.ChainID, 10)+":"+g.Domain.VerifyingContract.Hex()))
		call.Code = status.Code(err)
		g.mu.Lock()
		g.calls = append(g.calls, call)
		g.mu.Unlock()
	}()
	md, _ := metadata.FromIncomingContext(ss.Context())
	sigS, ok1 := one(md, "x-0g-signature")
	atS, ok2 := one(md, "x-0g-signed-at")
	bodyS, ok3 := one(md, "x-0g-body-sha256")
	instS, ok4 := one(md, "x-0g-instance")
	unauth := status.Error(codes.Unauthenticated, "unauthenticated")
	var body []byte
	switch {
	case !ok1 && !ok2 && !ok3 && !ok4 && g.Open:
	case !ok1 || !ok2 || !ok3 || !ok4:
		return unauth
	default:
		call.Signed = true
		sig, okS := hex0x(sigS, 65)
		signedAt, errAt := strconv.ParseUint(atS, 10, 64)
		var okB, okI bool
		body, okB = hex0x(bodyS, 32)
		inst, okI := hex0x(instS, 20)
		if !okS || errAt != nil || !okB || !okI {
			return unauth
		}
		call.SignedAt = signedAt
		if !relayauth.Within(signedAt, g.now(), 300*time.Second) {
			return Expired(g)
		}
		if common.BytesToAddress(inst) != g.Operator {
			return placement.Refuse(codes.Unauthenticated, layoutv1.RefusalReason_REFUSAL_REASON_AUTHORIZATION_MISMATCH, "signed for another instance; see x-0g-instance")
		}
		signer, err := relayauth.Recover(g.Domain, relayauth.Statement{
			Kind: relayauth.KVCall, Instance: g.Operator, Method: method, BodyHash: common.BytesToHash(body), SignedAt: signedAt,
		}, sig)
		if err != nil || signer != g.Caller {
			return unauth
		}
	}
	if f := g.takeRefusal(method); f != nil {
		if method == kvinstancev1.Instance_Commit_FullMethodName {
			g.recordSalt(ss, &call) // so a test sees what a refused attempt carried
		}
		err := f(g)
		if d, ok := err.(dateAtSignedAt); ok {
			call.dateAtSignedAt = true
			return d.error
		}
		return err
	}
	var first rawMsg
	if err := ss.RecvMsg(&first); err != nil {
		return err
	}
	if sum := sha256.Sum256(first.b); call.Signed && string(sum[:]) != string(body) {
		return unauth
	}
	return g.answer(ss, method, first.b, &call)
}

// recordSalt reads a Commit's first message and records its header's salt.
func (g *Gate) recordSalt(ss grpc.ServerStream, call *Call) {
	var first rawMsg
	var p kvinstancev1.CommitPart
	if ss.RecvMsg(&first) == nil && proto.Unmarshal(first.b, &p) == nil {
		call.Salt = p.GetHeader().GetSalt()
	}
}

// answer serves method's canned reply to a first message that passed.
func (g *Gate) answer(ss grpc.ServerStream, method string, first []byte, call *Call) error {
	switch method {
	case kvinstancev1.Instance_Status_FullMethodName:
		return ss.SendMsg(&kvinstancev1.StatusResponse{Applied: 1, Operator: g.Operator.Hex()})
	case kvinstancev1.Instance_Begin_FullMethodName:
		return ss.SendMsg(&kvinstancev1.BeginResponse{Snapshot: 1})
	case kvinstancev1.Instance_Get_FullMethodName:
		return ss.SendMsg(&kvinstancev1.GetPart{Found: true, Version: 1, At: 1, Size: 1, Data: []byte("v")})
	case kvinstancev1.Instance_Scan_FullMethodName:
		return ss.SendMsg(&kvinstancev1.ScanResponse{At: 1})
	case kvinstancev1.Instance_Commit_FullMethodName:
		var p kvinstancev1.CommitPart
		if err := proto.Unmarshal(first, &p); err != nil || p.GetHeader() == nil {
			return status.Error(codes.InvalidArgument, "a Commit starts with its header")
		}
		call.Salt = p.GetHeader().GetSalt()
		if call.Signed && len(call.Salt) != saltSize {
			return status.Error(codes.InvalidArgument, "a guarded Commit's header carries a salt of exactly 16 bytes")
		}
		for p.GetEnd() == nil {
			p.Reset()
			if err := ss.RecvMsg(&p); err != nil {
				return err
			}
		}
		reply := &kvinstancev1.CommitReply{Outcome: kvv1.Outcome_OUTCOME_COMMITTED, Commit: 2}
		return ss.SendMsg(&kvinstancev1.CommitEvent{Event: &kvinstancev1.CommitEvent_Reply{Reply: reply}})
	}
	return ss.SendMsg(&kvv1.StreamInfo{Stream: make([]byte, 16)})
}
