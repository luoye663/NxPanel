// app 包的配置加载测试
package app

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// TestDefaultConfig 验证默认配置值的合理性
func TestDefaultConfig(t *testing.T) {
	cfg := defaultConfig()

	// 默认日志级别为 info
	if cfg.LogLevel != "info" {
		t.Errorf("默认 LogLevel 期望 info，实际 %s", cfg.LogLevel)
	}

	// 默认日志格式为 json
	if cfg.LogFormat != "json" {
		t.Errorf("默认 LogFormat 期望 json，实际 %s", cfg.LogFormat)
	}

	// 默认 API 监听地址
	if cfg.API.Listen != "127.0.0.1:8888" {
		t.Errorf("默认 API.Listen 期望 127.0.0.1:8888，实际 %s", cfg.API.Listen)
	}

	// 默认 Agent Socket 路径
	if cfg.Agent.SocketPath != "/run/nxpanel/agent.sock" {
		t.Errorf("默认 Agent.SocketPath 不正确: %s", cfg.Agent.SocketPath)
	}
	if cfg.Agent.MaxReadSize != "16M" {
		t.Errorf("默认 Agent.MaxReadSize 期望 16M，实际 %s", cfg.Agent.MaxReadSize)
	}
	if cfg.Agent.MaxDownloadSize != "256M" {
		t.Errorf("默认 Agent.MaxDownloadSize 期望 256M，实际 %s", cfg.Agent.MaxDownloadSize)
	}
	if cfg.Agent.DownloadTimeout != "2m" {
		t.Errorf("默认 Agent.DownloadTimeout 期望 2m，实际 %s", cfg.Agent.DownloadTimeout)
	}
	if cfg.Agent.Resources.CommandOutputMaxSize != "32M" || cfg.Agent.Resources.CommandDiagnosticMaxSize != "64K" || cfg.Agent.Resources.LogLineMaxSize != "64K" {
		t.Fatalf("默认 Agent resource 配置不正确: %+v", cfg.Agent.Resources)
	}
	if cfg.Agent.Archive.MaxEntries != 100000 || cfg.Agent.Archive.MaxInputSize != "2G" || cfg.Agent.Archive.MaxArchiveSize != "1G" || cfg.Agent.Archive.MaxExtractedSize != "2G" || cfg.Agent.Archive.MaxEntrySize != "512M" || cfg.Agent.Archive.MaxDepth != 64 || cfg.Agent.Archive.MaxCompressionRatio != 100 || cfg.Agent.Archive.Timeout != "30m" {
		t.Fatalf("默认 Agent archive 配置不正确: %+v", cfg.Agent.Archive)
	}

	// 默认 Nginx 主配置路径
	if cfg.Nginx.ConfPath != "" {
		t.Errorf("默认 Nginx.ConfPath 应为空（由 detect 自动检测），实际 %s", cfg.Nginx.ConfPath)
	}

	if cfg.Nginx.Version != "" {
		t.Errorf("默认 Nginx.Version 应为空，实际 %s", cfg.Nginx.Version)
	}
	if cfg.Nginx.IncludeInstalled {
		t.Error("默认 Nginx.IncludeInstalled 应为 false")
	}

	// 默认面板配置目录
	if cfg.Nginx.PanelDir != "/opt/nxpanel/nginx" {
		t.Errorf("默认 Nginx.PanelDir 不正确: %s", cfg.Nginx.PanelDir)
	}
	if cfg.API.RateLimit.AccountMaxFailures != 10 || cfg.API.RateLimit.GlobalMaxFailures != 100 {
		t.Fatalf("登录账号/全局预算默认值不正确: %+v", cfg.API.RateLimit)
	}
	if cfg.API.TwoFA.TempTokenMaxPerAccount != 3 || cfg.API.TwoFA.TempTokenMaxTotal != 1000 {
		t.Fatalf("2FA 临时令牌默认值不正确: %+v", cfg.API.TwoFA)
	}
	if cfg.API.Captcha.MaxConcurrent != 8 {
		t.Fatalf("CAPTCHA 并发默认值期望 8，实际 %d", cfg.API.Captcha.MaxConcurrent)
	}
	if cfg.API.AsyncJobs.ACMEMaxConcurrent != 2 || cfg.API.AsyncJobs.BackupMaxConcurrent != 2 || cfg.API.AsyncJobs.ManualQueueSize != 32 || cfg.API.AsyncJobs.ManualWorkers != 2 || cfg.API.AsyncJobs.ScheduledQueueSize != 128 || cfg.API.AsyncJobs.ScheduledWorkers != 2 || cfg.API.AsyncJobs.TaskReconcileInterval != "1m" {
		t.Fatalf("异步任务默认值不正确: %+v", cfg.API.AsyncJobs)
	}
	policy := cfg.Database.Retention.Policy()
	if policy.LoginAuditMaxAge != 2160*time.Hour || policy.LoginAuditMaxCount != 50000 || policy.ScheduledRunMaxAge != 720*time.Hour || policy.ScheduledRunMaxPerTask != 100 || policy.CleanupInterval != time.Hour {
		t.Fatalf("数据库保留默认值不正确: %+v", policy)
	}
}

