package launcher

import (
	"errors"
	"fmt"
	"path"
	"regexp"
	"slices"
	"strings"

	"opendustpan.org/opendustpan/pkg/runner"
)

// ErrPodRefused reports a pod of an operation that the coordinator must not
// create, or an admitted pod that must get no handoff. Each error that wraps
// it is a *PodRefusalError with a code.
var ErrPodRefused = errors.New("the pod of the operation is refused")

// PodRefusalCode names one refusal of the pod of an operation. The coordinator
// sends it with the release reason operation-pod-refused, and the server
// writes it in the audit entry of the refused claim.
type PodRefusalCode string

// The refusal codes of the pod of an operation.
const (
	// RefusedSharedNamespace: shareProcessNamespace, hostNetwork, hostPID or
	// hostIPC.
	RefusedSharedNamespace PodRefusalCode = "shared-namespace"
	// RefusedHostPath: a hostPath volume.
	RefusedHostPath PodRefusalCode = "host-path"
	// RefusedPrivileged: a privileged container, privilege escalation, or a
	// container that can run as root.
	RefusedPrivileged PodRefusalCode = "privileged"
	// RefusedCapability: an added capability, or a container that does not
	// drop all capabilities.
	RefusedCapability PodRefusalCode = "capability"
	// RefusedVolume: a volume, a mount or a container that the pod of an
	// operation does not name, or a part that the cluster added and that
	// reaches a designed part.
	RefusedVolume PodRefusalCode = "volume"
	// RefusedPrivateVolume: the private volume of the helper, the token of
	// the pod, or an automatic service account token in the workload.
	RefusedPrivateVolume PodRefusalCode = "private-volume"
	// RefusedSecretsVolume: a secrets or handoff volume that is not in memory
	// with a size limit.
	RefusedSecretsVolume PodRefusalCode = "secrets-volume"
	// RefusedSameUser: the helper and the workload run as the same user.
	RefusedSameUser PodRefusalCode = "same-user"
	// RefusedImage: an image with no digest.
	RefusedImage PodRefusalCode = "image"
	// RefusedAdmittedMismatch: the admitted pod differs from the pod that the
	// coordinator built.
	RefusedAdmittedMismatch PodRefusalCode = "admitted-mismatch"
	// RefusedPreviewIdentity: an untrusted preview with no service account,
	// or with one that is not allowed for untrusted previews.
	RefusedPreviewIdentity PodRefusalCode = "preview-identity"
	// RefusedWorkspaceReuse: a checkout that is not a new emptyDir, or a
	// checkout that is not empty at the start.
	RefusedWorkspaceReuse PodRefusalCode = "workspace-reuse"
	// RefusedField: a field outside the fields that this file checks, for
	// example a lifecycle hook, a probe, a sysctl, hostUsers or the command
	// of the helper.
	RefusedField PodRefusalCode = "field"
)

// PodRefusalCodes returns each refusal code, in a fixed order.
func PodRefusalCodes() []PodRefusalCode {
	return []PodRefusalCode{
		RefusedSharedNamespace, RefusedHostPath, RefusedPrivileged, RefusedCapability, RefusedVolume,
		RefusedPrivateVolume, RefusedSecretsVolume, RefusedSameUser, RefusedImage, RefusedAdmittedMismatch,
		RefusedPreviewIdentity, RefusedWorkspaceReuse, RefusedField,
	}
}

// Valid reports whether c is one of PodRefusalCodes.
func (c PodRefusalCode) Valid() bool {
	return slices.Contains(PodRefusalCodes(), c)
}

// PodRefusalError is one refusal of the pod of an operation. Detail names the
// field, the container or the volume. It never holds a secret.
type PodRefusalError struct {
	Code   PodRefusalCode
	Detail string
}

func (r *PodRefusalError) Error() string {
	return fmt.Sprintf("%s (%s): %s", ErrPodRefused.Error(), r.Code, r.Detail)
}

// Unwrap returns ErrPodRefused.
func (r *PodRefusalError) Unwrap() error { return ErrPodRefused }

// refuse returns a *PodRefusalError.
func refuse(code PodRefusalCode, format string, args ...any) error {
	return &PodRefusalError{Code: code, Detail: fmt.Sprintf(format, args...)}
}

// RefusalCodeOf returns the code of the *PodRefusalError in err, and false when err
// holds none.
func RefusalCodeOf(err error) (PodRefusalCode, bool) {
	if r, ok := errors.AsType[*PodRefusalError](err); ok {
		return r.Code, true
	}

	return "", false
}

// The containers of the pod of an operation.
const (
	// ContainerHelper keeps the job session and the private files of the
	// claim. It runs the launcher and no user command.
	ContainerHelper = "helper"
	// ContainerWorkload runs all user code under the supervisor.
	ContainerWorkload = "workload"
	// ContainerCopy is the init container that copies the launcher binary to
	// the launcher volume.
	ContainerCopy = "copy"
)

// The volumes of the pod of an operation.
const (
	// VolumeCheckout is the disposable checkout, shared by the helper and the
	// workload.
	VolumeCheckout = "checkout"
	// VolumeSecrets holds the credentials of a step, in memory, for the
	// workload only.
	VolumeSecrets = "secrets"
	// VolumeHandoff holds the handoff socket, in memory. The helper writes it,
	// and the workload mounts it read-only.
	VolumeHandoff = "handoff"
	// VolumePrivate holds the private files of the helper, in memory.
	VolumePrivate = "private"
	// VolumeToken is the projected service account token of the pod, for the
	// handoff of the helper only.
	VolumeToken = "token"
	// VolumeHome is the temporary home of the workload.
	VolumeHome = "home"
	// VolumeLauncher holds the launcher binary for the workload.
	VolumeLauncher = "launcher"
)

// VolumeKind is the source of a volume.
type VolumeKind string

// The kinds of a volume that the pod of an operation knows. Any other kind
// is refused.
const (
	VolumeEmptyDir  VolumeKind = "emptyDir"
	VolumeProjected VolumeKind = "projected"
	VolumeHostPath  VolumeKind = "hostPath"
)

// MediumMemory is the medium of an emptyDir in memory.
const MediumMemory = "Memory"

