package provider

import (
	"encoding/json"
	"fmt"
	"math/big"
	"slices"
	"strings"
	"unicode"

	"github.com/hashicorp/terraform-plugin-framework/path"
	"github.com/hashicorp/terraform-plugin-go/tftypes"
	"github.com/open-conduit/cloud/packages/client-terraform/internal/client"
)

// The short form of a scope is the same here and in the API, but for the names:
// `pull_requests` here is `pullRequests` there. So it's turned from the one
// into the other by its shape, with nothing to add here for a new setting but
// its schema.

// specAttributes are the resource's attributes that make up the short form.
var specAttributes = []string{"name", "agents", "scripts", "triggers", "at_once", "budgets", "can_read", "can_file_issues_in"}

func camel(s string) string {
	parts := strings.Split(s, "_")
	for i, p := range parts[1:] {
		if p != "" {
			parts[i+1] = strings.ToUpper(p[:1]) + p[1:]
		}
	}
	return strings.Join(parts, "")
}

func snake(s string) string {
	var b strings.Builder
	for _, r := range s {
		if unicode.IsUpper(r) {
			b.WriteByte('_')
			r = unicode.ToLower(r)
		}
		b.WriteRune(r)
	}
	return b.String()
}

// spec is the short form as the API takes it. What isn't known yet is left out,
// and `unsure` has the keys of what it's in, as `path` joins them.
type spec struct {
	body   map[string]any
	unsure map[string]bool
}

func join(at []any) string { return fmt.Sprintf("%v", at) }

// specOf reads the short form from a plan, a state or a configuration.
func specOf(raw tftypes.Value) (spec, error) {
	out := spec{body: map[string]any{}, unsure: map[string]bool{}}
	var all map[string]tftypes.Value
	if err := raw.As(&all); err != nil {
		return out, err
	}
	for _, name := range specAttributes {
		v, ok := all[name]
		if !ok || (v.IsKnown() && v.IsNull()) {
			continue
		}
		at := []any{camel(name)}
		got, err := out.value(v, at, nil)
		if err != nil {
			return out, err
		}
		if got != nil {
			out.body[camel(name)] = got
		}
	}
	return out, nil
}

// value is v as JSON, or nil when it isn't known. `in` is the object it's in.
func (s *spec) value(v tftypes.Value, at, in []any) (any, error) {
	if !v.IsKnown() {
		s.unsure[join(in)] = true
		return nil, nil
	}
	switch t := v.Type().(type) {
	case tftypes.Object:
		var from map[string]tftypes.Value
		if err := v.As(&from); err != nil {
			return nil, err
		}
		out := map[string]any{}
		for name, one := range from {
			if one.IsKnown() && one.IsNull() {
				continue
			}
			got, err := s.value(one, append(slices.Clone(at), camel(name)), at)
			if err != nil {
				return nil, err
			}
			if got != nil {
				out[camel(name)] = got
			}
		}
		return out, nil
	case tftypes.Map:
		var from map[string]tftypes.Value
		if err := v.As(&from); err != nil {
			return nil, err
		}
		out := map[string]any{}
		for name, one := range from {
			// Its keys are somebody's own names.
			got, err := s.value(one, append(slices.Clone(at), name), in)
			if err != nil {
				return nil, err
			}
			if got != nil {
				out[name] = got
			}
		}
		return out, nil
	case tftypes.List, tftypes.Set:
		var from []tftypes.Value
		if err := v.As(&from); err != nil {
			return nil, err
		}
		out := []any{}
		for i, one := range from {
			got, err := s.value(one, append(slices.Clone(at), i), in)
			if err != nil {
				return nil, err
			}
			if got != nil {
				out = append(out, got)
			}
		}
		return out, nil
	default:
		switch {
		case t.Is(tftypes.String):
			var out string
			err := v.As(&out)
			return out, err
		case t.Is(tftypes.Bool):
			var out bool
			err := v.As(&out)
			return out, err
		case t.Is(tftypes.Number):
			var out *big.Float
			if err := v.As(&out); err != nil {
				return nil, err
			}
			return json.Number(out.Text('g', -1)), nil
		}
		return nil, fmt.Errorf("a scope has no %s", t)
	}
}

