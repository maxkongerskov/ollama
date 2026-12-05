package llamacppcheck

import (
	"context"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/ollama/ollama/internal/llamaoverride"
)

// TestInstallRealRelease is a gated end-to-end test that downloads a real
// unslothai/llama.cpp release, verifies, extracts, and activates it in the
// user's override root. Run with:
//
//	LLAMACPP_INTEGRATION=1 LLAMACPP_TAG=b12966-mix-e49c75f go test ./app/llamacppcheck/ -run TestInstallRealRelease -v
//
// It is skipped by default because it hits the network and writes to
// ~/.ollama/llama-server.
func TestInstallRealRelease(t *testing.T) {
	if os.Getenv("LLAMACPP_INTEGRATION") != "1" {
		t.Skip("set LLAMACPP_INTEGRATION=1 to run")
	}
	tag := os.Getenv("LLAMACPP_TAG")
	if tag == "" {
		tag = "b12966-mix-e49c75f"
	}

	var stages []string
	err := Install(context.Background(), tag, func(p InstallProgress) {
		stages = append(stages, p.Stage)
		t.Logf("progress: %s %s", p.Stage, p.Message)
	})
	if err != nil {
		t.Fatalf("Install failed: %v", err)
	}

	// Verify activation
	if got := llamaoverride.ActiveTag(); got != tag {
		t.Errorf("ActiveTag = %q, want %q", got, tag)
	}
	dir := llamaoverride.ActiveDir()
	if dir == "" {
		t.Fatal("ActiveDir empty after install")
	}

	// The installed binary should report the right build
	out, err := exec.Command(filepath.Join(dir, llamaoverride.BinaryName()), "--version").CombinedOutput()
	if err != nil {
		t.Fatalf("llama-server --version failed: %v\n%s", err, out)
	}
	version := string(out)
	t.Logf("installed version: %s", strings.TrimSpace(version))
	// The tag is "bNNNNN-..."; llama-server --version reports "build NNNNN".
	if num, ok := BuildNumber(tag); ok {
		if !strings.Contains(version, fmt.Sprintf("build %d", num)) {
			t.Errorf("version output %q does not mention build %d", version, num)
		}
	}

	t.Logf("stages: %v", stages)
}