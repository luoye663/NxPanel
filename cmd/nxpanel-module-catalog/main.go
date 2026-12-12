package main

import (
	"bytes"
	"crypto/ed25519"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"flag"
	"fmt"
	"io"
	"log"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"

	"github.com/luoye663/nxpanel/internal/nginxmodule"
	"github.com/luoye663/nxpanel/internal/update"
)

type moduleDefinition struct {
	ID          string                   `json:"id"`
	Name        string                   `json:"name"`
	Description string                   `json:"description"`
	Repository  string                   `json:"repository,omitempty"`
	Symbol      string                   `json:"symbol"`
	Version     string                   `json:"version"`
	RuntimeDeps *nginxmodule.RuntimeDeps `json:"runtime_deps,omitempty"`
}

type buildTarget struct {
	nginxmodule.Target
	Compatibility []nginxmodule.Compatibility `json:"compatibility,omitempty"`
}

func main() {
	input := flag.String("input", "module-builds", "input directory with per-module build targets")
	output := flag.String("output", "module-fixture", "output directory for local test fixture")
	sequence := flag.Uint64("sequence", 0, "local fixture catalog sequence")
	metadata := flag.String("metadata", "", "path to fixture module definitions JSON")
	fixture := flag.Bool("test-fixture", false, "generate a local declarative test catalog, assets, and ephemeral public key")
	flag.Parse()

	if !*fixture || *metadata == "" || *sequence == 0 {
		log.Fatal("use -test-fixture -metadata FILE -sequence N -input DIR -output DIR")
	}
	if err := writeTestFixture(*input, *output, *metadata, *sequence); err != nil {
		log.Fatal(err)
	}
}

func loadDefinitions(path string) ([]moduleDefinition, error) {
	var definitions []moduleDefinition
	if err := readJSON(path, nginxmodule.MaxEnvelope, &definitions); err != nil {
		return nil, err
	}
	if len(definitions) == 0 || len(definitions) > nginxmodule.MaxModules {
		return nil, fmt.Errorf("invalid module definition count")
	}
	return definitions, nil
}

func writeTestFixture(input, output, metadata string, sequence uint64) error {
	definitions, err := loadDefinitions(metadata)
	if err != nil {
		return err
	}
	public, private, err := ed25519.GenerateKey(nil)
	if err != nil {
		return err
	}
	now := time.Now().UTC().Truncate(time.Second)
	files := map[string][]byte{
		"trust.pub": []byte("fixture:" + base64.StdEncoding.EncodeToString(public) + "\n"),
	}
	modules := make([]nginxmodule.CatalogModule, 0, len(definitions))
	for _, def := range definitions {
		assets, assetFiles, err := collectAssets(input, def)
		if err != nil {
			return err
		}
		for name, body := range assetFiles {
			files[filepath.Join("feed", "assets", def.ID, def.Version, name)] = body
		}
		releases := []nginxmodule.CatalogRelease{
			{Tag: def.Version, PublishedAt: now, Assets: assets},
		}
		// 历史版本使用独立编译的产物，不能只改标签，否则无法验证实际加载的代码。
		historicDir := filepath.Join(input, "legacy")
		if _, err := os.Stat(filepath.Join(historicDir, def.ID)); err == nil {
			historicDef := def
			historicDef.Version = "v0.0.0"
			historic, historicFiles, err := collectAssets(historicDir, historicDef)
			if err != nil {
				return err
			}
			for name, body := range historicFiles {
				files[filepath.Join("feed", "assets", def.ID, historicDef.Version, name)] = body
			}
			releases = append(releases, nginxmodule.CatalogRelease{Tag: historicDef.Version, PublishedAt: now.Add(-time.Hour), Assets: historic})
		} else if !os.IsNotExist(err) {
			return err
		}
		modules = append(modules, nginxmodule.CatalogModule{
			ID:          def.ID,
			Name:        def.Name,
			Description: def.Description,
			Repository:  def.Repository,
			Symbol:      def.Symbol,
			RuntimeDeps: def.RuntimeDeps,
			Releases:    releases,
		})
	}
	catalog := nginxmodule.Catalog{
		Version:   1,
		Sequence:  sequence,
		IssuedAt:  now.Add(-time.Minute),
		ExpiresAt: now.Add(7 * 24 * time.Hour),
		Modules:   modules,
	}
	raw, err := json.MarshalIndent(catalog, "", "  ")
	if err != nil {
		return err
	}
	sig, err := nginxmodule.SignCatalog(raw, "fixture", private, true)
	if err != nil {
		return err
	}
	if _, _, err := nginxmodule.VerifyCatalog(raw, []byte(sig), map[string]ed25519.PublicKey{"fixture": public}, nginxmodule.Floor{}, now, true); err != nil {
		return err
	}
	files[filepath.Join("feed", nginxmodule.CatalogName)] = raw
	files[filepath.Join("feed", nginxmodule.CatalogSigName)] = []byte(sig + "\n")
	return writeFiles(output, files)
}

func collectAssets(input string, def moduleDefinition) ([]nginxmodule.Asset, map[string][]byte, error) {
	moduleDir := filepath.Join(input, def.ID)
	entries, err := os.ReadDir(moduleDir)
	if err != nil {
		return nil, nil, err
	}
	sort.Slice(entries, func(i, j int) bool { return entries[i].Name() < entries[j].Name() })
	var assets []nginxmodule.Asset
	files := make(map[string][]byte)
	for _, entry := range entries {
		if !entry.IsDir() || strings.HasPrefix(entry.Name(), ".") {
			continue
		}
		dir := filepath.Join(moduleDir, entry.Name())
		var built buildTarget
		if err := readJSON(filepath.Join(dir, "target.json"), 4096, &built); err != nil {
			return nil, nil, err
		}
		body, err := readLimited(filepath.Join(dir, def.Symbol+".so"), nginxmodule.MaxAsset)
		if err != nil {
			return nil, nil, err
		}
		digest := fmt.Sprintf("%x", sha256.Sum256(body))
		asset := nginxmodule.Asset{
			Module:        def.ID,
			Version:       def.Version,
			Target:        built.Target,
			Compatibility: built.Compatibility,
			Name:          nginxmodule.AssetName(def.ID, digest),
			Size:          int64(len(body)),
			SHA256:        digest,
		}
		assets = append(assets, asset)
		files[asset.Name] = body
	}
	if len(assets) == 0 {
		return nil, nil, fmt.Errorf("no build assets found for %s", def.ID)
	}
	return assets, files, nil
}

func readJSON(path string, limit int64, target any) error {
	body, err := readLimited(path, limit)
	if err != nil {
		return err
	}
	return update.Decode(bytes.NewReader(body), target)
}

func readLimited(path string, limit int64) ([]byte, error) {
	file, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer file.Close()
	body, err := io.ReadAll(io.LimitReader(file, limit+1))
	if err != nil {
		return nil, err
	}
	if int64(len(body)) > limit {
		return nil, fmt.Errorf("%s exceeds %d bytes", path, limit)
	}
	return body, nil
}

func writeFiles(dir string, files map[string][]byte) error {
	if err := os.MkdirAll(dir, 0755); err != nil {
		return err
	}
	for name, body := range files {
		target := filepath.Join(dir, name)
		if err := os.MkdirAll(filepath.Dir(target), 0755); err != nil {
			return err
		}
		if err := os.WriteFile(target, body, 0644); err != nil {
			return err
		}
	}
	return nil
}
