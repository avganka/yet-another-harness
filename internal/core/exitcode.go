package core

import (
	"errors"
	"fmt"
)

// Machine-readable CLI exit codes for yah flow / delivery autopilot.
const (
	ExitOK              = 0
	ExitError           = 1
	ExitNeedsHuman      = 2
	ExitBlockedOrLimit  = 3
	ExitSessionOccupied = 4
	ExitBudgetExceeded  = 5
)

var (
	// ErrStepTimeout indicates a single role step exceeded step_timeout.
	ErrStepTimeout = errors.New("превышен step_timeout этапа")
	// ErrIdleTimeout indicates a headless CLI subprocess produced no output for idle_timeout.
	ErrIdleTimeout = errors.New("превышен idle_timeout бездействия процесса")
	// ErrLockBusy indicates a non-blocking flock could not be acquired because another process holds it.
	ErrLockBusy = errors.New("блокировка уже занята другим процессом")
)

// ExitCodeError attaches a specific process exit code to an error.
type ExitCodeError struct {
	Code int
	Err  error
}

func (e ExitCodeError) Error() string {
	if e.Err != nil {
		return e.Err.Error()
	}
	return fmt.Sprintf("exit code %d", e.Code)
}

func (e ExitCodeError) Unwrap() error {
	return e.Err
}

// WithExitCode wraps err with a machine-readable exit code. Returns nil if err is nil.
func WithExitCode(code int, err error) error {
	if err == nil {
		return nil
	}
	return ExitCodeError{Code: code, Err: err}
}