// valueOf is what the API has as a value of the schema's type: the other way.
func valueOf(have any, t tftypes.Type) (tftypes.Value, error) {
	if have == nil {
		return tftypes.NewValue(t, nil), nil
	}
	wrong := func() (tftypes.Value, error) {
		return tftypes.Value{}, fmt.Errorf("the API gave %T for a %s", have, t)
	}
	switch t := t.(type) {
	case tftypes.Object:
		from, ok := have.(map[string]any)
		if !ok {
			return wrong()
		}
		out := map[string]tftypes.Value{}
		for name, one := range t.AttributeTypes {
			v, err := valueOf(from[camel(name)], one)
			if err != nil {
				return v, err
			}
			out[name] = v
		}
		return tftypes.NewValue(t, out), nil
	case tftypes.Map:
		from, ok := have.(map[string]any)
		if !ok {
			return wrong()
		}
		out := map[string]tftypes.Value{}
		for name, one := range from {
			v, err := valueOf(one, t.ElementType)
			if err != nil {
				return v, err
			}
			out[name] = v
		}
		return tftypes.NewValue(t, out), nil
	case tftypes.List:
		return valuesOf(have, t, t.ElementType)
	case tftypes.Set:
		return valuesOf(have, t, t.ElementType)
	}
	switch v := have.(type) {
	case string:
		if t.Is(tftypes.String) {
			return tftypes.NewValue(t, v), nil
		}
	case bool:
		if t.Is(tftypes.Bool) {
			return tftypes.NewValue(t, v), nil
		}
	case json.Number:
		if n, ok := new(big.Float).SetPrec(512).SetString(v.String()); ok && t.Is(tftypes.Number) {
			return tftypes.NewValue(t, n), nil
		}
	}
	return wrong()
}

func valuesOf(have any, t, element tftypes.Type) (tftypes.Value, error) {
	from, ok := have.([]any)
	if !ok {
		return tftypes.Value{}, fmt.Errorf("the API gave %T for a %s", have, t)
	}
	out := []tftypes.Value{}
	for _, one := range from {
		v, err := valueOf(one, element)
		if err != nil {
			return v, err
		}
		out = append(out, v)
	}
	return tftypes.NewValue(t, out), nil
}

// withSpec is `into`, a whole resource, with the short form as the API has it.
// What reads the same as `into` had it stays as that wrote it.
func withSpec(into tftypes.Value, have map[string]any) (tftypes.Value, error) {
	var all map[string]tftypes.Value
	if err := into.As(&all); err != nil {
		return into, err
	}
	had, err := specOf(into)
	if err != nil {
		return into, err
	}
	object, ok := into.Type().(tftypes.Object)
	if !ok {
		return into, fmt.Errorf("a resource is an object, not a %s", into.Type())
	}
	for _, name := range specAttributes {
		key := camel(name)
		is := have[key]
		// The API gives a scope with no triggers an empty list of them, and
		// one with no agents an empty map.
		if had.body[key] == nil && isEmpty(is) {
			is = nil
		}
		same, err := alike(had.body[key], is)
		if err != nil {
			return into, err
		}
		if same {
			continue
		}
		if all[name], err = valueOf(is, object.AttributeTypes[name]); err != nil {
			return into, fmt.Errorf("%s: %w", name, err)
		}
	}
	return tftypes.NewValue(object, all), nil
}

func isEmpty(v any) bool {
	switch v := v.(type) {
	case []any:
		return len(v) == 0
	case map[string]any:
		return len(v) == 0
	}
	return false
}

func alike(a, b any) (bool, error) {
	if a == nil || b == nil {
		return a == nil && b == nil, nil
	}
	x, err := client.Canonical(map[string]any{"v": a})
	if err != nil {
		return false, err
	}
	y, err := client.Canonical(map[string]any{"v": b})
	return x == y, err
}

// sets are the lists whose order says nothing, which are sets here. A path
// stops at one, as an element of a set has no place in it: what's wrong with it
// says which it is.
var sets = []string{"may", "labels", "authors", "hosts", "tools", "posts_in", "hands_to", "addresses", "can_read", "can_file_issues_in"}

// pathOf is where in the configuration the API's path is.
func pathOf(at []any) path.Path {
	out := path.Empty()
	inMap := false
	for i, step := range at {
		switch v := step.(type) {
		case string:
			if inMap {
				out, inMap = out.AtMapKey(v), false
				continue
			}
			name := snake(v)
			if i == 0 {
				out = path.Root(name)
			} else {
				out = out.AtName(name)
			}
			if slices.Contains(sets, name) {
				return out
			}
			inMap = name == "agents" || name == "scripts" || name == "secrets"
		case float64:
			out = out.AtListIndex(int(v))
		}
	}
	return out
}

// isSure is whether a problem stands though part of the scope isn't known yet:
// it's about a value that is, and not about one that's missing.
func (s spec) isSure(at []any) bool {
	if len(s.unsure) == 0 {
		return true
	}
	if s.unsure[join(nil)] || len(at) < 2 {
		return false
	}
	// What's wrong with where a trigger watches goes by its agent's repositories.
	if at[0] == "triggers" && slices.Contains([]any{"issues", "pullRequests"}, at[len(at)-1]) {
		for in := range s.unsure {
			if strings.HasPrefix(in, "[agents ") {
				return false
			}
		}
	}
	// JSON has no whole numbers of its own.
	in := make([]any, 0, len(at))
	for _, v := range at {
		if n, ok := v.(float64); ok {
			v = int(n)
		}
		in = append(in, v)
	}
	for end := range in {
		if s.unsure[join(in[:end])] {
			last := in[len(in)-1]
			_, isIndex := last.(int)
			return isIndex && len(in) > 2 || in[len(in)-2] == "secrets" ||
				slices.Contains([]any{"model", "repository", "agent", "script", "calls", "channel"}, last)
		}
	}
	return true
}
