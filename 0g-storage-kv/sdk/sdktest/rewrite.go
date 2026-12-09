package sdktest

import (
	"io"

	"google.golang.org/protobuf/proto"

	kvinstancev1 "github.com/0gfoundation/0g-storage-v2-sdk/0g-storage-common/proto/gen/kvinstancev1"
)

// RewriteNextCommit passes the next Commit's events from the instance
// through f before the SDK reads them (an outcome value changed, a record
// cleared): what a faulty instance could send.
func (r *Recorder) RewriteNextCommit(f func(*kvinstancev1.CommitEvent) *kvinstancev1.CommitEvent) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.commitRewrite = f
}

// RewriteNextGet passes the next Get's parts through f (data moved into
// the first part, a part dropped or doubled): the proxy reads them all
// from the instance, then hands the SDK what f returned.
func (r *Recorder) RewriteNextGet(f func([]*kvinstancev1.GetPart) []*kvinstancev1.GetPart) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.getRewrite = f
}

// recvRewrittenGet hands the SDK a Get's parts as getRewrite returned them.
func (s *recorded) recvRewrittenGet(m any) error {
	if !s.drained {
		var parts []*kvinstancev1.GetPart
		for {
			p := new(kvinstancev1.GetPart)
			if err := s.ClientStream.RecvMsg(p); err == io.EOF {
				break
			} else if err != nil {
				return err
			}
			parts = append(parts, p)
		}
		s.rewritten, s.drained = s.getRewrite(parts), true
	}
	if len(s.rewritten) == 0 {
		return io.EOF
	}
	replace(m.(proto.Message), s.rewritten[0])
	s.rewritten = s.rewritten[1:]
	return nil
}

// replace makes dst a copy of src.
func replace(dst, src proto.Message) {
	proto.Reset(dst)
	proto.Merge(dst, src)
}
