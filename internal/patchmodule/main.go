package main

import (
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
)

func main() {
	if err := prepare(); err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
}

func prepare() error {
	if len(os.Args) != 4 {
		return fmt.Errorf("usage: patchmodule module@version checksum patch")
	}
	patch, err := filepath.Abs(os.Args[3])
	if err != nil {
		return err
	}
	work, err := os.MkdirTemp(filepath.Dir(patch), ".prepare-")
	if err != nil {
		return err
	}
	defer os.RemoveAll(work)
	cmd := exec.Command("go", "mod", "download", "-json", os.Args[1])
	cmd.Dir, cmd.Stderr = work, os.Stderr
	cmd.Env = append(os.Environ(), "GOWORK=off", "GOFLAGS=")
	data, err := cmd.Output()
	if err != nil {
		return fmt.Errorf("download %s: %w", os.Args[1], err)
	}
	var module struct{ Dir, Sum string }
	if err := json.Unmarshal(data, &module); err != nil {
		return err
	}
	if module.Sum != os.Args[2] {
		return fmt.Errorf("%s checksum %s, want %s", os.Args[1], module.Sum, os.Args[2])
	}
	source := filepath.Join(work, "src")
	if err := os.CopyFS(source, os.DirFS(module.Dir)); err != nil {
		return err
	}
	if err := applyPatch(source, patch); err != nil {
		return fmt.Errorf("apply %s: %w", patch, err)
	}
	if err := os.WriteFile(filepath.Join(source, ".patched"), nil, 0o644); err != nil {
		return err
	}
	dest := filepath.Join(filepath.Dir(patch), "src")
	if err := os.RemoveAll(dest); err != nil {
		return err
	}
	return os.Rename(source, dest)
}

func applyPatch(source, patch string) error {
	cmd := exec.Command("git", "-c", "core.autocrlf=false", "apply", patch)
	cmd.Dir, cmd.Stdout, cmd.Stderr = source, os.Stdout, os.Stderr
	cmd.Env = append(os.Environ(), "GIT_CEILING_DIRECTORIES="+filepath.Dir(source))
	return cmd.Run()
}
