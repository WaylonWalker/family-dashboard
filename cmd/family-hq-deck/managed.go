package main

import (
	"context"
	"crypto/ed25519"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"net/http"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"
)

// The release builder supplies these values when compiling the downloadable
// bootstrap. Nothing in the updater trusts a key supplied by a network response.
var bootstrapPublicKey, bootstrapManifestURL, bootstrapSignatureURL string

type managedConfig struct {
	PublicKey    string `json:"public_key"`
	ManifestURL  string `json:"manifest_url"`
	SignatureURL string `json:"signature_url"`
}

func (c managedConfig) key() ([]byte, error) {
	key, err := decodeBase64([]byte(c.PublicKey))
	if err != nil || len(key) != ed25519.PublicKeySize {
		return nil, errors.New("invalid trusted Ed25519 public key")
	}
	if err := requireHTTPS(c.ManifestURL); err != nil {
		return nil, err
	}
	if err := requireHTTPS(c.SignatureURL); err != nil {
		return nil, err
	}
	return key, nil
}

func readManagedConfig(root string) (managedConfig, error) {
	var config managedConfig
	data, err := readBoundedFile(filepath.Join(root, "update.json"), maxManifestBytes)
	if err != nil {
		return config, err
	}
	if err := json.Unmarshal(data, &config); err != nil {
		return config, err
	}
	if _, err := config.key(); err != nil {
		return config, err
	}
	return config, nil
}

func atomicWrite(path string, mode os.FileMode, write func(io.Writer) error) error {
	if err := os.MkdirAll(filepath.Dir(path), 0700); err != nil {
		return err
	}
	tmp, err := os.CreateTemp(filepath.Dir(path), ".write-*")
	if err != nil {
		return err
	}
	defer os.Remove(tmp.Name())
	defer tmp.Close()
	if err := write(tmp); err != nil {
		return err
	}
	if err := tmp.Chmod(mode); err != nil {
		return err
	}
	if err := tmp.Sync(); err != nil {
		return err
	}
	if err := tmp.Close(); err != nil {
		return err
	}
	return os.Rename(tmp.Name(), path)
}

// A reinstall cannot silently switch to a new signing identity or release URL.
func pinManagedConfig(root string, config managedConfig) error {
	key, err := config.key()
	if err != nil {
		return err
	}
	config.PublicKey = base64.StdEncoding.EncodeToString(key)
	lock, err := acquireReleaseLock(root, true)
	if err != nil {
		return err
	}
	defer lock.Close()
	existing, err := readManagedConfig(root)
	if err == nil {
		if existing != config {
			return errors.New("existing update configuration differs; explicit migration is required")
		}
		return nil
	}
	if !errors.Is(err, os.ErrNotExist) {
		return err
	}
	state, err := readInstallState(root)
	if err != nil {
		return err
	}
	if state.Current != "" {
		return errors.New("existing unmanaged install; use a separate installation root or explicitly migrate")
	}
	return atomicWrite(filepath.Join(root, "update.json"), 0600, func(w io.Writer) error {
		return json.NewEncoder(w).Encode(config)
	})
}

// Check just the small signed metadata first. No large artifact is downloaded
// for an already accepted version, including when explicitly rolled back.
func stageNewerRelease(ctx context.Context, client *http.Client, root string, config managedConfig) (string, error) {
	key, err := config.key()
	if err != nil {
		return "", err
	}
	state, err := readInstallState(root)
	if err != nil {
		return "", err
	}
	release, err := fetchVerifiedRelease(ctx, client, config.ManifestURL, config.SignatureURL, key)
	if err != nil {
		return "", err
	}
	version, err := parseStableVersion(release.manifest.Version)
	if err != nil {
		return "", err
	}
	if state.Highest != "" {
		highest, err := parseStableVersion(state.Highest)
		if err != nil {
			return "", err
		}
		if !version.newerThan(highest) {
			return "", nil
		}
	}
	return stageVerifiedRelease(ctx, client, release, key, filepath.Join(root, "staged"))
}

// Apply the newest authenticated staged version. A failed activation leaves
// the installed state untouched; the launcher can still open the current app.
func applyStagedRelease(root string, config managedConfig) (string, error) {
	key, err := config.key()
	if err != nil {
		return "", err
	}
	state, err := readInstallState(root)
	if err != nil {
		return "", err
	}
	var highest stableVersion
	if state.Highest != "" {
		highest, err = parseStableVersion(state.Highest)
		if err != nil {
			return "", err
		}
	}
	dir := filepath.Join(root, "staged")
	entries, err := os.ReadDir(dir)
	if errors.Is(err, os.ErrNotExist) {
		return "", nil
	}
	if err != nil {
		return "", err
	}
	type candidate struct {
		path    string
		version stableVersion
		hash    string
	}
	var candidates []candidate
	for _, entry := range entries {
		if !entry.IsDir() || strings.HasPrefix(entry.Name(), ".") {
			continue
		}
		path := filepath.Join(dir, entry.Name())
		manifest, err := stagedManifest(path, key)
		if err != nil {
			continue
		}
		version, err := parseStableVersion(manifest.Version)
		if err != nil || (state.Highest != "" && !version.newerThan(highest)) {
			continue
		}
		candidates = append(candidates, candidate{path, version, manifest.SHA256})
	}
	sort.Slice(candidates, func(i, j int) bool {
		return candidates[i].version.newerThan(candidates[j].version)
	})
	if len(candidates) == 0 {
		return "", nil
	}
	top := candidates[0]
	for _, c := range candidates[1:] {
		if c.version == top.version && c.hash != top.hash {
			return "", errors.New("conflicting signed artifacts for the same release version")
		}
	}
	return activateRelease(root, top.path, key)
}

