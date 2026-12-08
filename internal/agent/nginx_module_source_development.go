//go:build module_dev

package agent

import (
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
		return parseTestStoreSource(os.Getenv("NXPANEL_MODULE_TEST_STORE"), os.Getenv("NXPANEL_MODULE_TEST_ROOT_KEY"), os.Getenv("NXPANEL_MODULE_BUILD_TOKEN"), inModuleContainer())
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

func parseTestStoreSource(storeURL, rootKey, buildToken string, container bool) moduleSource {
	if storeURL == "" && rootKey == "" {
		return moduleSource{}
	}
	source := moduleSource{test: true, buildToken: buildToken}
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
