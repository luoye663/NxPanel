// agent 包 — root 权限代理服务
//
// Server 是 agent 的 HTTP 服务器，负责：
//   - 注册 token 认证中间件
//   - 注册所有内部 RPC 路由
//   - 提供 HTTP Handler 供 cmd/nxpanel-agent/main.go 使用
package agent

import (
	"context"
	"log/slog"
	"net/http"
	"os"
	"sync"
	"time"

	"github.com/go-chi/chi/v5"
	chiMiddleware "github.com/go-chi/chi/v5/middleware"

	"github.com/luoye663/nxpanel/internal/app"
)

type Server struct {
	cfg                *app.Config
	cfgMu              sync.RWMutex
	router             *chi.Mux
	policy             *PathPolicy
	executor           *NginxExecutor
	timeouts           NginxTimeouts
	transactionMu      sync.Mutex // Held through test/reload/rollback, not just the file write.
	moduleMu           sync.Mutex
	moduleFeed         moduleFeed
	moduleSource       moduleSource
	reloadProbeForTest func(context.Context) (func(context.Context) error, error)
	// restoreSnapshotHook is only set by tests that inject a post-snapshot fault.
	restoreSnapshotHook func(string)
}

func NewServer(cfg *app.Config) (*Server, error) {
	return newServer(cfg, false)
}

func NewTrialServer(cfg *app.Config) (*Server, error) {
	return newServer(cfg, true)
}

func newServer(cfg *app.Config, trial bool) (*Server, error) {
	timeouts := NginxTimeouts{
		Test:   app.ParseDurationOrDefault(cfg.Nginx.TestTimeout, 15*time.Second),
		Reload: app.ParseDurationOrDefault(cfg.Nginx.ReloadTimeout, 15*time.Second),
		Dump:   app.ParseDurationOrDefault(cfg.Nginx.DumpTimeout, 30*time.Second),
		Reopen: app.ParseDurationOrDefault(cfg.Nginx.TestTimeout, 15*time.Second),
		Detect: app.ParseDurationOrDefault(cfg.Nginx.DetectTimeout, 10*time.Second),
	}
	s := &Server{
		cfg:          cfg,
		router:       chi.NewRouter(),
		policy:       NewPathPolicyFromConfig(cfg),
		executor:     NewNginxExecutor(cfg.Nginx.Bin, cfg.Nginx.ConfPath, timeouts),
		timeouts:     timeouts,
		moduleSource: configuredModuleSource(),
	}
	s.executor.SetOutputLimits(s.commandOutputLimits())

	s.setupMiddleware()
	s.setupRoutes()

	if !trial {
		go s.cleanupBackups()
	}

	taskLogDir := cfg.TaskLogDir()
	if err := os.MkdirAll(taskLogDir, 0755); err != nil {
		slog.Warn("创建任务日志目录失败", "path", taskLogDir, "error", err)
	}

	return s, nil
}

func (s *Server) StartRuntime() {
	s.AutoDetectIfNeeded()
	go s.cleanupBackups()
}

func (s *Server) getPolicy() *PathPolicy {
	s.cfgMu.RLock()
	p := s.policy
	s.cfgMu.RUnlock()
	return p
}

func (s *Server) cleanupBackups() {
	s.cfgMu.RLock()
	panelDir := s.cfg.Nginx.PanelDir
	maxCount := s.cfg.Nginx.BackupMaxCount
	maxAge := s.cfg.Nginx.BackupMaxAge
	taskLogDir := s.cfg.TaskLogDir()
	s.cfgMu.RUnlock()
	cleanupOldBackupsWithLog(
		panelDir+"/backups",
		maxCount,
		app.ParseDurationOrDefault(maxAge, 168*time.Hour),
		taskLogDir,
	)
}

func (s *Server) ReloadConfig() error {
	s.cfgMu.Lock()
	defer s.cfgMu.Unlock()
	if s.cfg.ConfigFile == "" {
		return nil
	}
	if err := s.cfg.ReloadFromDisk(); err != nil {
		return err
	}
	s.policy = NewPathPolicyFromConfig(s.cfg)
	return nil
}

func (s *Server) Handler() http.Handler {
	return s.router
}

func (s *Server) SetPolicyForTest(policy *PathPolicy) {
	s.cfgMu.Lock()
	s.policy = policy
	s.cfgMu.Unlock()
}

func (s *Server) AutoDetectIfNeeded() {
	s.cfgMu.RLock()
	bin := s.cfg.Nginx.Bin
	confPath := s.cfg.Nginx.ConfPath
	detectTimeout := s.cfg.Nginx.DetectTimeout
	s.cfgMu.RUnlock()
	if bin == "" || confPath != "" {
		return
	}
	ctx, cancel := context.WithTimeout(context.Background(), app.ParseDurationOrDefault(detectTimeout, 10*time.Second))
	defer cancel()
	result, err := s.executor.Detect(ctx, bin)
	if err != nil {
		slog.Warn("自动检测 Nginx 配置路径失败", "bin", bin, "error", err)
		return
	}
	if result.ConfPath != "" {
		slog.Info("自动检测到 Nginx 配置路径", "conf_path", result.ConfPath)
		s.persistConfig()
	}
}

func (s *Server) PersistConfig() {
	s.persistConfig()
}

func (s *Server) persistConfig() {
	s.cfgMu.Lock()
	defer s.cfgMu.Unlock()
	s.persistConfigLocked()
}

func (s *Server) persistConfigLocked() {
	s.cfg.Nginx.Bin = s.executor.GetBin()
	s.cfg.Nginx.ConfPath = s.executor.GetConfPath()
	s.policy = NewPathPolicyFromConfig(s.cfg)
	slog.Info("准备持久化配置", "bin", s.cfg.Nginx.Bin, "conf_path", s.cfg.Nginx.ConfPath, "config_file", s.cfg.ConfigFile)
	if err := s.cfg.WriteBack(); err != nil {
		slog.Error("持久化配置失败", "error", err)
	} else {
		slog.Info("配置已写回文件", "path", s.cfg.ConfigFile)
	}
}

// setupMiddleware 注册 agent 专属中间件
//
// 中间件执行顺序（从外到内）：
//  1. Recoverer — panic 恢复
//  2. Logger — 请求日志
//  3. TokenAuth — agent token 认证
func (s *Server) setupMiddleware() {
	s.router.Use(chiMiddleware.Recoverer)
	s.router.Use(chiMiddleware.Logger)
	s.router.Use(TokenAuth(s.cfg.Agent.Token))
}
