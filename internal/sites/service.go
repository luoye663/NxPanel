package sites

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"log/slog"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"github.com/luoye663/nxpanel/internal/agentclient"
	"github.com/luoye663/nxpanel/internal/app"
	"github.com/luoye663/nxpanel/internal/db/repo"
	"github.com/luoye663/nxpanel/internal/nginx"
	"github.com/luoye663/nxpanel/internal/nginxchange"
	"github.com/luoye663/nxpanel/internal/nginxpatch"
	"github.com/luoye663/nxpanel/internal/parser"
	"github.com/luoye663/nxpanel/internal/sitequery"
)

type Service struct {
	prepareAccessPolicyCreate func(*repo.Site, []agentclient.FileChangeRequest) ([]agentclient.FileChangeRequest, error)
	finishAccessPolicyCreate  func(string) error
	deleteAccessPolicyFiles   func(string) []agentclient.FileChangeRequest
	db                        *sql.DB
	siteRepo                  *repo.SiteRepo
	proxyRepo                 *repo.ProxyRepo
	sslRepo                   *repo.SSLRepo
	rewriteRepo               *repo.RewriteRepo
	opRepo                    *repo.OperationRepo
	agent                     *agentclient.Client
	cfg                       *app.Config
	settingsSvc               SettingsServiceProvider

	// rootsFn 返回 Agent 当前的有效白名单根目录，默认走 agent.FilesRoots。
	// 可在测试中注入以便脱离真实 Agent。
	rootsFn func(ctx context.Context) ([]string, error)
}

type SettingsServiceProvider interface {
	GetDefaultPageTemplate(pageType string) string
}

func NewService(
	db *sql.DB,
	siteRepo *repo.SiteRepo,
	proxyRepo *repo.ProxyRepo,
	sslRepo *repo.SSLRepo,
	rewriteRepo *repo.RewriteRepo,
	opRepo *repo.OperationRepo,
	agent *agentclient.Client,
	cfg *app.Config,
) *Service {
	svc := &Service{
		db:          db,
		siteRepo:    siteRepo,
		proxyRepo:   proxyRepo,
		sslRepo:     sslRepo,
		rewriteRepo: rewriteRepo,
		opRepo:      opRepo,
		agent:       agent,
		cfg:         cfg,
	}
	svc.rootsFn = func(ctx context.Context) ([]string, error) {
		resp, err := svc.agent.FilesRoots(ctx)
		if err != nil {
			return nil, err
		}
		return resp.Roots, nil
	}
	return svc
}

func (svc *Service) SetSettingsProvider(p SettingsServiceProvider) {
	svc.settingsSvc = p
}

// SetAccessPolicyHooks is configured once during dependency initialization.
func (svc *Service) SetAccessPolicyHooks(prepare func(*repo.Site, []agentclient.FileChangeRequest) ([]agentclient.FileChangeRequest, error), finish func(string) error, deleteFiles func(string) []agentclient.FileChangeRequest) {
	svc.prepareAccessPolicyCreate = prepare
	svc.finishAccessPolicyCreate = finish
	svc.deleteAccessPolicyFiles = deleteFiles
}

