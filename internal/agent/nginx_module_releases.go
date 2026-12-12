package agent

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"os"
	"strconv"
	"strings"
	"time"

	"github.com/luoye663/nxpanel/internal/nginxmodule"
	"github.com/luoye663/nxpanel/internal/update"
)

func moduleReleasePage(entry nginxmodule.CatalogModule, page int) nginxmodule.ReleasePage {
	result := nginxmodule.ReleasePage{Tags: []string{}}
	if len(entry.Releases) == 0 {
		return result
	}
	if page == 1 {
		result.Latest = entry.Releases[0].Tag
	}
	start := (page - 1) * nginxmodule.ReleasePageSize
	if start >= len(entry.Releases) {
		return result
	}
	end := min(start+nginxmodule.ReleasePageSize, len(entry.Releases))
	for _, release := range entry.Releases[start:end] {
		result.Tags = append(result.Tags, release.Tag)
	}
	if end < len(entry.Releases) && page < nginxmodule.MaxReleasePage {
		result.NextPage = page + 1
	}
	return result
}

func (s *Server) handleNginxModuleReleases(w http.ResponseWriter, r *http.Request) {
	id := r.URL.Query().Get("id")
	page, err := strconv.Atoi(r.URL.Query().Get("page"))
	if err != nil || page < 1 || page > nginxmodule.MaxReleasePage || !nginxmodule.ValidID(id) {
		writeAgentError(w, http.StatusBadRequest, "无效的模块或分页参数")
		return
	}
	if !s.moduleMu.TryLock() {
		writeAgentError(w, http.StatusConflict, errModuleBusy.Error())
		return
	}
	defer s.moduleMu.Unlock()
	ctx, cancel := context.WithTimeout(r.Context(), 24*time.Second)
	defer cancel()
	feed, err := s.loadModuleFeed(ctx, false)
	if err != nil {
		writeAgentError(w, http.StatusBadGateway, err.Error())
		return
	}
	entry, ok := feed.module(id)
	if !ok {
		writeAgentError(w, http.StatusNotFound, "模块未登记在可信目录中")
		return
	}
	writeAgentOK(w, moduleReleasePage(entry, page))
}

func (s *Server) handleNginxModulePreflight(w http.ResponseWriter, r *http.Request) {
	id, tag := r.URL.Query().Get("id"), r.URL.Query().Get("tag")
	if !nginxmodule.ValidID(id) || !nginxmodule.ValidTag(tag) {
		writeAgentError(w, http.StatusBadRequest, "无效的模块或 Release tag")
		return
	}
	if !s.moduleMu.TryLock() {
		writeAgentError(w, http.StatusConflict, errModuleBusy.Error())
		return
	}
	defer s.moduleMu.Unlock()
	ctx, cancel := context.WithTimeout(r.Context(), 24*time.Second)
	defer cancel()
	offer, err := s.prepareModuleInstall(ctx, id, tag, false)
	result := nginxmodule.Preflight{
		Tag:          tag,
		CurrentTag:   offer.status.CurrentTag,
		Version:      offer.asset.Version,
		Runtime:      offer.status.Runtime,
		OS:           offer.target.OS,
		Arch:         offer.target.Arch,
		Symbol:       offer.module.Symbol,
		AssetSize:    offer.asset.Size,
		AssetSHA256:  offer.asset.SHA256,
		RuntimeDeps:  preflightRuntimeDeps(offer.target, offer.module.RuntimeDeps),
		Confirmation: offer.confirmation,
		Build:        offer.buildStatus,
	}
	if err != nil {
		result.Reason = err.Error()
	}
	writeAgentOK(w, result)
}

func preflightRuntimeDeps(target nginxmodule.Target, deps *nginxmodule.RuntimeDeps) *nginxmodule.PreflightDeps {
	if deps == nil || deps.SharedLib == "" {
		return nil
	}
	osID, _, _ := strings.Cut(target.OS, ":")
	var pkgs []string
	if len(deps.Packages[osID]) > 0 {
		pkgs = append([]string(nil), deps.Packages[osID]...)
	}
	return &nginxmodule.PreflightDeps{
		SharedLib: deps.SharedLib,
		Packages:  pkgs,
		Manager:   packageManagerForOS(osID),
		Installed: hasSharedLibrary(deps.SharedLib, standardSharedLibDirs),
	}
}

func packageManagerForOS(osID string) string {
	switch osID {
	case "debian", "ubuntu":
		return "apt-get"
	case "rocky":
		return "dnf"
	case "alpine":
		return "apk"
	default:
		return ""
	}
}

var standardSharedLibDirs = []string{
	"/lib",
	"/usr/lib",
	"/lib64",
	"/usr/lib64",
	"/usr/local/lib",
	"/lib/x86_64-linux-gnu",
	"/usr/lib/x86_64-linux-gnu",
	"/lib/aarch64-linux-gnu",
	"/usr/lib/aarch64-linux-gnu",
}

func hasSharedLibrary(sharedLib string, dirs []string) bool {
	if !nginxmodule.ValidSharedLib(sharedLib) {
		return false
	}
	prefix := sharedLib + "."
	for _, dir := range dirs {
		entries, err := os.ReadDir(dir)
		if err != nil {
			continue
		}
		for _, entry := range entries {
			name := entry.Name()
			if name == sharedLib || strings.HasPrefix(name, prefix) {
				return true
			}
		}
	}
	return false
}

