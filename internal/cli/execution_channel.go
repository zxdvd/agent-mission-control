package cli

import (
	"errors"
	"fmt"
	"net"
	"os"
	"strings"
	"syscall"

	"github.com/zxdvd/agent-mission-control/internal/executionchannel"
)

func executionChannelDiagnostic(token, path string, err error) string {
	if len(token) != 64 || (path != "/context" && path != "/checkpoint") {
		return ""
	}
	var dial *net.OpError
	if !errors.As(err, &dial) || dial.Op != "dial" {
		return ""
	}
	var operation, errno string
	var call *os.SyscallError
	if errors.As(dial, &call) && (call.Syscall == "socket" || call.Syscall == "connect") {
		operation = call.Syscall
		switch {
		case errors.Is(call, syscall.EPERM):
			errno = "EPERM"
		case errors.Is(call, syscall.EACCES):
			errno = "EACCES"
		case errors.Is(call, syscall.ECONNREFUSED):
			errno = "ECONNREFUSED"
		case errors.Is(call, syscall.ENETUNREACH):
			errno = "ENETUNREACH"
		case errors.Is(call, syscall.EHOSTUNREACH):
			errno = "EHOSTUNREACH"
		}
	}
	if errno == "" && dial.Timeout() {
		operation, errno = "dial", "ETIMEDOUT"
	}
	if errno == "" {
		return ""
	}
	scope := executionchannel.Scope(executionchannel.ContextHash(token), os.Getenv("PMC_SERVER"))
	return fmt.Sprintf("%s %s %s %s %s", executionchannel.NetworkFailure, scope, strings.TrimPrefix(path, "/"), operation, errno)
}
