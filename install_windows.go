package main

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"unsafe"

	"golang.org/x/sys/windows"
	"golang.org/x/sys/windows/registry"
)

func pathEntry(value string) string {
	value = strings.Trim(strings.TrimSpace(value), `"`)
	if expanded, err := registry.ExpandString(value); err == nil {
		value = expanded
	}
	return filepath.Clean(value)
}

func appendUserPath(current, dir string) (string, bool) {
	for _, entry := range strings.Split(current, ";") {
		if strings.EqualFold(pathEntry(entry), pathEntry(dir)) {
			return current, false
		}
	}
	if current == "" || strings.HasSuffix(current, ";") {
		return current + dir, true
	}
	return current + ";" + dir, true
}

func addUserPath(key registry.Key, dir string) error {
	current, kind, err := key.GetStringValue("Path")
	if err != nil && !errors.Is(err, registry.ErrNotExist) {
		return errors.New("could not read your user PATH")
	}
	updated, changed := appendUserPath(current, dir)
	if !changed {
		return nil
	}
	if kind == registry.EXPAND_SZ || errors.Is(err, registry.ErrNotExist) {
		err = key.SetExpandStringValue("Path", updated)
	} else {
		err = key.SetStringValue("Path", updated)
	}
	if err != nil {
		return errors.New("the EXE was copied, but your user PATH could not be updated; retry lazy install")
	}
	return nil
}

func install(ctx context.Context) (string, error) {
	base := os.Getenv("LOCALAPPDATA")
	if !filepath.IsAbs(base) {
		return "", errors.New("could not locate this user's LOCALAPPDATA directory")
	}
	source, err := os.Executable()
	if err != nil {
		return "", errors.New("could not locate the running EXE")
	}
	dir := filepath.Join(base, "Programs", "lazyagent")
	target := filepath.Join(dir, "lazy.exe")
	err = withFileLock(ctx, filepath.Join(dir, ".install.lock"), func() error {
		key, _, err := registry.CreateKey(registry.CURRENT_USER, "Environment", registry.QUERY_VALUE|registry.SET_VALUE)
		if err != nil {
			return errors.New("could not open your user PATH")
		}
		defer key.Close()
		if err := copyExecutable(source, target); err != nil {
			return err
		}
		return addUserPath(key, dir)
	})
	if err != nil {
		return "", err
	}
	environment, _ := windows.UTF16PtrFromString("Environment")
	var result uintptr
	_, _, _ = windows.NewLazySystemDLL("user32.dll").NewProc("SendMessageTimeoutW").Call(
		0xffff, 0x001a, 0, uintptr(unsafe.Pointer(environment)), 0x0002, 2000, uintptr(unsafe.Pointer(&result)),
	)
	return target, nil
}
