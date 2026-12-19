package main

import (
	"crypto/ed25519"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"os"
	"path/filepath"
	"testing"
)

func TestSignRelease(t *testing.T) {
	dir := t.TempDir()
	private := filepath.Join(dir, "release.private")
	public := filepath.Join(dir, "release.pub")
	if err := run([]string{"keygen", "--private-file", private, "--public-file", public}); err != nil {
		t.Fatal(err)
	}
	info, err := os.Stat(private)
	if err != nil || info.Mode().Perm()&0077 != 0 {
		t.Fatal("private key is not private")
	}
	bundle := []byte("example archive")
	archive := filepath.Join(dir, "release.tar.gz")
	if err := os.WriteFile(archive, bundle, 0600); err != nil {
		t.Fatal(err)
	}
	out := filepath.Join(dir, "out")
	args := []string{"sign", "--private-file", private, "--public-file", public, "--archive", archive, "--version", "0.1.0",
		"--url", "https://example.invalid/release.tar.gz", "--out-dir", out}
	if err := run(args); err != nil {
		t.Fatal(err)
	}
	data, err := os.ReadFile(filepath.Join(out, "latest.json"))
	if err != nil {
		t.Fatal(err)
	}
	signature, err := readKey(filepath.Join(out, "latest.json.sig"), ed25519.SignatureSize)
	if err != nil {
		t.Fatal(err)
	}
	key, err := readKey(public, ed25519.PublicKeySize)
	if err != nil || !ed25519.Verify(ed25519.PublicKey(key), data, signature) {
		t.Fatal("signature did not verify")
	}
	var m manifest
	sum := sha256.Sum256(bundle)
	if err := json.Unmarshal(data, &m); err != nil || m.Platform != "linux-amd64" ||
		m.Version != "0.1.0" || m.SizeBytes != int64(len(bundle)) || m.SHA256 != hex.EncodeToString(sum[:]) {
		t.Fatalf("incorrect manifest: %+v %v", m, err)
	}
	if err := run(args); err == nil {
		t.Fatal("sign overwrote an existing manifest")
	}
	if _, err := releaseManifest(archive, "0.1.0", "http://example.invalid/file"); err == nil {
		t.Fatal("signer accepted insecure URL")
	}
}
