package upgrade

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/url"
	"os"
	"path"
	"runtime"
	"strings"
	"time"

	"golang.org/x/mod/semver"

	"github.com/luoye663/nxpanel/internal/app"
	"github.com/luoye663/nxpanel/internal/sse"
	"github.com/luoye663/nxpanel/internal/trust"
	"github.com/luoye663/nxpanel/internal/update"
)

const listLimit = 4 << 20

var errResponseTooLarge = errors.New("update response exceeds size limit")

type githubAsset struct {
	Name string `json:"name"`
}

type candidate struct {
	version   string
	manifest  []byte
	signature []byte
	asset     update.Asset
	url       string
}

// 准备阶段还在获取授权，只有通过预检才开始记录持久化的下载日志。
const preparing ProgressStage = "preparing"

type Download struct {
	AttemptID string        `json:"attempt_id"`
	Stage     ProgressStage `json:"stage"`
	Version   string        `json:"version"`
	Received  int64         `json:"received"`
	Total     int64         `json:"total"`
	Error     string        `json:"error,omitempty"`
}

type downloadAttempt struct {
	Download
	progress *Progress
	stream   *sse.Stream
	lastSent time.Time
}

func (s *Service) DownloadStream(id string) *sse.Stream {
	return s.hub.GetStream("upgrade:" + id)
}

// 调用方持有 Service.mu。只在内存中发布快照，连接写入由各自的 SSE handler 完成。
func (d *downloadAttempt) publish(stage ProgressStage) {
	d.Stage = stage
	data, _ := json.Marshal(struct {
		Download
		Progress *Progress `json:"progress,omitempty"`
	}{d.Download, d.progress})
	switch stage {
	case AwaitingRestart, DownloadFailed, Interrupted:
		d.stream.PublishDone(string(data))
	default:
		d.stream.PublishData(string(data))
	}
}

func (s *Service) setDownloadStage(stage ProgressStage) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.download.progress = s.progress.Status(update.State{})
	s.download.publish(stage)
}

func (s *Service) fetchCandidate(ctx context.Context, channel string) (*githubRelease, error) {
	if s.feed == "" && channel == "stable" {
		release, err := s.fetchLatest(ctx)
		if err == nil && !eligible(*release, channel) {
			return nil, errors.New("GitHub 未返回有效的稳定版")
		}
		return release, err
	}
	var best *githubRelease
	for page := 1; page <= 4; page++ {
		source := s.feed
		if source == "" {
			if !validRepo(s.repo) {
				return nil, errors.New("无效的 GitHub 仓库配置")
			}
			source = fmt.Sprintf("%s/repos/%s/releases?per_page=30&page=%d", s.baseURL, s.repo, page)
		} else if _, err := testURL(source); err != nil {
			return nil, err
		}
		data, err := fetchBytes(ctx, s.httpClient, source, listLimit)
		if err != nil {
			return nil, err
		}
		var releases []githubRelease
		if err := json.Unmarshal(data, &releases); err != nil {
			return nil, err
		}
		for _, release := range releases {
			if eligible(release, channel) && (best == nil || semver.Compare(release.TagName, best.TagName) > 0) {
				selected := release
				best = &selected
			}
		}
		if s.feed != "" || len(releases) < 30 {
			break
		}
	}
	return best, nil
}

func eligible(release githubRelease, channel string) bool {
	releaseChannel := update.Channel(release.TagName)
	return !release.Draft && update.ValidVersion(release.TagName) &&
		releaseChannel == channel && release.Prerelease == (releaseChannel == "preview")
}

func validRepo(repo string) bool {
	if !repoName.MatchString(repo) {
		return false
	}
	for _, part := range strings.Split(repo, "/") {
		if part == "." || part == ".." {
			return false
		}
	}
	return true
}

func (s *Service) assetURL(version, name string) string {
	if s.feed == "" {
		return "https://github.com/" + s.repo + "/releases/download/" + version + "/" + name
	}
	base, err := testURL(s.feed)
	if err != nil {
		return ""
	}
	base.Path, base.RawPath = path.Join(path.Dir(base.Path), version, name), ""
	return base.String()
}

func testURL(raw string) (*url.URL, error) {
	parsed, err := url.Parse(raw)
	if err != nil || parsed.Host == "" || (parsed.Scheme != "http" && parsed.Scheme != "https") || parsed.User != nil || parsed.RawQuery != "" || parsed.Fragment != "" {
		return nil, errors.New("invalid development update index URL")
	}
	return parsed, nil
}

