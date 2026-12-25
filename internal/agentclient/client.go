// agentclient 包 — Agent Unix Socket HTTP 客户端
//
// Client 是 API 层调用 agent 的客户端，通过 Unix Socket HTTP 通信。
//
// 使用方式：
//
//	client := agentclient.New("/run/nxpanel/agent.sock", "my-secret-token")
//	resp, err := client.Health(ctx)
//	result, err := client.ApplyTransaction(ctx, req)
package agentclient

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"mime/multipart"
	"net/http"
	"net/url"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"github.com/luoye663/nxpanel/internal/accessanalysis"
	"github.com/luoye663/nxpanel/internal/agentproto"
)

const (
	accessAnalysisHardInputBytes   = int64(64 * 1024 * 1024)
	accessAnalysisMaxResponseBytes = int64(128 * 1024 * 1024)
	accessAnalysisResponseBase     = int64(1024 * 1024)
	agentErrorBodyMaxBytes         = int64(64 * 1024)
	defaultLongRPCTimeout          = 30 * time.Minute
)

// Client 是 agent 的 HTTP 客户端
type Client struct {
	socketPath     string        // Unix Socket 路径
	token          string        // agent 认证 token
	defaultTimeout time.Duration // 常规控制类 RPC 默认超时
	httpClient     *http.Client  // HTTP 客户端（Timeout=0，由各 RPC context 控制，避免截断流式下载）
	closeOnce      sync.Once
}

// CloseIdleConnections closes pooled Unix socket connections. It is safe to call repeatedly.
func (c *Client) CloseIdleConnections() {
	if c == nil {
		return
	}
	c.closeOnce.Do(func() {
		if c.httpClient != nil {
			c.httpClient.CloseIdleConnections()
		}
	})
}

// Close implements lifecycle cleanup for the client transport.
func (c *Client) Close() error {
	c.CloseIdleConnections()
	return nil
}

type HTTPError struct {
	StatusCode int
	Message    string
}

func (e *HTTPError) Error() string {
	return fmt.Sprintf("agent returned HTTP %d: %s", e.StatusCode, e.Message)
}

// New 创建 agent 客户端
//
// 参数：
//   - socketPath: agent Unix Socket 路径
//   - token: agent 共享密钥
func New(socketPath, token string, clientTimeout, dialTimeout, idleConnTimeout time.Duration) *Client {
	transport := newUnixSocketTransport(socketPath, dialTimeout, idleConnTimeout)
	return &Client{
		socketPath:     socketPath,
		token:          token,
		defaultTimeout: clientTimeout,
		httpClient: &http.Client{
			Transport: transport,
		},
	}
}

func (c *Client) withDefaultTimeout(ctx context.Context) (context.Context, context.CancelFunc) {
	if c.defaultTimeout <= 0 {
		return ctx, func() {}
	}
	return context.WithTimeout(ctx, c.defaultTimeout)
}

func (c *Client) withLongTimeout(ctx context.Context, fallback time.Duration) (context.Context, context.CancelFunc) {
	if _, hasDeadline := ctx.Deadline(); hasDeadline {
		return ctx, func() {}
	}
	timeout := fallback
	if c.defaultTimeout > timeout {
		timeout = c.defaultTimeout
	}
	if timeout <= 0 {
		return ctx, func() {}
	}
	return context.WithTimeout(ctx, timeout)
}

// NewWithDefaults 创建使用默认超时的 agent 客户端（测试用）
func NewWithDefaults(socketPath, token string) *Client {
	return New(socketPath, token, 30*time.Second, 3*time.Second, 30*time.Second)
}

// Health 调用 agent 健康检查
//
// GET /internal/v1/health
func (c *Client) Health(ctx context.Context) (*HealthResponse, error) {
	var resp rpcResponse
	if err := c.get(ctx, "/internal/v1/health", &resp); err != nil {
		return nil, fmt.Errorf("agent 健康检查失败: %w", err)
	}
	if !resp.OK {
		return nil, fmt.Errorf("agent 健康检查返回错误: %s", resp.Error)
	}
	return decodeResult[HealthResponse](resp.Data, "解析健康检查响应失败")
}

// ApplyTransaction 调用 agent 应用文件事务
//
// POST /internal/v1/transactions/apply
func (c *Client) ApplyTransaction(ctx context.Context, req *TransactionRequest) (*TransactionResponse, error) {
	return postResult[TransactionResponse](ctx, c, "/internal/v1/transactions/apply", req, "文件事务", "解析事务响应失败")
}

func IsTransactionRejected(err error) bool {
	var response *HTTPError
	return errors.As(err, &response) && (response.StatusCode == http.StatusConflict ||
		response.StatusCode == http.StatusBadRequest || strings.Contains(response.Message, "（已回滚）"))
}

// ============================================================
// Nginx 操作方法
// ============================================================

