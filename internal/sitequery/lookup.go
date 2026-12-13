package sitequery

import (
	"github.com/luoye663/nxpanel/internal/app"
	"github.com/luoye663/nxpanel/internal/db/repo"
)

// RequireExists 只验证站点身份，避免列表请求加载完整配置和维护状态。
func RequireExists(store interface{ Exists(string) (bool, error) }, id string) error {
	ok, err := store.Exists(id)
	if err != nil {
		return app.NewAppError(app.ErrInternalError, err.Error(), nil)
	}
	if !ok {
		return app.NewAppError(app.ErrNotFound, "站点不存在", nil)
	}
	return nil
}

// Require 返回写操作需要的完整站点，区分查询失败和站点不存在。
func Require(store interface {
	GetByID(string) (*repo.Site, error)
}, id string) (*repo.Site, error) {
	site, err := store.GetByID(id)
	if err != nil {
		return nil, app.NewAppError(app.ErrInternalError, err.Error(), nil)
	}
	if site == nil {
		return nil, app.NewAppError(app.ErrNotFound, "站点不存在", nil)
	}
	return site, nil
}
