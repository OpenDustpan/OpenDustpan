package storetest

import (
	"context"
	"fmt"

	"opendustpan.org/opendustpan/pkg/audit"
	"opendustpan.org/opendustpan/pkg/ipallow"
	"opendustpan.org/opendustpan/pkg/namespace"
	"opendustpan.org/opendustpan/pkg/setting"
)

// namespaceListRegistry returns the registry of the namespace list setting.
func namespaceListRegistry() (*setting.Registry, error) {
	registry, err := setting.NewRegistry(ipallow.NamespaceSettingDeclarations())
	if err != nil {
		return nil, fmt.Errorf("registry of the namespace IP allowlist setting: %w", err)
	}

	return registry, nil
}

// IPAllowlistChange is one change of the list of a namespace: the namespace, the new
// list (the zero List deletes the value), the fence of the namespace and the
// audit entry of the change.
type IPAllowlistChange struct {
	Namespace namespace.Name
	List      ipallow.List
	Fence     namespace.Fence
	Entry     audit.Entry
}

// SetIPAllowlist applies c through st, the one write path of the list. The
// change uses the current revision of the scope and counts as fresh. It
// returns the errors of setting.Store.Update.
func SetIPAllowlist(ctx context.Context, st setting.Store, c IPAllowlistChange) error {
	ns, l, fence, e := c.Namespace, c.List, c.Fence, c.Entry

	registry, err := namespaceListRegistry()
	if err != nil {
		return err
	}

	scope := setting.NamespaceScope(ns)

	stored, err := st.Load(ctx, scope)
	if err != nil {
		return fmt.Errorf("load the namespace settings: %w", err)
	}

	edit := setting.Edit{Key: ipallow.SettingNamespace, Value: l.Encode(), Delete: false}
	if l.IsEmpty() {
		edit = setting.Edit{Key: ipallow.SettingNamespace, Value: "", Delete: true}
	}

	_, err = st.Update(ctx, scope, fence, setting.ChangeInput{
		Registry: registry, Static: nil, Patch: setting.Patch{edit}, Entry: e,
		IfMatch: stored.Revision, Fresh: setting.FreshStepPassed, AtMs: e.At.UnixMilli(), Guards: nil,
	})
	if err != nil {
		return fmt.Errorf("set the IP allowlist of namespace %q: %w", ns, err)
	}

	return nil
}
