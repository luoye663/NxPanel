// agentclient 包 — API 调用 Agent 的客户端类型定义
//
// 定义 agent RPC 的请求和响应类型，供 client.go 使用。
package agentclient

import (
	"github.com/luoye663/nxpanel/internal/accessanalysis"
	"github.com/luoye663/nxpanel/internal/agentproto"
)

// ============================================================
// 通用类型
// ============================================================

// AgentResponse agent 的统一响应格式
type AgentResponse = agentproto.AgentResponse

// ============================================================
// 文件事务类型
// ============================================================

// FileChangeRequest 文件变更请求
type FileChangeRequest struct {
	Type                  string `json:"type"`                     // write, remove, symlink, mkdir, truncate
	Path                  string `json:"path"`                     // 目标文件路径
	Target                string `json:"target,omitempty"`         // symlink 目标
	ContentBase64         string `json:"content_base64,omitempty"` // base64 编码的内容
	Perm                  uint32 `json:"perm,omitempty"`           // 文件权限
	RequireMarker         string `json:"require_marker,omitempty"` // 要求文件包含的标记
	ExpectedHash          string `json:"expected_hash,omitempty"`
	MaintenanceTransition bool   `json:"maintenance_transition,omitempty"`
	FollowSymlink         bool   `json:"follow_symlink,omitempty"`
}

// TransactionRequest 文件事务请求
type TransactionRequest struct {
	OperationID    string              `json:"operation_id"`
	Changes        []FileChangeRequest `json:"changes"`
	TestNginx      bool                `json:"test_nginx"`
	ReloadNginx    bool                `json:"reload_nginx"`
	ConfirmReload  bool                `json:"confirm_reload,omitempty"`
	PreserveBackup bool                `json:"preserve_backup,omitempty"`
	TimeoutSeconds int                 `json:"timeout_seconds"`
}

// BackupRecord 文件备份记录
type BackupRecord struct {
	FilePath   string `json:"file_path"`
	BackupPath string `json:"backup_path"`
	Existed    bool   `json:"file_existed"`
}

// TransactionResponse 文件事务响应
type TransactionResponse struct {
	Backups []BackupRecord `json:"backups"`
}

// ============================================================
// 健康检查类型
// ============================================================

// HealthResponse 健康检查响应
type HealthResponse struct {
	Status  string `json:"status"`
	Service string `json:"service"`
	Version string `json:"version"`
}

// ============================================================
// Nginx detect 类型
// ============================================================

// NginxDetectRequest Nginx 检测请求
type NginxDetectRequest = agentproto.NginxDetectRequest

// NginxDetectResponse Nginx 检测响应
type NginxDetectResponse struct {
	Bin          string          `json:"bin"`       // 二进制路径
	Version      string          `json:"version"`   // 版本号
	ConfPath     string          `json:"conf_path"` // 主配置文件路径
	Prefix       string          `json:"prefix"`    // Nginx prefix 路径
	TestOK       bool            `json:"test_ok"`   // nginx -t 是否通过
	Stderr       string          `json:"stderr"`    // nginx -t 的 stderr
	WebUser      string          `json:"web_user"`  // Nginx 运行用户
	WebGroup     string          `json:"web_group"` // Nginx 运行组
	Capabilities map[string]bool `json:"capabilities"`
}

// NginxTestResponse nginx -t 测试响应
type NginxTestResponse struct {
	OK     bool   `json:"ok"`
	Stdout string `json:"stdout"`
	Stderr string `json:"stderr"`
}

// NginxReloadRequest nginx reload 请求
type NginxReloadRequest = agentproto.NginxReloadRequest

// NginxReloadResponse nginx reload 响应
type NginxReloadResponse struct {
	OK bool `json:"ok"`
}

// EnsureIncludeRequest 安装 include 入口请求
type EnsureIncludeRequest = agentproto.EnsureIncludeRequest

// EnsureIncludeResponse 安装 include 入口响应
type EnsureIncludeResponse = agentproto.EnsureIncludeResponse

// ============================================================
// SSL inspect 类型
// ============================================================

// SSLInspectRequest SSL 证书检查请求（PEM 内容模式）
type SSLInspectRequest struct {
	CertPEM string `json:"cert_pem"` // PEM 编码的证书内容
	KeyPEM  string `json:"key_pem"`  // PEM 编码的私钥内容
}

// SSLInspectFilesRequest SSL 证书检查请求（文件路径模式）
type SSLInspectFilesRequest struct {
	CertPath string `json:"cert_path"` // 证书文件路径
	KeyPath  string `json:"key_path"`  // 私钥文件路径
}

