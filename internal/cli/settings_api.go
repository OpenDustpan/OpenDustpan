package cli

import (
	"regexp"
	"strings"
	"sync/atomic"

	"opendustpan.org/opendustpan/internal/egress/providernet"
	"opendustpan.org/opendustpan/pkg/access"
	"opendustpan.org/opendustpan/pkg/backup"
	"opendustpan.org/opendustpan/pkg/egress/plainconn"
	"opendustpan.org/opendustpan/pkg/ipallow"
	"opendustpan.org/opendustpan/pkg/localuser"
	"opendustpan.org/opendustpan/pkg/mfa"
	"opendustpan.org/opendustpan/pkg/principal"
	"opendustpan.org/opendustpan/pkg/session"
	"opendustpan.org/opendustpan/pkg/setting"
	"opendustpan.org/opendustpan/pkg/tempadmin"
)

// brandingPresetKey is the key of the branding preset in the settings
// resource and in the configuration file.
const brandingPresetKey = "branding.preset"

// brandingPresetPattern is the form of the name of a preset: lower-case
// letters, digits and hyphens, at most 32 characters.
var brandingPresetPattern = regexp.MustCompile(`^[a-z0-9][a-z0-9-]{0,31}$`)

// brandingPresetError is the reason that the API gives for a name that is not a
// preset name. It holds no value.
type brandingPresetError struct{}

func (brandingPresetError) Error() string {
	return "a preset name has lower-case letters, digits and hyphens, and at most 32 characters"
}

// SettingDeclarations answers the declarations of the settings resource of
// the installation: each serve setting that the configuration file can set,
// and the settings that the database layer can hold.
//
// A serve setting is static only: a flag, a variable or the file sets it, and
// a change takes effect at the next start. A change through the API answers a
// conflict for it. A serve setting whose file key a database declaration
// already declares is not declared again: that declaration gives the key its
// static layer, so a flag, a variable or the file can lock it.
func SettingDeclarations() []setting.Declaration {
	var out []setting.Declaration

	held := localuser.SettingDeclarations()
	held = append(held, mfa.SettingDeclarations()...)
	held = append(held, session.SettingDeclarations()...)
	held = append(held, access.SettingDeclarations()...)
	held = append(held, ipallow.SettingDeclarations()...)
	held = append(held, plainconn.SettingDeclarations()...)
	held = append(held, providernet.SettingDeclarations()...)
	held = append(held, principal.RemovalAlertSettingDeclarations()...)
	held = append(held, principal.FullSyncSettingDeclarations()...)
	held = append(held, principal.BreakGlassTestSettingDeclarations()...)
	held = append(held, tempadmin.SessionLimitSettingDeclarations()...)
	held = append(held, backup.RestoreAccessSettingDeclarations()...)
	held = append(held, brandingPresetDeclaration(), setting.FreshAuthEnabledDeclaration())

	declared := make(map[string]bool, len(held))
	for i := range held {
		d := &held[i]
		if d.Database {
			declared[d.Key] = true
		}
	}

	for _, s := range ServeSettings() {
		if s.File == "" || declared[s.File] {
			continue
		}

		out = append(out, setting.Declaration{
			Key: s.File, Level: setting.LevelInstallation, Kind: kindOf(s.Kind), Default: defaultOf(s),
			Secret: s.Sensitive, Database: false, StaticCredentialHost: s.StaticCredentialHost,
			Apply: setting.ApplyRestart, Check: nil, ReducesSecurity: reducesSecurityOf(s), Doc: docOf(s),
			Limit: 0,
		})
	}

	return append(out, held...)
}

// ValidBrandingPreset reports whether value is empty or has the form of the
// name of a preset.
func ValidBrandingPreset(value string) bool {
	return value == "" || brandingPresetPattern.MatchString(value)
}

// brandingPresetDeclaration returns the declaration of the branding preset,
// which the database layer holds.
func brandingPresetDeclaration() setting.Declaration {
	return setting.Declaration{
		Key: brandingPresetKey, Level: setting.LevelInstallation, Kind: setting.KindString, Default: "",
		Secret: false, Database: true, StaticCredentialHost: false, Apply: setting.ApplyLive, ReducesSecurity: nil,
		Check: func(value string) error {
			if !ValidBrandingPreset(value) {
				return brandingPresetError{}
			}

			return nil
		},
		Doc:   "The name of the branding preset of the installation. Empty means the standard palette.",
		Limit: 0,
	}
}

// kindOf converts the kind of a flag to the kind of a setting.
func kindOf(k Kind) setting.Kind {
	switch k {
	case KindBool:
		return setting.KindBool
	case KindInt:
		return setting.KindInt
	case KindString:
		return setting.KindString
	}

	return setting.KindString
}

// defaultOf answers the default that the resource shows: none for a sensitive
// setting.
func defaultOf(s *Setting) string {
	if s.Sensitive {
		return ""
	}

	return s.Default
}

// reducesSecurityOf answers the check of a weaker change for a setting that
// ReducesSecurity marks: a change of a bool to a value other than off. It answers nil
// for any other setting.
func reducesSecurityOf(s *Setting) func(old, next string) bool {
	if !s.ReducesSecurity {
		return nil
	}

	// Fail closed: any value other than "false" counts as on.
	return func(old, next string) bool { return old != next && next != valueFalse }
}

