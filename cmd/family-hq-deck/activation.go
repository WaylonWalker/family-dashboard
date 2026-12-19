package main

import (
	"archive/tar"
	"compress/gzip"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strconv"
)

const clientName = "family-hq-deck.AppImage"

var stableVersionPattern = regexp.MustCompile(`^v?(0|[1-9][0-9]*)\.(0|[1-9][0-9]*)\.(0|[1-9][0-9]*)$`)
var releaseIDPattern = regexp.MustCompile(`^[0-9]+\.[0-9]+\.[0-9]+-[a-f0-9]{64}$`)

type stableVersion [3]uint64

func parseStableVersion(raw string) (stableVersion, error) {
	var version stableVersion
	parts := stableVersionPattern.FindStringSubmatch(raw)
	if len(parts) != 4 {
		return version, fmt.Errorf("activation requires a stable major.minor.patch version: %q", raw)
	}
	for i := range version {
		n, err := strconv.ParseUint(parts[i+1], 10, 64)
		if err != nil {
			return version, err
		}
		version[i] = n
	}
	return version, nil
}

func (v stableVersion) String() string {
	return fmt.Sprintf("%d.%d.%d", v[0], v[1], v[2])
}

func (v stableVersion) newerThan(other stableVersion) bool {
	for i := range v {
		if v[i] != other[i] {
			return v[i] > other[i]
		}
	}
	return false
}

type installState struct {
	Current  string `json:"current"`
	Previous string `json:"previous,omitempty"`
	Highest  string `json:"highest_version"`
}

func readInstallState(root string) (installState, error) {
	var state installState
	data, err := os.ReadFile(filepath.Join(root, "state.json"))
	if errors.Is(err, os.ErrNotExist) {
		return state, nil
	}
	if err != nil {
		return state, err
	}
	if err := json.Unmarshal(data, &state); err != nil {
		return state, fmt.Errorf("read install state: %w", err)
	}
	if !releaseIDPattern.MatchString(state.Current) ||
		(state.Previous != "" && !releaseIDPattern.MatchString(state.Previous)) ||
		state.Previous == state.Current {
		return state, errors.New("invalid current or previous release ID")
	}
	if _, err := parseStableVersion(state.Highest); err != nil {
		return state, errors.New("invalid highest installed version")
	}
	return state, nil
}

// A single atomic state file switches current and previous together. Release
// directories are immutable once published, so a failed update never damages
// the active release or persistent app settings.
func writeInstallState(root string, state installState) error {
	data, err := json.MarshalIndent(state, "", "  ")
	if err != nil {
		return err
	}
	tmp, err := os.CreateTemp(root, ".state-*")
	if err != nil {
		return err
	}
	defer os.Remove(tmp.Name())
	defer tmp.Close()
	if _, err := tmp.Write(append(data, '\n')); err != nil {
		return err
	}
	if err := tmp.Sync(); err != nil {
		return err
	}
	if err := tmp.Close(); err != nil {
		return err
	}
	return os.Rename(tmp.Name(), filepath.Join(root, "state.json"))
}

func readBoundedFile(path string, limit int64) ([]byte, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	data, err := io.ReadAll(io.LimitReader(f, limit+1))
	if err != nil {
		return nil, err
	}
	if int64(len(data)) > limit {
		return nil, errors.New("staged metadata exceeds size limit")
	}
	return data, nil
}

func stagedManifest(staged string, key []byte) (releaseManifest, error) {
	var empty releaseManifest
	data, err := readBoundedFile(filepath.Join(staged, "manifest.json"), maxManifestBytes)
	if err != nil {
		return empty, err
	}
	sigText, err := readBoundedFile(filepath.Join(staged, "manifest.sig"), 1024)
	if err != nil {
		return empty, err
	}
	signature, err := decodeBase64(sigText)
	if err != nil {
		return empty, err
	}
	return verifyManifest(data, signature, key)
}

func verifiedArchive(staged string, manifest releaseManifest) (*os.File, error) {
	f, err := os.Open(filepath.Join(staged, "release.tar.gz"))
	if err != nil {
		return nil, err
	}
	hash := sha256.New()
	n, err := io.Copy(hash, io.LimitReader(f, manifest.SizeBytes+1))
	if err != nil || n != manifest.SizeBytes || hex.EncodeToString(hash.Sum(nil)) != manifest.SHA256 {
		f.Close()
		return nil, errors.New("staged archive failed size or SHA-256 verification")
	}
	if _, err := f.Seek(0, io.SeekStart); err != nil {
		f.Close()
		return nil, err
	}
	return f, nil
}

// Version one packages exactly one AppImage at the archive root. Reject links,
// nested paths, and every other entry rather than trying to sanitize a general
// archive. Ignore archive permission bits and set our own private executable mode.
func extractClient(archive io.Reader, destination string) error {
	gz, err := gzip.NewReader(archive)
	if err != nil {
		return err
	}
	defer gz.Close()
	tr := tar.NewReader(gz)
	header, err := tr.Next()
	if err != nil {
		return fmt.Errorf("read release archive: %w", err)
	}
	if header.Name != clientName || (header.Typeflag != tar.TypeReg && header.Typeflag != tar.TypeRegA) ||
		header.Size <= 0 || header.Size > maxArtifactBytes {
		return errors.New("release must contain exactly one regular family-hq-deck.AppImage at its root")
	}
	f, err := os.OpenFile(filepath.Join(destination, clientName), os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0700)
	if err != nil {
		return err
	}
	defer f.Close()
	if _, err := io.CopyN(f, tr, header.Size); err != nil {
		return err
	}
	if _, err := tr.Next(); err != io.EOF {
		return errors.New("release archive contains extra or malformed entries")
	}
	// Drain only a bounded remainder to validate gzip's checksum and reject
	// compressed data that tries to hide an unbounded payload after the tar.
	n, err := io.Copy(io.Discard, io.LimitReader(gz, 64<<10))
	if err != nil || n >= 64<<10 {
		return errors.New("release archive has an invalid gzip trailer or excessive padding")
	}
	if err := f.Sync(); err != nil {
		return err
	}
	return f.Close()
}