// DetectNginx 调用 agent 检测 Nginx
//
// POST /internal/v1/nginx/detect
func (c *Client) DetectNginx(ctx context.Context, req *NginxDetectRequest) (*NginxDetectResponse, error) {
	return postResult[NginxDetectResponse](ctx, c, "/internal/v1/nginx/detect", req, "Nginx 检测", "解析检测响应失败")
}

// TestNginx 调用 agent 执行 nginx -t
//
// POST /internal/v1/nginx/test
func (c *Client) TestNginx(ctx context.Context) (*NginxTestResponse, error) {
	return postResult[NginxTestResponse](ctx, c, "/internal/v1/nginx/test", nil, "nginx -t ", "解析测试响应失败")
}

// ReloadNginx 调用 agent 执行 nginx -s reload
//
// POST /internal/v1/nginx/reload
func (c *Client) ReloadNginx(ctx context.Context, req *NginxReloadRequest) (*NginxReloadResponse, error) {
	return postResult[NginxReloadResponse](ctx, c, "/internal/v1/nginx/reload", req, "nginx reload ", "解析 reload 响应失败")
}

// EnsureInclude 调用 agent 安装 include 入口
//
// POST /internal/v1/nginx/ensure-include
func (c *Client) EnsureInclude(ctx context.Context, req *EnsureIncludeRequest) (*EnsureIncludeResponse, error) {
	return postResult[EnsureIncludeResponse](ctx, c, "/internal/v1/nginx/ensure-include", req, "安装 include ", "解析 include 响应失败")
}

// ============================================================
// SSL 操作方法
// ============================================================

// SSLInspect 调用 agent 检查 SSL 证书（PEM 内容模式）
//
// POST /internal/v1/ssl/inspect
func (c *Client) SSLInspect(ctx context.Context, req *SSLInspectRequest) (*SSLInspectResponse, error) {
	return postResult[SSLInspectResponse](ctx, c, "/internal/v1/ssl/inspect", req, "SSL 证书检查", "解析 SSL 响应失败")
}

// SSLInspectFiles 调用 agent 检查已有 SSL 文件
//
// POST /internal/v1/ssl/inspect
func (c *Client) SSLInspectFiles(ctx context.Context, req *SSLInspectFilesRequest) (*SSLInspectResponse, error) {
	return postResult[SSLInspectResponse](ctx, c, "/internal/v1/ssl/inspect", req, "SSL 文件检查", "解析 SSL 响应失败")
}

// ============================================================
// 日志操作方法
// ============================================================

// LogTail 调用 agent 读取日志尾部
//
// POST /internal/v1/logs/tail
func (c *Client) LogTail(ctx context.Context, req *LogTailRequest) (*LogTailResponse, error) {
	return postResult[LogTailResponse](ctx, c, "/internal/v1/logs/tail", req, "日志 tail ", "解析日志 tail 响应失败")
}

// AccessAnalysisScan 调用 agent 流式扫描 access log，并只返回聚合结果。
// POST /internal/v1/logs/access-analysis/scan
func (c *Client) AccessAnalysisScan(ctx context.Context, req *accessanalysis.AgentScanRequest) (*accessanalysis.AgentScanResponse, error) {
	result, err := c.postAccessAnalysisScan(ctx, req)
	if err != nil {
		return nil, fmt.Errorf("访问分析扫描请求失败: %w", err)
	}
	return result, nil
}

