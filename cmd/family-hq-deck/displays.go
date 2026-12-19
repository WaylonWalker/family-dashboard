package main

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"os"
	"path/filepath"
	"strings"
)

type display struct {
	Connector   string `json:"connector"`
	External    bool   `json:"external"`
	Fingerprint string `json:"edid_sha256,omitempty"`
}

// connectedDisplays reads the kernel's DRM connectors without using a root
// helper or relying on KDE, X11 or Gamescope. Never treat a missing EDID as an
// identity or expose the raw EDID to the server.
func connectedDisplays(root string) ([]display, error) {
	entries, err := os.ReadDir(root)
	if err != nil {
		return nil, fmt.Errorf("read DRM connectors: %w", err)
	}
	result := make([]display, 0)
	for _, entry := range entries {
		name := entry.Name()
		card, connector, found := strings.Cut(name, "-")
		if !found || !strings.HasPrefix(card, "card") || connector == "" {
			continue
		}
		status, err := os.ReadFile(filepath.Join(root, name, "status"))
		if err != nil || strings.TrimSpace(string(status)) != "connected" {
			continue
		}
		internal := strings.HasPrefix(connector, "eDP-") ||
			strings.HasPrefix(connector, "LVDS-") ||
			strings.HasPrefix(connector, "DSI-")
		item := display{Connector: name, External: !internal}
		// A disconnected display can temporarily disappear between these reads.
		if edid, err := os.ReadFile(filepath.Join(root, name, "edid")); err == nil && validEDID(edid) {
			sum := sha256.Sum256(edid)
			item.Fingerprint = hex.EncodeToString(sum[:])
		}
		result = append(result, item)
	}
	return result, nil
}

// Reject empty, truncated and corrupt EDIDs rather than identifying a display
// from unreliable connector data during hotplug.
func validEDID(data []byte) bool {
	header := []byte{0x00, 0xff, 0xff, 0xff, 0xff, 0xff, 0xff, 0x00}
	if len(data) < 128 || len(data)%128 != 0 || !bytes.Equal(data[:8], header) ||
		int(data[126])+1 != len(data)/128 {
		return false
	}
	for i := 0; i < len(data); i += 128 {
		var sum byte
		for _, value := range data[i : i+128] {
			sum += value
		}
		if sum != 0 {
			return false
		}
	}
	return true
}
