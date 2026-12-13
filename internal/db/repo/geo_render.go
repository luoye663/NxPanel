package repo

import (
	"context"
	"database/sql"
)

// GeoRenderData 只保存旧地域编译器需要的站点字段，不能作为完整 Site 回写。
type GeoRenderData struct {
	Settings []*SiteGeoSettings
	Sites    map[string]*Site
	Rules    map[string][]*SiteGeoRule
	IPs      map[string][]*SiteIPWhitelistRule
}

// 与 accesspolicy.Managed 使用相同的接管条件。未创建策略记录的站点仍使用旧规则。
const legacyGeoFilter = `g.enabled=1
 AND NOT EXISTS (SELECT 1 FROM site_access_policies p WHERE p.site_id=g.site_id AND p.mode='unified')`

// 设置和两类规则必须来自同一份快照。分别查询以免规则相乘，返回前释放事务，避免持锁调用 Agent。
func (r *GeoAccessRepo) LoadLegacyGeo(ctx context.Context) (*GeoRenderData, error) {
	tx, err := r.db.BeginTx(ctx, &sql.TxOptions{ReadOnly: true})
	if err != nil {
		return nil, err
	}
	defer tx.Rollback()
	data := &GeoRenderData{Sites: make(map[string]*Site), Rules: make(map[string][]*SiteGeoRule), IPs: make(map[string][]*SiteIPWhitelistRule)}
	rows, err := tx.QueryContext(ctx, `SELECT g.site_id,g.default_action,g.default_status_code,g.default_response_type,
 g.default_response_body,g.desired_hash,g.applied_hash,g.apply_status,g.last_error,g.created_at,g.updated_at,
 s.primary_domain,s.status,s.config_path,COALESCE(s.access_limit_path,'')
 FROM site_geo_settings g JOIN sites s ON s.id=g.site_id
 WHERE `+legacyGeoFilter+` ORDER BY g.site_id`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	for rows.Next() {
		setting := &SiteGeoSettings{Enabled: true}
		site := &Site{}
		if err := rows.Scan(&setting.SiteID, &setting.DefaultAction, &setting.DefaultStatusCode, &setting.DefaultResponseType,
			&setting.DefaultResponseBody, &setting.DesiredHash, &setting.AppliedHash, &setting.ApplyStatus, &setting.LastError, &setting.CreatedAt, &setting.UpdatedAt,
			&site.PrimaryDomain, &site.Status, &site.ConfigPath, &site.AccessLimitPath); err != nil {
			return nil, err
		}
		site.ID = setting.SiteID
		data.Sites[site.ID] = site
		data.Settings = append(data.Settings, setting)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	if len(data.Settings) > 0 {
		// 两类规则共用同一站点集合。只有一个站点时直接按主键过滤，避免两次构造子查询。
		where := " WHERE site_id IN (SELECT g.site_id FROM site_geo_settings g WHERE " + legacyGeoFilter + ")"
		var args []any
		if len(data.Settings) == 1 {
			where = " WHERE site_id=?"
			args = []any{data.Settings[0].SiteID}
		}
		// 地域规则的全部字段及排序参与历史哈希，空规则保留 nil。
		err = loadGeoRows(ctx, tx, `SELECT id,site_id,name,countries_json,action,enabled,sort_order,created_at,updated_at
 FROM site_geo_rules`+where+" ORDER BY site_id,sort_order,created_at,id", args, scanGeoRule, func(rule *SiteGeoRule) {
			data.Rules[rule.SiteID] = append(data.Rules[rule.SiteID], rule)
		})
		if err != nil {
			return nil, err
		}
		err = loadGeoRows(ctx, tx, `SELECT id,site_id,name,rule_type,ips_json,enabled,sort_order,created_at,updated_at
 FROM site_ip_whitelist_rules`+where+" ORDER BY site_id,sort_order,created_at", args, scanIPRule, func(rule *SiteIPWhitelistRule) {
			data.IPs[rule.SiteID] = append(data.IPs[rule.SiteID], rule)
		})
		if err != nil {
			return nil, err
		}
	}
	return data, tx.Commit()
}

func loadGeoRows[T any](ctx context.Context, tx *sql.Tx, query string, args []any, scan func(*sql.Rows) (*T, error), add func(*T)) error {
	rows, err := tx.QueryContext(ctx, query, args...)
	if err != nil {
		return err
	}
	defer rows.Close()
	for rows.Next() {
		rule, err := scan(rows)
		if err != nil {
			return err
		}
		add(rule)
	}
	return rows.Err()
}
