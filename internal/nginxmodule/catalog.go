package nginxmodule

import (
	"bytes"
	"crypto/ed25519"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"regexp"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/luoye663/nxpanel/internal/trust"
	"github.com/luoye663/nxpanel/internal/update"
)

const (
	GeoIP2          = "geoip2"
	Filename        = "ngx_http_geoip2_module.so"
	Symbol          = "ngx_http_geoip2_module"
	CatalogName     = "catalog.json"
	CatalogSigName  = "catalog.sig"
	CatalogPurpose  = "nxpanel-module-catalog/v1"
	DynamicKind     = "nginx_dynamic_so"
	MaxModules      = 32
	MaxReleases     = 64
	MaxCatalog      = 512 << 10
	MaxEnvelope     = 128 << 10
	MaxSig          = 512
	MaxAsset        = 4 << 20
	MaxPackagesOS   = 16
	MaxPackagesItem = 4
	CatalogLifetime = 180 * 24 * time.Hour
	ActionTimeout   = 6 * time.Minute
	ReleasePageSize = 20
	MaxReleasePage  = 100
)

type Target struct {
	OS             string `json:"os"`
	Arch           string `json:"arch"`
	Runtime        string `json:"runtime"`
	RuntimeVersion string `json:"runtime_version"`
	BinarySHA256   string `json:"binary_sha256"`
}

type RuntimeDeps struct {
	SharedLib string              `json:"shared_lib"`
	Packages  map[string][]string `json:"packages"`
}

type SourceArchive struct {
	Name   string `json:"name"`
	Size   int64  `json:"size"`
	SHA256 string `json:"sha256"`
}

type Asset struct {
	Module        string          `json:"module"`
	Version       string          `json:"version"`
	Target        Target          `json:"target"`
	Compatibility []Compatibility `json:"compatibility,omitempty"`
	Name          string          `json:"name"`
	Size          int64           `json:"size"`
	SHA256        string          `json:"sha256"`
}

type CatalogRelease struct {
	Tag         string         `json:"tag"`
	PublishedAt time.Time      `json:"published_at"`
	Source      *SourceArchive `json:"source,omitempty"`
	Assets      []Asset        `json:"assets,omitempty"`
}

type CatalogModule struct {
	ID          string           `json:"id"`
	Name        string           `json:"name"`
	Description string           `json:"description"`
	Repository  string           `json:"repository,omitempty"`
	Symbol      string           `json:"symbol"`
	RuntimeDeps *RuntimeDeps     `json:"runtime_deps,omitempty"`
	Releases    []CatalogRelease `json:"releases"`
}

type Catalog struct {
	Version   int             `json:"version"`
	Sequence  uint64          `json:"sequence"`
	IssuedAt  time.Time       `json:"issued_at"`
	ExpiresAt time.Time       `json:"expires_at"`
	Modules   []CatalogModule `json:"modules"`
}

type Module struct {
	ID          string       `json:"id"`
	Name        string       `json:"name"`
	Description string       `json:"description"`
	Repository  string       `json:"repository,omitempty"`
	Kind        string       `json:"kind"`
	Symbol      string       `json:"symbol,omitempty"`
	RuntimeDeps *RuntimeDeps `json:"runtime_deps,omitempty"`
}

func GeoIP2Module() Module {
	return Module{
		ID:          GeoIP2,
		Name:        "GeoIP2（HTTP）",
		Description: "使用 MaxMind MMDB 查询客户端国家或地区。数据库在 GeoIP 设置中单独管理。",
		Kind:        DynamicKind,
		Symbol:      Symbol,
	}
}

type Floor struct {
	Sequence uint64 `json:"sequence"`
	Digest   string `json:"digest"`
}