func validateRedirect(req *http.Request, via []*http.Request) error {
	if len(via) >= 5 || req.URL.User != nil {
		return errors.New("invalid update redirect")
	}
	if feed := update.TestFeed(); feed != "" {
		base, err := testURL(feed)
		if err == nil && base.Scheme == req.URL.Scheme && base.Host == req.URL.Host {
			return nil
		}
		return errors.New("development update redirect left the configured origin")
	}
	if req.URL.Scheme == "https" && req.URL.Port() == "" {
		switch req.URL.Hostname() {
		case "api.github.com", "github.com", "release-assets.githubusercontent.com", "objects.githubusercontent.com":
			return nil
		}
	}
	return errors.New("update redirect left trusted GitHub origins")
}

func fetchBytes(ctx context.Context, client *http.Client, source string, max int64) ([]byte, error) {
	response, err := fetch(ctx, client, source, max)
	if err != nil {
		return nil, err
	}
	defer response.Body.Close()
	data, err := io.ReadAll(io.LimitReader(response.Body, max+1))
	if err == nil && int64(len(data)) > max {
		err = errResponseTooLarge
	}
	return data, err
}

func fetch(ctx context.Context, client *http.Client, source string, max int64) (*http.Response, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, source, nil)
	if err != nil {
		return nil, err
	}
	response, err := client.Do(req)
	if err != nil {
		return nil, err
	}
	if response.StatusCode != http.StatusOK || response.ContentLength > max {
		response.Body.Close()
		if response.StatusCode != http.StatusOK {
			return nil, fmt.Errorf("更新源返回 HTTP %d", response.StatusCode)
		}
		return nil, errResponseTooLarge
	}
	return response, nil
}

type installBlockError struct {
	code   string
	reason string
	err    error
}

func (e *installBlockError) Error() string {
	if e.err != nil {
		return e.err.Error()
	}
	return e.reason
}

func (e *installBlockError) Unwrap() error {
	return e.err
}

func CurrentTrustInfo() *TrustInfo {
	root := strings.TrimSpace(update.ActiveRoot())
	if root == "" {
		return &TrustInfo{}
	}
	info := &TrustInfo{RootKeyConfigured: true}
	keys, err := trust.Keys(root)
	if err == nil && len(keys) == 1 {
		id, encoded, _ := strings.Cut(root, ":")
		info.RootKeyValid = true
		info.RootKey = &TrustKeyInfo{ID: id, PublicKey: encoded}
	}
	return info
}

func parseTrustKeyList(value string) []TrustKeyInfo {
	if value == "" {
		return nil
	}
	entries := strings.Split(value, ",")
	result := make([]TrustKeyInfo, 0, len(entries))
	for _, entry := range entries {
		id, encoded, ok := strings.Cut(entry, ":")
		if ok && id != "" && encoded != "" {
			result = append(result, TrustKeyInfo{ID: id, PublicKey: encoded})
		}
	}
	return result
}

func applyTrustPolicyInfo(info *TrustInfo, policy trust.Policy) {
	info.TrustVerified = true
	info.PolicySequence = policy.Sequence
	info.PolicyExpiresAt = policy.ExpiresAt.UTC().Format(time.RFC3339)
	info.UpdateKeys = parseTrustKeyList(policy.Update)
}

func (s *Service) inspectTrust(ctx context.Context) *TrustInfo {
	info := CurrentTrustInfo()
	if !info.RootKeyValid {
		return info
	}
	policy, _, err := s.fetchAndVerifyTrustPolicy(ctx)
	if err == nil {
		info.PolicySequence = policy.Sequence
		info.PolicyExpiresAt = policy.ExpiresAt.UTC().Format(time.RFC3339)
		info.UpdateKeys = parseTrustKeyList(policy.Update)
		info.TrustVerified = policy.RequireCurrent(time.Now()) == nil
	}
	return info
}