func (c *Client) postAccessAnalysisScan(ctx context.Context, in *accessanalysis.AgentScanRequest) (*accessanalysis.AgentScanResponse, error) {
	body, err := json.Marshal(in)
	if err != nil {
		return nil, fmt.Errorf("序列化请求体失败: %w", err)
	}
	reqCtx, cancel := c.withLongTimeout(ctx, 5*time.Minute)
	defer cancel()
	req, err := http.NewRequestWithContext(reqCtx, http.MethodPost, "http://unix/internal/v1/logs/access-analysis/scan", bytes.NewReader(body))
	if err != nil {
		return nil, fmt.Errorf("创建请求失败: %w", err)
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("X-NxPanel-Agent-Token", c.token)
	resp, err := c.httpClient.Do(req)
	if err != nil {
		return nil, fmt.Errorf("请求失败: %w", err)
	}
	defer drainAndClose(resp.Body)
	if resp.StatusCode >= 300 {
		return nil, boundedAgentHTTPError(resp.StatusCode, resp.Body)
	}

	limit := accessAnalysisResponseLimit(in)
	limited := &io.LimitedReader{R: resp.Body, N: limit + 1}
	var envelope struct {
		OK    bool                             `json:"ok"`
		Data  accessanalysis.AgentScanResponse `json:"data"`
		Error string                           `json:"error"`
	}
	decoder := json.NewDecoder(limited)
	if err := decoder.Decode(&envelope); err != nil {
		if limited.N == 0 {
			return nil, fmt.Errorf("agent 响应超过 %d 字节限制", limit)
		}
		return nil, fmt.Errorf("解析访问分析响应失败: %w", err)
	}
	if err := ensureJSONEOF(decoder); err != nil {
		if limited.N == 0 {
			return nil, fmt.Errorf("agent 响应超过 %d 字节限制", limit)
		}
		return nil, err
	}
	if limited.N == 0 {
		return nil, fmt.Errorf("agent 响应超过 %d 字节限制", limit)
	}
	if !envelope.OK {
		return nil, fmt.Errorf("访问分析扫描失败: %s", accessanalysis.TruncateUTF8(envelope.Error, int(agentErrorBodyMaxBytes)))
	}
	return &envelope.Data, nil
}

func accessAnalysisResponseLimit(req *accessanalysis.AgentScanRequest) int64 {
	inputBytes := accessAnalysisHardInputBytes
	if req != nil && req.MaxBytes > 0 && req.MaxBytes < inputBytes {
		inputBytes = req.MaxBytes
	}
	limit := accessAnalysisResponseBase + inputBytes*4
	if limit > accessAnalysisMaxResponseBytes {
		return accessAnalysisMaxResponseBytes
	}
	return limit
}

func boundedAgentHTTPError(statusCode int, body io.Reader) error {
	data, _ := io.ReadAll(io.LimitReader(body, agentErrorBodyMaxBytes+1))
	truncated := int64(len(data)) > agentErrorBodyMaxBytes
	if truncated {
		data = data[:agentErrorBodyMaxBytes]
	}
	var envelope struct {
		Error string `json:"error"`
	}
	message := string(data)
	if json.Unmarshal(data, &envelope) == nil && envelope.Error != "" {
		message = envelope.Error
	}
	message = accessanalysis.TruncateUTF8(message, int(agentErrorBodyMaxBytes))
	if truncated {
		message += " (truncated)"
	}
	return fmt.Errorf("agent 返回 HTTP %d: %s", statusCode, message)
}

func ensureJSONEOF(decoder *json.Decoder) error {
	var extra json.RawMessage
	if err := decoder.Decode(&extra); err == io.EOF {
		return nil
	} else if err != nil {
		return fmt.Errorf("解析访问分析响应尾部失败: %w", err)
	}
	return fmt.Errorf("访问分析响应包含多个 JSON 值")
}

// AccessAnalysisFormatDetect 调用 agent 读取少量日志样本并检测格式。
// POST /internal/v1/logs/access-analysis/format-detect
func (c *Client) AccessAnalysisFormatDetect(ctx context.Context, req *accessanalysis.AgentFormatDetectRequest) (*accessanalysis.FormatDetectResponse, error) {
	return postResult[accessanalysis.FormatDetectResponse](ctx, c, "/internal/v1/logs/access-analysis/format-detect", req, "访问分析格式检测", "解析访问分析格式检测响应失败")
}

// LogTruncate 调用 agent 清空日志文件
//
// POST /internal/v1/logs/truncate
func (c *Client) LogTruncate(ctx context.Context, req *LogTruncateRequest) (*LogTruncateResponse, error) {
	return postResult[LogTruncateResponse](ctx, c, "/internal/v1/logs/truncate", req, "日志 truncate ", "解析日志 truncate 响应失败")
}

func (c *Client) LogSearch(ctx context.Context, req *LogSearchRequest) (*LogSearchResponse, error) {
	return postResult[LogSearchResponse](ctx, c, "/internal/v1/logs/search", req, "日志搜索", "解析日志搜索响应失败")
}

func (c *Client) RotatedLogList(ctx context.Context, req *RotatedLogListRequest) (*RotatedLogListResponse, error) {
	return postResult[RotatedLogListResponse](ctx, c, "/internal/v1/logs/rotated/list", req, "历史日志列表", "解析历史日志列表失败")
}

func (c *Client) RotatedLogTail(ctx context.Context, req *RotatedLogTailRequest) (*LogTailResponse, error) {
	return postResult[LogTailResponse](ctx, c, "/internal/v1/logs/rotated/tail", req, "历史日志 tail ", "解析历史日志 tail 响应失败")
}

func (c *Client) RotatedLogRemove(ctx context.Context, req *RotatedLogRemoveRequest) error {
	return c.postCommand(ctx, "/internal/v1/logs/rotated/remove", req, "删除历史日志")
}

func (c *Client) NginxLogRotateRun(ctx context.Context, req *NginxLogRotateRunRequest) (*NginxLogRotateRunResponse, error) {
	return postResult[NginxLogRotateRunResponse](ctx, c, "/internal/v1/nginx/logs/rotate-run", req, "Nginx 日志切割", "解析 Nginx 日志切割响应失败")
}

func (c *Client) LogDownload(ctx context.Context, path string) (*http.Response, error) {
	return c.download(ctx, "/internal/v1/logs/download", path, "日志下载")
}

func (c *Client) SiteBackupCreate(ctx context.Context, req *SiteBackupCreateRequest) (*SiteBackupCreateResponse, error) {
	return postResultWithTimeout[SiteBackupCreateResponse](ctx, c, defaultLongRPCTimeout, "/internal/v1/backups/site/create", req, "站点备份创建", "解析站点备份创建响应失败")
}

func (c *Client) SiteBackupDownload(ctx context.Context, path string) (*http.Response, error) {
	return c.download(ctx, "/internal/v1/backups/site/download", path, "站点备份下载")
}

func (c *Client) SiteBackupRestore(ctx context.Context, req *SiteBackupRestoreRequest) error {
	return c.postCommandWithTimeout(ctx, defaultLongRPCTimeout, "/internal/v1/backups/site/restore", req, "站点备份恢复")
}

func (c *Client) SiteBackupRemove(ctx context.Context, path string) error {
	return c.postCommand(ctx, "/internal/v1/backups/site/remove", map[string]string{"backup_path": path}, "站点备份删除")
}

// ============================================================
// 文件管理操作方法（文件管理器）
// ============================================================

// FilesRoots 获取白名单根目录列表
//
// GET /internal/v1/files/roots
func (c *Client) FilesRoots(ctx context.Context) (*FilesRootsResponse, error) {
	var resp rpcResponse
	if err := c.get(ctx, "/internal/v1/files/roots", &resp); err != nil {
		return nil, fmt.Errorf("获取根目录列表失败: %w", err)
	}
	if !resp.OK {
		return nil, fmt.Errorf("获取根目录列表失败: %s", resp.Error)
	}
	return decodeResult[FilesRootsResponse](resp.Data, "解析根目录列表响应失败")
}

// FilesList 列出目录内容
//
// POST /internal/v1/files/list
func (c *Client) FilesList(ctx context.Context, path string) (*FilesListResponse, error) {
	return postResult[FilesListResponse](ctx, c, "/internal/v1/files/list", map[string]string{"path": path}, "列出目录", "解析列表响应失败")
}

// FilesRead 读取文件内容
//
// POST /internal/v1/files/read
func (c *Client) FilesRead(ctx context.Context, path string) (*FilesReadResponse, error) {
	return postResult[FilesReadResponse](ctx, c, "/internal/v1/files/read", map[string]string{"path": path}, "读取文件", "解析读响应失败")
}

// FilesWrite 写入文件内容
//
// POST /internal/v1/files/write
func (c *Client) FilesWrite(ctx context.Context, path, contentBase64 string) error {
	return c.postCommand(ctx, "/internal/v1/files/write", map[string]string{
		"path": path, "content_base64": contentBase64,
	}, "写入文件")
}

// FilesRemove 删除文件/目录
//
// POST /internal/v1/files/remove
func (c *Client) FilesRemove(ctx context.Context, paths []string) error {
	return c.postCommand(ctx, "/internal/v1/files/remove", map[string]any{"paths": paths}, "删除文件")
}

// FilesMkdir 创建目录
//
// POST /internal/v1/files/mkdir
func (c *Client) FilesMkdir(ctx context.Context, path string) error {
	return c.postCommand(ctx, "/internal/v1/files/mkdir", map[string]string{"path": path}, "创建目录")
}

// FilesMove 移动/重命名
//
// POST /internal/v1/files/move
func (c *Client) FilesMove(ctx context.Context, source, dest string) error {
	return c.postCommand(ctx, "/internal/v1/files/move", map[string]string{
		"source": source, "destination": dest,
	}, "移动文件")
}

func (c *Client) FilesMoveBatch(ctx context.Context, req FilesMoveBatchRequest) (*FilesBatchResponse, error) {
	result, err := postResult[FilesBatchResponse](ctx, c, "/internal/v1/files/move-batch", req, "批量移动", "解析批量移动响应失败")
	return checkFileBatch(result, err, req.Paths, true)
}

func (c *Client) FilesExtractBatch(ctx context.Context, req FilesBatchRequest) (*FilesBatchResponse, error) {
	result, err := postResultWithTimeout[FilesBatchResponse](ctx, c, defaultLongRPCTimeout, "/internal/v1/files/extract-batch", req, "批量解压", "解析批量解压响应失败")
	return checkFileBatch(result, err, req.Paths, false)
}

// 逐项结果决定哪些源文件可从剪贴板移除，不接受缺项、错序或无效状态。
func checkFileBatch(result *FilesBatchResponse, err error, paths []string, move bool) (*FilesBatchResponse, error) {
	if err != nil {
		return nil, err
	}
	invalid := errors.New("Agent 批量操作结果不完整，请核实文件状态")
	if result == nil || len(result.Results) != len(paths) {
		return nil, invalid
	}
	for i, item := range result.Results {
		if item.Path != paths[i] {
			return nil, invalid
		}
		switch item.Status {
		case agentproto.FileSuccess:
			if item.Destination == "" {
				return nil, invalid
			}
		case agentproto.FileFailed:
		case agentproto.FileConflict, agentproto.FilePartial:
			if !move {
				return nil, invalid
			}
		default:
			return nil, invalid
		}
	}
	return result, nil
}

// FilesCopy 批量复制文件/目录到目标目录
//
// POST /internal/v1/files/copy
func (c *Client) FilesCopy(ctx context.Context, paths []string, destDir string) error {
	req := FilesCopyRequest{Paths: paths, DestDir: destDir}
	return c.postCommandWithTimeout(ctx, defaultLongRPCTimeout, "/internal/v1/files/copy", req, "复制文件")
}

// FilesDownload 下载文件（流式），返回 HTTP 响应体
// 调用方负责关闭 resp.Body
//
// GET /internal/v1/files/download?path=...
func (c *Client) FilesDownload(ctx context.Context, path string) (*http.Response, error) {
	return c.download(ctx, "/internal/v1/files/download", path, "下载")
}

// FilesArchive 打包下载 ZIP（流式），返回 HTTP 响应体
// 调用方负责关闭 resp.Body
//
// GET /internal/v1/files/archive?paths=...
func (c *Client) FilesArchive(ctx context.Context, paths []string) (*http.Response, error) {
	u := "http://unix/internal/v1/files/archive?" + url.Values{"paths": {strings.Join(paths, ",")}}.Encode()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, u, nil)
	if err != nil {
		return nil, fmt.Errorf("创建打包请求失败: %w", err)
	}
	req.Header.Set("X-NxPanel-Agent-Token", c.token)

	resp, err := c.httpClient.Do(req)
	if err != nil {
		return nil, fmt.Errorf("打包请求失败: %w", err)
	}
	if resp.StatusCode >= 300 {
		defer resp.Body.Close()
		body, _ := io.ReadAll(io.LimitReader(resp.Body, agentErrorBodyMaxBytes))
		return nil, fmt.Errorf("agent 打包返回 HTTP %d: %s", resp.StatusCode, string(body))
	}
	return resp, nil
}

