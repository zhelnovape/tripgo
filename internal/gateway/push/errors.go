package push

import (
	"fmt"

	"google.golang.org/grpc/codes"
)

type CallError struct {
	Code codes.Code
	Err  error
}

func (e *CallError) Error() string {
	return fmt.Sprintf("push service call failed with code %s: %v", e.Code, e.Err)
}

func (e *CallError) Unwrap() error {
	return e.Err
}

func (e *CallError) Temporary() bool {
	switch e.Code {
	case codes.Unavailable, codes.DeadlineExceeded, codes.ResourceExhausted:
		return true
	default:
		return false
	}
}
