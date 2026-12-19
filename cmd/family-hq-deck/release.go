package main

import (
	"bytes"
	"context"
	"crypto/ed25519"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"runtime"
	"strings"
	"time"
)

const (
	maxManifestBytes = 64 << 10
	maxArtifactBytes = 1 << 30
)

var versionPattern = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._+-]{0,79}$`)

type releaseManifest struct {
	Schema    int    `json:"schema"`
	Version   string `json:"version"`
	Platform  string `json:"platform"`
	URL       string `json:"url"`
	SHA256    string `json:"sha256"`
	SizeBytes int64  `json:"size_bytes"`
}

func requireHTTPS(raw string) error {
	u, err := url.Parse(raw)
	if err != nil || u.Scheme != "https" || u.Hostname() == "" || u.User != nil || u.Fragment != "" {
		return errors.New("release URLs must use HTTPS without embedded credentials or fragments")
	}
	return nil
}

func releaseClient() *http.Client {
	return &http.Client{
		Timeout: 10 * time.Minute,
		CheckRedirect: func(req *http.Request, via []*http.Request) error {
			if len(via) >= 5 {
				return errors.New("too many release redirects")
			}
			return requireHTTPS(req.URL.String())
		},
	}
}

func requestRelease(ctx context.Context, client *http.Client, rawURL string) (io.ReadCloser, error) {
	if err := requireHTTPS(rawURL); err != nil {
		return nil, err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, rawURL, nil)
	if err != nil {
		return nil, err
	}
	resp, err := client.Do(req)
	if err != nil {
		return nil, err
	}
	if resp.StatusCode != http.StatusOK {
		resp.Body.Close()
		return nil, fmt.Errorf("release download returned HTTP %d", resp.StatusCode)
	}
	return resp.Body, nil
}

func fetchReleaseText(ctx context.Context, client *http.Client, rawURL string, limit int64) ([]byte, error) {
	body, err := requestRelease(ctx, client, rawURL)
	if err != nil {
		return nil, err
	}
	defer body.Close()
	data, err := io.ReadAll(io.LimitReader(body, limit+1))
	if err != nil {
		return nil, err
	}
	if int64(len(data)) > limit {
		return nil, errors.New("release metadata exceeds size limit")
	}
	return data, nil
}

func verifyManifest(data, signature, key []byte) (releaseManifest, error) {
	var m releaseManifest
	if len(key) != ed25519.PublicKeySize || len(signature) != ed25519.SignatureSize ||
		!ed25519.Verify(ed25519.PublicKey(key), data, signature) {
		return m, errors.New("release manifest signature is invalid")
	}
	decoder := json.NewDecoder(bytes.NewReader(data))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(&m); err != nil {
		return m, fmt.Errorf("invalid release manifest: %w", err)
	}
	if err := decoder.Decode(new(any)); err != io.EOF {
		return m, errors.New("unexpected data after release manifest")
	}
	if m.Schema != 1 || !versionPattern.MatchString(m.Version) ||
		m.Platform != runtime.GOOS+"-"+runtime.GOARCH {
		return m, errors.New("unsupported release schema, version or platform")
	}
	if err := requireHTTPS(m.URL); err != nil {
		return m, err
	}
	hash, err := hex.DecodeString(m.SHA256)
	if err != nil || len(hash) != sha256.Size || m.SizeBytes <= 0 || m.SizeBytes > maxArtifactBytes {
		return m, errors.New("invalid release hash or size")
	}
	m.SHA256 = strings.ToLower(m.SHA256)
	return m, nil
}

// stageRelease authenticates the manifest before contacting the artifact URL.
// The archive stays inert: no extraction, activation or execution happens here.
// Activation independently verifies the preserved manifest, signature and archive.
type verifiedRelease struct {
	manifest  releaseManifest
	data      []byte
	signature []byte
}

func fetchVerifiedRelease(ctx context.Context, client *http.Client, manifestURL, signatureURL string, key []byte) (verifiedRelease, error) {
	var release verifiedRelease
	data, err := fetchReleaseText(ctx, client, manifestURL, maxManifestBytes)
	if err != nil {
		return release, err
	}
	sigText, err := fetchReleaseText(ctx, client, signatureURL, 1024)
	if err != nil {
		return release, err
	}
	return validateReleaseMetadata(data, sigText, key)
}

func validateReleaseMetadata(data, sigText, key []byte) (verifiedRelease, error) {
	var release verifiedRelease
	signature, err := decodeBase64(sigText)
	if err != nil {
		return release, fmt.Errorf("malformed release signature: %w", err)
	}
	manifest, err := verifyManifest(data, signature, key)
	if err != nil {
		return release, err
	}
	return verifiedRelease{manifest: manifest, data: data, signature: sigText}, nil
}

func stageRelease(ctx context.Context, client *http.Client, manifestURL, signatureURL string, key []byte, dir string) (string, error) {
	release, err := fetchVerifiedRelease(ctx, client, manifestURL, signatureURL, key)
	if err != nil {
		return "", err
	}
	return stageVerifiedRelease(ctx, client, release, key, dir)
}

func stageVerifiedRelease(ctx context.Context, client *http.Client, release verifiedRelease, key []byte, dir string) (string, error) {
	return stageArtifact(release, key, dir, func() (io.ReadCloser, error) {
		return requestRelease(ctx, client, release.manifest.URL)
	})
}

func stageArtifact(release verifiedRelease, key []byte, dir string, open func() (io.ReadCloser, error)) (string, error) {
	manifest, data, sigText := release.manifest, release.data, release.signature
	path := filepath.Join(dir, manifest.Version+"-"+manifest.SHA256)
	// Avoid re-downloading a complete, verified artifact on every launch.
	if existing, err := stagedManifest(path, key); err == nil && existing == manifest {
		if f, err := verifiedArchive(path, existing); err == nil {
			f.Close()
			return filepath.Join(path, "release.tar.gz"), nil
		}
	}
	if err := os.MkdirAll(dir, 0700); err != nil {
		return "", err
	}
	// Publish the archive and its authenticated metadata together. Activation
	// must reverify both; the staged directory's name is not a trust boundary.
	tmpDir, err := os.MkdirTemp(dir, ".download-*")
	if err != nil {
		return "", err
	}
	defer os.RemoveAll(tmpDir)
	tmp, err := os.OpenFile(filepath.Join(tmpDir, "release.tar.gz"), os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0600)
	if err != nil {
		return "", err
	}
	defer tmp.Close()
	body, err := open()
	if err != nil {
		return "", err
	}
	defer body.Close()
	hash := sha256.New()
	n, err := io.Copy(io.MultiWriter(tmp, hash), io.LimitReader(body, manifest.SizeBytes+1))
	if err != nil {
		return "", err
	}
	if n != manifest.SizeBytes || hex.EncodeToString(hash.Sum(nil)) != manifest.SHA256 {
		return "", errors.New("release artifact failed size or SHA-256 verification")
	}
	if err := tmp.Sync(); err != nil {
		return "", err
	}
	if err := tmp.Close(); err != nil {
		return "", err
	}
	if err := os.WriteFile(filepath.Join(tmpDir, "manifest.json"), data, 0600); err != nil {
		return "", err
	}
	if err := os.WriteFile(filepath.Join(tmpDir, "manifest.sig"), sigText, 0600); err != nil {
		return "", err
	}
	if err := os.Rename(tmpDir, path); err != nil {
		// Repeat staging is harmless if the earlier package still verifies.
		existing, existingErr := stagedManifest(path, key)
		if existingErr != nil || existing != manifest {
			return "", fmt.Errorf("publish staged release: %w", err)
		}
		f, verifyErr := verifiedArchive(path, existing)
		if verifyErr != nil {
			return "", fmt.Errorf("existing staged release: %w", verifyErr)
		}
		f.Close()
	}
	return filepath.Join(path, "release.tar.gz"), nil
}
