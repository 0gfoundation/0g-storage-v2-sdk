package sdktest

import (
	"context"
	"sync"

	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
	"google.golang.org/protobuf/proto"

	kvinstancev1 "github.com/0gfoundation/0g-storage-v2-sdk/0g-storage-common/proto/gen/kvinstancev1"
)

// Recorder is the Go-side proxy over an instance's connection: it records
// what the SDK sends — scan requests, Gets, each Commit's header and data
// part sizes, unary requests — and injects faults, whatever the instance:
// Commit replies lost or held, what the instance sent rewritten, and calls
// failed before they reach it.
type Recorder struct {
	inner grpc.ClientConnInterface

	mu      sync.Mutex
	scans   []*kvinstancev1.ScanRequest
	gets    int
	headers []*kvinstancev1.CommitHeader
	parts   []int
	calls   []Call
	open    int
	lose    int
	hold    int
	fail    map[string]*status.Status // the next call of a method to fail
	onAck   func()
	// The next Commit's and Get's rewrites (rewrite.go).
	commitRewrite func(*kvinstancev1.CommitEvent) *kvinstancev1.CommitEvent
	getRewrite    func([]*kvinstancev1.GetPart) []*kvinstancev1.GetPart
}

// Call is one unary call: its full method name and its request.
type Call struct {
	Method  string
	Request proto.Message
}

// Recording wraps conn.
func Recording(conn grpc.ClientConnInterface) *Recorder { return &Recorder{inner: conn} }

func (r *Recorder) Invoke(ctx context.Context, method string, args, reply any, opts ...grpc.CallOption) error {
	if m, ok := args.(proto.Message); ok {
		r.mu.Lock()
		r.calls = append(r.calls, Call{Method: method, Request: proto.Clone(m)})
		if s, ok := m.(*kvinstancev1.ScanRequest); ok {
			r.scans = append(r.scans, proto.Clone(s).(*kvinstancev1.ScanRequest))
		}
		r.mu.Unlock()
	}
	if st := r.failure(method); st != nil {
		return st.Err()
	}
	return r.inner.Invoke(ctx, method, args, reply, opts...)
}

func (r *Recorder) NewStream(ctx context.Context, desc *grpc.StreamDesc, method string, opts ...grpc.CallOption) (grpc.ClientStream, error) {
	if method == kvinstancev1.Instance_Get_FullMethodName {
		r.mu.Lock()
		r.gets++
		r.mu.Unlock()
	}
	cs, err := r.stream(ctx, desc, method, opts...)
	if err != nil {
		return nil, err
	}
	s := &recorded{ClientStream: cs, r: r, ctx: ctx}
	switch method {
	case kvinstancev1.Instance_Get_FullMethodName:
		r.mu.Lock()
		s.getRewrite, r.getRewrite = r.getRewrite, nil
		r.mu.Unlock()
	case kvinstancev1.Instance_Commit_FullMethodName:
		r.mu.Lock()
		r.open++
		s.commitRewrite, r.commitRewrite = r.commitRewrite, nil
		r.mu.Unlock()
		s.ended = make(chan struct{})
		go func() {
			select {
			case <-ctx.Done():
			case <-s.ended:
			}
			r.mu.Lock()
			r.open--
			r.mu.Unlock()
		}()
	}
	return s, nil
}

// recorded is one stream through the proxy.
type recorded struct {
	grpc.ClientStream
	r     *Recorder
	ctx   context.Context
	ended chan struct{} // a Commit's: closed once its RecvMsg failed
	once  sync.Once
	// A Commit's events, or a Get's parts, rewritten (rewrite.go).
	commitRewrite func(*kvinstancev1.CommitEvent) *kvinstancev1.CommitEvent
	getRewrite    func([]*kvinstancev1.GetPart) []*kvinstancev1.GetPart
	rewritten     []*kvinstancev1.GetPart
	drained       bool
}