// FilesUpload 上传文件（base64）
//
// POST /internal/v1/files/upload
func (c *Client) FilesUpload(ctx context.Context, path, contentBase64 string) error {
	return c.postCommand(ctx, "/internal/v1/files/upload", map[string]string{
		"path": path, "content_base64": contentBase64,
	}, "上传文件")
}

// FilesUploadStream streams file content to the Agent as multipart data.
func (c *Client) FilesUploadStream(ctx context.Context, path string, content io.Reader, timeout time.Duration) error {
	pipeReader, pipeWriter := io.Pipe()
	multipartWriter := multipart.NewWriter(pipeWriter)
	go func() {
		var err error
		defer func() { _ = pipeWriter.CloseWithError(err) }()
		if err = multipartWriter.WriteField("path", path); err != nil {
			return
		}
		var part io.Writer
		part, err = multipartWriter.CreateFormFile("file", filepath.Base(path))
		if err != nil {
			return
		}
		if _, err = io.Copy(part, content); err != nil {
			return
		}
		err = multipartWriter.Close()
	}()

	reqCtx := ctx
	var cancel context.CancelFunc
	if timeout > 0 {
		reqCtx, cancel = context.WithTimeout(ctx, timeout)
		defer cancel()
	}
	req, err := http.NewRequestWithContext(reqCtx, http.MethodPost, "http://unix/internal/v1/files/upload", pipeReader)
	if err != nil {
		_ = pipeReader.Close()
		return fmt.Errorf("创建流式上传请求失败: %w", err)
	}
	defer pipeReader.Close()
	req.Header.Set("Content-Type", multipartWriter.FormDataContentType())
	req.Header.Set("X-NxPanel-Agent-Token", c.token)
	resp, err := c.httpClient.Do(req)
	if err != nil {
		_ = pipeReader.CloseWithError(err)
		return fmt.Errorf("流式上传请求失败: %w", err)
	}
	defer drainAndClose(resp.Body)
	if resp.StatusCode >= 300 {
		body, _ := io.ReadAll(io.LimitReader(resp.Body, 64*1024))
		var agentResp AgentResponse
		message := string(body)
		if json.Unmarshal(body, &agentResp) == nil && agentResp.Error != "" {
			message = agentResp.Error
		}
		return &HTTPError{StatusCode: resp.StatusCode, Message: message}
	}
	var result AgentResponse
	if err := json.NewDecoder(resp.Body).Decode(&result); err != nil {
		return fmt.Errorf("解析流式上传响应失败: %w", err)
	}
	if !result.OK {
		return fmt.Errorf("上传文件失败: %s", result.Error)
	}
	return nil
}

