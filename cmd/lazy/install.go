package main

import (
	"bytes"
	"errors"
	"os"
)

func copyExecutable(source, target string) error {
	from, err := os.Stat(source)
	if err != nil {
		return errors.New("could not read the running executable")
	}
	if to, err := os.Stat(target); err == nil && os.SameFile(from, to) {
		return os.Chmod(target, 0700)
	}
	data, err := os.ReadFile(source)
	if err != nil {
		return errors.New("could not read the running executable")
	}
	if old, err := os.ReadFile(target); err == nil && bytes.Equal(data, old) {
		return os.Chmod(target, 0700)
	}
	if err := atomicWrite(target, data, 0700); err != nil {
		return errors.New("could not install the executable; close other copies of lazy and retry install")
	}
	return nil
}