// docOf answers the one-line description of s for the resource: the help
// text of the flag, else the description of the variable.
func docOf(s *Setting) string {
	text := s.Help
	if text == "" {
		text = s.Doc
	}

	text = strings.Join(strings.Fields(text), " ")
	if text == "" {
		return "The setting " + s.Name() + "."
	}

	return text
}

// StaticLayer is the static layer of the settings resource: the resolved
// serve settings of this process. Replace swaps in the settings of a reload.
// It is safe for concurrent use.
type StaticLayer struct {
	values atomic.Pointer[staticValues]
}

// staticValues are the values of a StaticLayer. shown is what the resource can
// show. digest is what the digest of the resource reads: it holds the values
// that no check marked too, so that two processes with the same configuration
// have the same digest. It holds no sensitive value.
type staticValues struct {
	shown, digest map[string]setting.StaticValue
}

var _ setting.Static = (*StaticLayer)(nil)

// NewStaticLayer returns a layer for resolved.
func NewStaticLayer(resolved []Resolved) *StaticLayer {
	layer := &StaticLayer{values: atomic.Pointer[staticValues]{}}
	layer.Replace(resolved)

	return layer
}

// Replace swaps in the layer for resolved.
func (l *StaticLayer) Replace(resolved []Resolved) {
	live := liveDeclarations()
	values := &staticValues{
		shown:  make(map[string]setting.StaticValue, len(resolved)),
		digest: make(map[string]setting.StaticValue, len(resolved)),
	}

	for i := range resolved {
		r := &resolved[i]
		if r.Setting.File == "" || r.Source == SourceDefault {
			continue
		}

		shown, digest := r.Shown(), ""
		if r.Setting.Sensitive {
			// The layer never holds the text of a sensitive value.
			shown = ""
		}

		if r.value != nil {
			digest = *r.value
		}

		// The server reads a live setting from this layer, so it needs the
		// value. The check of the declaration, which each change through the API
		// passes too, decides whether the layer can hold it.
		if d, ok := live[r.Setting.File]; ok && r.value != nil && d.CheckValue(digest) == nil {
			shown = digest
		}

		value := setting.StaticValue{Source: sourceOf(r.Source), Value: shown, By: byOf(r)}
		values.shown[r.Setting.File] = value
		value.Value = digest
		values.digest[r.Setting.File] = value
	}

	l.values.Store(values)
}

// Lookup implements setting.Static.
func (l *StaticLayer) Lookup(key string) (setting.StaticValue, bool) {
	values := l.values.Load()
	if values == nil {
		return setting.StaticValue{Source: "", Value: "", By: ""}, false
	}

	value, ok := values.shown[key]

	return value, ok
}

// Digest answers the digest of the layer for registry. Only the hash of a value
// that no check marked leaves this function.
func (l *StaticLayer) Digest(registry *setting.Registry) string {
	return registry.Digest(digestLayer{layer: l})
}

// digestLayer is the static layer with the values for the digest.
type digestLayer struct{ layer *StaticLayer }

// Lookup implements setting.Static.
func (d digestLayer) Lookup(key string) (setting.StaticValue, bool) {
	values := d.layer.values.Load()
	if values == nil {
		return setting.StaticValue{Source: "", Value: "", By: ""}, false
	}

	value, ok := values.digest[key]

	return value, ok
}

// liveDeclarations answers the declarations of the installation that apply at
// once, by key: the server reads the static layer at each use of them.
func liveDeclarations() map[string]setting.Declaration {
	declared := SettingDeclarations()
	live := make(map[string]setting.Declaration, len(declared))

	for i := range declared {
		if declared[i].Level == setting.LevelInstallation && declared[i].Apply == setting.ApplyLive {
			live[declared[i].Key] = declared[i]
		}
	}

	return live
}

// sourceOf converts the layer of a resolved setting to a source.
func sourceOf(s Source) setting.Source {
	switch s {
	case SourceFlag:
		return setting.SourceFlag
	case SourceEnv:
		return setting.SourceEnv
	case SourceFile:
		return setting.SourceFile
	case SourceDefault:
		return setting.SourceDefault
	}

	return setting.SourceDefault
}

// byOf says which flag, variable or file key gave the value of r.
func byOf(r *Resolved) string {
	switch r.Source {
	case SourceFlag:
		return "the flag --" + r.Setting.Flag
	case SourceEnv:
		return "the environment variable " + r.Setting.Env
	case SourceFile:
		return "the key " + r.Setting.File + " of the configuration file"
	case SourceDefault:
		return "the default"
	default:
		return "the static layer"
	}
}

// TakesEffectNextStart is when a changed setting applies that the server reads
// only at its start.
const TakesEffectNextStart = "next start"

// takesEffect answers when a change of each setting in the configuration file
// applies, by the name of the setting. A setting that the settings API
// declares as live applies at once, because the server reads the static layer
// at each use: its text is empty, as in the entry of a change through the API.
func takesEffect() map[string]string {
	live := liveDeclarations()
	out := make(map[string]string, len(live))

	for _, s := range ServeSettings() {
		out[s.Name()] = TakesEffectNextStart
		if _, ok := live[s.File]; ok && s.File != "" {
			out[s.Name()] = ""
		}
	}

	return out
}