var (
	idPattern      = regexp.MustCompile(`^[a-z][a-z0-9_-]{0,39}$`)
	symbolPattern  = regexp.MustCompile(`^ngx_[a-zA-Z0-9_]{1,100}_module$`)
	repoPattern    = regexp.MustCompile(`^[A-Za-z0-9](?:[A-Za-z0-9-]{0,37}[A-Za-z0-9])?/[A-Za-z0-9_][A-Za-z0-9_.-]{0,99}$`)
	tagPattern     = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9_.-]{0,99}$`)
	osPattern      = regexp.MustCompile(`^[a-z0-9][a-z0-9_-]{0,23}:[a-z0-9][a-z0-9._-]{0,23}$`)
	versionPattern = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9.+~_-]{0,63}$`)
	sharedLibRe    = regexp.MustCompile(`^[a-zA-Z0-9][a-zA-Z0-9._+-]{0,63}\.so(\.[0-9]+)*$`)
	packageNameRe  = regexp.MustCompile(`^[a-z0-9][a-z0-9+._-]{0,63}$`)
	keyIDPattern   = regexp.MustCompile(`^[a-zA-Z0-9][a-zA-Z0-9_.-]{0,63}$`)
)

func ValidDigest(value string) bool {
	digest, err := hex.DecodeString(value)
	return err == nil && len(digest) == sha256.Size && hex.EncodeToString(digest) == value
}

func ValidID(value string) bool         { return idPattern.MatchString(value) }
func ValidSymbol(value string) bool     { return symbolPattern.MatchString(value) }
func ValidRepository(value string) bool { return repoPattern.MatchString(value) }
func ValidTag(value string) bool {
	return tagPattern.MatchString(value) && !strings.Contains(value, "..")
}
func ValidSharedLib(value string) bool   { return sharedLibRe.MatchString(value) }
func ValidPackageName(value string) bool { return packageNameRe.MatchString(value) }
func AssetName(id, digest string) string { return id + "-" + digest + ".so" }

func validText(value string, limit int) bool {
	return strings.TrimSpace(value) == value && value != "" && len(value) <= limit && utf8.ValidString(value) && strings.IndexFunc(value, func(char rune) bool {
		return unicode.IsControl(char) || unicode.Is(unicode.Cf, char)
	}) == -1
}

func validIdentity(id, name, description, symbol string) bool {
	return ValidID(id) && validText(name, 128) && validText(description, 768) && ValidSymbol(symbol) && (id == GeoIP2) == (symbol == Symbol)
}

func (deps *RuntimeDeps) Validate() error {
	if deps == nil {
		return nil
	}
	if !ValidSharedLib(deps.SharedLib) || len(deps.Packages) == 0 || len(deps.Packages) > MaxPackagesOS {
		return fmt.Errorf("无效的模块运行库依赖声明")
	}
	for osID, pkgs := range deps.Packages {
		if !osIDPattern.MatchString(osID) || len(pkgs) == 0 || len(pkgs) > MaxPackagesItem {
			return fmt.Errorf("无效的系统依赖包声明: %s", osID)
		}
		seen := make(map[string]bool, len(pkgs))
		for _, pkg := range pkgs {
			if !ValidPackageName(pkg) || seen[pkg] {
				return fmt.Errorf("无效或重复的系统依赖包名: %s", pkg)
			}
			seen[pkg] = true
		}
	}
	return nil
}

func (source *SourceArchive) valid(id string) bool {
	return source != nil && ValidDigest(source.SHA256) && source.Name == SourceName(id, source.SHA256) && source.Size > 0 && source.Size <= MaxSource
}

func (release CatalogRelease) RequireSourceOnly() error {
	if release.Source == nil || len(release.Assets) != 0 {
		return fmt.Errorf("正式模块 Release 必须仅提供源码构建配方，不得包含预编译模块")
	}
	return nil
}

func (module CatalogModule) DisplayModule() Module {
	return Module{
		ID:          module.ID,
		Name:        module.Name,
		Description: module.Description,
		Repository:  module.Repository,
		Kind:        DynamicKind,
		Symbol:      module.Symbol,
		RuntimeDeps: module.RuntimeDeps,
	}
}

func (module CatalogModule) Release(tag string) (CatalogRelease, bool) {
	for _, release := range module.Releases {
		if release.Tag == tag {
			return release, true
		}
	}
	return CatalogRelease{}, false
}

