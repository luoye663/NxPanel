// agent 包 — 文件事务
//
// 文件事务是 agent 的核心安全机制，确保 Nginx 配置文件修改的原子性：
//  1. 备份：在修改前，将原始文件备份到 backups 目录
//  2. 原子写入：先写临时文件，再 rename，确保断电不损坏
//  3. 测试：执行 nginx -t 验证配置正确性
//  4. Reload：执行 nginx -s reload 使配置生效
//  5. 回滚：如果测试或 reload 失败，从备份恢复原始文件
package agent

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"os"
	"path/filepath"
	"syscall"

	"github.com/luoye663/nxpanel/internal/nginxpatch"
)

const maxOperationIDLength = 128

var ErrFileConflict = errors.New("file changed since preview")

// FileChange 表示一个文件变更操作
type FileChange struct {
	Type                  string `json:"type"`                     // 操作类型：write, remove, symlink, mkdir, truncate
	Path                  string `json:"path"`                     // 目标文件路径
	Target                string `json:"target,omitempty"`         // symlink 的目标路径
	ContentBase64         string `json:"content_base64,omitempty"` // write 的内容（base64 编码）
	Content               []byte `json:"-"`                        // 解码后的内容（内部使用）
	Perm                  uint32 `json:"perm,omitempty"`           // 文件权限（如 0644 = 420）
	RequireMarker         string `json:"require_marker,omitempty"` // 要求文件中包含的标记
	ExpectedHash          string `json:"expected_hash,omitempty"`  // SHA256 of the file read for this patch
	MaintenanceTransition bool   `json:"maintenance_transition,omitempty"`
	FollowSymlink         bool   `json:"follow_symlink,omitempty"`
}

// BackupRecord 记录一次文件备份
type BackupRecord struct {
	FilePath   string `json:"file_path"`             // 原始文件路径
	BackupPath string `json:"backup_path"`           // 备份文件路径
	Existed    bool   `json:"file_existed"`          // 原始文件是否存在
	Perm       uint32 `json:"perm"`                  // 原始文件权限
	IsSymlink  bool   `json:"is_symlink,omitempty"`  // 原始路径是否为符号链接
	LinkTarget string `json:"link_target,omitempty"` // 符号链接原始目标
	HasOwner   bool   `json:"has_owner,omitempty"`   // 是否记录了原始属主
	UID        int    `json:"uid,omitempty"`         // 原始文件 UID
	GID        int    `json:"gid,omitempty"`         // 原始文件 GID
}

// Transaction 表示一个文件事务
type Transaction struct {
	OperationID    string         // 操作 ID（用于备份目录命名）
	BackupDir      string         // 备份目录路径
	Backups        []BackupRecord // 备份记录
	PreserveBackup bool
	Policy         *PathPolicy // 路径安全策略
	WebUser        string      // 网站文件所属用户（chown 时使用）
	WebGroup       string      // 网站文件所属组（chown 时使用）
}

// NewTransaction 创建新的文件事务
//
// 参数：
//   - operationID: 操作 ID，用于创建备份子目录
//   - backupBase: 备份根目录（如 /opt/nxpanel/nginx/backups）
//   - policy: 路径安全策略
//   - webUser: 网站文件所属用户（chown 类型时使用）
//   - webGroup: 网站文件所属组（chown 类型时使用）
func NewTransaction(operationID, backupBase string, policy *PathPolicy, webUser, webGroup string) (*Transaction, error) {
	if err := validateOperationID(operationID); err != nil {
		return nil, err
	}
	if backupBase == "" {
		return nil, fmt.Errorf("backup base 不能为空")
	}

	cleanBase, err := filepath.Abs(backupBase)
	if err != nil {
		return nil, fmt.Errorf("解析 backup base 失败: %w", err)
	}
	backupDir := filepath.Join(cleanBase, operationID)
	rel, err := filepath.Rel(cleanBase, backupDir)
	if err != nil || rel != operationID || filepath.Dir(backupDir) != cleanBase {
		return nil, fmt.Errorf("备份目录必须直接位于 backup base 下")
	}

	return &Transaction{
		OperationID: operationID,
		BackupDir:   backupDir,
		Policy:      policy,
		WebUser:     webUser,
		WebGroup:    webGroup,
	}, nil
}

func validateOperationID(operationID string) error {
	if operationID == "" {
		return fmt.Errorf("operation_id 不能为空")
	}
	if len(operationID) > maxOperationIDLength {
		return fmt.Errorf("operation_id 长度不能超过 %d 字节", maxOperationIDLength)
	}
	for i := 0; i < len(operationID); i++ {
		c := operationID[i]
		if (c >= 'a' && c <= 'z') || (c >= 'A' && c <= 'Z') ||
			(c >= '0' && c <= '9') || c == '_' || c == '-' {
			continue
		}
		return fmt.Errorf("operation_id 只能包含 ASCII 字母、数字、下划线和连字符")
	}
	return nil
}

