package agent

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"os/user"
	"runtime"
	"strconv"
	"syscall"
	"time"
	"unsafe"

	"golang.org/x/sys/unix"
)

const moduleBuilderUser = "nxpanel-build"
const ModuleBuildMode = "--internal-module-build"

var moduleToolDirs = []string{"/usr/bin", "/bin", "/usr/sbin", "/sbin"}

func moduleBuildCredential() (*syscall.Credential, error) {
	account, err := user.Lookup(moduleBuilderUser)
	if err != nil {
		return nil, fmt.Errorf("缺少专用构建账户 %s", moduleBuilderUser)
	}
	uid, uidErr := strconv.ParseUint(account.Uid, 10, 32)
	gid, gidErr := strconv.ParseUint(account.Gid, 10, 32)
	if uidErr != nil || gidErr != nil || uid == 0 || gid == 0 {
		return nil, fmt.Errorf("专用构建账户必须使用非 root UID/GID")
	}
	return &syscall.Credential{Uid: uint32(uid), Gid: uint32(gid)}, nil
}

func sandboxCommand(ctx context.Context, action, work string, credential *syscall.Credential) *exec.Cmd {
	cmd := exec.CommandContext(ctx, "/proc/self/exe", ModuleBuildMode, action)
	if work != "" {
		cmd.Dir = work
	}
	cmd.Env = []string{"PATH=/usr/bin:/bin:/usr/sbin:/sbin", "LC_ALL=C", "HOME=.", "TMPDIR=.", "MAKEFLAGS=-j2", "GOMAXPROCS=1"}
	cmd.SysProcAttr = &syscall.SysProcAttr{Credential: credential, Setpgid: true, Pdeathsig: syscall.SIGKILL}
	cmd.Cancel = func() error { return stopModuleGroup(cmd.Process.Pid) }
	cmd.WaitDelay = time.Second
	return cmd
}

func stopModuleGroup(pid int) error {
	if err := unix.Kill(-pid, unix.SIGKILL); errors.Is(err, unix.ESRCH) {
		return os.ErrProcessDone
	} else {
		return err
	}
}

// ModuleBuildChild 在降权后的子进程中启用隔离；探测与实际构建加载同一组规则。
func ModuleBuildChild(action string, packages []string) error {
	if os.Getuid() == 0 || os.Geteuid() == 0 || os.Getgid() == 0 || os.Getegid() == 0 || action != "check" && action != "build" {
		return fmt.Errorf("无效的模块沙箱身份或操作")
	}
	runtime.LockOSThread()
	for resource, value := range map[int]uint64{
		unix.RLIMIT_CORE: 0, unix.RLIMIT_NOFILE: 96, unix.RLIMIT_NPROC: 48,
		unix.RLIMIT_FSIZE: 64 << 20, unix.RLIMIT_CPU: 180, unix.RLIMIT_AS: 1536 << 20,
	} {
		if err := unix.Setrlimit(resource, &unix.Rlimit{Cur: value, Max: value}); err != nil {
			return fmt.Errorf("设置模块构建资源上限: %w", err)
		}
	}
	unix.Umask(0077)
	if err := unix.Prctl(unix.PR_SET_NO_NEW_PRIVS, 1, 0, 0, 0); err != nil {
		return err
	}
	if err := moduleLandlock(action == "build"); err != nil {
		return fmt.Errorf("启用 Landlock: %w", err)
	}
	if err := moduleSeccomp(); err != nil {
		return fmt.Errorf("启用 seccomp: %w", err)
	}
	if action == "check" {
		if len(packages) == 0 {
			return nil
		}
		return unix.Exec("/usr/bin/pkg-config", append([]string{"pkg-config", "--print-errors", "--exists", "--"}, packages...), os.Environ())
	}
	return unix.Exec("/bin/sh", []string{"sh", "./build.sh"}, os.Environ())
}