func TestRetentionConfigYAMLEnvAndHardClamps(t *testing.T) {
	path := filepath.Join(t.TempDir(), "config.yaml")
	content := []byte(`database:
  retention:
    login_audit_max_age: "1h"
    login_audit_max_count: -5
    scheduled_task_runs_max_age: "999999h"
    scheduled_task_runs_max_per_task: 0
    cleanup_interval: "1s"
`)
	if err := os.WriteFile(path, content, 0644); err != nil {
		t.Fatalf("write config: %v", err)
	}
	t.Setenv("NXPANEL_DATABASE_RETENTION_LOGIN_AUDIT_MAX_COUNT", "200")
	t.Setenv("NXPANEL_DATABASE_RETENTION_SCHEDULED_TASK_RUNS_MAX_PER_TASK", "250")
	cfg, err := LoadConfig(path)
	if err != nil {
		t.Fatalf("LoadConfig() error = %v", err)
	}
	policy := cfg.Database.Retention.Policy()
	if policy.LoginAuditMaxAge != 24*time.Hour || policy.LoginAuditMaxCount != 200 {
		t.Fatalf("login audit policy = %+v", policy)
	}
	if policy.ScheduledRunMaxAge != 10*365*24*time.Hour || policy.ScheduledRunMaxPerTask != 250 || policy.CleanupInterval != time.Minute {
		t.Fatalf("scheduled run policy = %+v", policy)
	}
}

func TestAsyncJobEnvironmentOverrides(t *testing.T) {
	t.Setenv("NXPANEL_API_ASYNC_JOBS_ACME_MAX_CONCURRENT", "3")
	t.Setenv("NXPANEL_API_ASYNC_JOBS_BACKUP_MAX_CONCURRENT", "4")
	t.Setenv("NXPANEL_API_ASYNC_JOBS_MANUAL_QUEUE_SIZE", "12")
	t.Setenv("NXPANEL_API_ASYNC_JOBS_MANUAL_WORKERS", "5")
	t.Setenv("NXPANEL_API_ASYNC_JOBS_SCHEDULED_QUEUE_SIZE", "96")
	t.Setenv("NXPANEL_API_ASYNC_JOBS_SCHEDULED_WORKERS", "6")
	t.Setenv("NXPANEL_API_ASYNC_JOBS_TASK_RECONCILE_INTERVAL", "30s")
	cfg := defaultConfig()
	applyEnvOverrides(cfg)
	if cfg.API.AsyncJobs.ACMEMaxConcurrent != 3 || cfg.API.AsyncJobs.BackupMaxConcurrent != 4 || cfg.API.AsyncJobs.ManualQueueSize != 12 || cfg.API.AsyncJobs.ManualWorkers != 5 || cfg.API.AsyncJobs.ScheduledQueueSize != 96 || cfg.API.AsyncJobs.ScheduledWorkers != 6 || cfg.API.AsyncJobs.TaskReconcileInterval != "30s" {
		t.Fatalf("异步任务环境变量覆盖失败: %+v", cfg.API.AsyncJobs)
	}
}

