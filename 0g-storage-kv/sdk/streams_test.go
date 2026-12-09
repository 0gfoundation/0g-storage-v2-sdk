package sdk_test

import (
	"bytes"
	"context"
	"fmt"
	"path"
	"slices"
	"testing"

	kvinstancev1 "github.com/0gfoundation/0g-storage-v2-sdk/0g-storage-common/proto/gen/kvinstancev1"
	kvv1 "github.com/0gfoundation/0g-storage-v2-sdk/0g-storage-common/proto/gen/kvv1"
	"github.com/0gfoundation/0g-storage-v2-sdk/0g-storage-kv/internal/kvexample"
)

// other is an address that is not the operator.
const other = "0x00000000000000000000000000000000000000b2"

// Q-13, Q-21: the stream calls, ownership calls included, wrap the
// instance's: each reaches it once with the arguments given (the proxy
// records the requests), and the stream it returns shows the call's effect.
func TestTheStreamCalls(t *testing.T) {
	g := newRig(t)
	ctx := context.Background()
	info, err := g.c.CreateStream(ctx, "mine")
	if err != nil || info.GetCreatorPrincipal() != g.op {
		t.Fatalf("CreateStream = %v, %v", info, err)
	}
	id := [16]byte(info.GetStream())
	calls := len(g.rec.Calls())
	type call = func() (*kvv1.StreamInfo, error)
	for _, step := range []struct {
		name  string
		call  call
		shows func(*kvv1.StreamInfo) bool
	}{
		{"GetStream", func() (*kvv1.StreamInfo, error) { return g.c.GetStream(ctx, id) },
			func(s *kvv1.StreamInfo) bool { return s.GetOwnerAccount() == g.op }},
		{"GrantWriter", func() (*kvv1.StreamInfo, error) { return g.c.GrantWriter(ctx, id, g.op) },
			func(s *kvv1.StreamInfo) bool { return slices.Contains(s.GetWriters(), g.op) }},
		{"SetWriterCap", func() (*kvv1.StreamInfo, error) { return g.c.SetWriterCap(ctx, id, g.op, 2048) },
			func(s *kvv1.StreamInfo) bool {
				return len(s.GetWriterCaps()) == 1 && s.GetWriterCaps()[0].GetMaxRecordBytesPerDay() == 2048
			}},
		// A 0 cap admits none, and shows as a cap of 0, unlike a clear.
		{"SetWriterCap 0", func() (*kvv1.StreamInfo, error) { return g.c.SetWriterCap(ctx, id, g.op, 0) },
			func(s *kvv1.StreamInfo) bool {
				return len(s.GetWriterCaps()) == 1 && s.GetWriterCaps()[0].GetMaxRecordBytesPerDay() == 0
			}},
		{"ClearWriterCap", func() (*kvv1.StreamInfo, error) { return g.c.ClearWriterCap(ctx, id, g.op) },
			func(s *kvv1.StreamInfo) bool { return len(s.GetWriterCaps()) == 0 }},
		{"RevokeWriter", func() (*kvv1.StreamInfo, error) { return g.c.RevokeWriter(ctx, id, g.op) },
			func(s *kvv1.StreamInfo) bool { return !slices.Contains(s.GetWriters(), g.op) }},
		{"GrantAdmin", func() (*kvv1.StreamInfo, error) { return g.c.GrantAdmin(ctx, id, other) },
			func(s *kvv1.StreamInfo) bool { return slices.Contains(s.GetAdmins(), other) }},
		{"RevokeAdmin", func() (*kvv1.StreamInfo, error) { return g.c.RevokeAdmin(ctx, id, other) },
			func(s *kvv1.StreamInfo) bool { return !slices.Contains(s.GetAdmins(), other) }},
		{"OfferOwnership", func() (*kvv1.StreamInfo, error) { return g.c.OfferOwnership(ctx, id, other) },
			func(s *kvv1.StreamInfo) bool { return s.GetPendingAccount() == other }},
		{"WithdrawOffer", func() (*kvv1.StreamInfo, error) { return g.c.WithdrawOffer(ctx, id) },
			func(s *kvv1.StreamInfo) bool { return s.GetPendingAccount() == "" }},
		// The owner is never listed among the admins, so its renounce leaves
		// the list as it was and the stream still its own; the renounce's
		// effect is TestTheOperatorRenouncesAnAdminRoleAndAcceptsAStream's.
		{"RenounceAdmin", func() (*kvv1.StreamInfo, error) { return g.c.RenounceAdmin(ctx, id) },
			func(s *kvv1.StreamInfo) bool { return s.GetOwnerAccount() == g.op && len(s.GetAdmins()) == 0 }},
		{"DropStream", func() (*kvv1.StreamInfo, error) { return g.c.DropStream(ctx, id) },
			func(s *kvv1.StreamInfo) bool { return s.GetState() == kvv1.StreamState_STREAM_STATE_DROPPED }},
	} {
		s, err := step.call()
		if err != nil || !step.shows(s) {
			t.Fatalf("%s = %v, %v", step.name, s, err)
		}
	}
	if _, err := g.c.AcceptOwnership(ctx, id); err == nil {
		t.Fatal("accepted an offer never made")
	}
	var got, caps []string
	for _, c := range g.rec.Calls()[calls:] {
		if r, ok := c.Request.(interface{ GetStream() []byte }); !ok || !bytes.Equal(r.GetStream(), id[:]) {
			t.Fatalf("%s named stream %x, want %x", c.Method, c.Request, id)
		}
		var arg string
		switch r := c.Request.(type) {
		case *kvinstancev1.MemberRequest:
			arg = r.GetPrincipalId()
		case *kvinstancev1.OfferRequest:
			arg = r.GetToAccount()
		case *kvinstancev1.WriterCapRequest:
			arg = r.GetPrincipalId()
			caps = append(caps, fmt.Sprintf("%t:%d", r.GetCapped(), r.GetMaxRecordBytesPerDay()))
		}
		got = append(got, fmt.Sprintf("%s(%s)", path.Base(c.Method), arg))
	}
	want := "[GetStream() GrantWriter(" + g.op + ") SetWriterCap(" + g.op + ") SetWriterCap(" + g.op +
		") SetWriterCap(" + g.op + ") RevokeWriter(" + g.op + ") GrantAdmin(" + other +
		") RevokeAdmin(" + other + ") OfferOwnership(" + other + ") WithdrawOffer() RenounceAdmin() DropStream() AcceptOwnership()]"
	if fmt.Sprint(got) != want {
		t.Fatalf("calls %v, want %s", got, want)
	}
	// The cap set, set to 0, then cleared: Capped true with the value, 0
	// included, then false.
	if want := "[true:2048 true:0 false:0]"; fmt.Sprint(caps) != want {
		t.Fatalf("SetWriterCap requests %v, want %s", caps, want)
	}
}

