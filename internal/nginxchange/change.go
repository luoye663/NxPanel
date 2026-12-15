// Package nginxchange 复用 API 侧的 Nginx 变更准备与审计逻辑。
package nginxchange

import (
	"context"
	"encoding/base64"
	"errors"
	"net/http"
	"time"

	"github.com/luoye663/nxpanel/internal/agentclient"
	"github.com/luoye663/nxpanel/internal/app"
	"github.com/luoye663/nxpanel/internal/db/repo"
)

func Pending(id, action, targetType, targetID, requestID, message string) *repo.Operation {
	return &repo.Operation{ID: id, Action: action, TargetType: targetType, TargetID: targetID, RequestID: requestID,
		Status: "pending", Actor: "admin", Message: message, CreatedAt: time.Now().UTC().Format(time.RFC3339)}
}

func Write(path string, content []byte, perm uint32) agentclient.FileChangeRequest {
	return agentclient.FileChangeRequest{Type: "write", Path: path, ContentBase64: base64.StdEncoding.EncodeToString(content), Perm: perm}
}

func Backups(operationID, createdAt string, records []agentclient.BackupRecord) []*repo.Backup {
	result := make([]*repo.Backup, 0, len(records))
	for _, item := range records {
		result = append(result, &repo.Backup{ID: app.NewID("backup"), OperationID: operationID, CreatedAt: createdAt,
			FilePath: item.FilePath, BackupPath: item.BackupPath, FileExisted: item.Existed})
	}
	return result
}

type agent interface {
	ApplyTransaction(context.Context, *agentclient.TransactionRequest) (*agentclient.TransactionResponse, error)
}
type audit interface {
	UpdateError(id, status, code, message, stderr string) error
}

// Apply 只处理普通配置事务的失败审计。成功记录须等业务方完成元数据同步。
// 需要对账或确认 worker 代际的服务自行处理 Agent 的完整响应。
func Apply(ctx context.Context, client agent, ops audit, id string, changes []agentclient.FileChangeRequest, reload bool, prefix string) error {
	result, err := client.ApplyTransaction(ctx, &agentclient.TransactionRequest{OperationID: id, Changes: changes, TestNginx: true, ReloadNginx: reload})
	if err == nil && result == nil {
		err = errors.New("Agent 未返回文件事务确认")
	}
	if err != nil {
		var httpErr *agentclient.HTTPError
		if errors.As(err, &httpErr) && httpErr.StatusCode == http.StatusConflict {
			_ = ops.UpdateError(id, "failed", app.ErrConfigDrifted, "配置文件已被外部修改，请刷新后重试", "")
			return app.NewAppError(app.ErrConfigDrifted, "配置文件已被外部修改，请刷新后重试", nil)
		}
		_ = ops.UpdateError(id, "failed", app.ErrAgentUnavailable, err.Error(), "")
		return app.NewAppError(app.ErrAgentUnavailable, prefix+err.Error(), nil)
	}
	return nil
}
