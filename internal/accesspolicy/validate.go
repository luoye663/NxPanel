package accesspolicy

import (
	"fmt"
	"net/netip"
	"regexp"
	"strings"
	"unicode/utf8"
)

var identifier = regexp.MustCompile(`^[A-Za-z0-9_-]{1,64}$`)
var extension = regexp.MustCompile(`^\.?[A-Za-z0-9_-]{1,64}$`)
var refererDomain = regexp.MustCompile(`^(?:\*\.)?[A-Za-z0-9](?:[A-Za-z0-9.-]*[A-Za-z0-9])?$`)

// 预览与原生配置编译共用同一份有序条件。保留停用规则供预览展示，
// 但不为它们展开域名；不能修改调用方用于持久化及版本比较的原始切片。
type preparedRule struct {
	Rule
	tests []preparedCondition
}
type preparedCondition struct {
	Condition
	networks []netip.Prefix
	patterns []string
	regexes  []*regexp.Regexp
}

func Validate(p Policy) error { return validatePolicy(p, nil, nil) }

func prepareRules(p Policy, names []string) ([]preparedRule, error) {
	if len(p.Rules) > MaxRules {
		return nil, fmt.Errorf("访问规则不能超过 %d 条", MaxRules)
	}
	rules := make([]preparedRule, len(p.Rules))
	err := validatePolicy(p, names, rules)
	return rules, err
}

func validatePolicy(p Policy, names []string, out []preparedRule) error {
	if p.Mode != "" && p.Mode != "legacy" && p.Mode != "unified" {
		return fmt.Errorf("无效访问策略模式")
	}
	if len(p.Rules) > MaxRules {
		return fmt.Errorf("访问规则不能超过 %d 条", MaxRules)
	}
	if err := validateAction(p.DefaultAction); err != nil {
		return fmt.Errorf("默认动作: %w", err)
	}
	seen := map[string]bool{}
	entries, expanded := 0, 0
	for i, r := range p.Rules {
		if !identifier.MatchString(r.ID) || r.ID == "default" || seen[r.ID] {
			return fmt.Errorf("规则 ID 无效或重复: %s", r.ID)
		}
		seen[r.ID] = true
		if len(r.Name) > 256 || !utf8.ValidString(r.Name) {
			return fmt.Errorf("规则名称过长或无效")
		}
		if r.Match != "all" && r.Match != "any" {
			return fmt.Errorf("规则 %s 组合方式必须为 all 或 any", r.ID)
		}
		if len(r.Conditions) > MaxConditions {
			return fmt.Errorf("规则条件不能超过 %d 个", MaxConditions)
		}
		if err := validateAction(r.Action); err != nil {
			return fmt.Errorf("规则 %s: %w", r.ID, err)
		}
		active := out != nil && r.active()
		if out != nil {
			out[i].Rule = r
		}
		if active {
			out[i].tests = make([]preparedCondition, 0, len(r.Conditions))
		}
		for _, c := range r.Conditions {
			entries += len(c.Values)
			if entries > MaxConditionValues {
				return fmt.Errorf("条件值总数不能超过 %d", MaxConditionValues)
			}
			test := preparedCondition{Condition: c}
			if err := test.prepare(names, active, &expanded); err != nil {
				return fmt.Errorf("规则 %s: %w", r.ID, err)
			}
			if active {
				out[i].tests = append(out[i].tests, test)
			}
		}
	}
	return nil
}

func validateAction(a Action) error {
	switch a.Type {
	case "allow":
	case "deny":
		if a.StatusCode != 0 && (a.StatusCode < 400 || a.StatusCode > 599) {
			return fmt.Errorf("拒绝响应状态码必须在 400–599 之间")
		}
		if a.ResponseType != "" && a.ResponseType != "text" && a.ResponseType != "html" {
			return fmt.Errorf("响应类型必须为 text 或 html")
		}
		if len(a.ResponseBody) > 65536 || !utf8.ValidString(a.ResponseBody) || strings.ContainsRune(a.ResponseBody, 0) {
			return fmt.Errorf("响应正文无效或超过 64 KiB")
		}
	case "auth":
		if len(a.AccountIDs) == 0 || len(a.AccountIDs) > 1024 {
			return fmt.Errorf("密码验证需要 1–1024 个账户")
		}
		for _, id := range a.AccountIDs {
			if !identifier.MatchString(id) {
				return fmt.Errorf("无效账户 ID")
			}
		}
	default:
		return fmt.Errorf("无效访问动作: %s", a.Type)
	}
	return nil
}

