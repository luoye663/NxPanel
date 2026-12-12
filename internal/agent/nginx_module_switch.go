package agent

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"time"
)

func (instance moduleRuntime) moduleRestartService(ctx context.Context) (string, error) {
	if instance.selection.master == nil || instance.selection.status.OtherActionsBlocked {
		return "", runtimeConflict("无法确定模块切换的重启目标")
	}
	service, err := instance.restartService(ctx, instance.selection)
	if err != nil || service != "" {
		return service, err
	}
	process, _, err := instance.prepareManualRestart(ctx, instance.selection)
	if err != nil {
		return "", err
	}
	process.close()
	return "", nil
}

// 同名模块在同一个主进程内再次加载时，动态链接器可能仍将符号绑定到旧模块。
// 必须更换主进程，不能用 reload 或仅检查新文件是否出现在 maps 中代替重启。
func (s *Server) executeModuleSwitch(ctx context.Context, instance moduleRuntime, master nginxProcess, offer moduleOffer, body []byte) (nginxProcess, error, bool) {
	if err := s.stageModuleAsset(ctx, instance, master, offer, body); err != nil {
		return master, err, false
	}
	symbols, err := exportedModuleSymbols(offer.path)
	if err != nil || !symbols[offer.module.Symbol] {
		return master, fmt.Errorf("目标产物未导出可信目录声明的模块符号"), false
	}
	// 试载和安装依赖可能耗时较长，替换前重新核对旧产物、凭据和服务归属。
	old := moduleOffer{source: s.moduleSource, module: offer.module, managed: offer.managed}
	if err := s.uninstallOffer(ctx, s.moduleSource, &old, offer.target); err != nil {
		return master, err, false
	}
	if old.receipt.Tag != offer.status.CurrentTag || old.asset.SHA256 != offer.previousAsset.SHA256 ||
		old.path != s.moduleSource.assetPath(offer.module.ID, old.asset.SHA256) {
		return master, fmt.Errorf("当前模块版本已变化，请重新确认"), false
	}
	if err := s.moduleActionReadiness(ctx, instance, true, offer.module.ID, old.path); err != nil {
		return master, err, false
	}
	service, err := instance.moduleRestartService(ctx)
	if err != nil || service != offer.restartService {
		return master, fmt.Errorf("重启目标已变化，请重新确认"), false
	}
	if !time.Now().Before(offer.catalogExpiry) || !offer.trustExpiry.IsZero() && !time.Now().Before(offer.trustExpiry) {
		return master, fmt.Errorf("授权清单或模块目录已过期"), false
	}
	path := s.moduleSource.fragmentPath(offer.module.ID)
	return instance.switchModuleFragment(ctx, path, offer)
}

func (instance moduleRuntime) switchModuleFragment(ctx context.Context, path string, offer moduleOffer) (nginxProcess, error, bool) {
	master := moduleProcessRef(*instance.selection.master)
	candidate := offer.fragmentBody(instance)
	if err := replaceFileChecked(path, offer.managed.fragment, candidate); err != nil {
		return master, err, false
	}
	// restartChecked 在任何停止动作前用原实例参数执行完整配置检查。
	guard := restartGuard{service: offer.restartService}
	output, err := instance.restartChecked(ctx, instance.selection.status.RestartGeneration, &guard)
	if errors.Is(err, errNginxRestartUnconfirmed) || guard.issued && ctx.Err() != nil {
		// 已发出的重启可能稍后完成，不覆盖尚在生效的配置，也不再发送控制命令。
		return master, fmt.Errorf("未确认重启结果，请核对主进程与模块版本"), true
	}
	if err == nil {
		next, checkErr := instance.waitModuleMaster(ctx, guard.service, offer.path, true)
		if checkErr == nil {
			return next, nil, false
		}
		return master, checkErr, true
	}
	cause := fmt.Errorf("切换版本失败：%s", moduleDiagnostic(output, err))
	if err := replaceFileChecked(path, candidate, offer.managed.fragment); err != nil {
		return master, fmt.Errorf("%w，恢复加载片段失败：%v", cause, err), true
	}
	if !guard.issued {
		// 未发出重启，外层统一复核原主进程、配置和旧模块。
		return master, cause, false
	}
	recovered, err := instance.recoverModuleMaster(ctx, guard, offer.managed.path)
	if err != nil {
		return master, fmt.Errorf("%w，未确认原版本恢复：%v", cause, err), true
	}
	return recovered, cause, false
}