func (svc *Service) Create(ctx context.Context, req *CreateSiteRequest, requestID string) (*repo.Site, string, error) {
	if err := ValidateCreate(req); err != nil {
		return nil, "", app.NewAppError(app.ErrValidationFailed, err.Error(), nil)
	}

	primaryDomain := req.Bindings[0].Domain
	existing, err := svc.siteRepo.GetByPrimaryDomain(primaryDomain)
	if err != nil {
		return nil, "", app.NewAppError(app.ErrInternalError, err.Error(), nil)
	}
	if existing != nil {
		return nil, "", app.NewAppError(app.ErrConflict,
			fmt.Sprintf("域名 %s 已被站点 %s 使用", primaryDomain, existing.ID), nil)
	}

	siteID := app.NewSiteID()
	panelDir := svc.cfg.Nginx.PanelDir

	domains := make([]string, 0, len(req.Bindings))
	for _, b := range req.Bindings {
		domains = append(domains, b.Domain)
	}
	domainsJSON, _ := json.Marshal(domains)
	bindingsJSON, _ := json.Marshal(req.Bindings)

	status := "disabled"
	if req.EnableAfterCreate {
		status = "enabled"
	}

	site := &repo.Site{
		ID:               siteID,
		PrimaryDomain:    primaryDomain,
		DomainsJSON:      string(domainsJSON),
		BindingsJSON:     string(bindingsJSON),
		Status:           status,
		HTTPPort:         req.Bindings[0].Port,
		HTTPSPort:        443,
		RootPath:         req.RootPath,
		IndexFiles:       req.IndexFiles,
		AccessLogEnabled: req.AccessLogEnabled,
		AccessLogPath:    fmt.Sprintf("%s/%s.access.log", svc.cfg.Nginx.LogDir, primaryDomain),
		ErrorLogPath:     fmt.Sprintf("%s/%s.error.log", svc.cfg.Nginx.LogDir, primaryDomain),
		ConfigPath:       filepath.Join(panelDir, "sites-available", primaryDomain+".conf"),
		EnabledPath:      filepath.Join(panelDir, "sites-enabled", primaryDomain+".conf"),
		RewritePath:      filepath.Join(panelDir, "rewrite", primaryDomain+".conf"),
		AccessLimitPath:  filepath.Join(panelDir, "access-limit", primaryDomain+".conf"),
		HotlinkPath:      filepath.Join(panelDir, "hotlink", primaryDomain+".conf"),
		MarkerVersion:    1,
	}

	serverNames := strings.Join(domains, " ")
	renderData := &nginx.RenderData{
		SiteID:           siteID,
		PrimaryDomain:    primaryDomain,
		ServerNames:      serverNames,
		HTTPPort:         req.Bindings[0].Port,
		Bindings:         req.Bindings,
		RootPath:         req.RootPath,
		IndexFiles:       req.IndexFiles,
		AccessLogEnabled: req.AccessLogEnabled,
		AccessLogPath:    site.AccessLogPath,
		ErrorLogPath:     site.ErrorLogPath,
		RewritePath:      site.RewritePath,
		AccessLimitPath:  site.AccessLimitPath,
		HotlinkPath:      site.HotlinkPath,
		Document: nginx.DocumentData{
			AutoindexEnabled:   site.AutoindexEnabled,
			AutoindexExactSize: site.AutoindexExactSize,
			AutoindexLocaltime: site.AutoindexLocaltime,
			AutoindexFormat:    site.AutoindexFormat,
			ErrorPage404:       site.ErrorPage404,
			ErrorPage403:       site.ErrorPage403,
		},
	}
	configContent, err := nginx.Render(renderData)
	if err != nil {
		return nil, "", app.NewAppError(app.ErrInternalError, "渲染配置失败: "+err.Error(), nil)
	}

	opID := app.NewOperationID()

	op := nginxchange.Pending(opID, "site.create", "site", siteID, requestID, fmt.Sprintf("创建网站 %s", primaryDomain))
	if err := svc.opRepo.Create(op); err != nil {
		slog.Error("创建操作记录失败", "error", err)
	}

	changes := []agentclient.FileChangeRequest{
		{
			Type: "mkdir",
			Path: svc.cfg.Nginx.LogDir,
			Perm: 0755,
		},
		nginxchange.Write(site.ConfigPath, []byte(configContent), 0644),
		nginxchange.Write(site.RewritePath, []byte(""), 0644),
		nginxchange.Write(site.HotlinkPath, []byte("# generated by nxpanel\n"), 0644),
		nginxchange.Write(site.AccessLimitPath, []byte(""), 0644),
	}

	if req.EnableAfterCreate {
		changes = append(changes, agentclient.FileChangeRequest{
			Type:   "symlink",
			Path:   site.EnabledPath,
			Target: "../sites-available/" + primaryDomain + ".conf",
		})
	}

	if req.CreateRoot {
		changes = append(changes, agentclient.FileChangeRequest{
			Type: "mkdir",
			Path: req.RootPath,
			Perm: 0755,
		})
		// 设置网站目录所属用户为 web_user（agent 端从配置解析）
		changes = append(changes, agentclient.FileChangeRequest{
			Type: "chown",
			Path: req.RootPath,
		})
		if req.CreateIndex {
			indexContent := svc.renderDefaultPage("new_site", primaryDomain)
			indexPath := filepath.Join(req.RootPath, "index.html")
			changes = append(changes, nginxchange.Write(indexPath, []byte(indexContent), 0644))
			changes = append(changes, agentclient.FileChangeRequest{
				Type: "chown",
				Path: indexPath,
			})

			if page404 := svc.renderDefaultPage("404", primaryDomain); page404 != "" {
				p404Path := filepath.Join(req.RootPath, "404.html")
				changes = append(changes, nginxchange.Write(p404Path, []byte(page404), 0644))
				changes = append(changes, agentclient.FileChangeRequest{
					Type: "chown",
					Path: p404Path,
				})
			}
		}
	}

	if svc.prepareAccessPolicyCreate != nil {
		changes, err = svc.prepareAccessPolicyCreate(site, changes)
		if err != nil {
			_ = svc.opRepo.UpdateError(opID, "failed", app.ErrInternalError, err.Error(), "")
			return nil, "", app.NewAppError(app.ErrInternalError, "初始化访问策略失败: "+err.Error(), nil)
		}
	}

	if err := nginxchange.Apply(ctx, svc.agent, svc.opRepo, opID, changes, req.EnableAfterCreate, "文件事务失败: "); err != nil {
		return nil, "", err
	}

	if err := svc.siteRepo.Create(site); err != nil {
		slog.Error("创建站点数据库记录失败", "error", err)
		_ = svc.opRepo.UpdateError(opID, "failed", app.ErrInternalError, err.Error(), "")
		return nil, "", app.NewAppError(app.ErrInternalError, "创建站点失败: "+err.Error(), nil)
	}

	if svc.finishAccessPolicyCreate != nil {
		if err := svc.finishAccessPolicyCreate(site.ID); err != nil {
			_ = svc.opRepo.UpdateError(opID, "failed", app.ErrInternalError, err.Error(), "")
			return nil, "", app.NewAppError(app.ErrInternalError, "站点配置已创建，但访问策略元数据初始化失败，请检查后同步: "+err.Error(), nil)
		}
	}

	_ = svc.opRepo.UpdateStatus(opID, "success")

	return site, opID, nil
}