func (c *preparedCondition) prepare(names []string, active bool, expanded *int) error {
	if len(c.Values) == 0 {
		return fmt.Errorf("条件至少需要一个值")
	}
	if c.Kind != "path" && c.Operator != "" && c.Operator != "in" {
		return fmt.Errorf("无效条件操作符")
	}
	var refs []string
	if active && c.Kind == "ip" {
		c.networks = make([]netip.Prefix, 0, len(c.Values))
	}
	for _, v := range c.Values {
		if len(v) > 4096 || !utf8.ValidString(v) || strings.ContainsAny(v, "\x00\r\n") {
			return fmt.Errorf("条件值无效或过长")
		}
		switch c.Kind {
		case "ip":
			prefix, err := parseNetwork(v)
			if err != nil {
				return fmt.Errorf("无效 IP/CIDR: %s", v)
			}
			if active {
				c.networks = append(c.networks, prefix)
			}
		case "country":
			v = strings.ToUpper(v)
			if len(v) != 2 || v[0] < 'A' || v[0] > 'Z' || v[1] < 'A' || v[1] > 'Z' {
				return fmt.Errorf("无效国家代码: %s", v)
			}
		case "path":
			if (c.Operator != "exact" && c.Operator != "prefix") || !strings.HasPrefix(v, "/") || strings.ContainsAny(v, "?#") {
				return fmt.Errorf("路径须以 / 开头且操作符为 exact 或 prefix")
			}
		case "extension":
			if !extension.MatchString(v) {
				return fmt.Errorf("无效文件后缀: %s", v)
			}
		case "referer":
			pattern, err := refererPattern(v)
			if err != nil {
				return err
			}
			if !active {
				continue
			}
			if v == "server_names" {
				for _, name := range names {
					if name == "server_names" {
						continue
					}
					expr, err := refererPattern(name)
					if err != nil {
						continue
					}
					if len(refs) >= MaxConditionValues-*expanded {
						return fmt.Errorf("展开后的 Referer 条件值过多")
					}
					refs = append(refs, name)
					c.patterns = append(c.patterns, expr)
				}
			} else {
				refs = append(refs, v)
				c.patterns = append(c.patterns, pattern)
			}
		default:
			return fmt.Errorf("无效条件类型: %s", c.Kind)
		}
	}
	if active && c.Kind == "referer" {
		*expanded += len(refs)
		if *expanded > MaxConditionValues {
			return fmt.Errorf("展开后的 Referer 条件值过多")
		}
		c.Values = refs
		c.regexes = make([]*regexp.Regexp, len(c.patterns))
		for i, pat := range c.patterns {
			if refs[i] == "blocked" || pat == "" {
				continue
			}
			re, err := regexp.Compile("(?i)" + pat)
			if err != nil {
				return fmt.Errorf("编译 Referer 规则失败: %w", err)
			}
			c.regexes[i] = re
		}
	}
	return nil
}

func parseNetwork(v string) (netip.Prefix, error) {
	if a, err := netip.ParseAddr(v); err == nil {
		a = a.Unmap()
		return netip.PrefixFrom(a, a.BitLen()), nil
	}
	p, err := netip.ParsePrefix(v)
	if err != nil {
		return netip.Prefix{}, err
	}
	return p.Masked(), nil
}

// refererPattern is shared by the preview and the native case-insensitive map.
func refererPattern(v string) (string, error) {
	if v == "server_names" {
		return "", nil
	}
	if v == "none" {
		return `\A\z`, nil
	}
	if v == "blocked" {
		return "", nil
	}
	host, suffix, _ := strings.Cut(v, "/")
	if !refererDomain.MatchString(host) {
		return "", fmt.Errorf("无效 Referer 域名: %s", v)
	}
	wildcard := strings.HasPrefix(host, "*.")
	host = strings.TrimPrefix(host, "*.")
	pattern := `\Ahttps?://`
	if wildcard {
		pattern += `(?:[^/:]+\.)?`
	}
	pattern += regexp.QuoteMeta(host) + `(?::[0-9]+)?`
	if suffix != "" {
		pattern += `/` + regexp.QuoteMeta(suffix)
	} else {
		pattern += `(?:/|\z)`
	}
	return pattern, nil
}
func effectiveStatus(a Action) int {
	if a.StatusCode == 0 {
		return 403
	}
	return a.StatusCode
}