func moduleLandlock(build bool) error {
	abi, _, errno := unix.Syscall(unix.SYS_LANDLOCK_CREATE_RULESET, 0, 0, 1)
	if errno != 0 || abi < 3 {
		return fmt.Errorf("需要 Landlock ABI 3 或更新版本 (ABI=%d, errno=%d)", int(abi), errno)
	}
	const read = unix.LANDLOCK_ACCESS_FS_READ_FILE | unix.LANDLOCK_ACCESS_FS_READ_DIR
	const execRead = read | unix.LANDLOCK_ACCESS_FS_EXECUTE
	const workspace = execRead | unix.LANDLOCK_ACCESS_FS_WRITE_FILE | unix.LANDLOCK_ACCESS_FS_TRUNCATE |
		unix.LANDLOCK_ACCESS_FS_REMOVE_DIR | unix.LANDLOCK_ACCESS_FS_REMOVE_FILE | unix.LANDLOCK_ACCESS_FS_MAKE_DIR |
		unix.LANDLOCK_ACCESS_FS_MAKE_REG | unix.LANDLOCK_ACCESS_FS_MAKE_SYM | unix.LANDLOCK_ACCESS_FS_MAKE_FIFO | unix.LANDLOCK_ACCESS_FS_REFER
	const handled = workspace | unix.LANDLOCK_ACCESS_FS_MAKE_BLOCK | unix.LANDLOCK_ACCESS_FS_MAKE_CHAR |
		unix.LANDLOCK_ACCESS_FS_MAKE_SOCK
	mask := uint64(handled)
	if abi >= 5 {
		mask |= unix.LANDLOCK_ACCESS_FS_IOCTL_DEV
	}
	fd, _, errno := unix.Syscall(unix.SYS_LANDLOCK_CREATE_RULESET, uintptr(unsafe.Pointer(&mask)), unsafe.Sizeof(mask), 0)
	if errno != 0 {
		return errno
	}
	defer unix.Close(int(fd))
	add := func(path string, rights uint64, optional bool) error {
		pathFD, err := unix.Open(path, unix.O_PATH|unix.O_CLOEXEC, 0)
		if optional && errors.Is(err, unix.ENOENT) {
			return nil
		}
		if err != nil {
			return err
		}
		defer unix.Close(pathFD)
		var info unix.Stat_t
		if err := unix.Fstat(pathFD, &info); err != nil {
			return err
		}
		if info.Mode&unix.S_IFMT != unix.S_IFDIR {
			rights &^= unix.LANDLOCK_ACCESS_FS_READ_DIR
		}
		// Linux 的 path_beneath_attr 是 12 字节紧凑结构，内核只读这两个字段。
		attr := struct {
			access uint64
			parent int32
		}{rights, int32(pathFD)}
		_, _, errno := unix.Syscall6(unix.SYS_LANDLOCK_ADD_RULE, fd, 1, uintptr(unsafe.Pointer(&attr)), 0, 0, 0)
		if errno != 0 {
			return fmt.Errorf("%s: %w", path, errno)
		}
		return nil
	}
	toolRoots := append(append([]string{}, moduleToolDirs...), "/usr/lib", "/usr/lib64", "/lib", "/lib64", "/libexec", "/usr/libexec")
	switch runtime.GOARCH {
	case "amd64":
		toolRoots = append(toolRoots, "/usr/x86_64-alpine-linux-musl", "/usr/x86_64-linux-gnu")
	case "arm64":
		toolRoots = append(toolRoots, "/usr/aarch64-alpine-linux-musl", "/usr/aarch64-linux-gnu")
	}
	for _, path := range toolRoots {
		if err := add(path, execRead, true); err != nil {
			return err
		}
	}
	for _, path := range []string{"/usr/include", "/usr/share/pkgconfig", "/etc/ld.so.cache", "/dev/urandom"} {
		if err := add(path, read, true); err != nil {
			return err
		}
	}
	if err := add("/dev/null", unix.LANDLOCK_ACCESS_FS_READ_FILE|unix.LANDLOCK_ACCESS_FS_WRITE_FILE, false); err != nil {
		return err
	}
	if build {
		if err := add(".", workspace, false); err != nil {
			return err
		}
	}
	_, _, errno = unix.Syscall(unix.SYS_LANDLOCK_RESTRICT_SELF, fd, 0, 0)
	if errno != 0 {
		return errno
	}
	return nil
}