// 仅在原实例仍运行，或其退出和服务归属均可核验时恢复。管理器失败后严禁改为手动启动。
func (instance moduleRuntime) recoverModuleMaster(ctx context.Context, guard restartGuard, path string) (nginxProcess, error) {
	service := guard.service
	previous := instance.selection
	master := moduleProcessRef(*previous.master)
	current, err := instance.inspect(ctx)
	if err != nil || current.status.OtherActionsBlocked {
		return master, fmt.Errorf("无法核验 Nginx 实例")
	}
	if current.master != nil {
		if current.status.RestartGeneration != previous.status.RestartGeneration {
			return master, fmt.Errorf("重启失败后发现其他主进程")
		}
		return instance.waitModuleMaster(ctx, service, path, false)
	}
	exited, err := instance.processExited(*previous.master)
	if err != nil || !exited {
		return master, fmt.Errorf("无法确定原主进程已退出")
	}
	digest, err := fingerprintModuleBinary(ctx, canonicalRuntimePath(instance.bin))
	conf, readErr := readRegularExact(instance.confPath, int64(len(instance.conf))+1)
	if err != nil || digest != instance.binaryHash || readErr != nil || !bytes.Equal(instance.conf, conf) {
		return master, fmt.Errorf("运行时或主配置已变化")
	}
	if _, err := instance.testRestart(ctx, previous.options); err != nil {
		return master, err
	}
	switch service {
	case nginxS6Service:
		// s6 会自动重新拉起服务，只等待其接管。
	case "":
		current, err = instance.inspect(ctx)
		if err != nil || current.master != nil || current.status.OtherActionsBlocked || guard.manualPIDPath == "" {
			return master, fmt.Errorf("手动重启结果未确认，无法安全启动原实例")
		}
		if pidPath, err := instance.checkPIDFiles(current, previous.options, 0, true); err != nil || pidPath != guard.manualPIDPath {
			return master, fmt.Errorf("原 PID 文件未释放或路径已变化")
		}
		if _, err := instance.run(ctx, instance.bin, previous.options.args()...); err != nil {
			return master, err
		}
	default:
		unit, err := instance.run(ctx, "systemctl", "show", service, "--property=ExecStart", "--value")
		options, ok := systemdRuntimeOptions(unit.Stdout, instance.bin, instance.defaultConf, instance.prefix)
		pid, pidErr := instance.supervisorPID(ctx, service)
		if err != nil || !ok || !sameRuntimeOptions(options, previous.options) || pidErr != nil || pid != 0 {
			return master, fmt.Errorf("原 systemd 服务已变化")
		}
		if _, err := instance.run(ctx, "systemctl", "start", service); err != nil {
			return master, err
		}
	}
	if err := instance.verifyRestart(ctx, previous, service, guard.manualPIDPath); err != nil {
		return master, err
	}
	return instance.waitModuleMaster(ctx, service, path, true)
}

func (instance moduleRuntime) waitModuleMaster(ctx context.Context, service, path string, restarted bool) (nginxProcess, error) {
	ctx, cancel := context.WithTimeout(ctx, restartVerifyTimeout)
	defer cancel()
	ticker := time.NewTicker(runtimePollInterval)
	defer ticker.Stop()
	var last nginxProcess
	var lastWorkers map[nginxProcess]bool
	for {
		current, err := instance.inspect(ctx)
		if err != nil || current.status.OtherActionsBlocked {
			return nginxProcess{}, fmt.Errorf("无法确认重启后的 Nginx 实例")
		}
		if current.master != nil {
			master := moduleProcessRef(*current.master)
			changed := master != moduleProcessRef(*instance.selection.master)
			if changed != restarted || !sameRuntimeOptions(instance.selection.options, current.options) {
				return master, fmt.Errorf("重启后的主进程与预期不一致")
			}
			workers, err := instance.activeWorkers(current)
			if err == nil && len(workers) > 0 && last == master && sameWorkerSet(lastWorkers, workers) {
				loaded, err := instance.masterHasModule(current, func(p string) bool { return p == path })
				actual, serviceErr := instance.restartService(ctx, current)
				if err != nil || !loaded || serviceErr != nil || actual != service {
					return master, fmt.Errorf("无法核验重启后的模块路径或服务归属")
				}
				return master, nil
			}
			last, lastWorkers = master, workers
		}
		select {
		case <-ctx.Done():
			return nginxProcess{}, fmt.Errorf("未确认 Nginx worker 稳定运行")
		case <-ticker.C:
		}
	}
}
