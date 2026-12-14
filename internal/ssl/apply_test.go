package ssl

import (
	"context"
	"encoding/base64"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/luoye663/nxpanel/internal/nginx"
)

type applyAgent struct {
	*discoveryAgent
	last *TransactionRequest
	fail bool
}

func (a *applyAgent) SSLInspect(ctx context.Context, cert, key string) (*SSLInspectResult, error) {
	return a.SSLInspectFiles(ctx, "/external/cert", "/external/key")
}

func (a *applyAgent) SSLInspectFiles(ctx context.Context, cert, key string) (*SSLInspectResult, error) {
	if cert == "/panel/ssl/site/fullchain.pem" && key == "/panel/ssl/site/privkey.pem" {
		return a.discoveryAgent.SSLInspectFiles(ctx, "/external/cert", "/external/key")
	}
	return a.discoveryAgent.SSLInspectFiles(ctx, cert, key)
}

func (a *applyAgent) ApplyTransaction(_ context.Context, req *TransactionRequest) error {
	a.last = req
	if a.fail {
		return errors.New("transaction failed")
	}
	return nil
}

func TestSSLChangeLifecycle(t *testing.T) {
	if err := nginx.InitTemplates("../../configs/templates"); err != nil {
		t.Fatal(err)
	}
	svc, base, _, _ := discoveryService(t)
	svc.cfg.Nginx.PanelDir = "/panel"
	a := &applyAgent{discoveryAgent: base}
	svc.agent = a
	ctx := t.Context()
	files := &ExistingFilesRequest{CertPath: "/external/cert", KeyPath: "/external/key"}
	if _, _, err := svc.ExistingFiles(ctx, "site", files, "req"); err == nil || a.last != nil {
		t.Fatal("缺失 Marker 时应在提交前拒绝")
	}
	if row, err := svc.sslRepo.GetBySiteID("site"); err != nil || row != nil {
		t.Fatal("校验失败后不应保存 SSL 状态")
	}
	a.content = "server {\n#NXPANEL-LISTEN-START\nlisten 80;\n#NXPANEL-LISTEN-END\n# user content\n}\n"
	cert, key := generateTestCert(t, time.Now().Add(-time.Hour), time.Now().Add(time.Hour))
	_, opID, err := svc.ManualPEM(ctx, "site", &ManualPEMRequest{CertificatePEM: string(cert), PrivateKeyPEM: string(key)}, "req")
	if err != nil {
		t.Fatal(err)
	}
	if a.last.OperationID != opID || !a.last.TestNginx || !a.last.ReloadNginx || len(a.last.Changes) != 3 || a.last.Changes[1].Perm != 0600 {
		t.Fatal("托管证书事务或私钥权限错误")
	}
	patched, err := base64.StdEncoding.DecodeString(a.last.Changes[2].ContentBase64)
	if err != nil || !strings.Contains(string(patched), "# user content") {
		t.Fatal("用户配置被覆盖")
	}
	a.fail = true
	if _, _, err := svc.ExistingFiles(ctx, "site", files, "req"); err == nil {
		t.Fatal("未报告事务失败")
	}
	row, err := svc.sslRepo.GetBySiteID("site")
	if err != nil || row == nil || row.Mode != "manual_pem" {
		t.Fatal("未恢复旧 SSL 状态")
	}
	op, err := svc.opRepo.GetByID(a.last.OperationID)
	if err != nil || op == nil || op.Status != "failed" {
		t.Fatal("未记录事务失败")
	}
	a.fail = false
	a.reads = nil
	stored, err := svc.certRepo.GetBySHA256("fingerprint")
	if err != nil || stored == nil {
		t.Fatal("托管证书未同步")
	}
	if _, _, err := svc.DeployFromStore(ctx, stored.ID, &DeployFromStoreRequest{SiteID: "site"}, "req"); err != nil {
		t.Fatal(err)
	}
	if len(a.reads) != 1 || len(a.last.Changes) != 1 || a.last.Changes[0].ExpectedHash != nginx.HashContent([]byte(a.content)) {
		t.Fatal("部署应从同一份配置生成补丁和前置哈希")
	}
	if _, _, err := svc.Disable(ctx, "site", &DisableSSLRequest{DeleteManagedSSLFiles: true}, "req"); err != nil || len(a.last.Changes) != 1 {
		t.Fatalf("停用时不应删除证书夹文件: %v", err)
	}
}