// PodVolume is one volume of a pod.
type PodVolume struct {
	Name string
	Kind VolumeKind
	// Medium is the medium of an emptyDir: MediumMemory, or empty for the
	// disk of the node.
	Medium string
	// SizeLimit is the size limit of an emptyDir in bytes, or 0 for none.
	SizeLimit int64
}

// PodMount is one volume mount of a container.
type PodMount struct {
	Volume   string
	Path     string
	ReadOnly bool
}

// PodEnv is one environment variable of a container with a literal value. An
// environment variable that takes its value from another source (valueFrom)
// is a field that this type does not hold: the adapter puts it in
// PodTemplate.OtherFields, and the check refuses it.
type PodEnv struct {
	Name  string
	Value string
}

// PodContainer is one container of a pod, with the fields of its security
// context that the checks read.
type PodContainer struct {
	Name  string
	Image string
	// RunAsUser and RunAsGroup are the numeric user and group. Zero is root.
	RunAsUser    int64
	RunAsGroup   int64
	RunAsNonRoot bool
	Privileged   bool
	// AllowPrivilegeEscalation is true also when the container does not set
	// the field: Kubernetes then allows privilege escalation. The adapter
	// fills true for an unset field.
	AllowPrivilegeEscalation bool
	// AddCapabilities and DropCapabilities are the capabilities of the
	// security context.
	AddCapabilities  []string
	DropCapabilities []string
	Mounts           []PodMount
	// Env holds the environment variables of the container, in their order.
	Env []PodEnv
}

// PodTemplate is the pod of an operation as the coordinator fills it, or as
// the API server admitted it. It names no Kubernetes type, so that this
// package needs no Kubernetes client.
type PodTemplate struct {
	ShareProcessNamespace bool
	HostNetwork           bool
	HostPID               bool
	HostIPC               bool
	ServiceAccount        string
	// AutomountServiceAccountToken is true also when the pod does not set
	// the field: Kubernetes then mounts the token. The adapter fills true for
	// an unset field.
	AutomountServiceAccountToken bool
	// SeccompRuntimeDefault is true when the pod sets the seccomp profile
	// RuntimeDefault.
	SeccompRuntimeDefault bool
	// FSGroup and SupplementalGroups are the groups of the pod security
	// context. Zero FSGroup is none.
	FSGroup            int64
	SupplementalGroups []int64
	// OtherFields names each field that the template sets and that this type
	// does not hold, for example "spec.containers[helper].lifecycle". The
	// adapter fills it. A pod with any such field is refused.
	OtherFields         []string
	EphemeralContainers []PodContainer
	InitContainers      []PodContainer
	Containers          []PodContainer
	Volumes             []PodVolume
}

// OperationPod is a pod of an operation that passed every check of
// NewOperationPod. Its fields are unexported, so a value exists only after
// the checks. The zero value holds no pod.
type OperationPod struct {
	tmpl PodTemplate
}

// NewOperationPod checks t and returns the pod of an operation. It refuses,
// with a *PodRefusalError, a pod that:
//   - shares a namespace of the node or of its processes (RefusedSharedNamespace),
//   - has a hostPath volume (RefusedHostPath),
//   - has a checkout that is not an emptyDir (RefusedWorkspaceReuse),
//   - has a secrets, handoff or private volume that is not in memory with a
//     size limit (RefusedSecretsVolume),
//   - has a volume, a container or a mount that this file does not name
//     (RefusedVolume),
//   - mounts the private volume or the token in the workload, or mounts the
//     service account token automatically (RefusedPrivateVolume),
//   - has no RuntimeDefault seccomp profile, or a container that can be
//     root, is privileged, or can escalate (RefusedPrivileged), or keeps a capability (RefusedCapability),
//   - runs the helper and the workload as the same user (RefusedSameUser),
//   - has an image with no digest (RefusedImage),
//   - has an ephemeral container (RefusedVolume), sets a field that this type
//     does not hold, or has an environment variable with a name that is not
//     valid or that is there two times (RefusedField).
//
// The helper and the workload must also differ in group, and the pod sets no
// fsGroup and no supplementalGroups (RefusedSameUser).
func NewOperationPod(t *PodTemplate) (OperationPod, error) {
	if t == nil {
		return OperationPod{}, refuse(RefusedVolume, "no pod template")
	}

	if err := checkPod(t); err != nil {
		return OperationPod{}, err
	}

	return OperationPod{tmpl: clonePod(t)}, nil
}

// Template returns a copy of the checked pod, for the adapter that creates
// it. It returns ErrPodRefused for the zero OperationPod.
func (p *OperationPod) Template() (PodTemplate, error) {
	if len(p.tmpl.Containers) == 0 {
		return PodTemplate{}, refuse(RefusedVolume, "the operation pod holds no checked pod")
	}

	return clonePod(&p.tmpl), nil
}

