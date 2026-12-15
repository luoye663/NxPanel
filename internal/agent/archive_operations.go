package agent

import (
	"archive/tar"
	"archive/zip"
	"compress/gzip"
	"context"
	"fmt"
	"io"
	"os"
	"path/filepath"
)

func preflightArchiveSources(ctx context.Context, paths []string, limits archiveLimits) error {
	b := newArchiveBudget(limits)
	return walkArchiveSources(ctx, paths, func(_ string, info os.FileInfo, name string) error {
		size := info.Size()
		if info.IsDir() {
			size = 0
		}
		if err := b.checkEntry(name, size); err != nil {
			return err
		}
		if info.Mode().IsRegular() {
			return b.addInput(info.Size())
		}
		return nil
	})
}

func walkArchiveSources(ctx context.Context, paths []string, fn func(string, os.FileInfo, string) error) error {
	for _, root := range paths {
		err := filepath.Walk(root, func(path string, info os.FileInfo, walkErr error) error {
			if walkErr != nil {
				return walkErr
			}
			if err := ctx.Err(); err != nil {
				return err
			}
			if err := rejectSymlinkForArchive(path, info); err != nil {
				return err
			}
			if !info.IsDir() && !info.Mode().IsRegular() {
				return fmt.Errorf("不支持归档特殊文件: %s", path)
			}
			name, err := filepath.Rel(filepath.Dir(root), path)
			if err != nil {
				return err
			}
			return fn(path, info, filepath.ToSlash(name))
		})
		if err != nil {
			return fmt.Errorf("打包 %s 失败: %w", root, err)
		}
	}
	return nil
}

func writeZipSources(ctx context.Context, zw *zip.Writer, paths []string, b *archiveBudget) error {
	return writeArchiveSources(ctx, paths, b, func(info os.FileInfo, name string) (io.Writer, error) {
		header, err := zip.FileInfoHeader(info)
		if err != nil {
			return nil, err
		}
		header.Name = name
		return zw.CreateHeader(header)
	})
}

func writeTarSources(ctx context.Context, tw *tar.Writer, paths []string, b *archiveBudget) error {
	return writeArchiveSources(ctx, paths, b, func(info os.FileInfo, name string) (io.Writer, error) {
		header, err := tar.FileInfoHeader(info, "")
		if err != nil {
			return nil, err
		}
		header.Name = name
		return tw, tw.WriteHeader(header)
	})
}

func writeArchiveSources(ctx context.Context, paths []string, b *archiveBudget, header func(os.FileInfo, string) (io.Writer, error)) error {
	return walkArchiveSources(ctx, paths, func(path string, info os.FileInfo, name string) error {
		size := info.Size()
		if info.IsDir() {
			size = 0
		}
		if err := b.checkEntry(name, size); err != nil {
			return err
		}
		if info.IsDir() {
			name += "/"
		}
		dst, err := header(info, name)
		if err != nil || info.IsDir() {
			return err
		}
		file, err := os.Open(path)
		if err != nil {
			return err
		}
		_, err = copyArchiveInput(ctx, dst, file, b, size)
		return joinCopyCloseErrors(err, file.Close())
	})
}

func compressToZipWithLimits(parent context.Context, paths []string, outputPath string, limits archiveLimits) error {
	return compressArchive(parent, paths, outputPath, limits, func(ctx context.Context, out io.Writer, paths []string, b *archiveBudget) error {
		zw := zip.NewWriter(out)
		err := writeZipSources(ctx, zw, paths, b)
		return joinCopyCloseErrors(err, zw.Close())
	})
}

func compressToTarGzWithLimits(parent context.Context, paths []string, outputPath string, limits archiveLimits) error {
	return compressArchive(parent, paths, outputPath, limits, func(ctx context.Context, out io.Writer, paths []string, b *archiveBudget) error {
		gw := gzip.NewWriter(out)
		tw := tar.NewWriter(gw)
		err := writeTarSources(ctx, tw, paths, b)
		// 先写完 tar 尾部，再刷新 gzip；关闭失败不能发布临时文件。
		return joinCopyCloseErrors(err, tw.Close(), gw.Close())
	})
}

