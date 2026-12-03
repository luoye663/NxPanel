package agent

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"context"
	"debug/elf"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"time"

	"golang.org/x/sys/unix"

	"github.com/luoye663/nxpanel/internal/nginxmodule"
)

const (
	moduleWorkspaceMax = 512 << 20
	moduleFilesMax     = 24000
	moduleOutputName   = "module.so"
)

func moduleConfigureHash(version CmdResult) string {
	for _, line := range strings.Split(version.Stdout+"\n"+version.Stderr, "\n") {
		if arguments, ok := strings.CutPrefix(line, "configure arguments:"); ok {
			return sha256Text([]byte(strings.TrimSpace(arguments)))
		}
	}
	return ""
}

func checkModuleBuild(ctx context.Context, recipe nginxmodule.Recipe) (*syscall.Credential, error) {
	credential, err := moduleBuildCredential()
	if err != nil {
		return nil, err
	}
	tools := append([]string{}, recipe.Tools...)
	if len(recipe.PkgConfig) != 0 {
		tools = append(tools, "pkg-config")
	}
	var missing []string
	for _, tool := range tools {
		found := false
		for _, dir := range moduleToolDirs {
			path := filepath.Join(dir, tool)
			if _, err := trustedModuleBinary(path); err != nil {
				continue
			}
			if info, err := os.Stat(path); err == nil && runtimeOwned(info) && info.Mode().IsRegular() && info.Mode().Perm()&0111 != 0 {
				found = true
				break
			}
		}
		if !found {
			missing = append(missing, tool)
		}
	}
	if len(missing) != 0 {
		return nil, fmt.Errorf("缺少构建工具：%s；请按模块仓库说明从可信系统源补齐", strings.Join(missing, ", "))
	}
	ctx, cancel := context.WithTimeout(ctx, 3*time.Second)
	defer cancel()
	check := sandboxCommand(ctx, "check", "/", credential)
	check.Args = append(check.Args, recipe.PkgConfig...)
	output := newCommandOutputState(16<<10, 1024, cancel)
	check.Stdout, check.Stderr = commandOutputWriter{state: output}, commandOutputWriter{state: output, stderr: true}
	if err := check.Run(); err != nil {
		result, _ := output.result()
		return nil, fmt.Errorf("构建隔离或依赖检查未通过：%s", moduleDiagnostic(result, err))
	}
	return credential, nil
}

func unpackModuleSource(ctx context.Context, root *os.Root, source []byte) error {
	packed := bytes.NewReader(source)
	zip, err := gzip.NewReader(packed)
	if err != nil {
		return err
	}
	defer zip.Close()
	zip.Multistream(false)
	const maxExtracted = 256 << 20
	uncompressed := &io.LimitedReader{R: zip, N: maxExtracted + 1}
	archive := tar.NewReader(uncompressed)
	seen := make(map[string]bool)
	for {
		if err := ctx.Err(); err != nil {
			return err
		}
		header, err := archive.Next()
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			return err
		}
		name := strings.TrimSuffix(header.Name, "/")
		if !filepath.IsLocal(name) || filepath.Clean(name) != name || name == "." || name == moduleOutputName || len(name) > 512 ||
			strings.ContainsAny(name, "\\\x00\r\n") || strings.Count(name, "/") > 24 || seen[name] || len(seen) >= moduleFilesMax {
			return fmt.Errorf("模块源码归档路径无效、重复或超限")
		}
		seen[name] = true
		switch header.Typeflag {
		case tar.TypeDir:
			err = root.MkdirAll(name, 0755)
		case tar.TypeReg:
			if header.Size < 0 || header.Size > 64<<20 || header.Linkname != "" {
				return fmt.Errorf("模块源码归档文件属性无效")
			}
			if err := root.MkdirAll(filepath.Dir(name), 0755); err != nil {
				return err
			}
			file, err := root.OpenFile(name, os.O_WRONLY|os.O_CREATE|os.O_EXCL|unix.O_NOFOLLOW, 0644|os.FileMode(header.Mode&0111))
			if err != nil {
				return err
			}
			_, writeErr := copyWithContext(ctx, file, archive)
			if err := errors.Join(writeErr, file.Close()); err != nil {
				return err
			}
		default:
			return fmt.Errorf("模块源码归档只允许普通文件和目录")
		}
		if err != nil {
			return err
		}
	}
	if _, err := copyWithContext(ctx, io.Discard, uncompressed); err != nil || uncompressed.N == 0 || packed.Len() != 0 {
		return fmt.Errorf("模块源码归档超限或 gzip 校验失败")
	}
	if info, err := root.Stat("build.sh"); err != nil || !info.Mode().IsRegular() {
		return fmt.Errorf("模块源码归档缺少 build.sh")
	}
	return nil
}

