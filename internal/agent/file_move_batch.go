package agent

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"golang.org/x/sys/unix"
)

var (
	errMoveConflict = errors.New("目标已存在")
	errPartialMove  = errors.New("目录仅部分移动")
)

type batchMover struct {
	policy    *PathPolicy
	overwrite bool
	remaining int
	moved     int
}

func (m *batchMover) move(ctx context.Context, from, to *os.File, name, target string) (string, error) {
	// 父目录名已经解析为真实路径，末级链接会在 moveEntry 中拒绝。
	src, dst := filepath.Join(from.Name(), name), filepath.Join(to.Name(), name)
	if src == dst || pathWithin(src, dst) || pathWithin(dst, src) {
		return "", errors.New("不能移动到原位置、子目录或覆盖源目录的上级目录")
	}
	before := m.moved
	err := m.moveEntry(ctx, from, to, name, 0)
	if err != nil {
		if errors.Is(err, unix.EXDEV) {
			err = errors.New("无法跨文件系统移动，请复制并核实后再删除源文件")
		}
		if m.moved != before {
			return target, fmt.Errorf("%w，已移动 %d 项: %w", errPartialMove, m.moved-before, err)
		}
		return "", err
	}
	return target, nil
}

// 固定父目录描述符，合并时只在这两个目录下按单个名称操作，不跟随子目录链接。
func openMoveParent(policy *PathPolicy, path string) (*os.File, error) {
	clean, err := policy.Validate(path)
	if err != nil {
		return nil, err
	}
	real, err := filepath.EvalSymlinks(clean)
	if err != nil {
		return nil, err
	}
	if _, err := policy.Validate(real); err != nil {
		return nil, err
	}
	dir, err := os.Open("/")
	if err != nil {
		return nil, err
	}
	for _, part := range strings.Split(strings.TrimPrefix(real, "/"), "/") {
		child, err := openMoveChild(dir, part)
		dir.Close()
		if err != nil {
			return nil, err
		}
		dir = child
	}
	return dir, nil
}

func openMoveChild(parent *os.File, name string) (*os.File, error) {
	fd, err := unix.Openat(int(parent.Fd()), name, unix.O_DIRECTORY|unix.O_NOFOLLOW|unix.O_RDONLY|unix.O_CLOEXEC, 0)
	if err != nil {
		return nil, err
	}
	return os.NewFile(uintptr(fd), filepath.Join(parent.Name(), name)), nil
}

func (m *batchMover) moveEntry(ctx context.Context, from, to *os.File, name string, depth int) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	if depth > 64 {
		return errors.New("目录合并超过 64 层")
	}
	for _, parent := range []*os.File{from, to} {
		if _, err := m.policy.ValidateWithin(filepath.Join(parent.Name(), name), parent.Name()); err != nil {
			return err
		}
	}
	srcFD, dstFD := int(from.Fd()), int(to.Fd())
	var src, dst unix.Stat_t
	if err := unix.Fstatat(srcFD, name, &src, unix.AT_SYMLINK_NOFOLLOW); err != nil {
		return err
	}
	kind := src.Mode & unix.S_IFMT
	if kind != unix.S_IFREG && kind != unix.S_IFDIR {
		return errors.New("不允许批量移动符号链接或特殊文件")
	}
	// 无冲突目录只需要一次 rename。禁止先检查不存在再用普通 rename，以免并发创建的文件被覆盖。
	err := unix.Renameat2(srcFD, name, dstFD, name, unix.RENAME_NOREPLACE)
	if err == nil {
		m.moved++
		return nil
	}
	if !errors.Is(err, unix.EEXIST) {
		return err
	}
	if err := unix.Fstatat(dstFD, name, &dst, unix.AT_SYMLINK_NOFOLLOW); err != nil {
		return err
	}
	if src.Dev == dst.Dev && src.Ino == dst.Ino {
		return errors.New("源与目标指向同一文件或目录")
	}
	if kind != dst.Mode&unix.S_IFMT {
		return errors.New("目标与源类型不同，无法覆盖")
	}
	if !m.overwrite {
		return errMoveConflict
	}
	if kind == unix.S_IFREG {
		if err := unix.Renameat(srcFD, name, dstFD, name); err != nil {
			return err
		}
		m.moved++
		return nil
	}
	left, err := openMoveChild(from, name)
	if err != nil {
		return err
	}
	defer left.Close()
	right, err := openMoveChild(to, name)
	if err != nil {
		return err
	}
	defer right.Close()
	// 先有界地取得名称再移动，避免边读边修改同一目录导致漏项。所有冲突目录共享条目预算。
	names, err := left.Readdirnames(m.remaining + 1)
	if err != nil && err != io.EOF {
		return err
	}
	if len(names) > m.remaining {
		m.remaining = 0
		return errors.New("目录合并条目数超过限制")
	}
	m.remaining -= len(names)
	slices.Sort(names)
	for _, child := range names {
		if err := m.moveEntry(ctx, left, right, child, depth+1); err != nil {
			return fmt.Errorf("%s: %w", child, err)
		}
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	// 仅在源目录已空时删除，保留合并期间新出现或未处理的内容。
	if err := unix.Unlinkat(srcFD, name, unix.AT_REMOVEDIR); err != nil {
		return err
	}
	m.moved++
	return nil
}
