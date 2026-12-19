package main

import (
	"bytes"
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
	"sync/atomic"
	"testing"
)

func TestStageRelease(t *testing.T) {
	for _, tc := range []struct {
		name         string
		badSignature bool
		badArtifact  bool
	}{
		{name: "valid"},
		{name: "invalid signature", badSignature: true},
		{name: "corrupt artifact", badArtifact: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			key, private, err := ed25519.GenerateKey(rand.Reader)
			if err != nil {
				t.Fatal(err)
			}
			payload := []byte("test archive")
			sum := sha256.Sum256(payload)
			var downloads atomic.Int32
			server := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				manifest, err := json.Marshal(releaseManifest{
					Schema: 1, Version: "0.1.0", Platform: runtime.GOOS + "-" + runtime.GOARCH,
					URL: "https://" + r.Host + "/bundle", SHA256: hex.EncodeToString(sum[:]), SizeBytes: int64(len(payload)),
				})
				if err != nil {
					http.Error(w, err.Error(), http.StatusInternalServerError)
					return
				}
				switch r.URL.Path {
				case "/manifest.json":
					w.Write(manifest)
				case "/manifest.sig":
					sig := ed25519.Sign(private, manifest)
					if tc.badSignature {
						sig[0] ^= 1
					}
					w.Write([]byte(base64.StdEncoding.EncodeToString(sig)))
				case "/bundle":
					downloads.Add(1)
					if tc.badArtifact {
						w.Write([]byte("tampered"))
					} else {
						w.Write(payload)
					}
				default:
					http.NotFound(w, r)
				}
			}))
			defer server.Close()
			dir := t.TempDir()
			path, err := stageRelease(context.Background(), server.Client(), server.URL+"/manifest.json", server.URL+"/manifest.sig", key, dir)
			if tc.badSignature || tc.badArtifact {
				if err == nil || path != "" {
					t.Fatal("invalid release was accepted")
				}
				if tc.badSignature && downloads.Load() != 0 {
					t.Fatal("downloaded artifact before authenticating manifest")
				}
				entries, err := os.ReadDir(dir)
				if err != nil {
					t.Fatal(err)
				}
				if len(entries) != 0 {
					t.Fatalf("failed update left staged files: %+v", entries)
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			got, err := os.ReadFile(path)
			if err != nil || !bytes.Equal(got, payload) {
				t.Fatalf("unexpected staged artifact %q: %v", got, err)
			}
			verified, err := stagedManifest(filepath.Dir(path), key)
			if err != nil || verified.Version != "0.1.0" || verified.SHA256 != hex.EncodeToString(sum[:]) {
				t.Fatalf("staged release did not retain authenticated metadata: %+v %v", verified, err)
			}
		})
	}
}

func TestManifestRejectsUnsafeFields(t *testing.T) {
	key, private, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	base := releaseManifest{
		Schema: 1, Version: "v1.2.3", Platform: runtime.GOOS + "-" + runtime.GOARCH,
		URL: "https://example.invalid/bundle.tar.gz", SHA256: hex.EncodeToString(make([]byte, 32)), SizeBytes: 123,
	}
	for _, change := range []func(*releaseManifest){
		func(m *releaseManifest) { m.Version = "../escape" },
		func(m *releaseManifest) { m.Platform = "unsupported" },
		func(m *releaseManifest) { m.URL = "http://example.invalid/bundle" },
		func(m *releaseManifest) { m.SHA256 = "bad" },
		func(m *releaseManifest) { m.SizeBytes = maxArtifactBytes + 1 },
	} {
		test := base
		change(&test)
		data, err := json.Marshal(test)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := verifyManifest(data, ed25519.Sign(private, data), key); err == nil {
			t.Fatalf("accepted unsafe manifest: %+v", test)
		}
	}
}
