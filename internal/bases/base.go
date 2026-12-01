package bases

import (
	"errors"
	"fmt"
	"strings"

	"gopkg.in/yaml.v3"
)

// ErrViewNotFound is returned (wrapped) when a base has no view with the
// requested name.
var ErrViewNotFound = errors.New("view not found")

// Base is a parsed .base file. Expressions are compiled lazily, so a broken
// expression only fails the views that use it.
type Base struct {
	filters  *filterNode
	formulas map[string]string
	display  map[string]string // property id -> displayName
	views    []view
}

type view struct {
	name, typ string
	filters   *filterNode
	order     []string
	sort      []sortKey
	limit     int
}

type sortKey struct {
	property string
	desc     bool
}

// filterNode is a leaf expression or an and/or/not group.
type filterNode struct {
	op   string // "", "and", "or" or "not"
	expr string
	kids []*filterNode
}

// ViewInfo describes one view of a base.
type ViewInfo struct {
	Name string
	Type string
}

// Parse reads the YAML of a .base file. Structural problems (wrong types,
// unknown filter groups) are reported here; expressions are checked when a
// view is queried.
func Parse(data []byte) (*Base, error) {
	var raw map[string]any
	if err := yaml.Unmarshal(data, &raw); err != nil {
		return nil, fmt.Errorf("invalid base YAML: %w", err)
	}
	b := &Base{formulas: map[string]string{}, display: map[string]string{}}
	var err error
	if b.filters, err = parseFilter(raw["filters"], "filters"); err != nil {
		return nil, err
	}
	if m, ok := raw["formulas"]; ok && m != nil {
		fm, ok := m.(map[string]any)
		if !ok {
			return nil, errors.New("formulas must be a map of name to expression")
		}
		for k, v := range fm {
			s, ok := v.(string)
			if !ok {
				s = render(normalize(v)) // a literal such as `1`: still a valid expression
			}
			b.formulas[k] = s
		}
	}
	if m, ok := raw["properties"]; ok && m != nil {
		pm, ok := m.(map[string]any)
		if !ok {
			return nil, errors.New("properties must be a map")
		}
		for id, v := range pm {
			if cfg, ok := v.(map[string]any); ok {
				if dn, ok := cfg["displayName"].(string); ok && dn != "" {
					b.display[id] = dn
				}
			}
		}
	}
	if m, ok := raw["views"]; ok && m != nil {
		list, ok := m.([]any)
		if !ok {
			return nil, errors.New("views must be a list")
		}
		for i, e := range list {
			v, err := parseView(e)
			if err != nil {
				return nil, fmt.Errorf("view #%d: %w", i+1, err)
			}
			b.views = append(b.views, v)
		}
	}
	return b, nil
}

func parseView(e any) (view, error) {
	m, ok := e.(map[string]any)
	if !ok {
		return view{}, errors.New("must be a map")
	}
	var v view
	v.typ, _ = m["type"].(string)
	v.name, _ = m["name"].(string)
	var err error
	if v.filters, err = parseFilter(m["filters"], "filters"); err != nil {
		return v, err
	}
	if o, ok := m["order"]; ok && o != nil {
		list, ok := o.([]any)
		if !ok {
			return v, errors.New("order must be a list of property names")
		}
		for _, p := range list {
			s, ok := p.(string)
			if !ok {
				return v, errors.New("order entries must be strings")
			}
			v.order = append(v.order, s)
		}
	}
	if s, ok := m["sort"]; ok && s != nil {
		list, ok := s.([]any)
		if !ok {
			return v, errors.New("sort must be a list")
		}
		for _, e := range list {
			sm, ok := e.(map[string]any)
			if !ok {
				return v, errors.New("sort entries must be maps with property and direction")
			}
			prop, _ := sm["property"].(string)
			if prop == "" {
				return v, errors.New("sort entry without a property")
			}
			k := sortKey{property: prop}
			switch strings.ToUpper(fmt.Sprint(sm["direction"])) {
			case "ASC", "<NIL>", "":
			case "DESC":
				k.desc = true
			default:
				return v, fmt.Errorf("sort direction %q is not ASC or DESC", sm["direction"])
			}
			v.sort = append(v.sort, k)
		}
	}
	if l, ok := m["limit"]; ok && l != nil {
		f, ok := normalize(l).(float64)
		if !ok || f < 0 || f != float64(int(f)) {
			return v, fmt.Errorf("limit %v is not a non-negative integer", l)
		}
		v.limit = int(f)
	}
	return v, nil
}

// parseFilter converts the YAML of a filters key: a string expression or a
// map with exactly one of and/or/not holding a list of filters.
func parseFilter(v any, where string) (*filterNode, error) {
	switch x := v.(type) {
	case nil:
		return nil, nil
	case string:
		return &filterNode{expr: x}, nil
	case map[string]any:
		if len(x) != 1 {
			return nil, fmt.Errorf("%s: a filter group needs exactly one of and, or, not", where)
		}
		for op, kids := range x {
			if op != "and" && op != "or" && op != "not" {
				return nil, fmt.Errorf("%s: unsupported filter group %q (use and, or, not)", where, op)
			}
			list, ok := kids.([]any)
			if !ok {
				return nil, fmt.Errorf("%s: %s must hold a list of filters", where, op)
			}
			n := &filterNode{op: op}
			for _, k := range list {
				c, err := parseFilter(k, where+"."+op)
				if err != nil {
					return nil, err
				}
				if c != nil {
					n.kids = append(n.kids, c)
				}
			}
			return n, nil
		}
	}
	return nil, fmt.Errorf("%s: unsupported filter construct %v (use an expression string or and/or/not)", where, v)
}

// Views lists the views in file order.
func (b *Base) Views() []ViewInfo {
	out := make([]ViewInfo, len(b.views))
	for i, v := range b.views {
		out[i] = ViewInfo{Name: v.name, Type: v.typ}
	}
	return out
}

// findView returns the named view, or the first one when name is empty.
func (b *Base) findView(name string) (*view, error) {
	if len(b.views) == 0 {
		return nil, fmt.Errorf("%w: the base has no views", ErrViewNotFound)
	}
	if name == "" {
		return &b.views[0], nil
	}
	for i := range b.views {
		if b.views[i].name == name {
			return &b.views[i], nil
		}
	}
	for i := range b.views {
		if strings.EqualFold(b.views[i].name, name) {
			return &b.views[i], nil
		}
	}
	return nil, fmt.Errorf("%w: %q", ErrViewNotFound, name)
}
