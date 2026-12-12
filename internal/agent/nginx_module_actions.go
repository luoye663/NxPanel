package agent

import (
	"bytes"
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"time"
	"unicode"

	"github.com/luoye663/nxpanel/internal/georuntime"
	"github.com/luoye663/nxpanel/internal/nginxmodule"
)

const (
	moduleProbeTimeout   = 30 * time.Second
	modulePackageTimeout = 3 * time.Minute
	moduleGeoDisabled    = georuntime.SharedHeader + "# GeoIP2 is not loaded.\n"
)

type moduleReceipt struct {
	Tag          string                   `json:"tag"`
	Module       nginxmodule.Module       `json:"module"`
	Asset        nginxmodule.Asset        `json:"asset"`
	SourceSHA256 string                   `json:"source_sha256,omitempty"`
	Build        *nginxmodule.SignedBuild `json:"build,omitempty"`
}

type moduleActionTask struct {
	PreviousTag    string `json:"previous_tag,omitempty"`
	PreviousSHA256 string `json:"previous_sha256,omitempty"`
	Module         string `json:"module"`
	Version        string `json:"version"`
	Action         string `json:"action"`
	SHA256         string `json:"sha256"`
}

func (source moduleSource) receiptDir() string { return filepath.Join(source.stateDir(), "receipts") }
func (source moduleSource) receiptPath(id string) string {
	return filepath.Join(source.receiptDir(), id+".json")
}
func (source moduleSource) actionJournal() string {
	return filepath.Join(source.stateDir(), "action-task.json")
}

func (source moduleSource) checkActionJournal() error {
	if _, err := os.Lstat(source.actionJournal()); !os.IsNotExist(err) {
		return fmt.Errorf("上次模块操作需人工检查：%s", source.actionJournal())
	}
	return nil
}

func removeModuleState(path string) error {
	if err := os.Remove(path); err != nil && !os.IsNotExist(err) {
		return err
	}
	dir, err := os.Open(filepath.Dir(path))
	if err != nil {
		return err
	}
	defer dir.Close()
	return dir.Sync()
}

func sha256Text(data []byte) string { return fmt.Sprintf("%x", sha256.Sum256(data)) }

func readInstalledModuleAsset(path string, asset nginxmodule.Asset) ([]byte, bool) {
	if _, err := trustedRuntimeDir(filepath.Dir(path)); err != nil {
		return nil, false
	}
	file, err := openRuntimeRegular(path)
	if err != nil {
		return nil, false
	}
	defer file.Close()
	body, err := readModuleBytes(file, asset.Size)
	return body, err == nil && moduleAssetMatches(body, asset)
}

func installedModuleAsset(runtime, symbol string, asset nginxmodule.Asset) ([]byte, bool) {
	var directories []string
	switch runtime {
	case "nginx":
		directories = []string{"/usr/lib/nginx/modules", "/usr/lib64/nginx/modules"}
	case "openresty":
		directories = []string{"/usr/local/openresty/nginx/modules"}
	}
	for _, directory := range directories {
		if body, ok := readInstalledModuleAsset(filepath.Join(directory, symbol+".so"), asset); ok {
			return body, true
		}
	}
	return nil, false
}

func (source moduleSource) fetchInstallAsset(ctx context.Context, offer moduleOffer) ([]byte, error) {
	if !source.fixture {
		if offer.receipt.Build == nil || offer.buildRequest == nil {
			return nil, fmt.Errorf("缺少构建服务签发的模块产物")
		}
		return source.fetch(ctx, "builds/"+offer.buildRequest.Key()+"/asset", offer.asset.Size)
	}
	if installed, ok := installedModuleAsset(offer.target.Runtime, offer.module.Symbol, offer.asset); ok {
		return installed, nil
	}
	return source.fetch(ctx, "assets/"+offer.module.ID+"/"+offer.receipt.Tag+"/"+offer.asset.Name, offer.asset.Size)
}