func clientPath(root, id string) (string, error) {
	if !releaseIDPattern.MatchString(id) {
		return "", errors.New("no valid installed release")
	}
	path := filepath.Join(root, "releases", id, clientName)
	info, err := os.Lstat(path)
	if err != nil {
		return "", err
	}
	if !info.Mode().IsRegular() || info.Mode().Perm()&0100 == 0 {
		return "", errors.New("installed client is not a regular executable")
	}
	return path, nil
}

func sameFileBytes(a, b string) (bool, error) {
	hashFile := func(path string) (string, error) {
		f, err := os.Open(path)
		if err != nil {
			return "", err
		}
		defer f.Close()
		hash := sha256.New()
		n, err := io.Copy(hash, io.LimitReader(f, maxArtifactBytes+1))
		if err != nil || n > maxArtifactBytes {
			return "", errors.New("cannot verify existing release")
		}
		return hex.EncodeToString(hash.Sum(nil)), nil
	}
	aHash, err := hashFile(a)
	if err != nil {
		return false, err
	}
	bHash, err := hashFile(b)
	return aHash == bHash, err
}

// activateRelease is called only while no companion-launched app holds the
// shared lock. It authenticates the package again before extraction and retains
// the highest accepted stable version across explicit rollbacks.
func activateRelease(root, staged string, key []byte) (string, error) {
	lock, err := acquireReleaseLock(root, true)
	if err != nil {
		return "", err
	}
	defer lock.Close()
	manifest, err := stagedManifest(staged, key)
	if err != nil {
		return "", err
	}
	version, err := parseStableVersion(manifest.Version)
	if err != nil {
		return "", err
	}
	state, err := readInstallState(root)
	if err != nil {
		return "", err
	}
	id := version.String() + "-" + manifest.SHA256
	if state.Highest != "" {
		highest, err := parseStableVersion(state.Highest)
		if err != nil {
			return "", err
		}
		if !version.newerThan(highest) {
			return "", errors.New("release is not newer than the highest installed version; use explicit rollback for an installed release")
		}
	}
	archive, err := verifiedArchive(staged, manifest)
	if err != nil {
		return "", err
	}
	defer archive.Close()
	releases := filepath.Join(root, "releases")
	if err := os.MkdirAll(releases, 0700); err != nil {
		return "", err
	}
	tmp, err := os.MkdirTemp(releases, ".install-*")
	if err != nil {
		return "", err
	}
	defer os.RemoveAll(tmp)
	// Rehash the bytes consumed during extraction as well as before it. An
	// altered staged file must never become active, even if it changed after
	// the initial verification.
	limited := &io.LimitedReader{R: archive, N: manifest.SizeBytes + 1}
	hash := sha256.New()
	stream := io.TeeReader(limited, hash)
	if err := extractClient(stream, tmp); err != nil {
		return "", err
	}
	if _, err := io.Copy(io.Discard, stream); err != nil ||
		manifest.SizeBytes+1-limited.N != manifest.SizeBytes ||
		hex.EncodeToString(hash.Sum(nil)) != manifest.SHA256 {
		return "", errors.New("archive changed during extraction")
	}
	dest := filepath.Join(releases, id)
	if err := os.Rename(tmp, dest); err != nil {
		// Recover a previously published directory if the state switch was
		// interrupted. Never overwrite a different or corrupt existing release.
		existing, existingErr := clientPath(root, id)
		if existingErr != nil {
			return "", err
		}
		same, sameErr := sameFileBytes(filepath.Join(tmp, clientName), existing)
		if sameErr != nil || !same {
			return "", errors.New("existing release does not match verified archive")
		}
	}
	path, err := clientPath(root, id)
	if err != nil {
		return "", err
	}
	if err := writeInstallState(root, installState{Current: id, Previous: state.Current, Highest: version.String()}); err != nil {
		return "", err
	}
	return path, nil
}

func rollbackRelease(root string) (string, error) {
	lock, err := acquireReleaseLock(root, true)
	if err != nil {
		return "", err
	}
	defer lock.Close()
	state, err := readInstallState(root)
	if err != nil {
		return "", err
	}
	if state.Previous == "" {
		return "", errors.New("no previous release to switch to")
	}
	path, err := clientPath(root, state.Previous)
	if err != nil {
		return "", err
	}
	state.Current, state.Previous = state.Previous, state.Current
	if err := writeInstallState(root, state); err != nil {
		return "", err
	}
	return path, nil
}

func launchInstalled(root string, args []string) error {
	lock, err := acquireReleaseLock(root, false)
	if err != nil {
		return err
	}
	defer lock.Close()
	state, err := readInstallState(root)
	if err != nil {
		return err
	}
	path, err := clientPath(root, state.Current)
	if err != nil {
		return err
	}
	cmd := exec.Command(path, args...)
	cmd.Stdin, cmd.Stdout, cmd.Stderr = os.Stdin, os.Stdout, os.Stderr
	return cmd.Run()
}
