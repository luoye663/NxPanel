package agent

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"
	"unicode"

	"github.com/luoye663/nxpanel/internal/app"
	"golang.org/x/sys/unix"

	"github.com/luoye663/nxpanel/internal/nginxmodule"
)

type moduleReceipt struct {
	ID            string `json:"id"`
	Tag           string `json:"tag"`
	Repository    string `json:"repository"`
	Commit        string `json:"commit"`
	SourceSHA256  string `json:"source_sha256"`
	ModuleSHA256  string `json:"module_sha256"`
	RuntimeSHA256 string `json:"runtime_sha256"`
}

type moduleActivation struct {
	Operation string `json:"operation_id"`
	Module    string `json:"module"`
	Action    string `json:"action"`
	Asset     string `json:"asset"`
	Backup    string `json:"backup"`
}

func (source moduleSource) receiptDir() string { return filepath.Join(source.stateDir(), "receipts") }
func (source moduleSource) receiptPath(id string) string {
	return filepath.Join(source.receiptDir(), id+".json")
}
func (source moduleSource) activationJournal() string {
	return filepath.Join(source.stateDir(), "activation.json")
}

func (source moduleSource) checkActivationJournal() error {
	if _, err := os.Lstat(source.activationJournal()); !os.IsNotExist(err) {
		return fmt.Errorf("上次模块加载操作需人工检查：%s", source.activationJournal())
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

func (s *Server) uninstallOffer(ctx context.Context, offer *moduleOffer) error {
	source := s.moduleSource
	var receipt moduleReceipt
	if err := modulePrivateDir(source.receiptDir(), false); err != nil {
		return fmt.Errorf("已安装模块的卸载凭据无法读取")
	}
	if err := readModuleState(source.receiptPath(offer.module.ID), 4096, &receipt); err != nil ||
		receipt.ID != offer.module.ID || !nginxmodule.ValidTag(receipt.Tag) || !nginxmodule.ValidRepository(receipt.Repository) ||
		!nginxmodule.ValidCommit(receipt.Commit) || !nginxmodule.ValidDigest(receipt.SourceSHA256) ||
		receipt.RuntimeSHA256 != offer.managed.binaryHash || !nginxmodule.ValidDigest(receipt.ModuleSHA256) ||
		offer.managed.path != source.assetPath(receipt.ID, receipt.ModuleSHA256) {
		return fmt.Errorf("已安装模块的卸载凭据无效")
	}
	digest, err := fingerprintModuleBinary(ctx, offer.managed.path)
	if err != nil || digest != receipt.ModuleSHA256 {
		return fmt.Errorf("已安装模块的 SHA-256 无法核验")
	}
	offer.receipt, offer.path = receipt, offer.managed.path
	offer.identity = "uninstall " + receipt.ID + " " + receipt.ModuleSHA256 + " " + offer.managed.identity()
	return nil
}

func (s *Server) runModuleAction(ctx context.Context, operation string, offer moduleOffer, uninstall bool) nginxmodule.Result {
	result := nginxmodule.Result{State: "failed"}
	fail := func(err error) nginxmodule.Result {
		result.Message = moduleDiagnostic(CmdResult{}, err)
		return result
	}
	var body []byte
	if !uninstall {
		var err error
		body, err = s.buildModule(ctx, offer)
		if err != nil {
			return fail(err)
		}
		// 编译期间可能撤销了发布授权，或更换了运行时；重新验签且须匹配管理员确认的输入。
		fresh, err := s.prepareModuleInstall(ctx, offer.module.ID, offer.manifest.Release.Tag, true)
		if err != nil || fresh.confirmation != offer.confirmation {
			return fail(fmt.Errorf("编译期间模块授权、运行时或配置发生变化，请重新预检: %w", errors.Join(err, ErrFileConflict)))
		}
		offer.path = s.moduleSource.assetPath(offer.module.ID, sha256Text(body))
		offer.receipt = moduleReceipt{ID: offer.module.ID, Tag: offer.manifest.Release.Tag,
			Repository: offer.manifest.Release.Repository, Commit: offer.manifest.Commit, SourceSHA256: offer.manifest.Source.SHA256,
			ModuleSHA256: sha256Text(body), RuntimeSHA256: offer.recipe.BinarySHA256}
	}
	result.Version, result.ModuleSHA256 = offer.receipt.Tag, offer.receipt.ModuleSHA256
	if err := s.activateModule(ctx, operation, offer, body, uninstall); err != nil {
		if errors.Is(err, errModuleActivationUnconfirmed) {
			result.State = "needs_attention"
		}
		return fail(err)
	}
	result.State = "success"
	return result
}

var errModuleActivationUnconfirmed = errors.New("模块加载状态未确认，需人工核对")

func (s *Server) activateModule(ctx context.Context, operation string, offer moduleOffer, body []byte, uninstall bool) error {
	if !s.executor.lifecycleMu.TryLock() {
		return errModuleBusy
	}
	defer s.executor.lifecycleMu.Unlock()
	if !s.transactionMu.TryLock() {
		return errModuleBusy
	}
	defer s.transactionMu.Unlock()
	instance, _, err := s.inspectModuleRuntime(ctx)
	if err != nil || moduleConfirmation(instance, offer.identity) != offer.confirmation {
		return fmt.Errorf("Nginx 运行时或主配置已变化: %w", errors.Join(err, ErrFileConflict))
	}
	source, id := s.moduleSource, offer.module.ID
	managed, err := source.managedModules(instance)
	if err != nil {
		return err
	}
	if managed[id].identity() != offer.managed.identity() {
		return ErrFileConflict
	}
	workers, err := instance.activeWorkers(instance.selection)
	if err != nil {
		return err
	}
	if err := s.moduleActionReadiness(ctx, instance, len(workers) != 0, id, offer.path); err != nil {
		return err
	}
	paths, static, _, err := instance.moduleCurrent(offer.module, managed[id], len(workers) != 0)
	if err != nil || static || uninstall && (len(paths) != 1 || !paths[offer.path] || instance.moduleRefs[offer.path] != 1) || !uninstall && len(paths) != 0 {
		return fmt.Errorf("模块加载来源已变化，未执行操作")
	}
	oldMaster := moduleProcessRef(*instance.selection.master)
	pidfd, err := unix.PidfdOpen(instance.selection.master.pid, 0)
	if err != nil {
		return fmt.Errorf("无法锁定待重载 Nginx 主进程: %w", err)
	}
	defer unix.Close(pidfd)
	wait, err := s.captureReloadGeneration(ctx)
	if err != nil {
		return fmt.Errorf("无法确认 Nginx worker 代际: %w", err)
	}
	if result, err := instance.testRestart(ctx, instance.selection.options); err != nil {
		return fmt.Errorf("当前 Nginx 配置检查失败：%s", moduleDiagnostic(result, err))
	}
	for _, dir := range []string{source.stateDir(), source.activeDir(), source.receiptDir()} {
		if err := modulePrivateDir(dir, true); err != nil {
			return err
		}
	}
	fragment, receipt := source.fragmentPath(id), source.receiptPath(id)
	backupBase := filepath.Join(s.cfg.Nginx.PanelDir, "backups")
	if _, err := s.policy.Validate(backupBase); err != nil {
		return err
	}
	policy := *s.policy
	policy.moduleTransactionFiles = []string{fragment, receipt}
	tx, err := NewTransaction(operation, backupBase, &policy, s.cfg.Nginx.WebUser, s.cfg.Nginx.WebGroup)
	if err != nil {
		return err
	}
	changes, err := moduleChanges(source, instance, offer, uninstall)
	if err != nil {
		return err
	}
	if !uninstall {
		if err := modulePrivateDir(filepath.Dir(offer.path), true); err != nil {
			return err
		}
		if err := writeFileAtomic(offer.path, body, 0600); err != nil {
			return err
		}
	}
	action := "install"
	if uninstall {
		action = "uninstall"
	}
	journal := source.activationJournal()
	if err := writeModuleState(journal, moduleActivation{operation, id, action, offer.path, tx.BackupDir}); err != nil {
		if !uninstall {
			_ = removeModuleState(offer.path)
		}
		return err
	}
	finish := func(removeAsset bool) error {
		if removeAsset {
			if err := removeModuleState(offer.path); err != nil {
				return errors.Join(errModuleActivationUnconfirmed, err)
			}
			if err := removeModuleState(filepath.Dir(offer.path)); err != nil {
				return errors.Join(errModuleActivationUnconfirmed, err)
			}
		}
		if err := removeModuleState(journal); err != nil {
			return errors.Join(errModuleActivationUnconfirmed, err)
		}
		return nil
	}
	rollback := func(cause error) error {
		if err := tx.Rollback(ctx); err != nil {
			return errors.Join(errModuleActivationUnconfirmed, cause, err)
		}
		return errors.Join(cause, finish(!uninstall))
	}
	if err := tx.Apply(ctx, changes); err != nil {
		if errors.Is(err, errFileRollback) {
			return errors.Join(errModuleActivationUnconfirmed, err)
		}
		return errors.Join(err, finish(!uninstall))
	}
	if result, err := instance.testRestart(ctx, instance.selection.options); err != nil {
		return rollback(fmt.Errorf("配置检查失败，未重载 Nginx：%s", moduleDiagnostic(result, err)))
	}
	probe := nginxGeneration{proc: instance.procRoot}
	current, err := probe.identity(oldMaster.pid)
	if err != nil || current != oldMaster || ctx.Err() != nil {
		return rollback(fmt.Errorf("待重载 Nginx 实例已变化或操作取消"))
	}
	if err := unix.PidfdSendSignal(pidfd, unix.SIGHUP, nil, 0); err != nil {
		return rollback(fmt.Errorf("发送 Nginx 重载信号失败: %w", err))
	}
	confirm, cancel := context.WithTimeout(ctx, s.executor.timeouts.Reload)
	defer cancel()
	if err := wait(confirm); err != nil {
		return errors.Join(errModuleActivationUnconfirmed, err)
	}
	applied, _, err := s.inspectModuleRuntime(confirm)
	if err != nil || applied.selection.master == nil || moduleProcessRef(*applied.selection.master) != oldMaster || applied.binaryHash != instance.binaryHash {
		return errors.Join(errModuleActivationUnconfirmed, err)
	}
	appliedManaged, err := source.managedModules(applied)
	if err != nil {
		return errors.Join(errModuleActivationUnconfirmed, err)
	}
	loadedPaths, _, loaded, err := applied.moduleCurrent(offer.module, appliedManaged[id], true)
	if err != nil || uninstall && (loaded || len(loadedPaths) != 0 || appliedManaged[id].path != "") ||
		!uninstall && (!loaded || len(loadedPaths) != 1 || applied.moduleRefs[offer.path] != 1 || appliedManaged[id].path != offer.path) {
		return errors.Join(errModuleActivationUnconfirmed, err)
	}
	go cleanupOldBackups(backupBase, s.cfg.Nginx.BackupMaxCount, app.ParseDurationOrDefault(s.cfg.Nginx.BackupMaxAge, 168*time.Hour))
	return finish(uninstall)
}

func moduleChanges(source moduleSource, instance moduleRuntime, offer moduleOffer, uninstall bool) ([]FileChange, error) {
	id := offer.module.ID
	changes := []FileChange{{Type: "check", Path: instance.selection.options.conf, ExpectedHash: sha256Text(instance.conf), FollowSymlink: true}}
	if uninstall {
		return append(changes, FileChange{Type: "remove", Path: source.fragmentPath(id)}, FileChange{Type: "remove", Path: source.receiptPath(id)}), nil
	}
	fragment := fmt.Sprintf("%s%s %s\nload_module \"%s\";\n", moduleFragmentMark, instance.binaryHash, offer.module.Symbol, offer.path)
	receipt, err := json.Marshal(offer.receipt)
	if err != nil {
		return nil, err
	}
	if !bytes.HasPrefix(instance.conf, []byte(source.includeBlock())) {
		updated := append([]byte(source.includeBlock()), instance.conf...)
		changes[0].Type, changes[0].Content = "write", updated
	}
	return append(changes, FileChange{Type: "write", Path: source.fragmentPath(id), Perm: 0600, Content: []byte(fragment)},
		FileChange{Type: "write", Path: source.receiptPath(id), Perm: 0600, Content: receipt}), nil
}

func moduleDiagnostic(result CmdResult, err error) string {
	diagnostic := strings.TrimSpace(result.Stderr)
	if diagnostic == "" && err != nil {
		diagnostic = err.Error()
	}
	return strings.Map(func(char rune) rune {
		if unicode.IsControl(char) && char != '\n' && char != '\t' {
			return -1
		}
		return char
	}, strings.ToValidUTF8(diagnostic[:min(len(diagnostic), 2048)], "�"))
}
