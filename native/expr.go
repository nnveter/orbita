package main

// Conditions of stages. The language is small on purpose: values, paths,
// comparisons, && || !, parentheses and a few functions. It has no loops and
// cannot change anything.
//
//	stages.check.json.count > 10 && success()
//	contains(event.name, ".csv") || params.force

import (
	"errors"
	"fmt"
	"reflect"
	"strconv"
	"strings"
	"unicode"
)

type exprEnv struct {
	look  func(path string) (any, error)
	calls map[string]func(args []any) (any, error)
}

type exprParser struct {
	toks []string
	pos  int
	env  exprEnv
	deep int
}

func exprTokens(s string) ([]string, error) {
	var out []string
	r := []rune(s)
	for i := 0; i < len(r); {
		c := r[i]
		switch {
		case unicode.IsSpace(c):
			i++
		case c == '"' || c == '\'':
			j := i + 1
			for j < len(r) && r[j] != c {
				j++
			}
			if j == len(r) {
				return nil, errors.New("не закрыта кавычка")
			}
			out = append(out, "\""+string(r[i+1:j]))
			i = j + 1
		case unicode.IsLetter(c) || c == '_':
			j := i
			for j < len(r) && (unicode.IsLetter(r[j]) || unicode.IsDigit(r[j]) || strings.ContainsRune("_-.", r[j])) {
				j++
			}
			out = append(out, string(r[i:j]))
			i = j
		case unicode.IsDigit(c) || c == '-' && i+1 < len(r) && unicode.IsDigit(r[i+1]):
			j := i + 1
			for j < len(r) && (unicode.IsDigit(r[j]) || r[j] == '.') {
				j++
			}
			out = append(out, string(r[i:j]))
			i = j
		default:
			if i+1 < len(r) {
				if two := string(r[i : i+2]); strings.Contains("== != <= >= && ||", two) && two != "= " {
					out = append(out, two)
					i += 2
					continue
				}
			}
			if !strings.ContainsRune("<>!(),", c) {
				return nil, fmt.Errorf("недопустимый символ «%c»", c)
			}
			out = append(out, string(c))
			i++
		}
	}
	return out, nil
}

// evalExpr computes a condition of at most 1000 characters.
func evalExpr(s string, env exprEnv) (any, error) {
	if m := placeholder.FindStringSubmatch(s); m != nil && strings.TrimSpace(s) == m[0] {
		s = m[1]
	}
	if len(s) > 1000 {
		return nil, errors.New("условие длиннее 1000 символов")
	}
	toks, err := exprTokens(s)
	if err != nil {
		return nil, err
	}
	p := &exprParser{toks: toks, env: env}
	v, err := p.or()
	if err == nil && p.pos < len(p.toks) {
		err = fmt.Errorf("недопустимый фрагмент условия: %s", strings.TrimPrefix(p.toks[p.pos], "\""))
	}
	return v, err
}

func (p *exprParser) peek() string {
	if p.pos < len(p.toks) {
		return p.toks[p.pos]
	}
	return ""
}

func (p *exprParser) or() (any, error) {
	l, err := p.and()
	for err == nil && p.peek() == "||" {
		p.pos++
		var r any
		if r, err = p.and(); err == nil && !truth(l) {
			l = r
		}
	}
	return l, err
}

func (p *exprParser) and() (any, error) {
	l, err := p.not()
	for err == nil && p.peek() == "&&" {
		p.pos++
		var r any
		if r, err = p.not(); err == nil && truth(l) {
			l = r
		}
	}
	return l, err
}

func (p *exprParser) not() (any, error) {
	if p.deep++; p.deep > 50 {
		return nil, errors.New("условие слишком вложенное")
	}
	defer func() { p.deep-- }()
	if p.peek() == "!" {
		p.pos++
		v, err := p.not()
		return !truth(v), err
	}
	l, err := p.atom()
	if err != nil {
		return nil, err
	}
	op := p.peek()
	switch op {
	case "==", "!=", "<", "<=", ">", ">=":
		p.pos++
		r, err := p.atom()
		if err != nil {
			return nil, err
		}
		return compare(l, r, op)
	}
	return l, nil
}

