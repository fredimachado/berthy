package engine

import (
	"context"
	"errors"
	"io"
	"net"
	"net/url"
)

// VolumeFault is how a volume inspect failed, decided by VolumeExists where the request and its body are read.
type VolumeFault int

const (
	// VolumeCancelled is an inspect whose caller's context ended, at any point of the request or its body.
	VolumeCancelled VolumeFault = iota + 1
	// VolumeTransport is an inspect whose connection failed or was cut before the whole answer arrived, before or during
	// its headers or its body, or whose client deadline passed.
	VolumeTransport
	// VolumeMalformed is an answer that is not HTTP, such as a bad status line, or a body that cannot be read as one.
	VolumeMalformed
	// VolumeStatus is any other HTTP answer than success or 404. Its cause is the *StatusError.
	VolumeStatus
)

// VolumeError is a failed volume inspect. Its text is fixed, so what a node sends never reaches it. It unwraps to the
// caller's context error, ErrTransport or context.DeadlineExceeded, errInvalidResponse, or the *StatusError.
type VolumeError struct {
	Fault   VolumeFault
	message string
	cause   error
}

func (e *VolumeError) Error() string { return e.message }
func (e *VolumeError) Unwrap() error { return e.cause }

// volumeFailure classifies err, a volume inspect's error from net/http or from reading its body.
func volumeFailure(ctx context.Context, err error) *VolumeError {
	switch {
	case ctx.Err() != nil:
		return &VolumeError{Fault: VolumeCancelled, message: ctx.Err().Error(), cause: ctx.Err()}
	case errors.Is(err, context.DeadlineExceeded):
		return &VolumeError{Fault: VolumeTransport, message: ErrTransport.Error(), cause: context.DeadlineExceeded}
	case cutConnection(err):
		return &VolumeError{Fault: VolumeTransport, message: ErrTransport.Error(), cause: ErrTransport}
	}
	return &VolumeError{Fault: VolumeMalformed, message: errInvalidResponse.Error(), cause: errInvalidResponse}
}

// cutConnection reports whether err, from net/http or a remoteBody, is the connection ending or failing rather than what
// the peer sent: the stream's end before a complete answer, a network error such as a reset or a timeout, or a
// remoteBody's transport failure. A malformed answer, such as a bad status line, is none of these. url.Error is itself
// a net.Error, so only what it wraps counts.
func cutConnection(err error) bool {
	var u *url.Error
	if errors.As(err, &u) {
		err = u.Err
	}
	var ne net.Error
	return errors.Is(err, io.EOF) || errors.Is(err, io.ErrUnexpectedEOF) || errors.Is(err, ErrTransport) || errors.As(err, &ne)
}
