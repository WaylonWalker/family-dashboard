package main

import (
	"os"
	"path/filepath"
	"testing"
)

func TestConnectedDisplays(t *testing.T) {
	root := t.TempDir()
	edid := make([]byte, 128)
	copy(edid, []byte{0, 255, 255, 255, 255, 255, 255, 0})
	edid[127] = 6
	create := func(name, status string, identity []byte) {
		t.Helper()
		dir := filepath.Join(root, name)
		if err := os.Mkdir(dir, 0700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(dir, "status"), []byte(status), 0600); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(dir, "edid"), identity, 0600); err != nil {
			t.Fatal(err)
		}
	}
	create("card0-DP-1", "connected\n", edid)
	create("card0-HDMI-A-1", "disconnected\n", edid)
	create("card0-eDP-1", "connected\n", edid)
	create("card1-DP-2", "connected\n", make([]byte, 128))
	displays, err := connectedDisplays(root)
	if err != nil {
		t.Fatal(err)
	}
	if len(displays) != 3 {
		t.Fatalf("expected three connected displays, got %+v", displays)
	}
	if displays[0].Connector != "card0-DP-1" || !displays[0].External || len(displays[0].Fingerprint) != 64 {
		t.Fatalf("unexpected external display: %+v", displays[0])
	}
	if displays[1].External || displays[1].Fingerprint != displays[0].Fingerprint {
		t.Fatalf("internal display or stable identity not recognized: %+v", displays[1])
	}
	if displays[2].Fingerprint != "" {
		t.Fatalf("invalid EDID assigned an identity: %+v", displays[2])
	}
}
