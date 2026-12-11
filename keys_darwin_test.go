package main

import (
	"bytes"
	"context"
	"encoding/base64"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
)

func init() {
	if mode := os.Getenv("LAZYAGENT_TEST_SECURITY"); mode != "" {
		if mode == "create" {
			data, err := io.ReadAll(os.Stdin)
			if err != nil || os.WriteFile(os.Getenv("LAZYAGENT_TEST_SECURITY_INPUT"), data, 0600) != nil {
				os.Exit(99)
			}
		} else {
			fmt.Fprint(os.Stdout, os.Getenv("LAZYAGENT_TEST_SECURITY_OUTPUT"))
		}
		code, _ := strconv.Atoi(os.Getenv("LAZYAGENT_TEST_SECURITY_EXIT"))
		os.Exit(code)
	}
	// Shared tests use an in-memory fixture instead of the user's real Keychain.
	if os.Getenv("LAZYAGENT_LIVE_PROBE") != "1" {
		keychainSecret = bytes.Repeat([]byte{0x42}, 32)
	}
}

func TestKeychainCreationAndFailures(t *testing.T) {
	encoded := base64.StdEncoding.EncodeToString(bytes.Repeat([]byte{0x24}, 32))
	for _, test := range []struct {
		name   string
		create bool
		codes  []int
		output string
		wantOK bool
	}{
		{"existing", false, []int{0}, encoded, true},
		{"missing on read", false, []int{44}, "", false},
		{"locked", true, []int{36}, "", false},
		{"create", true, []int{44, 0, 0}, encoded, true},
		{"concurrent creator", true, []int{44, 45, 0}, encoded, true},
		{"creation failed", true, []int{44, 1, 44}, "", false},
		{"invalid base64", false, []int{0}, "not-base64", false},
		{"wrong key length", false, []int{0}, "YWJj", false},
	} {
		t.Run(test.name, func(t *testing.T) {
			oldCommand, oldKey := securityCommand, keychainSecret
			keychainSecret = nil
			defer func() { securityCommand, keychainSecret = oldCommand, oldKey }()
			inputPath := filepath.Join(t.TempDir(), "keychain-input")
			executable, err := os.Executable()
			if err != nil {
				t.Fatal(err)
			}
			calls := 0
			securityCommand = func(ctx context.Context, program string, args ...string) *exec.Cmd {
				if program != "/usr/bin/security" || calls >= len(test.codes) {
					t.Fatal("unexpected Keychain command")
				}
				mode := "read"
				if len(args) == 2 && args[0] == "-i" && args[1] == "-q" {
					mode = "create"
				} else if strings.Join(args, " ") != "find-generic-password -s lazyagent -a profile-encryption-v1 -w" {
					t.Fatal("unexpected Keychain arguments")
				}
				cmd := exec.CommandContext(ctx, executable)
				cmd.Env = append(os.Environ(), "LAZYAGENT_TEST_SECURITY="+mode, "LAZYAGENT_TEST_SECURITY_INPUT="+inputPath, "LAZYAGENT_TEST_SECURITY_OUTPUT="+test.output, "LAZYAGENT_TEST_SECURITY_EXIT="+strconv.Itoa(test.codes[calls]))
				calls++
				return cmd
			}
			key, err := keychainKey(test.create)
			defer clear(key)
			if test.wantOK {
				if err != nil || !bytes.Equal(key, bytes.Repeat([]byte{0x24}, 32)) {
					t.Fatal("Keychain did not return the saved key")
				}
				key[0] ^= 1
				cached, err := keychainKey(false)
				if err != nil || !bytes.Equal(cached, bytes.Repeat([]byte{0x24}, 32)) {
					t.Fatal("returned key was not isolated from the cache")
				}
				clear(cached)
			} else if !errors.Is(err, errKeychain) || len(keychainSecret) != 0 {
				t.Fatal("Keychain failure was accepted or cached")
			}
			if calls != len(test.codes) {
				t.Fatal("Keychain silently skipped an operation")
			}
			if len(test.codes) == 3 {
				input, err := os.ReadFile(inputPath)
				fields := strings.Fields(string(input))
				if err != nil || len(fields) != 7 || strings.Contains(string(input), "-U") || fields[5] != "-w" {
					t.Fatal("Keychain creation did not use stdin or could overwrite an existing key")
				}
				generated, err := base64.StdEncoding.DecodeString(fields[6])
				if err != nil || len(generated) != 32 {
					t.Fatal("Keychain creation did not generate a 256-bit key")
				}
				clear(generated)
			}
		})
	}
}

func TestMacKeyEncryptionAuthenticates(t *testing.T) {
	encrypted, err := encryptKey("synthetic-mac-key")
	if err != nil {
		t.Fatal(err)
	}
	plain, err := decryptKey(encrypted)
	if err != nil || string(plain) != "synthetic-mac-key" {
		t.Fatal("macOS key round trip failed")
	}
	clear(plain)
	data, _ := base64.StdEncoding.DecodeString(encrypted)
	data[len(data)-1] ^= 1
	if _, err := decryptKey(base64.StdEncoding.EncodeToString(data)); err == nil {
		t.Fatal("modified ciphertext was accepted")
	}
}
