package main

import (
	"bytes"
	"context"
	"crypto/cipher"
	"crypto/pbkdf2"
	"crypto/rand"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"unicode"
	"unicode/utf8"
)

const exportPrefix = "lazyagent profiles v1\n"
const maxExportSize = 8 * maxStoreSize // JSON escaping can expand decrypted credentials.

var errInvalidExport = errors.New("the export is damaged or uses an unsupported format; profiles have not been changed")

type exportedProfile struct {
	Name          string `json:"name"`
	Key           string `json:"key"`
	ConsoleToken  string `json:"console_token,omitempty"`
	ConsoleUserID int64  `json:"console_user_id,omitempty"`
	ProxyURL      string `json:"proxy_url,omitempty"`
	LoginUsername string `json:"login_username,omitempty"`
	LoginPassword string `json:"login_password,omitempty"`
}

type profileExport struct {
	Last     string            `json:"last_selected,omitempty"`
	Profiles []exportedProfile `json:"profiles"`
}

func (p *profileExport) clear() {
	for i := range p.Profiles {
		p.Profiles[i] = exportedProfile{}
	}
}

func (p profileExport) validate() error {
	// Every encrypted profile needs more than 64 bytes in the bounded store.
	if p.Profiles == nil || len(p.Profiles) > maxStoreSize/64 {
		return errInvalidExport
	}
	names := profiles{Profiles: make([]profile, len(p.Profiles))}
	for i, item := range p.Profiles {
		names.Profiles[i].Name = item.Name
	}
	for i, item := range p.Profiles {
		if validateName(item.Name) != nil || validateKey(item.Key) != nil || names.find(item.Name) != i {
			return errInvalidExport
		}
		if item.ConsoleUserID < 0 || (item.ConsoleToken == "") != (item.ConsoleUserID == 0) {
			return errInvalidExport
		}
		if item.ConsoleToken != "" && validateKey(item.ConsoleToken) != nil {
			return errInvalidExport
		}
		if validateLogin(item.LoginUsername, item.LoginPassword, item.ConsoleUserID) != nil {
			return errInvalidExport
		}
		if item.ProxyURL != "" {
			if _, err := parseProxyURL(item.ProxyURL); err != nil {
				return errInvalidExport
			}
		}
	}
	if p.Last != "" && names.find(p.Last) < 0 {
		return errInvalidExport
	}
	return nil
}

func validateExportPassword(value string) error {
	if !utf8.ValidString(value) || utf8.RuneCountInString(value) < 12 || len(value) > 1024 || value != strings.TrimSpace(value) || strings.IndexFunc(value, unicode.IsControl) >= 0 {
		return errors.New("use 12 or more characters, up to 1024 bytes, without surrounding spaces or control characters")
	}
	return nil
}

func exportCipher(password string, salt []byte) (cipher.AEAD, error) {
	key, err := pbkdf2.Key(sha256.New, password, salt, 600000, 32)
	if err != nil {
		return nil, err
	}
	defer clear(key)
	return secretCipher(key)
}

func sealExport(plain []byte, password string) ([]byte, error) {
	if err := validateExportPassword(password); err != nil {
		return nil, err
	}
	header := make([]byte, len(exportPrefix)+16)
	copy(header, exportPrefix)
	if _, err := rand.Read(header[len(exportPrefix):]); err != nil {
		return nil, err
	}
	box, err := exportCipher(password, header[len(exportPrefix):])
	if err != nil {
		return nil, err
	}
	if len(header)+len(plain)+box.Overhead() > maxExportSize {
		return nil, errors.New("the export is too large; no file has been written")
	}
	return box.Seal(header, nil, plain, header), nil
}

