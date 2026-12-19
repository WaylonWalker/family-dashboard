// family-hq-deck-release runs on the trusted release builder, never on a Deck.
package main

import (
	"bytes"
	"crypto/ed25519"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
)

const maxArtifact = 1 << 30

var stableVersion = regexp.MustCompile(`^v?(0|[1-9][0-9]*)\.(0|[1-9][0-9]*)\.(0|[1-9][0-9]*)$`)

type manifest struct {
	Schema    int    `json:"schema"`
	Version   string `json:"version"`
	Platform  string `json:"platform"`
	URL       string `json:"url"`
	SHA256    string `json:"sha256"`
	SizeBytes int64  `json:"size_bytes"`
}

func main() {
	if err := run(os.Args[1:]); err != nil {
		fmt.Fprintln(os.Stderr, "family-hq-deck-release:", err)
		os.Exit(1)
	}
}

func run(args []string) error {
	if len(args) == 0 {
		return errors.New("usage: family-hq-deck-release keygen | sign")
	}
	fs := flag.NewFlagSet(args[0], flag.ContinueOnError)
	privatePath := fs.String("private-file", "", "private Ed25519 seed file (base64)")
	publicPath := fs.String("public-file", "", "public Ed25519 key file (base64)")
	switch args[0] {
	case "keygen":
		if err := fs.Parse(args[1:]); err != nil {
			return err
		}
		if *privatePath == "" || *publicPath == "" || fs.NArg() != 0 {
			return errors.New("keygen requires --private-file and --public-file")
		}
		public, private, err := ed25519.GenerateKey(rand.Reader)
		if err != nil {
			return err
		}
		if err := writeNew(*privatePath, 0600, encode(private.Seed())); err != nil {
			return err
		}
		if err := writeNew(*publicPath, 0644, encode(public)); err != nil {
			return err
		}
		return nil
	case "sign":
		archive := fs.String("archive", "", "release tar.gz archive")
		version := fs.String("version", "", "stable release version")
		artifactURL := fs.String("url", "", "public immutable HTTPS archive URL")
		outDir := fs.String("out-dir", "", "output directory (creates latest.json and latest.json.sig)")
		if err := fs.Parse(args[1:]); err != nil {
			return err
		}
		if *privatePath == "" || *publicPath == "" || *archive == "" || *version == "" || *artifactURL == "" || *outDir == "" || fs.NArg() != 0 {
			return errors.New("sign requires private-file, public-file, archive, version, url and out-dir")
		}
		seed, err := readKey(*privatePath, ed25519.SeedSize)
		if err != nil {
			return err
		}
		public, err := readKey(*publicPath, ed25519.PublicKeySize)
		if err != nil {
			return err
		}
		private := ed25519.NewKeyFromSeed(seed)
		if !bytes.Equal(public, private.Public().(ed25519.PublicKey)) {
			return errors.New("private and public signing keys do not match")
		}
		data, err := releaseManifest(*archive, *version, *artifactURL)
		if err != nil {
			return err
		}
		if err := os.MkdirAll(*outDir, 0700); err != nil {
			return err
		}
		if err := writeNew(filepath.Join(*outDir, "latest.json"), 0644, data); err != nil {
			return err
		}
		return writeNew(filepath.Join(*outDir, "latest.json.sig"), 0644, encode(ed25519.Sign(private, data)))
	default:
		return fmt.Errorf("unknown command %q", args[0])
	}
}

func encode(data []byte) []byte {
	return []byte(base64.StdEncoding.EncodeToString(data) + "\n")
}

func readKey(path string, size int) ([]byte, error) {
	raw, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	key, err := base64.StdEncoding.DecodeString(strings.TrimSpace(string(raw)))
	if err != nil || len(key) != size {
		return nil, errors.New("invalid signing key")
	}
	return key, nil
}

func writeNew(path string, mode os.FileMode, data []byte) error {
	f, err := os.OpenFile(path, os.O_CREATE|os.O_EXCL|os.O_WRONLY, mode)
	if err != nil {
		return err
	}
	if _, err := f.Write(data); err != nil {
		f.Close()
		os.Remove(path)
		return err
	}
	if err := f.Close(); err != nil {
		os.Remove(path)
		return err
	}
	return nil
}

func releaseManifest(archive, version, address string) ([]byte, error) {
	parts := stableVersion.FindStringSubmatch(version)
	if len(parts) != 4 {
		return nil, errors.New("require stable major.minor.patch version")
	}
	for _, v := range parts[1:] {
		if _, err := strconv.ParseUint(v, 10, 64); err != nil {
			return nil, err
		}
	}
	u, err := url.Parse(address)
	if err != nil || u.Scheme != "https" || u.Hostname() == "" || u.User != nil || u.Fragment != "" {
		return nil, errors.New("release artifact URL must use HTTPS without credentials or fragments")
	}
	f, err := os.Open(archive)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	hash := sha256.New()
	n, err := io.Copy(hash, io.LimitReader(f, maxArtifact+1))
	if err != nil {
		return nil, err
	}
	if n <= 0 || n > maxArtifact {
		return nil, errors.New("invalid release artifact size")
	}
	data, err := json.MarshalIndent(manifest{
		Schema: 1, Version: version, Platform: "linux-amd64", URL: address, SizeBytes: n,
		SHA256: hex.EncodeToString(hash.Sum(nil)),
	}, "", "  ")
	if err != nil {
		return nil, err
	}
	return append(data, '\n'), nil
}