func TestScheduledTaskReconcileIntervalClamp(t *testing.T) {
	tests := []struct {
		name  string
		value string
		want  time.Duration
	}{
		{name: "default empty", value: "", want: time.Minute},
		{name: "invalid default", value: "invalid", want: time.Minute},
		{name: "minimum", value: "1s", want: 5 * time.Second},
		{name: "normal", value: "30s", want: 30 * time.Second},
		{name: "maximum", value: "2h", want: time.Hour},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			cfg := AsyncJobConfig{TaskReconcileInterval: tc.value}
			if got := cfg.ScheduledTaskReconcileInterval(); got != tc.want {
				t.Fatalf("ScheduledTaskReconcileInterval()=%s want=%s", got, tc.want)
			}
		})
	}
}

func TestAgentBudgetEnvironmentOverrides(t *testing.T) {
	t.Setenv("NXPANEL_AGENT_RESOURCES_COMMAND_OUTPUT_MAX_SIZE", "8M")
	t.Setenv("NXPANEL_AGENT_RESOURCES_ACCESS_SCAN_MAX_LINES", "123")
	t.Setenv("NXPANEL_AGENT_RESOURCES_ACCESS_SCAN_MAX_PATHS", "321")
	t.Setenv("NXPANEL_AGENT_RESOURCES_ACCESS_SCAN_MAX_DISTINCT", "654")
	t.Setenv("NXPANEL_AGENT_ARCHIVE_MAX_ENTRIES", "99")
	t.Setenv("NXPANEL_AGENT_ARCHIVE_MAX_INPUT_SIZE", "12M")
	t.Setenv("NXPANEL_AGENT_ARCHIVE_TIMEOUT", "5m")
	cfg := defaultConfig()
	applyEnvOverrides(cfg)
	if cfg.Agent.Resources.CommandOutputMaxSize != "8M" || cfg.Agent.Resources.AccessScanMaxLines != 123 || cfg.Agent.Resources.AccessScanMaxPaths != 321 || cfg.Agent.Resources.AccessScanMaxDistinct != 654 {
		t.Fatalf("Agent resource 环境变量覆盖失败: %+v", cfg.Agent.Resources)
	}
	if cfg.Agent.Archive.MaxEntries != 99 || cfg.Agent.Archive.MaxInputSize != "12M" || cfg.Agent.Archive.Timeout != "5m" {
		t.Fatalf("Agent archive 环境变量覆盖失败: %+v", cfg.Agent.Archive)
	}
}

// TestLoadConfig_FileNotExist 配置文件不存在时应该返回默认值
func TestLoadConfig_FileNotExist(t *testing.T) {
	cfg, err := LoadConfig("/nonexistent/config.yaml")
	if err != nil {
		t.Fatalf("文件不存在时应返回默认配置，不应报错: %v", err)
	}

	if cfg.LogLevel != "info" {
		t.Errorf("文件不存在时应使用默认 LogLevel=info，实际 %s", cfg.LogLevel)
	}
}

