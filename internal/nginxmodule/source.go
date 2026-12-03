package nginxmodule

import (
	"bytes"
	"crypto/sha256"
	"fmt"
	"regexp"
	"slices"
	"strings"

	"github.com/luoye663/nxpanel/internal/update"
)

const (
	SourceProtocol = 2
	SourcePurpose  = "nxpanel-nginx-module-source/v2"
	MaxSource      = 64 << 20
)

type SourceAsset struct {
	SHA256 string `json:"sha256"`
	Size   int64  `json:"size"`
}

type Recipe struct {
	Target
	ConfigureSHA256 string   `json:"configure_sha256"`
	Tools           []string `json:"tools"`
	PkgConfig       []string `json:"pkg_config,omitempty"`
}

type SourceManifest struct {
	Protocol int         `json:"protocol"`
	ID       string      `json:"id"`
	Symbol   string      `json:"symbol"`
	Release  Release     `json:"release"`
	Commit   string      `json:"commit"`
	Source   SourceAsset `json:"source"`
	Recipes  []Recipe    `json:"recipes"`
}

var (
	commitPattern     = regexp.MustCompile(`^[0-9a-f]{40}$`)
	dependencyPattern = regexp.MustCompile(`^[a-zA-Z0-9][a-zA-Z0-9._+-]{0,63}$`)
)

func ValidCommit(value string) bool { return commitPattern.MatchString(value) }

func (asset SourceAsset) Name(id string) string { return id + "-source-" + asset.SHA256 + ".tar.gz" }

func (asset SourceAsset) Matches(body []byte) bool {
	return int64(len(body)) == asset.Size && fmt.Sprintf("%x", sha256.Sum256(body)) == asset.SHA256
}

func (manifest SourceManifest) Validate() error {
	if manifest.Protocol != SourceProtocol || !ValidID(manifest.ID) || !ValidSymbol(manifest.Symbol) ||
		(manifest.ID == GeoIP2) != (manifest.Symbol == Symbol) || !ValidRepository(manifest.Release.Repository) ||
		!ValidTag(manifest.Release.Tag) || !ValidCommit(manifest.Commit) || !ValidDigest(manifest.Source.SHA256) ||
		manifest.Source.Size <= 0 || manifest.Source.Size > MaxSource || len(manifest.Recipes) == 0 || len(manifest.Recipes) > 128 {
		return fmt.Errorf("无效的模块源码清单")
	}
	type recipeKey struct {
		Target
		Configure string
	}
	seen := make(map[recipeKey]bool)
	for _, recipe := range manifest.Recipes {
		key := recipeKey{recipe.Target, recipe.ConfigureSHA256}
		if seen[key] || !osPattern.MatchString(recipe.OS) || recipe.Arch != "amd64" && recipe.Arch != "arm64" ||
			recipe.Runtime != "nginx" && recipe.Runtime != "openresty" || !versionPattern.MatchString(recipe.RuntimeVersion) ||
			!ValidDigest(recipe.BinarySHA256) || !ValidDigest(recipe.ConfigureSHA256) || !validDependencies(recipe.Tools) ||
			!slices.Contains(recipe.Tools, "cc") || !slices.Contains(recipe.Tools, "make") || !validDependencies(recipe.PkgConfig) {
			return fmt.Errorf("无效或重复的模块源码构建配方")
		}
		seen[key] = true
	}
	return nil
}

func validDependencies(names []string) bool {
	if len(names) > 32 {
		return false
	}
	seen := make(map[string]bool)
	for _, name := range names {
		if !dependencyPattern.MatchString(name) || seen[name] {
			return false
		}
		seen[name] = true
	}
	return true
}

func VerifySource(raw, signature []byte, entry IndexEntry, tag string, test bool) (SourceManifest, error) {
	var manifest SourceManifest
	keys, err := entry.PublicKeys()
	if len(raw) > MaxEnvelope || len(signature) > MaxEnvelope || err != nil ||
		update.VerifySignature(raw, signature, keys, modulePurpose(SourcePurpose, test)) != nil {
		return manifest, fmt.Errorf("模块 Release 签名不可信")
	}
	if update.Decode(bytes.NewReader(raw), &manifest) != nil {
		return manifest, fmt.Errorf("无效的模块源码清单")
	}
	if err := manifest.Validate(); err != nil {
		return manifest, err
	}
	if manifest.ID != entry.ID || manifest.Symbol != entry.Symbol ||
		!strings.EqualFold(manifest.Release.Repository, entry.Repository) || manifest.Release.Tag != tag {
		return manifest, fmt.Errorf("签名清单与登记的模块、仓库或版本不符")
	}
	return manifest, nil
}

func (manifest SourceManifest) Match(target Target, configureSHA256 string) (Recipe, bool) {
	for _, recipe := range manifest.Recipes {
		if recipe.Target == target && recipe.ConfigureSHA256 == configureSHA256 {
			return recipe, true
		}
	}
	return Recipe{}, false
}
