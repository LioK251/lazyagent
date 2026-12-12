package main

import (
	"os"
	"os/exec"

	"github.com/charmbracelet/x/term"
)

func codexCommand(path, key string, extraArgs ...string) (*exec.Cmd, error) {
	if err := validateKey(key); err != nil {
		return nil, err
	}
	cmd := exec.Command(path, extraArgs...)
	cmd.Env = replaceEnv(os.Environ(), keyEnvironment, key)
	return cmd, nil
}

func enableANSI() bool { return true }

func enableANSIOutput(output *os.File) bool { return term.IsTerminal(output.Fd()) }

type consoleState struct{ modes map[uintptr]*term.State }

func captureConsole() consoleState {
	s := consoleState{modes: make(map[uintptr]*term.State)}
	for _, f := range []*os.File{os.Stdin, os.Stdout, os.Stderr} {
		if state, err := term.GetState(f.Fd()); err == nil {
			s.modes[f.Fd()] = state
		}
	}
	return s
}

func (s consoleState) restore() {
	for fd, mode := range s.modes {
		_ = term.Restore(fd, mode)
	}
}
