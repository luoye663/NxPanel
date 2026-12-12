package api

import (
	"bytes"
	"encoding/json"
	"io/fs"
	"log/slog"
	"net/http"
	"strings"
	"sync"
	"time"

	"github.com/go-chi/chi/v5"

	"github.com/luoye663/nxpanel/internal/api/middleware"
	"github.com/luoye663/nxpanel/internal/app"
	"github.com/luoye663/nxpanel/web"
)

func (s *Server) setupRoutes() {
	uploadDeadline := middleware.UploadReadDeadline(app.ParseDurationOrDefault(s.cfg.API.UploadTimeout, 300*time.Second))
	s.router.Get("/health", func(w http.ResponseWriter, r *http.Request) {
		if !s.PublicHealthEnabled() {
			http.NotFound(w, r)
			return
		}
		s.handleHealth(w, r)
	})

	s.router.Route("/api/v1/{gateSecret}", func(r chi.Router) {
		r.Use(middleware.GateSecretValidator(s.GateSecretToken))
		// Setup（无需认证，有独立限流）
		r.With(middleware.LoginRateLimitMiddleware(s.setupLimiter)).Post("/setup/admin", s.handleSetupAdmin)

		// Auth — 登录（限流）
		r.Post("/auth/login", s.handleLogin)

		// Auth — 2FA 验证（公开，但需要 temp_token，限流）
		r.Post("/auth/login/2fa", s.handleLogin2FA)
		r.Post("/auth/login/recover", s.handleLoginRecover)

		// Auth — 状态查询
		r.Get("/auth/me", s.handleMe)
		r.Get("/auth/captcha-config", s.handleCaptchaConfig)
		r.Post("/auth/logout", s.handleLogout)
		r.Get("/settings/branding", s.handleBrandingGet)

		// 以下路由需要认证
		r.Group(func(r chi.Router) {
			r.Use(middleware.RequireAuth)
			r.Use(s.guardMaintenanceWrites)
			r.Get("/sites/{site_id}/maintenance", s.handleMaintenanceGet)
			r.Put("/sites/{site_id}/maintenance", s.handleMaintenanceUpdate)
			r.Post("/sites/{site_id}/maintenance/sync", s.handleMaintenanceUpdate)
			r.Get("/settings/maintenance", s.handleMaintenanceDefaultsGet)
			r.Put("/settings/maintenance", s.handleMaintenanceDefaultsUpdate)

			// 2FA 管理
			r.Get("/auth/2fa/status", s.handle2FAStatus)
			r.Post("/auth/2fa/setup", s.handle2FASetup)
			r.Post("/auth/2fa/enable", s.handle2FAEnable)
			r.Post("/auth/2fa/disable", s.handle2FADisable)
			r.Post("/auth/2fa/regenerate-codes", s.handle2FARegenerateRecoveryCodes)

			// 密码管理
			r.Post("/auth/change-password", s.handleChangePassword)

			// Login Audit
			r.Get("/auth/login-audit", s.handleLoginAuditList)
			r.Delete("/auth/login-audit", s.handleLoginAuditClear)

			// System / Agent / Nginx
			r.Get("/system/overview", s.handleSystemOverview)
			r.Get("/system/upgrade", s.handleUpgradeCheck)
			r.Post("/system/upgrade/check", s.handleUpgradeCheckTrigger)
			r.Put("/system/upgrade/channel", s.handleUpgradeChannel)
			r.Post("/system/upgrade/prepare", s.handleUpgradePrepare)
			r.Post("/system/upgrade/cancel", s.handleUpgradeCancel)
			r.Post("/system/upgrade/activate", s.handleUpgradeActivate)
			r.Get("/system/metrics/stream", s.handleSystemMetricsStream)
			r.Post("/nginx/detect", s.handleNginxDetect)
			r.Post("/nginx/include/ensure", s.handleNginxIncludeEnsure)
			r.Post("/nginx/test", s.handleNginxTest)
			r.Post("/nginx/reload", s.handleNginxReload)
			r.Get("/nginx/status", s.handleNginxStatus)
			r.Get("/nginx/modules", s.handleNginxModules)
			r.Get("/nginx/modules/releases", s.handleNginxModuleReleases)
			r.Get("/nginx/modules/preflight", s.handleNginxModulePreflight)
			r.Post("/nginx/modules/build", s.handleNginxModuleBuild)
			r.Post("/nginx/modules/install", s.handleNginxModuleInstall)
			r.Post("/nginx/modules/switch", s.handleNginxModuleSwitch)
			r.Post("/nginx/modules/uninstall", s.handleNginxModuleUninstall)
			r.Get("/nginx/modules/jobs/{operation_id}", s.handleNginxModuleJob)
			for _, action := range []string{"start", "stop", "restart"} {
				r.Post("/nginx/"+action, s.handleNginxControl)
			}

			r.Get("/nginx/conf", s.handleNginxConfGet)
			r.Put("/nginx/conf", s.handleNginxConfSave)
			r.Get("/nginx/parameters", s.handleNginxParametersGet)
			r.Put("/nginx/parameters", s.handleNginxParametersSave)
			r.Get("/nginx/upstreams", s.handleUpstreamList)
			r.Post("/nginx/upstreams", s.handleUpstreamCreate)
			r.Post("/nginx/upstreams/validate", s.handleUpstreamValidate)
			r.Post("/nginx/upstreams/sync", s.handleUpstreamSync)
			r.Get("/nginx/upstreams/status", s.handleUpstreamStatus)
			r.Get("/nginx/upstreams/{upstream_id}", s.handleUpstreamGet)
			r.Put("/nginx/upstreams/{upstream_id}", s.handleUpstreamUpdate)
			r.Delete("/nginx/upstreams/{upstream_id}", s.handleUpstreamDelete)

			// Sites
			r.Get("/sites", s.handleSiteList)
			r.Post("/sites", s.handleSiteCreate)
			r.Get("/sites/{site_id}", s.handleSiteDetail)
			r.Put("/sites/{site_id}", s.handleSiteUpdate)
			r.Put("/sites/{site_id}/document", s.handleSiteDocumentUpdate)
			r.Delete("/sites/{site_id}", s.handleSiteDelete)
			r.Post("/sites/{site_id}/enable", s.handleSiteEnable)
			r.Post("/sites/{site_id}/disable", s.handleSiteDisable)

			// Proxy
			r.Get("/sites/{site_id}/proxy", s.handleProxyList)
			r.Post("/sites/{site_id}/proxy", s.handleProxyCreate)
			r.Post("/sites/{site_id}/proxy/sync", s.handleProxySync)
			r.Get("/sites/{site_id}/proxy/{proxy_id}", s.handleProxyGet)
			r.Put("/sites/{site_id}/proxy/{proxy_id}", s.handleProxyUpdate)
			r.Delete("/sites/{site_id}/proxy/{proxy_id}", s.handleProxyDelete)

			// SSL
			r.Get("/sites/{site_id}/ssl", s.handleSSLGet)
			r.Put("/sites/{site_id}/ssl/manual-pem", s.handleSSLManualPEM)
			r.Put("/sites/{site_id}/ssl/existing-files", s.handleSSLExistingFiles)
			r.Delete("/sites/{site_id}/ssl", s.handleSSLDisable)
			r.Get("/sites/{site_id}/ssl/content", s.handleSSLContent)
			r.Get("/sites/{site_id}/ssl/download", s.handleSSLDownload)

			// Rewrite
			r.Get("/rewrite/templates", s.handleRewriteTemplateList)
			r.Post("/rewrite/templates", s.handleRewriteTemplateCreate)
			r.Put("/rewrite/templates/{template_id}", s.handleRewriteTemplateUpdate)
			r.Delete("/rewrite/templates/{template_id}", s.handleRewriteTemplateDelete)
			r.Post("/rewrite/templates/preview", s.handleRewriteTemplatePreview)
			r.Get("/sites/{site_id}/rewrite", s.handleRewriteGet)
			r.Put("/sites/{site_id}/rewrite", s.handleRewriteUpdate)
			r.Post("/sites/{site_id}/rewrite/apply-template", s.handleRewriteApplyTemplate)

			// Access Limit
			r.Get("/sites/{site_id}/access-policy", s.handleAccessPolicyGet)
			r.Get("/sites/{site_id}/access-policy/diagnostics", s.handleAccessPolicyDiagnostics)
			r.Put("/sites/{site_id}/access-policy", s.handleAccessPolicySave)
			r.Post("/sites/{site_id}/access-policy/preview", s.handleAccessPolicyPreview)
			r.Post("/sites/{site_id}/access-policy/sync", s.handleAccessPolicySync)
			r.Get("/sites/{site_id}/auth-accounts", s.handleAuthAccountList)
			r.Post("/sites/{site_id}/auth-accounts", s.handleAuthAccountCreate)
			r.Put("/sites/{site_id}/auth-accounts/{account_id}", s.handleAuthAccountUpdate)
			r.Delete("/sites/{site_id}/auth-accounts/{account_id}", s.handleAuthAccountDelete)
			r.Get("/sites/{site_id}/auth-rules", s.handleAuthRuleList)
			r.Post("/sites/{site_id}/auth-rules", s.guardLegacyAccess(s.handleAuthRuleCreate))
			r.Put("/sites/{site_id}/auth-rules/{rule_id}", s.guardLegacyAccess(s.handleAuthRuleUpdate))
			r.Delete("/sites/{site_id}/auth-rules/{rule_id}", s.guardLegacyAccess(s.handleAuthRuleDelete))
			r.Get("/sites/{site_id}/deny-rules", s.handleDenyRuleList)
			r.Post("/sites/{site_id}/deny-rules", s.guardLegacyAccess(s.handleDenyRuleCreate))
			r.Put("/sites/{site_id}/deny-rules/{rule_id}", s.guardLegacyAccess(s.handleDenyRuleUpdate))
			r.Delete("/sites/{site_id}/deny-rules/{rule_id}", s.guardLegacyAccess(s.handleDenyRuleDelete))
			r.Get("/sites/{site_id}/ip-limit-rules", s.handleIPLimitRuleList)
			r.Post("/sites/{site_id}/ip-limit-rules", s.guardLegacyAccess(s.handleIPLimitRuleCreate))
			r.Put("/sites/{site_id}/ip-limit-rules/{rule_id}", s.guardLegacyAccess(s.handleIPLimitRuleUpdate))
			r.Delete("/sites/{site_id}/ip-limit-rules/{rule_id}", s.guardLegacyAccess(s.handleIPLimitRuleDelete))
			r.Get("/geoip/settings", s.handleGeoIPSettingsGet)
			r.Put("/geoip/settings", s.handleGeoIPSettingsUpdate)
			r.Get("/geoip/status", s.handleGeoIPStatus)
			r.Post("/geoip/update", s.handleGeoIPUpdate)
			r.Post("/geoip/database", s.handleGeoIPDatabaseUpload)
			r.Post("/geoip/migrate", s.handleGeoIPMigrate)
			r.Get("/sites/{site_id}/geo-access", s.handleSiteGeoAccessGet)
			r.Put("/sites/{site_id}/geo-access", s.guardLegacyAccess(s.handleSiteGeoAccessUpdate))
			r.Post("/sites/{site_id}/geo-access/enable", s.guardLegacyAccess(s.handleSiteGeoAccessEnable))
			r.Post("/sites/{site_id}/geo-access/disable", s.guardLegacyAccess(s.handleSiteGeoAccessDisable))
			r.Get("/sites/{site_id}/geo-rules", s.handleSiteGeoRuleList)
			r.Post("/sites/{site_id}/geo-rules", s.guardLegacyAccess(s.handleSiteGeoRuleCreate))
			r.Put("/sites/{site_id}/geo-rules/order", s.guardLegacyAccess(s.handleSiteGeoRuleReorder))
			r.Put("/sites/{site_id}/geo-rules/{rule_id}", s.guardLegacyAccess(s.handleSiteGeoRuleUpdate))
			r.Delete("/sites/{site_id}/geo-rules/{rule_id}", s.guardLegacyAccess(s.handleSiteGeoRuleDelete))
			r.Get("/sites/{site_id}/hotlink-rules", s.handleHotlinkRuleList)
			r.Post("/sites/{site_id}/hotlink-rules", s.guardLegacyAccess(s.handleHotlinkRuleCreate))
			r.Put("/sites/{site_id}/hotlink-rules/{rule_id}", s.guardLegacyAccess(s.handleHotlinkRuleUpdate))
			r.Delete("/sites/{site_id}/hotlink-rules/{rule_id}", s.guardLegacyAccess(s.handleHotlinkRuleDelete))

			// Config
			r.Get("/sites/{site_id}/config", s.handleConfigGet)
			r.Put("/sites/{site_id}/config", s.handleConfigSave)
			r.Post("/sites/{site_id}/config/migrate-markers", s.handleConfigMigrateMarkers)

			// Logs
			r.Get("/sites/{site_id}/logs", s.handleLogGet)
			r.Get("/sites/{site_id}/logs/download", s.handleLogDownload)
			r.Get("/sites/{site_id}/logs/search", s.handleLogSearch)
			r.Get("/sites/{site_id}/logs/stream", s.handleLogStream)
			r.Get("/sites/{site_id}/logs/rotated", s.handleRotatedLogList)
			r.Get("/sites/{site_id}/logs/rotated/tail", s.handleRotatedLogTail)
			r.Delete("/sites/{site_id}/logs/rotated", s.handleRotatedLogDelete)
			r.Post("/sites/{site_id}/logs/truncate", s.handleLogTruncate)

			// Site Backups
			r.Get("/sites/{site_id}/backups", s.handleSiteBackupList)
			r.Post("/sites/{site_id}/backups", s.handleSiteBackupCreate)
			r.Get("/sites/{site_id}/backups/schedule", s.handleSiteBackupScheduleGet)
			r.Put("/sites/{site_id}/backups/schedule", s.handleSiteBackupScheduleSave)
			r.Get("/sites/{site_id}/backups/tasks/{task_id}/stream", s.handleSiteBackupTaskStream)
			r.Get("/sites/{site_id}/backups/{backup_id}/download", s.handleSiteBackupDownload)
			r.Post("/sites/{site_id}/backups/{backup_id}/restore", s.handleSiteBackupRestore)
			r.Delete("/sites/{site_id}/backups/{backup_id}", s.handleSiteBackupDelete)

			// Access Analysis
			r.Get("/sites/{site_id}/access-analysis/summary", s.handleAccessAnalysisSummary)
			r.Post("/sites/{site_id}/access-analysis/scan", s.handleAccessAnalysisScan)
			r.Get("/sites/{site_id}/access-analysis/jobs", s.handleAccessAnalysisJobs)
			r.Get("/sites/{site_id}/access-analysis/paths", s.handleAccessAnalysisPaths)
			r.Get("/sites/{site_id}/access-analysis/ips", s.handleAccessAnalysisIPs)
			r.Get("/sites/{site_id}/access-analysis/entries", s.handleAccessAnalysisEntries)
			r.Get("/sites/{site_id}/access-analysis/anomalies", s.handleAccessAnalysisAnomalies)
			r.Get("/sites/{site_id}/access-analysis/export", s.handleAccessAnalysisExport)
			r.Get("/sites/{site_id}/access-analysis/settings", s.handleAccessAnalysisSettingsGet)
			r.Put("/sites/{site_id}/access-analysis/settings", s.handleAccessAnalysisSettingsPut)
			r.Post("/sites/{site_id}/access-analysis/format/detect", s.handleAccessAnalysisFormatDetect)
			r.Post("/sites/{site_id}/access-analysis/format/test", s.handleAccessAnalysisFormatTest)
			r.Post("/sites/{site_id}/access-analysis/format/optimize", s.handleAccessAnalysisFormatOptimize)

			// Discovered Servers
			r.Post("/sites/import-scan", s.handleImportScan)
			r.Post("/sites/import", s.handleSiteImport)

			// Certificates
			r.Get("/sites/{site_id}/certificates/scan", s.handleCertificateScan)
			r.Post("/sites/{site_id}/certificates/replace-preview", s.handleCertificateReplacePreview)
			r.Post("/sites/{site_id}/certificates/replace", s.handleCertificateReplace)
			r.Post("/certificates/adopt", s.handleCertificateAdopt)
			r.Get("/certificates", s.handleCertificateList)
			r.Post("/certificates", s.handleCertificateCreate)
			r.Delete("/certificates/{cert_id}", s.handleCertificateDelete)
			r.Post("/certificates/{cert_id}/deploy", s.handleCertificateDeploy)

			// ACME
			r.Post("/acme/apply", s.handleACMEApply)
			r.Get("/acme/orders/{order_id}/log", s.handleACMEOrderLog)
			r.Post("/acme/orders/{order_id}/renew", s.handleACMEOrderRenew)
			r.Delete("/acme/orders/{order_id}", s.handleACMEOrderDelete)
			r.Get("/acme/orders/{order_id}/download", s.handleACMEOrderDownload)
			r.Post("/acme/orders/{order_id}/deploy", s.handleACMEOrderDeploy)
			r.Put("/acme/orders/{order_id}/auto-renew", s.handleACMEOrderAutoRenew)
			r.Post("/acme/orders/{order_id}/force-obtain", s.handleACMEOrderForceObtain)
			r.Get("/sites/{site_id}/acme/orders", s.handleACMEOrderList)
			r.Get("/acme/emails", s.handleACMEEmailList)
			r.Post("/acme/emails", s.handleACMEEmailSave)
			r.Delete("/acme/emails/{email}", s.handleACMEEmailDelete)

			// Settings
			r.Put("/settings/branding", s.handleBrandingUpdate)
			r.Get("/settings/default-pages", s.handleSettingsDefaultPagesGet)
			r.Put("/settings/default-pages", s.handleSettingsDefaultPagesUpdate)
			r.Get("/settings/default-site", s.handleSettingsDefaultSiteGet)
			r.Put("/settings/default-site", s.handleSettingsDefaultSiteUpdate)
			r.Get("/settings/https-hijack", s.handleSettingsHTTPSHijackGet)
			r.Put("/settings/https-hijack", s.handleSettingsHTTPSHijackUpdate)
			r.Get("/settings/log-rotation", s.handleSettingsLogRotateGet)
			r.Put("/settings/log-rotation", s.handleSettingsLogRotateUpdate)
			r.Get("/settings/security", s.handleSecuritySettingsGet)
			r.Put("/settings/security", s.handleSecuritySettingsUpdate)

			// Operations
			r.Get("/operations", s.handleOperationList)
			r.Get("/operations/{operation_id}", s.handleOperationDetail)
			r.Delete("/operations", s.handleOperationClear)

			// Service Logs (运行日志)
			r.Get("/system/service-logs", s.handleServiceLogTail)
			r.Get("/system/service-logs/stream", s.handleServiceLogStream)
			r.Delete("/system/service-logs", s.handleServiceLogClear)

			// Task Logs (计划任务日志)
			r.Get("/task-logs/types", s.handleTaskLogTypes)
			r.Get("/task-logs", s.handleTaskLogTail)
			r.Delete("/task-logs", s.handleTaskLogClear)

			// Scheduled Tasks（统一计划任务中心）
			r.Get("/scheduled-tasks/definitions", s.handleScheduledTaskDefinitions)
			r.Get("/scheduled-tasks", s.handleScheduledTaskList)
			r.Post("/scheduled-tasks", s.handleScheduledTaskCreate)
			r.Put("/scheduled-tasks/{task_id}", s.handleScheduledTaskUpdate)
			r.Post("/scheduled-tasks/{task_id}/toggle", s.handleScheduledTaskToggle)
			r.Post("/scheduled-tasks/{task_id}/run", s.handleScheduledTaskRunNow)
			r.Get("/scheduled-tasks/{task_id}/runs", s.handleScheduledTaskRunList)
			r.Delete("/scheduled-tasks/{task_id}", s.handleScheduledTaskDelete)

			// Files — 全局文件管理
			r.Get("/files/roots", s.handleGlobalFilesRoots)
			r.Get("/files/list", s.handleGlobalFilesList)
			r.Get("/files/read", s.handleGlobalFilesRead)
			r.Post("/files/write", s.handleGlobalFilesWrite)
			r.Post("/files/remove", s.handleGlobalFilesRemove)
			r.Post("/files/mkdir", s.handleGlobalFilesMkdir)
			r.Post("/files/move", s.handleGlobalFilesMove)
			r.Post("/files/copy", s.handleGlobalFilesCopy)
			r.Post("/files/chmod", s.handleGlobalFilesChmod)
			r.Post("/files/chown", s.handleGlobalFilesChown)
			r.Post("/files/compress", s.handleGlobalFilesCompress)
			r.Post("/files/extract", s.handleGlobalFilesExtract)
			r.Get("/files/download", s.handleGlobalFilesDownload)
			r.Get("/files/archive", s.handleGlobalFilesArchive)
			r.With(uploadDeadline).Post("/files/upload", s.handleGlobalFilesUpload)

			// Files — 站点文件管理
			r.Get("/sites/{site_id}/files", s.handleFilesList)
			r.Get("/sites/{site_id}/files/read", s.handleFilesRead)
			r.Post("/sites/{site_id}/files/write", s.handleFilesWrite)
			r.Post("/sites/{site_id}/files/remove", s.handleFilesRemove)
			r.Post("/sites/{site_id}/files/mkdir", s.handleFilesMkdir)
			r.Post("/sites/{site_id}/files/move", s.handleFilesMove)
			r.Post("/sites/{site_id}/files/copy", s.handleFilesCopy)
			r.Post("/sites/{site_id}/files/chmod", s.handleFilesChmod)
			r.Post("/sites/{site_id}/files/chown", s.handleFilesChown)
			r.Post("/sites/{site_id}/files/compress", s.handleFilesCompress)
			r.Post("/sites/{site_id}/files/extract", s.handleFilesExtract)
			r.Get("/sites/{site_id}/files/download", s.handleFilesDownload)
			r.Get("/sites/{site_id}/files/archive", s.handleFilesArchive)
			r.With(uploadDeadline).Post("/sites/{site_id}/files/upload", s.handleFilesUpload)
		})
	})

	s.setupStaticFiles()
}

