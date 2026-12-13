package sites

import (
	"github.com/luoye663/nxpanel/internal/app"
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
