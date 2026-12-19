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
	"strings"
	"time"
)

func main() {
	if err := run(os.Args[1:]); err != nil {
		fmt.Fprintln(os.Stderr, "family-hq-deck:", err)
		os.Exit(1)
	}
}

func run(args []string) error {
	if len(args) == 0 {
		return errors.New("usage: family-hq-deck displays | stage-release | activate-release | rollback | launch")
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

func defaultInstallRoot() (string, error) {
	base := os.Getenv("XDG_DATA_HOME")
	if base == "" {
		home, err := os.UserHomeDir()
		if err != nil {
			return "", err
		}
		base = filepath.Join(home, ".local", "share")
	}
	return filepath.Join(base, "family-hq"), nil
}
