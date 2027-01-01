package aloop_test

import (
	"os"
	"os/exec"
	"path/filepath"
	"testing"

	"github.com/kelos-dev/aloop"
	"github.com/kelos-dev/aloop/backend"
)

func TestLiveMemory(t *testing.T) {
	if os.Getenv("ALOOP_LIVE_CODEX") != "1" {
		t.Skip("set ALOOP_LIVE_CODEX=1 to use a signed-in Codex CLI")
	}
	exe, err := exec.LookPath("codex")
	if err != nil {
		t.Fatal(err)
	}
	home := os.Getenv("CODEX_HOME")
	if home == "" {
		userHome, err := os.UserHomeDir()
		if err != nil {
			t.Fatal(err)
		}
		home = filepath.Join(userHome, ".codex")
	}
	model, err := backend.NewCodex(exe, "", home, []string{"PATH=" + os.Getenv("PATH"), "HOME=" + os.Getenv("HOME")})
	if err != nil {
		t.Fatal(err)
	}
	aloop.RunMemoryScore(t, model)
}
