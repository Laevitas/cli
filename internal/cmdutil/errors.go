package cmdutil

import (
	"errors"
	"fmt"
	"strings"
)

// Stable CLI-side error codes emitted in the JSON error envelope alongside
// API-side error codes from internal/api.
const (
	ErrCodeInvalidArgs         = "INVALID_ARGS"
	ErrCodeUnknownCommand      = "UNKNOWN_COMMAND"
	ErrCodeUnknownFlag         = "UNKNOWN_FLAG"
	ErrCodeMissingFlag         = "MISSING_FLAG"
	ErrCodeAuthMissing         = "AUTH_MISSING"
	ErrCodeAuthExpired         = "AUTH_EXPIRED"
	ErrCodeInteractiveRequired = "INTERACTIVE_REQUIRED"
	ErrCodeInvalidOutputFormat = "INVALID_OUTPUT_FORMAT"
	ErrCodeAskAuthRequired     = "ASK_AUTH_REQUIRED"
	ErrCodeAskUnavailable      = "ASK_UNAVAILABLE"
	ErrCodeAskPlanRequired     = "ASK_PLAN_REQUIRED"
	ErrCodeAskCreditsExhausted = "ASK_CREDITS_EXHAUSTED"
	ErrCodeAskStreamError      = "ASK_STREAM_ERROR"
	ErrCodeAskStopped          = "ASK_STOPPED"
)

// CLIError represents a structured client-side or command-level error with a
// stable machine-readable code and an exact actionable suggestion.
type CLIError struct {
	CodeStr    string
	Message    string
	Suggestion string
	StatusCode int
	Printed    bool
}

func (e *CLIError) Error() string {
	return e.Message
}

// Code returns the stable error code for the JSON error envelope.
func (e *CLIError) Code() string {
	if e.CodeStr != "" {
		return e.CodeStr
	}
	return ErrCodeInvalidArgs
}

// printedError wraps an error whose output has already been written so
// cmd.Execute() exits non-zero without printing a duplicate envelope or line.
type printedError struct {
	err error
}

func (e *printedError) Error() string {
	if e.err == nil {
		return ""
	}
	return e.err.Error()
}

func (e *printedError) Unwrap() error {
	return e.err
}

// MarkPrinted wraps err so Execute() knows its error payload was already printed.
func MarkPrinted(err error) error {
	if err == nil {
		return nil
	}
	return &printedError{err: err}
}

// IsPrinted reports whether err has already been emitted to stdout/stderr.
func IsPrinted(err error) bool {
	if err == nil {
		return false
	}
	var pe *printedError
	if errors.As(err, &pe) {
		return true
	}
	var ce *CLIError
	if errors.As(err, &ce) && ce.Printed {
		return true
	}
	return false
}

// ClassifyCLIError converts Cobra/flag/argument errors into a structured
// CLIError with a stable code and actionable suggestion. If err is already a
// *CLIError, it is returned as-is.
func ClassifyCLIError(err error, args []string) *CLIError {
	if err == nil {
		return nil
	}
	var existing *CLIError
	if errors.As(err, &existing) {
		return existing
	}

	msg := err.Error()
	cmdHint := buildCommandHint(args)

	switch {
	case strings.HasPrefix(msg, "unknown command "):
		return &CLIError{
			CodeStr:    ErrCodeUnknownCommand,
			Message:    msg,
			Suggestion: "Run `laevitas commands --read-only -o json` to list valid commands.",
		}
	case strings.HasPrefix(msg, "unknown flag:") || strings.HasPrefix(msg, "unknown shorthand flag:"):
		sug := "Run `laevitas commands -o json` to inspect supported flags."
		if cmdHint != "" {
			sug = fmt.Sprintf("Run `laevitas %s --help` to see valid flags.", cmdHint)
		}
		return &CLIError{
			CodeStr:    ErrCodeUnknownFlag,
			Message:    msg,
			Suggestion: sug,
		}
	case strings.HasPrefix(msg, "required flag(s) "):
		sug := "Pass the required flag(s) and re-run."
		if cmdHint != "" {
			sug = fmt.Sprintf("Run `laevitas %s --help` to see required flags and examples.", cmdHint)
		}
		return &CLIError{
			CodeStr:    ErrCodeMissingFlag,
			Message:    msg,
			Suggestion: sug,
		}
	case strings.Contains(msg, "accepts ") && strings.Contains(msg, "arg(s)"),
		strings.Contains(msg, "missing argument "),
		strings.Contains(msg, "too many arguments"),
		strings.HasPrefix(msg, "invalid argument "):
		sug := "Check command arguments and re-run."
		if cmdHint != "" {
			sug = fmt.Sprintf("Run `laevitas %s --help` to see expected arguments and examples.", cmdHint)
		}
		return &CLIError{
			CodeStr:    ErrCodeInvalidArgs,
			Message:    msg,
			Suggestion: sug,
		}
	default:
		return &CLIError{
			CodeStr: ErrCodeInvalidArgs,
			Message: msg,
		}
	}
}

func buildCommandHint(args []string) string {
	var parts []string
	for _, a := range args {
		if strings.HasPrefix(a, "-") {
			break
		}
		parts = append(parts, a)
		if len(parts) >= 3 {
			break
		}
	}
	return strings.Join(parts, " ")
}
