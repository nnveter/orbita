package main

// Parameters of templates and sets of values for many runs.

import (
	"errors"
	"fmt"
	"math"
	"slices"
	"strconv"
	"strings"

	"gopkg.in/yaml.v3"
)

func asNumber(v any) (float64, bool) {
	switch x := v.(type) {
	case int:
		return float64(x), true
	case int64:
		return float64(x), true
	case uint64:
		return float64(x), true
	case float64:
		return x, !math.IsNaN(x) && !math.IsInf(x, 0)
	case string:
		f, err := strconv.ParseFloat(strings.ReplaceAll(strings.TrimSpace(x), ",", "."), 64)
		return f, err == nil && !math.IsNaN(f) && !math.IsInf(f, 0)
	}
	return 0, false
}

// number keeps whole values whole, so 3 does not become 3.0.
func number(f float64) any {
	if f == math.Trunc(f) && math.Abs(f) < 1<<53 {
		return int64(f)
	}
	return f
}

func (p Param) title() string {
	if p.Title != "" {
		return p.Title
	}
	return p.Name
}

// value checks one answer and turns it into the type of the parameter.
func (p Param) value(v any) (any, error) {
	inside := func(f float64) error {
		if p.Min != nil && f < *p.Min {
			return fmt.Errorf("значение меньше %s", plainText(*p.Min))
		}
		if p.Max != nil && f > *p.Max {
			return fmt.Errorf("значение больше %s", plainText(*p.Max))
		}
		if p.Integer && f != math.Trunc(f) {
			return errors.New("ожидается целое число")
		}
		return nil
	}
	allowed := func(s string) error {
		if len(p.Options) > 0 && !slices.Contains(p.Options, s) {
			return errors.New("допустимые значения: " + strings.Join(p.Options, ", "))
		}
		return nil
	}
	switch p.Type {
	case "", "string":
		s, ok := v.(string)
		if !ok {
			if _, num := asNumber(v); !num {
				return nil, errors.New("ожидается строка")
			}
			s = plainText(v)
		}
		if p.Max != nil && float64(len([]rune(s))) > *p.Max || len(s) > 32<<10 {
			return nil, errors.New("строка слишком длинная")
		}
		if p.Min != nil && float64(len([]rune(s))) < *p.Min {
			return nil, errors.New("строка слишком короткая")
		}
		if strings.ContainsRune(s, 0) {
			return nil, errors.New("недопустимый символ")
		}
		return s, allowed(s)
	case "number":
		f, ok := asNumber(v)
		if !ok {
			return nil, errors.New("ожидается число")
		}
		return number(f), inside(f)
	case "switch":
		switch x := v.(type) {
		case bool:
			return x, nil
		case string:
			if b, err := strconv.ParseBool(x); err == nil {
				return b, nil
			}
		}
		return nil, errors.New("ожидается true или false")
	case "range":
		m, ok := v.(map[string]any)
		if !ok {
			return nil, errors.New("ожидается диапазон: from, to, step")
		}
		out := map[string]any{}
		for k := range m {
			if k != "from" && k != "to" && k != "step" {
				return nil, errors.New("у диапазона есть from, to и step")
			}
		}
		var r RangeSpec
		for k, to := range map[string]*float64{"from": &r.From, "to": &r.To, "step": &r.Step} {
			if m[k] == nil {
				if k == "step" {
					continue
				}
				return nil, errors.New("укажите " + k)
			}
			f, ok := asNumber(m[k])
			if !ok {
				return nil, errors.New(k + ": ожидается число")
			}
			if k != "step" {
				if err := inside(f); err != nil {
					return nil, err
				}
			}
			*to, out[k] = f, number(f)
		}
		if _, err := r.count(); err != nil {
			return nil, err
		}
		return out, nil
	case "list":
		// With options it is a choice, else a list of values.
		if s, ok := v.(string); ok && len(p.Options) > 0 {
			return s, allowed(s)
		}
		var items []any
		switch x := v.(type) {
		case []any:
			items = x
		case string:
			for _, line := range strings.FieldsFunc(x, func(r rune) bool { return r == '\n' || r == ',' }) {
				if line = strings.TrimSpace(line); line != "" {
					items = append(items, line)
				}
			}
		default:
			return nil, errors.New("ожидается список")
		}
		if len(items) > limits().Queue {
			return nil, fmt.Errorf("в списке больше %d значений, это превышает предел очереди", limits().Queue)
		}
		for _, x := range items {
			switch x.(type) {
			case map[string]any, []any:
				return nil, errors.New("в списке допускаются строки и числа")
			}
			if err := allowed(plainText(x)); err != nil {
				return nil, err
			}
		}
		return items, nil
	case "file", "folder":
		s, ok := v.(string)
		if !ok || len(s) > 1200 {
			return nil, errors.New("выберите файл хранилища")
		}
		if p.Type == "folder" && s != "" && !strings.HasPrefix(s, "folder:") {
			s = "folder:" + s
		}
		return s, nil
	case "secret":
		s, ok := v.(string)
		if !ok {
			return nil, errors.New("выберите секрет")
		}
		return s, nil
	}
	return nil, errors.New("неизвестный тип параметра")
}