// CheckAdmittedPod checks the pod that the API server admitted against want,
// before the handoff. A mutating admission can change the service account,
// add a container, a volume, a mount or an environment variable, or change a
// security context. check is the effective pod check of the pool.
//
// With runner.PodCheckDesigned, it ignores each part that the admission added
// and that leaves the designed parts as they are: a container, an init
// container, a volume, and a mount or an environment variable in a designed
// container. It refuses, with RefusedVolume, an added part that:
//   - mounts a designed volume, in any container,
//   - is a mount in a designed container that is not read-only, or that mounts
//     a volume that the design does not name and the admission did not add,
//   - is a mount in a designed container whose path is a designed mount path,
//     is inside one, or holds one,
//   - is an environment variable in a designed container with the name of a
//     designed environment variable,
//   - takes the name of a designed container or volume.
//
// It also refuses an ephemeral container. With runner.PodCheckStrict, or with
// any other value, it refuses each container, volume, mount and environment
// variable that the design does not name, with the codes that the strict
// check always had: RefusedVolume for an added container or volume,
// RefusedAdmittedMismatch for an added container with a designed name in
// another list or an added environment variable, and the code of the failed
// rule of NewOperationPod for an added mount.
//
// Then it returns a *PodRefusalError with RefusedAdmittedMismatch when the
// designed parts of admitted differ from want in any field that this file
// holds, and the refusal of NewOperationPod when they fail a check.
func CheckAdmittedPod(want *OperationPod, admitted *PodTemplate, check runner.PodCheck) error {
	// Defense in depth: for a zero want, the check of the service account and
	// the comparison below also refuse. This check stays so that a zero
	// OperationPod never counts as a checked pod. It does not rely on them.
	if want == nil || admitted == nil || len(want.tmpl.Containers) == 0 {
		return refuse(RefusedAdmittedMismatch, "no checked pod to compare")
	}

	if admitted.ServiceAccount != want.tmpl.ServiceAccount {
		return refuse(RefusedAdmittedMismatch, "the admitted pod runs as service account %q, not %q",
			admitted.ServiceAccount, want.tmpl.ServiceAccount)
	}

	d := newDesign(&want.tmpl, check)

	designed, err := d.parts(admitted)
	if err != nil {
		return err
	}

	// Defense in depth: parts refuses each added part that reaches a designed
	// part. This check stays so that a later change of parts that keeps or
	// drops an added part by mistake still refuses it. It reads the full
	// admitted pod and does not rely on parts. The strict check keeps each
	// designed container whole, so checkPod and samePod refuse each added
	// part there, with the codes that the strict check always had.
	if !d.refuseAdded {
		if err := checkAddedReach(&want.tmpl, admitted); err != nil {
			return err
		}
	}

	// Defense in depth: the comparison below refuses each change of a
	// checked field. This check stays so that an admitted pod passes the same
	// rules as a new pod, also when a later change of the comparison misses a
	// field. It does not rely on the comparison.
	if err := checkPod(&designed); err != nil {
		return err
	}

	if !samePod(&want.tmpl, &designed) {
		return refuse(RefusedAdmittedMismatch, "the admitted pod differs from the pod that the coordinator built")
	}

	return nil
}

// design holds the designed containers, volumes, mount paths and environment
// variables of a pod, and whether the check refuses a part that the cluster
// added.
type design struct {
	init       []PodContainer
	containers []PodContainer
	names      map[string]bool
	volumes    map[string]bool
	// paths holds the mount path of each mount of each designed container.
	paths []string
	// env holds the name of each environment variable of each designed
	// container.
	env map[string]bool
	// refuseAdded is true for the strict pod check, and for an empty or
	// unknown pod check: only the known default ignores added parts.
	refuseAdded bool
}

// newDesign returns the design of want for the pod check check.
func newDesign(want *PodTemplate, check runner.PodCheck) design {
	d := design{
		init: want.InitContainers, containers: want.Containers, names: map[string]bool{}, volumes: map[string]bool{},
		paths: nil, env: map[string]bool{},
		// Fail closed: only the known default ignores added parts. An empty or
		// an unknown pod check counts as strict.
		refuseAdded: check != runner.PodCheckDesigned,
	}

	for i := range want.Volumes {
		d.volumes[want.Volumes[i].Name] = true
	}

	all := slices.Concat(want.InitContainers, want.Containers)
	for i := range all {
		d.names[all[i].Name] = true

		for _, m := range all[i].Mounts {
			d.paths = append(d.paths, m.Path)
		}

		for _, e := range all[i].Env {
			d.env[e.Name] = true
		}
	}

	return d
}

// parts returns a copy of admitted with only the designed parts: the
// containers, the init containers and the volumes that the design names, and
// in each designed container only its designed mounts and environment
// variables. It refuses an added part when refuseAdded is true, and an added
// part that breaks a limit of CheckAdmittedPod. It keeps each ephemeral
// container, so that checkPod refuses it.
func (d *design) parts(admitted *PodTemplate) (PodTemplate, error) {
	out := clonePod(admitted)
	added := d.addedVolumes(out.Volumes)

	var err error

	// The containers come before the volumes, so that the strict check gives
	// the codes that it always had when the cluster adds more than one part.
	if out.InitContainers, err = d.keep(d.init, out.InitContainers, added); err != nil {
		return PodTemplate{}, err
	}

	if out.Containers, err = d.keep(d.containers, out.Containers, added); err != nil {
		return PodTemplate{}, err
	}

	if out.Volumes, err = d.splitVolumes(out.Volumes); err != nil {
		return PodTemplate{}, err
	}

	return out, nil
}

// addedVolumes returns the names of the volumes of vols that the design does
// not name. It refuses nothing: splitVolumes does.
func (d *design) addedVolumes(vols []PodVolume) map[string]bool {
	added := map[string]bool{}

	for i := range vols {
		if !d.volumes[vols[i].Name] {
			added[vols[i].Name] = true
		}
	}

	return added
}

// splitVolumes returns the designed volumes of vols. It refuses a second
// volume with a designed name, and, when refuseAdded is true, each added
// volume.
func (d *design) splitVolumes(vols []PodVolume) ([]PodVolume, error) {
	volumes := make([]PodVolume, 0, len(vols))
	seen := map[string]bool{}

	for i := range vols {
		v := &vols[i]

		switch {
		case d.volumes[v.Name] && seen[v.Name] && !d.refuseAdded:
			// Defense in depth: checkPod refuses a volume that is in the pod
			// two times too. This check stays so that an added volume with
			// the name of a designed volume is refused here, before any
			// mount of it counts as a designed mount. It does not rely on
			// checkPod. The strict check leaves the duplicate to checkPod,
			// so that it keeps the codes that it always had.
			return nil, refuse(RefusedVolume,
				"the admitted pod has an added volume with the name %q of a designed volume", v.Name)
		case d.volumes[v.Name]:
			volumes = append(volumes, *v)
		case d.refuseAdded:
			return nil, refuse(RefusedVolume,
				"the pod check %s refuses the volume %q, which the design does not name", runner.PodCheckStrict, v.Name)
		default:
			// The cluster added the volume, and the pod check is designed:
			// the check ignores it. A mount of it in a designed container
			// must pass checkAddedMount.
		}

		seen[v.Name] = true
	}

	return volumes, nil
}

