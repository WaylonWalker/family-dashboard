package main

import (
	"bytes"
	"encoding/binary"
	"image/png"
	"os"
	"path/filepath"
	"testing"
)

func TestSteamArtworkFillsMissingSlotsForManagedShortcut(t *testing.T) {
	userdata := t.TempDir()
	config := filepath.Join(userdata, "165", "config")
	grid := filepath.Join(config, "grid")
	if err := os.MkdirAll(grid, 0700); err != nil {
		t.Fatal(err)
	}
	launcher := "/home/deck/.local/share/family-hq/bin/family-hq-deck"
	var shortcuts bytes.Buffer
	shortcuts.WriteString("\x00shortcuts\x00")
	for i, executable := range []string{launcher, "/opt/another-app"} {
		shortcuts.WriteString("\x00" + string(rune('0'+i)) + "\x00\x01AppName\x00Renamed shortcut\x00\x01Exe\x00\"" + executable + "\"\x00\x02appid\x00")
		if err := binary.Write(&shortcuts, binary.LittleEndian, uint32(1<<31+i)); err != nil {
			t.Fatal(err)
		}
		shortcuts.WriteString("\x00tags\x00\x01" + "0\x00Favorites\x00\x08\x08")
	}
	shortcuts.WriteString("\x08\x08")
	vdf := filepath.Join(config, "shortcuts.vdf")
	if err := os.WriteFile(vdf, shortcuts.Bytes(), 0600); err != nil {
		t.Fatal(err)
	}
	custom := filepath.Join(grid, "2147483648_logo.jpg")
	if err := os.WriteFile(custom, []byte("user artwork"), 0600); err != nil {
		t.Fatal(err)
	}
	for range 2 {
		if err := installSteamArtwork(userdata, launcher); err != nil {
			t.Fatal(err)
		}
	}
	for name, size := range map[string][2]int{
		"2147483648p.png": {600, 900}, "2147483648.png": {920, 430}, "2147483648_hero.png": {1920, 620},
	} {
		data, err := os.ReadFile(filepath.Join(grid, name))
		if err != nil {
			t.Fatal(err)
		}
		image, err := png.DecodeConfig(bytes.NewReader(data))
		if err != nil || image.Width != size[0] || image.Height != size[1] {
			t.Fatalf("%s: %v %v", name, image, err)
		}
	}
	for _, name := range []string{"2147483648_logo.png", "2147483649p.png"} {
		if _, err := os.Stat(filepath.Join(grid, name)); !os.IsNotExist(err) {
			t.Fatalf("unexpected file %s: %v", name, err)
		}
	}
	for path, want := range map[string][]byte{vdf: shortcuts.Bytes(), custom: []byte("user artwork")} {
		if data, err := os.ReadFile(path); err != nil || !bytes.Equal(data, want) {
			t.Fatalf("%s was changed: %v", path, err)
		}
	}
	if _, err := readSteamShortcuts(shortcuts.Bytes()[:shortcuts.Len()-3]); err == nil {
		t.Fatal("accepted truncated Steam data")
	}
}

func TestFamilyHQShortcutTargets(t *testing.T) {
	launcher := "/home/deck/Family HQ/bin/family-hq-deck"
	for _, tc := range []struct {
		target  string
		name    string
		options string
		want    bool
	}{
		{launcher, "Renamed shortcut", "", true},
		{"/usr/bin/env", "Family HQ Deck", `FOO=bar "/home/deck/Family HQ/bin/family-hq-deck" launch-managed`, true},
		{"/home/deck/.local/share/applications/com.waylonwalker.familyhqdeck.desktop", "Family HQ Deck", "", true},
		{"/usr/bin/env", "Family HQ Deck", "", false},
		{"/usr/bin/family-hq-deck", "Other program", "", false},
	} {
		shortcut := steamShortcut{executable: tc.target, name: tc.name, options: tc.options}
		if familyHQShortcut(shortcut, launcher) != tc.want {
			t.Errorf("shortcut match for %+v should be %t", tc, tc.want)
		}
	}
}
