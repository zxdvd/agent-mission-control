//go:build !linux && !darwin

package execution

func readCodexUsage(_ runtimeConfig, _ Run) *codexUsage { return nil }