// keep returns the containers of got whose name is in want, with only their
// designed mounts and environment variables. It checks each other container
// of got with checkAdded.
func (d *design) keep(want, got []PodContainer, added map[string]bool) ([]PodContainer, error) {
	out := make([]PodContainer, 0, len(want))

	for i := range got {
		c := &got[i]

		w := slices.IndexFunc(want, func(w PodContainer) bool { return w.Name == c.Name })
		if w < 0 {
			if err := d.checkAdded(c); err != nil {
				return nil, err
			}

			continue
		}

		if d.refuseAdded {
			// The strict check keeps the designed container whole: checkPod
			// and samePod refuse each added mount and environment variable.
			out = append(out, *c)

			continue
		}

		kept, err := d.trim(&want[w], c, added)
		if err != nil {
			return nil, err
		}

		out = append(out, kept)
	}

	return out, nil
}

// checkAdded checks a container that the design of its list does not name.
func (d *design) checkAdded(c *PodContainer) error {
	// An added container cannot take the name of a designed container, also
	// in another list of containers: a check by name, for example of the
	// evidence of termination, must find only the designed container.
	if d.names[c.Name] {
		// The strict check keeps the code that it always had.
		code := RefusedVolume
		if d.refuseAdded {
			code = RefusedAdmittedMismatch
		}

		return refuse(code, "the admitted pod has an added container with the name %q of a designed container",
			c.Name)
	}

	if d.refuseAdded {
		return refuse(RefusedVolume,
			"the pod check %s refuses the container %q, which the design does not name", runner.PodCheckStrict, c.Name)
	}

	// An added container cannot reach a designed volume: the secrets, the
	// handoff socket, the private files, the token or the checkout.
	for _, m := range c.Mounts {
		if d.volumes[m.Volume] {
			return refuse(RefusedVolume, "the added container %q mounts the designed volume %q",
				c.Name, m.Volume)
		}
	}

	return nil
}

// trim returns a copy of the admitted container got with only the mounts and
// the environment variables of the designed container want. It refuses an
// added mount or an added environment variable when refuseAdded is true, and
// one that breaks a limit of CheckAdmittedPod.
func (d *design) trim(want, got *PodContainer, added map[string]bool) (PodContainer, error) {
	out := *got
	out.Mounts = make([]PodMount, 0, len(want.Mounts))
	out.Env = make([]PodEnv, 0, len(want.Env))
	seen := map[string]bool{}

	for i := range got.Mounts {
		m := &got.Mounts[i]

		if d.volumes[m.Volume] {
			// Defense in depth: checkMounts refuses a mount of a volume that
			// the rules of the container do not give, or a second mount of a
			// volume, and checkAddedReach refuses both too. This check stays
			// so that a mount of a designed volume is never dropped as an
			// added mount. It does not rely on them.
			if !slices.ContainsFunc(want.Mounts, func(w PodMount) bool { return w.Volume == m.Volume }) ||
				seen[m.Volume] {
				return PodContainer{}, refuse(RefusedVolume,
					"the container %q has an added mount of the designed volume %q", got.Name, m.Volume)
			}

			seen[m.Volume] = true
			out.Mounts = append(out.Mounts, *m)

			continue
		}

		if err := d.checkAddedMount(got.Name, m, added); err != nil {
			return PodContainer{}, err
		}
	}

	names := map[string]bool{}

	for _, e := range got.Env {
		if slices.ContainsFunc(want.Env, func(w PodEnv) bool { return w.Name == e.Name }) && !names[e.Name] {
			names[e.Name] = true
			out.Env = append(out.Env, e)

			continue
		}

		if err := d.checkAddedEnv(got.Name, e.Name, want.Env); err != nil {
			return PodContainer{}, err
		}
	}

	return out, nil
}

// checkAddedMount checks a mount m in the designed container name that mounts
// no designed volume. added holds the volumes that the cluster added.
func (d *design) checkAddedMount(name string, m *PodMount, added map[string]bool) error {
	switch {
	// Defense in depth: with the strict pod check, keep does not call trim,
	// and splitVolumes refuses each added volume. This check stays so that a
	// strict check never accepts an added mount, also when a later change
	// calls trim for it. It does not rely on keep or splitVolumes.
	case d.refuseAdded:
		return refuse(RefusedVolume, "the pod check %s refuses the mount of the volume %q in the container %q",
			runner.PodCheckStrict, m.Volume, name)
	case !added[m.Volume]:
		return refuse(RefusedVolume,
			"the container %q mounts the volume %q, which the design does not name and the cluster did not add",
			name, m.Volume)
	case !m.ReadOnly:
		return refuse(RefusedVolume, "the container %q has an added mount of the volume %q that is not read-only",
			name, m.Volume)
	case !cleanPath(m.Path):
		return refuse(RefusedVolume, "the container %q mounts the volume %q at a path that is not clean", name,
			m.Volume)
	}

	for _, p := range d.paths {
		if pathsOverlap(m.Path, p) {
			return refuse(RefusedVolume,
				"the container %q has an added mount of the volume %q on the designed mount path %q",
				name, m.Volume, p)
		}
	}

	return nil
}

// checkAddedEnv checks an environment variable with the name env in the
// designed container name that the design of that container does not name,
// or that is there a second time. designed holds the designed environment
// variables of that container.
func (d *design) checkAddedEnv(name, env string, designed []PodEnv) error {
	switch {
	// Defense in depth: with the strict pod check, keep does not call trim,
	// and samePod refuses an added environment variable. This check stays so
	// that a strict check never accepts one, also when a later change calls
	// trim for it. It does not rely on keep or samePod.
	case d.refuseAdded:
		return refuse(RefusedVolume, "the pod check %s refuses an added environment variable in the container %q",
			runner.PodCheckStrict, name)
	case d.env[env]:
		return refuse(RefusedVolume,
			"the container %q has an added environment variable with the name %q of a designed environment variable",
			name, env)
	case !envName.MatchString(env):
		return refuse(RefusedVolume, "the container %q has an added environment variable with a name that is not valid",
			name)
	// Defense in depth: checkEnv refuses a designed value that names another
	// variable, and checkAddedReach refuses this too. This check stays so
	// that an added variable never changes a designed value through the
	// expansion of $(NAME), also when a later change of checkEnv accepts such
	// a value. It does not rely on checkEnv or checkAddedReach.
	case slices.ContainsFunc(designed, func(w PodEnv) bool { return strings.Contains(w.Value, "$("+env+")") }):
		return refuse(RefusedVolume,
			"the container %q has an added environment variable %q that a designed environment variable names",
			name, env)
	}

	return nil
}

