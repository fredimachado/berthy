package engine

import (
	"context"
	"errors"
	"io"
	"net"
	"net/url"
)

// VolumeFault is how a volume inspect failed, as placement reads it: whether an answer arrived.
type VolumeFault int

const (
	// VolumeOther is an inspect that got an answer, which then failed: a status, a body cut short or reset, or one that
	// does not decode.
	VolumeOther VolumeFault = iota
	// VolumeCancelled is an inspect whose caller's context ended, at any point of the request or its body.
	VolumeCancelled
	// VolumeTransport is an inspect that got no answer: the connection failed or was cut before the response head, or the
	// client's deadline passed first.
	VolumeTransport
)

// VolumeError is a failed volume inspect. It reads and unwraps exactly as the inspect's error, which backup, restore and
// removal report, and carries the fault placement classifies.
type VolumeError struct {
	Fault VolumeFault
	err   error
}

func (e *VolumeError) Error() string { return e.err.Error() }
func (e *VolumeError) Unwrap() error { return e.err }

// unansweredFault classifies net/http's error for an inspect that got no response head. A malformed status line is an
// answer, so it is VolumeOther.
func unansweredFault(ctx context.Context, sent error) VolumeFault {
	switch {
	case ctx.Err() != nil:
		return VolumeCancelled
	case errors.Is(sent, context.DeadlineExceeded) || cutConnection(sent):
		return VolumeTransport
	}
	return VolumeOther
}

// answeredFault classifies an inspect whose answer failed after its head: cancelled if the caller's context ended, else
// VolumeOther.
func answeredFault(ctx context.Context) VolumeFault {
	if ctx.Err() != nil {
		return VolumeCancelled
	}
	return VolumeOther
}

// cutConnection reports whether err, net/http's error for a request with no response head, is the connection ending or
// failing rather than what the peer sent: the stream's end, or a network error such as a reset or a timeout. A malformed
// status line is none of these. url.Error is itself a net.Error, so only what it wraps counts.
func cutConnection(err error) bool {
	var u *url.Error
	if errors.As(err, &u) {
		err = u.Err
	}
	var ne net.Error
	return errors.Is(err, io.EOF) || errors.Is(err, io.ErrUnexpectedEOF) || errors.As(err, &ne)
}
