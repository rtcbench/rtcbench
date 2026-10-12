package main

import (
	"os"
	"os/exec"
	"path/filepath"
	"testing"
)

func TestApplyPatchInsideCheckout(t *testing.T) {
	root := t.TempDir()
	if output, err := exec.Command("git", "init", "-q", root).CombinedOutput(); err != nil {
		t.Fatalf("git init: %v: %s", err, output)
	}
	source := filepath.Join(root, ".prepare", "src")
	if err := os.MkdirAll(source, 0o755); err != nil {
		t.Fatal(err)
	}
	file := filepath.Join(source, "value.txt")
	if err := os.WriteFile(file, []byte("before\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	patch := filepath.Join(root, "change.patch")
	if err := os.WriteFile(patch, []byte("--- a/value.txt\n+++ b/value.txt\n@@ -1 +1 @@\n-before\n+after\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := applyPatch(source, patch); err != nil {
		t.Fatal(err)
	}
	got, err := os.ReadFile(file)
	if err != nil || string(got) != "after\n" {
		t.Fatalf("patch was skipped: %q, %v", got, err)
	}
}