func backupFileName(path string) (string, error) {
	canonicalPath, err := filepath.Abs(path)
	if err != nil {
		return "", fmt.Errorf("解析备份源路径失败 %s: %w", path, err)
	}
	canonicalPath = filepath.Clean(canonicalPath)
	sum := sha256.Sum256([]byte(canonicalPath))

	base := filepath.Base(canonicalPath)
	debugName := make([]byte, 0, min(len(base), 80))
	for i := 0; i < len(base) && len(debugName) < 80; i++ {
		c := base[i]
		if (c >= 'a' && c <= 'z') || (c >= 'A' && c <= 'Z') ||
			(c >= '0' && c <= '9') || c == '.' || c == '_' || c == '-' {
			debugName = append(debugName, c)
		} else {
			debugName = append(debugName, '_')
		}
	}
	if len(debugName) == 0 {
		debugName = append(debugName, "file"...)
	}
	return fmt.Sprintf("%s--%x", debugName, sum), nil
}

// backup 备份单个文件
//
// 工作方式：
//   - 如果文件不存在，记录 Existed=false，不创建备份
//   - 如果文件存在，读取内容并使用原子写入保存到备份目录
func (tx *Transaction) backup(ctx context.Context, path string) error {
	name, err := backupFileName(path)
	if err != nil {
		return err
	}
	b := BackupRecord{
		FilePath:   path,
		BackupPath: filepath.Join(tx.BackupDir, name),
		Existed:    true,
	}

	info, err := os.Lstat(path)
	if os.IsNotExist(err) {
		b.Existed = false
		tx.Backups = append(tx.Backups, b)
		return nil
	}
	if err != nil {
		return fmt.Errorf("获取文件信息失败 %s: %w", path, err)
	}
	if info.Mode()&os.ModeSymlink != 0 {
		target, err := os.Readlink(path)
		if err != nil {
			return fmt.Errorf("读取符号链接失败 %s: %w", path, err)
		}
		b.IsSymlink = true
		b.LinkTarget = target
		b.BackupPath = ""
		tx.Backups = append(tx.Backups, b)
		slog.Info("符号链接已备份", "path", path, "target", target)
		return nil
	}
	b.Perm = uint32(info.Mode().Perm())
	if st, ok := info.Sys().(*syscall.Stat_t); ok {
		b.HasOwner = true
		b.UID = int(st.Uid)
		b.GID = int(st.Gid)
	}

	source, err := os.Open(path)
	if err != nil {
		return fmt.Errorf("读取文件失败 %s: %w", path, err)
	}
	defer source.Close()

	// 确保备份目录存在
	if err := os.MkdirAll(tx.BackupDir, 0700); err != nil {
		return fmt.Errorf("创建备份目录失败 %s: %w", tx.BackupDir, err)
	}

	// 使用原子写入保存备份
	if err := writeFileAtomicFromReader(ctx, b.BackupPath, source, 0600); err != nil {
		return fmt.Errorf("备份文件写入失败 %s: %w", b.BackupPath, err)
	}

	tx.Backups = append(tx.Backups, b)
	slog.Info("文件已备份", "path", path, "backup", b.BackupPath)
	return nil
}

