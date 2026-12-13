package accesspolicy

import (
	"fmt"
	"slices"
	"strings"

	"github.com/luoye663/nxpanel/internal/app"
	"github.com/luoye663/nxpanel/internal/db/repo"
)

// 停用的规则也会进入备份。逐动作检查重复引用后，按唯一 ID 分批加载，
// 只在本轮渲染内复用，锁内重检不能沿用锁外预检的账户状态。
func (s *Service) resolveAccounts(siteID string, p Policy) ([]*repo.AuthAccount, error) {
	actions := make([]Action, 1, len(p.Rules)+1)
	actions[0] = p.DefaultAction
	for _, rule := range p.Rules {
		actions = append(actions, rule.Action)
	}
	for _, action := range actions {
		if action.Type != "auth" && len(action.AccountIDs) > 0 {
			return nil, app.ErrValidationFailedMsg("只有密码验证动作可以引用访问账户", nil)
		}
		seen := map[string]bool{}
		for _, id := range action.AccountIDs {
			if seen[id] {
				return nil, app.ErrValidationFailedMsg("密码规则不能重复引用同一账户", nil)
			}
			seen[id] = true
		}
	}
	ids := referencedAccounts(p)
	if len(ids) > MaxConditionValues {
		return nil, app.ErrValidationFailedMsg("访问策略引用账户过多", nil)
	}
	result := make([]*repo.AuthAccount, 0, len(ids))
	for batch := range slices.Chunk(ids, 500) {
		accounts, err := s.accounts.ListByIDs(batch)
		if err != nil {
			return nil, err
		}
		if len(accounts) != len(batch) {
			return nil, app.ErrValidationFailedMsg("引用的访问账户不存在", nil)
		}
		for _, account := range accounts {
			if account.Scope != "global" && account.SiteID != siteID {
				return nil, app.ErrValidationFailedMsg("访问账户不属于当前站点", nil)
			}
		}
		result = append(result, accounts...)
	}
	return result, nil
}

// CheckAccountChange considers both live rules and pending edits. Deleting a
// referenced account or changing its scope cannot leave an unresolvable rule.
func (s *Service) CheckAccountChange(id string, replacement *repo.AuthAccount) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	items, err := s.store.List()
	if err != nil {
		return err
	}
	for _, item := range items {
		policies := []Policy{item.Policy}
		applied, err := item.applied()
		if err != nil {
			return err
		}
		if applied != nil {
			policies = append(policies, *applied)
		}
		for _, p := range policies {
			for _, rule := range append(append([]Rule{}, p.Rules...), Rule{ID: "default", Name: "默认动作", Enabled: true, Action: p.DefaultAction}) {
				if rule.Action.Type != "auth" {
					continue
				}
				refs := false
				for _, ref := range rule.Action.AccountIDs {
					refs = refs || ref == id
				}
				if !refs {
					continue
				}
				if replacement == nil {
					return app.ErrValidationFailedMsg("账户正被统一访问策略引用，请先解除引用并应用策略", nil)
				}
				if replacement.Scope != "global" && replacement.SiteID != item.SiteID {
					return app.ErrValidationFailedMsg("修改账户作用域会使访问策略引用失效", nil)
				}
				if !rule.Enabled {
					continue
				}
				accounts, err := s.accounts.ListByIDs(rule.Action.AccountIDs)
				if err != nil {
					return err
				}
				enabled := 0
				seen := map[string]bool{}
				for _, account := range accounts {
					if account.ID == id {
						account = replacement
					}
					if !account.Enabled {
						continue
					}
					if seen[account.Username] {
						return app.ErrValidationFailedMsg("修改账户会导致密码规则存在重名账户", nil)
					}
					seen[account.Username] = true
					if strings.TrimSpace(account.PasswordHash) != "" {
						enabled++
					}
				}
				if enabled == 0 {
					return app.ErrValidationFailedMsg(fmt.Sprintf("规则 %s 至少需要一个启用账户", rule.Name), nil)
				}
			}
		}
	}
	return nil
}
