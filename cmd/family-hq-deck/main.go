// family-hq-deck is the unprivileged Linux companion for Family HQ.
package main

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"time"
)

func main() {
	args := os.Args[1:]
	if len(args) == 0 && filepath.Base(os.Args[0]) == "family-hq-deck-install" {
		args = []string{"install"}
	}
	if err := run(args); err != nil {
		fmt.Fprintln(os.Stderr, "family-hq-deck:", err)
		os.Exit(1)
	}
}

func run(args []string) error {
	if len(args) == 0 {
		return errors.New("usage: family-hq-deck install | artwork | launch-managed | update | displays | stage-release | activate-release | rollback | launch")
	}
	switch args[0] {
	case "displays":
		fs := flag.NewFlagSet("displays", flag.ContinueOnError)
		root := fs.String("drm-root", "/sys/class/drm", "DRM sysfs directory")
		if err := fs.Parse(args[1:]); err != nil {
			return err
		}
		if fs.NArg() != 0 {
			return errors.New("displays takes no positional arguments")
		}
		displays, err := connectedDisplays(*root)
		if err != nil {
			return err
		}
		return json.NewEncoder(os.Stdout).Encode(displays)
	case "stage-release":
		fs := flag.NewFlagSet("stage-release", flag.ContinueOnError)
		manifestURL := fs.String("manifest", "", "HTTPS URL of the release manifest")
		signatureURL := fs.String("signature", "", "HTTPS URL of the detached signature")
		keyFile := fs.String("public-key-file", "", "locally trusted base64 Ed25519 public key file")
		dir := fs.String("dir", "", "private release staging directory")
		if err := fs.Parse(args[1:]); err != nil {
			return err
		}
		if fs.NArg() != 0 || *manifestURL == "" || *signatureURL == "" || *keyFile == "" {
			return errors.New("stage-release requires --manifest, --signature and --public-key-file")
		}
		if *dir == "" {
			root, err := defaultInstallRoot()
			if err != nil {
				return err
			}
			*dir = filepath.Join(root, "staged")
		}
		rawKey, err := os.ReadFile(*keyFile)
		if err != nil {
			return err
		}
		key, err := decodeBase64(rawKey)
		if err != nil {
			return fmt.Errorf("invalid public key: %w", err)
		}
		ctx, cancel := context.WithTimeout(context.Background(), 10*time.Minute)
		defer cancel()
		path, err := stageRelease(ctx, releaseClient(), *manifestURL, *signatureURL, key, *dir)
		if err != nil {
			return err
		}
		fmt.Println(path)
		return nil
	case "install", "artwork", "launch-managed", "update":
		fs := flag.NewFlagSet(args[0], flag.ContinueOnError)
		root := fs.String("dir", "", "private installation root")
		var desktopDir, manifest, signature, keyFile *string
		var stageOnly *bool
		if args[0] == "install" {
			desktopDir = fs.String("desktop-dir", "", "user desktop entry directory")
			manifest = fs.String("manifest", "", "developer override: HTTPS manifest URL")
			signature = fs.String("signature", "", "developer override: HTTPS signature URL")
			keyFile = fs.String("public-key-file", "", "developer override: trusted public key file")
		}
		if args[0] == "update" {
			stageOnly = fs.Bool("stage-only", false, "download without activating")
		}
		if err := fs.Parse(args[1:]); err != nil {
			return err
		}
		if args[0] != "launch-managed" && fs.NArg() != 0 {
			return errors.New("unexpected positional arguments")
		}
		if *root == "" {
			var err error
			*root, err = defaultInstallRoot()
			if err != nil {
				return err
			}
		}
		switch args[0] {
		case "install":
			if runtime.GOOS != "linux" || runtime.GOARCH != "amd64" || os.Geteuid() == 0 {
				return errors.New("install as a normal Linux x86-64 desktop user, not root")
			}
			config := managedConfig{PublicKey: bootstrapPublicKey, ManifestURL: bootstrapManifestURL, SignatureURL: bootstrapSignatureURL}
			if *manifest != "" || *signature != "" || *keyFile != "" {
				if bootstrapPublicKey != "" || bootstrapManifestURL != "" || bootstrapSignatureURL != "" {
					return errors.New("release bootstrap has a pinned key and endpoints; overrides are disabled")
				}
				if *manifest == "" || *signature == "" || *keyFile == "" {
					return errors.New("developer install requires manifest, signature and public key file together")
				}
				key, err := os.ReadFile(*keyFile)
				if err != nil {
					return err
				}
				config = managedConfig{PublicKey: strings.TrimSpace(string(key)), ManifestURL: *manifest, SignatureURL: *signature}
			}
			if *desktopDir == "" {
				data, err := defaultDataHome()
				if err != nil {
					return err
				}
				*desktopDir = filepath.Join(data, "applications")
			}
			source, err := os.Executable()
			if err != nil {
				return err
			}
			ctx, cancel := context.WithTimeout(context.Background(), 10*time.Minute)
			defer cancel()
			if err := installManaged(ctx, releaseClient(), *root, *desktopDir, source, config, bootstrapPayloadFS()); err != nil {
				return err
			}
			fmt.Println("Family HQ Deck installed. Open it from your desktop application menu.")
			return nil
		case "artwork":
			return reportSteamArtwork(*root)
		case "launch-managed":
			return launchManaged(*root, fs.Args())
		default:
			config, err := readManagedConfig(*root)
			if err != nil {
				return err
			}
			ctx, cancel := context.WithTimeout(context.Background(), 10*time.Minute)
			defer cancel()
			path, err := stageNewerRelease(ctx, releaseClient(), *root, config)
			if err != nil {
				return err
			}
			if *stageOnly {
				if path != "" {
					fmt.Println(path)
				}
				return nil
			}
			installed, err := applyStagedRelease(*root, config)
			if err != nil {
				return fmt.Errorf("update remains staged: %w", err)
			}
			if installed == "" {
				fmt.Println("No newer release to apply.")
			} else {
				fmt.Println(installed)
			}
			return nil
		}
	case "activate-release", "rollback", "launch":
		fs := flag.NewFlagSet(args[0], flag.ContinueOnError)
		root := fs.String("dir", "", "private installation root")
		var staged, keyFile *string
		if args[0] == "activate-release" {
			staged = fs.String("staged", "", "directory containing release.tar.gz, manifest.json and manifest.sig")
			keyFile = fs.String("public-key-file", "", "locally trusted base64 Ed25519 public key file")
		}
		if err := fs.Parse(args[1:]); err != nil {
			return err
		}
		if args[0] != "launch" && fs.NArg() != 0 {
			return errors.New("unexpected positional arguments")
		}
		if *root == "" {
			var err error
			*root, err = defaultInstallRoot()
			if err != nil {
				return err
			}
		}
		switch args[0] {
		case "activate-release":
			if *staged == "" || *keyFile == "" {
				return errors.New("activate-release requires --staged and --public-key-file")
			}
			rawKey, err := os.ReadFile(*keyFile)
			if err != nil {
				return err
			}
			key, err := decodeBase64(rawKey)
			if err != nil {
				return fmt.Errorf("invalid public key: %w", err)
			}
			path, err := activateRelease(*root, *staged, key)
			if err != nil {
				return err
			}
			fmt.Println(path)
			return nil
		case "rollback":
			path, err := rollbackRelease(*root)
			if err != nil {
				return err
			}
			fmt.Println(path)
			return nil
		default:
			return launchInstalled(*root, fs.Args())
		}
	default:
		return fmt.Errorf("unknown command %q", args[0])
	}
}

func decodeBase64(data []byte) ([]byte, error) {
	// Trim newlines and whitespace from normal text files.
	return base64.StdEncoding.DecodeString(strings.TrimSpace(string(data)))
}

func defaultDataHome() (string, error) {
	base := os.Getenv("XDG_DATA_HOME")
	if base == "" {
		home, err := os.UserHomeDir()
		if err != nil {
			return "", err
		}
		base = filepath.Join(home, ".local", "share")
	}
	return base, nil
}

func defaultInstallRoot() (string, error) {
	base, err := defaultDataHome()
	if err != nil {
		return "", err
	}
	return filepath.Join(base, "family-hq"), nil
}
