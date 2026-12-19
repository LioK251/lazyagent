package main

import (
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"

	"golang.org/x/sys/windows"
)

const wrapperEnvironment = "LAZYAGENT_CODEX_CMD"

func codexCommand(path, key string, extraArgs ...string) (*exec.Cmd, error) {
	if err := validateKey(key); err != nil {
		return nil, err
	}
	cmd := exec.Command(path, extraArgs...)
	cmd.Env = replaceEnv(os.Environ(), keyEnvironment, key)
	if strings.EqualFold(filepath.Ext(path), ".cmd") {
		system, err := windows.GetSystemDirectory()
		if err != nil {
			return nil, errors.New("could not locate the Windows command processor")
		}
		cmd = exec.Command(filepath.Join(system, "cmd.exe"))
		cmd.Env = replaceEnv(replaceEnv(os.Environ(), keyEnvironment, key), wrapperEnvironment, path)
		// Expand the path once from the environment so %, ! and & in it remain literal.
		cmdLine := `cmd.exe /d /s /v:off /c ""%LAZYAGENT_CODEX_CMD%"`
		for _, arg := range extraArgs {
			escaped := strings.ReplaceAll(arg, `"`, `\"`)
			cmdLine += ` "` + escaped + `"`
		}
		cmdLine += `"`
		cmd.SysProcAttr = &syscall.SysProcAttr{CmdLine: cmdLine}
	}
	return cmd, nil
}

func enableANSI() bool {
	return enableANSIOutput(os.Stdout)
}

func enableANSIOutput(output *os.File) bool {
	var mode uint32
	handle := windows.Handle(output.Fd())
	return windows.GetConsoleMode(handle, &mode) == nil && windows.SetConsoleMode(handle, mode|windows.ENABLE_VIRTUAL_TERMINAL_PROCESSING) == nil
}

type consoleState struct {
	modes             map[windows.Handle]uint32
	inputCP, outputCP uint32
}

func captureConsole() consoleState {
	s := consoleState{modes: make(map[windows.Handle]uint32)}
	for _, f := range []*os.File{os.Stdin, os.Stdout, os.Stderr} {
		handle := windows.Handle(f.Fd())
		var mode uint32
		if windows.GetConsoleMode(handle, &mode) == nil {
			s.modes[handle] = mode
		}
	}
	s.inputCP, _ = windows.GetConsoleCP()
	s.outputCP, _ = windows.GetConsoleOutputCP()
	return s
}

func (s consoleState) restore() {
	for handle, mode := range s.modes {
		_ = windows.SetConsoleMode(handle, mode)
	}
	if s.inputCP != 0 {
		_ = windows.SetConsoleCP(s.inputCP)
	}
	if s.outputCP != 0 {
		_ = windows.SetConsoleOutputCP(s.outputCP)
	}
}