func (svc *Service) UpdateDocument(ctx context.Context, siteID string, req *UpdateSiteDocumentRequest, requestID string) (*repo.Site, string, error) {
	indexFiles, err := ValidateDocument(req)
	if err != nil {
		return nil, "", app.NewAppError(app.ErrValidationFailed, err.Error(), nil)
	}

	site, err := sitequery.Require(svc.siteRepo, siteID)
	if err != nil {
		return nil, "", err
	}

	currentContent, currentHash, err := svc.agent.ReadFile(ctx, site.ConfigPath)
	if err != nil {
		return nil, "", app.NewAppError(app.ErrAgentUnavailable, "读取配置文件失败: "+err.Error(), nil)
	}
	if req.ExpectedFileHash != "" && currentHash != req.ExpectedFileHash {
		return nil, "", app.NewAppError(app.ErrConfigDrifted, "配置文件已被外部修改，请刷新后重试", nil)
	}
	status := nginx.ValidateRequiredMarkers(currentContent, []string{nginx.MarkerNameRoot, nginx.MarkerNameDocument})
	if !status.Valid {
		return nil, "", app.NewAppError(app.ErrValidationFailed,
			fmt.Sprintf("配置文件缺少文档增强标识块: missing=%v duplicated=%v", status.Missing, status.Duplicated), nil)
	}

	site.IndexFiles = indexFiles
	site.AutoindexEnabled = req.AutoindexEnabled
	site.AutoindexExactSize = req.AutoindexExactSize
	site.AutoindexLocaltime = req.AutoindexLocaltime
	site.AutoindexFormat = req.AutoindexFormat
	site.ErrorPage404 = strings.TrimSpace(req.ErrorPage404)
	site.ErrorPage403 = strings.TrimSpace(req.ErrorPage403)

	patched, err := nginx.ApplyMarkerPatches(currentContent, []nginx.BlockPatch{
		{Name: nginx.MarkerNameRoot, Body: []byte(nginx.BuildRootBlock(site.RootPath, site.IndexFiles))},
		{Name: nginx.MarkerNameDocument, Body: []byte(nginx.BuildDocumentBlock(nginx.DocumentData{
			AutoindexEnabled:   site.AutoindexEnabled,
			AutoindexExactSize: site.AutoindexExactSize,
			AutoindexLocaltime: site.AutoindexLocaltime,
			AutoindexFormat:    site.AutoindexFormat,
			ErrorPage404:       site.ErrorPage404,
			ErrorPage403:       site.ErrorPage403,
		}))},
	})
	if err != nil {
		return nil, "", app.NewAppError(app.ErrInternalError, "标识块替换失败: "+err.Error(), nil)
	}

	opID := app.NewOperationID()
	_ = svc.opRepo.Create(nginxchange.Pending(opID, "site.document.update", "site", siteID, requestID, fmt.Sprintf("更新网站 %s 文档增强配置", site.PrimaryDomain)))

	if err := nginxchange.Apply(ctx, svc.agent, svc.opRepo, opID, []agentclient.FileChangeRequest{nginxchange.Write(site.ConfigPath, patched, 0644)}, site.Status == "enabled", "文件事务失败: "); err != nil {
		return nil, "", err
	}

	_ = svc.siteRepo.Update(site)
	_ = svc.opRepo.UpdateStatus(opID, "success")
	return site, opID, nil
}

func (svc *Service) List(page, pageSize int, keyword, status string) ([]*repo.Site, int, error) {
	if page < 1 {
		page = 1
	}
	if pageSize < 1 || pageSize > 100 {
		pageSize = 20
	}
	return svc.siteRepo.List(page, pageSize, keyword, status)
}

