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
	// operation does not name.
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
//   - has an ephemeral container (RefusedVolume), or sets a field that
//     this type does not hold (RefusedField).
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
// add a container or a volume, or change a security context. check is the
// effective pod check of the pool.
//
// With runner.PodCheckDesigned, it ignores a container, an init container or
// a volume that the admission added and that the design does not name. It
// still refuses an added container with the name of a designed container, an
// added container that mounts a designed volume, and an ephemeral container.
// With runner.PodCheckStrict, or with any other value, it refuses each
// container and each volume that the design does not name, with
// RefusedVolume.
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

// design holds the names of the designed containers and volumes of a pod,
// and whether the check refuses a part that the cluster added.
type design struct {
	init       []PodContainer
	containers []PodContainer
	names      map[string]bool
	volumes    map[string]bool
	// refuseAdded is true for the strict pod check, and for an empty or
	// unknown pod check: only the known default ignores added parts.
	refuseAdded bool
}

// newDesign returns the design of want for the pod check check.
func newDesign(want *PodTemplate, check runner.PodCheck) design {
	d := design{
		init: want.InitContainers, containers: want.Containers, names: map[string]bool{}, volumes: map[string]bool{},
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
	}

	return d
}

// parts returns a copy of admitted with only the containers, the init
// containers and the volumes that the design names. It refuses an added part
// when refuseAdded is true. It always refuses an added container with the
// name of a designed container, and an added container that mounts a
// designed volume. It keeps each ephemeral container, so that checkPod
// refuses it.
func (d *design) parts(admitted *PodTemplate) (PodTemplate, error) {
	out := clonePod(admitted)

	var err error

	if out.InitContainers, err = d.keep(d.init, out.InitContainers); err != nil {
		return PodTemplate{}, err
	}

	if out.Containers, err = d.keep(d.containers, out.Containers); err != nil {
		return PodTemplate{}, err
	}

	volumes := make([]PodVolume, 0, len(out.Volumes))

	for i := range out.Volumes {
		v := &out.Volumes[i]

		switch {
		case d.volumes[v.Name]:
			volumes = append(volumes, *v)
		case d.refuseAdded:
			return PodTemplate{}, refuse(RefusedVolume,
				"the pod check %s refuses the volume %q, which the design does not name", runner.PodCheckStrict, v.Name)
		default:
			// The cluster added the volume, and the pod check is designed:
			// the check ignores it. A designed container that mounts it
			// still fails the check of its mounts.
		}
	}

	out.Volumes = volumes

	return out, nil
}

// keep returns the containers of got whose name is in want, and checks each
// other container of got with checkAdded.
func (d *design) keep(want, got []PodContainer) ([]PodContainer, error) {
	out := make([]PodContainer, 0, len(want))

	for i := range got {
		c := &got[i]

		if slices.ContainsFunc(want, func(w PodContainer) bool { return w.Name == c.Name }) {
			out = append(out, *c)

			continue
		}

		if err := d.checkAdded(c); err != nil {
			return nil, err
		}
	}

	return out, nil
}

// checkAdded checks a container that the design of its list does not name.
func (d *design) checkAdded(c *PodContainer) error {
	// An added container cannot take the name of a designed container, also
	// in another list of containers: a check by name, for example of the
	// evidence of termination, must find only the designed container.
	if d.names[c.Name] {
		return refuse(RefusedAdmittedMismatch,
			"the admitted pod has an added container with the name %q of a designed container", c.Name)
	}

	if d.refuseAdded {
		return refuse(RefusedVolume,
			"the pod check %s refuses the container %q, which the design does not name", runner.PodCheckStrict, c.Name)
	}

	// An added container cannot reach a designed volume: the secrets, the
	// handoff socket, the private files, the token or the checkout.
	for _, m := range c.Mounts {
		if d.volumes[m.Volume] {
			return refuse(RefusedAdmittedMismatch, "the added container %q mounts the designed volume %q",
				c.Name, m.Volume)
		}
	}

	return nil
}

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

	return checkMounts(c)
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
	case !path.IsAbs(m.Path) || path.Clean(m.Path) != m.Path || strings.Contains(m.Path, ".."):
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
			slices.Equal(x.DropCapabilities, y.DropCapabilities) && slices.Equal(xm, ym)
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