// checkAddedReach checks the full admitted pod for an added part that reaches
// a designed part. It does not use the design type or parts. It refuses,
// with RefusedVolume:
//   - a mount of a designed volume, in any container, that the container
//     with the same name in want does not have, or that is there more times
//     than in want (the comparison of samePod checks the path and the access
//     of a designed mount),
//   - a mount of another volume in a container with a designed name that is
//     not read-only, that mounts a volume that admitted does not have, whose
//     path is not clean, or whose path overlaps a mount path of want,
//   - an environment variable in a container with a designed name whose name
//     is the name of an environment variable of want, more times than want
//     has it in that container, or whose name is not valid,
//   - a container with a designed name in another list of containers than in
//     want, or there a second time.
func checkAddedReach(want, admitted *PodTemplate) error {
	r := newReach(want, admitted)
	seen := map[string]bool{}

	lists := [][]PodContainer{admitted.InitContainers, admitted.Containers, admitted.EphemeralContainers}
	for list, cs := range lists {
		for i := range cs {
			if err := r.checkName(list, cs[i].Name, seen); err != nil {
				return err
			}

			if err := r.check(&cs[i]); err != nil {
				return err
			}
		}
	}

	return nil
}

// reachKey names a volume or an environment variable of one container.
type reachKey struct{ container, name string }

// reach holds what checkAddedReach counts from want, and the volumes of the
// admitted pod.
type reach struct {
	wantVolumes map[string]bool
	podVolumes  map[string]bool
	wantNames   map[string]bool
	// wantList holds the list of each designed container: 0 for the init
	// containers, 1 for the containers.
	wantList  map[string]int
	wantEnv   map[string]bool
	wantPaths []string
	// refs holds each name that a designed environment variable of a
	// container names with $(NAME), by container.
	refs map[reachKey]bool
	// mounts and envs count the designed mounts by container and volume, and
	// the designed environment variables by container and name. check
	// decreases them.
	mounts map[reachKey]int
	envs   map[reachKey]int
}

func newReach(want, admitted *PodTemplate) reach {
	r := reach{
		wantVolumes: map[string]bool{},
		podVolumes:  map[string]bool{},
		wantNames:   map[string]bool{},
		wantList:    map[string]int{},
		wantEnv:     map[string]bool{},
		wantPaths:   nil,
		refs:        map[reachKey]bool{},
		mounts:      map[reachKey]int{},
		envs:        map[reachKey]int{},
	}

	for i := range want.Volumes {
		r.wantVolumes[want.Volumes[i].Name] = true
	}

	for i := range admitted.Volumes {
		r.podVolumes[admitted.Volumes[i].Name] = true
	}

	for i := range want.InitContainers {
		r.wantList[want.InitContainers[i].Name] = 0
	}

	for i := range want.Containers {
		r.wantList[want.Containers[i].Name] = 1
	}

	all := slices.Concat(want.InitContainers, want.Containers)
	for i := range all {
		c := &all[i]
		r.wantNames[c.Name] = true

		for _, m := range c.Mounts {
			r.mounts[reachKey{c.Name, m.Volume}]++
			r.wantPaths = append(r.wantPaths, m.Path)
		}

		for _, e := range c.Env {
			r.envs[reachKey{c.Name, e.Name}]++
			r.wantEnv[e.Name] = true

			for _, m := range envRef.FindAllStringSubmatch(e.Value, -1) {
				r.refs[reachKey{c.Name, m[1]}] = true
			}
		}
	}

	return r
}

// checkName refuses a container with a designed name that is in another
// list of containers than in want, or that is there a second time. The
// counts of check then belong to the designed container only.
func (r *reach) checkName(list int, name string, seen map[string]bool) error {
	want, ok := r.wantList[name]

	switch {
	case !ok:
		return nil
	case want != list || seen[name]:
		return refuse(RefusedVolume,
			"the admitted pod has an added container with the name %q of a designed container", name)
	}

	seen[name] = true

	return nil
}

// check checks the mounts and the environment variables of one admitted
// container c.
func (r *reach) check(c *PodContainer) error {
	for i := range c.Mounts {
		if err := r.checkMount(c.Name, &c.Mounts[i]); err != nil {
			return err
		}
	}

	if !r.wantNames[c.Name] {
		return nil
	}

	for _, e := range c.Env {
		if err := r.checkEnv(c.Name, e.Name); err != nil {
			return err
		}
	}

	return nil
}

// checkMount checks one mount m of the admitted container name.
func (r *reach) checkMount(name string, m *PodMount) error {
	if r.wantVolumes[m.Volume] {
		k := reachKey{name, m.Volume}
		if r.mounts[k] == 0 {
			return refuse(RefusedVolume, "the container %q mounts the designed volume %q, which the design "+
				"does not give it there", name, m.Volume)
		}

		r.mounts[k]--

		return nil
	}

	if !r.wantNames[name] {
		return nil
	}

	if !m.ReadOnly || !r.podVolumes[m.Volume] || !cleanPath(m.Path) ||
		slices.ContainsFunc(r.wantPaths, func(p string) bool { return pathsOverlap(m.Path, p) }) {
		return refuse(RefusedVolume, "the container %q has an added mount of the volume %q that reaches "+
			"a designed part", name, m.Volume)
	}

	return nil
}

// checkEnv checks one environment variable env of the admitted container
// name, which has a designed name.
func (r *reach) checkEnv(name, env string) error {
	if !r.wantEnv[env] {
		if !envName.MatchString(env) {
			return refuse(RefusedVolume, "the container %q has an added environment variable with a name "+
				"that is not valid", name)
		}

		if r.refs[reachKey{name, env}] {
			return refuse(RefusedVolume, "the container %q has an added environment variable %q that a designed "+
				"environment variable names", name, env)
		}

		return nil
	}

	k := reachKey{name, env}
	if r.envs[k] == 0 {
		return refuse(RefusedVolume, "the container %q has an added environment variable with the name %q "+
			"of a designed environment variable", name, env)
	}

	r.envs[k]--

	return nil
}

