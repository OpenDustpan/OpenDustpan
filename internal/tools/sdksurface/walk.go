package sdksurface

import "go/types"

// A walk stops at a named type. The caller decides whether to follow its
// declaration (port closure) or report the reference (signature check).
type visit func(string, *types.TypeName)

func (v visit) declaration(name string, obj types.Object) {
	switch t := obj.Type().(type) {
	case *types.Named:
		if _, ok := obj.(*types.TypeName); ok {
			v.params(name, t.TypeParams())
			v.walk(name, t.Underlying())
			for m := range t.Methods() {
				if m.Exported() {
					v.walk(name+"."+m.Name(), m.Type())
				}
			}
			return
		}
	case *types.Alias:
		if _, ok := obj.(*types.TypeName); ok {
			v.params(name, t.TypeParams())
			v.walk(name, t.Rhs())
			return
		}
	default:
	}
	v.walk(name, obj.Type())
}

func (v visit) params(name string, list *types.TypeParamList) {
	for p := range list.TypeParams() {
		v.walk(name, p.Constraint())
	}
}

func (v visit) walk(name string, t types.Type) {
	switch x := t.(type) {
	case interface {
		Obj() *types.TypeName
		TypeArgs() *types.TypeList
	}:
		v(name, x.Obj())
		for arg := range x.TypeArgs().Types() {
			v.walk(name, arg)
		}
	case *types.Map:
		v.walk(name, x.Key())
		v.walk(name, x.Elem())
	case interface{ Elem() types.Type }:
		v.walk(name, x.Elem())
	case *types.Signature:
		v.params(name, x.TypeParams())
		v.walk(name, x.Params())
		v.walk(name, x.Results())
	case *types.Tuple:
		for item := range x.Variables() {
			v.walk(name, item.Type())
		}
	default:
		v.composite(name, t)
	}
}

func (v visit) composite(name string, t types.Type) {
	switch x := t.(type) {
	case *types.Struct:
		for f := range x.Fields() {
			if f.Exported() || f.Embedded() {
				v.walk(name+"."+f.Name(), f.Type())
			}
		}
	case *types.Interface:
		for m := range x.ExplicitMethods() {
			v.walk(name+"."+m.Name(), m.Type())
		}
		for e := range x.EmbeddedTypes() {
			v.walk(name, e)
		}
	case *types.Union:
		for term := range x.Terms() {
			v.walk(name, term.Type())
		}
	default: // Basic types and type parameters have no children here.
	}
}
