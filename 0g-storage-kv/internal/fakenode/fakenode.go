// Package fakenode is a scripted in-process KvNode for the SDK's unit tests:
// each RPC answers what its handler returns, and every request is recorded.
package fakenode

import (
	"context"
	"errors"
	"io"
	"net"
	"sync"
	"testing"

	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
	"google.golang.org/protobuf/proto"

	kvinstancev1 "github.com/0gfoundation/0g-storage-v2-sdk/0g-storage-common/proto/gen/kvinstancev1"
)

// Break, returned by a handler, ends the call with an error and no reply: a
// write broken mid-way.
var Break = errors.New("fakenode: close the stream without a reply")

// Node holds one handler per RPC. An unset handler answers Unimplemented,
// except Params, which answers chunk size 4096.
type Node struct {
	Params func() (*kvinstancev1.ParamsReply, error)
	// Write sees the header and the record assembled from every data part.
	Write func(h *kvinstancev1.WriteHeader, record []byte) (*kvinstancev1.WriteReply, error)
	// Get's parts are sent in order, then its error if any.
	Get       func(*kvinstancev1.GetRequest) ([]*kvinstancev1.GetPart, error)
	Scan      func(*kvinstancev1.ScanRequest) (*kvinstancev1.ScanReply, error)
	Outcome   func(*kvinstancev1.OutcomeRequest) (*kvinstancev1.OutcomeReply, error)
	Stream    func(*kvinstancev1.StreamRequest) (*kvinstancev1.StreamReply, error)
	Status    func(*kvinstancev1.StatusRequest) (*kvinstancev1.StatusReply, error)
	Deletable func(*kvinstancev1.DeletableRequest) (*kvinstancev1.DeletableReply, error)
	Forget    func(*kvinstancev1.ForgetRequest) (*kvinstancev1.ForgetReply, error)

	mu      sync.Mutex
	calls   map[string][]proto.Message
	records [][]byte
	sizes   [][]int
}

// Start serves n on 127.0.0.1:0, with TLS when opts carry credentials, until
// t ends. It returns the address as host:port.
func Start(t testing.TB, n *Node, opts ...grpc.ServerOption) string {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	srv := grpc.NewServer(opts...)
	kvinstancev1.RegisterKvNodeServer(srv, &server{n: n})
	go func() { _ = srv.Serve(ln) }()
	t.Cleanup(srv.Stop)
	return ln.Addr().String()
}

// Calls is every request taken for the RPC name, in order; "Write" yields
// each *WriteHeader.
func (n *Node) Calls(method string) []proto.Message {
	n.mu.Lock()
	defer n.mu.Unlock()
	return append([]proto.Message(nil), n.calls[method]...)
}

// Records is every record Write received, in order.
func (n *Node) Records() [][]byte {
	n.mu.Lock()
	defer n.mu.Unlock()
	return append([][]byte(nil), n.records...)
}

// PartSizes is each Write's data part sizes, in order.
func (n *Node) PartSizes() [][]int {
	n.mu.Lock()
	defer n.mu.Unlock()
	return append([][]int(nil), n.sizes...)
}

func (n *Node) record(method string, req proto.Message) {
	n.mu.Lock()
	defer n.mu.Unlock()
	if n.calls == nil {
		n.calls = map[string][]proto.Message{}
	}
	n.calls[method] = append(n.calls[method], req)
}

type server struct {
	kvinstancev1.UnimplementedKvNodeServer
	n *Node
}

func unset(method string) error {
	return status.Errorf(codes.Unimplemented, "fakenode: %s unset", method)
}

// answer maps a handler's error to the call's: Break becomes Unavailable,
// anything else passes through.
func answer[R any](r R, err error) (R, error) {
	if errors.Is(err, Break) {
		var zero R
		return zero, status.Error(codes.Unavailable, Break.Error())
	}
	return r, err
}

// call records req and answers h's reply, or Unimplemented when h is unset.
func call[Q proto.Message, R any](n *Node, method string, h func(Q) (R, error), req Q) (R, error) {
	n.record(method, req)
	if h == nil {
		var zero R
		return zero, unset(method)
	}
	return answer(h(req))
}

func (s *server) Write(st grpc.ClientStreamingServer[kvinstancev1.WritePart, kvinstancev1.WriteReply]) error {
	first, err := st.Recv()
	if err != nil {
		return err
	}
	h := first.GetHeader()
	if h == nil {
		return status.Error(codes.InvalidArgument, "fakenode: the first part is not a header")
	}
	var record []byte
	var sizes []int
	for {
		p, err := st.Recv()
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			return err
		}
		d, ok := p.Part.(*kvinstancev1.WritePart_Data)
		if !ok {
			return status.Error(codes.InvalidArgument, "fakenode: a second header")
		}
		record = append(record, d.Data...)
		sizes = append(sizes, len(d.Data))
	}
	s.n.mu.Lock()
	s.n.records = append(s.n.records, record)
	s.n.sizes = append(s.n.sizes, sizes)
	s.n.mu.Unlock()
	s.n.record("Write", h)
	if s.n.Write == nil {
		return unset("Write")
	}
	r, err := answer(s.n.Write(h, record))
	if err != nil {
		return err
	}
	return st.SendAndClose(r)
}

func (s *server) Get(req *kvinstancev1.GetRequest, st grpc.ServerStreamingServer[kvinstancev1.GetPart]) error {
	s.n.record("Get", req)
	if s.n.Get == nil {
		return unset("Get")
	}
	parts, err := s.n.Get(req)
	for _, p := range parts {
		if err := st.Send(p); err != nil {
			return err
		}
	}
	_, err = answer(struct{}{}, err)
	return err
}

func (s *server) Scan(_ context.Context, req *kvinstancev1.ScanRequest) (*kvinstancev1.ScanReply, error) {
	return call(s.n, "Scan", s.n.Scan, req)
}

func (s *server) Outcome(_ context.Context, req *kvinstancev1.OutcomeRequest) (*kvinstancev1.OutcomeReply, error) {
	return call(s.n, "Outcome", s.n.Outcome, req)
}

func (s *server) Stream(_ context.Context, req *kvinstancev1.StreamRequest) (*kvinstancev1.StreamReply, error) {
	return call(s.n, "Stream", s.n.Stream, req)
}

func (s *server) Status(_ context.Context, req *kvinstancev1.StatusRequest) (*kvinstancev1.StatusReply, error) {
	return call(s.n, "Status", s.n.Status, req)
}

func (s *server) Deletable(_ context.Context, req *kvinstancev1.DeletableRequest) (*kvinstancev1.DeletableReply, error) {
	return call(s.n, "Deletable", s.n.Deletable, req)
}

func (s *server) Forget(_ context.Context, req *kvinstancev1.ForgetRequest) (*kvinstancev1.ForgetReply, error) {
	return call(s.n, "Forget", s.n.Forget, req)
}

func (s *server) Params(_ context.Context, req *kvinstancev1.ParamsRequest) (*kvinstancev1.ParamsReply, error) {
	h := s.n.Params
	if h == nil {
		h = func() (*kvinstancev1.ParamsReply, error) { return &kvinstancev1.ParamsReply{ChunkSize: 4096}, nil }
	}
	return call(s.n, "Params", func(*kvinstancev1.ParamsRequest) (*kvinstancev1.ParamsReply, error) { return h() }, req)
}
