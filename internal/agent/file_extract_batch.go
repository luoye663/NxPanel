package agent

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"golang.org/x/sys/unix"
)

var errArchiveFormat = errors.New("不支持的压缩格式，仅支持 zip / tar / tar.gz / tgz")

func (s *Server) extractFile(ctx context.Context, policy *PathPolicy, archivePath, destDir string, limits archiveLimits) error {
	var err error
	switch strings.ToLower(filepath.Ext(archivePath)) {
	case ".zip":
		err = extractZipWithLimits(ctx, policy, archivePath, destDir, limits)
	case ".tar":
		err = extractTarWithLimits(ctx, policy, archivePath, destDir, false, limits)
	case ".gz", ".tgz":
		err = extractTarWithLimits(ctx, policy, archivePath, destDir, true, limits)
	default:
		return errArchiveFormat
	}
	if err != nil {
		return err
	}
	s.cfgMu.RLock()
	web := s.cfg != nil && isWebRoot(destDir, s.cfg.Nginx.AllowedRootPrefixes)
	s.cfgMu.RUnlock()
	if web {
		// 避免跟随已有目录中的链接修改外部文件的属主。
		_ = filepath.WalkDir(destDir, func(fp string, entry os.DirEntry, err error) error {
			if err != nil {
				return err
			}
			if ctx.Err() != nil {
				return ctx.Err()
			}
			if entry.Type()&os.ModeSymlink == 0 {
				s.applyWebOwner(fp)
			}
			return nil
		})
	}
	return ctx.Err()
}

func archiveBaseName(path string) (string, error) {
	name := filepath.Base(path)
	for _, suffix := range []string{".tar.gz", ".tgz", ".tar", ".zip"} {
		if strings.HasSuffix(strings.ToLower(name), suffix) {
			stem := name[:len(name)-len(suffix)]
			if stem == "" || stem == "." || stem == ".." {
				return "", errors.New("无法从压缩包名称生成目录名")
			}
			return stem, nil
		}
	}
	return "", errArchiveFormat
}

func (s *Server) extractUnique(ctx context.Context, policy *PathPolicy, src, parent string, limits archiveLimits) (string, error) {
	archive, err := policy.Validate(src)
	if err != nil {
		return "", err
	}
	base, err := archiveBaseName(archive)
	if err != nil {
		return "", err
	}
	if info, err := os.Lstat(archive); err != nil {
		return "", err
	} else if !info.Mode().IsRegular() {
		return "", errors.New("只允许解压普通文件")
	}
	if err := os.MkdirAll(parent, 0755); err != nil {
		return "", err
	}
	real, err := filepath.EvalSymlinks(parent)
	if err != nil {
		return "", err
	}
	// 先在同一文件系统中的独立目录完成预检和解压。发布时原子占用名称，
	// 同批重名、已有文件或其他请求抢先创建目录时都不会覆盖其内容。
	tmp, err := os.MkdirTemp(parent, ".nxpanel-extract-*")
	if err != nil {
		return "", err
	}
	published := false
	defer func() {
		if !published {
			_ = os.RemoveAll(tmp)
		}
	}()
	if _, err := policy.ValidateWithin(tmp, real); err != nil {
		return "", err
	}
	if err := s.extractFile(ctx, policy, archive, tmp, limits); err != nil {
		return "", err
	}
	if err := os.Chmod(tmp, 0755); err != nil {
		return "", err
	}
	for i := 1; i <= 10000; i++ {
		if err := ctx.Err(); err != nil {
			return "", err
		}
		name := base
		if i > 1 {
			name = fmt.Sprintf("%s (%d)", base, i)
		}
		dest := filepath.Join(parent, name)
		if _, err := os.Lstat(dest); err == nil {
			continue
		} else if !os.IsNotExist(err) {
			return "", err
		}
		if _, err := policy.ValidateWithin(dest, real); err != nil {
			return "", err
		}
		err = unix.Renameat2(unix.AT_FDCWD, tmp, unix.AT_FDCWD, dest, unix.RENAME_NOREPLACE)
		if errors.Is(err, unix.EEXIST) {
			continue
		}
		if err != nil {
			return "", err
		}
		published = true
		return dest, nil
	}
	return "", errors.New("同名目录过多，请更换目标目录")
}
