package agent

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strconv"
	"time"

	"github.com/luoye663/nxpanel/internal/nginxmodule"
)

type githubModuleRelease struct {
	Tag         string     `json:"tag_name"`
	Draft       *bool      `json:"draft"`
	Prerelease  *bool      `json:"prerelease"`
	PublishedAt *time.Time `json:"published_at"`
}

func (release githubModuleRelease) stable() bool {
	return release.Draft != nil && !*release.Draft && release.Prerelease != nil && !*release.Prerelease &&
		release.PublishedAt != nil && !release.PublishedAt.IsZero() && nginxmodule.ValidTag(release.Tag)
}

func (source moduleSource) githubReleases(ctx context.Context, repo, endpoint, query string, output any) error {
	url := "https://api.github.com/repos/" + repo + "/releases" + endpoint + query
	if source.test {
		url = source.base + "repos/" + repo + "/releases" + endpoint + ".json"
	}
	body, err := fetchModuleResource(ctx, moduleCatalogClient, url, "模块 Release 列表", 4<<20)
	if err != nil {
		return err
	}
	if err := json.Unmarshal(body, output); err != nil {
		return fmt.Errorf("GitHub Release 响应无效")
	}
	return nil
}

func (source moduleSource) releasePage(ctx context.Context, entry nginxmodule.IndexEntry, page int) (nginxmodule.ReleasePage, error) {
	result := nginxmodule.ReleasePage{Tags: []string{}}
	var releases []githubModuleRelease
	endpoint := ""
	if source.test {
		endpoint = "/pages/" + strconv.Itoa(page)
	}
	query := fmt.Sprintf("?per_page=%d&page=%d", nginxmodule.ReleasePageSize, page)
	if err := source.githubReleases(ctx, entry.Repository, endpoint, query, &releases); err != nil {
		return result, err
	}
	if releases == nil || len(releases) > nginxmodule.ReleasePageSize {
		return result, fmt.Errorf("GitHub Release 分页响应无效")
	}
	seen := make(map[string]bool)
	for _, release := range releases {
		if release.stable() && !seen[release.Tag] {
			seen[release.Tag] = true
			result.Tags = append(result.Tags, release.Tag)
		}
	}
	if len(releases) == nginxmodule.ReleasePageSize && page < nginxmodule.MaxReleasePage {
		result.NextPage = page + 1
	}
	if page == 1 {
		var latest githubModuleRelease
		err := source.githubReleases(ctx, entry.Repository, "/latest", "", &latest)
		if err != nil && !errors.Is(err, errModuleResourceNotFound) {
			return result, err
		}
		if err == nil && latest.stable() {
			result.Latest = latest.Tag
			if !seen[latest.Tag] {
				result.Tags = append([]string{latest.Tag}, result.Tags...)
			}
		}
	}
	return result, nil
}

func (source moduleSource) releaseManifest(ctx context.Context, entry nginxmodule.IndexEntry, tag string) (nginxmodule.SourceManifest, []byte, error) {
	var published githubModuleRelease
	if err := source.githubReleases(ctx, entry.Repository, "/tags/"+tag, "", &published); err != nil {
		return nginxmodule.SourceManifest{}, nil, err
	}
	if !published.stable() || published.Tag != tag {
		return nginxmodule.SourceManifest{}, nil, fmt.Errorf("所选版本不是已发布的正式 Release")
	}
	release := nginxmodule.Release{Repository: entry.Repository, Tag: tag}
	raw, err := source.fetch(ctx, nginxmodule.ManifestName, nginxmodule.MaxEnvelope, release)
	if err != nil {
		return nginxmodule.SourceManifest{}, nil, err
	}
	signature, err := source.fetch(ctx, nginxmodule.ManifestSig, nginxmodule.MaxEnvelope, release)
	if err != nil {
		return nginxmodule.SourceManifest{}, nil, err
	}
	manifest, err := nginxmodule.VerifySource(raw, signature, entry, tag, source.test)
	if err != nil {
		return nginxmodule.SourceManifest{}, nil, err
	}
	address := "https://api.github.com/repos/" + entry.Repository + "/commits/" + tag
	if source.test {
		address = source.base + "repos/" + entry.Repository + "/commits/" + tag + ".json"
	}
	commitJSON, err := fetchModuleResource(ctx, moduleCatalogClient, address, "模块 tag 对应的提交", 1<<20)
	if err != nil {
		return nginxmodule.SourceManifest{}, nil, err
	}
	var commit struct {
		SHA string `json:"sha"`
	}
	if json.Unmarshal(commitJSON, &commit) != nil || commit.SHA != manifest.Commit {
		return nginxmodule.SourceManifest{}, nil, fmt.Errorf("GitHub tag 对应的提交与签名清单不符")
	}
	return manifest, raw, nil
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
	entry, ok := feed.entry(id)
	if !ok {
		writeAgentError(w, http.StatusNotFound, "模块未登记在可信索引中")
		return
	}
	pageData, err := s.moduleSource.releasePage(ctx, entry, page)
	if err != nil {
		writeAgentError(w, http.StatusBadGateway, err.Error())
		return
	}
	writeAgentOK(w, pageData)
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
	result := nginxmodule.Preflight{Tag: tag, Version: offer.manifest.Release.Tag, Runtime: offer.status.Runtime, Confirmation: offer.confirmation}
	if err != nil {
		result.Reason = err.Error()
	}
	writeAgentOK(w, result)
}

func (s *Server) prepareModuleInstall(ctx context.Context, id, tag string, fresh bool) (moduleOffer, error) {
	var offer moduleOffer
	if err := s.moduleSource.checkActivationJournal(); err != nil {
		return offer, err
	}
	feed, err := s.loadModuleFeed(ctx, fresh)
	if err != nil {
		return offer, err
	}
	entry, ok := feed.entry(id)
	if !ok {
		return offer, fmt.Errorf("模块未登记在可信索引中")
	}
	instance, version, managed, runtimeErr := s.moduleSnapshot(ctx)
	offer = s.describeModule(ctx, instance, version, entry.DisplayModule(), managed[id], false, true, runtimeErr)
	if offer.status.Action != "install" {
		reason := offer.status.Reason
		if reason == "" {
			reason = "模块已加载，切换版本前请先卸载"
		}
		return offer, errors.New(reason)
	}
	target, err := moduleTarget(instance, version)
	if err != nil {
		return offer, err
	}
	manifest, raw, err := s.moduleSource.releaseManifest(ctx, entry, tag)
	if err != nil {
		return offer, err
	}
	recipe, found := manifest.Match(target, moduleConfigureHash(version))
	if !found {
		return offer, fmt.Errorf("所选源码 Release 没有匹配当前系统、架构和运行时的构建配方")
	}
	credential, err := checkModuleBuild(ctx, recipe)
	if err != nil {
		return offer, err
	}
	entryBytes, err := json.Marshal(entry)
	if err != nil {
		return offer, err
	}
	offer.manifest, offer.recipe, offer.credential = manifest, recipe, credential
	offer.identity = "install " + sha256Text(entryBytes) + " " + sha256Text(raw) + " " + recipe.ConfigureSHA256
	offer.confirmation = moduleConfirmation(instance, offer.identity)
	return offer, nil
}