// pathsOverlap reports whether the clean absolute paths a and b are the same
// path, or one is inside the other.
func pathsOverlap(a, b string) bool {
	under := func(x, y string) bool { return strings.HasPrefix(x, strings.TrimSuffix(y, "/")+"/") }

	return a == b || under(a, b) || under(b, a)
}

// cleanPath reports whether p is an absolute path in its clean form, with no
// "..".
func cleanPath(p string) bool {
	return path.IsAbs(p) && path.Clean(p) == p && !strings.Contains(p, "..")
}

// envRef matches a reference $(NAME) to another variable in the value of an
// environment variable. Kubernetes expands it from the variables before it.
var envRef = regexp.MustCompile(`\$\(([^)]*)\)`)

// envName matches the name of an environment variable that the check accepts:
// a letter or an underscore, then letters, digits, underscores, dots and
// hyphens, at most 256 characters.
var envName = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_.-]{0,255}$`)

// checkPod runs each check of NewOperationPod on t.
func checkPod(t *PodTemplate) error {
	switch {
	case t.ShareProcessNamespace:
		return refuse(RefusedSharedNamespace, "the pod sets shareProcessNamespace")
	case t.HostNetwork:
		return refuse(RefusedSharedNamespace, "the pod sets hostNetwork")
	case t.HostPID:
		return refuse(RefusedSharedNamespace, "the pod sets hostPID")
	case t.HostIPC:
		return refuse(RefusedSharedNamespace, "the pod sets hostIPC")
	case !t.SeccompRuntimeDefault:
		return refuse(RefusedPrivileged, "the pod does not set the seccomp profile RuntimeDefault")
	case t.AutomountServiceAccountToken:
		return refuse(RefusedPrivateVolume, "the pod mounts the service account token in each container")
	case t.ServiceAccount == "":
		return refuse(RefusedVolume, "the pod names no service account")
	case len(t.OtherFields) > 0:
		return refuse(RefusedField, "the pod sets the field %q", t.OtherFields[0])
	case len(t.EphemeralContainers) > 0:
		return refuse(RefusedVolume, "the pod has the ephemeral container %q", t.EphemeralContainers[0].Name)
	}

	if err := checkVolumes(t.Volumes); err != nil {
		return err
	}

	return checkContainers(t)
}

// volumeRule is the rule of one named volume.
type volumeRule struct {
	kind VolumeKind
	// memory is true for a volume that must be in memory with a size limit.
	memory bool
}

// volumeRules returns the volumes of the pod of an operation. Any other name
// is refused.
func volumeRules() map[string]volumeRule {
	return map[string]volumeRule{
		VolumeCheckout: {kind: VolumeEmptyDir, memory: false},
		VolumeSecrets:  {kind: VolumeEmptyDir, memory: true},
		VolumeHandoff:  {kind: VolumeEmptyDir, memory: true},
		VolumePrivate:  {kind: VolumeEmptyDir, memory: true},
		VolumeToken:    {kind: VolumeProjected, memory: false},
		VolumeHome:     {kind: VolumeEmptyDir, memory: false},
		VolumeLauncher: {kind: VolumeEmptyDir, memory: false},
	}
}

// checkVolumes checks each volume against volumeRules, and that each named
// volume is there one time.
func checkVolumes(vols []PodVolume) error {
	rules := volumeRules()
	seen := map[string]bool{}

	for i := range vols {
		v := &vols[i]

		if err := checkVolume(v, rules, seen); err != nil {
			return err
		}

		seen[v.Name] = true
	}

	for name := range rules {
		if !seen[name] {
			return refuse(RefusedVolume, "the pod has no volume %q", name)
		}
	}

	return nil
}

// checkVolume checks one volume against rules. seen holds the names of the
// volumes before v.
func checkVolume(v *PodVolume, rules map[string]volumeRule, seen map[string]bool) error {
	if v.Kind == VolumeHostPath {
		return refuse(RefusedHostPath, "the volume %q is a hostPath volume", v.Name)
	}

	rule, ok := rules[v.Name]

	switch {
	case !ok:
		return refuse(RefusedVolume, "the volume %q is not a volume of the pod of an operation", v.Name)
	case seen[v.Name]:
		return refuse(RefusedVolume, "the volume %q is in the pod two times", v.Name)
	case v.Name == VolumeCheckout && (v.Kind != VolumeEmptyDir || v.Medium != ""):
		return refuse(RefusedWorkspaceReuse, "the checkout is not a new emptyDir on the disk of the node")
	case v.Kind != rule.kind:
		return refuse(RefusedVolume, "the volume %q is of the kind %q, not %q", v.Name, v.Kind, rule.kind)
	case rule.memory && (v.Medium != MediumMemory || v.SizeLimit <= 0):
		return refuse(RefusedSecretsVolume, "the volume %q is not in memory with a size limit", v.Name)
	}

	return nil
}

// mountRule is the access of one container to one volume.
type mountRule struct {
	// readOnly is true for a mount that must be read-only.
	readOnly bool
}

// mountRules returns the mounts that the container name may have. The
// container must have each of them.
func mountRules(name string) map[string]mountRule {
	switch name {
	case ContainerHelper:
		return map[string]mountRule{
			VolumeCheckout: {readOnly: false},
			VolumeHandoff:  {readOnly: false},
			VolumePrivate:  {readOnly: false},
			VolumeToken:    {readOnly: true},
		}
	case ContainerWorkload:
		return map[string]mountRule{
			VolumeCheckout: {readOnly: false},
			VolumeSecrets:  {readOnly: false},
			VolumeHandoff:  {readOnly: true},
			VolumeHome:     {readOnly: false},
			VolumeLauncher: {readOnly: true},
		}
	case ContainerCopy:
		return map[string]mountRule{VolumeLauncher: {readOnly: false}}
	default:
		return nil
	}
}

// isPrivateVolume reports whether only the helper may mount the volume name.
func isPrivateVolume(name string) bool {
	return name == VolumePrivate || name == VolumeToken
}

// checkContainers checks the containers of t.
func checkContainers(t *PodTemplate) error {
	if len(t.InitContainers) != 1 || t.InitContainers[0].Name != ContainerCopy {
		return refuse(RefusedVolume, "the pod has init containers other than %q", ContainerCopy)
	}

	if len(t.Containers) != 2 || t.Containers[0].Name != ContainerHelper || t.Containers[1].Name != ContainerWorkload {
		return refuse(RefusedVolume, "the pod has containers other than %q and %q", ContainerHelper, ContainerWorkload)
	}

	all := []*PodContainer{&t.InitContainers[0], &t.Containers[0], &t.Containers[1]}
	for _, c := range all {
		if err := checkContainer(c); err != nil {
			return err
		}
	}

	return checkUsers(t)
}

// checkUsers checks that the workload shares no user and no group with the
// helper: not its user, not its group, and not through FSGroup or
// SupplementalGroups, which add a group to each container.
func checkUsers(t *PodTemplate) error {
	helper, workload := &t.Containers[0], &t.Containers[1]

	switch {
	case helper.RunAsUser == workload.RunAsUser:
		return refuse(RefusedSameUser, "the helper and the workload run as the user %d", helper.RunAsUser)
	case helper.RunAsGroup == workload.RunAsGroup:
		return refuse(RefusedSameUser, "the helper and the workload run as the group %d", helper.RunAsGroup)
	case t.FSGroup != 0:
		return refuse(RefusedSameUser, "the pod sets fsGroup %d, which adds a group to the helper and the workload",
			t.FSGroup)
	case len(t.SupplementalGroups) > 0:
		return refuse(
			RefusedSameUser,
			"the pod sets supplementalGroups, which add groups to the helper and the workload",
		)
	}

	return nil
}

// imageDigest matches an image reference that ends with a SHA-256 digest.
var imageDigest = regexp.MustCompile(`^[a-z0-9][a-z0-9._:/-]*@sha256:[0-9a-f]{64}$`)

// checkContainer checks the security context, the image and the mounts of c.
func checkContainer(c *PodContainer) error {
	switch {
	case c.Privileged:
		return refuse(RefusedPrivileged, "the container %q is privileged", c.Name)
	case c.AllowPrivilegeEscalation:
		return refuse(RefusedPrivileged, "the container %q allows privilege escalation", c.Name)
	case !c.RunAsNonRoot || c.RunAsUser <= 0 || c.RunAsGroup <= 0:
		return refuse(RefusedPrivileged, "the container %q can run as root", c.Name)
	case len(c.AddCapabilities) > 0:
		return refuse(RefusedCapability, "the container %q adds capabilities", c.Name)
	case !dropsAll(c.DropCapabilities):
		return refuse(RefusedCapability, "the container %q does not drop all capabilities", c.Name)
	case !imageDigest.MatchString(c.Image):
		return refuse(RefusedImage, "the image of the container %q has no SHA-256 digest", c.Name)
	}

	if err := checkEnv(c); err != nil {
		return err
	}

	return checkMounts(c)
}

// checkEnv checks that each environment variable of c has a valid name, that
// no name is there two times, and that no value holds "$(". A second variable
// with the same name would replace the first one in the container.
func checkEnv(c *PodContainer) error {
	seen := map[string]bool{}

	for _, e := range c.Env {
		switch {
		case !envName.MatchString(e.Name):
			return refuse(RefusedField, "the container %q has an environment variable with a name that is not valid",
				c.Name)
		case seen[e.Name]:
			return refuse(RefusedField, "the container %q has the environment variable %q two times", c.Name, e.Name)
		case strings.Contains(e.Value, "$("):
			// Kubernetes expands $(NAME) from the variables before it, so a
			// variable that the cluster adds could change this value.
			return refuse(RefusedField, "the container %q has the environment variable %q with a value that names "+
				"another variable", c.Name, e.Name)
		}

		seen[e.Name] = true
	}

	return nil
}

// dropsAll reports whether caps is exactly ALL.
func dropsAll(caps []string) bool {
	return len(caps) == 1 && caps[0] == "ALL"
}

// checkMounts checks the mounts of c against mountRules.
func checkMounts(c *PodContainer) error {
	rules := mountRules(c.Name)
	seen := map[string]bool{}

	for i := range c.Mounts {
		if err := checkMount(c.Name, &c.Mounts[i], rules, seen); err != nil {
			return err
		}

		seen[c.Mounts[i].Volume] = true
	}

	for name := range rules {
		if !seen[name] {
			return refuse(RefusedVolume, "the container %q does not mount the volume %q", c.Name, name)
		}
	}

	return checkMountNesting(c)
}

// checkMountNesting refuses a container with a mount path that is the same as
// another mount path, or is under it. A mount under the checkout would put a
// volume of the helper on a path that the workload can change.
func checkMountNesting(c *PodContainer) error {
	for i := range c.Mounts {
		for j := range c.Mounts {
			if i == j {
				continue
			}

			a, b := c.Mounts[i].Path, c.Mounts[j].Path
			if a == b || strings.HasPrefix(a, strings.TrimSuffix(b, "/")+"/") {
				return refuse(RefusedVolume, "the container %q mounts the volume %q in the mount of the volume %q",
					c.Name, c.Mounts[i].Volume, c.Mounts[j].Volume)
			}
		}
	}

	return nil
}

// checkMount checks one mount m of the container name against rules. seen
// holds the volumes of the mounts before m.
func checkMount(name string, m *PodMount, rules map[string]mountRule, seen map[string]bool) error {
	rule, ok := rules[m.Volume]

	switch {
	case !ok && name == ContainerWorkload && isPrivateVolume(m.Volume):
		return refuse(RefusedPrivateVolume, "the workload mounts the volume %q of the helper", m.Volume)
	case !ok:
		return refuse(RefusedVolume, "the container %q mounts the volume %q", name, m.Volume)
	case seen[m.Volume]:
		return refuse(RefusedVolume, "the container %q mounts the volume %q two times", name, m.Volume)
	case rule.readOnly && !m.ReadOnly:
		return refuse(RefusedVolume, "the container %q mounts the volume %q with write access", name, m.Volume)
	case !cleanPath(m.Path):
		return refuse(RefusedVolume, "the container %q mounts the volume %q at a path that is not clean", name,
			m.Volume)
	}

	return nil
}

// clonePod returns a deep copy of t.
func clonePod(t *PodTemplate) PodTemplate {
	c := *t
	c.Volumes = slices.Clone(t.Volumes)
	c.SupplementalGroups = slices.Clone(t.SupplementalGroups)
	c.OtherFields = slices.Clone(t.OtherFields)
	c.EphemeralContainers = cloneContainers(t.EphemeralContainers)
	c.InitContainers = cloneContainers(t.InitContainers)
	c.Containers = cloneContainers(t.Containers)

	return c
}

func cloneContainers(cs []PodContainer) []PodContainer {
	out := make([]PodContainer, len(cs))
	for i := range cs {
		out[i] = cs[i]
		out[i].AddCapabilities = slices.Clone(cs[i].AddCapabilities)
		out[i].DropCapabilities = slices.Clone(cs[i].DropCapabilities)
		out[i].Mounts = slices.Clone(cs[i].Mounts)
		out[i].Env = slices.Clone(cs[i].Env)
	}

	return out
}

// samePod reports whether a and b hold the same values in each field. The
// order of the volumes and of the mounts does not count.
func samePod(a, b *PodTemplate) bool {
	return samePodFields(a, b) && sameVolumes(a.Volumes, b.Volumes) &&
		sameContainers(a.InitContainers, b.InitContainers) &&
		sameContainers(a.EphemeralContainers, b.EphemeralContainers) &&
		sameContainers(a.Containers, b.Containers)
}

// samePodFields reports whether a and b hold the same fields of the pod
// level.
func samePodFields(a, b *PodTemplate) bool {
	return a.ShareProcessNamespace == b.ShareProcessNamespace && a.HostNetwork == b.HostNetwork &&
		a.HostPID == b.HostPID && a.HostIPC == b.HostIPC && a.ServiceAccount == b.ServiceAccount &&
		a.AutomountServiceAccountToken == b.AutomountServiceAccountToken &&
		a.SeccompRuntimeDefault == b.SeccompRuntimeDefault && a.FSGroup == b.FSGroup &&
		slices.Equal(a.SupplementalGroups, b.SupplementalGroups) && slices.Equal(a.OtherFields, b.OtherFields)
}

func sameVolumes(a, b []PodVolume) bool {
	byName := func(x, y PodVolume) int { return strings.Compare(x.Name, y.Name) }
	a, b = slices.Clone(a), slices.Clone(b)
	slices.SortFunc(a, byName)
	slices.SortFunc(b, byName)

	return slices.Equal(a, b)
}

func sameContainers(a, b []PodContainer) bool {
	return slices.EqualFunc(a, b, func(x, y PodContainer) bool {
		byVolume := func(m, n PodMount) int { return strings.Compare(m.Volume, n.Volume) }
		xm, ym := slices.Clone(x.Mounts), slices.Clone(y.Mounts)
		slices.SortFunc(xm, byVolume)
		slices.SortFunc(ym, byVolume)

		return x.Name == y.Name && x.Image == y.Image && x.RunAsUser == y.RunAsUser &&
			x.RunAsGroup == y.RunAsGroup && x.RunAsNonRoot == y.RunAsNonRoot && x.Privileged == y.Privileged &&
			x.AllowPrivilegeEscalation == y.AllowPrivilegeEscalation &&
			slices.Equal(x.AddCapabilities, y.AddCapabilities) &&
			slices.Equal(x.DropCapabilities, y.DropCapabilities) && slices.Equal(xm, ym) && slices.Equal(x.Env, y.Env)
	})
}

// ErrNotEnded reports a pod of an operation that the read of the API server
// does not show as ended.
var ErrNotEnded = errors.New("the pod of the operation has not ended")

// PodRead is one read of the pod of an operation from the API server: a get
// of the pod by its name, never a list by label and never a read of a cache.
// An error of the read other than NotFound gives no PodRead: the caller
// counts the pod as not ended.
type PodRead struct {
	// NotFound is true when the API server answered NotFound for the name.
	NotFound bool
	// UID is the UID of the pod that the API server returned.
	UID string
	// Containers holds the state of each init container, each container and
	// each ephemeral container of the pod.
	Containers []ContainerState
}

// ContainerState is the state of one container in the status of a pod.
type ContainerState struct {
	Name string
	// Terminated is true when the status of the container has a terminated
	// state.
	Terminated bool
}

// CheckPodEnded checks the evidence of termination of the pod with the
// recorded UID uid. It returns nil only when the API server answered NotFound,
// when it returned a pod with another UID (the pod with uid no longer
// exists), or when it returned the pod with uid and each of its containers
// has a terminated state. It returns ErrNotEnded for an empty uid, for a read
// with no state of the container copy,
// helper or workload, and for a container that has not terminated. A report
// of the workload is not an input: it is never evidence alone.
func CheckPodEnded(uid string, read *PodRead) error {
	switch {
	case uid == "":
		return fmt.Errorf("%w: no UID of the pod is recorded", ErrNotEnded)
	case read == nil:
		return fmt.Errorf("%w: no read of the pod", ErrNotEnded)
	case read.NotFound:
		return nil
	case read.UID == "":
		return fmt.Errorf("%w: the read of the pod has no UID", ErrNotEnded)
	case read.UID != uid:
		return nil
	}

	// Defense in depth: the adapter puts a state for each container of the pod
	// in the read. This check stays so that a read that leaves out a container
	// of the pod of an operation never counts as ended. It does not rely on
	// the adapter.
	for _, name := range []string{ContainerCopy, ContainerHelper, ContainerWorkload} {
		if !slices.ContainsFunc(read.Containers, func(c ContainerState) bool { return c.Name == name }) {
			return fmt.Errorf("%w: the read of the pod %s has no state of the container %q", ErrNotEnded, uid, name)
		}
	}

	for _, c := range read.Containers {
		if !c.Terminated {
			return fmt.Errorf("%w: the container %q of the pod %s has not terminated", ErrNotEnded, c.Name, uid)
		}
	}

	return nil
}