func (s *Server) prepareModuleInstall(ctx context.Context, id, tag string, fresh bool) (moduleOffer, error) {
	var offer moduleOffer
	if err := s.moduleSource.checkActionJournal(); err != nil {
		return offer, err
	}
	feed, err := s.loadModuleFeed(ctx, fresh)
	if err != nil {
		return offer, err
	}
	entry, ok := feed.module(id)
	if !ok {
		return offer, fmt.Errorf("模块未登记在可信目录中")
	}
	instance, version, managed, runtimeErr := s.moduleSnapshot(ctx)
	offer = s.describeModule(ctx, instance, version, entry.DisplayModule(), managed[id], true, true, runtimeErr)
	offer.buildKeys = feed.policy.Build
	offer.trustExpiry = feed.policy.ExpiresAt
	offer.catalogExpiry = feed.catalog.ExpiresAt
	if offer.status.Action == "switch" {
		if tag == offer.status.CurrentTag {
			return offer, errors.New("已启用所选版本")
		}
		offer.restartService, err = instance.moduleRestartService(ctx)
		if err != nil {
			return offer, err
		}
		offer.previousAsset = offer.asset
		// 保留旧版本的身份用于确认，预检只应展示目标版本的产物信息。
		offer.asset = nginxmodule.Asset{}
	} else if offer.status.Action != "install" {
		reason := offer.status.Reason
		if reason == "" {
			reason = "仅可切换已启用且凭据有效的面板托管动态模块"
		}
		return offer, errors.New(reason)
	}
	target, err := moduleTarget(instance, version)
	if err != nil {
		return offer, err
	}
	release, ok := entry.Release(tag)
	if !ok {
		return offer, fmt.Errorf("所选版本不在可信目录中")
	}
	var asset nginxmodule.Asset
	receipt := moduleReceipt{Tag: tag, Module: entry.DisplayModule()}
	if s.moduleSource.fixture {
		asset, err = release.Match(target)
	} else {
		if err = release.RequireSourceOnly(); err != nil {
			return offer, err
		}
		receipt.SourceSHA256 = release.Source.SHA256
		request := observedBuildRequest(ctx, instance, target, entry, release)
		offer.buildRequest = &request
		status, statusErr := s.moduleSource.buildStatus(ctx, request, offer.buildKeys, false)
		if statusErr != nil {
			return offer, statusErr
		}
		if status.State != "ready" {
			offer.buildStatus = &status
			return offer, fmt.Errorf("所选版本没有可安装成品")
		}
		var built nginxmodule.BuildResult
		var signed nginxmodule.SignedBuild
		built, signed, err = s.moduleSource.getBuild(ctx, request, entry, release, offer.buildKeys)
		if err == nil {
			asset, receipt.Build = built.Asset, &signed
		}
	}
	if err != nil {
		return offer, err
	}
	receipt.Asset = asset
	path := s.moduleSource.assetPath(id, asset.SHA256)
	if err := s.moduleActionReadiness(ctx, instance, true, id, path); err != nil {
		return offer, err
	}
	entryBytes, err := json.Marshal(entry)
	if err != nil {
		return offer, err
	}
	offer.module, offer.asset, offer.target, offer.path, offer.receipt = entry.DisplayModule(), asset, target, path, receipt
	identity := sha256Text(entryBytes) + " " + tag + " " + asset.SHA256
	if offer.status.Action == "switch" {
		if offer.previousAsset.SHA256 == asset.SHA256 {
			return offer, errors.New("目标版本与当前模块产物相同，无需切换")
		}
		offer.identity = "switch " + offer.identity + " " + offer.restartService + " " + identity
	} else {
		offer.identity = "install " + identity
	}
	offer.confirmation = moduleConfirmation(instance, target, offer.identity)
	return offer, nil
}

func (s *Server) handleNginxModuleBuild(w http.ResponseWriter, r *http.Request) {
	var request struct {
		ID  string `json:"id"`
		Tag string `json:"tag"`
	}
	if update.Decode(http.MaxBytesReader(w, r.Body, 1024), &request) != nil || !nginxmodule.ValidID(request.ID) || !nginxmodule.ValidTag(request.Tag) {
		writeAgentError(w, http.StatusBadRequest, "无效的模块构建请求")
		return
	}
	if !s.moduleMu.TryLock() {
		writeAgentError(w, http.StatusConflict, errModuleBusy.Error())
		return
	}
	defer s.moduleMu.Unlock()
	ctx, cancel := context.WithTimeout(r.Context(), 24*time.Second)
	defer cancel()
	offer, _ := s.prepareModuleInstall(ctx, request.ID, request.Tag, true)
	if offer.buildRequest == nil || offer.buildStatus == nil || !offer.buildStatus.CanSubmit {
		writeAgentError(w, http.StatusConflict, "当前环境不能提交构建，请重新检查")
		return
	}
	now := time.Now()
	if (!offer.trustExpiry.IsZero() && !now.Before(offer.trustExpiry)) || !now.Before(offer.catalogExpiry) {
		writeAgentError(w, http.StatusConflict, "授权清单或模块目录已过期")
		return
	}
	status, err := s.moduleSource.buildStatus(ctx, *offer.buildRequest, offer.buildKeys, true)
	if err != nil {
		writeAgentError(w, http.StatusBadGateway, err.Error())
		return
	}
	writeAgentOK(w, status)
}