func encodeProfileExport(p profiles, password string) ([]byte, error) {
	data := profileExport{Last: p.Last, Profiles: make([]exportedProfile, len(p.Profiles))}
	defer data.clear()
	for i, item := range p.Profiles {
		out := &data.Profiles[i]
		out.Name, out.ConsoleUserID, out.LoginUsername = item.Name, item.ConsoleUserID, item.LoginUsername
		for _, field := range []struct {
			encrypted string
			plain     *string
		}{{item.EncryptedKey, &out.Key}, {item.ConsoleToken, &out.ConsoleToken}, {item.ProxyURL, &out.ProxyURL}} {
			if field.encrypted == "" {
				continue
			}
			secret, err := decryptKey(field.encrypted)
			if err != nil {
				return nil, err
			}
			*field.plain = string(secret)
			clear(secret)
		}
		if item.LoginPassword != "" {
			secret, err := decryptSecret(item.LoginPassword)
			if err != nil {
				return nil, err
			}
			out.LoginPassword = string(secret)
			clear(secret)
		}
		if validateLogin(out.LoginUsername, out.LoginPassword, out.ConsoleUserID) != nil {
			return nil, errInvalidExport
		}
	}
	plain, err := json.Marshal(data)
	if err != nil {
		return nil, err
	}
	defer clear(plain)
	return sealExport(plain, password)
}

func decodeProfileExport(data []byte, password string) (profileExport, error) {
	if err := validateExportPassword(password); err != nil {
		return profileExport{}, err
	}
	headerSize := len(exportPrefix) + 16
	if len(data) < headerSize+28 || len(data) > maxExportSize || !bytes.HasPrefix(data, []byte(exportPrefix)) {
		return profileExport{}, errInvalidExport
	}
	box, err := exportCipher(password, data[len(exportPrefix):headerSize])
	if err != nil {
		return profileExport{}, err
	}
	plain, err := box.Open(nil, nil, data[headerSize:], data[:headerSize])
	if err != nil {
		return profileExport{}, errors.New("incorrect export password or damaged export; profiles have not been changed")
	}
	defer clear(plain)
	var p profileExport
	dec := json.NewDecoder(bytes.NewReader(plain))
	dec.DisallowUnknownFields()
	if dec.Decode(&p) != nil || dec.Decode(new(any)) != io.EOF || p.validate() != nil {
		p.clear()
		return profileExport{}, errInvalidExport
	}
	return p, nil
}

func (s store) importProfiles(ctx context.Context, incoming profileExport, previous profiles) error {
	if err := incoming.validate(); err != nil {
		return err
	}
	items := make([]profile, len(incoming.Profiles))
	for i, item := range incoming.Profiles {
		out := &items[i]
		out.Name, out.ConsoleUserID, out.LoginUsername = item.Name, item.ConsoleUserID, item.LoginUsername
		for _, field := range []struct {
			plain     string
			encrypted *string
		}{{item.Key, &out.EncryptedKey}, {item.ConsoleToken, &out.ConsoleToken}, {item.ProxyURL, &out.ProxyURL}} {
			if field.plain == "" {
				continue
			}
			value, err := encryptKey(field.plain)
			if err != nil {
				return err
			}
			*field.encrypted = value
		}
		if item.LoginPassword != "" {
			var err error
			out.LoginPassword, err = encryptSecret(item.LoginPassword)
			if err != nil {
				return err
			}
		}
	}
	return s.update(ctx, func(p *profiles) error {
		for _, item := range items {
			i, before := p.find(item.Name), previous.find(item.Name)
			if (i < 0) != (before < 0) || (i >= 0 && p.Profiles[i] != previous.Profiles[before]) {
				return errProfileChanged
			}
			if i >= 0 {
				item.Name = p.Profiles[i].Name
				p.Profiles[i] = item
			} else {
				p.Profiles = append(p.Profiles, item)
			}
		}
		if p.Last == "" && incoming.Last != "" {
			p.Last = p.Profiles[p.find(incoming.Last)].Name
		}
		return nil
	})
}

func validateFilePath(value string) error {
	if value == "" || len(value) > 4096 || !utf8.ValidString(value) || strings.IndexFunc(value, func(r rune) bool { return unicode.IsControl(r) || unicode.Is(unicode.Cf, r) }) >= 0 {
		return errors.New("enter a file path without control characters")
	}
	return nil
}