func (catalog Catalog) Module(id string) (CatalogModule, bool) {
	for _, module := range catalog.Modules {
		if module.ID == id {
			return module, true
		}
	}
	return CatalogModule{}, false
}

func (catalog Catalog) RequireCurrent(now time.Time) error {
	if now.Before(catalog.IssuedAt) || !now.Before(catalog.ExpiresAt) {
		return fmt.Errorf("模块目录已过期或尚未生效")
	}
	return nil
}

func (catalog Catalog) Validate(allowAssets bool) error {
	if catalog.Version != 1 || catalog.Sequence == 0 ||
		catalog.IssuedAt.IsZero() || !catalog.ExpiresAt.After(catalog.IssuedAt) || catalog.ExpiresAt.Sub(catalog.IssuedAt) > CatalogLifetime ||
		catalog.Modules == nil || len(catalog.Modules) > MaxModules {
		return fmt.Errorf("无效的模块目录元数据")
	}
	ids, repos, symbols := map[string]bool{}, map[string]bool{}, map[string]bool{}
	for _, module := range catalog.Modules {
		if !validIdentity(module.ID, module.Name, module.Description, module.Symbol) ||
			ids[module.ID] || symbols[module.Symbol] || module.Releases == nil || len(module.Releases) > MaxReleases {
			return fmt.Errorf("无效或重复的模块条目: %s", module.ID)
		}
		if module.Repository != "" {
			repo := strings.ToLower(module.Repository)
			if !ValidRepository(module.Repository) || repos[repo] {
				return fmt.Errorf("无效或重复的模块仓库: %s", module.Repository)
			}
			repos[repo] = true
		}
		if err := module.RuntimeDeps.Validate(); err != nil {
			return err
		}
		ids[module.ID], symbols[module.Symbol] = true, true
		tags := make(map[string]bool, len(module.Releases))
		for _, release := range module.Releases {
			if !ValidTag(release.Tag) || tags[release.Tag] || release.PublishedAt.IsZero() {
				return fmt.Errorf("无效或重复的模块版本: %s@%s", module.ID, release.Tag)
			}
			tags[release.Tag] = true
			if !allowAssets && len(release.Assets) != 0 {
				return fmt.Errorf("正式模块目录不得包含预编译产物: %s@%s", module.ID, release.Tag)
			}
			if release.Source == nil && len(release.Assets) == 0 {
				return fmt.Errorf("模块版本缺少源码或测试产物: %s@%s", module.ID, release.Tag)
			}
			if release.Source != nil && !release.Source.valid(module.ID) {
				return fmt.Errorf("无效的模块源码归档声明: %s@%s", module.ID, release.Tag)
			}
			if len(release.Assets) > 128 {
				return fmt.Errorf("模块产物数量超出上限: %s@%s", module.ID, release.Tag)
			}
			seen := make(map[Target]bool)
			for _, asset := range release.Assets {
				target := asset.Target
				if asset.Module != module.ID || asset.Version != release.Tag ||
					!osPattern.MatchString(target.OS) || !validPlatform(target.Arch, target.Runtime) ||
					!versionPattern.MatchString(target.RuntimeVersion) || !ValidDigest(target.BinarySHA256) ||
					asset.Compatibility == nil && seen[target] ||
					!ValidDigest(asset.SHA256) || asset.Name != AssetName(asset.Module, asset.SHA256) ||
					asset.Size <= 0 || asset.Size > MaxAsset {
					return fmt.Errorf("无效或重复的模块构建目标: %s@%s", module.ID, release.Tag)
				}
				if err := validateCompatibility(asset.Compatibility); err != nil {
					return err
				}
				if asset.Compatibility == nil {
					seen[target] = true
				}
			}
		}
	}
	return nil
}

func CatalogMessage(sequence uint64, digest string, test bool) []byte {
	purpose := CatalogPurpose
	if test {
		purpose += "/test"
	}
	return fmt.Appendf(nil, "%s\x00%d\n%s", purpose, sequence, digest)
}