func moduleSeccomp() error {
	var arch uint32
	switch runtime.GOARCH {
	case "amd64":
		arch = unix.AUDIT_ARCH_X86_64
	case "arm64":
		arch = unix.AUDIT_ARCH_AARCH64
	default:
		return fmt.Errorf("模块沙箱不支持此架构")
	}
	const deny = unix.SECCOMP_RET_ERRNO | uint32(unix.EPERM)
	filters := []unix.SockFilter{
		{Code: unix.BPF_LD | unix.BPF_W | unix.BPF_ABS, K: 4},
		{Code: unix.BPF_JMP | unix.BPF_JEQ | unix.BPF_K, Jt: 1, K: arch},
		{Code: unix.BPF_RET | unix.BPF_K, K: unix.SECCOMP_RET_KILL_PROCESS},
		{Code: unix.BPF_LD | unix.BPF_W | unix.BPF_ABS, K: 0},
		{Code: unix.BPF_JMP | unix.BPF_JGE | unix.BPF_K, Jf: 1, K: 0x40000000},
		{Code: unix.BPF_RET | unix.BPF_K, K: deny},
	}
	for _, number := range []uint32{
		unix.SYS_SOCKET, unix.SYS_SOCKETPAIR, unix.SYS_CONNECT, unix.SYS_BIND, unix.SYS_LISTEN, unix.SYS_ACCEPT, unix.SYS_ACCEPT4,
		unix.SYS_SENDTO, unix.SYS_SENDMSG, unix.SYS_SENDMMSG, unix.SYS_RECVFROM, unix.SYS_RECVMSG, unix.SYS_RECVMMSG,
		unix.SYS_IO_URING_SETUP, unix.SYS_IO_URING_ENTER, unix.SYS_IO_URING_REGISTER, unix.SYS_BPF, unix.SYS_USERFAULTFD,
		unix.SYS_PTRACE, unix.SYS_PROCESS_VM_READV, unix.SYS_PROCESS_VM_WRITEV, unix.SYS_PIDFD_GETFD, unix.SYS_PIDFD_SEND_SIGNAL,
		unix.SYS_KEYCTL, unix.SYS_ADD_KEY, unix.SYS_REQUEST_KEY, unix.SYS_OPEN_BY_HANDLE_AT, unix.SYS_PERF_EVENT_OPEN,
		unix.SYS_UNSHARE, unix.SYS_SETNS, unix.SYS_SETSID, unix.SYS_SETPGID,
		unix.SYS_KILL, unix.SYS_TKILL, unix.SYS_TGKILL, unix.SYS_RT_SIGQUEUEINFO, unix.SYS_RT_TGSIGQUEUEINFO,
		unix.SYS_PRLIMIT64, unix.SYS_SHMGET, unix.SYS_SHMAT, unix.SYS_SHMCTL, unix.SYS_SHMDT,
		unix.SYS_SEMGET, unix.SYS_SEMOP, unix.SYS_SEMTIMEDOP, unix.SYS_SEMCTL,
		unix.SYS_MSGGET, unix.SYS_MSGCTL, unix.SYS_MSGSND, unix.SYS_MSGRCV,
		unix.SYS_MQ_OPEN, unix.SYS_MQ_UNLINK, unix.SYS_MQ_TIMEDSEND, unix.SYS_MQ_TIMEDRECEIVE, unix.SYS_MQ_NOTIFY, unix.SYS_MQ_GETSETATTR,
	} {
		filters = append(filters, unix.SockFilter{Code: unix.BPF_JMP | unix.BPF_JEQ | unix.BPF_K, Jf: 1, K: number},
			unix.SockFilter{Code: unix.BPF_RET | unix.BPF_K, K: deny})
	}
	// 禁止创建新命名空间或脱离 Agent 管理的进程组；clone3 回退到可检查 flags 的 clone。
	filters = append(filters,
		unix.SockFilter{Code: unix.BPF_JMP | unix.BPF_JEQ | unix.BPF_K, Jf: 1, K: unix.SYS_CLONE3},
		unix.SockFilter{Code: unix.BPF_RET | unix.BPF_K, K: unix.SECCOMP_RET_ERRNO | uint32(unix.ENOSYS)},
		unix.SockFilter{Code: unix.BPF_JMP | unix.BPF_JEQ | unix.BPF_K, Jf: 3, K: unix.SYS_CLONE},
		unix.SockFilter{Code: unix.BPF_LD | unix.BPF_W | unix.BPF_ABS, K: 16},
		unix.SockFilter{Code: unix.BPF_JMP | unix.BPF_JSET | unix.BPF_K, Jf: 1, K: unix.CLONE_NEWUSER | unix.CLONE_NEWNS | unix.CLONE_NEWNET | unix.CLONE_NEWPID | unix.CLONE_NEWUTS | unix.CLONE_NEWIPC | unix.CLONE_NEWCGROUP | unix.CLONE_PARENT | unix.CLONE_UNTRACED},
		unix.SockFilter{Code: unix.BPF_RET | unix.BPF_K, K: deny},
		unix.SockFilter{Code: unix.BPF_RET | unix.BPF_K, K: unix.SECCOMP_RET_ALLOW},
	)
	program := unix.SockFprog{Len: uint16(len(filters)), Filter: &filters[0]}
	_, _, errno := unix.Syscall(unix.SYS_SECCOMP, unix.SECCOMP_SET_MODE_FILTER, 0, uintptr(unsafe.Pointer(&program)))
	runtime.KeepAlive(filters)
	if errno != 0 {
		return errno
	}
	return nil
}