func (u *ui) transferPath(ctx context.Context, path, title string) (string, error) {
	var err error
	if path == "" {
		path, err = u.inputField(ctx, title, "For example: profiles.lazyagent", false, validateFilePath)
		if err != nil {
			return "", err
		}
	}
	if err := validateFilePath(path); err != nil {
		return "", err
	}
	if strings.HasPrefix(path, "~/") || strings.HasPrefix(path, `~\`) {
		home, err := os.UserHomeDir()
		if err != nil {
			return "", err
		}
		path = filepath.Join(home, path[2:])
	}
	return filepath.Abs(path)
}

func writeProfileExport(path string, data []byte) error {
	f, err := os.OpenFile(path, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0600)
	if err != nil {
		return errors.New("could not create the export; choose a new filename in an existing directory")
	}
	saved := false
	defer func() {
		f.Close()
		if !saved {
			os.Remove(path)
		}
	}()
	if _, err := f.Write(data); err != nil {
		return errors.New("could not write the export; the incomplete file has been removed")
	}
	if f.Sync() != nil || f.Close() != nil {
		return errors.New("could not save the export; the incomplete file has been removed")
	}
	saved = true
	return nil
}

func readProfileExport(path string) ([]byte, error) {
	info, err := os.Stat(path)
	if err != nil || !info.Mode().IsRegular() || info.Size() > maxExportSize {
		return nil, errors.New("could not read the export; choose a regular file smaller than 8 MiB")
	}
	f, err := os.Open(path)
	if err != nil {
		return nil, errors.New("could not open the export; profiles have not been changed")
	}
	defer f.Close()
	data, err := io.ReadAll(io.LimitReader(f, maxExportSize+1))
	if err != nil || len(data) > maxExportSize {
		return nil, errInvalidExport
	}
	return data, nil
}

func (a *app) transferProfiles(ctx context.Context) error {
	p, err := a.store.load(ctx)
	if err != nil {
		return err
	}
	if len(p.Profiles) == 0 {
		return a.importProfiles(ctx, "")
	}
	action, err := a.ui.selectChoice(ctx, "Export / Import profiles", []choice{{"[>] Export profiles", 0}, {"[<] Import profiles", 1}}, 0)
	if err != nil {
		return err
	}
	if action == 0 {
		return a.exportProfiles(ctx, "")
	}
	return a.importProfiles(ctx, "")
}

func (a *app) exportProfiles(ctx context.Context, path string) error {
	p, err := a.store.load(ctx)
	if err != nil {
		return err
	}
	if len(p.Profiles) == 0 {
		return errors.New("no profiles to export; add or import a profile first")
	}
	a.refreshHeader(p)
	path, err = a.ui.transferPath(ctx, path, "Export file")
	if err != nil {
		return err
	}
	password, err := a.ui.inputField(ctx, "Export password", "Use 12+ characters. Keep this password to import on another computer.", true, validateExportPassword)
	if err != nil {
		return err
	}
	defer func() { password = "" }()
	_, err = a.ui.inputField(ctx, "Confirm export password", "Enter the same password again.", true, func(value string) error {
		if value != password {
			return errors.New("passwords do not match")
		}
		return nil
	})
	if err != nil {
		return err
	}
	data, err := encodeProfileExport(p, password)
	if err != nil {
		return err
	}
	defer clear(data)
	if err := writeProfileExport(path, data); err != nil {
		return err
	}
	if !a.ui.inMenu {
		a.ui.report("Profiles exported to " + path)
	}
	return nil
}

func (a *app) importProfiles(ctx context.Context, path string) error {
	path, err := a.ui.transferPath(ctx, path, "Import file")
	if err != nil {
		return err
	}
	data, err := readProfileExport(path)
	if err != nil {
		return err
	}
	defer clear(data)
	if !bytes.HasPrefix(data, []byte(exportPrefix)) {
		return errInvalidExport
	}
	password, err := a.ui.inputField(ctx, "Export password", "Enter the password used when these profiles were exported.", true, validateExportPassword)
	if err != nil {
		return err
	}
	incoming, err := decodeProfileExport(data, password)
	password = ""
	if err != nil {
		return err
	}
	defer incoming.clear()
	p, err := a.store.load(ctx)
	if err != nil {
		return err
	}
	a.refreshHeader(p)
	replacements := 0
	for _, item := range incoming.Profiles {
		if p.find(item.Name) >= 0 {
			replacements++
		}
	}
	if replacements > 0 {
		yes, err := a.ui.confirm(ctx, fmt.Sprintf("Replace %d matching profiles, including their credentials and proxy settings?", replacements))
		if err != nil || !yes {
			return err
		}
	}
	if err := a.store.importProfiles(ctx, incoming, p); err != nil {
		return err
	}
	if !a.ui.inMenu {
		a.ui.report("Profiles imported from " + path)
	}
	return nil
}
