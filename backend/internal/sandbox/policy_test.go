package sandbox

import (
	"errors"
	"os"
	"path/filepath"
	"testing"
)

func TestEnvFileBehindALinkIntoTheWorkspaceIsRefused(t *testing.T) {
	root := t.TempDir()
	ws := filepath.Join(root, "ws")
	if err := os.MkdirAll(ws, 0o755); err != nil {
		t.Fatal(err)
	}
	// secrets/ looks like a sibling of the workspace but points into it.
	if err := os.Symlink(ws, filepath.Join(root, "secrets")); err != nil {
		t.Fatal(err)
	}
	_, err := NewDockerProvider().Create(CreateOptions{
		Workspace: ws, Image: "img:1", EnvFile: filepath.Join(root, "secrets", "env"),
	})
	var sbErr *Error
	if !errors.As(err, &sbErr) {
		t.Fatalf("err = %v, want a sandbox.Error", err)
	}
}

func TestEnvFileNextToTheWorkspaceIsFine(t *testing.T) {
	root := t.TempDir()
	_, err := NewDockerProvider().Create(CreateOptions{
		Workspace: filepath.Join(root, "workspace"), Image: "img:1", EnvFile: filepath.Join(root, "env"),
	})
	if err != nil {
		t.Fatal(err)
	}
}

func TestLabelsAreSortedForStableArgs(t *testing.T) {
	sb, err := NewDockerProvider().Create(CreateOptions{
		Workspace: filepath.Join(t.TempDir(), "ws"), Image: "img:1",
		Labels: map[string]string{"b": "2", "a": "1"},
	})
	if err != nil {
		t.Fatal(err)
	}
	args, err := sb.(*DockerSandbox).RunArgs(nil)
	if err != nil {
		t.Fatal(err)
	}
	var labels []string
	for i := 0; i+1 < len(args); i++ {
		if args[i] == "--label" {
			labels = append(labels, args[i+1])
		}
	}
	if len(labels) != 2 || labels[0] != "a=1" || labels[1] != "b=2" {
		t.Fatalf("labels = %v", labels)
	}
}