func (s *Server) uninstallOffer(ctx context.Context, source moduleSource, offer *moduleOffer, target nginxmodule.Target) error {
	var receipt moduleReceipt
	err := modulePrivateDir(source.receiptDir(), false)
	if err == nil {
		err = readModuleState(source.receiptPath(offer.module.ID), 4*nginxmodule.MaxEnvelope, &receipt)
	}
	if err != nil {
		return fmt.Errorf("已安装模块的卸载凭据无法读取")
	}
	feed, err := source.savedIndex()
	if err != nil {
		return fmt.Errorf("无法读取最近已验证的模块目录：%w", err)
	}
	entry, registered := feed.module(offer.module.ID)
	if !registered || !nginxmodule.ValidTag(receipt.Tag) {
		return fmt.Errorf("已安装模块的目录授权已移除或凭据无效")
	}
	release, ok := entry.Release(receipt.Tag)
	if !ok {
		return fmt.Errorf("已安装模块的版本不在最近已验证的目录中")
	}
	if entry.Symbol != offer.managed.symbol {
		return fmt.Errorf("已安装模块的符号与目录记录不匹配")
	}
	digest, err := fingerprintModuleBinary(ctx, offer.managed.path)
	if err != nil {
		return fmt.Errorf("已安装模块的 SHA-256 无法核验")
	}
	var assets []nginxmodule.Asset
	if !source.fixture {
		if receipt.Build == nil {
			return fmt.Errorf("缺少构建服务签发的卸载凭据")
		}
		result, err := receipt.Build.Verify(entry, release, feed.policy.Build)
		if err != nil || result.Request.Target != target {
			return fmt.Errorf("无法核验当前运行时的构建卸载凭据")
		}
		assets = []nginxmodule.Asset{result.Asset}
	} else {
		assets = release.Assets
	}
	for _, asset := range assets {
		if asset.SHA256 == digest && (!source.fixture || asset.Matches(target)) {
			offer.module, offer.asset, offer.target, offer.receipt, offer.path = entry.DisplayModule(), asset, target, receipt, offer.managed.path
			offer.identity = "uninstall " + entry.ID + " " + receipt.Tag + " " + asset.SHA256 + " " + offer.managed.identity()
			return nil
		}
	}
	return fmt.Errorf("已安装模块的摘要或当前环境与卸载凭据不匹配")
}

