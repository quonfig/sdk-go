package quonfig

import (
	"strings"

	evalcore "github.com/quonfig/sdk-go/v2/evalcore"
)

// NamedContext is a named context providing key-value data about a user, team, device, etc.
type NamedContext struct {
	Name string
	Data map[string]interface{}
}

// ContextSet is a set of named contexts used for config evaluation.
type ContextSet struct {
	data map[string]*NamedContext
}

// NewContextSet creates a new empty ContextSet.
func NewContextSet() *ContextSet {
	return &ContextSet{
		data: make(map[string]*NamedContext),
	}
}

// WithNamedContextValues adds or replaces a named context with the given values, returning the ContextSet for chaining.
func (cs *ContextSet) WithNamedContextValues(name string, values map[string]interface{}) *ContextSet {
	if cs.data == nil {
		cs.data = make(map[string]*NamedContext)
	}
	cs.data[name] = &NamedContext{
		Name: name,
		Data: values,
	}
	return cs
}

// SetNamedContext adds or replaces a named context.
func (cs *ContextSet) SetNamedContext(nc *NamedContext) {
	if cs.data == nil {
		cs.data = make(map[string]*NamedContext)
	}
	cs.data[nc.Name] = nc
}

// GetContextValue looks up a value by dotted property name.
// The part before the first dot is the context name; the part after is the key within that context.
// If there is no dot, the unnamed ("") context is searched.
func (cs *ContextSet) GetContextValue(propertyName string) (interface{}, bool) {
	contextName, key := splitAtFirstDot(propertyName)
	if nc, ok := cs.data[contextName]; ok {
		val, exists := nc.Data[key]
		return val, exists
	}
	return nil, false
}

// Merge returns a new ContextSet that combines all provided context sets.
// Later sets take precedence over earlier ones for the same context name.
func Merge(sets ...*ContextSet) *ContextSet {
	result := NewContextSet()
	for _, cs := range sets {
		if cs == nil {
			continue
		}
		for name, nc := range cs.data {
			result.data[name] = nc
		}
	}
	return result
}

// layeredContext reads two context sets as Merge(under, over) would, without
// building the merged set: a named context in over replaces the whole named
// context of the same name in under. Either may be nil.
type layeredContext struct {
	under *ContextSet
	over  *ContextSet
}

// GetContextValue looks up a dotted property name exactly like
// Merge(under, over).GetContextValue.
func (l layeredContext) GetContextValue(propertyName string) (interface{}, bool) {
	contextName, key := splitAtFirstDot(propertyName)
	if l.over != nil {
		if nc, ok := l.over.data[contextName]; ok {
			val, exists := nc.Data[key]
			return val, exists
		}
	}
	if l.under != nil {
		if nc, ok := l.under.data[contextName]; ok {
			val, exists := nc.Data[key]
			return val, exists
		}
	}
	return nil, false
}

// contextView returns a read-only view of the call context layered over the
// global context, equal to Merge(global, call) for every lookup. It allocates
// only when both layers hold contexts.
func contextView(global, call *ContextSet) evalcore.ContextValueGetter {
	switch {
	case call == nil || len(call.data) == 0:
		if global == nil {
			return evalcore.EmptyContext{}
		}
		return global
	case global == nil || len(global.data) == 0:
		return call
	default:
		return layeredContext{under: global, over: call}
	}
}

// splitAtFirstDot splits on the first "." and returns (before, after).
// If no dot is found, returns ("", input).
func splitAtFirstDot(input string) (string, string) {
	if i := strings.IndexByte(input, '.'); i >= 0 {
		return input[:i], input[i+1:]
	}
	return "", input
}
