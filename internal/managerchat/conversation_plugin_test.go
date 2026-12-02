package managerchat_test

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

func TestConversationPluginIPC(t *testing.T) {
	node, err := exec.LookPath("node")
	if err != nil {
		t.Skip("Node is unavailable for the synthetic conversation plugin test")
	}
	home := t.TempDir()
	env := []string{"PATH=" + os.Getenv("PATH"), "HOME=" + home, "XDG_CONFIG_HOME=" + filepath.Join(home, ".config")}
	version := exec.CommandContext(t.Context(), node, "-p", "Number(process.versions.node.split('.')[0]) >= 18")
	version.Env = env
	output, err := version.Output()
	if err != nil {
		t.Fatal(err)
	}
	if strings.TrimSpace(string(output)) != "true" {
		t.Skip("the synthetic conversation plugin test needs Node 18 or newer")
	}
	command := exec.CommandContext(t.Context(), node, "--test", "testdata/conversation.test.mjs")
	command.Env = env
	if output, err := command.CombinedOutput(); err != nil {
		t.Fatalf("conversation plugin fixture: %v\n%s", err, output)
	}
}