// RootPath 仅查询文件浏览的初始目录，避免额外加载代理和证书。沿用查询失败时返回空路径的约定。
func (svc *Service) RootPath(ctx context.Context, siteID string) string {
	path, err := svc.siteRepo.RootPath(ctx, siteID)
	if err != nil {
		return ""
	}
	return path
}

func (svc *Service) Get(siteID string) (*repo.Site, *repo.SiteProxy, *repo.SiteSSL, error) {
	site, err := sitequery.Require(svc.siteRepo, siteID)
	if err != nil {
		return nil, nil, nil, err
	}

	proxy, _ := svc.proxyRepo.GetBySiteID(siteID)
	ssl, _ := svc.sslRepo.GetBySiteID(siteID)

	return site, proxy, ssl, nil
}

func (svc *Service) ImportWarnings(ctx context.Context, site *repo.Site) []string {
	if site == nil || site.ConfigPath != site.EnabledPath {
		return nil
	}
	return importWarningsForPaths(svc.agentRoots(ctx), site.ConfigPath, site.RootPath, site.AccessLogPath, site.ErrorLogPath)
}

// RefreshLogPaths reads the config file and re-extracts server-level
// access_log/error_log paths. If they differ from the DB values, the DB
// is updated. Returns the (possibly updated) site and whether a change
// was persisted. This keeps imported sites in sync when users edit
// config files externally.
func (svc *Service) RefreshLogPaths(ctx context.Context, site *repo.Site) (*repo.Site, bool) {
	if site == nil || site.ConfigPath == "" {
		return site, false
	}
	content, _, err := svc.agent.ReadFile(ctx, site.ConfigPath)
	if err != nil {
		return site, false
	}
	accessLog, errorLog, locateErr := nginxpatch.ServerLogPaths(string(content), site.PrimaryDomain)
	if locateErr != nil {
		return site, false
	}
	changed := false
	if accessLog != site.AccessLogPath {
		site.AccessLogPath = accessLog
		changed = true
	}
	if errorLog != site.ErrorLogPath {
		site.ErrorLogPath = errorLog
		changed = true
	}
	if changed {
		_ = svc.siteRepo.Update(site)
		slog.Info("导入站点日志路径已同步", "site_id", site.ID, "access_log", accessLog, "error_log", errorLog)
	}
	return site, changed
}

// agentRoots 返回用于校验导入站点路径的白名单根目录。
// 优先使用 Agent 的实时白名单（FilesRoots），确保与 Agent 实际授权一致；
// Agent 不可达时降级回 API 本地配置快照，保持保守的告警行为。
func (svc *Service) agentRoots(ctx context.Context) []string {
	if svc.rootsFn != nil {
		if roots, err := svc.rootsFn(ctx); err == nil && len(roots) > 0 {
			return roots
		}
	}
	return app.BuildAllowedPathRoots(svc.cfg)
}

