package agent

import (
	"bytes"
	"context"
	"crypto/ed25519"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"time"

	"github.com/luoye663/nxpanel/internal/nginxmodule"
	"github.com/luoye663/nxpanel/internal/trust"
	"github.com/luoye663/nxpanel/internal/update"
)

const moduleStateDir = "/var/lib/nxpanel-nginx-modules"
const moduleTestStateDir = moduleStateDir + "-test"

type moduleFeed struct {
	catalog      nginxmodule.Catalog
	catalogFloor nginxmodule.Floor
	policy       trust.Policy
	trustFloor   trust.Floor
	fetched      time.Time
	failedAt     time.Time
	fetchErr     error
}

func (feed moduleFeed) module(id string) (nginxmodule.CatalogModule, bool) {
	return feed.catalog.Module(id)
}

type moduleFeedSnapshot struct {
	Trust        []byte            `json:"trust,omitempty"`
	TrustSig     []byte            `json:"trust_sig,omitempty"`
	TrustFloor   trust.Floor       `json:"trust_floor,omitempty"`
	Catalog      []byte            `json:"catalog"`
	CatalogSig   []byte            `json:"catalog_sig"`
	CatalogFloor nginxmodule.Floor `json:"catalog_floor"`
}

type moduleSource struct {
	test       bool
	fixture    bool
	base       string
	rootKey    string
	keys       map[string]ed25519.PublicKey
	err        error
	buildToken string
}

func (source moduleSource) effectiveRootKey() string {
	if source.rootKey != "" {
		return source.rootKey
	}
	return trust.RootPublicKey
}

func (source moduleSource) stateDir() string {
	if source.test {
		return moduleTestStateDir
	}
	return moduleStateDir
}

func (source moduleSource) fetch(ctx context.Context, name string, limit int64) ([]byte, error) {
	if source.err != nil {
		return nil, source.err
	}
	if source.base == "" {
		return nil, fmt.Errorf("未配置官方模块服务地址")
	}
	return fetchModuleResource(ctx, moduleCatalogClient, source.base+name, "模块服务", limit)
}

var errModuleResourceNotFound = errors.New("模块资源不存在（HTTP 404）")

func fetchModuleResource(ctx context.Context, client *http.Client, address, label string, limit int64) ([]byte, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, address, nil)
	if err != nil {
		return nil, err
	}
	resp, err := client.Do(req)
	if err != nil {
		return nil, fmt.Errorf("无法访问%s", label)
	}
	defer resp.Body.Close()
	if resp.StatusCode == http.StatusNotFound {
		return nil, fmt.Errorf("%s：%w", label, errModuleResourceNotFound)
	}
	if resp.StatusCode != http.StatusOK || resp.ContentLength > limit {
		return nil, fmt.Errorf("%s资源不可用或超出大小限制（HTTP %d）", label, resp.StatusCode)
	}
	return readModuleBytes(resp.Body, limit)
}

var moduleCatalogClient = &http.Client{
	Timeout: 12 * time.Second,
	Transport: &http.Transport{
		MaxResponseHeaderBytes: 64 << 10,
		DisableCompression:     true,
		MaxIdleConns:           4,
		IdleConnTimeout:        30 * time.Second,
	},
	CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
}

func (s *Server) cachedModuleFeed() moduleFeed {
	feed, err := s.moduleSource.savedIndex()
	if err != nil {
		return moduleFeed{}
	}
	return feed
}

func readModuleBytes(reader io.Reader, limit int64) ([]byte, error) {
	data, err := io.ReadAll(io.LimitReader(reader, limit+1))
	if err != nil {
		return nil, err
	}
	if int64(len(data)) > limit {
		return nil, fmt.Errorf("文件超出模块管理读取限制")
	}
	return data, nil
}

func modulePrivateDir(path string, create bool) error {
	if !create {
		if _, err := os.Lstat(path); err != nil {
			return err
		}
	}
	parent := filepath.Dir(path)
	if actual, err := trustedRuntimeDir(parent); err != nil || actual != parent {
		return fmt.Errorf("模块存储父目录不可信")
	}
	if create {
		if err := os.Mkdir(path, 0700); err != nil && !os.IsExist(err) {
			return err
		}
	}
	info, err := os.Lstat(path)
	if err != nil {
		return err
	}
	if !info.IsDir() || !runtimeOwned(info) || info.Mode().Perm() != 0700 {
		return fmt.Errorf("模块存储必须为私有目录: %s", path)
	}
	return nil
}

func readModuleState(path string, limit int64, target any) error {
	file, err := openRuntimeRegular(path)
	if err != nil {
		return err
	}
	defer file.Close()
	data, err := readModuleBytes(file, limit)
	if err != nil {
		return err
	}
	return update.Decode(bytes.NewReader(data), target)
}

func writeModuleState(path string, value any) error {
	data, err := json.Marshal(value)
	if err != nil {
		return err
	}
	return writeFileAtomic(path, data, 0600)
}