// TestLoadConfig_ValidYAML 验证正常 YAML 文件的解析
func TestLoadConfig_ValidYAML(t *testing.T) {
	// 创建临时配置文件
	content := []byte(`
log_level: debug
log_format: text
data_dir: /tmp/test-data

api:
  listen: "0.0.0.0:9999"

agent:
  socket_path: /tmp/test.sock
  token: "test-secret-token"
  max_read_size: "8M"
  max_download_size: "128M"
  download_timeout: "90s"

nginx:
  bin: /usr/local/bin/nginx
  conf_path: /etc/nginx/nginx.conf
  panel_dir: /tmp/panel-nginx
`)

	tmpDir := t.TempDir()
	tmpFile := filepath.Join(tmpDir, "config.yaml")
	if err := os.WriteFile(tmpFile, content, 0644); err != nil {
		t.Fatalf("创建临时配置文件失败: %v", err)
	}

	cfg, err := LoadConfig(tmpFile)
	if err != nil {
		t.Fatalf("加载配置失败: %v", err)
	}

	// 验证 YAML 值被正确解析
	if cfg.LogLevel != "debug" {
		t.Errorf("LogLevel 期望 debug，实际 %s", cfg.LogLevel)
	}
	if cfg.LogFormat != "text" {
		t.Errorf("LogFormat 期望 text，实际 %s", cfg.LogFormat)
	}
	if cfg.DataDir != "/tmp/test-data" {
		t.Errorf("DataDir 期望 /tmp/test-data，实际 %s", cfg.DataDir)
	}
	if cfg.API.Listen != "0.0.0.0:9999" {
		t.Errorf("API.Listen 期望 0.0.0.0:9999，实际 %s", cfg.API.Listen)
	}
	if cfg.Agent.SocketPath != "/tmp/test.sock" {
		t.Errorf("Agent.SocketPath 期望 /tmp/test.sock，实际 %s", cfg.Agent.SocketPath)
	}
	if cfg.Agent.MaxReadSize != "8M" {
		t.Errorf("Agent.MaxReadSize 期望 8M，实际 %s", cfg.Agent.MaxReadSize)
	}
	if cfg.Agent.MaxDownloadSize != "128M" {
		t.Errorf("Agent.MaxDownloadSize 期望 128M，实际 %s", cfg.Agent.MaxDownloadSize)
	}
	if cfg.Agent.DownloadTimeout != "90s" {
		t.Errorf("Agent.DownloadTimeout 期望 90s，实际 %s", cfg.Agent.DownloadTimeout)
	}
	if cfg.Agent.Token != "test-secret-token" {
		t.Errorf("Agent.Token 不正确")
	}
	if cfg.Nginx.Bin != "/usr/local/bin/nginx" {
		t.Errorf("Nginx.Bin 不正确: %s", cfg.Nginx.Bin)
	}
}