// Apply 执行文件事务
//
// 流程：
//  1. 验证所有变更路径的安全性（path policy）
//  2. 备份所有将被修改的文件
//  3. 依次执行每个变更操作
//  4. 如果某步失败，立即回滚
//
// 此处只做文件操作。如果 handler 在 Apply 后发现 test/reload 失败，
// 可调用 Rollback 回滚。
func (tx *Transaction) Apply(ctx context.Context, changes []FileChange) error {
	changes = append([]FileChange(nil), changes...)
	aliases := map[string]string{}
	// 1. 验证所有路径安全性
	for _, ch := range changes {
		if ch.Path != "" {
			if _, err := tx.Policy.Validate(ch.Path); err != nil {
				return fmt.Errorf("路径安全检查失败 %s: %w", ch.Path, err)
			}
		}
		// symlink 操作还需要验证 target
		if ch.Type == "symlink" && ch.Target != "" {
			if err := tx.Policy.ValidateSymlinkTarget(ch.Path, ch.Target); err != nil {
				return fmt.Errorf("symlink 目标安全检查失败 %s -> %s: %w", ch.Path, ch.Target, err)
			}
		}
	}
	// Explicit patch/check operations follow an existing alias under the same
	// whitelist, rather than replacing an enabled-site symlink with a plain file.
	for i := range changes {
		ch := &changes[i]
		if !ch.FollowSymlink {
			continue
		}
		if (ch.Type != "write" && ch.Type != "check") || ch.ExpectedHash == "" {
			return fmt.Errorf("following a configuration alias requires a hash-checked write/check")
		}
		resolved, err := filepath.EvalSymlinks(ch.Path)
		if err != nil {
			return fmt.Errorf("%w: configuration alias is unavailable", ErrFileConflict)
		}
		if _, err := tx.Policy.Validate(resolved); err != nil {
			return err
		}
		aliases[ch.Path] = resolved
		ch.Path = resolved
	}

	// Check every precondition before backups or writes, including auxiliary files.
	for _, ch := range changes {
		if ch.ExpectedHash == "" {
			continue
		}
		hash, err := hex.DecodeString(ch.ExpectedHash)
		if err != nil || len(hash) != sha256.Size || (ch.Type != "write" && ch.Type != "check") {
			return fmt.Errorf("invalid expected_hash precondition")
		}
		info, err := os.Lstat(ch.Path)
		if err != nil || !info.Mode().IsRegular() {
			return fmt.Errorf("%w: expected regular file", ErrFileConflict)
		}
		source, err := os.Open(ch.Path)
		if err != nil {
			return fmt.Errorf("read precondition: %w", err)
		}
		actual := sha256.New()
		_, err = copyWithContext(ctx, actual, source)
		_ = source.Close()
		if err != nil {
			return fmt.Errorf("read precondition: %w", err)
		}
		if !bytes.Equal(actual.Sum(nil), hash) {
			return ErrFileConflict
		}
	}

	// 2. 备份所有将被修改的文件
	for path, want := range aliases {
		actual, err := filepath.EvalSymlinks(path)
		if err != nil || actual != want {
			return fmt.Errorf("%w: configuration alias changed", ErrFileConflict)
		}
	}
	for _, ch := range changes {
		if ch.Type == "check" {
			if ch.ExpectedHash == "" {
				return fmt.Errorf("check requires expected_hash")
			}
			continue
		}
		if ch.Type == "mkdir" || ch.Type == "chown" || ch.Type == "check" {
			continue
		}
		var old []byte
		info, statErr := os.Stat(ch.Path)
		if statErr == nil && !info.Mode().IsRegular() {
			continue
		}
		f, err := os.Open(ch.Path)
		if err == nil {
			old, err = io.ReadAll(io.LimitReader(f, nginxpatch.MaxConfigBytes+1))
			_ = f.Close()
		}
		if err != nil && !os.IsNotExist(err) {
			return fmt.Errorf("maintenance preflight: %w", err)
		}
		if nginxpatch.HasMaintenance(string(old)) || nginxpatch.HasMaintenance(string(ch.Content)) {
			if ch.Type != "write" || ch.ExpectedHash == "" {
				return fmt.Errorf("configuration is locked during maintenance; restore access first")
			}
			if err := nginxpatch.ValidateMaintenanceWrite(string(old), string(ch.Content), ch.MaintenanceTransition); err != nil {
				return err
			}
		}
	}

	// 跳过 mkdir（幂等操作）和 chown（不修改文件内容）
	for _, ch := range changes {
		if ch.Type == "mkdir" || ch.Type == "chown" || ch.Type == "check" {
			continue
		}
		if err := tx.backup(ctx, ch.Path); err != nil {
			return fmt.Errorf("备份失败: %w", err)
		}
	}
	if tx.PreserveBackup {
		manifest, err := json.MarshalIndent(tx.Backups, "", "  ")
		if err != nil {
			return err
		}
		if err := os.MkdirAll(tx.BackupDir, 0700); err != nil {
			return err
		}
		if err := writeFileAtomic(filepath.Join(tx.BackupDir, "manifest.json"), manifest, 0600); err != nil {
			return fmt.Errorf("写入迁移回滚清单: %w", err)
		}
	}

	// 3. 依次执行变更
	for _, ch := range changes {
		if err := tx.applyOne(ch); err != nil {
			// 执行失败，立即回滚
			slog.Error("文件变更执行失败，开始回滚", "change_type", ch.Type, "path", ch.Path, "error", err)
			_ = tx.Rollback(ctx)
			return fmt.Errorf("变更执行失败 %s %s: %w", ch.Type, ch.Path, err)
		}
		slog.Info("文件变更已执行", "type", ch.Type, "path", ch.Path)
	}

	return nil
}

