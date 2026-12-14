// Package agentproto 定义 API 客户端与特权 Agent 共享的 Unix Socket JSON 协议。
// 本包仅保留两端字段及标签一致的类型，不依赖任一进程的业务实现。
package agentproto

type AgentResponse struct {
	OK    bool   `json:"ok"`
	Data  any    `json:"data,omitempty"`
	Error string `json:"error,omitempty"`
}

type NginxDetectRequest struct {
	NginxBin string `json:"nginx_bin"` // 为空时由 agent 自动查找
}

type NginxReloadRequest struct {
	TestBeforeReload bool `json:"test_before_reload"` // 是否在 reload 前先测试
}

type EnsureIncludeRequest struct {
	ConfirmModifyMainConf bool `json:"confirm_modify_main_conf"` // 是否确认修改主配置
}

type EnsureIncludeResponse struct {
	Installed bool   `json:"installed"`  // 是否已安装
	Changed   bool   `json:"changed"`    // 是否有变更
	EntryFile string `json:"entry_file"` // 入口文件路径
}

type SSLInspectResponse struct {
	Subject    string   `json:"subject"`
	Issuer     string   `json:"issuer"`
	NotBefore  string   `json:"not_before"`
	NotAfter   string   `json:"not_after"`
	DNSNames   []string `json:"dns_names"`
	CertSHA256 string   `json:"cert_sha256"`
	KeySHA256  string   `json:"key_sha256,omitempty"`
}

type LogTailRequest struct {
	Path     string `json:"path"`      // 日志文件路径（由站点记录确定）
	MaxLines int    `json:"max_lines"` // 最大行数
	MaxBytes int64  `json:"max_bytes"` // 最大读取字节数
}

type LogTruncateRequest struct {
	Path string `json:"path"` // 日志文件路径（由站点记录确定）
}

type LogSearchRequest struct {
	Path          string `json:"path"`
	Keyword       string `json:"keyword"`
	MaxBytes      int64  `json:"max_bytes"`
	MaxLines      int    `json:"max_lines"`
	CaseSensitive bool   `json:"case_sensitive"`
}

type LogSearchResponse struct {
	Lines     []string `json:"lines"`
	Matched   int      `json:"matched"`
	Truncated bool     `json:"truncated"`
	MaxBytes  int64    `json:"max_bytes"`
}

type RotatedLogListRequest struct {
	BasePath string `json:"base_path"`
}

type RotatedLogTailRequest struct {
	BasePath string `json:"base_path"`
	Name     string `json:"name"`
	MaxLines int    `json:"max_lines"`
	MaxBytes int64  `json:"max_bytes"`
}

type RotatedLogRemoveRequest struct {
	BasePath string `json:"base_path"`
	Name     string `json:"name"`
}

type RotatedLogItem struct {
	Name       string `json:"name"`
	Path       string `json:"path"`
	Size       int64  `json:"size"`
	ModTime    string `json:"mod_time"`
	Compressed bool   `json:"compressed"`
}

type NginxLogRotateRunRequest struct {
	MinSize  string `json:"min_size"`
	MaxCount int    `json:"max_count"`
	MaxAge   string `json:"max_age"`
}

type SiteBackupCreateRequest struct {
	SiteID        string   `json:"site_id"`
	PrimaryDomain string   `json:"primary_domain"`
	BackupType    string   `json:"backup_type"`
	OutputPath    string   `json:"output_path"`
	ConfigPaths   []string `json:"config_paths"`
	RootPath      string   `json:"root_path"`
	SSLPaths      []string `json:"ssl_paths"`
}

type SiteBackupCreateResponse struct {
	Path   string `json:"path"`
	Size   int64  `json:"size"`
	SHA256 string `json:"sha256"`
}

type SiteBackupRestoreRequest struct {
	SiteID           string   `json:"site_id"`
	BackupPath       string   `json:"backup_path"`
	RestoreConfig    bool     `json:"restore_config"`
	RestoreRoot      bool     `json:"restore_root"`
	RestoreSSL       bool     `json:"restore_ssl"`
	ConfigPaths      []string `json:"config_paths"`
	RootPath         string   `json:"root_path"`
	SSLPaths         []string `json:"ssl_paths"`
	ReloadNginx      bool     `json:"reload_nginx"`
	PolicyHTTPConfig *string  `json:"policy_http_config,omitempty"`
}

type FileEntry struct {
	Name    string `json:"name"`
	Size    int64  `json:"size"`
	ModTime string `json:"mod_time"`
	IsDir   bool   `json:"is_dir"`
	Mode    string `json:"mode"`
	Owner   string `json:"owner"`
	Group   string `json:"group"`
}

type FilesListResponse struct {
	Entries []FileEntry `json:"entries"`
}

type FilesReadResponse struct {
	ContentBase64 string `json:"content_base64"`
	Size          int64  `json:"size"`
	Encoding      string `json:"encoding"`
}

type FilesChmodRequest struct {
	Path      string `json:"path"`
	Mode      string `json:"mode"`
	Recursive bool   `json:"recursive"`
}

type FilesChownRequest struct {
	Path      string `json:"path"`
	Owner     string `json:"owner"`
	Group     string `json:"group"`
	Recursive bool   `json:"recursive"`
}

type FilesCompressRequest struct {
	Paths      []string `json:"paths"`
	OutputPath string   `json:"output_path"`
	Format     string   `json:"format"`
}

type FilesExtractRequest struct {
	ArchivePath string `json:"archive_path"`
	DestDir     string `json:"dest_dir"`
}

type FilesCopyRequest struct {
	Paths   []string `json:"paths"`
	DestDir string   `json:"dest_dir"`
}

type ConfigWriteBackField struct {
	Key   string `json:"key"`
	Value string `json:"value"`
}

type ConfigWriteBackRequest struct {
	Fields []ConfigWriteBackField `json:"fields"`
}

type ServiceLogRequest struct {
	Service  string `json:"service"`
	MaxLines int    `json:"max_lines"`
}

type TaskLogListResponse struct {
	Tasks []TaskLogEntry `json:"tasks"`
}

type TaskLogEntry struct {
	Name    string `json:"name"`
	Type    string `json:"type"`
	Label   string `json:"label"`
	Size    int64  `json:"size"`
	ModTime string `json:"mod_time"`
}

type TaskLogRequest struct {
	Name     string `json:"name"`
	MaxLines int    `json:"max_lines"`
}
