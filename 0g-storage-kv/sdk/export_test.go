package sdk

// DialTCP is the dialer Dial's localhost dialer uses, for a test to watch
// the addresses it dials.
var DialTCP = &dialTCP

// DialLoopback is localhost's dialer: 127.0.0.1, then [::1], at port.
var DialLoopback = dialLoopback