func (s *Service) verifyCandidate(ctx context.Context, release *githubRelease) (*candidate, *TrustInfo, string, string) {
	info := CurrentTrustInfo()
	reject := func(code, reason string, err error) (*candidate, *TrustInfo, string, string) {
		if err != nil {
			slog.Warn("候选更新不可安装", "current", app.Version, "latest", release.TagName, "reason", code, "error", err)
		} else {
			slog.Warn("候选更新不可安装", "current", app.Version, "latest", release.TagName, "reason", code)
		}
		return nil, info, code, reason
	}
	if !update.ValidVersion(app.Version) {
		return reject(BlockInvalidCurrentVersion, "当前程序版本格式不支持在线更新（需为带 v 前缀的标准 SemVer，如 v1.0.0）。", nil)
	}
	if update.Home() == "" {
		return reject(BlockUpdaterDisabled, "当前部署未启用本机更新服务（未配置更新目录 NXPANEL_UPDATE_HOME）。", nil)
	}
	updater := update.NewClient(update.Home())
	if _, err := updater.Status(ctx); err != nil {
		return reject(BlockUpdaterUnavailable, "无法连接本机更新服务（nxpanel-updater 未运行或无访问权限）。", err)
	}
	policy, err := s.RefreshTrust(ctx, updater)
	if err != nil {
		var block *installBlockError
		if errors.As(err, &block) {
			return reject(block.code, block.reason, err)
		}
		return reject(BlockTrustVerifyFailed, "无法验证更新信任授权清单，请查看面板服务日志。", err)
	}
	applyTrustPolicyInfo(info, policy)
	if s.feed == "" {
		var manifest, signature bool
		for _, asset := range release.Assets {
			manifest = manifest || asset.Name == update.ManifestName
			signature = signature || asset.Name == update.SignatureName
		}
		if !manifest || !signature {
			return reject(BlockReleaseAssetsMissing, "目标版本未附带在线更新清单（nxpanel-update.json / nxpanel-update.sig），不支持面板内在线更新。", nil)
		}
	}
	raw, err := fetchBytes(ctx, s.httpClient, s.assetURL(release.TagName, update.ManifestName), update.MetadataMax)
	if err != nil {
		return reject(BlockManifestFetchFailed, "无法下载目标版本的更新清单（nxpanel-update.json），请检查服务器网络后重试。", err)
	}
	signature, err := fetchBytes(ctx, s.httpClient, s.assetURL(release.TagName, update.SignatureName), update.MetadataMax)
	if err != nil {
		return reject(BlockManifestFetchFailed, "无法下载目标版本的更新签名（nxpanel-update.sig），请检查服务器网络后重试。", err)
	}
	manifest, asset, keyID, err := update.VerifyWithPolicyKey(raw, signature, policy, time.Now())
	if err != nil {
		msg := err.Error()
		switch {
		case strings.Contains(msg, "update unavailable for this platform"):
			return reject(BlockUnsupportedPlatform, fmt.Sprintf("目标版本未提供适用于当前系统架构（%s/%s）的在线更新包。", runtime.GOOS, runtime.GOARCH), err)
		case strings.Contains(msg, "not trusted"):
			return reject(BlockManifestSignatureInvalid, "目标版本的更新清单签名未获当前信任授权清单认可。", err)
		case strings.Contains(msg, "not currently valid"), strings.Contains(msg, "not yet valid"):
			return reject(BlockTrustPolicyExpired, "更新信任授权清单已过期或尚未生效，请检查服务器系统时间。", err)
		default:
			return reject(BlockManifestInvalid, "目标版本的更新清单校验未通过或与当前更新协议不兼容。", err)
		}
	}
	if manifest.Version != release.TagName {
		return reject(BlockManifestInvalid, "目标版本的更新清单版本号与发布标签不一致。", fmt.Errorf("manifest version %q != release tag %q", manifest.Version, release.TagName))
	}
	info.VerifiedVersion = manifest.Version
	info.VerifiedKeyID = keyID
	info.VerifiedPlatform = asset.Platform
	return &candidate{version: manifest.Version, manifest: raw, signature: signature, asset: asset, url: s.assetURL(manifest.Version, asset.Name)}, info, "", ""
}

