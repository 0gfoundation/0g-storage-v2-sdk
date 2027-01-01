// Package httptransport makes the transport storage's HTTP clients send
// through: one that finds out when a connection died without a word, its far
// end or a balancer in front of it gone, or the path to it black-holed.
//
// HTTP/2 sends every request to a host over one connection, and keeps it when
// a request times out. So on a dead one every request fails until the kernel
// gives up on it, some 16 minutes later, however well a new one would do. An
// HTTP/1.1 connection needs no such care: a request that times out closes it.
package httptransport

import (
	"net/http"
	"time"
)

// An HTTP/2 connection nothing was heard on for PingAfter is pinged, and
// closed unless the answer comes within PingWait: the next request dials
// afresh.
const (
	PingAfter = 15 * time.Second
	PingWait  = 5 * time.Second
)

// New is a copy of http.DefaultTransport that pings its HTTP/2 connections.
func New() *http.Transport { return pinged(PingAfter, PingWait) }

func pinged(after, wait time.Duration) *http.Transport {
	t := http.DefaultTransport.(*http.Transport).Clone()
	t.HTTP2 = &http.HTTP2Config{SendPingTimeout: after, PingTimeout: wait}
	return t
}
