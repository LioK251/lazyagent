package main

import (
	"bytes"
	"context"
	"errors"
	"io"
	"os"
	"path/filepath"
	"strings"
)

const shellPathLine = `export PATH="$HOME/.local/bin:$PATH"`

func addShellPath(path string) error {
	var data []byte
	f, err := os.Open(path)
	if err == nil {
		data, err = io.ReadAll(io.LimitReader(f, maxStoreSize+1))
		f.Close()
		if len(data) > maxStoreSize {
			return errors.New("your shell configuration is too large; it has not been changed")
		}
	} else if errors.Is(err, os.ErrNotExist) {
		err = nil
	}
	if err != nil {
		return errors.New("could not read your shell configuration; it has not been changed")
	}
	for _, line := range strings.Split(string(data), "\n") {
		if strings.TrimSpace(line) == shellPathLine {
			return nil
		}
	}
	line := shellPathLine + "\n"
	if len(data) > 0 && !bytes.HasSuffix(data, []byte("\n")) {
		line = "\n" + line
	}
	f, err = os.OpenFile(path, os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0600)
	if err != nil {
		return errors.New("the executable was copied, but your shell PATH could not be updated; retry lazy install")
	}
	defer f.Close()
	if _, err := f.WriteString(line); err != nil {
		return errors.New("could not append to your shell configuration; retry lazy install")
	}
	return f.Sync()
}

func install(ctx context.Context) (string, error) {
	home, err := os.UserHomeDir()
	if err != nil || !filepath.IsAbs(home) {
		return "", errors.New("could not locate this user's home directory")
	}
	config := filepath.Join(home, ".zshrc")
	if shell := filepath.Base(os.Getenv("SHELL")); shell == "bash" {
		config = filepath.Join(home, ".bash_profile")
		for _, name := range []string{".bash_profile", ".bash_login", ".profile"} {
			path := filepath.Join(home, name)
			if _, err := os.Stat(path); err == nil {
				config = path
				break
			} else if !errors.Is(err, os.ErrNotExist) {
				return "", errors.New("could not read your bash startup configuration; it has not been changed")
			}
		}
	} else if shell != "zsh" && shell != "." {
		return "", errors.New("lazy install supports zsh and bash; place lazy in a directory in your PATH for other shells")
	}
	source, err := os.Executable()
	if err != nil {
		return "", errors.New("could not locate the running executable")
	}
	dir := filepath.Join(home, ".local", "bin")
	target := filepath.Join(dir, "lazy")
	err = withFileLock(ctx, filepath.Join(dir, ".lazyagent-install.lock"), func() error {
		if err := copyExecutable(source, target); err != nil {
			return err
		}
		return addShellPath(config)
	})
	return target, err
}