// FilesUploadWithTimeout 上传文件，使用独立超时（大文件上传场景）
//
// 创建临时 HTTP 客户端绕过默认 clientTimeout
func (c *Client) FilesUploadWithTimeout(ctx context.Context, path, contentBase64 string, timeout time.Duration) error {
	var resp AgentResponse
	body, err := json.Marshal(map[string]string{
		"path": path, "content_base64": contentBase64,
	})
	if err != nil {
		return fmt.Errorf("序列化上传请求失败: %w", err)
	}

	reqCtx := ctx
	var cancel context.CancelFunc
	if timeout > 0 {
		reqCtx, cancel = context.WithTimeout(ctx, timeout)
		defer cancel()
	}
	req, err := http.NewRequestWithContext(reqCtx, http.MethodPost, "http://unix/internal/v1/files/upload", bytes.NewReader(body))
	if err != nil {
		return fmt.Errorf("创建上传请求失败: %w", err)
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("X-NxPanel-Agent-Token", c.token)

	respHTTP, err := c.httpClient.Do(req)
	if err != nil {
		return fmt.Errorf("上传文件请求失败: %w", err)
	}
	defer drainAndClose(respHTTP.Body)

	if respHTTP.StatusCode >= 300 {
		respBody, _ := io.ReadAll(io.LimitReader(respHTTP.Body, agentErrorBodyMaxBytes))
		return fmt.Errorf("上传文件失败: HTTP %d: %s", respHTTP.StatusCode, string(respBody))
	}

	if err := json.NewDecoder(respHTTP.Body).Decode(&resp); err != nil {
		return fmt.Errorf("解析上传响应失败: %w", err)
	}
	if !resp.OK {
		return fmt.Errorf("上传文件失败: %s", resp.Error)
	}
	return nil
}

// FilesChmod 修改文件/目录权限
//
// POST /internal/v1/files/chmod
func (c *Client) FilesChmod(ctx context.Context, path, mode string, recursive bool) error {
	req := FilesChmodRequest{Path: path, Mode: mode, Recursive: recursive}
	return c.postCommand(ctx, "/internal/v1/files/chmod", req, "修改权限")
}

// FilesChown 修改文件/目录所有者
//
// POST /internal/v1/files/chown
func (c *Client) FilesChown(ctx context.Context, path, owner, group string, recursive bool) error {
	req := FilesChownRequest{Path: path, Owner: owner, Group: group, Recursive: recursive}
	return c.postCommand(ctx, "/internal/v1/files/chown", req, "修改所有者")
}

// FilesCompress 压缩文件/目录到存档
//
// POST /internal/v1/files/compress
func (c *Client) FilesCompress(ctx context.Context, paths []string, outputPath, format string) error {
	req := FilesCompressRequest{Paths: paths, OutputPath: outputPath, Format: format}
	return c.postCommandWithTimeout(ctx, defaultLongRPCTimeout, "/internal/v1/files/compress", req, "压缩")
}

// FilesExtract 解压缩存档到目录
//
// POST /internal/v1/files/extract
func (c *Client) FilesExtract(ctx context.Context, archivePath, destDir string) error {
	req := FilesExtractRequest{ArchivePath: archivePath, DestDir: destDir}
	return c.postCommandWithTimeout(ctx, defaultLongRPCTimeout, "/internal/v1/files/extract", req, "解压")
}

// NginxDump 调用 agent 执行 nginx -T（用于旧站扫描）
//
// POST /internal/v1/nginx/dump
func (c *Client) NginxDump(ctx context.Context, req *NginxDumpRequest) (*NginxDumpResponse, error) {
	return postResult[NginxDumpResponse](ctx, c, "/internal/v1/nginx/dump", req, "nginx -T ", "解析 nginx -T 响应失败")
}

func (c *Client) ReopenNginx(ctx context.Context) (*NginxReopenResponse, error) {
	return postResult[NginxReopenResponse](ctx, c, "/internal/v1/nginx/reopen", nil, "nginx -s reopen ", "解析 reopen 响应失败")
}

func (c *Client) ReloadConfig(ctx context.Context) error {
	return c.postCommand(ctx, "/internal/v1/config/reload", nil, "配置重载")
}

func (c *Client) WriteBackConfig(ctx context.Context, req *ConfigWriteBackRequest) error {
	return c.postCommand(ctx, "/internal/v1/config/write-back", req, "配置回写")
}

// ReadFile 读取文件内容并返回内容和 SHA256 hash
func (c *Client) ReadFile(ctx context.Context, path string) ([]byte, string, error) {
	resp, err := c.FilesRead(ctx, path)
	if err != nil {
		return nil, "", err
	}

	var content []byte
	if resp.Encoding == "base64" && resp.ContentBase64 != "" {
		decoded, err := base64.StdEncoding.DecodeString(resp.ContentBase64)
		if err != nil {
			return nil, "", fmt.Errorf("base64 解码失败: %w", err)
		}
		content = decoded
	}

	hash := sha256Hex(content)
	return content, hash, nil
}

func sha256Hex(data []byte) string {
	h := sha256.Sum256(data)
	return hex.EncodeToString(h[:])
}

func (c *Client) ServiceLogTail(ctx context.Context, req *ServiceLogRequest) (*LogTailResponse, error) {
	return postResult[LogTailResponse](ctx, c, "/internal/v1/logs/service/tail", req, "服务日志 tail ", "解析服务日志响应失败")
}

func (c *Client) ServiceLogTruncate(ctx context.Context, service string) error {
	return c.postCommand(ctx, "/internal/v1/logs/service/truncate", map[string]string{"service": service}, "服务日志清空")
}

func (c *Client) TaskLogList(ctx context.Context) (*TaskLogListResponse, error) {
	return postResult[TaskLogListResponse](ctx, c, "/internal/v1/logs/tasks/list", nil, "任务日志列表", "解析任务日志列表失败")
}

func (c *Client) TaskLogTail(ctx context.Context, req *TaskLogRequest) (*LogTailResponse, error) {
	return postResult[LogTailResponse](ctx, c, "/internal/v1/logs/tasks/tail", req, "任务日志 tail ", "解析任务日志响应失败")
}

func (c *Client) TaskLogTruncate(ctx context.Context, name string) error {
	return c.postCommand(ctx, "/internal/v1/logs/tasks/truncate", map[string]string{"name": name}, "任务日志清空")
}

// ============================================================
// HTTP 工具方法
// ============================================================

// 先检查业务状态，再解析 data，避免错误响应中的附加数据掩盖 Agent 的失败原因。
// 保留原始 JSON，避免经 map[string]any 中转造成大整数精度丢失和重复编码。
type rpcResponse struct {
	OK    bool            `json:"ok"`
	Error string          `json:"error"`
	Data  json.RawMessage `json:"data"`
}

func decodeResult[T any](data json.RawMessage, failure string) (*T, error) {
	var result T
	// 兼容旧 Agent 成功时省略 data 的响应，与显式 null 一样返回零值。
	if len(data) != 0 {
		if err := json.Unmarshal(data, &result); err != nil {
			return nil, fmt.Errorf("%s: %w", failure, err)
		}
	}
	return &result, nil
}

func postResult[T any](ctx context.Context, c *Client, path string, in any, operation, decodeFailure string) (*T, error) {
	var resp rpcResponse
	if err := c.postJSON(ctx, path, in, &resp); err != nil {
		return nil, fmt.Errorf("%s请求失败: %w", operation, err)
	}
	if !resp.OK {
		return nil, fmt.Errorf("%s失败: %s", operation, resp.Error)
	}
	return decodeResult[T](resp.Data, decodeFailure)
}

func postResultWithTimeout[T any](ctx context.Context, c *Client, fallbackTimeout time.Duration, path string, in any, operation, decodeFailure string) (*T, error) {
	reqCtx, cancel := c.withLongTimeout(ctx, fallbackTimeout)
	defer cancel()
	var resp rpcResponse
	if err := c.postJSONRaw(reqCtx, path, in, &resp); err != nil {
		return nil, fmt.Errorf("%s请求失败: %w", operation, err)
	}
	if !resp.OK {
		return nil, fmt.Errorf("%s失败: %s", operation, resp.Error)
	}
	return decodeResult[T](resp.Data, decodeFailure)
}

func (c *Client) postCommand(ctx context.Context, path string, in any, operation string) error {
	var resp struct {
		OK    bool   `json:"ok"`
		Error string `json:"error"`
	}
	if err := c.postJSON(ctx, path, in, &resp); err != nil {
		return fmt.Errorf("%s请求失败: %w", operation, err)
	}
	if !resp.OK {
		return fmt.Errorf("%s失败: %s", operation, resp.Error)
	}
	return nil
}

func (c *Client) postCommandWithTimeout(ctx context.Context, fallbackTimeout time.Duration, path string, in any, operation string) error {
	reqCtx, cancel := c.withLongTimeout(ctx, fallbackTimeout)
	defer cancel()
	var resp struct {
		OK    bool   `json:"ok"`
		Error string `json:"error"`
	}
	if err := c.postJSONRaw(reqCtx, path, in, &resp); err != nil {
		return fmt.Errorf("%s请求失败: %w", operation, err)
	}
	if !resp.OK {
		return fmt.Errorf("%s失败: %s", operation, resp.Error)
	}
	return nil
}

// 下载成功后由调用方流式读取并关闭响应体，失败时只读取有界诊断。
func (c *Client) download(ctx context.Context, endpoint, path, operation string) (*http.Response, error) {
	u := "http://unix" + endpoint + "?" + url.Values{"path": {path}}.Encode()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, u, nil)
	if err != nil {
		return nil, fmt.Errorf("创建%s请求失败: %w", operation, err)
	}
	req.Header.Set("X-NxPanel-Agent-Token", c.token)

	resp, err := c.httpClient.Do(req)
	if err != nil {
		return nil, fmt.Errorf("%s请求失败: %w", operation, err)
	}
	if resp.StatusCode >= 300 {
		defer resp.Body.Close()
		body, _ := io.ReadAll(io.LimitReader(resp.Body, agentErrorBodyMaxBytes))
		return nil, fmt.Errorf("agent %s返回 HTTP %d: %s", operation, resp.StatusCode, string(body))
	}
	return resp, nil
}