func (s *Server) runModuleAction(ctx context.Context, offer moduleOffer, action string) nginxmodule.Result {
	result := nginxmodule.Result{State: "failed"}
	failure := func(message string) nginxmodule.Result { result.Message = message; return result }
	source := s.moduleSource
	uninstall := action == "uninstall"
	if uninstall {
		source = offer.source
	}
	switching := action == "switch"
	if switching {
		result.PreviousTag = offer.status.CurrentTag
	}
	if os.Geteuid() != 0 {
		return failure("模块操作需要以 root 运行的 Agent")
	}

	var assetBody []byte
	var err error
	if !uninstall {
		assetBody, err = source.fetchInstallAsset(ctx, offer)
		if err != nil {
			return failure(err.Error())
		}
		if !moduleAssetMatches(assetBody, offer.asset) {
			return failure("模块大小或 SHA-256 与签名元数据不符")
		}
	}

	if !s.executor.lifecycleMu.TryLock() {
		return failure(errModuleBusy.Error())
	}
	defer s.executor.lifecycleMu.Unlock()
	if !s.transactionMu.TryLock() {
		return failure(errModuleBusy.Error())
	}
	defer s.transactionMu.Unlock()

	instance, version, err := s.inspectModuleRuntime(ctx)
	if err != nil {
		return failure("无法核验 Nginx 实例：" + err.Error())
	}
	id := offer.module.ID
	previous, err := instance.activeWorkers(instance.selection)
	if err != nil {
		return failure("无法核验 Nginx worker 状态：" + err.Error())
	}
	if err := s.moduleActionReadinessFor(ctx, source, instance, len(previous) != 0, id, offer.path); err != nil {
		return failure(err.Error())
	}
	currentTarget, err := moduleTarget(instance, version)
	if err != nil || currentTarget != offer.target {
		return failure("Nginx 运行时已变化，请重新确认")
	}
	managed, err := source.managedModules(instance)
	if err != nil {
		return failure(err.Error())
	}
	entry := managed[id]
	paths, static, loaded, err := instance.moduleCurrent(offer.module, entry, len(previous) != 0)
	precondition := err == nil && !static
	if switching {
		precondition = precondition && loaded && len(paths) == 1 && paths[entry.path] && instance.moduleRefs[entry.path] == 1 &&
			entry.identity() == offer.managed.identity() && moduleConfirmation(instance, currentTarget, offer.identity) == offer.confirmation
	} else if uninstall {
		digest, err := fingerprintModuleBinary(ctx, entry.path)
		precondition = precondition && err == nil && digest == offer.asset.SHA256 && entry.path == offer.path && len(paths) == 1 && instance.moduleRefs[entry.path] == 1 && entry.identity() == offer.managed.identity() && moduleConfirmation(instance, currentTarget, offer.identity) == offer.status.UninstallConfirmation
	} else {
		precondition = precondition && !loaded && len(paths) == 0 && entry.path == "" && moduleConfirmation(instance, currentTarget, offer.identity) == offer.confirmation
	}
	if !precondition || ctx.Err() != nil {
		return failure("模块、配置或运行时状态已变化，未执行操作")
	}
	if testOut, err := instance.testRestart(ctx, instance.selection.options); err != nil {
		return failure("现有 Nginx 配置未通过检查：" + moduleDiagnostic(testOut, err))
	}
	now := time.Now()
	if !uninstall {
		if (!offer.trustExpiry.IsZero() && !now.Before(offer.trustExpiry)) || (!offer.catalogExpiry.IsZero() && !now.Before(offer.catalogExpiry)) {
			return failure("授权清单或模块目录已过期")
		}
	}

	for _, dirPath := range []string{source.stateDir(), source.receiptDir()} {
		if err := modulePrivateDir(dirPath, true); err != nil {
			return failure(err.Error())
		}
	}

	master := moduleProcessRef(*instance.selection.master)
	argv := instance.selection.options.args()
	result.Version, result.AssetSHA256 = offer.asset.Version, offer.asset.SHA256

	journal := source.actionJournal()
	task := moduleActionTask{
		Module: id, Action: action, Version: offer.asset.Version, SHA256: offer.asset.SHA256,
		PreviousTag: result.PreviousTag, PreviousSHA256: offer.previousAsset.SHA256,
	}
	if err := writeModuleState(journal, task); err != nil {
		return failure("无法建立模块操作记录，未执行")
	}

	var execErr error
	var rollbackUnconfirmed bool
	if switching {
		master, execErr, rollbackUnconfirmed = s.executeModuleSwitch(ctx, instance, master, offer, assetBody)
	} else if uninstall {
		execErr, rollbackUnconfirmed = s.executeDeclarativeUninstall(ctx, source, instance, master, offer, entry, len(managed) == 1)
	} else {
		execErr, rollbackUnconfirmed = s.executeDeclarativeInstall(ctx, instance, master, offer, assetBody)
	}

	slog.Info("Nginx 声明式模块操作结束", "module", id, "action", action, "version", result.Version, "asset_sha256", offer.asset.SHA256, "err", execErr, "rollback_unconfirmed", rollbackUnconfirmed)

	uncertain := func(message string) nginxmodule.Result {
		result.State = "needs_attention"
		return failure(message + "；任务记录：" + journal)
	}

	if rollbackUnconfirmed {
		return uncertain("模块操作结果或回滚未确认：" + execErr.Error())
	}

	current, _, inspectErr := s.inspectModuleRuntime(ctx)
	if inspectErr != nil || current.selection.master == nil || moduleProcessRef(*current.selection.master) != master || current.binaryHash != instance.binaryHash || current.confPath != instance.confPath || !slices.Equal(current.selection.options.args(), argv) {
		return uncertain("操作结束后无法核验目标 Nginx 实例")
	}
	if switching && !bytes.Equal(current.conf, instance.conf) {
		return uncertain("切换期间主配置已变化")
	}
	if testOut, err := current.testRestart(ctx, current.selection.options); err != nil {
		return uncertain("操作结束后 Nginx 配置检查失败：" + moduleDiagnostic(testOut, err))
	}
	currentManaged, inspectErr := source.managedModules(current)
	if inspectErr != nil {
		return uncertain("操作结束后无法核验托管配置")
	}
	currentEntry := currentManaged[id]
	workers, inspectErr := current.activeWorkers(current.selection)
	if inspectErr != nil {
		return uncertain("无法核验模块操作后的 Nginx worker 状态")
	}
	currentPaths, currentStatic, currentLoaded, inspectErr := current.moduleCurrent(offer.module, currentEntry, len(workers) != 0)
	if inspectErr != nil || currentStatic {
		return uncertain("无法核验模块最终状态")
	}

	if execErr != nil {
		if !bytes.Equal(instance.conf, current.conf) || entry.identity() != currentEntry.identity() || currentLoaded != loaded {
			return uncertain("操作失败，但原配置未确认恢复")
		}
		if uninstall || switching {
			expected := offer.asset.SHA256
			if switching {
				expected = offer.previousAsset.SHA256
			}
			digest, err := fingerprintModuleBinary(ctx, entry.path)
			if err != nil || digest != expected {
				return uncertain("操作失败，但原模块产物未确认保留")
			}
		}
		if err := removeModuleState(journal); err != nil {
			return uncertain("无法清理模块操作记录")
		}
		return failure(execErr.Error())
	}

	if len(workers) == 0 {
		return uncertain("未确认 Nginx 新一代 worker 接管")
	}
	for worker := range workers {
		if previous[worker] {
			return uncertain("未确认 Nginx 旧 worker 退出接管")
		}
	}
	if uninstall {
		if currentLoaded || len(currentPaths) != 0 || currentEntry.path != "" {
			return uncertain("未确认已移除模块加载项")
		}
		if len(managed) == 1 && bytes.Contains(current.conf, []byte(moduleIncludeMark)) {
			return uncertain("未确认已移除主配置模块加载入口")
		}
		if err := removeModuleState(source.receiptPath(id)); err != nil {
			return uncertain("无法清除卸载凭据")
		}
	} else {
		digest, err := fingerprintModuleBinary(ctx, offer.path)
		if !currentLoaded || len(currentPaths) != 1 || current.moduleRefs[offer.path] != 1 || currentEntry.path != offer.path || currentEntry.symbol != offer.module.Symbol || err != nil || digest != offer.asset.SHA256 {
			return uncertain("未确认已启用匹配的模块产物")
		}
		if switching {
			if !bytes.Equal(currentEntry.fragment, offer.fragmentBody(current)) {
				return uncertain("切换后的模块加载片段与预期不符")
			}
			if err := s.moduleActionReadiness(ctx, current, true, id, offer.path); err != nil {
				return uncertain("切换后无法核验目标实例：" + err.Error())
			}
		}
		if err := writeModuleState(source.receiptPath(id), offer.receipt); err != nil {
			return uncertain("无法保存离线卸载凭据")
		}
	}
	if err := removeModuleState(journal); err != nil {
		return uncertain("无法清理模块操作记录")
	}
	result.State = "success"
	return result
}

