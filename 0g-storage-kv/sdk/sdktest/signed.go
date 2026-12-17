package sdktest

import (
	"context"
	"crypto/ecdsa"
	"crypto/rand"
	"errors"
	"testing"

	"github.com/ethereum/go-ethereum/common"
	"google.golang.org/grpc"
	"google.golang.org/grpc/metadata"
	"google.golang.org/protobuf/proto"

	kvinstancev1 "github.com/0gfoundation/0g-storage-v2-sdk/0g-storage-common/proto/gen/kvinstancev1"
	"github.com/0gfoundation/0g-storage-v2-sdk/0g-storage-common/relayauth"
	"github.com/0gfoundation/0g-storage-v2-sdk/0g-storage-kv/sdk"
	"github.com/0gfoundation/0g-storage-v2-sdk/0g-storage-kv/sdk/internal/callsign"
)

// Signer is the caller a guarded instance admits: the storage key the
// suite signs with, its domain and the instance's operator address
// (kv-remote-access-design.md §13, test 26).
type Signer struct {
	Key      *ecdsa.PrivateKey
	Domain   relayauth.Domain
	Instance common.Address
}

// RunSigned runs every case of the suite against guarded instances, each
// on an instance newInstance starts with the Signer its caller signs as,
// since each instance runs on a key of its own: each case's SDK client is
// made with New(conn, WithKey(…)), and its raw calls, which set up its
// stream and fault the protocol, are signed too.
func RunSigned(t *testing.T, newInstance func(t *testing.T) (grpc.ClientConnInterface, Signer)) {
	run(t, func(t *testing.T) (grpc.ClientConnInterface, *Signer) {
		conn, s := newInstance(t)
		return conn, &s
	})
}

func (s *Signer) option() sdk.DialOption { return sdk.WithKey(s.Key, s.Domain, s.Instance) }

// conn is conn with every call signed: a unary call over its request, a
// stream over its first message, which the stream waits for before it
// opens, since gRPC sends a stream's headers before its first message.
func (s *Signer) conn(t *testing.T, conn grpc.ClientConnInterface) grpc.ClientConnInterface {
	t.Helper()
	signer, err := callsign.New(s.Key, s.Domain, s.Instance)
	if err != nil {
		t.Fatal(err)
	}
	return &signingConn{inner: conn, s: signer}
}

type signingConn struct {
	inner grpc.ClientConnInterface
	s     *callsign.Signer
}

func (c *signingConn) Invoke(ctx context.Context, method string, args, reply any, opts ...grpc.CallOption) error {
	m, ok := args.(proto.Message)
	if !ok {
		return errors.New("sdktest: a request that is not a protobuf message")
	}
	a, err := c.s.Sign(ctx, method, m)
	if err != nil {
		return err
	}
	return c.inner.Invoke(a.Ctx, method, args, reply, append(opts, a.Opts...)...)
}

func (c *signingConn) NewStream(ctx context.Context, desc *grpc.StreamDesc, method string, opts ...grpc.CallOption) (grpc.ClientStream, error) {
	return &lazyStream{c: c, ctx: ctx, desc: desc, method: method, opts: opts}, nil
}

// lazyStream opens its stream at its first message, signed over it.
type lazyStream struct {
	c      *signingConn
	ctx    context.Context
	desc   *grpc.StreamDesc
	method string
	opts   []grpc.CallOption
	inner  grpc.ClientStream
}

var errNotOpen = errors.New("sdktest: the stream opens at its first message")

func (l *lazyStream) SendMsg(m any) error {
	if l.inner == nil {
		pm, ok := m.(proto.Message)
		if !ok {
			return errors.New("sdktest: a message that is not a protobuf message")
		}
		if pm, ok = salted(pm); !ok {
			return errors.New("sdktest: drawing a Commit's salt failed")
		}
		m = pm
		a, err := l.c.s.Sign(l.ctx, l.method, pm)
		if err != nil {
			return err
		}
		if l.inner, err = l.c.inner.NewStream(a.Ctx, l.desc, l.method, append(l.opts, a.Opts...)...); err != nil {
			return err
		}
	}
	return l.inner.SendMsg(m)
}

func (l *lazyStream) RecvMsg(m any) error {
	if l.inner == nil {
		return errNotOpen
	}
	return l.inner.RecvMsg(m)
}

func (l *lazyStream) Header() (metadata.MD, error) {
	if l.inner == nil {
		return nil, errNotOpen
	}
	return l.inner.Header()
}

func (l *lazyStream) Trailer() metadata.MD {
	if l.inner == nil {
		return nil
	}
	return l.inner.Trailer()
}

func (l *lazyStream) CloseSend() error {
	if l.inner == nil {
		return errNotOpen
	}
	return l.inner.CloseSend()
}

func (l *lazyStream) Context() context.Context {
	if l.inner == nil {
		return l.ctx
	}
	return l.inner.Context()
}

// salted is m, a Commit header part without a salt, as a copy carrying a
// fresh 16-byte salt, since a guarded instance refuses a Commit without one
// (kv-remote-access-design.md §4.2); any other m as it is. ok is false if
// no salt could be drawn.
func salted(m proto.Message) (_ proto.Message, ok bool) {
	p, isPart := m.(*kvinstancev1.CommitPart)
	if !isPart || p.GetHeader() == nil || len(p.GetHeader().GetSalt()) != 0 {
		return m, true
	}
	p = proto.Clone(p).(*kvinstancev1.CommitPart)
	p.GetHeader().Salt = make([]byte, 16)
	if _, err := rand.Read(p.GetHeader().Salt); err != nil {
		return nil, false
	}
	return p, true
}