func desktopExecArg(value string) (string, error) {
	if strings.ContainsAny(value, "\x00\r\n\t") {
		return "", errors.New("desktop entry path contains a control character")
	}
	// First quote for Exec's argument grammar; then escape backslashes for
	// the desktop-entry file grammar. Percent introduces field codes.
	quoted := strings.NewReplacer("\\", "\\\\", "\"", "\\\"", "$", "\\$", "`", "\\`", "%", "%%").Replace(value)
	return "\"" + strings.ReplaceAll(quoted, "\\", "\\\\") + "\"", nil
}

func writeDesktopEntry(desktopDir, root, launcher string) error {
	executable, err := desktopExecArg(launcher)
	if err != nil {
		return err
	}
	location, err := desktopExecArg(root)
	if err != nil {
		return err
	}
	contents := "[Desktop Entry]\nType=Application\nName=Family HQ Deck\nComment=Family HQ and Background TV\n" +
		"Exec=" + executable + " launch-managed --dir " + location + "\n" +
		"Icon=" + strings.ReplaceAll(filepath.Join(root, "artwork", "icon.png"), "\\", "\\\\") + "\nTerminal=false\nCategories=AudioVideo;Utility;\n"
	return atomicWrite(filepath.Join(desktopDir, "com.waylonwalker.familyhqdeck.desktop"), 0644, func(w io.Writer) error {
		_, err := io.WriteString(w, contents)
		return err
	})
}

// Install the desktop launcher and fill missing artwork for existing Steam shortcuts.
func installManaged(ctx context.Context, client *http.Client, root, desktopDir, source string, config managedConfig, payload fs.FS) error {
	root, err := filepath.Abs(root)
	if err != nil {
		return err
	}
	if err := pinManagedConfig(root, config); err != nil {
		return err
	}
	// A packaged installer carries its signed initial AppImage and is usable
	// without network access. Developer builds can instead use HTTPS.
	bundled, err := stageBundledRelease(root, config, payload)
	if err != nil {
		return err
	}
	if !bundled {
		if _, err := stageNewerRelease(ctx, client, root, config); err != nil {
			return err
		}
	}
	// Release builds contain a small independent companion so the installed
	// launcher does not keep a second copy of the entire bootstrap AppImage.
	var launcherSource io.ReadCloser
	if bundled {
		launcherSource, err = payload.Open("companion")
	} else {
		launcherSource, err = os.Open(source)
	}
	if err != nil {
		return fmt.Errorf("open standalone launcher: %w", err)
	}
	defer launcherSource.Close()
	if _, err := applyStagedRelease(root, config); err != nil {
		return err
	}
	state, err := readInstallState(root)
	if err != nil {
		return err
	}
	if _, err := clientPath(root, state.Current); err != nil {
		return fmt.Errorf("no verified client installed: %w", err)
	}
	launcher := filepath.Join(root, "bin", "family-hq-deck")
	if err := atomicWrite(launcher, 0700, func(w io.Writer) error {
		const maxLauncherBytes = 64 << 20
		n, err := io.Copy(w, io.LimitReader(launcherSource, maxLauncherBytes+1))
		if err != nil {
			return err
		}
		if n == 0 || n > maxLauncherBytes {
			return errors.New("invalid standalone launcher size")
		}
		return nil
	}); err != nil {
		return err
	}
	if err := writeDesktopArtwork(filepath.Join(root, "artwork")); err != nil {
		return err
	}
	if err := writeDesktopEntry(desktopDir, root, launcher); err != nil {
		return err
	}
	if err := reportSteamArtwork(root); err != nil {
		fmt.Fprintln(os.Stderr, "Steam artwork:", err)
	}
	return nil
}

// Startup never waits for the network. Apply an already staged package before
// starting the client; fetch the next release in the background while it runs.
// The worker is canceled when the app closes and incomplete downloads are
// removed by the staging code.
func launchManaged(root string, args []string) error {
	config, err := readManagedConfig(root)
	if err != nil {
		return err
	}
	if _, err := syncSteamArtwork(root); err != nil {
		fmt.Fprintln(os.Stderr, "Steam artwork:", err)
	}
	if _, err := applyStagedRelease(root, config); err != nil {
		fmt.Fprintln(os.Stderr, "update deferred:", err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Minute)
	done := make(chan struct{})
	go func() {
		defer close(done)
		if _, err := stageNewerRelease(ctx, releaseClient(), root, config); err != nil && ctx.Err() == nil {
			fmt.Fprintln(os.Stderr, "update check:", err)
		}
	}()
	err = launchInstalled(root, args)
	cancel()
	<-done
	return err
}