func compressArchive(parent context.Context, paths []string, outputPath string, limits archiveLimits, write func(context.Context, io.Writer, []string, *archiveBudget) error) error {
	for _, source := range paths {
		if pathsOverlap(source, outputPath) {
			return fmt.Errorf("输出路径不能与压缩源重叠")
		}
	}
	ctx, cancel := context.WithTimeout(parent, limits.timeout)
	defer cancel()
	tmp, err := os.CreateTemp(filepath.Dir(outputPath), ".nxpanel-archive-*.tmp")
	if err != nil {
		return err
	}
	tmpPath := tmp.Name()
	ok := false
	defer func() {
		if !ok {
			_ = os.Remove(tmpPath)
		}
	}()
	b := newArchiveBudget(limits)
	err = write(ctx, &budgetWriter{dst: tmp, budget: b}, paths, b)
	if err := joinCopyCloseErrors(err, tmp.Close()); err != nil {
		return err
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	if err := os.Rename(tmpPath, outputPath); err != nil {
		return err
	}
	ok = true
	return nil
}

// 预检与实际解压分别打开文件、逐条验证路径和类型，并独立计量，避免仅依赖预检时的元数据。
type extractionPass struct {
	preflight bool
	created   []string
}

func extractArchive(archivePath, destDir string, limits archiveLimits, walk func(*extractionPass, *archiveBudget) error) error {
	if pathsOverlap(archivePath, destDir) {
		return fmt.Errorf("压缩包路径与解压目录不能重叠")
	}
	if _, err := checkArchiveFileSize(archivePath, limits); err != nil {
		return err
	}
	if err := walk(&extractionPass{preflight: true}, newArchiveBudget(limits)); err != nil {
		return err
	}
	if _, err := checkArchiveFileSize(archivePath, limits); err != nil {
		return err
	}
	pass := &extractionPass{}
	success := false
	defer func() {
		if !success {
			cleanupExtractedPaths(pass.created, destDir)
		}
	}()
	err := walk(pass, newArchiveBudget(limits))
	success = err == nil
	return err
}

func (p *extractionPass) mkdir(target string) error {
	if p.preflight {
		return nil
	}
	_, statErr := os.Stat(target)
	if err := os.MkdirAll(target, 0755); err != nil {
		return err
	}
	if os.IsNotExist(statErr) {
		p.created = append(p.created, target)
	}
	return nil
}

func (p *extractionPass) file(ctx context.Context, target string, mode os.FileMode, src io.Reader, b *archiveBudget, size int64) error {
	if p.preflight {
		// tar 预检也要实际读取数据，限制解压字节与压缩比。
		_, err := copyArchiveOutput(ctx, io.Discard, src, b, size)
		return err
	}
	_, statErr := os.Stat(target)
	if err := extractEntryAtomically(ctx, target, mode, src, b, size); err != nil {
		return err
	}
	if os.IsNotExist(statErr) {
		p.created = append(p.created, target)
	}
	return nil
}

func extractZipWithLimits(ctx context.Context, policy *PathPolicy, archivePath, destDir string, limits archiveLimits) error {
	return extractArchive(archivePath, destDir, limits, func(pass *extractionPass, b *archiveBudget) error {
		destReal, err := resolveArchiveDestRoot(destDir)
		if err != nil {
			return fmt.Errorf("解析解压目录失败: %w", err)
		}
		r, err := zip.OpenReader(archivePath)
		if err != nil {
			return fmt.Errorf("打开压缩包失败: %w", err)
		}
		defer r.Close()

		for _, entry := range r.File {
			if err := ctx.Err(); err != nil {
				return err
			}
			info := entry.FileInfo()
			if info.Mode()&os.ModeSymlink != 0 {
				return fmt.Errorf("不允许解压符号链接条目: %s", entry.Name)
			}
			if !info.IsDir() && !info.Mode().IsRegular() {
				return fmt.Errorf("不允许解压特殊条目: %s", entry.Name)
			}
			size := int64(entry.UncompressedSize64)
			if uint64(size) != entry.UncompressedSize64 {
				return budgetError("entry is too large: %s", entry.Name)
			}
			if err := b.checkEntry(entry.Name, size); err != nil {
				return err
			}
			if !info.IsDir() {
				if err := b.checkRatio(size, int64(entry.CompressedSize64), entry.Name); err != nil {
					return err
				}
			}
			target, err := safeExtractTargetWithDestReal(policy, destDir, destReal, entry.Name)
			if err != nil {
				return err
			}
			if info.IsDir() {
				if err := pass.mkdir(target); err != nil {
					return err
				}
				continue
			}
			// ZIP 预检先核算声明大小，正式复制时用独立预算检查实际输出。
			if pass.preflight {
				if err := b.addExtracted(size); err != nil {
					return err
				}
				continue
			}
			reader, err := entry.Open()
			if err != nil {
				return err
			}
			copyErr := pass.file(ctx, target, entry.Mode(), reader, b, size)
			if err := joinCopyCloseErrors(copyErr, reader.Close()); err != nil {
				return err
			}
		}
		return nil
	})
}

type countingReader struct {
	r io.Reader
	n int64
}

func (r *countingReader) Read(p []byte) (int, error) {
	n, err := r.r.Read(p)
	r.n += int64(n)
	return n, err
}

func extractTarWithLimits(ctx context.Context, policy *PathPolicy, archivePath, destDir string, gzipped bool, limits archiveLimits) error {
	return extractArchive(archivePath, destDir, limits, func(pass *extractionPass, b *archiveBudget) error {
		destReal, err := resolveArchiveDestRoot(destDir)
		if err != nil {
			return fmt.Errorf("解析解压目录失败: %w", err)
		}
		file, err := os.Open(archivePath)
		if err != nil {
			return fmt.Errorf("打开压缩包失败: %w", err)
		}
		defer file.Close()
		compressed := &countingReader{r: file}
		var reader io.Reader = compressed
		var gr *gzip.Reader
		if gzipped {
			gr, err = gzip.NewReader(compressed)
			if err != nil {
				if pass.preflight {
					return fmt.Errorf("创建 gzip 读取器失败: %w", err)
				}
				return err
			}
			defer gr.Close()
			reader = gr
		}

		tr := tar.NewReader(reader)
		for {
			if err := ctx.Err(); err != nil {
				return err
			}
			header, err := tr.Next()
			if err == io.EOF {
				return nil
			}
			if err != nil {
				return fmt.Errorf("读取 tar 条目失败: %w", err)
			}
			if err := b.checkEntry(header.Name, header.Size); err != nil {
				return err
			}
			target, err := safeExtractTargetWithDestReal(policy, destDir, destReal, header.Name)
			if err != nil {
				return err
			}
			switch header.Typeflag {
			case tar.TypeDir:
				if err := pass.mkdir(target); err != nil {
					return err
				}
			case tar.TypeReg, tar.TypeRegA:
				if err := pass.file(ctx, target, os.FileMode(header.Mode), tr, b, header.Size); err != nil {
					return err
				}
				if gzipped {
					if err := b.checkRatio(b.extracted, compressed.n, header.Name); err != nil {
						return err
					}
				}
			case tar.TypeSymlink, tar.TypeLink:
				return fmt.Errorf("不允许解压链接条目: %s", header.Name)
			default:
				return fmt.Errorf("不允许解压特殊条目: %s", header.Name)
			}
		}
	})
}

func extractEntryAtomically(ctx context.Context, target string, mode os.FileMode, src io.Reader, b *archiveBudget, size int64) error {
	if err := os.MkdirAll(filepath.Dir(target), 0755); err != nil {
		return err
	}
	tmp, err := os.CreateTemp(filepath.Dir(target), ".nxpanel-extract-*.tmp")
	if err != nil {
		return err
	}
	tmpPath := tmp.Name()
	defer os.Remove(tmpPath)
	if err := tmp.Chmod(mode.Perm()); err != nil {
		_ = tmp.Close()
		return err
	}
	_, copyErr := copyArchiveOutput(ctx, tmp, src, b, size)
	closeErr := tmp.Close()
	if copyErr != nil {
		return copyErr
	}
	if closeErr != nil {
		return closeErr
	}
	return os.Rename(tmpPath, target)
}