func measureModuleWorkspace(ctx context.Context, root *os.Root) error {
	var files int
	var total int64
	var scan func(string, int) error
	scan = func(path string, depth int) error {
		if err := ctx.Err(); err != nil {
			return err
		}
		if depth > 40 {
			return fmt.Errorf("模块构建目录层级超限")
		}
		file, err := root.OpenFile(path, os.O_RDONLY|unix.O_NOFOLLOW|unix.O_DIRECTORY, 0)
		if errors.Is(err, os.ErrNotExist) || errors.Is(err, unix.ENOTDIR) || errors.Is(err, unix.ELOOP) {
			return nil
		}
		if err != nil {
			return err
		}
		defer file.Close()
		// 逐批读取，避免构建脚本造出大量目录项时，Agent 为排序或扫描一次分配全部内存。
		for {
			entries, readErr := file.ReadDir(128)
			for _, entry := range entries {
				files++
				if files > moduleFilesMax {
					return fmt.Errorf("模块构建目录文件数超限")
				}
				name := filepath.Join(path, entry.Name())
				info, err := root.Lstat(name)
				if errors.Is(err, os.ErrNotExist) {
					continue
				}
				if err != nil {
					return err
				}
				total += max(info.Size(), 4096)
				if total > moduleWorkspaceMax {
					return fmt.Errorf("模块构建目录容量超限")
				}
				if info.IsDir() {
					if err := scan(name, depth+1); err != nil {
						return err
					}
				}
			}
			if errors.Is(readErr, io.EOF) {
				return nil
			}
			if readErr != nil {
				return readErr
			}
			if err := ctx.Err(); err != nil {
				return err
			}
		}
	}
	return scan(".", 0)
}

func (s *Server) buildModule(ctx context.Context, offer moduleOffer) ([]byte, error) {
	manifest := offer.manifest
	source, err := s.moduleSource.fetch(ctx, manifest.Source.Name(manifest.ID), manifest.Source.Size, manifest.Release)
	if err != nil {
		return nil, err
	}
	if !manifest.Source.Matches(source) {
		return nil, fmt.Errorf("模块源码 SHA-256 或大小不匹配")
	}
	workspace, err := os.MkdirTemp("/tmp", "nxpanel-module-build-")
	if err != nil {
		return nil, err
	}
	defer os.RemoveAll(workspace)
	if err := os.Chmod(workspace, 0711); err != nil {
		return nil, err
	}
	directory := filepath.Join(workspace, "work")
	if err := os.Mkdir(directory, 0700); err != nil {
		return nil, err
	}
	root, err := os.OpenRoot(directory)
	if err != nil {
		return nil, err
	}
	defer root.Close()
	if err := unpackModuleSource(ctx, root, source); err != nil {
		return nil, err
	}
	if err := filepath.WalkDir(directory, func(path string, entry fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		return os.Lchown(path, int(offer.credential.Uid), int(offer.credential.Gid))
	}); err != nil {
		return nil, err
	}
	ctx, cancel := context.WithTimeout(ctx, nginxmodule.BuildTimeout)
	defer cancel()
	cmd := sandboxCommand(ctx, "build", directory, offer.credential)
	cmd.Env = append(cmd.Env, "NXMODULE_RUNTIME="+offer.recipe.Runtime, "NXMODULE_RUNTIME_VERSION="+offer.recipe.RuntimeVersion,
		"NXMODULE_CONFIGURE_SHA256="+offer.recipe.ConfigureSHA256)
	output := newCommandOutputState(2<<20, 4096, cancel)
	cmd.Stdout, cmd.Stderr = commandOutputWriter{state: output}, commandOutputWriter{state: output, stderr: true}
	if err := cmd.Start(); err != nil {
		return nil, err
	}
	finished := make(chan struct{})
	monitored := make(chan error, 1)
	go func() {
		ticker := time.NewTicker(250 * time.Millisecond)
		defer ticker.Stop()
		for {
			select {
			case <-finished:
				monitored <- nil
				return
			case <-ticker.C:
				if err := measureModuleWorkspace(ctx, root); err != nil {
					cancel()
					monitored <- err
					return
				}
			}
		}
	}()
	err = cmd.Wait()
	_ = stopModuleGroup(cmd.Process.Pid)
	close(finished)
	if err := <-monitored; err != nil {
		return nil, err
	}
	result, overflow := output.result()
	if err := errors.Join(err, overflow, ctx.Err()); err != nil {
		return nil, fmt.Errorf("模块编译失败：%s", moduleDiagnostic(result, err))
	}
	if err := measureModuleWorkspace(ctx, root); err != nil {
		return nil, err
	}
	return readModuleBuildOutput(root, offer.recipe, manifest.Symbol)
}

