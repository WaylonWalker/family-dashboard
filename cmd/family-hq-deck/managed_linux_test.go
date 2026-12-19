package main

import (
	"archive/tar"
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync/atomic"
	"testing"
	"testing/fstest"
)

func fixturePayload(t *testing.T, private ed25519.PrivateKey, version string, bundle []byte) fstest.MapFS {
	t.Helper()
	dir := stagedFixture(t, private, version, bundle)
	result := fstest.MapFS{}
	for _, name := range []string{"manifest.json", "manifest.sig", "release.tar.gz"} {
		data, err := os.ReadFile(filepath.Join(dir, name))
		if err != nil {
			t.Fatal(err)
		}
		result[name] = &fstest.MapFile{Data: data}
	}
	return result
}

func TestOfflineBootstrapAndDesktopEntry(t *testing.T) {
	key, private, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	config := managedConfig{
		PublicKey: base64.StdEncoding.EncodeToString(key), ManifestURL: "https://example.invalid/latest.json",
		SignatureURL: "https://example.invalid/latest.json.sig",
	}
	payload := fixturePayload(t, private, "0.1.0", releaseArchive(t, archiveEntry{clientName, tar.TypeReg, []byte("first app")}))
	payload["companion"] = &fstest.MapFile{Data: []byte("small standalone launcher")}
	root := filepath.Join(t.TempDir(), "Family HQ 100%")
	desktopDir := t.TempDir()
	bootstrap := filepath.Join(t.TempDir(), "installer")
	if err := os.WriteFile(bootstrap, []byte("fake bootstrap executable"), 0700); err != nil {
		t.Fatal(err)
	}
	// nil HTTP client: a bundled install must never contact the network.
	if err := installManaged(context.Background(), nil, root, desktopDir, bootstrap, config, payload); err != nil {
		t.Fatal(err)
	}
	installed, err := readInstallState(root)
	if err != nil || installed.Highest != "0.1.0" {
		t.Fatalf("bad state: %+v %v", installed, err)
	}
	executable, err := clientPath(root, installed.Current)
	if err != nil {
		t.Fatal(err)
	}
	if data, err := os.ReadFile(executable); err != nil || string(data) != "first app" {
		t.Fatalf("wrong embedded app: %q %v", data, err)
	}
	launcher := filepath.Join(root, "bin", "family-hq-deck")
	if data, err := os.ReadFile(launcher); err != nil || string(data) != "small standalone launcher" {
		t.Fatalf("wrong installed companion: %q %v", data, err)
	}
	entry, err := os.ReadFile(filepath.Join(desktopDir, "com.waylonwalker.familyhqdeck.desktop"))
	if err != nil || !strings.Contains(string(entry), "launch-managed --dir") ||
		!strings.Contains(string(entry), "Family HQ 100%%") || strings.Contains(strings.ToLower(string(entry)), "steam://") {
		t.Fatalf("bad desktop entry: %s %v", entry, err)
	}
	userSettings := filepath.Join(root, "user-settings.json")
	if err := os.WriteFile(userSettings, []byte("preserve"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := installManaged(context.Background(), nil, root, desktopDir, bootstrap, config, payload); err != nil {
		t.Fatalf("reinstall: %v", err)
	}
	if data, err := os.ReadFile(userSettings); err != nil || string(data) != "preserve" {
		t.Fatal("reinstall changed user data")
	}
	newConfig := config
	newConfig.ManifestURL = "https://other.invalid/latest.json"
	if err := installManaged(context.Background(), nil, root, desktopDir, bootstrap, newConfig, payload); err == nil {
		t.Fatal("reinstall silently changed release identity")
	}
}

func TestBundledTamperFailsClosed(t *testing.T) {
	key, private, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	config := managedConfig{
		PublicKey: base64.StdEncoding.EncodeToString(key), ManifestURL: "https://example.invalid/latest.json",
		SignatureURL: "https://example.invalid/latest.json.sig",
	}
	payload := fixturePayload(t, private, "0.1.0", releaseArchive(t, archiveEntry{clientName, tar.TypeReg, []byte("first app")}))
	payload["release.tar.gz"].Data = []byte("tampered")
	root := t.TempDir()
	if _, err := stageBundledRelease(root, config, payload); err == nil {
		t.Fatal("tampered payload was accepted")
	}
	state, err := readInstallState(root)
	if err != nil || state.Current != "" {
		t.Fatal("tampered bootstrap installed a release")
	}
}

func TestManagedUpdateChecksBeforeDownloadingAndDefersActivation(t *testing.T) {
	key, private, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	bundle1 := releaseArchive(t, archiveEntry{clientName, tar.TypeReg, []byte("first")})
	bundle2 := releaseArchive(t, archiveEntry{clientName, tar.TypeReg, []byte("second")})
	var newer atomic.Bool
	var downloads atomic.Int32
	server := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		version, data := "0.1.0", bundle1
		if newer.Load() {
			version, data = "0.2.0", bundle2
		}
		sum := sha256.Sum256(data)
		manifest, err := json.Marshal(releaseManifest{
			Schema: 1, Version: version, Platform: runtime.GOOS + "-" + runtime.GOARCH,
			URL: "https://" + r.Host + "/bundle", SHA256: hex.EncodeToString(sum[:]), SizeBytes: int64(len(data)),
		})
		if err != nil {
			http.Error(w, err.Error(), http.StatusInternalServerError)
			return
		}
		switch r.URL.Path {
		case "/latest.json":
			w.Write(manifest)
		case "/latest.json.sig":
			w.Write([]byte(base64.StdEncoding.EncodeToString(ed25519.Sign(private, manifest))))
		case "/bundle":
			downloads.Add(1)
			w.Write(data)
		default:
			http.NotFound(w, r)
		}
	}))
	defer server.Close()
	config := managedConfig{
		PublicKey: base64.StdEncoding.EncodeToString(key), ManifestURL: server.URL + "/latest.json",
		SignatureURL: server.URL + "/latest.json.sig",
	}
	root := t.TempDir()
	if err := pinManagedConfig(root, config); err != nil {
		t.Fatal(err)
	}
	if _, err := stageBundledRelease(root, config, fixturePayload(t, private, "0.1.0", bundle1)); err != nil {
		t.Fatal(err)
	}
	if _, err := applyStagedRelease(root, config); err != nil {
		t.Fatal(err)
	}
	if path, err := stageNewerRelease(context.Background(), server.Client(), root, config); err != nil || path != "" || downloads.Load() != 0 {
		t.Fatalf("current release was downloaded again: %q %v %d", path, err, downloads.Load())
	}
	newer.Store(true)
	lock, err := acquireReleaseLock(root, false)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := stageNewerRelease(context.Background(), server.Client(), root, config); err != nil {
		lock.Close()
		t.Fatal(err)
	}
	if downloads.Load() != 1 {
		lock.Close()
		t.Fatal("newer release was not downloaded")
	}
	if _, err := applyStagedRelease(root, config); err == nil {
		lock.Close()
		t.Fatal("applied release while the client was active")
	}
	lock.Close()
	if path, err := applyStagedRelease(root, config); err != nil || path == "" {
		t.Fatalf("could not activate staged update: %q %v", path, err)
	}
	state, err := readInstallState(root)
	if err != nil || state.Highest != "0.2.0" || state.Previous == "" {
		t.Fatalf("unexpected updated state: %+v %v", state, err)
	}
}
