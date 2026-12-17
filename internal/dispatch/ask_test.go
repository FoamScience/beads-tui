package dispatch

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestAskPassesOnWhatClaudeSaid(t *testing.T) {
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "claude"), []byte("#!/bin/sh\necho usage limit reached\necho details >&2\nexit 1\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", dir)
	_, err := Ask("haiku", "x")
	if err == nil || !strings.Contains(err.Error(), "usage limit reached details") {
		t.Errorf("error %v", err)
	}
}
