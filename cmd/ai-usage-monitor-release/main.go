// SPDX-License-Identifier: SUL-1.0

// Command ai-usage-monitor-release signs a packaged Agent release offline.
package main

import (
	"crypto/ed25519"
	"crypto/x509"
	"encoding/base64"
	"encoding/pem"
	"errors"
	"flag"
	"fmt"
	"os"
	"path/filepath"
	"time"

	"github.com/B1F030/ai-usage-monitor/internal/agentupdate"
)

func main() {
	if err := run(); err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
}

func run() error {
	keyPath := flag.String("key-file", "", "PKCS#8 PEM Ed25519 private key")
	public := flag.Bool("public-key", false, "print the public key for the Agent build")
	assets := flag.String("assets-dir", "dist/agent-release", "directory of the six Agent archives")
	version := flag.String("version", "", "build version embedded in the Agent")
	sequence := flag.Uint64("sequence", 0, "increasing release number embedded in the Agent")
	expires := flag.String("expires-at", "", "manifest expiration (RFC3339)")
	flag.Parse()

	key, err := loadKey(*keyPath)
	if err != nil {
		return err
	}
	if *public {
		fmt.Println(base64.StdEncoding.EncodeToString(key.Public().(ed25519.PublicKey)))
		return nil
	}
	expiration, err := time.Parse(time.RFC3339, *expires)
	if err != nil || !expiration.After(time.Now()) {
		return errors.New("set -expires-at to a future RFC3339 timestamp")
	}
	release := agentupdate.Release{
		Version: *version, Sequence: *sequence, ExpiresAt: expiration, Archives: make(map[string]string),
	}
	for _, goos := range []string{"darwin", "linux", "windows"} {
		for _, arch := range []string{"amd64", "arm64"} {
			name := agentupdate.ArchiveName(goos, arch)
			file, err := os.Open(filepath.Join(*assets, name)) //nolint:gosec // operator-selected build directory
			if err != nil {
				return fmt.Errorf("opening %s: %w", name, err)
			}
			hash, err := agentupdate.HashArchive(file)
			_ = file.Close()
			if err != nil {
				return fmt.Errorf("hashing %s: %w", name, err)
			}
			release.Archives[name] = hash
		}
	}
	manifest, err := agentupdate.Sign(release, key)
	if err != nil {
		return err
	}
	if err := os.WriteFile(filepath.Join(*assets, agentupdate.ManifestFile), append(manifest, '\n'), 0644); err != nil { //nolint:gosec // signed release is public metadata
		return fmt.Errorf("writing signed Agent manifest: %w", err)
	}
	return nil
}

func loadKey(path string) (ed25519.PrivateKey, error) {
	if path == "" {
		return nil, errors.New("set -key-file to the offline Ed25519 signing key")
	}
	data, err := os.ReadFile(path) //nolint:gosec // operator-selected offline key
	if err != nil {
		return nil, fmt.Errorf("reading the Agent release signing key: %w", err)
	}
	defer clear(data)
	block, _ := pem.Decode(data)
	if block == nil || block.Type != "PRIVATE KEY" {
		return nil, errors.New("expected an Ed25519 PKCS#8 PEM private key")
	}
	defer clear(block.Bytes)
	parsed, err := x509.ParsePKCS8PrivateKey(block.Bytes)
	if err != nil {
		return nil, errors.New("invalid PKCS#8 signing key")
	}
	key, ok := parsed.(ed25519.PrivateKey)
	if !ok {
		return nil, errors.New("expected a PKCS#8 Ed25519 signing key")
	}
	return key, nil
}