// paramError belongs to a question of the launch form.
type paramError struct{ Name, Text string }

func (e paramError) Error() string { return e.Text }

// answers checks all parameters of a run. Unknown names are mistakes.
func answers(params []Param, given map[string]any) (map[string]any, error) {
	out := map[string]any{}
	var errs specErrors
	known := map[string]bool{}
	for _, p := range params {
		known[p.Name] = true
		v, ok := given[p.Name]
		if s, text := v.(string); !ok || v == nil || text && s == "" {
			v = p.Default
			if v == nil {
				if p.Required || p.Type == "secret" || p.Type == "file" || p.Type == "folder" {
					if p.Required {
						errs = append(errs, specError{Field: "params." + p.Name, Text: "заполните «" + p.title() + "»"})
					}
				}
				switch p.Type {
				case "switch":
					v = false
				case "number", "range", "list":
					if p.Required {
						continue
					}
					out[p.Name] = nil
					continue
				default:
					out[p.Name] = ""
					continue
				}
			}
		}
		x, err := p.value(v)
		if err != nil {
			errs = append(errs, specError{Field: "params." + p.Name, Text: "«" + p.title() + "»: " + err.Error()})
			continue
		}
		out[p.Name] = x
	}
	for name := range given {
		if !known[name] {
			errs = append(errs, specError{Field: "params." + name, Text: "у шаблона нет параметра «" + clip(name, 60) + "»"})
		}
	}
	if len(errs) > 0 {
		return nil, errs
	}
	return out, nil
}

// samples are answers for checking a template without a run.
func samples(params []Param) map[string]any {
	out := map[string]any{}
	for _, p := range params {
		if p.Default != nil {
			if v, err := p.value(p.Default); err == nil {
				out[p.Name] = v
				continue
			}
		}
		one := 1.0
		if p.Min != nil {
			one = *p.Min
		}
		if p.Max != nil {
			one = min(one, *p.Max)
		}
		switch p.Type {
		case "number":
			out[p.Name] = number(one)
		case "range":
			out[p.Name] = map[string]any{"from": number(one), "to": number(one), "step": 1}
		case "switch":
			out[p.Name] = false
		case "list":
			if len(p.Options) > 0 {
				out[p.Name] = p.Options[0]
			} else {
				out[p.Name] = []any{"a", "b"}
			}
		case "file", "folder":
			out[p.Name] = "folder:sample"
		default:
			out[p.Name] = "sample"
			if p.Name == "repo" {
				out[p.Name] = "owner/name"
			}
			if len(p.Options) > 0 {
				out[p.Name] = p.Options[0]
			}
		}
	}
	return out
}

/* Many runs */

// count is the number of values, found without making them.
func (r RangeSpec) count() (int, error) {
	step := r.Step
	if step == 0 {
		step = 1
		if r.To < r.From {
			step = -1
		}
	}
	if (r.To-r.From)/step < 0 {
		return 0, errors.New("диапазон пуст: знак шага не соответствует границам")
	}
	n := math.Floor((r.To-r.From)/step+1e-9) + 1
	if !(n < 1e15) {
		return 0, errors.New("диапазон превышает допустимый размер")
	}
	return int(n), nil
}

func decimals(f float64) int {
	s := strconv.FormatFloat(f, 'f', -1, 64)
	if i := strings.IndexByte(s, '.'); i >= 0 {
		return len(s) - i - 1
	}
	return 0
}

// values lists the numbers with no more digits than the bounds have: 0.1
// added three times is 0.3.
func (r RangeSpec) values() []string {
	n, _ := r.count()
	step := r.Step
	if step == 0 {
		step = 1
		if r.To < r.From {
			step = -1
		}
	}
	d := max(decimals(r.From), decimals(step))
	out := make([]string, n)
	for i := range out {
		out[i] = strconv.FormatFloat(r.From+float64(i)*step, 'f', d, 64)
	}
	return out
}

// axis is one named parameter of a set of combinations.
type axis struct {
	name   string
	count  int
	values func() []string
}