func (svc *Service) Update(ctx context.Context, siteID string, req *UpdateSiteRequest, requestID string) (*repo.Site, string, error) {
	if err := ValidateUpdate(req); err != nil {
		return nil, "", app.NewAppError(app.ErrValidationFailed, err.Error(), nil)
	}

	site, err := sitequery.Require(svc.siteRepo, siteID)
	if err != nil {
		return nil, "", err
	}

	opID := app.NewOperationID()
	_ = svc.opRepo.Create(nginxchange.Pending(opID, "site.update", "site", siteID, requestID, fmt.Sprintf("修改网站 %s 基础配置", site.PrimaryDomain)))

	currentContent, currentHash, err := svc.agent.ReadFile(ctx, site.ConfigPath)
	if err != nil {
		return nil, "", app.NewAppError(app.ErrAgentUnavailable, "读取配置文件失败: "+err.Error(), nil)
	}

	if req.ExpectedFileHash != "" && currentHash != req.ExpectedFileHash {
		return nil, "", app.NewAppError(app.ErrConfigDrifted,
			"配置文件已被外部修改，请刷新后重试", nil)
	}

	requiredMarkers := []string{"SERVER-NAME", "LISTEN", "ROOT", "LOG"}
	status := nginx.ValidateRequiredMarkers(currentContent, requiredMarkers)
	if !status.Valid {
		return nil, "", app.NewAppError(app.ErrValidationFailed,
			fmt.Sprintf("配置文件缺少必要标识块: missing=%v duplicated=%v", status.Missing, status.Duplicated), nil)
	}

	var bindings []repo.Binding
	if len(req.Bindings) > 0 {
		for _, b := range req.Bindings {
			existing, _ := svc.siteRepo.GetByPrimaryDomain(b.Domain)
			if existing != nil && existing.ID != siteID {
				return nil, "", app.NewAppError(app.ErrConflict,
					fmt.Sprintf("域名 %s 已被站点 %s 使用", b.Domain, existing.ID), nil)
			}
		}
		bindings = req.Bindings
		site.PrimaryDomain = bindings[0].Domain
		site.HTTPPort = bindings[0].Port
	} else {
		json.Unmarshal([]byte(site.BindingsJSON), &bindings)
		if len(bindings) == 0 {
			var origDomains []string
			json.Unmarshal([]byte(site.DomainsJSON), &origDomains)
			for _, d := range origDomains {
				bindings = append(bindings, repo.Binding{Domain: d, Port: site.HTTPPort})
			}
		}
	}

	if req.HTTPSPort != 0 {
		site.HTTPSPort = req.HTTPSPort
	}
	if req.RootPath != "" {
		site.RootPath = req.RootPath
	}
	if req.IndexFiles != "" {
		site.IndexFiles = req.IndexFiles
	}
	site.AccessLogEnabled = req.AccessLogEnabled

	domains := make([]string, 0, len(bindings))
	for _, b := range bindings {
		domains = append(domains, b.Domain)
	}
	domainsJSON, _ := json.Marshal(domains)
	bindingsJSON, _ := json.Marshal(bindings)
	site.DomainsJSON = string(domainsJSON)
	site.BindingsJSON = string(bindingsJSON)

	serverNames := strings.Join(domains, " ")

	sslRec, _ := svc.sslRepo.GetBySiteID(siteID)
	var sslData *nginx.SSLData
	if sslRec != nil && sslRec.Enabled {
		sslData = &nginx.SSLData{
			Enabled:    true,
			ForceHTTPS: sslRec.ForceHTTPS,
		}
	}

	listenBodyStr := nginx.BuildListenBlock(&nginx.RenderData{
		HTTPPort:  site.HTTPPort,
		HTTPSPort: site.HTTPSPort,
		Bindings:  bindings,
		SSL:       sslData,
	})

	serverNameBody := nginx.BuildServerNameBlock(serverNames)

	rootBody := nginx.BuildRootBlock(site.RootPath, site.IndexFiles)

	logBodyStr := nginx.BuildLogBlock(&nginx.RenderData{
		AccessLogEnabled: site.AccessLogEnabled,
		AccessLogPath:    site.AccessLogPath,
		ErrorLogPath:     site.ErrorLogPath,
	})

	patched, err := nginx.ApplyMarkerPatches(currentContent, []nginx.BlockPatch{
		{Name: "SERVER-NAME", Body: []byte(serverNameBody)},
		{Name: "LISTEN", Body: []byte(listenBodyStr)},
		{Name: "ROOT", Body: []byte(rootBody)},
		{Name: "LOG", Body: []byte(logBodyStr)},
	})
	if err != nil {
		return nil, "", app.NewAppError(app.ErrInternalError, "标识块替换失败: "+err.Error(), nil)
	}

	if err := nginxchange.Apply(ctx, svc.agent, svc.opRepo, opID, []agentclient.FileChangeRequest{
		nginxchange.Write(site.ConfigPath, patched, 0644),
	}, site.Status == "enabled", "文件事务失败: "); err != nil {
		return nil, "", err
	}

	_ = svc.siteRepo.Update(site)
	_ = svc.opRepo.UpdateStatus(opID, "success")

	return site, opID, nil
}

func (svc *Service) Enable(ctx context.Context, siteID string, req *EnableSiteRequest, requestID string) (string, string, error) {
	return svc.setEnabled(ctx, siteID, requestID, true)
}

func (svc *Service) Disable(ctx context.Context, siteID string, req *DisableSiteRequest, requestID string) (string, string, error) {
	if blocked, err := repo.NewMaintenanceRepo(svc.db).Blocked(ctx, siteID); err != nil {
		return "", "", err
	} else if blocked {
		return "", "", app.NewAppError(app.ErrConflict, "请先恢复访问并完成维护对账，再禁用网站", nil)
	}
	return svc.setEnabled(ctx, siteID, requestID, false)
}