// TestLoadConfig_EnvOverride 验证环境变量可以覆盖 YAML 配置
func TestLoadConfig_EnvOverride(t *testing.T) {
	// 创建临时配置文件（有值）
	content := []byte(`
log_level: info
api:
  listen: "127.0.0.1:8888"
agent:
  socket_path: /run/default.sock
  token: "yaml-token"
`)

	tmpDir := t.TempDir()
	tmpFile := filepath.Join(tmpDir, "config.yaml")
	if err := os.WriteFile(tmpFile, content, 0644); err != nil {
		t.Fatalf("创建临时配置文件失败: %v", err)
	}

	// 设置环境变量
	t.Setenv("NXPANEL_LOG_LEVEL", "error")
	t.Setenv("NXPANEL_API_LISTEN", "0.0.0.0:3000")
	t.Setenv("NXPANEL_AGENT_TOKEN", "env-override-token")
	t.Setenv("NXPANEL_AGENT_MAX_READ_SIZE", "12M")
	t.Setenv("NXPANEL_AGENT_MAX_DOWNLOAD_SIZE", "512M")
	t.Setenv("NXPANEL_AGENT_DOWNLOAD_TIMEOUT", "3m")
	t.Setenv("NXPANEL_API_RATE_LIMIT_ACCOUNT_MAX_FAILURES", "12")
	t.Setenv("NXPANEL_API_RATE_LIMIT_GLOBAL_MAX_FAILURES", "120")
	t.Setenv("NXPANEL_API_TWOFA_TEMP_TOKEN_MAX_PER_ACCOUNT", "4")
	t.Setenv("NXPANEL_API_TWOFA_TEMP_TOKEN_MAX_TOTAL", "400")
	t.Setenv("NXPANEL_API_CAPTCHA_MAX_CONCURRENT_VERIFICATIONS", "6")

	cfg, err := LoadConfig(tmpFile)
	if err != nil {
		t.Fatalf("加载配置失败: %v", err)
	}

	// 验证环境变量覆盖了 YAML 值
	if cfg.LogLevel != "error" {
		t.Errorf("环境变量覆盖后 LogLevel 期望 error，实际 %s", cfg.LogLevel)
	}
	if cfg.API.Listen != "0.0.0.0:3000" {
		t.Errorf("环境变量覆盖后 API.Listen 期望 0.0.0.0:3000，实际 %s", cfg.API.Listen)
	}
	if cfg.Agent.Token != "env-override-token" {
		t.Errorf("环境变量覆盖后 Agent.Token 不正确")
	}
	if cfg.Agent.MaxReadSize != "12M" {
		t.Errorf("环境变量覆盖后 Agent.MaxReadSize 期望 12M，实际 %s", cfg.Agent.MaxReadSize)
	}
	if cfg.Agent.MaxDownloadSize != "512M" {
		t.Errorf("环境变量覆盖后 Agent.MaxDownloadSize 期望 512M，实际 %s", cfg.Agent.MaxDownloadSize)
	}
	if cfg.Agent.DownloadTimeout != "3m" {
		t.Errorf("环境变量覆盖后 Agent.DownloadTimeout 期望 3m，实际 %s", cfg.Agent.DownloadTimeout)
	}
	if cfg.API.RateLimit.AccountMaxFailures != 12 || cfg.API.RateLimit.GlobalMaxFailures != 120 {
		t.Fatalf("登录预算环境变量覆盖失败: %+v", cfg.API.RateLimit)
	}
	if cfg.API.TwoFA.TempTokenMaxPerAccount != 4 || cfg.API.TwoFA.TempTokenMaxTotal != 400 {
		t.Fatalf("2FA 临时令牌环境变量覆盖失败: %+v", cfg.API.TwoFA)
	}
	if cfg.API.Captcha.MaxConcurrent != 6 {
		t.Fatalf("CAPTCHA 并发环境变量覆盖失败: %d", cfg.API.Captcha.MaxConcurrent)
	}
	// 未被环境变量覆盖的字段应保持 YAML 中的值
	if cfg.Agent.SocketPath != "/run/default.sock" {
		t.Errorf("未被覆盖的 Agent.SocketPath 应保持 YAML 值")
	}
}

// TestLoadConfig_InvalidYAML 验证无效 YAML 返回错误
func TestLoadConfig_InvalidYAML(t *testing.T) {
	content := []byte(`
log_level: [invalid
  broken yaml
`)

	tmpDir := t.TempDir()
	tmpFile := filepath.Join(tmpDir, "config.yaml")
	if err := os.WriteFile(tmpFile, content, 0644); err != nil {
		t.Fatalf("创建临时配置文件失败: %v", err)
	}

	_, err := LoadConfig(tmpFile)
	if err == nil {
		t.Error("无效 YAML 应返回错误")
	}
}

// TestLoadConfig_PartialYAML 验证部分 YAML 字段使用默认值
func TestLoadConfig_PartialYAML(t *testing.T) {
	// 只设置部分字段，其他应使用默认值
	content := []byte(`
api:
  listen: "0.0.0.0:8080"
`)

	tmpDir := t.TempDir()
	tmpFile := filepath.Join(tmpDir, "config.yaml")
	if err := os.WriteFile(tmpFile, content, 0644); err != nil {
		t.Fatalf("创建临时配置文件失败: %v", err)
	}

	cfg, err := LoadConfig(tmpFile)
	if err != nil {
		t.Fatalf("加载配置失败: %v", err)
	}

	// 设置了 api.listen
	if cfg.API.Listen != "0.0.0.0:8080" {
		t.Errorf("API.Listen 期望 0.0.0.0:8080，实际 %s", cfg.API.Listen)
	}
	// 未设置的字段应使用默认值
	if cfg.LogLevel != "info" {
		t.Errorf("未设置的 LogLevel 应使用默认值 info，实际 %s", cfg.LogLevel)
	}
}