// postJSON 发送 JSON POST 请求（应用默认控制 RPC 超时）
func (c *Client) postJSON(ctx context.Context, path string, in any, out any) error {
	reqCtx, cancel := c.withDefaultTimeout(ctx)
	defer cancel()
	return c.postJSONRaw(reqCtx, path, in, out)
}

func (c *Client) postJSONRaw(ctx context.Context, path string, in any, out any) error {
	body, err := json.Marshal(in)
	if err != nil {
		return fmt.Errorf("序列化请求体失败: %w", err)
	}

	req, err := http.NewRequestWithContext(ctx, http.MethodPost, "http://unix"+path, bytes.NewReader(body))
	if err != nil {
		return fmt.Errorf("创建请求失败: %w", err)
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("X-NxPanel-Agent-Token", c.token)

	resp, err := c.httpClient.Do(req)
	if err != nil {
		return fmt.Errorf("请求失败: %w", err)
	}
	defer drainAndClose(resp.Body)

	if resp.StatusCode >= 300 {
		respBody, _ := io.ReadAll(io.LimitReader(resp.Body, agentErrorBodyMaxBytes))
		var agentResp AgentResponse
		if json.Unmarshal(respBody, &agentResp) == nil && agentResp.Error != "" {
			switch path {
			case "/internal/v1/transactions/apply", "/internal/v1/nginx/start", "/internal/v1/nginx/stop", "/internal/v1/nginx/restart":
				return &HTTPError{StatusCode: resp.StatusCode, Message: agentResp.Error}
			}
			return fmt.Errorf("agent 返回 HTTP %d: %s", resp.StatusCode, agentResp.Error)
		}
		return fmt.Errorf("agent 返回 HTTP %d: %s", resp.StatusCode, string(respBody))
	}

	if path == "/internal/v1/files/move-batch" || path == "/internal/v1/files/extract-batch" {
		return json.NewDecoder(io.LimitReader(resp.Body, 4<<20)).Decode(out)
	}
	return json.NewDecoder(resp.Body).Decode(out)
}

// get 发送 GET 请求
func (c *Client) get(ctx context.Context, path string, out any) error {
	reqCtx, cancel := c.withDefaultTimeout(ctx)
	defer cancel()
	req, err := http.NewRequestWithContext(reqCtx, http.MethodGet, "http://unix"+path, nil)
	if err != nil {
		return fmt.Errorf("创建请求失败: %w", err)
	}
	req.Header.Set("X-NxPanel-Agent-Token", c.token)

	resp, err := c.httpClient.Do(req)
	if err != nil {
		return fmt.Errorf("请求失败: %w", err)
	}
	defer drainAndClose(resp.Body)

	if resp.StatusCode >= 300 {
		respBody, _ := io.ReadAll(io.LimitReader(resp.Body, agentErrorBodyMaxBytes))
		var agentResp AgentResponse
		if json.Unmarshal(respBody, &agentResp) == nil && agentResp.Error != "" {
			switch req.URL.Path {
			case "/internal/v1/nginx/modules/releases", "/internal/v1/nginx/modules/preflight":
				return &HTTPError{StatusCode: resp.StatusCode, Message: agentResp.Error}
			}
			return fmt.Errorf("agent 返回 HTTP %d: %s", resp.StatusCode, agentResp.Error)
		}
		return fmt.Errorf("agent 返回 HTTP %d: %s", resp.StatusCode, string(respBody))
	}

	return json.NewDecoder(resp.Body).Decode(out)
}

// drainAndClose 排空 JSON 响应尾部空白/换行，使 Unix Socket HTTP keep-alive 连接能够安全复用。
func drainAndClose(body io.ReadCloser) {
	if body == nil {
		return
	}
	_, _ = io.Copy(io.Discard, io.LimitReader(body, 4096))
	_ = body.Close()
}