func (s *Server) stageModuleAsset(ctx context.Context, instance moduleRuntime, master nginxProcess, offer moduleOffer, assetBody []byte) error {
	source := s.moduleSource
	workDir, err := os.MkdirTemp(source.stateDir(), "install-")
	if err != nil {
		return fmt.Errorf("无法创建私有临时目录：%w", err)
	}
	defer os.RemoveAll(workDir)
	if err := os.Chmod(workDir, 0700); err != nil {
		return fmt.Errorf("无法保护临时目录权限：%w", err)
	}
	stagedTemp := filepath.Join(workDir, "asset.so")
	if err := os.WriteFile(stagedTemp, assetBody, 0600); err != nil {
		return fmt.Errorf("无法写入待试载模块：%w", err)
	}

	// 1. Trial probe (and declarative runtime dependency installation if needed)
	if err := probeModuleWithDeps(ctx, instance, workDir, stagedTemp, offer.target, offer.module.RuntimeDeps); err != nil {
		return err
	}

	// Re-verify master, binary, and nginx.conf haven't drifted during probe / dependency install
	if err := verifyRuntimeUnchanged(ctx, instance, master); err != nil {
		return err
	}

	// 2. Stage verified .so into <stateDir>/<sha256>/<id>.so
	destDir := filepath.Dir(offer.path)
	if err := modulePrivateDir(destDir, true); err != nil {
		return fmt.Errorf("无法创建模块目录：%w", err)
	}
	if _, statErr := os.Lstat(offer.path); os.IsNotExist(statErr) {
		if err := installPrivateFile(offer.path, assetBody); err != nil {
			return fmt.Errorf("无法落盘模块产物：%w", err)
		}
	} else {
		existing, err := readRegularExact(offer.path, offer.asset.Size)
		if err != nil || !bytes.Equal(existing, assetBody) {
			return fmt.Errorf("已有模块缓存与签名产物不一致")
		}
	}

	return nil
}

func (offer moduleOffer) fragmentBody(instance moduleRuntime) []byte {
	return []byte(fmt.Sprintf("%s%s %s\nload_module %q;\n", moduleFragmentMark, instance.binaryHash, offer.module.Symbol, offer.path))
}

func (s *Server) executeDeclarativeInstall(ctx context.Context, instance moduleRuntime, master nginxProcess, offer moduleOffer, assetBody []byte) (error, bool) {
	source := s.moduleSource
	if err := s.stageModuleAsset(ctx, instance, master, offer, assetBody); err != nil {
		return err, false
	}
	// 3. Prepare active fragment and main nginx.conf include
	if err := modulePrivateDir(source.activeDir(), true); err != nil {
		return err, false
	}
	fragmentPath := source.fragmentPath(offer.module.ID)
	fragmentBody := offer.fragmentBody(instance)
	includeBlock := []byte(source.includeBlock())
	var mainCandidate []byte
	needMainUpdate := !bytes.HasPrefix(instance.conf, includeBlock)
	if needMainUpdate {
		if bytes.Contains(instance.conf, []byte(moduleIncludeMark)) {
			return fmt.Errorf("主配置中存在异常的模块加载标记"), false
		}
		mainCandidate = append(append([]byte{}, includeBlock...), instance.conf...)
	}

	// 4. Apply mutations with rollback tracking
	fragmentChanged := false
	mainChanged := false
	signalled := false

	rollback := func(cause error) (error, bool) {
		restored := true
		if mainChanged {
			if err := replaceFileChecked(instance.confPath, mainCandidate, instance.conf); err != nil {
				restored = false
			}
		}
		if fragmentChanged {
			if cur, err := readRegularExact(fragmentPath, 4096); err != nil || !bytes.Equal(cur, fragmentBody) || os.Remove(fragmentPath) != nil {
				restored = false
			}
		}
		if restored && signalled {
			if _, err := instance.testRestart(ctx, instance.selection.options); err != nil || reloadModuleWorkers(ctx, instance, master) != nil {
				restored = false
			}
		}
		return cause, !restored
	}

	if err := installPrivateFile(fragmentPath, fragmentBody); err != nil {
		return fmt.Errorf("模块加载片段已存在或无法写入：%w", err), false
	}
	fragmentChanged = true

	if needMainUpdate {
		if err := replaceFileChecked(instance.confPath, instance.conf, mainCandidate); err != nil {
			return rollback(fmt.Errorf("写入 Nginx 主配置失败：%w", err))
		}
		mainChanged = true
	}

	// 5. Full nginx -t + SIGHUP + verify new worker generation
	if testOut, err := instance.testRestart(ctx, instance.selection.options); err != nil {
		return rollback(fmt.Errorf("Nginx 配置检查未通过：%s", moduleDiagnostic(testOut, err)))
	}
	if !sameModuleMaster(instance, master) {
		return rollback(fmt.Errorf("Nginx 主进程已变化"))
	}
	signalled = true
	if err := reloadModuleWorkers(ctx, instance, master); err != nil {
		return rollback(fmt.Errorf("未确认 Nginx 新 worker 接管：%w", err))
	}
	return nil, false
}

