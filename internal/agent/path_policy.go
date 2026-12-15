// agent 包 — 路径安全策略
//
// 定义 agent 允许操作的目录白名单。
// 所有文件写操作的目标路径必须在这些目录内。
//
// 白名单由三部分合并组成：
//  1. 配置驱动路径（自动跟随用户安装位置）：PanelDir、DataDir、ConfPath 父目录、LogDir
//  2. 配置中的站点根目录和日志目录前缀
//  3. 用户追加路径（config.yaml 中的 agent.allowed_roots）
package agent

import (
	"errors"
	"os"
	"path/filepath"
	"strings"

	"github.com/luoye663/nxpanel/internal/app"
	"github.com/luoye663/nxpanel/internal/security"
)

// hardcodedSystemRoots 返回不依赖面板安装位置的最小通用网站根目录。
func hardcodedSystemRoots() []string {
	return []string{
		"/www/wwwroot",
		"/var/www",
	}
}

// DefaultAllowedRoots 返回默认的允许目录列表
// 保留此函数以向后兼容现有测试
func DefaultAllowedRoots() []string {
	return append(
		[]string{
			"/opt/nxpanel/nginx",
		},
		hardcodedSystemRoots()...,
	)
}

// NewPathPolicyFromConfig 从配置构建路径策略
//
// 白名单由四部分合并组成：
//  1. 配置驱动路径：PanelDir、DataDir、ConfPath 父目录、LogDir（自动跟随用户安装位置）
//  2. 配置中的站点根目录和日志目录前缀
//  3. 最小通用网站根目录：/www/wwwroot、/var/www
//  4. 用户追加路径：cfg.Agent.AllowedRoots（可选）
func NewPathPolicyFromConfig(cfg *app.Config) *PathPolicy {
	policy := NewPathPolicy(app.BuildAllowedPathRoots(cfg))
	policy.setProtected(os.Getenv("NXPANEL_UPDATE_HOME"))
	return policy
}

type cachedRoot struct {
	raw      string
	resolved string // 非空表示构造时该目录已存在且已解析出真实路径，可直接复用
}

// PathPolicy 路径安全策略
type PathPolicy struct {
	roots           []string
	cachedRoots     []cachedRoot
	protected       string
	protectedCached cachedRoot
	moduleCached    [2]cachedRoot
}

func makeCachedRoot(raw string) cachedRoot {
	if raw == "" {
		return cachedRoot{}
	}
	cr := cachedRoot{raw: raw}
	if filepath.IsAbs(raw) {
		if realPath, err := filepath.EvalSymlinks(filepath.Clean(raw)); err == nil {
			cr.resolved = filepath.Clean(realPath)
		}
	}
	return cr
}

func (c cachedRoot) resolve() (string, error) {
	if c.resolved != "" {
		return c.resolved, nil
	}
	return security.ResolveAllowedRoot(c.raw)
}

func (p *PathPolicy) setProtected(dir string) {
	p.protected = dir
	p.protectedCached = makeCachedRoot(dir)
}

// Roots 返回当前生效的允许目录列表（只读副本）
func (p *PathPolicy) Roots() []string {
	out := make([]string, len(p.roots))
	copy(out, p.roots)
	return out
}

// NewPathPolicy 创建路径安全策略
func NewPathPolicy(roots []string) *PathPolicy {
	cached := make([]cachedRoot, len(roots))
	for i, root := range roots {
		cached[i] = makeCachedRoot(root)
	}
	return &PathPolicy{
		roots:       roots,
		cachedRoots: cached,
		moduleCached: [2]cachedRoot{
			makeCachedRoot(moduleStateDir),
			makeCachedRoot(moduleTestStateDir),
		},
	}
}

// NewDefaultPathPolicy 创建使用默认允许目录的策略
func NewDefaultPathPolicy() *PathPolicy {
	return NewPathPolicy(DefaultAllowedRoots())
}

// Validate 检查路径是否在允许的目录内
// 返回清理后的路径和错误
func (p *PathPolicy) Validate(path string) (string, error) {
	return p.validateWithExtraRoot(path, "")
}

// ValidateWithin 同时校验目标路径处于 extraRootReal（若非空）及白名单策略内，
// 避免归档解压逐条构造临时 PathPolicy 重复执行 EvalSymlinks。
func (p *PathPolicy) ValidateWithin(path, extraRootReal string) (string, error) {
	return p.validateWithExtraRoot(path, extraRootReal)
}

func (p *PathPolicy) validateWithExtraRoot(path, extraRootReal string) (string, error) {
	// 先做一次基础校验和真实路径解析，避免对同一目标路径重复执行 7 次 EvalSymlinks。
	clean := filepath.Clean(path)
	resolvedClean, realPath, resolveErr := security.ResolvePath(path)

	for _, mod := range p.moduleCached {
		protected := mod.raw
		if clean == "/" || clean == protected || strings.HasPrefix(clean, protected+"/") || strings.HasPrefix(protected, clean+"/") {
			return "", errors.New("模块系统目录不允许通过文件管理访问")
		}
		if resolveErr == nil {
			if modReal, err := mod.resolve(); err == nil {
				if security.IsWithinRealRoot(realPath, modReal) || security.IsWithinRealRoot(modReal, realPath) {
					return "", errors.New("模块系统目录不允许通过文件管理访问")
				}
			}
		}
	}
	if p.protected != "" {
		protected := p.protected
		if clean == "/" || clean == protected || strings.HasPrefix(clean, protected+"/") || strings.HasPrefix(protected, clean+"/") {
			return "", errors.New("更新程序目录不允许通过文件管理访问")
		}
		if resolveErr == nil {
			if protReal, err := p.protectedCached.resolve(); err == nil {
				if security.IsWithinRealRoot(realPath, protReal) || security.IsWithinRealRoot(protReal, realPath) {
					return "", errors.New("更新程序目录不允许通过文件管理访问")
				}
			}
		}
	}
	if resolveErr != nil {
		return "", resolveErr
	}
	if extraRootReal != "" && !security.IsWithinRealRoot(realPath, extraRootReal) {
		return "", errors.New("路径不在允许的目录范围内")
	}
	for _, root := range p.cachedRoots {
		rootReal, err := root.resolve()
		if err != nil {
			continue
		}
		if security.IsWithinRealRoot(realPath, rootReal) {
			return resolvedClean, nil
		}
	}
	return "", errors.New("路径不在允许的目录范围内")
}

// ValidateSymlinkTarget 检查符号链接目标是否安全
// 相对目标路径基于链接所在目录解析后，也必须在允许范围内
func (p *PathPolicy) ValidateSymlinkTarget(linkPath, target string) error {
	// 如果是绝对路径，直接验证
	if filepath.IsAbs(target) {
		_, err := p.Validate(target)
		return err
	}

	// 相对路径：基于链接所在目录解析后验证
	linkDir := filepath.Dir(linkPath)
	resolved := filepath.Clean(filepath.Join(linkDir, target))

	// 检查解析后的路径是否在允许范围内
	_, err := p.Validate(resolved)
	return err
}