// Q-13: RenounceAdmin and AcceptOwnership succeed for a stream another
// address hands the operator — it takes the operator's offer, makes the
// operator an admin and offers the stream back (the example's other line)
// — and the stream each returns shows the effect, as GetStream does: the
// operator no longer an admin, then the owner.
func TestTheOperatorRenouncesAnAdminRoleAndAcceptsAStream(t *testing.T) {
	g := newRig(t)
	ctx := context.Background()
	if _, err := g.c.OfferOwnership(ctx, g.s, kvexample.OtherAddress); err != nil {
		t.Fatal(err)
	}
	g.i.AsOther("accept", g.s, "")
	g.i.AsOther("grant-admin", g.s, g.op)
	g.i.AsOther("offer", g.s, g.op)
	s, err := g.c.RenounceAdmin(ctx, g.s)
	if err != nil || slices.Contains(s.GetAdmins(), g.op) || s.GetOwnerAccount() != kvexample.OtherAddress {
		t.Fatalf("RenounceAdmin = %v, %v; want the operator no longer an admin", s, err)
	}
	s, err = g.c.AcceptOwnership(ctx, g.s)
	if err != nil || s.GetOwnerAccount() != g.op || s.GetPendingAccount() != "" {
		t.Fatalf("AcceptOwnership = %v, %v; want the operator the owner", s, err)
	}
	if s, err := g.c.GetStream(ctx, g.s); err != nil || s.GetOwnerAccount() != g.op || slices.Contains(s.GetAdmins(), g.op) {
		t.Fatalf("GetStream = %v, %v", s, err)
	}
}