// matrixAxes reads "name: [values]" and "name: {from, to, step}".
func matrixAxes(n *yaml.Node, at string) ([]axis, error) {
	if n.Kind != yaml.MappingNode || len(n.Content) == 0 {
		return nil, specErrors{{n.Line, at, "ожидаются именованные параметры со списками значений"}}
	}
	if len(n.Content)/2 > 20 {
		return nil, specErrors{{n.Line, at, "параметров в переборе — до 20"}}
	}
	var out []axis
	for i := 0; i+1 < len(n.Content); i += 2 {
		k, v := n.Content[i], n.Content[i+1]
		path := at + "." + k.Value
		if !paramName.MatchString(k.Value) {
			return nil, specErrors{{k.Line, path, "имя параметра — латинские буквы, цифры и _"}}
		}
		if slices.ContainsFunc(out, func(a axis) bool { return a.name == k.Value }) {
			return nil, specErrors{{k.Line, path, "параметр указан дважды"}}
		}
		switch v.Kind {
		case yaml.MappingNode:
			var r struct {
				RangeSpec
			}
			var errs specErrors
			for j := 0; j+1 < len(v.Content); j += 2 {
				f, ok := asNumber(v.Content[j+1].Value)
				if !ok {
					errs = append(errs, specError{v.Content[j+1].Line, path, "ожидается число"})
				}
				switch v.Content[j].Value {
				case "from":
					r.From = f
				case "to":
					r.To = f
				case "step":
					r.Step = f
				default:
					errs = append(errs, specError{v.Content[j].Line, path, "у диапазона есть from, to и step"})
				}
			}
			if child(v, "from") == nil || child(v, "to") == nil {
				errs = append(errs, specError{v.Line, path, "укажите from и to"})
			}
			if len(errs) > 0 {
				return nil, errs
			}
			c, err := r.count()
			if err != nil {
				return nil, specErrors{{v.Line, path, err.Error()}}
			}
			out = append(out, axis{k.Value, c, r.values})
		case yaml.SequenceNode:
			if len(v.Content) == 0 {
				return nil, specErrors{{v.Line, path, "нет значений"}}
			}
			list := make([]string, len(v.Content))
			for j, c := range v.Content {
				if list[j] = c.Value; c.Kind != yaml.ScalarNode { // a list as a value
					b, err := nodeJSON(c)
					if err != nil {
						return nil, specErrors{{c.Line, path, "некорректное значение"}}
					}
					list[j] = string(b)
				}
				if strings.ContainsAny(list[j], "\t\n\r") {
					return nil, specErrors{{c.Line, path, "значение не может содержать табуляцию и перевод строки"}}
				}
			}
			out = append(out, axis{k.Value, len(list), func() []string { return list }})
		default:
			out = append(out, axis{k.Value, 1, func() []string { return []string{v.Value} }})
		}
	}
	return out, nil
}

// combinations multiplies the axes without making anything.
func combinations(axes []axis) int {
	n := 1
	for _, a := range axes {
		if a.count == 0 {
			return 0
		}
		if n > math.MaxInt32/a.count {
			return math.MaxInt32
		}
		n *= a.count
	}
	return n
}

// combination is the i-th set of values; the last axis changes fastest.
func combination(axes []axis, lists [][]string, i int) []string {
	out := make([]string, len(axes))
	for k := len(axes) - 1; k >= 0; k-- {
		out[k] = lists[k][i%len(lists[k])]
		i /= len(lists[k])
	}
	return out
}

// runLine is the input of a run made of several values, for {1} and {2}.
// tableRows reads a list of rows with the same names in each.
func tableRows(n *yaml.Node, at string) (columns []string, rows [][]string, err error) {
	if n.Kind != yaml.SequenceNode || len(n.Content) == 0 {
		return nil, nil, specErrors{{n.Line, at, "ожидается список строк с именованными значениями"}}
	}
	for i, r := range n.Content {
		path := fmt.Sprintf("%s[%d]", at, i)
		if r.Kind != yaml.MappingNode || len(r.Content) == 0 || len(r.Content)/2 > 20 {
			return nil, nil, specErrors{{r.Line, path, "ожидаются именованные значения, до 20"}}
		}
		vars := map[string]string{}
		for k := 0; k+1 < len(r.Content); k += 2 {
			name, v := r.Content[k], r.Content[k+1]
			var x any
			switch _, twice := vars[name.Value]; {
			case !paramName.MatchString(name.Value):
				return nil, nil, specErrors{{name.Line, path, "имя параметра — латинские буквы, цифры и _"}}
			case twice:
				return nil, nil, specErrors{{name.Line, path, "параметр указан дважды"}}
			case v.Kind != yaml.ScalarNode || v.Decode(&x) != nil:
				return nil, nil, specErrors{{v.Line, path + "." + name.Value, "ожидается одно значение"}}
			}
			vars[name.Value] = plainText(x)
			if i == 0 {
				columns = append(columns, name.Value)
			}
		}
		row := []string{}
		for _, c := range columns {
			v, ok := vars[c]
			if !ok {
				return nil, nil, specErrors{{r.Line, path, "нет значения " + c}}
			}
			row = append(row, v)
		}
		if len(vars) != len(columns) {
			return nil, nil, specErrors{{r.Line, path, "имена во всех строках должны совпадать"}}
		}
		rows = append(rows, row)
	}
	return columns, rows, nil
}

func runLine(values []string) string {
	sep := "; "
	for _, v := range values {
		if strings.Contains(v, ";") {
			sep = "\t"
		}
	}
	if len(values) == 1 {
		return values[0]
	}
	return strings.Join(values, sep)
}
