//go:build !unix

package speech

import (
	"os"
	"os/exec"
	"testing"
)

func assertCommandCredential(_ *testing.T, _ *exec.Cmd, _ bool) {}

func platformBaseTestEnv() []string {
	env := []string{"GORACE=atexit_sleep_ms=0"}
	if sr := os.Getenv("SYSTEMROOT"); sr != "" {
		env = append(env, "SYSTEMROOT="+sr)
	}
	return env
}

func isProcessAlive(_ int) bool {
	return false
}