func TestServiceLogPathResolution(t *testing.T) {
	tmpDir := t.TempDir()
	cfg := defaultConfig()
	cfg.DataDir = tmpDir

	if got := cfg.APILogPath(); got != filepath.Join(tmpDir, "logs", "api.log") {
		t.Fatalf("API 默认日志路径不正确: %s", got)
	}
	if got := cfg.AgentLogPath(); got != filepath.Join(tmpDir, "logs", "agent.log") {
		t.Fatalf("Agent 默认日志路径不正确: %s", got)
	}

	cfg.LogFile = filepath.Join(tmpDir, "logs", "shared.log")
	if got := cfg.APILogPath(); got != cfg.LogFile {
		t.Fatalf("兼容顶层 log_file 时 API 路径不正确: %s", got)
	}
	if got := cfg.AgentLogPath(); got != cfg.LogFile {
		t.Fatalf("兼容顶层 log_file 时 Agent 路径不正确: %s", got)
	}

	cfg.ServiceLogs.APILogFile = filepath.Join(tmpDir, "api-custom.log")
	cfg.ServiceLogs.AgentLogFile = filepath.Join(tmpDir, "agent-custom.log")
	if got := cfg.APILogPath(); got != cfg.ServiceLogs.APILogFile {
		t.Fatalf("service_logs.api_log_file 优先级不正确: %s", got)
	}
	if got := cfg.AgentLogPath(); got != cfg.ServiceLogs.AgentLogFile {
		t.Fatalf("service_logs.agent_log_file 优先级不正确: %s", got)
	}
}

func TestWriteBack_NullToValue(t *testing.T) {
	content := []byte(`nginx:
  bin: /usr/bin/openresty
  conf_path:
  panel_dir: /opt/nxpanel/nginx
`)
	tmpDir := t.TempDir()
	tmpFile := filepath.Join(tmpDir, "config.yaml")
	if err := os.WriteFile(tmpFile, content, 0644); err != nil {
		t.Fatalf("创建临时配置文件失败: %v", err)
	}

	cfg, err := LoadConfig(tmpFile)
	if err != nil {
		t.Fatalf("加载配置失败: %v", err)
	}
	cfg.ConfigFile = tmpFile
	cfg.Nginx.ConfPath = "/usr/local/openresty/nginx/conf/nginx.conf"

	if err := cfg.WriteBack(); err != nil {
		t.Fatalf("WriteBack 失败: %v", err)
	}

	written, err := os.ReadFile(tmpFile)
	if err != nil {
		t.Fatalf("读取写回文件失败: %v", err)
	}

	got := string(written)
	if strings.Contains(got, "!!null") {
		t.Errorf("写回内容不应包含 !!null，实际:\n%s", got)
	}
	if !strings.Contains(got, "/usr/local/openresty/nginx/conf/nginx.conf") {
		t.Errorf("写回内容应包含正确的 conf_path，实际:\n%s", got)
	}
}