func (s *Service) fetchAndVerifyTrustPolicy(ctx context.Context) (trust.Policy, trust.Signed, error) {
	root := update.ActiveRoot()
	if strings.TrimSpace(root) == "" {
		return trust.Policy{}, trust.Signed{}, &installBlockError{
			code:   BlockMissingRootKey,
			reason: "当前程序未内置更新信任根公钥（使用 make release 本地构建前需先配置 NXPANEL_ROOT_PUBLIC_KEY）。",
			err:    errors.New("missing NxPanel root public key"),
		}
	}
	base := trust.GitHubSource
	if s.feed != "" {
		parsed, err := testURL(s.feed)
		if err != nil {
			return trust.Policy{}, trust.Signed{}, &installBlockError{
				code:   BlockTrustFetchFailed,
				reason: "测试更新源地址无效，无法获取信任授权清单。",
				err:    err,
			}
		}
		parsed.Path, parsed.RawPath = path.Dir(parsed.Path), ""
		base = strings.TrimSuffix(parsed.String(), "/") + "/"
	}
	raw, err := fetchBytes(ctx, s.httpClient, base+trust.Name, trust.MaxPolicy)
	if err != nil {
		return trust.Policy{}, trust.Signed{}, &installBlockError{
			code:   BlockTrustFetchFailed,
			reason: "无法获取更新信任授权清单（trust.json），请检查服务器是否可访问 GitHub。",
			err:    err,
		}
	}
	signature, err := fetchBytes(ctx, s.httpClient, base+trust.Signature, trust.MaxSig)
	if err != nil {
		return trust.Policy{}, trust.Signed{}, &installBlockError{
			code:   BlockTrustFetchFailed,
			reason: "无法获取更新信任授权签名（trust.sig），请检查服务器是否可访问 GitHub。",
			err:    err,
		}
	}
	signed := trust.Signed{Policy: raw, Signature: signature}
	now := time.Now()
	policy, _, err := signed.Verify(root, trust.Floor{}, now)
	if err != nil {
		if strings.Contains(err.Error(), "not yet valid") {
			return trust.Policy{}, trust.Signed{}, &installBlockError{
				code:   BlockTrustPolicyExpired,
				reason: "更新信任授权清单尚未生效，请检查服务器系统时间。",
				err:    err,
			}
		}
		return trust.Policy{}, trust.Signed{}, &installBlockError{
			code:   BlockTrustVerifyFailed,
			reason: "更新信任授权清单验签失败（本机内置根公钥格式错误、与线上信任清单不匹配，或清单无效）。",
			err:    err,
		}
	}
	return policy, signed, nil
}

func (s *Service) RefreshTrust(ctx context.Context, updater *update.Client) (trust.Policy, error) {
	policy, signed, err := s.fetchAndVerifyTrustPolicy(ctx)
	if err != nil {
		return trust.Policy{}, err
	}
	if err := updater.SyncTrust(ctx, signed); err != nil {
		msg := err.Error()
		switch {
		case strings.Contains(msg, "exactly one NxPanel root public key is required"):
			return trust.Policy{}, &installBlockError{
				code:   BlockUpdaterMissingRootKey,
				reason: "本机更新服务（nxpanel-updater）未内置更新信任根公钥，无法校验更新授权。",
				err:    err,
			}
		case strings.Contains(msg, "updater rejected request:"):
			return trust.Policy{}, &installBlockError{
				code:   BlockTrustSyncFailed,
				reason: "本机更新服务拒绝同步信任授权清单（可能是更新器根公钥不一致或信任版本冲突，请查看 nxpanel-updater 日志）。",
				err:    err,
			}
		default:
			return trust.Policy{}, &installBlockError{
				code:   BlockUpdaterUnavailable,
				reason: "无法连接本机更新服务（nxpanel-updater 未运行或无访问权限）。",
				err:    err,
			}
		}
	}
	if err := policy.RequireCurrent(time.Now()); err != nil {
		return trust.Policy{}, &installBlockError{
			code:   BlockTrustPolicyExpired,
			reason: "更新信任授权清单已过期或尚未生效，请检查服务器系统时间。",
			err:    err,
		}
	}
	return policy, nil
}

func (s *Service) Prepare(version string, updater *update.Client) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.closed || s.root == nil || !s.enabled || s.candidate == nil || s.candidate.version != version || updater == nil {
		return errors.New("没有可安装的已验证候选版本，请重新检查")
	}
	if s.download != nil && s.download.Error == "" {
		return errors.New("已有下载任务")
	}
	job := *s.candidate
	id := app.NewID("download")
	s.download = &downloadAttempt{
		Download: Download{AttemptID: id, Version: version, Total: job.asset.Size},
		stream:   s.hub.CreateSnapshotStream("upgrade:" + id),
	}
	s.download.publish(preparing)
	s.wg.Add(1)
	go s.prepare(job, updater)
	return nil
}

