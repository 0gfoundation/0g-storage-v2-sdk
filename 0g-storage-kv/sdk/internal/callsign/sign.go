package callsign

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"strconv"

	"google.golang.org/grpc"
	"google.golang.org/grpc/encoding"
	_ "google.golang.org/grpc/encoding/proto" // the proto codec pinned falls back to
	"google.golang.org/grpc/mem"
	"google.golang.org/grpc/metadata"
	"google.golang.org/protobuf/proto"

	"github.com/0gfoundation/0g-storage-v2-sdk/0g-storage-common/relayauth"
)

// The request entries of a signed call, and the refusal entries a guarded
// instance answers with (kv-remote-access-design.md §4.3).
const (
	EntrySignature  = "x-0g-signature"
	EntrySignedAt   = "x-0g-signed-at"
	EntryBodySHA256 = "x-0g-body-sha256"
	EntryInstance   = "x-0g-instance"
	EntryDomain     = "x-0g-domain"
)

// Attempt is one signed attempt of a call: Ctx carries the four entries,
// and Opts send the first message as exactly the bytes hashed and keep the
// answer's header and trailer for Settle.
type Attempt struct {
	Ctx      context.Context
	Opts     []grpc.CallOption
	signedAt uint64
	header   metadata.MD
	trailer  metadata.MD
}

// Sign signs one attempt of method, the call's full gRPC path, whose first
// message is first: it encodes first once, hashes those bytes, signs the
// KVCall statement at the signing clock and pins the bytes, so the
// message sent is the one hashed. first must not change until the
// attempt's call has sent it. Entries of the same names in ctx are
// replaced.
func (s *Signer) Sign(ctx context.Context, method string, first proto.Message) (*Attempt, error) {
	body, err := proto.Marshal(first)
	if err != nil {
		return nil, err
	}
	sum := sha256.Sum256(body)
	at := s.signedAt()
	sig, err := relayauth.Sign(s.domain, relayauth.Statement{
		Kind: relayauth.KVCall, Instance: s.instance, Method: method, BodyHash: sum, SignedAt: at,
	}, s.key)
	if err != nil {
		return nil, err
	}
	md, _ := metadata.FromOutgoingContext(ctx)
	md = md.Copy()
	md.Set(EntrySignature, "0x"+hex.EncodeToString(sig))
	md.Set(EntrySignedAt, strconv.FormatUint(at, 10))
	md.Set(EntryBodySHA256, "0x"+hex.EncodeToString(sum[:]))
	md.Set(EntryInstance, "0x"+hex.EncodeToString(s.instance[:]))
	a := &Attempt{Ctx: metadata.NewOutgoingContext(ctx, md), signedAt: at}
	a.Opts = []grpc.CallOption{
		grpc.ForceCodecV2(pinned{msg: first, body: body}),
		grpc.Header(&a.header),
		grpc.Trailer(&a.trailer),
	}
	return a, nil
}

// pinned encodes the one message it pins as the bytes already hashed, and
// every other message as the proto codec does. Its name keeps the call's
// content type application/grpc+proto.
type pinned struct {
	msg  any
	body []byte
}

func protoCodec() encoding.CodecV2 { return encoding.GetCodecV2("proto") }

func (p pinned) Name() string { return "proto" }

func (p pinned) Marshal(v any) (mem.BufferSlice, error) {
	if v == p.msg {
		return mem.BufferSlice{mem.SliceBuffer(p.body)}, nil
	}
	return protoCodec().Marshal(v)
}

func (p pinned) Unmarshal(data mem.BufferSlice, v any) error { return protoCodec().Unmarshal(data, v) }