func (p *exprParser) atom() (any, error) {
	t := p.peek()
	p.pos++
	switch {
	case t == "":
		return nil, errors.New("условие не закончено")
	case t[0] == '"':
		return t[1:], nil
	case t == "(":
		v, err := p.or()
		if err == nil && p.peek() != ")" {
			err = errors.New("не хватает закрывающей скобки")
		}
		p.pos++
		return v, err
	case t == "true":
		return true, nil
	case t == "false":
		return false, nil
	case t == "null":
		return nil, nil
	case unicode.IsDigit(rune(t[0])) || t[0] == '-':
		f, err := strconv.ParseFloat(t, 64)
		if err != nil {
			return nil, errors.New("некорректное число " + t)
		}
		return f, nil
	case !unicode.IsLetter([]rune(t)[0]) && t[0] != '_':
		return nil, errors.New("неожиданное «" + t + "»")
	}
	if p.peek() == "(" {
		f := p.env.calls[t]
		if f == nil {
			return nil, errors.New("неизвестная функция " + t)
		}
		p.pos++
		var args []any
		for p.peek() != ")" {
			if len(args) > 0 {
				if p.peek() != "," {
					return nil, errors.New("ожидается запятая или скобка")
				}
				p.pos++
			}
			v, err := p.or()
			if err != nil {
				return nil, err
			}
			args = append(args, v)
		}
		p.pos++
		return f(args)
	}
	return p.env.look(t)
}

func truth(v any) bool {
	switch x := v.(type) {
	case nil:
		return false
	case bool:
		return x
	case string:
		return x != "" && !strings.EqualFold(x, "false") && x != "0"
	case []any:
		return len(x) > 0
	case map[string]any:
		return len(x) > 0
	}
	f, _ := asNumber(v)
	return f != 0
}

func compare(a, b any, op string) (any, error) {
	x, okX := asNumber(a)
	y, okY := asNumber(b)
	if okX && okY {
		switch op {
		case "==":
			return x == y, nil
		case "!=":
			return x != y, nil
		case "<":
			return x < y, nil
		case "<=":
			return x <= y, nil
		case ">":
			return x > y, nil
		}
		return x >= y, nil
	}
	switch op {
	case "==", "!=":
		same := reflect.DeepEqual(a, b)
		if a != nil && b != nil && !same {
			same = plainText(a) == plainText(b)
		}
		return same == (op == "=="), nil
	}
	s, okS := a.(string)
	t, okT := b.(string)
	if !okS || !okT {
		return nil, errors.New("больше и меньше сравнивают числа или строки")
	}
	c := strings.Compare(s, t)
	return op == "<" && c < 0 || op == "<=" && c <= 0 || op == ">" && c > 0 || op == ">=" && c >= 0, nil
}

// exprCalls are the functions of every condition.
func exprCalls() map[string]func([]any) (any, error) {
	two := func(f func(a, b string) bool) func([]any) (any, error) {
		return func(args []any) (any, error) {
			if len(args) != 2 {
				return nil, errors.New("функции нужны два значения")
			}
			return f(plainText(args[0]), plainText(args[1])), nil
		}
	}
	return map[string]func([]any) (any, error){
		"contains": func(args []any) (any, error) {
			if len(args) != 2 {
				return nil, errors.New("contains(где, что)")
			}
			if list, ok := args[0].([]any); ok {
				for _, x := range list {
					if plainText(x) == plainText(args[1]) {
						return true, nil
					}
				}
				return false, nil
			}
			return strings.Contains(plainText(args[0]), plainText(args[1])), nil
		},
		"starts": two(strings.HasPrefix),
		"ends":   two(strings.HasSuffix),
		"length": func(args []any) (any, error) {
			if len(args) != 1 {
				return nil, errors.New("length(значение)")
			}
			switch x := args[0].(type) {
			case nil:
				return 0.0, nil
			case []any:
				return float64(len(x)), nil
			case map[string]any:
				return float64(len(x)), nil
			}
			return float64(len([]rune(plainText(args[0])))), nil
		},
	}
}