func TestWriteBack_BoolValue(t *testing.T) {
	content := []byte(`nginx:
  bin: /usr/bin/openresty
  conf_path: /etc/nginx/nginx.conf
  include_installed: false
`)
	tmpDir := t.TempDir()
	tmpFile := filepath.Join(tmpDir, "config.yaml")
	if err := os.WriteFile(tmpFile, content, 0644); err != nil {
		t.Fatalf("创建临时配置文件失败: %v", err)
	}

	cfg, err := LoadConfig(tmpFile)
	if err != nil {
		t.Fatalf("加载配置失败: %v", err)
	}
	cfg.ConfigFile = tmpFile
	cfg.Nginx.IncludeInstalled = true

	if err := cfg.WriteBack(); err != nil {
		t.Fatalf("WriteBack 失败: %v", err)
	}

	written, err := os.ReadFile(tmpFile)
	if err != nil {
		t.Fatalf("读取写回文件失败: %v", err)
	}

	got := string(written)
	if strings.Contains(got, `"true"`) {
		t.Errorf("include_installed 不应写为带引号的字符串，实际:\n%s", got)
	}
	if !strings.Contains(got, "include_installed: true") {
		t.Errorf("include_installed 应写为布尔值 true，实际:\n%s", got)
	}
}

func TestWriteBack_BoolValue_False(t *testing.T) {
	content := []byte(`nginx:
  bin: /usr/bin/openresty
  conf_path: /etc/nginx/nginx.conf
  include_installed: true
`)
	tmpDir := t.TempDir()
	tmpFile := filepath.Join(tmpDir, "config.yaml")
	if err := os.WriteFile(tmpFile, content, 0644); err != nil {
		t.Fatalf("创建临时配置文件失败: %v", err)
	}

	cfg, err := LoadConfig(tmpFile)
	if err != nil {
		t.Fatalf("加载配置失败: %v", err)
	}
	cfg.ConfigFile = tmpFile
	cfg.Nginx.IncludeInstalled = false

	if err := cfg.WriteBack(); err != nil {
		t.Fatalf("WriteBack 失败: %v", err)
	}

	written, err := os.ReadFile(tmpFile)
	if err != nil {
		t.Fatalf("读取写回文件失败: %v", err)
	}

	got := string(written)
	if strings.Contains(got, `"false"`) {
		t.Errorf("include_installed 不应写为带引号的字符串，实际:\n%s", got)
	}
	if !strings.Contains(got, "include_installed: false") {
		t.Errorf("include_installed 应写为布尔值 false，实际:\n%s", got)
	}
}

func TestWriteBack_RemovesLegacyHTTPRedirect(t *testing.T) {
	content := []byte(`api:
  tls:
    enabled: true
    cert: ""
    key: ""
    cert_validity: "8760h"
    http_redirect: "18888"
`)
	tmpDir := t.TempDir()
	tmpFile := filepath.Join(tmpDir, "config.yaml")
	if err := os.WriteFile(tmpFile, content, 0644); err != nil {
		t.Fatalf("创建临时配置文件失败: %v", err)
	}

	cfg, err := LoadConfig(tmpFile)
	if err != nil {
		t.Fatalf("加载配置失败: %v", err)
	}
	cfg.ConfigFile = tmpFile

	if err := cfg.WriteBack(); err != nil {
		t.Fatalf("WriteBack 失败: %v", err)
	}

	written, err := os.ReadFile(tmpFile)
	if err != nil {
		t.Fatalf("读取写回文件失败: %v", err)
	}

	got := string(written)
	if strings.Contains(got, "http_redirect") {
		t.Errorf("写回内容不应包含遗留 http_redirect，实际:\n%s", got)
	}
}