func stripModuleIncludeBlock(conf []byte, source moduleSource) ([]byte, bool) {
	includeBlock := []byte(source.includeBlock())
	if !bytes.HasPrefix(conf, includeBlock) {
		return nil, false
	}
	return append([]byte{}, conf[len(includeBlock):]...), true
}

func (s *Server) executeDeclarativeUninstall(ctx context.Context, source moduleSource, instance moduleRuntime, master nginxProcess, offer moduleOffer, entry managedModule, lastModule bool) (error, bool) {
	if err := verifyRuntimeUnchanged(ctx, instance, master); err != nil {
		return err, false
	}

	// Optional GeoIP2 shared config reset (strict template match, never overwrites user edits)
	var sharedPath string
	var sharedOriginal, sharedCandidate []byte
	if offer.module.ID == nginxmodule.GeoIP2 {
		var err error
		sharedPath, sharedOriginal, sharedCandidate, err = prepareGeoIP2SharedReset(s.cfg.Nginx.PanelDir)
		if err != nil {
			return err, false
		}
	}

	fragmentPath := source.fragmentPath(offer.module.ID)
	curFragment, err := readRegularExact(fragmentPath, 4096)
	if err != nil || !bytes.Equal(curFragment, entry.fragment) {
		return fmt.Errorf("模块加载片段已变化，未执行卸载"), false
	}

	var mainCandidate []byte
	removeMainInclude := false
	if lastModule {
		mainCandidate, removeMainInclude = stripModuleIncludeBlock(instance.conf, source)
	}

	fragmentRemoved := false
	mainChanged := false
	sharedChanged := false
	signalled := false

	rollback := func(cause error) (error, bool) {
		restored := true
		if sharedChanged {
			if err := replaceFileChecked(sharedPath, sharedCandidate, sharedOriginal); err != nil {
				restored = false
			}
		}
		if mainChanged {
			if err := replaceFileChecked(instance.confPath, mainCandidate, instance.conf); err != nil {
				restored = false
			}
		}
		if fragmentRemoved {
			if err := installPrivateFile(fragmentPath, curFragment); err != nil {
				restored = false
			}
		}
		if restored && signalled {
			if _, err := instance.testRestart(ctx, instance.selection.options); err != nil || reloadModuleWorkers(ctx, instance, master) != nil {
				restored = false
			}
		}
		return cause, !restored
	}

	if err := os.Remove(fragmentPath); err != nil {
		return fmt.Errorf("无法移除模块加载片段：%w", err), false
	}
	fragmentRemoved = true

	if removeMainInclude {
		if err := replaceFileChecked(instance.confPath, instance.conf, mainCandidate); err != nil {
			return rollback(fmt.Errorf("移除 Nginx 主配置模块加载入口失败：%w", err))
		}
		mainChanged = true
	}

	if sharedPath != "" {
		if err := replaceFileChecked(sharedPath, sharedOriginal, sharedCandidate); err != nil {
			return rollback(fmt.Errorf("重置 GeoIP2 共享配置失败：%w", err))
		}
		sharedChanged = true
	}

	if testOut, err := instance.testRestart(ctx, instance.selection.options); err != nil {
		return rollback(fmt.Errorf("Nginx 配置检查未通过，请确认没有站点仍引用该模块：%s", moduleDiagnostic(testOut, err)))
	}
	if !sameModuleMaster(instance, master) {
		return rollback(fmt.Errorf("Nginx 主进程已变化"))
	}
	signalled = true
	if err := reloadModuleWorkers(ctx, instance, master); err != nil {
		return rollback(fmt.Errorf("未确认 Nginx 新 worker 接管：%w", err))
	}
	return nil, false
}