// SendMsg records what the SDK sends, and runs OnNextAck's function before
// an ack goes on to the instance.
func (s *recorded) SendMsg(m any) error {
	var onAck func()
	if p, ok := m.(*kvinstancev1.CommitPart); ok {
		s.r.mu.Lock()
		switch {
		case p.GetHeader() != nil:
			s.r.headers = append(s.r.headers, proto.Clone(p.GetHeader()).(*kvinstancev1.CommitHeader))
		case p.GetData() != nil:
			s.r.parts = append(s.r.parts, len(p.GetData()))
		case p.GetAck() != nil:
			onAck, s.r.onAck = s.r.onAck, nil
		}
		s.r.mu.Unlock()
	}
	if onAck != nil {
		onAck()
	}
	return s.ClientStream.SendMsg(m)
}

// RecvMsg passes on what the instance sent, rewritten when the proxy was
// told to, but for a Commit reply the proxy was told to lose — received,
// decided, then replaced by an error, as a reply lost on the way — or to
// hold until the caller's deadline.
func (s *recorded) RecvMsg(m any) error {
	if s.getRewrite != nil {
		return s.recvRewrittenGet(m)
	}
	err := s.ClientStream.RecvMsg(m)
	if err != nil {
		if s.ended != nil {
			s.once.Do(func() { close(s.ended) })
		}
		return err
	}
	ev, ok := m.(*kvinstancev1.CommitEvent)
	if ok && s.commitRewrite != nil {
		replace(ev, s.commitRewrite(proto.Clone(ev).(*kvinstancev1.CommitEvent)))
	}
	if !ok || ev.GetReply() == nil {
		return nil
	}
	s.r.mu.Lock()
	lose, hold := s.r.lose > 0, s.r.lose == 0 && s.r.hold > 0
	switch {
	case lose:
		s.r.lose--
	case hold:
		s.r.hold--
	}
	s.r.mu.Unlock()
	switch {
	case lose:
		return status.Error(codes.Unavailable, "sdktest: the reply was lost")
	case hold:
		<-s.ctx.Done()
		return status.FromContextError(s.ctx.Err()).Err()
	}
	return nil
}

// OnNextAck runs f once the next Commit's uploaded event has reached the
// SDK, before its ack goes on to the instance — on the goroutine sending
// the ack, the SDK's caller: a test acts between the upload and the first
// Commit attempt.
func (r *Recorder) OnNextAck(f func()) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.onAck = f
}

// LoseNextReply loses the next Commit reply the instance sends: the
// instance decided, and the SDK's call breaks after uploaded.
func (r *Recorder) LoseNextReply() {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.lose++
}

// HoldNextReply holds the next Commit reply the instance sends until the
// caller's deadline, which ends the SDK's call.
func (r *Recorder) HoldNextReply() {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.hold++
}

// OpenCommits is how many Commit streams the SDK has opened and not ended:
// neither cancelled nor read to their end.
func (r *Recorder) OpenCommits() int {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.open
}

// Scans is every scan request sent.
func (r *Recorder) Scans() []*kvinstancev1.ScanRequest {
	r.mu.Lock()
	defer r.mu.Unlock()
	return append([]*kvinstancev1.ScanRequest(nil), r.scans...)
}

// Gets is how many Get calls were made.
func (r *Recorder) Gets() int {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.gets
}

// Headers is every Commit header sent, in order.
func (r *Recorder) Headers() []*kvinstancev1.CommitHeader {
	r.mu.Lock()
	defer r.mu.Unlock()
	return append([]*kvinstancev1.CommitHeader(nil), r.headers...)
}

// Parts is the size of every Commit data part sent.
func (r *Recorder) Parts() []int {
	r.mu.Lock()
	defer r.mu.Unlock()
	return append([]int(nil), r.parts...)
}

// Calls is every unary call made, in order.
func (r *Recorder) Calls() []Call {
	r.mu.Lock()
	defer r.mu.Unlock()
	return append([]Call(nil), r.calls...)
}
