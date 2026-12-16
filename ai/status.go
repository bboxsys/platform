package ai

import "errors"

// A provider error may carry the HTTP status the model's API answered, so
// that a failed run can be logged by its status without its text: the
// text of a provider error quotes the API's answer, which may quote the
// request.

// statusError is an error with the HTTP status its API answered.
type statusError struct {
	err    error
	status int
}

func (e *statusError) Error() string   { return e.err.Error() }
func (e *statusError) Unwrap() error   { return e.err }
func (e *statusError) HTTPStatus() int { return e.status }

// WithStatus wraps err with the HTTP status the model's API answered. A
// provider calls it where it learns the status; a status of 0 or a nil
// err adds nothing.
func WithStatus(err error, status int) error {
	if err == nil || status == 0 {
		return err
	}
	return &statusError{err: err, status: status}
}

// ErrorStatus is the HTTP status an error carries (WithStatus, or any
// error with an HTTPStatus method), 0 when it carries none.
func ErrorStatus(err error) int {
	var s interface{ HTTPStatus() int }
	if errors.As(err, &s) {
		return s.HTTPStatus()
	}
	return 0
}
