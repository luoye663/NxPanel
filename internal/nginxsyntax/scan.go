// Package nginxsyntax 为配置检查、参数编辑与导入扫描提供原文字节位置。
package nginxsyntax

import (
	"fmt"
	"strings"
)

// Token 的 End 不包含在区间内。普通词直接引用原文，只有含引号的词需要拼接。
type Token struct {
	Value      string
	Start, End int
	Kind       byte // 普通词为 0，其余为分隔符或注释起始符
}

func Scan(s string, visit func(Token) error) error {
	for i := 0; i < len(s); {
		c := s[i]
		if strings.IndexByte(" \t\r\n", c) >= 0 {
			i++
			continue
		}
		t := Token{Start: i}
		switch c {
		case '#':
			t.Kind = c
			for i < len(s) && s[i] != '\n' {
				i++
			}
		case '{', '}', ';':
			t.Kind = c
			i++
		default:
			var quote byte
			var word strings.Builder
			part := i
			for i < len(s) {
				c = s[i]
				if c == 0 {
					return fmt.Errorf("NUL in configuration")
				}
				// Nginx 的变量写法中也可能出现花括号，不能把它当作嵌套块。
				if quote == 0 && c == '$' && i+1 < len(s) && s[i+1] == '{' {
					j := i + 2
					for j < len(s) && (s[j] == '_' || s[j] >= '0' && s[j] <= '9' || s[j] >= 'A' && s[j] <= 'Z' || s[j] >= 'a' && s[j] <= 'z') {
						j++
					}
					if j > i+2 && j < len(s) && s[j] == '}' {
						i = j + 1
						continue
					}
				}
				if quote == 0 && strings.IndexByte(" \t\r\n{};#", c) >= 0 {
					break
				}
				if c == '\\' {
					// 保留原始转义，证书等路径校验仍能辨认不允许修改的路径。
					if i+1 == len(s) {
						return fmt.Errorf("trailing escape")
					}
					i += 2
					continue
				}
				if (quote == 0 && (c == '\'' || c == '"')) || c == quote {
					word.WriteString(s[part:i])
					if quote == 0 {
						quote = c
					} else {
						quote = 0
					}
					part = i + 1
				}
				i++
			}
			if quote != 0 {
				return fmt.Errorf("unterminated quote")
			}
			if part != t.Start {
				word.WriteString(s[part:i])
				t.Value = word.String()
			} else {
				t.Value = s[t.Start:i]
			}
		}
		t.End = i
		if t.Kind != 0 {
			t.Value = s[t.Start:i]
		}
		if err := visit(t); err != nil {
			return err
		}
	}
	return nil
}

// Walk 按原文顺序发出指令、块边界和独立注释。words 只在回调期间有效。
// 深度表示所在的父块，开闭括号的深度相同。
func Walk(s string, visit func(words []Token, end Token, depth int)) error {
	var words []Token
	depth := 0
	err := Scan(s, func(t Token) error {
		switch t.Kind {
		case 0:
			if len(words) >= 100000 {
				return fmt.Errorf("configuration token limit exceeded")
			}
			words = append(words, t)
			return nil
		case '#':
			if len(words) == 0 {
				visit(nil, t, depth)
			}
			return nil
		case '}':
			if depth == 0 {
				return fmt.Errorf("unexpected closing brace")
			}
			depth--
		}
		visit(words, t, depth)
		words = words[:0]
		if t.Kind == '{' {
			depth++
			if depth > 64 {
				return fmt.Errorf("configuration nesting exceeds limit")
			}
		}
		return nil
	})
	if err != nil {
		return err
	}
	if depth != 0 {
		return fmt.Errorf("unclosed block")
	}
	return nil
}