func (s *Service) prepare(job candidate, updater *update.Client) {
	defer s.wg.Done()
	defer func() {
		if r := recover(); r != nil {
			slog.Error("面板更新后台准备协程发生 panic", "version", job.version, "panic", r)
			s.mu.Lock()
			if s.download != nil && s.download.Stage != DownloadFailed && s.download.Stage != AwaitingRestart {
				s.download.Error = "更新准备发生内部异常，请查看服务日志后重试。"
				s.download.publish(DownloadFailed)
			}
			s.mu.Unlock()
		}
	}()
	ctx, cancel := context.WithTimeout(s.root, 15*time.Minute)
	defer cancel()
	err := s.downloadPackage(ctx, job, updater)
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.download.Stage != preparing {
		s.download.progress = s.progress.Status(update.State{})
	}
	if err != nil {
		slog.Warn("准备面板更新失败", "version", job.version, "error", err)
		stage := DownloadFailed
		// 只推送可公开的错误类别和授权检查提示，底层网络地址与文件路径留在服务日志。
		var block *installBlockError
		var fileErr *os.PathError
		switch {
		case s.root.Err() != nil:
			stage = Interrupted
			s.download.Error = "下载或校验已中断，请重试。"
		case errors.As(err, &block):
			s.download.Error = block.reason
		case errors.Is(err, context.DeadlineExceeded):
			s.download.Error = "更新请求超时，请检查网络连接后重试。"
		case errors.As(err, &fileErr):
			s.download.Error = "无法读写临时更新包，请检查可用空间和目录权限。"
		case s.download.Stage == preparing:
			s.download.Error = "更新准备失败，请重新检查更新与授权。"
		case s.download.Stage == Validating:
			s.download.Error = "更新包校验或暂存失败，请查看更新服务日志。"
		case errors.Is(err, errResponseTooLarge), errors.Is(err, update.ErrPackageIntegrity):
			s.download.Error = "更新包大小或摘要与签名清单不符，已停止更新。请重新下载。"
		default:
			s.download.Error = "更新包下载未完成，请检查网络和更新源后重试。"
		}
		s.download.publish(stage)
		return
	}
	s.download.publish(AwaitingRestart)
	s.download = nil
}

func (s *Service) downloadPackage(ctx context.Context, job candidate, updater *update.Client) (resultErr error) {
	state, err := updater.Status(ctx)
	if err != nil {
		return err
	}
	if state.Busy() || state.Phase == update.Prepared {
		return errors.New("请先完成或放弃当前更新")
	}
	policy, err := s.RefreshTrust(ctx, updater)
	if err != nil {
		return err
	}
	if _, _, err := update.VerifyWithPolicy(job.manifest, job.signature, policy, time.Now()); err != nil {
		return err
	}
	s.progress.Begin(job.version, state.ID)
	s.setDownloadStage(Downloading)
	defer func() {
		if resultErr != nil {
			stage := DownloadFailed
			if s.root.Err() != nil {
				stage = Interrupted
			}
			s.progress.DownloadStage(job.version, stage)
		}
	}()
	client := *s.httpClient
	client.Timeout = 14 * time.Minute
	response, err := fetch(ctx, &client, job.url, job.asset.Size)
	if err != nil {
		return err
	}
	defer response.Body.Close()
	file, err := os.CreateTemp("", "nxpanel-update-*")
	if err != nil {
		return err
	}
	defer file.Close()
	defer os.Remove(file.Name())
	if err := os.Remove(file.Name()); err != nil {
		return err
	}
	if err := update.CopyPackage(file, &progressReader{source: response.Body, service: s}, job.asset); err != nil {
		return err
	}
	if _, err := file.Seek(0, io.SeekStart); err != nil {
		return err
	}
	s.progress.DownloadStage(job.version, Validating)
	s.setDownloadStage(Validating)
	staged, err := updater.Stage(ctx, job.manifest, job.signature, file)
	if err == nil {
		s.progress.Status(staged)
	}
	return err
}

type progressReader struct {
	source  io.Reader
	service *Service
}

func (reader *progressReader) Read(buffer []byte) (int, error) {
	count, err := reader.source.Read(buffer)
	reader.service.mu.Lock()
	d := reader.service.download
	d.Received += int64(count)
	// 每次读取都累计字节，限制的是推送频率，阶段切换不受节流影响。
	if count > 0 && time.Since(d.lastSent) >= 250*time.Millisecond {
		d.lastSent = time.Now()
		d.publish(Downloading)
	}
	reader.service.mu.Unlock()
	return count, err
}
