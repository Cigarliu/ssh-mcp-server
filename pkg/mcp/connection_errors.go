package mcp

import (
	"context"
	"errors"
	"net"

	"github.com/cigar/sshmcp/internal/state"
	"github.com/cigar/sshmcp/pkg/sshmcp"
	"github.com/modelcontextprotocol/go-sdk/mcp"
)

// Only constant argument validation messages may pass this boundary.
// Wrapped transport errors can contain private endpoints and server text.
type connectionInput string

func (e connectionInput) Error() string { return string(e) }

// For failures before dispatch only. An interrupted command has unknown effects.
func connectionFailure(err error) *mcp.CallToolResult {
	var input connectionInput
	var trust *sshmcp.HostKeyError
	var network net.Error
	code := "CONNECTION_BLOCKED"
	hint := "Report the failure and stop for this target. Do not attempt recovery."
	switch {
	case errors.As(err, &input):
		return failureResult(obj{"error": "INVALID_CONNECTION_ARGUMENTS", "operation_executed": false, "hint": input.Error()})
	case errors.Is(err, state.ErrProfileMissing):
		code = "PROFILE_NOT_FOUND"
		hint = "Ask for the correct saved ID or use connection_list."
	case errors.Is(err, state.ErrProfileConflict):
		code = "PROFILE_ALREADY_EXISTS"
		hint = "Use the existing saved ID only after confirming the intended target."
	case errors.As(err, &trust):
		// Deliberately indistinguishable from a local policy denial.
	case errors.Is(err, context.Canceled):
		code = "CONNECTION_CANCELLED"
	case errors.Is(err, context.DeadlineExceeded) || (errors.As(err, &network) && network.Timeout()):
		code = "CONNECTION_TIMEOUT"
	case errors.As(err, &network):
		code = "TARGET_UNREACHABLE"
	}
	return failureResult(obj{"error": code, "retryable": false, "operation_executed": false, "hint": hint})
}