// applyOne 执行单个文件变更操作
func (tx *Transaction) applyOne(ch FileChange) error {
	switch ch.Type {
	case "check":
		return nil
	case "write":
		// 确保父目录存在
		dir := filepath.Dir(ch.Path)
		if err := os.MkdirAll(dir, 0755); err != nil {
			return fmt.Errorf("创建父目录失败 %s: %w", dir, err)
		}
		perm := os.FileMode(0644)
		var hasOwner bool
		var uid, gid int
		if info, err := os.Lstat(ch.Path); err == nil && info.Mode().IsRegular() {
			if ch.Perm == 0 {
				perm = info.Mode().Perm()
			}
			if st, ok := info.Sys().(*syscall.Stat_t); ok {
				hasOwner = true
				uid = int(st.Uid)
				gid = int(st.Gid)
			}
		}
		if ch.Perm > 0 {
			perm = os.FileMode(ch.Perm)
		}
		if err := writeFileAtomic(ch.Path, ch.Content, perm); err != nil {
			return err
		}
		if hasOwner {
			_ = os.Chown(ch.Path, uid, gid)
		}
		return nil

	case "remove":
		err := os.Remove(ch.Path)
		if err != nil && !os.IsNotExist(err) {
			return err
		}
		return nil

	case "symlink":
		// 先删除已有的文件/链接
		_ = os.Remove(ch.Path)
		return os.Symlink(ch.Target, ch.Path)

	case "mkdir":
		perm := os.FileMode(0755)
		if ch.Perm > 0 {
			perm = os.FileMode(ch.Perm)
		}
		return os.MkdirAll(ch.Path, perm)

	case "truncate":
		return os.Truncate(ch.Path, 0)

	case "chown":
		if tx.WebUser == "" {
			slog.Warn("chown 跳过: web_user 未配置")
			return nil
		}
		uid, err := resolveUser(tx.WebUser)
		if err != nil {
			return fmt.Errorf("解析 web_user %s 失败: %w", tx.WebUser, err)
		}
		gid, err := resolveGroup(tx.WebGroup)
		if err != nil {
			return fmt.Errorf("解析 web_group %s 失败: %w", tx.WebGroup, err)
		}
		return os.Chown(ch.Path, uid, gid)

	default:
		return fmt.Errorf("不支持的变更类型: %s", ch.Type)
	}
}

// Rollback 回滚事务：从备份恢复所有文件
//
// 回滚顺序与备份顺序相反（先恢复最后修改的文件）
func (tx *Transaction) Rollback(ctx context.Context) error {
	ctx = context.WithoutCancel(ctx)
	slog.Info("开始回滚事务", "operation_id", tx.OperationID)
	var rollbackErr error

	for i := len(tx.Backups) - 1; i >= 0; i-- {
		b := tx.Backups[i]
		if !b.Existed {
			// 原始文件不存在，删除新创建的文件
			if err := os.Remove(b.FilePath); err != nil && !os.IsNotExist(err) {
				rollbackErr = errors.Join(rollbackErr, fmt.Errorf("无法移除新文件 %s: %w", b.FilePath, err))
			}
			continue
		}
		if b.IsSymlink {
			if err := os.Remove(b.FilePath); err != nil && !os.IsNotExist(err) {
				rollbackErr = errors.Join(rollbackErr, fmt.Errorf("回滚移除目标失败 %s: %w", b.FilePath, err))
				continue
			}
			if err := os.Symlink(b.LinkTarget, b.FilePath); err != nil {
				rollbackErr = errors.Join(rollbackErr, fmt.Errorf("恢复符号链接失败 %s -> %s: %w", b.FilePath, b.LinkTarget, err))
				continue
			}
			slog.Info("符号链接已恢复", "path", b.FilePath, "target", b.LinkTarget)
			continue
		}

		// 从备份恢复
		source, err := os.Open(b.BackupPath)
		if err != nil {
			slog.Error("读取备份文件失败", "backup_path", b.BackupPath, "error", err)
			rollbackErr = errors.Join(rollbackErr, fmt.Errorf("读取备份失败 %s: %w", b.BackupPath, err))
			continue
		}
		perm := b.Perm
		if perm == 0 {
			perm = 0644
		}
		err = writeFileAtomicFromReader(ctx, b.FilePath, source, os.FileMode(perm))
		_ = source.Close()
		if err != nil {
			slog.Error("恢复文件失败", "path", b.FilePath, "error", err)
			rollbackErr = errors.Join(rollbackErr, fmt.Errorf("恢复文件失败 %s: %w", b.FilePath, err))
			continue
		}
		if b.HasOwner {
			_ = os.Chown(b.FilePath, b.UID, b.GID)
		}
		slog.Info("文件已恢复", "path", b.FilePath, "from", b.BackupPath)
	}

	if rollbackErr == nil {
		slog.Info("事务回滚完成", "operation_id", tx.OperationID)
	}
	return rollbackErr
}
