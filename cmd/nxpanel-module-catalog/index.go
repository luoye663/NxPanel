package main

import (
	"crypto/ed25519"
	"fmt"
	"math"
	"os"
	"path/filepath"
	"time"

	"github.com/luoye663/nxpanel/internal/nginxmodule"
	"github.com/luoye663/nxpanel/internal/trust"
)

func indexTrust() (map[string]ed25519.PublicKey, map[string]ed25519.PublicKey, error) {
	roots, err := trust.Keys(os.Getenv("NXPANEL_ROOT_PUBLIC_KEY"))
	if err != nil || len(roots) != 1 {
		return nil, nil, fmt.Errorf("exactly one NxPanel root public key is required")
	}
	updateKeys, err := trust.Keys(os.Getenv("NXPANEL_UPDATE_TRUST_KEYS"))
	return roots, updateKeys, err
}

func readIndex(dir string, roots, updateKeys map[string]ed25519.PublicKey) ([]nginxmodule.IndexEntry, nginxmodule.Floor, error) {
	raw, err := readBuildFile(filepath.Join(dir, nginxmodule.IndexName), nginxmodule.MaxEnvelope)
	if err != nil {
		return nil, nginxmodule.Floor{}, err
	}
	signature, err := readBuildFile(filepath.Join(dir, nginxmodule.IndexSigName), nginxmodule.MaxEnvelope)
	if err != nil {
		return nil, nginxmodule.Floor{}, err
	}
	return nginxmodule.VerifyIndex(raw, signature, roots, updateKeys, nginxmodule.Floor{}, false)
}

func verifyIndex(input, base string) error {
	roots, updateKeys, err := indexTrust()
	if err != nil {
		return err
	}
	_, proposed, err := readIndex(input, roots, updateKeys)
	if err != nil {
		return err
	}
	if !time.Now().Before(proposed.ExpiresAt) {
		return fmt.Errorf("the proposed module index has expired")
	}
	if base == "" {
		return nil
	}
	_, current, err := readIndex(base, roots, updateKeys)
	if err != nil {
		return fmt.Errorf("invalid main index: %w", err)
	}
	if proposed.Sequence <= current.Sequence {
		return fmt.Errorf("index sequence %d must exceed main's sequence %d; sign the PR again", proposed.Sequence, current.Sequence)
	}
	return nil
}

func signIndex(input, output, base string, sequence uint64) error {
	root := os.Getenv("NXPANEL_ROOT_PUBLIC_KEY")
	roots, updateKeys, err := indexTrust()
	if err != nil {
		return err
	}
	if base != "" {
		_, current, err := readIndex(base, roots, updateKeys)
		if err != nil {
			return fmt.Errorf("invalid main index: %w", err)
		}
		if current.Sequence == math.MaxUint64 {
			return fmt.Errorf("main index sequence cannot be incremented")
		}
		if sequence == 0 {
			sequence = max(uint64(time.Now().Unix()), current.Sequence+1)
		} else if sequence <= current.Sequence {
			return fmt.Errorf("index sequence must exceed %d", current.Sequence)
		}
	}
	id, key, err := trust.AuthorizedPrivate(os.Getenv("NXPANEL_ROOT_SIGNING_KEY"), root)
	if err != nil {
		return err
	}
	raw, err := readBuildFile(input, nginxmodule.MaxEnvelope)
	if err != nil {
		return err
	}
	files, err := signedIndex(raw, sequence, map[string]ed25519.PrivateKey{id: key}, roots, updateKeys, false)
	if err != nil {
		return err
	}
	return writeFiles(output, files)
}