func SignCatalogDigest(sequence uint64, digest, keyID string, private ed25519.PrivateKey, test bool) (string, error) {
	if sequence == 0 || !ValidDigest(digest) || !keyIDPattern.MatchString(keyID) || len(private) != ed25519.PrivateKeySize {
		return "", fmt.Errorf("无效的目录签名参数")
	}
	sig := ed25519.Sign(private, CatalogMessage(sequence, digest, test))
	return keyID + ":" + base64.StdEncoding.EncodeToString(sig), nil
}

func SignCatalog(raw []byte, keyID string, private ed25519.PrivateKey, test bool) (string, error) {
	if len(raw) == 0 || len(raw) > MaxCatalog {
		return "", fmt.Errorf("模块目录超出大小限制")
	}
	var catalog Catalog
	if err := update.Decode(bytes.NewReader(raw), &catalog); err != nil {
		return "", fmt.Errorf("无效的模块目录 JSON")
	}
	if err := catalog.Validate(test); err != nil {
		return "", err
	}
	digest := fmt.Sprintf("%x", sha256.Sum256(raw))
	return SignCatalogDigest(catalog.Sequence, digest, keyID, private, test)
}

func parseCatalogSignature(raw []byte) (string, []byte, error) {
	if len(raw) == 0 || len(raw) > MaxSig {
		return "", nil, fmt.Errorf("无效的模块目录签名长度")
	}
	text := strings.TrimSpace(string(raw))
	keyID, encoded, ok := strings.Cut(text, ":")
	if !ok || !keyIDPattern.MatchString(keyID) {
		return "", nil, fmt.Errorf("无效的模块目录签名格式")
	}
	sig, err := base64.StdEncoding.Strict().DecodeString(encoded)
	if err != nil || len(sig) != ed25519.SignatureSize || base64.StdEncoding.EncodeToString(sig) != encoded {
		return "", nil, fmt.Errorf("无效的模块目录签名编码")
	}
	return keyID, sig, nil
}

func VerifyCatalog(raw, signature []byte, keys map[string]ed25519.PublicKey, floor Floor, now time.Time, test bool) (Catalog, Floor, error) {
	if len(raw) == 0 || len(raw) > MaxCatalog {
		return Catalog{}, floor, fmt.Errorf("模块目录超出大小限制")
	}
	keyID, sig, err := parseCatalogSignature(signature)
	if err != nil {
		return Catalog{}, floor, err
	}
	pub := keys[keyID]
	if pub == nil {
		return Catalog{}, floor, fmt.Errorf("模块目录签名公钥未授权")
	}
	var catalog Catalog
	if err := update.Decode(bytes.NewReader(raw), &catalog); err != nil {
		return Catalog{}, floor, fmt.Errorf("无效的模块目录 JSON")
	}
	if err := catalog.Validate(test); err != nil {
		return Catalog{}, floor, err
	}
	digest := fmt.Sprintf("%x", sha256.Sum256(raw))
	if !ed25519.Verify(pub, CatalogMessage(catalog.Sequence, digest, test), sig) {
		return Catalog{}, floor, fmt.Errorf("模块目录签名不可信")
	}
	if now.Before(catalog.IssuedAt) {
		return Catalog{}, floor, fmt.Errorf("模块目录尚未生效")
	}
	next := Floor{Sequence: catalog.Sequence, Digest: digest}
	if next.Sequence < floor.Sequence || next.Sequence == floor.Sequence && next.Digest != floor.Digest {
		return Catalog{}, floor, fmt.Errorf("模块目录版本回退或同序号内容变化")
	}
	return catalog, next, nil
}

func Keys(value, rootKeys string) (map[string]ed25519.PublicKey, error) {
	keys, err := trust.Keys(value)
	if err != nil || len(keys) == 0 {
		return nil, fmt.Errorf("未配置可信模块目录公钥")
	}
	other, err := trust.Keys(rootKeys)
	if err != nil {
		return nil, err
	}
	for _, moduleKey := range keys {
		for _, otherKey := range other {
			if bytes.Equal(moduleKey, otherKey) {
				return nil, fmt.Errorf("测试目录不得复用生产根公钥")
			}
		}
	}
	return keys, nil
}

