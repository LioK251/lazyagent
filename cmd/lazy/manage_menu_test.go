package main

import (
	"bufio"
	"bytes"
	"errors"
	"os"
	"strings"
	"testing"
)

func TestManageProfilesRoutesAddAndConfirmedRemoval(t *testing.T) {
	for _, tc := range []struct {
		input, prompt string
		remaining     int
	}{
		{"2\n1\n", "Profile name:", 1},
		{"2\n2\n1\nn\n0\n", `Remove profile "work"?`, 1},
		{"2\n2\n1\ny\n0\n", `Remove profile "work"?`, 0},
	} {
		s := testStore(t)
		saveProfile(t, s, "work", "synthetic-key")
		var output bytes.Buffer
		a := &app{store: s, ui: &ui{plain: true, input: os.Stdin, output: &output, reader: bufio.NewReader(strings.NewReader(tc.input))}}
		_, err := a.menu(t.Context())
		if !errors.Is(err, errAborted) || !strings.Contains(output.String(), tc.prompt) || len(loadStore(t, s).Profiles) != tc.remaining {
			t.Fatalf("unexpected profile action for %q: %v", tc.input, err)
		}
		main, _, _ := strings.Cut(output.String(), "Number [Enter")
		if !strings.Contains(main, "Manage profiles") || strings.Contains(main, "Add key") || strings.Contains(main, "Remove profile") {
			t.Fatal("main menu did not group profile actions")
		}
		if strings.Contains(main, "Set profile proxy") {
			t.Fatal("main menu showed the hidden proxy action")
		}
	}
}
