//go:build module_dev

package agent

import (
	"bytes"
	"context"
	"fmt"
	"net/netip"
	"net/url"
	"os"
	"strconv"
	"strings"

	"github.com/luoye663/nxpanel/internal/nginxmodule"
	"github.com/luoye663/nxpanel/internal/trust"
)

func configuredModuleSource() moduleSource {
	if os.Getenv("NXPANEL_MODULE_TEST_STORE") != "" || os.Getenv("NXPANEL_MODULE_TEST_ROOT_KEY") != "" {
		return parseTestStoreSource(os.Getenv("NXPANEL_MODULE_TEST_STORE"), os.Getenv("NXPANEL_MODULE_TEST_ROOT_KEY"), inModuleContainer())
	}
	if os.Getenv("NXPANEL_MODULE_TEST_FEED") != "" || os.Getenv("NXPANEL_MODULE_TEST_KEYS") != "" {
		return parseModuleSource(os.Getenv("NXPANEL_MODULE_TEST_FEED"), os.Getenv("NXPANEL_MODULE_TEST_KEYS"), inModuleContainer())
	}
	return officialModuleSource()
}

func validTestHost(address *url.URL, container bool) error {
	host := address.Hostname()
	ip, ipErr := netip.ParseAddr(host)
	if ipErr != nil || ip.Zone() != "" || !ip.IsLoopback() {
		if !container || host != "module-feed" {
			return fmt.Errorf("测试源只允许回环 IP 或 Docker 测试网络的 module-feed")
		}
	}
	if port := address.Port(); port != "" {
		number, err := strconv.ParseUint(port, 10, 16)
		if err != nil || number == 0 {
			return fmt.Errorf("测试源端口无效")
		}
	}
	return nil
}

func parseTestStoreSource(storeURL, rootKey string, container bool) moduleSource {
	if storeURL == "" && rootKey == "" {
		return moduleSource{}
	}
	source := moduleSource{test: true}
	if storeURL == "" || rootKey == "" {
		source.err = fmt.Errorf("本地模块服务测试须同时配置 NXPANEL_MODULE_TEST_STORE 和 NXPANEL_MODULE_TEST_ROOT_KEY")
		return source
	}
	address, err := url.Parse(storeURL)
	if err != nil || (address.Scheme != "http" && address.Scheme != "https") || address.User != nil || address.RawQuery != "" || address.ForceQuery || address.Fragment != "" || address.RawPath != "" || (address.Path != "" && address.Path != "/") {
		source.err = fmt.Errorf("本地模块服务地址必须是回环 HTTP(S) 源站地址")
		return source
	}
	if err := validTestHost(address, container); err != nil {
		source.err = err
		return source
	}
	if _, err := nginxmodule.Keys(rootKey, trust.RootPublicKey); err != nil {
		source.err = err
		return source
	}
	source.rootKey = strings.TrimSpace(rootKey)
	source.base = strings.TrimSuffix(address.String(), "/") + nginxmodule.StorePath
	return source
}

func parseModuleSource(feed, keys string, container bool) moduleSource {
	if feed == "" && keys == "" {
		return moduleSource{}
	}
	source := moduleSource{test: true, fixture: true}
	if feed == "" || keys == "" {
		source.err = fmt.Errorf("本地模块测试源须同时配置 NXPANEL_MODULE_TEST_FEED 和 NXPANEL_MODULE_TEST_KEYS")
		return source
	}
	address, err := url.Parse(feed)
	if err != nil || address.Scheme != "http" && address.Scheme != "https" || address.User != nil || address.RawQuery != "" || address.ForceQuery || address.Fragment != "" || address.RawPath != "" ||
		!strings.HasSuffix(address.Path, "/"+nginxmodule.CatalogName) || strings.ContainsAny(address.Path, "\\\t\r\n") || strings.Contains(address.Path, "/../") || strings.Contains(address.Path, "/./") {
		source.err = fmt.Errorf("测试源须为本地 HTTP(S) 的完整模块目录 URL")
		return source
	}
	if err := validTestHost(address, container); err != nil {
		source.err = err
		return source
	}
	source.keys, source.err = nginxmodule.Keys(keys, trust.RootPublicKey)
	if source.err == nil {
		address.Path = strings.TrimSuffix(address.Path, nginxmodule.CatalogName)
		source.base = address.String()
	}
	return source
}

// devCrossSourceManaged 仅在非生产（module_dev）构建下生效：
// 当当前 Agent 使用正式源、而 nginx.conf 仍引用本地测试源目录且存在已安装测试模块时，
// 允许以只读识别与卸载的方式清理测试源模块（禁止混源安装或切换）。
func devCrossSourceManaged(source moduleSource, instance moduleRuntime) (map[string]managedModule, moduleSource, bool) {
	if source.test {
		return nil, source, false
	}
	testSource := moduleSource{test: true}
	if bytes.Count(instance.conf, []byte(moduleIncludeMark)) != 1 || !bytes.HasPrefix(instance.conf, []byte(testSource.includeBlock())) {
		return nil, source, false
	}
	managed, err := testSource.managedModules(instance)
	if err != nil || len(managed) == 0 {
		return nil, source, false
	}
	return managed, testSource, true
}

// devFallbackUninstallOffer 仅在非生产（module_dev）构建下对非 fixture 测试源生效：
// 当开发测试密钥被删除、轮换或跨源切换导致无法核验离线卸载凭据时，
// 仍严格校验托管片段与磁盘 .so 的 SHA-256 对应关系，仅放行卸载操作（不放行版本切换）。
func devFallbackUninstallOffer(ctx context.Context, source moduleSource, offer *moduleOffer, target nginxmodule.Target, originalErr error) (string, error) {
	if !source.test || source.fixture || offer == nil || offer.managed.path == "" {
		return "", originalErr
	}
	digest, err := fingerprintModuleBinary(ctx, offer.managed.path)
	if err != nil {
		return "", originalErr
	}
	return buildDevFallbackUninstallOffer(source, offer, target, digest, originalErr)
}

func buildDevFallbackUninstallOffer(source moduleSource, offer *moduleOffer, target nginxmodule.Target, digest string, originalErr error) (string, error) {
	if !source.test || source.fixture || offer == nil || offer.managed.path == "" {
		return "", originalErr
	}
	if !nginxmodule.ValidDigest(digest) || offer.managed.path != source.assetPath(offer.module.ID, digest) {
		return "", originalErr
	}
	offer.asset = nginxmodule.Asset{
		Module:  offer.module.ID,
		Version: "测试源（未核验）",
		SHA256:  digest,
		Target:  target,
	}
	offer.target = target
	offer.path = offer.managed.path
	offer.identity = "dev-uninstall " + offer.module.ID + " " + digest + " " + offer.managed.identity()
	return fmt.Sprintf("非生产模式：测试源凭据或密钥不可核验（%s），当前仅允许卸载", originalErr.Error()), nil
}
