package connectors

import (
	"errors"
	"io"
	"net"
	"syscall"
	"time"
)

// MediaRetryDelays are the waits before the second and third attempt at a media download that failed
// on the way, not at the platform: a timeout, a reset or a cut-short connection, or a gateway that
// answered 502, 503 or 504 (ErrTemporary).
var MediaRetryDelays = []time.Duration{2 * time.Second, 8 * time.Second}

// ErrTemporary marks a failure a connector expects to pass, such as a gateway in front of the platform
// that answered 502, 503 or 504: a media download that fails with it is tried again.
var ErrTemporary = errors.New("temporarily unavailable")

// transient tells whether a media download failed on the way and may work when tried again.
func transient(err error) bool {
	if err == nil {
		return false
	}
	var ne net.Error
	return errors.Is(err, ErrTemporary) || errors.As(err, &ne) || errors.Is(err, io.ErrUnexpectedEOF) ||
		errors.Is(err, syscall.ECONNRESET) || errors.Is(err, syscall.ECONNREFUSED)
}
