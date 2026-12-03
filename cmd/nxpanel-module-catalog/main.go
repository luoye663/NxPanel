package main

import (
	"bytes"
	"crypto/ed25519"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"flag"
	"fmt"
	"log"
	"os"
	"path/filepath"
	"time"

	"github.com/luoye663/nxpanel/internal/nginxmodule"
	"github.com/luoye663/nxpanel/internal/trust"
	"github.com/luoye663/nxpanel/internal/update"
)

func main() {
	input := flag.String("input", "", "path to modules.json, directory of signed index, or source metadata JSON")
	output := flag.String("output", "", "output directory")
	archive := flag.String("archive", "", "tar.gz containing build.sh and all build inputs")
	sequence := flag.Uint64("sequence", 0, "strictly increasing index sequence")
	baseIndex := flag.String("base-index-dir", "", "previous signed index directory")
	indexDir := flag.String("index-dir", nginxmodule.IndexPath, "directory with the authoritative signed modules.json")
	flag.Parse()
	if flag.NArg() != 1 || *input == "" {
		log.Fatal("use -input PATH [options] sign-index|check-index|sign-release|fixture")
	}
	var err error
	switch flag.Arg(0) {
	case "sign-index":
		err = signIndex(*input, *output, *baseIndex, *sequence)
	case "check-index":
		err = verifyIndex(*input, *baseIndex)
	case "sign-release", "fixture":
		err = publishRelease(*input, *archive, *indexDir, *output, flag.Arg(0) == "fixture")
	default:
		log.Fatal("unknown module catalog command")
	}
	if err != nil {
		log.Fatal(err)
	}
}

func signedIndex(raw []byte, sequence uint64, keys map[string]ed25519.PrivateKey, roots, updateKeys map[string]ed25519.PublicKey, test bool) (map[string][]byte, error) {
	now := time.Now().UTC().Truncate(time.Second)
	signed := nginxmodule.IndexSignature{Sequence: sequence, IssuedAt: now, ExpiresAt: now.Add(nginxmodule.IndexLifetime)}
	signed.Signatures = nginxmodule.Sign(signed.Payload(raw), keys, nginxmodule.IndexPurpose, test)
	signature, err := json.Marshal(signed)
	if err != nil {
		return nil, err
	}
	if _, _, err := nginxmodule.VerifyIndex(raw, signature, roots, updateKeys, nginxmodule.Floor{}, test); err != nil {
		return nil, err
	}
	return map[string][]byte{nginxmodule.IndexName: raw, nginxmodule.IndexSigName: signature}, nil
}

func readSource(input, archive string) (nginxmodule.SourceManifest, []byte, error) {
	var manifest nginxmodule.SourceManifest
	metadata, err := readBuildFile(input, nginxmodule.MaxEnvelope)
	if err != nil {
		return manifest, nil, err
	}
	if err := update.Decode(bytes.NewReader(metadata), &manifest); err != nil {
		return manifest, nil, err
	}
	data, err := readBuildFile(archive, nginxmodule.MaxSource)
	if err != nil {
		return manifest, nil, err
	}
	manifest.Source = nginxmodule.SourceAsset{SHA256: fmt.Sprintf("%x", sha256.Sum256(data)), Size: int64(len(data))}
	return manifest, data, manifest.Validate()
}

