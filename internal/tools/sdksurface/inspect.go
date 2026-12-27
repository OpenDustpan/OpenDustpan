package sdksurface

import (
	"go/types"
	"path"
	"strings"
)

type closure struct {
	reached  map[*types.TypeName]bool
	packages map[string]bool
}

func (c closure) follow(_ string, obj *types.TypeName) {
	if obj.Pkg() == nil || !public(obj.Pkg().Path()) || c.reached[obj] {
		return
	}
	c.reached[obj] = true
	c.packages[qualify(obj.Pkg())] = true
	visit(c.follow).declaration(obj.Name(), obj)
}

func roots(packages []*types.Package) closure {
	// The entry point exports the store bundle. The runner and launcher
	// also consume the protocol directly across module boundaries, and the
	// runner consumes the packages for the runner only.
	c := closure{map[*types.TypeName]bool{}, map[string]bool{entry: true, protocol: true}}
	for _, p := range packages {
		if !isRoot(qualify(p)) {
			continue
		}
		c.packages[qualify(p)] = true
		for _, name := range p.Scope().Names() {
			if obj := p.Scope().Lookup(name); obj.Exported() {
				visit(c.follow).walk(name, obj.Type())
			}
		}
	}
	return c
}

// isRoot reports whether another module imports the package pkg directly.
func isRoot(pkg string) bool {
	return pkg == entry || pkg == protocol || strings.HasPrefix(pkg, runnerOnly)
}

type surface struct{ api, findings []byte }

func inspect(packages []*types.Package) surface {
	c := roots(packages)
	var api, findings []string
	for _, p := range packages {
		pkg := qualify(p)
		sdk, problem := c.classify(pkg)
		if problem != "" {
			findings = append(findings, problem)
		}
		for _, name := range p.Scope().Names() {
			obj := p.Scope().Lookup(name)
			if !obj.Exported() {
				continue
			}
			api = append(api, snapshot(obj)...)
			findings = append(findings, leaks(pkg, obj)...)
			if t, ok := obj.(*types.TypeName); ok && sdk && !c.reached[t] && !isError(t.Type()) {
				findings = append(findings, pkg+": "+name+" is not reachable")
			}
		}
	}
	return surface{lines(api), lines(findings)}
}

func isError(t types.Type) bool {
	iface, ok := types.Universe.Lookup("error").Type().Underlying().(*types.Interface)
	return ok && (types.Implements(t, iface) || types.Implements(types.NewPointer(t), iface))
}

func leaks(pkg string, obj types.Object) []string {
	var found []string
	check := visit(func(name string, t *types.TypeName) {
		if t.Pkg() != nil && internal(t.Pkg().Path()) {
			found = append(found, pkg+": "+name+" names "+qualify(t.Pkg())+"."+t.Name())
		}
	})
	check.declaration(obj.Name(), obj)
	return found
}

func snapshot(obj types.Object) []string {
	s := signature(obj)
	if c, ok := obj.(*types.Const); ok {
		s += " = " + c.Val().ExactString()
	}
	result := []string{s}
	if _, ok := obj.(*types.TypeName); ok {
		if t, ok := obj.Type().(*types.Named); ok {
			for m := range t.Methods() {
				if m.Exported() {
					result = append(result, types.ObjectString(m, qualify))
				}
			}
		}
	}
	return result
}

func (c closure) classify(pkg string) (bool, string) {
	if strings.HasSuffix(pkg, "test") && path.Dir(pkg) != "pkg" {
		if !c.packages[path.Dir(pkg)] {
			return false, pkg + ": suite parent is outside the SDK"
		}
		return true, ""
	}
	if !c.packages[pkg] {
		return false, pkg + ": no type is reachable from pkg/dustpan or a store port"
	}
	return true, ""
}

// Omit private storage from the snapshot. Keep embedded fields because
// they can promote methods into the public method set.
func signature(obj types.Object) string {
	text := types.ObjectString(obj, qualify)
	if _, ok := obj.(*types.TypeName); !ok {
		return text
	}
	named, ok := obj.Type().(*types.Named)
	if !ok {
		return text
	}
	st, ok := named.Underlying().(*types.Struct)
	if !ok {
		return text
	}
	var fields []*types.Var
	var tags []string
	for i := range st.NumFields() {
		f := st.Field(i)
		if f.Exported() || f.Embedded() {
			fields = append(fields, f)
			tags = append(tags, st.Tag(i))
		}
	}
	return strings.TrimSuffix(
		text,
		types.TypeString(st, qualify),
	) + types.TypeString(
		types.NewStruct(fields, tags),
		qualify,
	)
}