func (s *Server) loadModuleFeed(ctx context.Context, fresh bool) (_ moduleFeed, loadErr error) {
	source := s.moduleSource
	if source.err != nil {
		return moduleFeed{}, source.err
	}
	now := time.Now()
	if !fresh && s.moduleFeed.fetchErr != nil && time.Since(s.moduleFeed.failedAt) < 10*time.Second {
		return moduleFeed{}, s.moduleFeed.fetchErr
	}
	if !fresh && s.moduleFeed.fetchErr == nil && time.Since(s.moduleFeed.fetched) < 2*time.Minute &&
		s.moduleFeed.catalog.RequireCurrent(now) == nil &&
		(source.fixture || s.moduleFeed.policy.RequireCurrent(now) == nil) {
		return s.moduleFeed, nil
	}
	defer func() {
		if loadErr != nil {
			s.moduleFeed.failedAt, s.moduleFeed.fetchErr = time.Now(), loadErr
		}
	}()
	if err := modulePrivateDir(source.stateDir(), true); err != nil {
		return moduleFeed{}, err
	}
	previous, err := source.readIndexSnapshot()
	if err != nil && !os.IsNotExist(err) {
		return moduleFeed{}, err
	}
	var snapshot moduleFeedSnapshot
	if !source.fixture {
		trustRaw, err := source.fetch(ctx, trust.Name, trust.MaxPolicy)
		if err != nil {
			return moduleFeed{}, err
		}
		trustSig, err := source.fetch(ctx, trust.Signature, trust.MaxSig)
		if err != nil {
			return moduleFeed{}, err
		}
		snapshot.Trust, snapshot.TrustSig = trustRaw, trustSig
	}
	catalogRaw, err := source.fetch(ctx, nginxmodule.CatalogName, nginxmodule.MaxCatalog)
	if err != nil {
		return moduleFeed{}, err
	}
	catalogSig, err := source.fetch(ctx, nginxmodule.CatalogSigName, nginxmodule.MaxSig)
	if err != nil {
		return moduleFeed{}, err
	}
	snapshot.Catalog, snapshot.CatalogSig = catalogRaw, catalogSig

	feed, err := source.verifySnapshot(snapshot, previous.TrustFloor, previous.CatalogFloor, now)
	if err != nil {
		return moduleFeed{}, err
	}
	snapshot.TrustFloor = feed.trustFloor
	snapshot.CatalogFloor = feed.catalogFloor
	if previous.TrustFloor != feed.trustFloor || previous.CatalogFloor != feed.catalogFloor ||
		!bytes.Equal(previous.TrustSig, snapshot.TrustSig) || !bytes.Equal(previous.CatalogSig, snapshot.CatalogSig) {
		if err := writeModuleState(source.indexStatePath(), snapshot); err != nil {
			return moduleFeed{}, err
		}
	}
	if !source.fixture {
		if err := feed.policy.RequireCurrent(now); err != nil {
			return moduleFeed{}, err
		}
	}
	if err := feed.catalog.RequireCurrent(now); err != nil {
		return moduleFeed{}, err
	}
	feed.fetched = time.Now()
	s.moduleFeed = feed
	return s.moduleFeed, nil
}

func (source moduleSource) indexStatePath() string {
	name := "catalog-snapshot.json"
	if source.fixture {
		name = "fixture-catalog-snapshot.json"
	}
	return filepath.Join(source.stateDir(), name)
}

func (source moduleSource) savedIndex() (moduleFeed, error) {
	snapshot, err := source.readIndexSnapshot()
	if err != nil {
		return moduleFeed{}, err
	}
	return source.verifySnapshot(snapshot, snapshot.TrustFloor, snapshot.CatalogFloor, time.Now())
}

func (source moduleSource) readIndexSnapshot() (moduleFeedSnapshot, error) {
	var snapshot moduleFeedSnapshot
	if err := modulePrivateDir(source.stateDir(), false); err != nil {
		return snapshot, err
	}
	limit := int64(2 * (trust.MaxPolicy + trust.MaxSig + nginxmodule.MaxCatalog + nginxmodule.MaxSig))
	if err := readModuleState(source.indexStatePath(), limit, &snapshot); err != nil {
		return snapshot, err
	}
	verified, err := source.verifySnapshot(snapshot, snapshot.TrustFloor, snapshot.CatalogFloor, time.Now())
	if err != nil || verified.trustFloor != snapshot.TrustFloor || verified.catalogFloor != snapshot.CatalogFloor {
		return snapshot, fmt.Errorf("本地模块目录版本记录不可核验")
	}
	return snapshot, nil
}

func (source moduleSource) verifySnapshot(snapshot moduleFeedSnapshot, trustFloor trust.Floor, catalogFloor nginxmodule.Floor, now time.Time) (moduleFeed, error) {
	if source.fixture {
		catalog, nextCatalog, err := nginxmodule.VerifyCatalog(snapshot.Catalog, snapshot.CatalogSig, source.keys, catalogFloor, now, true)
		return moduleFeed{catalog: catalog, catalogFloor: nextCatalog}, err
	}
	signed := trust.Signed{Policy: snapshot.Trust, Signature: snapshot.TrustSig}
	policy, nextTrust, err := signed.Verify(source.effectiveRootKey(), trustFloor, now)
	if err != nil {
		return moduleFeed{}, err
	}
	catalogKeys, err := trust.Keys(policy.Catalog)
	if err != nil || len(catalogKeys) == 0 {
		return moduleFeed{}, fmt.Errorf("授权清单未配置模块目录签名公钥")
	}
	catalog, nextCatalog, err := nginxmodule.VerifyCatalog(snapshot.Catalog, snapshot.CatalogSig, catalogKeys, catalogFloor, now, false)
	if err != nil {
		return moduleFeed{}, err
	}
	return moduleFeed{
		catalog:      catalog,
		catalogFloor: nextCatalog,
		policy:       policy,
		trustFloor:   nextTrust,
	}, nil
}

func moduleAssetMatches(body []byte, asset nginxmodule.Asset) bool {
	return int64(len(body)) == asset.Size && fmt.Sprintf("%x", sha256.Sum256(body)) == asset.SHA256
}