func TestReloadFromDisk(t *testing.T) {
	tmpDir := t.TempDir()
	tmpFile := filepath.Join(tmpDir, "config.yaml")

	initial := []byte(`nginx:
  bin: /usr/bin/openresty
  conf_path:
  version: ""
`)
	os.WriteFile(tmpFile, initial, 0644)

	cfg, err := LoadConfig(tmpFile)
	if err != nil {
		t.Fatalf("加载配置失败: %v", err)
	}
	cfg.ConfigFile = tmpFile

	if cfg.Nginx.ConfPath != "" {
		t.Fatalf("初始 ConfPath 应为空")
	}

	updated := []byte(`nginx:
  bin: /usr/bin/openresty
  conf_path: /usr/local/openresty/nginx/conf/nginx.conf
  version: openresty/1.25.3.1
  include_installed: true
`)
	os.WriteFile(tmpFile, updated, 0644)

	if err := cfg.ReloadFromDisk(); err != nil {
		t.Fatalf("ReloadFromDisk 失败: %v", err)
	}

	if cfg.Nginx.ConfPath != "/usr/local/openresty/nginx/conf/nginx.conf" {
		t.Errorf("ConfPath = %q, want /usr/local/openresty/nginx/conf/nginx.conf", cfg.Nginx.ConfPath)
	}
	if cfg.Nginx.Version != "openresty/1.25.3.1" {
		t.Errorf("Version = %q, want openresty/1.25.3.1", cfg.Nginx.Version)
	}
	if !cfg.Nginx.IncludeInstalled {
		t.Error("IncludeInstalled 应为 true")
	}
}

func TestEnvOverrideParsingCompatibility(t *testing.T) {
	cfg := defaultConfig()
	cfg.API.Listen = "from-yaml"
	cfg.API.MaxSessions = 42
	cfg.API.PublicHealth = true
	t.Setenv("NXPANEL_API_LISTEN", "")
	t.Setenv("NXPANEL_API_MAX_SESSIONS", "x")
	t.Setenv("NXPANEL_API_PUBLIC_HEALTH", "TRUE")
	t.Setenv("NXPANEL_API_TRUSTED_PROXIES", "a, b,")
	t.Setenv("NXPANEL_API_INGRESS_REQUEST_RATE", "1.25")
	t.Setenv("NXPANEL_AGENT_ARCHIVE_MAX_ENTRIES", "4294967296")
	applyEnvOverrides(cfg)
	if cfg.API.Listen != "from-yaml" || cfg.API.MaxSessions != 42 || cfg.API.PublicHealth ||
		strings.Join(cfg.API.TrustedProxies, "|") != "a| b|" || cfg.API.Ingress.RequestRate != 1.25 || cfg.Agent.Archive.MaxEntries != 4294967296 {
		t.Fatal("环境覆盖的空值、布尔值、列表或数字解析语义发生变化")
	}
}

func TestWriteBackAtomicPreservesModeAndConcurrentReload(t *testing.T) {
	tmpDir := t.TempDir()
	tmpFile := filepath.Join(tmpDir, "config.yaml")
	initial := []byte("api:\n  login_path: /nx-testgate\nnginx:\n  bin: /usr/sbin/nginx\n  conf_path: /etc/nginx/nginx.conf\n")
	if err := os.WriteFile(tmpFile, initial, 0640); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(tmpFile, 0640); err != nil {
		t.Fatal(err)
	}

	cfg, err := LoadConfigReadOnly(tmpFile)
	if err != nil {
		t.Fatalf("LoadConfigReadOnly 失败: %v", err)
	}
	cfg.ConfigFile = tmpFile

	done := make(chan struct{})
	errCh := make(chan error, 8)
	go func() {
		defer close(done)
		for i := 0; i < 10; i++ {
			if err := cfg.WriteBack(); err != nil {
				errCh <- err
				return
			}
		}
	}()
	for i := 0; i < 10; i++ {
		if err := cfg.ReloadFromDisk(); err != nil {
			t.Fatalf("并发 ReloadFromDisk 失败: %v", err)
		}
		_ = cfg.NginxSnapshot()
	}
	<-done
	close(errCh)
	for err := range errCh {
		t.Fatalf("并发 WriteBack 失败: %v", err)
	}

	info, err := os.Stat(tmpFile)
	if err != nil {
		t.Fatal(err)
	}
	if got := info.Mode().Perm(); got != 0640 {
		t.Fatalf("WriteBack 后权限被破坏: got %o, want 0640", got)
	}
}
