package ssl

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"strings"
	"time"

	"github.com/luoye663/nxpanel/internal/app"
	"github.com/luoye663/nxpanel/internal/db/repo"
	"github.com/luoye663/nxpanel/internal/nginx"
	"github.com/luoye663/nxpanel/internal/sitequery"
)

func validatePEM(cert, key, certError string) error {
	if cert == "" {
		return app.NewAppError(app.ErrValidationFailed, "证书内容不能为空", nil)
	}
	if key == "" {
		return app.NewAppError(app.ErrValidationFailed, "私钥内容不能为空", nil)
	}
	// 大小限制 512KB
	if len(cert) > 512*1024 {
		return app.NewAppError(app.ErrValidationFailed, "证书内容超过 512KB 限制", nil)
	}
	if len(key) > 512*1024 {
		return app.NewAppError(app.ErrValidationFailed, "私钥内容超过 512KB 限制", nil)
	}

	// 检查 PEM 格式
	if FirstPEMBlockType([]byte(cert)) != "CERTIFICATE" {
		return app.NewAppError(app.ErrValidationFailed, certError, nil)
	}
	keyType := FirstPEMBlockType([]byte(key))
	if keyType == "" || !strings.HasSuffix(keyType, "PRIVATE KEY") {
		return app.NewAppError(app.ErrValidationFailed, "私钥 PEM 格式不正确", nil)
	}

	return nil
}

func pemWrites(certPath, keyPath, cert, key string) []FileChange {
	// 私钥只能由属主读取，不将内容加入审计信息。
	return []FileChange{
		{Type: "write", Path: certPath, ContentBase64: base64.StdEncoding.EncodeToString([]byte(cert)), Perm: 0644},
		{Type: "write", Path: keyPath, ContentBase64: base64.StdEncoding.EncodeToString([]byte(key)), Perm: 0600},
	}
}

func inspectedSSL(siteID, mode, certPath, keyPath string, info *SSLInspectResult, forceHTTPS, hsts bool) *repo.SiteSSL {
	names, _ := json.Marshal(info.DNSNames)
	return &repo.SiteSSL{
		SiteID: siteID, Enabled: true, Mode: mode, CertPath: certPath, KeyPath: keyPath,
		CertSHA256: info.CertSHA256, Issuer: info.Issuer, Subject: info.Subject,
		NotBefore: &info.NotBefore, NotAfter: &info.NotAfter, DNSNamesJSON: string(names),
		ForceHTTPS: forceHTTPS, HSTSEnabled: hsts,
	}
}

func (svc *Service) sslSite(siteID string) (*repo.Site, error) {
	site, err := sitequery.Require(svc.siteRepo, siteID)
	if err != nil {
		return nil, err
	}
	if site.MaintenanceEnabled || site.MaintenancePending {
		return nil, app.NewAppError(app.ErrConflict, "维护保护中，请使用证书夹预览局部替换；其他 SSL 配置需先恢复访问", nil)
	}
	return site, nil
}

type sslFiles struct {
	writes        []FileChange
	deleteManaged bool
	storeName     string
}

// 调用方持有 certificateMu。先生成增量补丁，再保存状态，避免标识块校验失败时留下未生效的 SSL 设置。
func (svc *Service) applySSL(ctx context.Context, site *repo.Site, row *repo.SiteSSL, requestID string, files sslFiles) (string, error) {
	current, err := svc.agent.ReadFile(ctx, site.ConfigPath)
	if err != nil {
		if row.Mode == "from_store" {
			return "", app.NewAppError(app.ErrAgentUnavailable, "读取站点配置失败", nil)
		}
		return "", app.NewAppError(app.ErrAgentUnavailable, "读取配置文件失败: "+err.Error(), nil)
	}
	if status := nginx.ValidateRequiredMarkers(current, []string{nginx.MarkerNameListen}); !status.Valid {
		msg := fmt.Sprintf("配置文件缺少必要标识块: missing=%v duplicated=%v", status.Missing, status.Duplicated)
		if row.Mode == "from_store" {
			msg = "该配置不可通过 marker 部署，请使用安全局部替换"
		}
		return "", app.NewAppError(app.ErrValidationFailed, msg, nil)
	}
	config, err := patchSSL(current, site, row)
	if err != nil {
		return "", err
	}
	previous, err := svc.sslRepo.GetBySiteID(site.ID)
	if err != nil {
		return "", app.NewAppError(app.ErrInternalError, "读取 SSL 状态失败", nil)
	}

	action := "site.update_ssl"
	message := fmt.Sprintf("启用 SSL (%s) 站点 %s", row.Mode, site.PrimaryDomain)
	change := FileChange{Type: "write", Path: site.ConfigPath, ContentBase64: base64.StdEncoding.EncodeToString(config), Perm: 0644}
	switch row.Mode {
	case "from_store":
		action = "site.deploy_cert"
		message = fmt.Sprintf("从证书夹部署 SSL 到站点 %s (证书: %s)", site.PrimaryDomain, files.storeName)
		change.ExpectedHash = nginx.HashContent(current)
	case "disabled":
		message = "禁用 SSL 站点 " + site.PrimaryDomain
	}
	changes := append(files.writes, change)
	if files.deleteManaged && previous != nil && previous.Mode == "manual_pem" {
		inStore, err := svc.certRepo.GetBySHA256(previous.CertSHA256)
		if err != nil {
			return "", app.NewAppError(app.ErrInternalError, "读取证书关联失败", nil)
		}
		if inStore == nil {
			changes = append(changes, FileChange{Type: "remove", Path: previous.CertPath}, FileChange{Type: "remove", Path: previous.KeyPath})
		}
	}
	if err := svc.sslRepo.Upsert(row); err != nil {
		prefix := "保存 SSL 配置失败: "
		if !row.Enabled {
			prefix = "更新 SSL 配置失败: "
		}
		return "", app.NewAppError(app.ErrInternalError, prefix+err.Error(), nil)
	}
	opID := app.NewOperationID()
	if err := svc.opRepo.Create(&repo.Operation{
		ID: opID, Action: action, TargetType: "site", TargetID: site.ID, Status: "pending",
		RequestID: requestID, Actor: "admin", Message: message, CreatedAt: time.Now().UTC().Format(time.RFC3339),
	}); err != nil {
		svc.rollbackSSL(site.ID, previous)
		return "", app.NewAppError(app.ErrInternalError, "创建 SSL 操作记录失败", nil)
	}
	if err := svc.agent.ApplyTransaction(ctx, &TransactionRequest{
		OperationID: opID, Changes: changes, TestNginx: true, ReloadNginx: site.Status == "enabled",
	}); err != nil {
		_ = svc.opRepo.UpdateError(opID, "failed", app.ErrAgentUnavailable, err.Error(), "")
		svc.rollbackSSL(site.ID, previous)
		msg := err.Error()
		if row.Mode == "from_store" || row.Mode == "manual_pem" {
			msg = "文件事务失败: " + msg
		}
		return "", app.NewAppError(app.ErrAgentUnavailable, msg, nil)
	}
	_ = svc.siteRepo.Update(site)
	_ = svc.opRepo.UpdateStatus(opID, "success")
	return opID, nil
}
