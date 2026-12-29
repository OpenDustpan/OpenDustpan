package proxysessionsvc

import (
	"opendustpan.org/opendustpan/pkg/jobproxy"
	"opendustpan.org/opendustpan/pkg/profile"
)

// CheckProxyExports checks the declarations for all parsed rules of a unit.
// It does not open values or grant access to a profile.
func CheckProxyExports(sets []jobproxy.RuleSet, docs []*profile.Document) error {
	kinds := make(map[string]profile.ProxyType)
	if err := collectKinds(docs, kinds); err != nil {
		return err
	}

	for _, set := range sets {
		for i := range set.Rules {
			if !matchesExports(&set.Rules[i], kinds) {
				return jobproxy.ErrCredential
			}
		}
	}

	return nil
}

func collectKinds(docs []*profile.Document, kinds map[string]profile.ProxyType) error {
	for _, doc := range docs {
		exports, err := profile.ExportsFor(doc, profile.ConsumerJobProxy)
		if err != nil {
			return jobproxy.ErrCredential
		}

		proxy, ok := exports["proxy"].(map[string]profile.ProxyExport)
		if !ok {
			continue
		}

		for name := range proxy {
			if _, duplicate := kinds[name]; duplicate {
				kinds[name] = ""
				continue
			}

			kinds[name] = proxy[name].Type
		}
	}

	return nil
}

func matchesExports(rule *jobproxy.Rule, kinds map[string]profile.ProxyType) bool {
	if rule.Credential != "" {
		kind := kinds[rule.Credential]
		if kind != profile.ProxyHeader && kind != profile.ProxyBasic && kind != profile.ProxyQuery {
			return false
		}
	}

	if rule.ClientCertificate != "" && kinds[rule.ClientCertificate] != profile.ProxyClientCertificate {
		return false
	}

	return rule.ServerTrust == jobproxy.ServerTrustSystem || kinds[rule.ServerTrust] == profile.ProxyCA
}