func (s *Server) setupStaticFiles() {
	webFiles, err := web.StaticFS()
	if err != nil {
		slog.Error("初始化前端目录失败", "error", err)
		return
	}

	fileServer := http.FileServerFS(webFiles)
	var indexOnce sync.Once
	var indexHTML []byte
	var indexErr error
	loadIndex := func() ([]byte, error) {
		indexOnce.Do(func() {
			indexHTML, indexErr = fs.ReadFile(webFiles, "index.html")
		})
		return indexHTML, indexErr
	}

	s.router.Handle("/assets/*", http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Cache-Control", "public, max-age=31536000, immutable")
		fileServer.ServeHTTP(w, r)
	}))

	s.router.NotFound(func(w http.ResponseWriter, r *http.Request) {
		path := r.URL.Path

		if strings.HasPrefix(path, "/api/") || (path == "/health" && !s.PublicHealthEnabled()) {
			http.NotFound(w, r)
			return
		}

		fullPath := strings.TrimPrefix(path, "/")
		if info, err := fs.Stat(webFiles, fullPath); err == nil && !info.IsDir() {
			fileServer.ServeHTTP(w, r)
			return
		}

		if middleware.GetSession(r.Context()) == nil && path != s.CurrentLoginPath() {
			http.NotFound(w, r)
			return
		}

		w.Header().Set("Cache-Control", "no-cache, no-store, must-revalidate")
		serveInjectedIndex(w, loadIndex, s.CurrentLoginPath())
	})
}

func serveInjectedIndex(w http.ResponseWriter, loadIndex func() ([]byte, error), loginPath string) {
	indexHTML, err := loadIndex()
	if err != nil {
		http.Error(w, "index.html not found", http.StatusInternalServerError)
		return
	}
	// 只在返回 SPA 时注入隐藏入口，匿名未命中路径不会拿到该值。
	encodedPath, _ := json.Marshal(loginPath)
	script := []byte(`<script>window.__NX_GATE_PATH__=` + string(encodedPath) + `;</script>`)
	out := indexHTML
	if idx := bytes.Index(indexHTML, []byte("</head>")); idx >= 0 {
		out = make([]byte, 0, len(indexHTML)+len(script))
		out = append(out, indexHTML[:idx]...)
		out = append(out, script...)
		out = append(out, indexHTML[idx:]...)
	}
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.WriteHeader(http.StatusOK)
	_, _ = w.Write(out)
}