func publishRelease(input, archive, indexDir, output string, test bool) error {
	manifest, archiveData, err := readSource(input, archive)
	if err != nil {
		return err
	}
	var entry nginxmodule.IndexEntry
	var id string
	var key ed25519.PrivateKey
	if test {
		var public ed25519.PublicKey
		public, key, err = ed25519.GenerateKey(nil)
		if err != nil {
			return err
		}
		id = "fixture-release"
		entry = nginxmodule.IndexEntry{ID: manifest.ID, Symbol: manifest.Symbol, Name: manifest.ID, Description: "Local build fixture",
			Repository: manifest.Release.Repository, Keys: publicText(id, public)}
	} else {
		roots, updateKeys, err := indexTrust()
		if err != nil {
			return err
		}
		entries, floor, err := readIndex(indexDir, roots, updateKeys)
		if err != nil {
			return fmt.Errorf("no verified module index: %w", err)
		}
		if !time.Now().Before(floor.ExpiresAt) {
			return fmt.Errorf("the module index has expired")
		}
		for _, candidate := range entries {
			if candidate.ID == manifest.ID {
				entry = candidate
				break
			}
		}
		id, key, err = trust.AuthorizedPrivate(os.Getenv("NXPANEL_MODULE_RELEASE_SIGNING_KEYS"), entry.Keys)
		if err != nil {
			return err
		}
	}
	raw, err := json.Marshal(manifest)
	if err != nil {
		return err
	}
	signature, err := json.Marshal(nginxmodule.Sign(raw, map[string]ed25519.PrivateKey{id: key}, nginxmodule.SourcePurpose, test))
	if err != nil {
		return err
	}
	if _, err := nginxmodule.VerifySource(raw, signature, entry, manifest.Release.Tag, test); err != nil {
		return err
	}
	files := map[string][]byte{nginxmodule.ManifestName: raw, nginxmodule.ManifestSig: signature, manifest.Source.Name(manifest.ID): archiveData}
	if !test {
		return writeFiles(output, files)
	}
	return writeFixture(output, entry, manifest, files)
}

func writeFixture(output string, entry nginxmodule.IndexEntry, manifest nginxmodule.SourceManifest, files map[string][]byte) error {
	public, private, err := ed25519.GenerateKey(nil)
	if err != nil {
		return err
	}
	const keyID = "fixture-root"
	index, err := json.Marshal([]nginxmodule.IndexEntry{entry})
	if err != nil {
		return err
	}
	feed, err := signedIndex(index, uint64(time.Now().Unix()), map[string]ed25519.PrivateKey{keyID: private}, map[string]ed25519.PublicKey{keyID: public}, nil, true)
	if err != nil {
		return err
	}
	tag := manifest.Release.Tag
	repoDir := filepath.Join("repos", entry.Repository)
	published := map[string]any{"tag_name": tag, "draft": false, "prerelease": false, "published_at": time.Now().UTC()}
	feed[filepath.Join(repoDir, "releases", "pages", "1.json")], _ = json.Marshal([]any{published})
	feed[filepath.Join(repoDir, "releases", "latest.json")], _ = json.Marshal(published)
	feed[filepath.Join(repoDir, "releases", "tags", tag+".json")], _ = json.Marshal(published)
	feed[filepath.Join(repoDir, "commits", tag+".json")], _ = json.Marshal(map[string]string{"sha": manifest.Commit})
	for name, data := range files {
		feed[filepath.Join(repoDir, "releases", "download", tag, name)] = data
	}
	if err := writeFiles(filepath.Join(output, "feed"), feed); err != nil {
		return err
	}
	return writeFiles(output, map[string][]byte{"trust.pub": []byte(publicText(keyID, public) + "\n")})
}

func publicText(id string, key ed25519.PublicKey) string {
	return id + ":" + base64.StdEncoding.EncodeToString(key)
}

func readBuildFile(path string, limit int64) ([]byte, error) {
	if info, err := os.Lstat(path); err != nil {
		return nil, err
	} else if !info.Mode().IsRegular() || info.Size() > limit {
		return nil, fmt.Errorf("invalid input file: %s", path)
	}
	return trust.ReadFile(path, limit)
}

func writeFiles(output string, files map[string][]byte) error {
	if output == "" {
		return fmt.Errorf("-output is required")
	}
	for name, data := range files {
		path := filepath.Join(output, name)
		if err := os.MkdirAll(filepath.Dir(path), 0755); err != nil {
			return err
		}
		if err := os.WriteFile(path, data, 0644); err != nil {
			return err
		}
	}
	return nil
}