func (svc *Service) setEnabled(ctx context.Context, siteID, requestID string, enabled bool) (string, string, error) {
	site, err := sitequery.Require(svc.siteRepo, siteID)
	if err != nil {
		return "", "", err
	}
	status, action, label := "enabled", "site.enable", "启用"
	change := agentclient.FileChangeRequest{Type: "symlink", Path: site.EnabledPath, Target: "../sites-available/" + site.PrimaryDomain + ".conf"}
	if !enabled {
		if err := svc.checkImportedOwnership(ctx, site); err != nil {
			return "", "", err
		}
		status, action, label = "disabled", "site.disable", "禁用"
		change = agentclient.FileChangeRequest{Type: "remove", Path: site.EnabledPath}
	}
	if site.Status == status {
		return "", "", app.NewAppError(app.ErrConflict, "站点已经处于"+label+"状态", nil)
	}
	opID := app.NewOperationID()
	_ = svc.opRepo.Create(nginxchange.Pending(opID, action, "site", siteID, requestID, label+"网站 "+site.PrimaryDomain))
	if err := nginxchange.Apply(ctx, svc.agent, svc.opRepo, opID, []agentclient.FileChangeRequest{change}, true, ""); err != nil {
		return "", "", err
	}
	_ = svc.siteRepo.UpdateStatus(siteID, status)
	_ = svc.opRepo.UpdateStatus(opID, "success")
	return status, opID, nil
}

func (svc *Service) Delete(ctx context.Context, siteID string, req *DeleteSiteRequest, requestID string) (bool, string, error) {
	if blocked, err := repo.NewMaintenanceRepo(svc.db).Blocked(ctx, siteID); err != nil {
		return false, "", err
	} else if blocked {
		return false, "", app.NewAppError(app.ErrConflict, "请先恢复访问并完成维护对账，再删除网站", nil)
	}
	site, err := sitequery.Require(svc.siteRepo, siteID)
	if err != nil {
		return false, "", err
	}
	if err := svc.checkImportedOwnership(ctx, site); err != nil {
		return false, "", err
	}

	opID := app.NewOperationID()
	_ = svc.opRepo.Create(nginxchange.Pending(opID, "site.delete", "site", siteID, requestID, fmt.Sprintf("删除网站 %s", site.PrimaryDomain)))

	changes := []agentclient.FileChangeRequest{
		{Type: "remove", Path: site.EnabledPath},
		{Type: "remove", Path: site.ConfigPath},
		{Type: "remove", Path: site.RewritePath},
		{Type: "remove", Path: site.AccessLimitPath},
	}

	if req.DeleteSSLFiles {
		ssl, sslErr := svc.sslRepo.GetBySiteID(siteID)
		if sslErr != nil {
			return false, "", app.NewAppError(app.ErrInternalError, "查询 SSL 配置失败: "+sslErr.Error(), nil)
		}
		if ssl != nil && ssl.CertPath != "" {
			sharedCount, sharedErr := svc.sslRepo.CountOtherSitesByCertPath(siteID, ssl.CertPath)
			if sharedErr != nil {
				return false, "", app.NewAppError(app.ErrInternalError, "检查证书共享状态失败: "+sharedErr.Error(), nil)
			}
			if sharedCount > 0 {
				return false, "", app.NewAppError(app.ErrConflict,
					fmt.Sprintf("该 SSL 证书仍被 %d 个其他站点使用，请先禁用相关站点的 SSL 或取消勾选删除证书文件", sharedCount), nil)
			}
			changes = append(changes, agentclient.FileChangeRequest{Type: "remove", Path: ssl.CertPath})
			if strings.TrimSpace(ssl.KeyPath) != "" {
				changes = append(changes, agentclient.FileChangeRequest{Type: "remove", Path: ssl.KeyPath})
			}
		}
	}

	if req.DeleteLogs {
		if strings.TrimSpace(site.AccessLogPath) != "" {
			changes = append(changes, agentclient.FileChangeRequest{Type: "remove", Path: site.AccessLogPath})
		}
		if strings.TrimSpace(site.ErrorLogPath) != "" {
			changes = append(changes, agentclient.FileChangeRequest{Type: "remove", Path: site.ErrorLogPath})
		}
	}

	if svc.deleteAccessPolicyFiles != nil {
		changes = append(changes, svc.deleteAccessPolicyFiles(siteID)...)
	}

	if err := nginxchange.Apply(ctx, svc.agent, svc.opRepo, opID, changes, true, ""); err != nil {
		return false, "", err
	}
	if req.DeleteRoot && strings.TrimSpace(site.RootPath) != "" {
		if err := svc.agent.FilesRemove(ctx, []string{site.RootPath}); err != nil {
			_ = svc.opRepo.UpdateError(opID, "failed", app.ErrAgentUnavailable, "删除网站根目录失败: "+err.Error(), "")
			return false, "", app.NewAppError(app.ErrAgentUnavailable, "删除网站根目录失败: "+err.Error(), nil)
		}
	}

	_ = svc.siteRepo.Delete(siteID)
	_ = svc.opRepo.UpdateStatus(opID, "success")

	return true, opID, nil
}