func prepareGeoIP2SharedReset(panelDir string) (string, []byte, []byte, error) {
	target := georuntime.ConfigPath(panelDir)
	info, err := os.Lstat(target)
	if os.IsNotExist(err) {
		return "", nil, nil, nil
	}
	if err != nil || !info.Mode().IsRegular() || info.Size() > 4096 {
		return "", nil, nil, fmt.Errorf("GeoIP2 共享配置文件不可安全核验")
	}
	original, err := readRegularExact(target, 4096)
	if err != nil {
		return "", nil, nil, fmt.Errorf("无法读取 GeoIP2 共享配置")
	}
	disabled := []byte(moduleGeoDisabled)
	if bytes.Equal(original, disabled) {
		return "", nil, nil, nil
	}
	lines := strings.SplitN(string(original), "\n", 3)
	if len(lines) < 2 {
		return "", nil, nil, fmt.Errorf("GeoIP2 共享配置已被手动修改，请先清理后再卸载")
	}
	quoted, ok := strings.CutPrefix(lines[1], "geoip2 \"")
	quoted, ok2 := strings.CutSuffix(quoted, "\" {")
	if !ok || !ok2 || quoted == "" {
		return "", nil, nil, fmt.Errorf("GeoIP2 共享配置已被手动修改，请先清理后再卸载")
	}
	mmdb := strings.NewReplacer(`\"`, `"`, `\\`, `\`).Replace(quoted)
	expected, err := georuntime.Config(mmdb)
	if err != nil || !bytes.Equal([]byte(expected), original) {
		return "", nil, nil, fmt.Errorf("GeoIP2 共享配置已被手动修改，请先清理后再卸载")
	}
	return target, original, disabled, nil
}

func probeModuleWithDeps(ctx context.Context, instance moduleRuntime, workDir, assetPath string, target nginxmodule.Target, deps *nginxmodule.RuntimeDeps) error {
	out, err := probeModuleAsset(ctx, instance, workDir, assetPath)
	if err == nil {
		return nil
	}
	if deps == nil || !probeMissingSharedLib(out.Stderr, deps.SharedLib) {
		return fmt.Errorf("模块试载未通过：%s", moduleCleanDiagnostic(out, err))
	}
	osID, _, _ := strings.Cut(target.OS, ":")
	pkgs := deps.Packages[osID]
	if len(pkgs) == 0 {
		return fmt.Errorf("缺少运行库 %s，当前系统 %s 未声明可自动安装的运行库包，请手动从可信系统源安装", deps.SharedLib, target.OS)
	}
	if err := installRuntimePackages(ctx, osID, pkgs); err != nil {
		return fmt.Errorf("安装模块运行库依赖失败：%w", err)
	}
	out, err = probeModuleAsset(ctx, instance, workDir, assetPath)
	if err != nil {
		return fmt.Errorf("安装依赖后模块试载仍未通过：%s", moduleCleanDiagnostic(out, err))
	}
	return nil
}

func probeModuleAsset(ctx context.Context, instance moduleRuntime, workDir, assetPath string) (CmdResult, error) {
	probeConf := filepath.Join(workDir, "probe.conf")
	body := fmt.Sprintf("load_module %q;\nerror_log stderr;\npid probe.pid;\nevents {}\nhttp {}\n", assetPath)
	if err := os.WriteFile(probeConf, []byte(body), 0600); err != nil {
		return CmdResult{}, err
	}
	bin := canonicalRuntimePath(instance.bin)
	env := []string{"PATH=/usr/sbin:/usr/bin:/sbin:/bin", "LC_ALL=C", "HOME=" + workDir, "TMPDIR=" + workDir}
	return runBoundedCommand(ctx, workDir, env, moduleProbeTimeout, bin, "-t", "-e", "stderr", "-p", workDir+"/", "-c", probeConf)
}

func probeMissingSharedLib(stderr, sharedLib string) bool {
	if !nginxmodule.ValidSharedLib(sharedLib) {
		return false
	}
	escaped := regexp.QuoteMeta(sharedLib)
	pattern := regexp.MustCompile(escaped + `[^\s:]*:\s*(cannot open shared object file:\s*)?No such file|Error loading shared library\s+` + escaped)
	return pattern.MatchString(stderr)
}

func installRuntimePackages(ctx context.Context, osID string, pkgs []string) error {
	if len(pkgs) == 0 || len(pkgs) > nginxmodule.MaxPackagesItem {
		return fmt.Errorf("无效的运行库包列表")
	}
	for _, pkg := range pkgs {
		if !nginxmodule.ValidPackageName(pkg) {
			return fmt.Errorf("拒绝安装非法包名：%s", pkg)
		}
	}
	env := []string{"PATH=/usr/sbin:/usr/bin:/sbin:/bin", "LC_ALL=C", "LANG=C", "DEBIAN_FRONTEND=noninteractive"}
	switch osID {
	case "debian", "ubuntu":
		baseArgs := []string{
			"-o", "Acquire::https::Timeout=20",
			"-o", "Acquire::http::Timeout=20",
			"-o", "Acquire::AllowInsecureRepositories=false",
			"-o", "Acquire::AllowDowngradeToInsecureRepositories=false",
			"-o", "APT::Get::AllowUnauthenticated=false",
		}
		installArgs := append(append([]string{}, baseArgs...), "install", "-y", "--no-install-recommends", "--no-remove", "--")
		installArgs = append(installArgs, pkgs...)
		if _, err := runBoundedCommand(ctx, "/", env, modulePackageTimeout, "/usr/bin/apt-get", installArgs...); err == nil {
			return nil
		}
		updateArgs := append(append([]string{}, baseArgs...), "-o", "APT::Update::Error-Mode=any", "update")
		if out, err := runBoundedCommand(ctx, "/", env, modulePackageTimeout, "/usr/bin/apt-get", updateArgs...); err != nil {
			return fmt.Errorf("apt-get update 失败：%s", moduleCleanDiagnostic(out, err))
		}
		if out, err := runBoundedCommand(ctx, "/", env, modulePackageTimeout, "/usr/bin/apt-get", installArgs...); err != nil {
			return fmt.Errorf("apt-get install 失败：%s", moduleCleanDiagnostic(out, err))
		}
		return nil
	case "rocky":
		args := append([]string{"-y", "--setopt=gpgcheck=1", "--setopt=*.gpgcheck=1", "--setopt=timeout=20", "install", "--"}, pkgs...)
		if out, err := runBoundedCommand(ctx, "/", env, modulePackageTimeout, "/usr/bin/dnf", args...); err != nil {
			return fmt.Errorf("dnf install 失败：%s", moduleCleanDiagnostic(out, err))
		}
		return nil
	case "alpine":
		args := append([]string{"--no-cache", "--no-progress", "add", "--"}, pkgs...)
		if out, err := runBoundedCommand(ctx, "/", env, modulePackageTimeout, "/sbin/apk", args...); err != nil {
			return fmt.Errorf("apk add 失败：%s", moduleCleanDiagnostic(out, err))
		}
		return nil
	default:
		return fmt.Errorf("当前系统 %s 不支持自动安装系统运行库", osID)
	}
}

func sameModuleMaster(instance moduleRuntime, master nginxProcess) bool {
	probe := nginxGeneration{proc: instance.procRoot}
	current, err := probe.identity(master.pid)
	if err != nil || current != master {
		return false
	}
	exe, err := filepath.EvalSymlinks(filepath.Join(instance.procRoot, master.pid, "exe"))
	return err == nil && exe == canonicalRuntimePath(instance.bin)
}

func verifyRuntimeUnchanged(ctx context.Context, instance moduleRuntime, master nginxProcess) error {
	if !sameModuleMaster(instance, master) {
		return fmt.Errorf("操作准备期间 Nginx 主进程已变化")
	}
	digest, err := fingerprintModuleBinary(ctx, canonicalRuntimePath(instance.bin))
	if err != nil || digest != instance.binaryHash {
		return fmt.Errorf("操作准备期间 Nginx 二进制已变化")
	}
	curConf, err := readRegularExact(instance.confPath, int64(len(instance.conf))+1)
	if err != nil || !bytes.Equal(curConf, instance.conf) {
		return fmt.Errorf("操作准备期间 Nginx 主配置已变化")
	}
	return nil
}

func reloadModuleWorkers(ctx context.Context, instance moduleRuntime, master nginxProcess) error {
	if !sameModuleMaster(instance, master) {
		return fmt.Errorf("Nginx 主进程已变化")
	}
	baseline, err := instance.activeWorkers(instance.selection)
	if err != nil || len(baseline) == 0 {
		return fmt.Errorf("未检测到活跃的 Nginx worker")
	}
	pid, err := strconv.Atoi(master.pid)
	if err != nil || pid <= 0 {
		return fmt.Errorf("无效的 Nginx 主进程 PID")
	}
	if !sameModuleMaster(instance, master) {
		return fmt.Errorf("Nginx 主进程已变化")
	}
	if err := syscall.Kill(pid, syscall.SIGHUP); err != nil {
		return err
	}
	var last map[nginxProcess]bool
	stable := 0
	for range 48 {
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(250 * time.Millisecond):
		}
		if !sameModuleMaster(instance, master) {
			return fmt.Errorf("重载期间 Nginx 主进程已变化")
		}
		current, err := instance.activeWorkers(instance.selection)
		if err != nil || len(current) == 0 {
			stable, last = 0, nil
			continue
		}
		ready := true
		for worker := range current {
			if baseline[worker] {
				ready = false
				break
			}
		}
		if ready {
			if sameWorkerSet(last, current) {
				stable++
			} else {
				stable = 0
			}
			if stable >= 2 {
				return nil
			}
		} else {
			stable = 0
		}
		last = current
	}
	return fmt.Errorf("等待新 worker 接管超时")
}

func sameWorkerSet(a, b map[nginxProcess]bool) bool {
	if len(a) != len(b) || len(a) == 0 {
		return false
	}
	for worker := range a {
		if !b[worker] {
			return false
		}
	}
	return true
}

func readRegularExact(path string, limit int64) ([]byte, error) {
	file, err := moduleConfigFile(path)
	if err != nil {
		return nil, err
	}
	defer file.Close()
	return readModuleBytes(file, limit)
}

func installPrivateFile(destination string, payload []byte) error {
	if _, err := os.Lstat(destination); !os.IsNotExist(err) {
		return fmt.Errorf("目标文件已存在：%s", destination)
	}
	dir := filepath.Dir(destination)
	tmp, err := os.CreateTemp(dir, ".nxmodule.*")
	if err != nil {
		return err
	}
	tmpName := tmp.Name()
	defer os.Remove(tmpName)
	if err := tmp.Chmod(0600); err != nil {
		_ = tmp.Close()
		return err
	}
	if _, err := tmp.Write(payload); err != nil {
		_ = tmp.Close()
		return err
	}
	if err := tmp.Sync(); err != nil {
		_ = tmp.Close()
		return err
	}
	if err := tmp.Close(); err != nil {
		return err
	}
	return os.Link(tmpName, destination)
}

func replaceFileChecked(path string, expected, replacement []byte) error {
	current, err := readRegularExact(path, int64(len(expected))+1)
	if err != nil || !bytes.Equal(current, expected) {
		return fmt.Errorf("文件内容已变化：%s", path)
	}
	info, err := os.Lstat(path)
	if err != nil || !info.Mode().IsRegular() {
		return fmt.Errorf("目标不是常规文件：%s", path)
	}
	tmp, err := os.CreateTemp(filepath.Dir(path), ".nxmodule.*")
	if err != nil {
		return err
	}
	tmpName := tmp.Name()
	defer os.Remove(tmpName)
	if err := tmp.Chmod(info.Mode().Perm()); err != nil {
		_ = tmp.Close()
		return err
	}
	if stat, ok := info.Sys().(*syscall.Stat_t); ok {
		_ = tmp.Chown(int(stat.Uid), int(stat.Gid))
	}
	if _, err := tmp.Write(replacement); err != nil {
		_ = tmp.Close()
		return err
	}
	if err := tmp.Sync(); err != nil {
		_ = tmp.Close()
		return err
	}
	if err := tmp.Close(); err != nil {
		return err
	}
	// Re-verify before atomic rename
	recheck, err := readRegularExact(path, int64(len(expected))+1)
	if err != nil || !bytes.Equal(recheck, expected) {
		return fmt.Errorf("替换前文件内容已变化：%s", path)
	}
	return os.Rename(tmpName, path)
}

func moduleCleanDiagnostic(output CmdResult, err error) string {
	return strings.Map(func(char rune) rune {
		if unicode.IsControl(char) && char != '\n' && char != '\t' {
			return -1
		}
		return char
	}, moduleDiagnostic(output, err))
}

func moduleDiagnostic(result CmdResult, err error) string {
	diagnostic := strings.TrimSpace(result.Stderr)
	if diagnostic == "" && err != nil {
		diagnostic = err.Error()
	}
	return strings.ToValidUTF8(diagnostic[:min(len(diagnostic), 2048)], "")
}

func runBoundedCommand(ctx context.Context, dir string, env []string, timeout time.Duration, binary string, args ...string) (CmdResult, error) {
	ctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	cmd := exec.CommandContext(ctx, binary, args...)
	cmd.Dir, cmd.Env = dir, env
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true, Pdeathsig: syscall.SIGKILL}
	cmd.Cancel = func() error {
		err := syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL)
		if errors.Is(err, syscall.ESRCH) {
			return os.ErrProcessDone
		}
		return err
	}
	cmd.WaitDelay = time.Second
	output := newCommandOutputState(2<<20, 4096, cancel)
	cmd.Stdout = commandOutputWriter{state: output}
	cmd.Stderr = commandOutputWriter{state: output, stderr: true}
	err := cmd.Run()
	result, overflow := output.result()
	if overflow != nil {
		return result, overflow
	}
	if ctx.Err() != nil {
		return result, ctx.Err()
	}
	return result, err
}