func Sign(payload []byte, keys map[string]ed25519.PrivateKey, purpose string, test bool) map[string]string {
	result := make(map[string]string, len(keys))
	if test {
		purpose += "/test"
	}
	message := update.SignatureMessage(purpose, payload)
	for id, key := range keys {
		result[id] = base64.StdEncoding.EncodeToString(ed25519.Sign(key, message))
	}
	return result
}

type Listing struct {
	Modules     []Status `json:"modules"`
	FeedState   string   `json:"feed_state"`
	FeedMessage string   `json:"feed_message,omitempty"`
	TestFeed    bool     `json:"test_feed,omitempty"`
	Busy        bool     `json:"busy,omitempty"`
}

type Status struct {
	CurrentTag            string `json:"current_tag,omitempty"`
	ID                    string `json:"id"`
	Name                  string `json:"name"`
	Description           string `json:"description,omitempty"`
	Repository            string `json:"repository,omitempty"`
	TestFeed              bool   `json:"test_feed,omitempty"`
	State                 string `json:"state"`
	Present               bool   `json:"present"`
	Loaded                bool   `json:"loaded"`
	Configured            bool   `json:"configured"`
	Runtime               string `json:"runtime,omitempty"`
	Version               string `json:"version,omitempty"`
	Reason                string `json:"reason,omitempty"`
	Action                string `json:"action,omitempty"`
	UninstallConfirmation string `json:"uninstall_confirmation,omitempty"`
}

type InstallRequest struct {
	ID           string `json:"id"`
	Confirmation string `json:"confirmation"`
	Tag          string `json:"tag,omitempty"`
}

func (request InstallRequest) Valid(uninstall bool) bool {
	return ValidID(request.ID) && ValidDigest(request.Confirmation) && (uninstall && request.Tag == "" || !uninstall && ValidTag(request.Tag))
}

type ReleasePage struct {
	Tags     []string `json:"tags"`
	Latest   string   `json:"latest,omitempty"`
	NextPage int      `json:"next_page,omitempty"`
}

type PreflightDeps struct {
	SharedLib string   `json:"shared_lib"`
	Packages  []string `json:"packages,omitempty"`
	Manager   string   `json:"manager,omitempty"`
	Installed bool     `json:"installed"`
}

type Preflight struct {
	CurrentTag   string         `json:"current_tag,omitempty"`
	Tag          string         `json:"tag"`
	Version      string         `json:"version,omitempty"`
	Runtime      string         `json:"runtime,omitempty"`
	OS           string         `json:"os,omitempty"`
	Arch         string         `json:"arch,omitempty"`
	Symbol       string         `json:"symbol,omitempty"`
	AssetSize    int64          `json:"asset_size,omitempty"`
	AssetSHA256  string         `json:"asset_sha256,omitempty"`
	RuntimeDeps  *PreflightDeps `json:"runtime_deps,omitempty"`
	Confirmation string         `json:"confirmation,omitempty"`
	Reason       string         `json:"reason,omitempty"`
	Build        *BuildStatus   `json:"build,omitempty"`
}

type Result struct {
	PreviousTag string `json:"previous_tag,omitempty"`
	State       string `json:"state"`
	Message     string `json:"message,omitempty"`
	AssetSHA256 string `json:"asset_sha256,omitempty"`
	Version     string `json:"version,omitempty"`
}

func WithDefaultCatalogValidity(raw []byte, now time.Time) ([]byte, error) {
	var catalog Catalog
	if err := update.Decode(bytes.NewReader(raw), &catalog); err != nil {
		return nil, fmt.Errorf("无效的模块目录 JSON")
	}
	if !catalog.IssuedAt.IsZero() && !catalog.ExpiresAt.IsZero() {
		return raw, nil
	}
	if catalog.IssuedAt.IsZero() {
		catalog.IssuedAt = now.UTC().Truncate(time.Second)
	}
	if catalog.ExpiresAt.IsZero() {
		catalog.ExpiresAt = catalog.IssuedAt.Add(CatalogLifetime)
	}
	return json.MarshalIndent(catalog, "", "  ")
}
