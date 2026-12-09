package sdktest

import (
	"context"
	"io"

	"google.golang.org/grpc"
	"google.golang.org/grpc/metadata"
	"google.golang.org/grpc/status"
)

// FailNext fails the next call of method (a full method name) with st, as
// the instance would (an admission ResourceExhausted, a halt's
// FailedPrecondition), without it reaching the instance.
func (r *Recorder) FailNext(method string, st *status.Status) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.fail == nil {
		r.fail = map[string]*status.Status{}
	}
	r.fail[method] = st
}

// failure takes the status the next call of method fails with, if any.
func (r *Recorder) failure(method string) *status.Status {
	r.mu.Lock()
	defer r.mu.Unlock()
	st := r.fail[method]
	delete(r.fail, method)
	return st
}

// stream opens method's stream on the instance, or a failed one when
// FailNext named the method.
func (r *Recorder) stream(ctx context.Context, desc *grpc.StreamDesc, method string, opts ...grpc.CallOption) (grpc.ClientStream, error) {
	if st := r.failure(method); st != nil {
		return &failed{ctx: ctx, err: st.Err()}, nil
	}
	return r.inner.NewStream(ctx, desc, method, opts...)
}

// failed is a call the proxy failed before it reached the instance: its
// sends find the stream ended, and its first receive the status.
type failed struct {
	ctx context.Context
	err error
}

func (f *failed) Header() (metadata.MD, error) { return nil, f.err }
func (f *failed) Trailer() metadata.MD         { return nil }
func (f *failed) CloseSend() error             { return nil }
func (f *failed) Context() context.Context     { return f.ctx }
func (f *failed) SendMsg(any) error            { return io.EOF }
func (f *failed) RecvMsg(any) error            { return f.err }
