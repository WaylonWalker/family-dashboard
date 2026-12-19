package main

import (
	"embed"
	"errors"
	"io"
	"io/fs"
	"path/filepath"
)

//go:embed bootstrap-payload/*
var bootstrapPayload embed.FS

func bootstrapPayloadFS() fs.FS {
	sub, err := fs.Sub(bootstrapPayload, "bootstrap-payload")
	if err != nil {
		return nil
	}
	return sub
}

func readBundleFile(payload fs.FS, name string, limit int64) ([]byte, error) {
	f, err := payload.Open(name)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	data, err := io.ReadAll(io.LimitReader(f, limit+1))
	if err != nil {
		return nil, err
	}
	if int64(len(data)) > limit {
		return nil, errors.New("embedded release metadata exceeds size limit")
	}
	return data, nil
}

// A missing manifest means this is an ordinary developer build. A present
// manifest must be valid; never fall back to network after a corrupt bundle.
func stageBundledRelease(root string, config managedConfig, payload fs.FS) (bool, error) {
	if payload == nil {
		return false, nil
	}
	if _, err := fs.Stat(payload, "manifest.json"); err != nil {
		if errors.Is(err, fs.ErrNotExist) {
			return false, nil
		}
		return false, err
	}
	key, err := config.key()
	if err != nil {
		return true, err
	}
	data, err := readBundleFile(payload, "manifest.json", maxManifestBytes)
	if err != nil {
		return true, err
	}
	signature, err := readBundleFile(payload, "manifest.sig", 1024)
	if err != nil {
		return true, err
	}
	release, err := validateReleaseMetadata(data, signature, key)
	if err != nil {
		return true, err
	}
	version, err := parseStableVersion(release.manifest.Version)
	if err != nil {
		return true, err
	}
	state, err := readInstallState(root)
	if err != nil {
		return true, err
	}
	if state.Highest != "" {
		highest, err := parseStableVersion(state.Highest)
		if err != nil {
			return true, err
		}
		if !version.newerThan(highest) {
			return true, nil
		}
	}
	_, err = stageArtifact(release, key, filepath.Join(root, "staged"), func() (io.ReadCloser, error) {
		return payload.Open("release.tar.gz")
	})
	return true, err
}
