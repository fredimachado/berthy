package api

import "net/http"

type ErrorCode string

const CodeOperationFailed ErrorCode = "operation_failed"

// Error carries a public HTTP response and a cause that stays out of JSON.
type Error struct {
	Code    ErrorCode `json:"code"`
	Message string    `json:"message"`
	Status  int       `json:"-"`
	cause   error
}

func NewError(status int, code ErrorCode, message string, cause error) *Error {
	return &Error{Code: code, Message: message, Status: status, cause: cause}
}

func OperationFailure(message string, cause error) *Error {
	return NewError(http.StatusBadRequest, CodeOperationFailed, message, cause)
}

func (e *Error) Error() string { return e.Message }

func (e *Error) Unwrap() error { return e.cause }
