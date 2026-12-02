package executionchannel

import (
	"crypto/sha256"
	"encoding/hex"
)

const NetworkFailure = "pmc-execution-network-failure-v1"

func ContextHash(token string) string {
	sum := sha256.Sum256([]byte(token))
	return hex.EncodeToString(sum[:])
}

// Scope binds a diagnostic to the injected server and the current attempt
// without putting an execution credential into the terminal output.
func Scope(contextHash, server string) string {
	sum := sha256.Sum256([]byte(NetworkFailure + "\x00" + server + "\x00" + contextHash))
	return hex.EncodeToString(sum[:])
}