func readModuleBuildOutput(root *os.Root, recipe nginxmodule.Recipe, symbol string) ([]byte, error) {
	file, err := root.OpenFile(moduleOutputName, os.O_RDONLY|unix.O_NOFOLLOW|unix.O_NONBLOCK, 0)
	if err != nil {
		return nil, fmt.Errorf("未生成普通模块文件 %s: %w", moduleOutputName, err)
	}
	defer file.Close()
	info, err := file.Stat()
	if err != nil || !info.Mode().IsRegular() || info.Size() < 1 || info.Size() > nginxmodule.MaxAsset {
		return nil, fmt.Errorf("构建产物类型或大小无效")
	}
	body, err := readModuleBytes(file, nginxmodule.MaxAsset)
	if err != nil {
		return nil, err
	}
	object, err := elf.NewFile(bytes.NewReader(body))
	if err != nil {
		return nil, fmt.Errorf("构建产物不是有效 ELF: %w", err)
	}
	defer object.Close()
	machine := elf.EM_X86_64
	if recipe.Arch == "arm64" {
		machine = elf.EM_AARCH64
	}
	if object.Type != elf.ET_DYN || object.Machine != machine || object.Class != elf.ELFCLASS64 || object.Data != elf.ELFDATA2LSB || object.Section(".interp") != nil {
		return nil, fmt.Errorf("构建产物不是匹配架构的共享模块")
	}
	for _, section := range object.Sections {
		if section.Flags&elf.SHF_COMPRESSED != 0 || section.Type != elf.SHT_NOBITS && section.Size > uint64(len(body)) {
			return nil, fmt.Errorf("构建产物 ELF 段超限或包含压缩段")
		}
	}
	if rpath, err := object.DynString(elf.DT_RPATH); err != nil || len(rpath) != 0 {
		return nil, fmt.Errorf("构建产物不得包含 RPATH")
	}
	if runpath, err := object.DynString(elf.DT_RUNPATH); err != nil || len(runpath) != 0 {
		return nil, fmt.Errorf("构建产物不得包含 RUNPATH")
	}
	libraries, err := object.ImportedLibraries()
	if err != nil {
		return nil, fmt.Errorf("构建产物动态链接信息无效")
	}
	for _, library := range libraries {
		if strings.ContainsAny(library, "/\\") {
			return nil, fmt.Errorf("构建产物不得引用路径形式的动态库")
		}
	}
	symbols, err := object.DynamicSymbols()
	if err != nil {
		return nil, fmt.Errorf("无法读取构建产物动态符号: %w", err)
	}
	found := map[string]bool{}
	for _, exported := range symbols {
		if exported.Section != elf.SHN_UNDEF && elf.ST_BIND(exported.Info) == elf.STB_GLOBAL && elf.ST_TYPE(exported.Info) == elf.STT_OBJECT {
			found[exported.Name] = true
		}
	}
	if !found[symbol] || !found["ngx_modules"] || !found["ngx_module_names"] {
		return nil, fmt.Errorf("构建产物缺少预期的动态模块符号")
	}
	return body, nil
}