func (svc *Service) renderDefaultPage(pageType, domain string) string {
	if svc.settingsSvc != nil {
		tmpl := svc.settingsSvc.GetDefaultPageTemplate(pageType)
		if tmpl != "" {
			result := strings.ReplaceAll(tmpl, "{{domain}}", domain)
			result = strings.ReplaceAll(result, "{{year}}", fmt.Sprintf("%d", time.Now().UTC().Year()))
			return result
		}
	}
	return fmt.Sprintf("<html><body><h1>%s</h1></body></html>", domain)
}

func (svc *Service) ImportScan(ctx context.Context, requestID string) (*ImportScanResponse, error) {
	_ = requestID
	dumpResp, err := svc.agent.NginxDump(ctx, &agentclient.NginxDumpRequest{})
	if err != nil {
		return nil, app.NewAppError(app.ErrAgentUnavailable, "nginx -T 执行失败: "+err.Error(), nil)
	}

	parsed := parser.ParseNginxDump(dumpResp.Stdout)
	serverCounts := map[string]int{}
	for _, p := range parsed {
		serverCounts[p.SourceFile]++
	}

	managedPaths := svc.getManagedConfigPaths()

	// 取一次 Agent 实时白名单，循环内复用，避免每个站点一次 socket 调用。
	roots := svc.agentRoots(ctx)

	var items []ImportScanItem
	for _, p := range parsed {
		if p.SourceFile == "" {
			continue
		}
		if managedPaths[p.SourceFile] {
			continue
		}
		if len(p.ServerNames) == 0 {
			continue
		}
		warnings := importWarningsForPaths(roots, p.SourceFile, p.RootPath, p.AccessLogPath, p.ErrorLogPath)
		if serverCounts[p.SourceFile] > 1 {
			warnings = append(warnings, "此文件包含多个 server：请选择明确目标；同一文件仅接管一个站点，整站禁用/删除前必须先拆分配置")
		}
		items = append(items, ImportScanItem{
			ServerHash:      nginxpatch.Hash(p.RawBlock),
			SourceFile:      p.SourceFile,
			ServerNames:     p.ServerNames,
			Listen:          p.Listen,
			RootPath:        p.RootPath,
			AccessLogPath:   p.AccessLogPath,
			ErrorLogPath:    p.ErrorLogPath,
			ConfigPathOK:    !containsImportWarningForPath(warnings, "配置文件"),
			RootPathOK:      !containsImportWarningForPath(warnings, "根目录"),
			AccessLogPathOK: !containsImportWarningForPath(warnings, "访问日志"),
			ErrorLogPathOK:  !containsImportWarningForPath(warnings, "错误日志"),
			Warnings:        warnings,
		})
	}

	return &ImportScanResponse{Items: items}, nil
}

func importWarningsForPaths(roots []string, configPath, rootPath, accessLogPath, errorLogPath string) []string {
	warnings := make([]string, 0, 4)
	if !isPathInRoots(configPath, roots) {
		warnings = append(warnings, "配置文件未在 Agent 白名单内，导入后“站点配置”不可用；请在 agent.allowed_roots 中加入该配置目录并重启 nxpanel-agent")
	}
	if !isPathInRoots(rootPath, roots) {
		warnings = append(warnings, "根目录未在 Agent 白名单内，导入后“文件管理”不可用；请在 nginx.allowed_root_prefixes 或 agent.allowed_roots 中加入该目录并重启 nxpanel-agent")
	}
	if strings.TrimSpace(accessLogPath) != "" && !isPathInRoots(accessLogPath, roots) {
		warnings = append(warnings, "访问日志未在 Agent 白名单内，导入后“访问日志”不可用；请在 nginx.allowed_log_prefixes 或 agent.allowed_roots 中加入该目录并重启 nxpanel-agent")
	}
	if strings.TrimSpace(errorLogPath) != "" && !isPathInRoots(errorLogPath, roots) {
		warnings = append(warnings, "错误日志未在 Agent 白名单内，导入后“错误日志”不可用；请在 nginx.allowed_log_prefixes 或 agent.allowed_roots 中加入该目录并重启 nxpanel-agent")
	}
	return warnings
}

func isPathInRoots(path string, roots []string) bool {
	if strings.TrimSpace(path) == "" {
		return true
	}
	cleanPath := filepath.Clean(path)
	for _, root := range roots {
		root = strings.TrimSpace(root)
		if root == "" {
			continue
		}
		cleanRoot := filepath.Clean(root)
		rel, err := filepath.Rel(cleanRoot, cleanPath)
		if err != nil {
			continue
		}
		if rel != ".." && !strings.HasPrefix(rel, "../") {
			return true
		}
	}
	return false
}

