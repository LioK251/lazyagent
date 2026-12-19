package main

import (
	"bufio"
	"bytes"
	"errors"
	"os"
	"strings"
	"testing"
)

func TestCombinedTransferMenuRoutesBothActions(t *testing.T) {
	for _, tc := range []struct {
		input, prompt string
	}{
		{"4\n1\n", "Export file:"},
		{"4\n2\n", "Import file:"},
	} {
		t.Run(tc.prompt, func(t *testing.T) {
			s := testStore(t)
			saveProfile(t, s, "work", "synthetic-key")
			before, _ := os.ReadFile(s.path)
			var output bytes.Buffer
			a := &app{store: s, ui: &ui{plain: true, input: os.Stdin, output: &output, reader: bufio.NewReader(strings.NewReader(tc.input))}}
			_, err := a.menu(t.Context())
			if !errors.Is(err, errAborted) || !strings.Contains(output.String(), tc.prompt) {
				t.Fatal("combined menu did not open the selected transfer operation", err)
			}
			mainMenu := strings.Split(output.String(), "Export / Import profiles")[0]
			if strings.Count(mainMenu, "Export / Import") != 1 || strings.Contains(mainMenu, "Export profiles") || strings.Contains(mainMenu, "Import profiles") {
				t.Fatal("main menu still has separate transfer buttons")
			}
			after, _ := os.ReadFile(s.path)
			if !bytes.Equal(before, after) {
				t.Fatal("canceling transfer changed the stored profiles")
			}
		})
	}
}

func TestCombinedTransferMenuImportsWhenEmpty(t *testing.T) {
	var output bytes.Buffer
	a := &app{store: testStore(t), ui: &ui{plain: true, input: os.Stdin, output: &output, reader: bufio.NewReader(strings.NewReader("2\n"))}}
	_, err := a.menu(t.Context())
	if !errors.Is(err, errAborted) || !strings.Contains(output.String(), "Import file:") || strings.Contains(output.String(), "Export file:") {
		t.Fatal("empty menu did not open import directly", err)
	}
}