// SSLInspectResponse SSL 证书检查响应
type SSLInspectResponse = agentproto.SSLInspectResponse

// ============================================================
// 日志操作类型
// ============================================================

// LogTailRequest 日志尾部读取请求
type LogTailRequest = agentproto.LogTailRequest

// LogTailResponse 日志尾部读取响应
type LogTailResponse struct {
	Lines     []string `json:"lines"`
	Truncated bool     `json:"truncated"`
	Path      string   `json:"path,omitempty"`
}

// LogTruncateRequest 日志清空请求
type LogTruncateRequest = agentproto.LogTruncateRequest

// LogTruncateResponse 日志清空响应
type LogTruncateResponse struct {
	OK bool `json:"ok"`
}

type LogSearchRequest = agentproto.LogSearchRequest

type LogSearchResponse = agentproto.LogSearchResponse

type RotatedLogListRequest = agentproto.RotatedLogListRequest

type RotatedLogTailRequest = agentproto.RotatedLogTailRequest

type RotatedLogRemoveRequest = agentproto.RotatedLogRemoveRequest

type RotatedLogItem = agentproto.RotatedLogItem

type RotatedLogListResponse struct {
	Items []RotatedLogItem `json:"items"`
}

type NginxLogRotateRunRequest = agentproto.NginxLogRotateRunRequest

type NginxLogRotateRunResponse struct {
	RotatedCount int    `json:"rotated_count"`
	RemovedCount int    `json:"removed_count"`
	ReopenOK     bool   `json:"reopen_ok"`
	Message      string `json:"message"`
}

type AccessAnalysisScanRequest = accessanalysis.AgentScanRequest
type AccessAnalysisScanResponse = accessanalysis.AgentScanResponse
type AccessAnalysisFormatDetectRequest = accessanalysis.AgentFormatDetectRequest
type AccessAnalysisFormatDetectResponse = accessanalysis.FormatDetectResponse

// ============================================================
// 站点备份类型
// ============================================================

type SiteBackupCreateRequest = agentproto.SiteBackupCreateRequest

type SiteBackupCreateResponse = agentproto.SiteBackupCreateResponse

type SiteBackupRestoreRequest = agentproto.SiteBackupRestoreRequest

// ============================================================
// 文件管理类型（文件管理器）
// ============================================================

// FileEntry 文件/目录条目
type FileEntry = agentproto.FileEntry

// FilesListResponse 列出目录响应
type FilesListResponse = agentproto.FilesListResponse

// FilesRootsResponse 白名单根目录列表响应
type FilesRootsResponse struct {
	Roots []string `json:"roots"`
}

// FilesReadResponse 读取文件响应
type FilesReadResponse = agentproto.FilesReadResponse

// FilesChmodRequest 修改权限请求
type FilesChmodRequest = agentproto.FilesChmodRequest

// FilesChownRequest 修改所有者请求
type FilesChownRequest = agentproto.FilesChownRequest

// FilesCompressRequest 压缩请求
type FilesCompressRequest = agentproto.FilesCompressRequest

// FilesExtractRequest 解压请求
type FilesExtractRequest = agentproto.FilesExtractRequest

// FilesCopyRequest 批量复制请求
type FilesCopyRequest = agentproto.FilesCopyRequest

type FilesBatchRequest = agentproto.FilesBatchRequest
type FilesMoveBatchRequest = agentproto.FilesMoveBatchRequest
type FilesBatchResponse = agentproto.FilesBatchResponse

// NginxDumpRequest nginx -T 输出请求
type NginxDumpRequest struct{}

// NginxDumpResponse nginx -T 输出响应
type NginxDumpResponse struct {
	Stdout string `json:"stdout"`
	Stderr string `json:"stderr"`
}

// NginxReopenResponse nginx -s reopen 响应
type NginxReopenResponse struct {
	OK     bool   `json:"ok"`
	Stdout string `json:"stdout"`
	Stderr string `json:"stderr"`
}

// ConfigWriteBackField 单个配置回写字段
type ConfigWriteBackField = agentproto.ConfigWriteBackField

// ConfigWriteBackRequest 配置回写请求
type ConfigWriteBackRequest = agentproto.ConfigWriteBackRequest

// ServiceLogRequest 服务运行日志请求
type ServiceLogRequest = agentproto.ServiceLogRequest

// TaskLogListResponse 任务日志类型列表响应
type TaskLogListResponse = agentproto.TaskLogListResponse

// TaskLogEntry 任务日志条目
type TaskLogEntry = agentproto.TaskLogEntry

// TaskLogRequest 任务日志读取/清空请求
type TaskLogRequest = agentproto.TaskLogRequest
