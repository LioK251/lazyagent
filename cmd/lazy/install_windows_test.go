package main

import (
	"fmt"
	"os"
	"testing"
	"time"

	"golang.org/x/sys/windows/registry"
)

func TestAppendUserPath(t *testing.T) {
	t.Setenv("LOCALAPPDATA", `C:\Users\Тест\AppData\Local`)
	dir := `C:\Users\Тест\AppData\Local\Programs\lazyagent`
	for _, tt := range []struct {
		current, expected string
		changed           bool
	}{
		{"", dir, true},
		{`C:\Other`, `C:\Other;` + dir, true},
		{`C:\Other;`, `C:\Other;` + dir, true},
		{dir, dir, false},
		{`C:\Other;` + dir + `\;C:\More`, `C:\Other;` + dir + `\;C:\More`, false},
		{`"c:\users\тест\appdata\local\programs\LAZYAGENT"`, `"c:\users\тест\appdata\local\programs\LAZYAGENT"`, false},
		{`%LOCALAPPDATA%\Programs\lazyagent`, `%LOCALAPPDATA%\Programs\lazyagent`, false},
	} {
		got, changed := appendUserPath(tt.current, dir)
		if got != tt.expected || changed != tt.changed {
			t.Errorf("PATH changed unexpectedly: got %q (%v), want %q (%v)", got, changed, tt.expected, tt.changed)
		}
	}
}

func TestRegistryPathIsIdempotent(t *testing.T) {
	for _, kind := range []uint32{registry.SZ, registry.EXPAND_SZ} {
		t.Run(fmt.Sprint(kind), func(t *testing.T) {
			name := fmt.Sprintf(`Software\lazyagent-test-%d-%d`, os.Getpid(), time.Now().UnixNano())
			key, _, err := registry.CreateKey(registry.CURRENT_USER, name, registry.ALL_ACCESS)
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() {
				key.Close()
				if err := registry.DeleteKey(registry.CURRENT_USER, name); err != nil {
					t.Error(err)
				}
			})
			original := `%USERPROFILE%\bin;C:\Other`
			if kind == registry.SZ {
				err = key.SetStringValue("Path", original)
			} else {
				err = key.SetExpandStringValue("Path", original)
			}
			if err != nil {
				t.Fatal(err)
			}
			if err := key.SetStringValue("Unrelated", "keep"); err != nil {
				t.Fatal(err)
			}
			dir := `C:\Programs with spaces\lazyagent`
			for range 2 {
				if err := addUserPath(key, dir); err != nil {
					t.Fatal(err)
				}
			}
			value, gotKind, err := key.GetStringValue("Path")
			if err != nil || value != original+";"+dir || gotKind != kind {
				t.Fatal("PATH contents or registry type changed", err)
			}
			if value, _, err := key.GetStringValue("Unrelated"); err != nil || value != "keep" {
				t.Fatal("unrelated registry value changed")
			}
		})
	}
}
