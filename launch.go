package main

import (
	"errors"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"syscall"
)

const keyEnvironment = "CODEX_GATEWAY_API_KEY"

func findCodex() (string, error) {
	names := []string{"codex"}
	if runtime.GOOS == "windows" {
		names = []string{"codex.exe", "codex.cmd"}
	}
	for _, dir := range filepath.SplitList(os.Getenv("PATH")) {
		dir = strings.Trim(dir, `"`)
		if !filepath.IsAbs(dir) {
			continue
		}
		for _, name := range names {
			path := filepath.Join(dir, name)
			if info, err := os.Stat(path); err == nil && info.Mode().IsRegular() && (runtime.GOOS == "windows" || info.Mode()&0111 != 0) {
				return path, nil
			}
		}
	}
	return "", errors.New("Codex was not found in PATH; install and configure Codex, then restart your terminal")
}

func replaceEnv(env []string, name, value string) []string {
	result := removeEnv(env, name)
	return append(result, name+"="+value)
}

func removeEnv(env []string, name string) []string {
	result := make([]string, 0, len(env))
	for _, item := range env {
		key, _, _ := strings.Cut(item, "=")
		if key == name || (runtime.GOOS == "windows" && strings.EqualFold(key, name)) {
			continue
		}
		result = append(result, item)
	}
	return result
}

func runChild(cmd *exec.Cmd, input io.Reader, output, errorOutput io.Writer) (int, error) {
	cmd.Stdin, cmd.Stdout, cmd.Stderr = input, output, errorOutput
	// The child shares the console and receives Ctrl+C itself. Do not use CommandContext.
	err := cmd.Run()
	if err == nil {
		return 0, nil
	}
	var exit *exec.ExitError
	if errors.As(err, &exit) {
		if status, ok := exit.Sys().(syscall.WaitStatus); ok && status.Signaled() {
			return 128 + int(status.Signal()), nil
		}
		return exit.ExitCode(), nil
	}
	return 1, errors.New("could not start Codex; check its installation and PATH entry")
}
