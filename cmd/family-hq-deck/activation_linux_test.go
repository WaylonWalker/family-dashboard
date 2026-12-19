package main

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"crypto/ed25519"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"os"
	"path/filepath"
	"runtime"
	"testing"
)

type archiveEntry struct {
	name string
	kind byte
	data []byte
}

func releaseArchive(t *testing.T, entries ...archiveEntry) []byte {
	t.Helper()
	var buf bytes.Buffer
	gz := gzip.NewWriter(&buf)
	tw := tar.NewWriter(gz)
	for _, entry := range entries {
		header := &tar.Header{
			Name: entry.name, Typeflag: entry.kind, Size: int64(len(entry.data)), Mode: 0700,
		}
		if entry.kind == tar.TypeSymlink {
			header.Linkname = "../escape"
		}
		if err := tw.WriteHeader(header); err != nil {
			t.Fatal(err)
		}
		if _, err := tw.Write(entry.data); err != nil {
			t.Fatal(err)
		}
	}
	if err := tw.Close(); err != nil {
		t.Fatal(err)
	}
	if err := gz.Close(); err != nil {
		t.Fatal(err)
	}
	return buf.Bytes()
}

func stagedFixture(t *testing.T, private ed25519.PrivateKey, version string, bundle []byte) string {
	t.Helper()
	dir := t.TempDir()
	sum := sha256.Sum256(bundle)
	manifest, err := json.Marshal(releaseManifest{
		Schema: 1, Version: version, Platform: runtime.GOOS + "-" + runtime.GOARCH,
		URL: "https://example.invalid/bundle", SHA256: hex.EncodeToString(sum[:]), SizeBytes: int64(len(bundle)),
	})
	if err != nil {
		t.Fatal(err)
	}
	signature := ed25519.Sign(private, manifest)
	for name, data := range map[string][]byte{
		"manifest.json": manifest, "manifest.sig": []byte(base64.StdEncoding.EncodeToString(signature)), "release.tar.gz": bundle,
	} {
		if err := os.WriteFile(filepath.Join(dir, name), data, 0600); err != nil {
			t.Fatal(err)
		}
	}
	return dir
}

func TestActivationRollbackReplayAndLock(t *testing.T) {
	key, private, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	root := t.TempDir()
	v1 := stagedFixture(t, private, "0.1.0", releaseArchive(t, archiveEntry{clientName, tar.TypeReg, []byte("first")}))
	v2 := stagedFixture(t, private, "v0.1.1", releaseArchive(t, archiveEntry{clientName, tar.TypeReg, []byte("second")}))
	first, err := activateRelease(root, v1, key)
	if err != nil {
		t.Fatal(err)
	}
	// The launcher's shared lock must block activation and rollback.
	lock, err := acquireReleaseLock(root, false)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := activateRelease(root, v2, key); err == nil {
		t.Fatal("update interrupted a locked session")
	}
	if _, err := rollbackRelease(root); err == nil {
		t.Fatal("rollback interrupted a locked session")
	}
	if err := lock.Close(); err != nil {
		t.Fatal(err)
	}
	second, err := activateRelease(root, v2, key)
	if err != nil {
		t.Fatal(err)
	}
	state, err := readInstallState(root)
	if err != nil || state.Highest != "0.1.1" || state.Previous == "" || first == second {
		t.Fatalf("bad install state: %+v %v", state, err)
	}
	if data, err := os.ReadFile(second); err != nil || string(data) != "second" {
		t.Fatalf("bad active release: %q %v", data, err)
	}
	rolledBack, err := rollbackRelease(root)
	if err != nil || rolledBack != first {
		t.Fatalf("rollback did not restore previous release: %q %v", rolledBack, err)
	}
	if _, err := activateRelease(root, v1, key); err == nil {
		t.Fatal("accepted old release after rollback")
	}
	if _, err := activateRelease(root, v2, key); err == nil {
		t.Fatal("replayed highest installed release")
	}
	state, err = readInstallState(root)
	if err != nil || state.Highest != "0.1.1" || state.Current == "" {
		t.Fatalf("rollback lost high-water mark: %+v %v", state, err)
	}
	restore, err := rollbackRelease(root)
	if err != nil || restore != second {
		t.Fatalf("could not explicitly restore previous release: %q %v", restore, err)
	}
}

func TestActivationRejectsUnsafeAndTamperedArchives(t *testing.T) {
	key, private, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	root := t.TempDir()
	v1 := stagedFixture(t, private, "1.0.0", releaseArchive(t, archiveEntry{clientName, tar.TypeReg, []byte("first")}))
	_, err = activateRelease(root, v1, key)
	if err != nil {
		t.Fatal(err)
	}
	old, err := os.ReadFile(filepath.Join(root, "state.json"))
	if err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		name   string
		bundle []byte
		mutate string
	}{
		{name: "path traversal", bundle: releaseArchive(t, archiveEntry{"../escape", tar.TypeReg, []byte("bad")})},
		{name: "extra entry", bundle: releaseArchive(t, archiveEntry{clientName, tar.TypeReg, []byte("app")}, archiveEntry{"extra", tar.TypeReg, []byte("bad")})},
		{name: "symlink", bundle: releaseArchive(t, archiveEntry{clientName, tar.TypeSymlink, nil})},
		{name: "tampered archive", bundle: releaseArchive(t, archiveEntry{clientName, tar.TypeReg, []byte("app")}), mutate: "release.tar.gz"},
		{name: "tampered manifest", bundle: releaseArchive(t, archiveEntry{clientName, tar.TypeReg, []byte("app")}), mutate: "manifest.json"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			staged := stagedFixture(t, private, "1.1.0", tc.bundle)
			if tc.mutate != "" {
				if err := os.WriteFile(filepath.Join(staged, tc.mutate), []byte("tampered"), 0600); err != nil {
					t.Fatal(err)
				}
			}
			if _, err := activateRelease(root, staged, key); err == nil {
				t.Fatal("unsafe package was activated")
			}
			got, err := os.ReadFile(filepath.Join(root, "state.json"))
			if err != nil || !bytes.Equal(got, old) {
				t.Fatalf("failed activation modified working state: %s %v", got, err)
			}
			entries, err := os.ReadDir(filepath.Join(root, "releases"))
			if err != nil || len(entries) != 1 {
				t.Fatalf("failed activation left published releases: %+v %v", entries, err)
			}
		})
	}
}

func TestStableVersionComparison(t *testing.T) {
	a, err := parseStableVersion("0.10.0")
	if err != nil {
		t.Fatal(err)
	}
	b, err := parseStableVersion("v0.9.99")
	if err != nil || !a.newerThan(b) || b.newerThan(a) {
		t.Fatal("semantic version ordering failed")
	}
	for _, input := range []string{"01.2.3", "1.2", "0.0.1-beta", "../1.2.3", "18446744073709551616.0.0"} {
		if _, err := parseStableVersion(input); err == nil {
			t.Fatalf("accepted unsupported release version %q", input)
		}
	}
}
