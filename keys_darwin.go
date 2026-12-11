package main

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/base64"
	"errors"
	"os/exec"
	"strings"
	"sync"
	"time"
)

var (
	keychainMu      sync.Mutex
	keychainSecret  []byte
	errKeychain     = errors.New("could not access macOS Keychain; unlock your login keychain and try again")
	securityCommand = exec.CommandContext
)

func readKeychain(ctx context.Context) ([]byte, error) {
	return securityCommand(ctx, "/usr/bin/security", "find-generic-password", "-s", "lazyagent", "-a", "profile-encryption-v1", "-w").Output()
}

func keychainKey(create bool) ([]byte, error) {
	keychainMu.Lock()
	defer keychainMu.Unlock()
	if len(keychainSecret) != 0 {
		return bytes.Clone(keychainSecret), nil
	}
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	data, err := readKeychain(ctx)
	if err != nil {
		var exit *exec.ExitError
		// security returns the low byte of errSecItemNotFound (-25300).
		if !create || !errors.As(err, &exit) || exit.ExitCode() != 44 {
			clear(data)
			return nil, errKeychain
		}
		clear(data)
		key := make([]byte, 32)
		defer clear(key)
		if _, err := rand.Read(key); err != nil {
			return nil, err
		}
		input := base64.StdEncoding.AppendEncode([]byte("add-generic-password -s lazyagent -a profile-encryption-v1 -w "), key)
		input = append(input, '\n')
		defer clear(input)
		// Feed the secret through stdin so it never appears in process arguments.
		cmd := securityCommand(ctx, "/usr/bin/security", "-i", "-q")
		cmd.Stdin = bytes.NewReader(input)
		_ = cmd.Run()
		// Do not update existing items; a concurrent creator's key must win.
		data, err = readKeychain(ctx)
		if err != nil {
			clear(data)
			return nil, errKeychain
		}
	}
	defer clear(data)
	key, err := base64.StdEncoding.Strict().DecodeString(strings.TrimSpace(string(data)))
	if err != nil || len(key) != 32 {
		clear(key)
		return nil, errKeychain
	}
	keychainSecret = key
	return bytes.Clone(keychainSecret), nil
}

func encryptKey(value string) (string, error) {
	if err := validateKey(value); err != nil {
		return "", err
	}
	return encryptSecret(value)
}

func encryptSecret(value string) (string, error) {
	if value == "" {
		return "", errors.New("secret cannot be empty")
	}
	key, err := keychainKey(true)
	if err != nil {
		return "", err
	}
	defer clear(key)
	box, err := secretCipher(key)
	if err != nil {
		return "", err
	}
	plain := []byte(value)
	defer clear(plain)
	return base64.StdEncoding.EncodeToString(box.Seal(nil, nil, plain, []byte("lazyagent profile v1"))), nil
}

func decryptKey(value string) ([]byte, error) {
	plain, err := decryptSecret(value)
	if err != nil {
		return nil, err
	}
	if validateKey(string(plain)) != nil {
		clear(plain)
		return nil, errCorruptStore
	}
	return plain, nil
}

func decryptSecret(value string) ([]byte, error) {
	data, err := base64.StdEncoding.Strict().DecodeString(value)
	if err != nil {
		return nil, errCorruptStore
	}
	key, err := keychainKey(false)
	if err != nil {
		return nil, err
	}
	defer clear(key)
	box, err := secretCipher(key)
	if err != nil {
		return nil, err
	}
	plain, err := box.Open(nil, nil, data, []byte("lazyagent profile v1"))
	if err != nil {
		clear(plain)
		return nil, errCorruptStore
	}
	return plain, nil
}