func containsImportWarningForPath(warnings []string, needle string) bool {
	for _, warning := range warnings {
		if strings.Contains(warning, needle) {
			return true
		}
	}
	return false
}

func (svc *Service) getManagedConfigPaths() map[string]bool {
	paths := make(map[string]bool)
	sites, _, err := svc.siteRepo.List(1, 1000, "", "")
	if err != nil {
		return paths
	}
	for _, s := range sites {
		paths[s.ConfigPath] = true
		paths[s.EnabledPath] = true
	}
	return paths
}

func (svc *Service) Import(ctx context.Context, req *ImportSiteRequest, requestID string) (*ImportSiteResponse, error) {
	if req.SourceFile == "" {
		return nil, app.NewAppError(app.ErrValidationFailed, "source_file 不能为空", nil)
	}

	dumpResp, err := svc.agent.NginxDump(ctx, &agentclient.NginxDumpRequest{})
	if err != nil {
		return nil, app.NewAppError(app.ErrAgentUnavailable, "nginx -T 执行失败: "+err.Error(), nil)
	}

	parsed := parser.ParseNginxDump(dumpResp.Stdout)

	target, err := selectImportTarget(parsed, req)
	if err != nil {
		return nil, err
	}

	if len(target.ServerNames) == 0 {
		return nil, app.NewAppError(app.ErrValidationFailed, "该 server block 没有 server_name，无法导入", nil)
	}

	primaryDomain := target.ServerNames[0]
	existing, _ := svc.siteRepo.GetByPrimaryDomain(primaryDomain)
	if existing != nil {
		return nil, app.NewAppError(app.ErrConflict,
			fmt.Sprintf("域名 %s 已被站点 %s 使用", primaryDomain, existing.ID), nil)
	}

	siteID := app.NewSiteID()
	httpPort := 80
	if len(target.Listen) > 0 {
		if p, errParse := strconv.Atoi(strings.Fields(target.Listen[0])[0]); errParse == nil {
			httpPort = p
		}
	}

	domains := target.ServerNames
	domainsJSON, _ := json.Marshal(domains)

	site := &repo.Site{
		ID:               siteID,
		PrimaryDomain:    primaryDomain,
		DomainsJSON:      string(domainsJSON),
		BindingsJSON:     string(domainsJSON),
		Status:           "enabled",
		HTTPPort:         httpPort,
		HTTPSPort:        443,
		RootPath:         target.RootPath,
		IndexFiles:       "index.html index.htm",
		AccessLogEnabled: target.AccessLogPath != "",
		AccessLogPath:    target.AccessLogPath,
		ErrorLogPath:     target.ErrorLogPath,
		ConfigPath:       req.SourceFile,
		EnabledPath:      req.SourceFile,
		RewritePath:      filepath.Join(svc.cfg.Nginx.PanelDir, "rewrite", primaryDomain+".conf"),
		AccessLimitPath:  filepath.Join(svc.cfg.Nginx.PanelDir, "access-limit", primaryDomain+".conf"),
		HotlinkPath:      filepath.Join(svc.cfg.Nginx.PanelDir, "hotlink", primaryDomain+".conf"),
		MarkerVersion:    1,
	}

	opID := app.NewOperationID()
	_ = svc.opRepo.Create(nginxchange.Pending(opID, "site.import", "site", siteID, requestID, fmt.Sprintf("导入旧站点 %s", primaryDomain)))

	rewriteContent := ""
	changes := []agentclient.FileChangeRequest{
		nginxchange.Write(site.HotlinkPath, []byte("# generated by nxpanel\n"), 0644),
		nginxchange.Write(site.RewritePath, []byte(rewriteContent), 0644),
		nginxchange.Write(site.AccessLimitPath, []byte(""), 0644),
	}
	_, agentErr := svc.agent.ApplyTransaction(ctx, &agentclient.TransactionRequest{
		OperationID: opID,
		Changes:     changes,
		TestNginx:   false,
		ReloadNginx: false,
	})
	if agentErr != nil {
		_ = svc.opRepo.UpdateError(opID, "failed", app.ErrAgentUnavailable, agentErr.Error(), "")
		return nil, app.NewAppError(app.ErrAgentUnavailable, "导入事务失败: "+agentErr.Error(), nil)
	}

	if err := svc.siteRepo.Create(site); err != nil {
		_ = svc.opRepo.UpdateError(opID, "failed", app.ErrInternalError, err.Error(), "")
		return nil, app.NewAppError(app.ErrInternalError, "创建站点记录失败: "+err.Error(), nil)
	}

	_ = svc.opRepo.UpdateStatus(opID, "success")

	return &ImportSiteResponse{
		SiteID:      siteID,
		OperationID: opID,
		Status:      site.Status,
	}, nil
}
