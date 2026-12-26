package main

import (
	"bytes"
	"embed"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strconv"
	"strings"
)

//go:embed artwork/*.png
var deckArtwork embed.FS

type steamShortcut struct {
	id         uint32
	name       string
	executable string
	options    string
}

func readSteamShortcuts(data []byte) ([]steamShortcut, error) {
	reader := bytes.NewReader(data)
	var shortcuts []steamShortcut
	var current steamShortcut
	depth := 0
	readString := func() (string, error) {
		var value []byte
		for {
			ch, err := reader.ReadByte()
			if err != nil || ch == 0 {
				return string(value), err
			}
			value = append(value, ch)
		}
	}
	for {
		kind, err := reader.ReadByte()
		if err != nil {
			return nil, err
		}
		if kind == 8 {
			switch depth {
			case 0:
				if reader.Len() != 0 {
					return nil, errors.New("unexpected bytes after Steam shortcut list")
				}
				return shortcuts, nil
			case 2:
				shortcuts = append(shortcuts, current)
			}
			depth--
			continue
		}
		key, err := readString()
		if err != nil {
			return nil, err
		}
		if depth == 0 && (kind != 0 || key != "shortcuts") {
			return nil, errors.New("invalid Steam shortcut list")
		}
		switch kind {
		case 0:
			depth++
			if depth == 2 {
				current = steamShortcut{}
			}
		case 1:
			value, err := readString()
			if err != nil {
				return nil, err
			}
			if depth == 2 {
				switch strings.ToLower(key) {
				case "appname":
					current.name = value
				case "exe":
					current.executable = value
				case "launchoptions":
					current.options = value
				}
			}
		case 2, 3, 4, 6:
			var value uint32
			if err := binary.Read(reader, binary.LittleEndian, &value); err != nil {
				return nil, err
			}
			if depth == 2 && kind == 2 && strings.EqualFold(key, "appid") {
				current.id = value
			}
		case 7:
			var value uint64
			if err := binary.Read(reader, binary.LittleEndian, &value); err != nil {
				return nil, err
			}
		default:
			return nil, fmt.Errorf("unsupported Steam shortcut field type %d", kind)
		}
	}
}

func copySteamArtwork(grid string, id uint32) error {
	base := strconv.FormatUint(uint64(id), 10)
	slots := []struct{ suffix, file string }{
		{"p", "portrait"}, {"", "landscape"}, {"_hero", "hero"}, {"_logo", "logo"},
	}
	for _, slot := range slots {
		stem := filepath.Join(grid, base+slot.suffix)
		present := false
		for _, ext := range []string{".png", ".jpg", ".jpeg", ".webp"} {
			if _, err := os.Lstat(stem + ext); err == nil {
				present = true
				break
			} else if !errors.Is(err, os.ErrNotExist) {
				return err
			}
		}
		if present {
			continue
		}
		if err := os.MkdirAll(grid, 0700); err != nil {
			return err
		}
		data, err := deckArtwork.ReadFile("artwork/" + slot.file + ".png")
		if err != nil {
			return err
		}
		// Hard-link a complete temporary image into place without overwriting
		// a file Steam or the user writes concurrently.
		err = func() error {
			tmp, err := os.CreateTemp(grid, ".family-hq-art-*")
			if err != nil {
				return err
			}
			defer os.Remove(tmp.Name())
			_, writeErr := tmp.Write(data)
			if err := errors.Join(writeErr, tmp.Close()); err != nil {
				return err
			}
			return os.Link(tmp.Name(), stem+".png")
		}()
		if err != nil && !errors.Is(err, os.ErrExist) {
			return err
		}
	}
	return nil
}

func familyHQShortcut(shortcut steamShortcut, launcher string) bool {
	target := filepath.Clean(strings.Trim(strings.TrimSpace(shortcut.executable), `"`))
	if target == launcher {
		return true
	}
	if resolved, err := filepath.EvalSymlinks(target); err == nil && resolved == launcher {
		return true
	}
	if !strings.EqualFold(strings.TrimSpace(shortcut.name), "Family HQ Deck") {
		return false
	}
	switch strings.ToLower(filepath.Base(target)) {
	case "com.waylonwalker.familyhqdeck.desktop", "family-hq-deck", "family-hq-deck.appimage":
		return true
	case "env", "bash", "sh":
		// Steam may store the executable in LaunchOptions when a desktop
		// entry is wrapped in env or a shell.
		return shortcut.options == launcher ||
			strings.Contains(" "+shortcut.options+" ", " "+launcher+" ") ||
			strings.Contains(" "+shortcut.options+" ", ` "`+launcher+`" `)
	default:
		return false
	}
}

func installSteamArtwork(userdata, launcher string) error {
	accounts, err := os.ReadDir(userdata)
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	var problems []error
	for _, account := range accounts {
		id, err := strconv.ParseUint(account.Name(), 10, 32)
		if !account.IsDir() || err != nil || id == 0 {
			continue
		}
		config := filepath.Join(userdata, account.Name(), "config")
		data, err := readBoundedFile(filepath.Join(config, "shortcuts.vdf"), 8<<20)
		if errors.Is(err, os.ErrNotExist) {
			continue
		}
		if err != nil {
			problems = append(problems, err)
			continue
		}
		shortcuts, err := readSteamShortcuts(data)
		if err != nil {
			problems = append(problems, err)
			continue
		}
		for _, shortcut := range shortcuts {
			executable := strings.Trim(shortcut.executable, "\"")
			if shortcut.id < 1<<31 || filepath.Clean(executable) != launcher {
				continue
			}
			if err := copySteamArtwork(filepath.Join(config, "grid"), shortcut.id); err != nil {
				problems = append(problems, err)
			}
		}
	}
	return errors.Join(problems...)
}

func syncSteamArtwork(root string) {
	home, err := os.UserHomeDir()
	if err != nil {
		return
	}
	launcher := filepath.Join(root, "bin", "family-hq-deck")
	steamDirs := []string{
		filepath.Join(home, ".steam", "steam"),
		filepath.Join(home, ".steam", "root"),
		filepath.Join(home, ".local", "share", "Steam"),
		filepath.Join(home, ".var", "app", "com.valvesoftware.Steam", "data", "Steam"),
	}
	if data, err := defaultDataHome(); err == nil {
		steamDirs = append(steamDirs, filepath.Join(data, "Steam"))
	}
	seen := make(map[string]bool)
	for _, dir := range steamDirs {
		userdata, err := filepath.EvalSymlinks(filepath.Join(dir, "userdata"))
		if err != nil || seen[userdata] {
			continue
		}
		seen[userdata] = true
		if err := installSteamArtwork(userdata, launcher); err != nil {
			fmt.Fprintln(os.Stderr, "Steam artwork:", err)
		}
	}
}

func writeDesktopIcon(path string) error {
	data, err := deckArtwork.ReadFile("artwork/icon.png")
	if err != nil {
		return err
	}
	return atomicWrite(path, 0644, func(w io.Writer) error {
		_, err := w.Write(data)
		return err
	})
}
