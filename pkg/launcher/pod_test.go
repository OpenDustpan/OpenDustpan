package launcher_test

import (
	"errors"
	"strings"
	"testing"

	"opendustpan.org/opendustpan/pkg/launcher"
	"opendustpan.org/opendustpan/pkg/runner"
)

const (
	digest       = "@sha256:" + "0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef"
	launcherRef  = "registry.example/opendustpan/launcher" + digest
	workloadRef  = "registry.example/team/tools" + digest
	helperUID    = 10001
	workloadUID  = 10002
	memoryLimit  = 16 << 20
	unitAccount  = "unit-build"
	workloadHome = "/home/workload"
)

func mount(vol, path string, ro bool) launcher.PodMount {
	return launcher.PodMount{Volume: vol, Path: path, ReadOnly: ro}
}

func container(name, image string, uid int64, mounts ...launcher.PodMount) launcher.PodContainer {
	return launcher.PodContainer{
		Name: name, Image: image, RunAsUser: uid, RunAsGroup: uid, RunAsNonRoot: true, Privileged: false,
		AllowPrivilegeEscalation: false, AddCapabilities: nil, DropCapabilities: []string{"ALL"}, Mounts: mounts,
		Env: nil,
	}
}

func memVolume(name string) launcher.PodVolume {
	return launcher.PodVolume{
		Name: name, Kind: launcher.VolumeEmptyDir, Medium: launcher.MediumMemory,
		SizeLimit: memoryLimit,
	}
}

func diskVolume(name string) launcher.PodVolume {
	return launcher.PodVolume{Name: name, Kind: launcher.VolumeEmptyDir, Medium: "", SizeLimit: 0}
}

// validPod returns the pod of an operation that passes each check. The helper
// and the workload each have one designed environment variable.
func validPod() launcher.PodTemplate {
	p := launcher.PodTemplate{
		ShareProcessNamespace: false, HostNetwork: false, HostPID: false, HostIPC: false,
		ServiceAccount: unitAccount, AutomountServiceAccountToken: false, SeccompRuntimeDefault: true,
		FSGroup: 0, SupplementalGroups: nil, OtherFields: nil, EphemeralContainers: nil,
		InitContainers: []launcher.PodContainer{
			container(
				launcher.ContainerCopy,
				launcherRef,
				helperUID,
				mount(launcher.VolumeLauncher, "/dustpan/bin", false),
			),
		},
		Containers: []launcher.PodContainer{
			container(launcher.ContainerHelper, launcherRef, helperUID,
				mount(launcher.VolumeCheckout, "/work", false),
				mount(launcher.VolumeHandoff, "/dustpan/handoff", false),
				mount(launcher.VolumePrivate, "/dustpan/private", false),
				mount(launcher.VolumeToken, "/var/run/secrets/opendustpan", true)),
			container(launcher.ContainerWorkload, workloadRef, workloadUID,
				mount(launcher.VolumeCheckout, "/work", false),
				mount(launcher.VolumeSecrets, "/dustpan/secrets", false),
				mount(launcher.VolumeHandoff, "/dustpan/handoff", true),
				mount(launcher.VolumeHome, workloadHome, false),
				mount(launcher.VolumeLauncher, "/dustpan/bin", true)),
		},
		Volumes: []launcher.PodVolume{
			diskVolume(launcher.VolumeCheckout), memVolume(launcher.VolumeSecrets), memVolume(launcher.VolumeHandoff),
			memVolume(launcher.VolumePrivate),
			{Name: launcher.VolumeToken, Kind: launcher.VolumeProjected, Medium: "", SizeLimit: 0},
			diskVolume(launcher.VolumeHome), diskVolume(launcher.VolumeLauncher),
		},
	}
	helperOf(&p).Env = []launcher.PodEnv{{Name: "DUSTPAN_HANDOFF", Value: "/dustpan/handoff/socket"}}
	workloadOf(&p).Env = []launcher.PodEnv{{Name: "HOME", Value: workloadHome}}

	return p
}

func helperOf(p *launcher.PodTemplate) *launcher.PodContainer   { return &p.Containers[0] }
func workloadOf(p *launcher.PodTemplate) *launcher.PodContainer { return &p.Containers[1] }

func volumeOf(p *launcher.PodTemplate, name string) *launcher.PodVolume {
	for i := range p.Volumes {
		if p.Volumes[i].Name == name {
			return &p.Volumes[i]
		}
	}

	panic("no volume " + name)
}

func mountOf(c *launcher.PodContainer, vol string) *launcher.PodMount {
	for i := range c.Mounts {
		if c.Mounts[i].Volume == vol {
			return &c.Mounts[i]
		}
	}

	panic("no mount " + vol)
}

type podCase struct {
	name   string
	change func(p *launcher.PodTemplate)
	want   launcher.PodRefusalCode
}

// checkRefused sends each case straight to NewOperationPod and checks the code.
func checkRefused(t *testing.T, cases []podCase) {
	t.Helper()

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			p := validPod()
			tc.change(&p)

			_, err := launcher.NewOperationPod(&p)
			if !errors.Is(err, launcher.ErrPodRefused) {
				t.Fatalf("NewOperationPod = %v, want ErrPodRefused", err)
			}

			if code, ok := launcher.RefusalCodeOf(err); !ok || code != tc.want {
				t.Fatalf("code = %q (%t), want %q: %v", code, ok, tc.want, err)
			}
		})
	}
}

// TestOperationRestricted proves that a standard pod runs both containers as
// distinct non-root users with no added capability and no persistent claim,
// and that each Restricted guard refuses its hostile field.
func TestOperationRestricted(t *testing.T) {
	t.Parallel()

	checkRestrictedPod(t)
	checkRefused(t, restrictedCases())
}

// checkUsersAndVolumes checks that the helper and the workload run as distinct
// users that are not root, and that no volume is a persistent claim.
func checkUsersAndVolumes(t *testing.T, got *launcher.PodTemplate) {
	t.Helper()

	h, w := helperOf(got), workloadOf(got)
	if h.RunAsUser == w.RunAsUser || h.RunAsUser <= 0 || w.RunAsUser <= 0 || !h.RunAsNonRoot || !w.RunAsNonRoot {
		t.Fatalf("users = %d and %d, want distinct and not root", h.RunAsUser, w.RunAsUser)
	}

	for _, v := range got.Volumes {
		if v.Kind != launcher.VolumeEmptyDir && v.Kind != launcher.VolumeProjected {
			t.Fatalf("volume %q of the kind %q, want no persistent claim", v.Name, v.Kind)
		}
	}
}

// checkRestrictedPod checks the valid pod: distinct users that are not root,
// no persistent claim, and a deep copy from Template.
func checkRestrictedPod(t *testing.T) {
	t.Helper()

	p := validPod()

	op, err := launcher.NewOperationPod(&p)
	if err != nil {
		t.Fatalf("NewOperationPod(valid) = %v", err)
	}

	got, err := op.Template()
	if err != nil {
		t.Fatalf("Template = %v", err)
	}

	checkUsersAndVolumes(t, &got)

	// The copy is deep: a change of the copy does not change the checked pod.
	got.Containers[1].AddCapabilities = append(got.Containers[1].AddCapabilities, "NET_ADMIN")

	again, err := op.Template()
	if err != nil || len(again.Containers[1].AddCapabilities) != 0 {
		t.Fatalf(
			"Template after a change of a copy = %v, %v; want no capability",
			again.Containers[1].AddCapabilities,
			err,
		)
	}

	var zero launcher.OperationPod
	if _, err = zero.Template(); !errors.Is(err, launcher.ErrPodRefused) {
		t.Fatalf("zero OperationPod Template = %v, want ErrPodRefused", err)
	}
}

// restrictedCases are the hostile security contexts of a Restricted pod.
func restrictedCases() []podCase {
	return []podCase{
		{
			"helper privileged",
			func(p *launcher.PodTemplate) { helperOf(p).Privileged = true },
			launcher.RefusedPrivileged,
		},
		{
			"workload privileged",
			func(p *launcher.PodTemplate) { workloadOf(p).Privileged = true },
			launcher.RefusedPrivileged,
		},
		{
			"copy privileged",
			func(p *launcher.PodTemplate) { p.InitContainers[0].Privileged = true },
			launcher.RefusedPrivileged,
		},
		{
			"escalation", func(p *launcher.PodTemplate) { workloadOf(p).AllowPrivilegeEscalation = true },
			launcher.RefusedPrivileged,
		},
		{"run as root", func(p *launcher.PodTemplate) { workloadOf(p).RunAsUser = 0 }, launcher.RefusedPrivileged},
		{"negative user", func(p *launcher.PodTemplate) { workloadOf(p).RunAsUser = -1 }, launcher.RefusedPrivileged},
		{"root group", func(p *launcher.PodTemplate) { helperOf(p).RunAsGroup = 0 }, launcher.RefusedPrivileged},
		{
			"no runAsNonRoot",
			func(p *launcher.PodTemplate) { helperOf(p).RunAsNonRoot = false },
			launcher.RefusedPrivileged,
		},
		{"no seccomp", func(p *launcher.PodTemplate) { p.SeccompRuntimeDefault = false }, launcher.RefusedPrivileged},
		{
			"added capability", func(p *launcher.PodTemplate) { workloadOf(p).AddCapabilities = []string{"NET_RAW"} },
			launcher.RefusedCapability,
		},
		{"no drop", func(p *launcher.PodTemplate) { workloadOf(p).DropCapabilities = nil }, launcher.RefusedCapability},
		{
			"partial drop", func(p *launcher.PodTemplate) { helperOf(p).DropCapabilities = []string{"NET_RAW"} },
			launcher.RefusedCapability,
		},
		{
			"drop all and more", func(p *launcher.PodTemplate) { helperOf(p).DropCapabilities = []string{"ALL", "X"} },
			launcher.RefusedCapability,
		},
		{"same user", func(p *launcher.PodTemplate) { workloadOf(p).RunAsUser = helperUID }, launcher.RefusedSameUser},
		{
			"same group",
			func(p *launcher.PodTemplate) { workloadOf(p).RunAsGroup = helperUID },
			launcher.RefusedSameUser,
		},
		{"fsGroup", func(p *launcher.PodTemplate) { p.FSGroup = helperUID }, launcher.RefusedSameUser},
		{
			"supplementalGroups", func(p *launcher.PodTemplate) { p.SupplementalGroups = []int64{helperUID} },
			launcher.RefusedSameUser,
		},
	}
}

// TestOperationTemplate sends each hostile field of a template straight to
// NewOperationPod.
func TestOperationTemplate(t *testing.T) {
	t.Parallel()

	if _, err := launcher.NewOperationPod(nil); !errors.Is(err, launcher.ErrPodRefused) {
		t.Fatalf("NewOperationPod(nil) = %v, want ErrPodRefused", err)
	}

	checkRefused(t, []podCase{
		{
			"shareProcessNamespace", func(p *launcher.PodTemplate) { p.ShareProcessNamespace = true },
			launcher.RefusedSharedNamespace,
		},
		{"hostNetwork", func(p *launcher.PodTemplate) { p.HostNetwork = true }, launcher.RefusedSharedNamespace},
		{"hostPID", func(p *launcher.PodTemplate) { p.HostPID = true }, launcher.RefusedSharedNamespace},
		{"hostIPC", func(p *launcher.PodTemplate) { p.HostIPC = true }, launcher.RefusedSharedNamespace},
		{"hostPath volume", func(p *launcher.PodTemplate) {
			p.Volumes = append(p.Volumes, launcher.PodVolume{
				Name: "node", Kind: launcher.VolumeHostPath, Medium: "",
				SizeLimit: 0,
			})
		}, launcher.RefusedHostPath},
		{
			"hostPath as the home",
			func(p *launcher.PodTemplate) { volumeOf(p, launcher.VolumeHome).Kind = launcher.VolumeHostPath },
			launcher.RefusedHostPath,
		},
		{
			"unnamed volume", func(p *launcher.PodTemplate) { p.Volumes = append(p.Volumes, diskVolume("cache")) },
			launcher.RefusedVolume,
		},
		{"unnamed volume with no kind", func(p *launcher.PodTemplate) {
			p.Volumes = append(p.Volumes, launcher.PodVolume{Name: "cache", Kind: "", Medium: "", SizeLimit: 0})
		}, launcher.RefusedVolume},
		{
			"volume two times",
			func(p *launcher.PodTemplate) { p.Volumes = append(p.Volumes, diskVolume(launcher.VolumeHome)) },
			launcher.RefusedVolume,
		},
		{"missing volume", func(p *launcher.PodTemplate) { p.Volumes = p.Volumes[1:] }, launcher.RefusedVolume},
		{
			"volume of another kind",
			func(p *launcher.PodTemplate) { volumeOf(p, launcher.VolumeHome).Kind = "secret" },
			launcher.RefusedVolume,
		},
		{"unnamed mount", func(p *launcher.PodTemplate) {
			w := workloadOf(p)
			w.Mounts = append(w.Mounts, mount(launcher.VolumeCheckout+"x", "/x", false))
		}, launcher.RefusedVolume},
		{"mount two times", func(p *launcher.PodTemplate) {
			w := workloadOf(p)
			w.Mounts = append(w.Mounts, mount(launcher.VolumeHome, "/x", false))
		}, launcher.RefusedVolume},
		{
			"missing mount", func(p *launcher.PodTemplate) { workloadOf(p).Mounts = workloadOf(p).Mounts[1:] },
			launcher.RefusedVolume,
		},
		{
			"mount path with dots",
			func(p *launcher.PodTemplate) { mountOf(workloadOf(p), launcher.VolumeHome).Path = "/a/../b" },
			launcher.RefusedVolume,
		},
		{
			"mount path that is not clean",
			func(p *launcher.PodTemplate) { mountOf(workloadOf(p), launcher.VolumeHome).Path = "/home//workload" },
			launcher.RefusedVolume,
		},
		{
			"mount path with a trailing slash",
			func(p *launcher.PodTemplate) { mountOf(workloadOf(p), launcher.VolumeHome).Path = workloadHome + "/" },
			launcher.RefusedVolume,
		},
		{
			"relative mount path",
			func(p *launcher.PodTemplate) { mountOf(workloadOf(p), launcher.VolumeHome).Path = "home" },
			launcher.RefusedVolume,
		},
		{"helper mounts the secrets", func(p *launcher.PodTemplate) {
			h := helperOf(p)
			h.Mounts = append(h.Mounts, mount(launcher.VolumeSecrets, "/s", true))
		}, launcher.RefusedVolume},
		{"sidecar", func(p *launcher.PodTemplate) {
			p.Containers = append(p.Containers, container("proxy", launcherRef, 10003))
		}, launcher.RefusedVolume},
		{"swapped containers", func(p *launcher.PodTemplate) {
			p.Containers[0], p.Containers[1] = p.Containers[1], p.Containers[0]
		}, launcher.RefusedVolume},
		{"second init container", func(p *launcher.PodTemplate) {
			p.InitContainers = append(p.InitContainers, container("prepare", workloadRef, workloadUID))
		}, launcher.RefusedVolume},
		{"ephemeral container", func(p *launcher.PodTemplate) {
			p.EphemeralContainers = []launcher.PodContainer{container("debug", workloadRef, workloadUID)}
		}, launcher.RefusedVolume},
		{"no service account", func(p *launcher.PodTemplate) { p.ServiceAccount = "" }, launcher.RefusedVolume},
		{
			"other field",
			func(p *launcher.PodTemplate) { p.OtherFields = []string{"spec.containers[helper].lifecycle"} },
			launcher.RefusedField,
		},
		{
			"image with a tag",
			func(p *launcher.PodTemplate) { workloadOf(p).Image = "registry.example/team/tools:1.2" },
			launcher.RefusedImage,
		},
		{
			"image with a short digest", func(p *launcher.PodTemplate) { helperOf(p).Image = "launcher@sha256:0123" },
			launcher.RefusedImage,
		},
		{
			"image with a newline", func(p *launcher.PodTemplate) { helperOf(p).Image = launcherRef + "\n" },
			launcher.RefusedImage,
		},
	})
}

// TestOperationPrivate proves that the workload never gets the private volume
// of the helper, the token of the pod or the service account token.
func TestOperationPrivate(t *testing.T) {
	t.Parallel()

	checkRefused(t, []podCase{
		{"workload mounts the private volume", func(p *launcher.PodTemplate) {
			w := workloadOf(p)
			w.Mounts = append(w.Mounts, mount(launcher.VolumePrivate, "/p", true))
		}, launcher.RefusedPrivateVolume},
		{"workload mounts the token", func(p *launcher.PodTemplate) {
			w := workloadOf(p)
			w.Mounts = append(w.Mounts, mount(launcher.VolumeToken, "/t", true))
		}, launcher.RefusedPrivateVolume},
		{
			"automatic service account token", func(p *launcher.PodTemplate) { p.AutomountServiceAccountToken = true },
			launcher.RefusedPrivateVolume,
		},
		{"private volume of the helper under the checkout", func(p *launcher.PodTemplate) {
			mountOf(helperOf(p), launcher.VolumePrivate).Path = "/work/private"
		}, launcher.RefusedVolume},
		{"handoff volume of the workload under the checkout", func(p *launcher.PodTemplate) {
			mountOf(workloadOf(p), launcher.VolumeHandoff).Path = "/work/.handoff"
		}, launcher.RefusedVolume},
		{"two mounts at one path", func(p *launcher.PodTemplate) {
			mountOf(helperOf(p), launcher.VolumePrivate).Path = "/dustpan/handoff"
		}, launcher.RefusedVolume},
		{"workload writes the handoff volume", func(p *launcher.PodTemplate) {
			mountOf(workloadOf(p), launcher.VolumeHandoff).ReadOnly = false
		}, launcher.RefusedVolume},
		{"workload writes the launcher", func(p *launcher.PodTemplate) {
			mountOf(workloadOf(p), launcher.VolumeLauncher).ReadOnly = false
		}, launcher.RefusedVolume},
		{
			"handoff on disk", func(p *launcher.PodTemplate) { volumeOf(p, launcher.VolumeHandoff).Medium = "" },
			launcher.RefusedSecretsVolume,
		},
		{
			"private volume on disk", func(p *launcher.PodTemplate) { volumeOf(p, launcher.VolumePrivate).Medium = "" },
			launcher.RefusedSecretsVolume,
		},
	})
}

// TestOperationSecretsVolume proves that a secrets volume that is not in memory
// with a size limit is refused before the create.
func TestOperationSecretsVolume(t *testing.T) {
	t.Parallel()

	checkRefused(t, []podCase{
		{
			"secrets on disk", func(p *launcher.PodTemplate) { volumeOf(p, launcher.VolumeSecrets).Medium = "" },
			launcher.RefusedSecretsVolume,
		},
		{
			"secrets of another medium",
			func(p *launcher.PodTemplate) { volumeOf(p, launcher.VolumeSecrets).Medium = "HugePages" },
			launcher.RefusedSecretsVolume,
		},
		{
			"secrets with no size limit",
			func(p *launcher.PodTemplate) { volumeOf(p, launcher.VolumeSecrets).SizeLimit = 0 },
			launcher.RefusedSecretsVolume,
		},
		{
			"secrets with a negative limit",
			func(p *launcher.PodTemplate) { volumeOf(p, launcher.VolumeSecrets).SizeLimit = -1 },
			launcher.RefusedSecretsVolume,
		},
	})
}

// TestOperationFiles proves that the checkout is a new emptyDir shared by the
// helper and the workload, and that a checkout of another kind is refused as
// a workspace reuse.
func TestOperationFiles(t *testing.T) {
	t.Parallel()

	p := validPod()
	if mountOf(helperOf(&p), launcher.VolumeCheckout).ReadOnly ||
		mountOf(workloadOf(&p), launcher.VolumeCheckout).ReadOnly {
		t.Fatal("the checkout is read-only in a container, want it shared with write access")
	}

	checkRefused(t, []podCase{
		{
			"checkout of another kind",
			func(p *launcher.PodTemplate) { volumeOf(p, launcher.VolumeCheckout).Kind = "persistentVolumeClaim" },
			launcher.RefusedWorkspaceReuse,
		},
		{"checkout projected", func(p *launcher.PodTemplate) {
			volumeOf(p, launcher.VolumeCheckout).Kind = launcher.VolumeProjected
		}, launcher.RefusedWorkspaceReuse},
		{
			"checkout in memory",
			func(p *launcher.PodTemplate) { volumeOf(p, launcher.VolumeCheckout).Medium = launcher.MediumMemory },
			launcher.RefusedWorkspaceReuse,
		},
	})
}

// TestOperationLimits proves that the coordinator withholds the handoff when
// admission changes the pod: the service account, a container, a volume or a
// security context.
func TestOperationLimits(t *testing.T) {
	t.Parallel()

	built := validPod()

	op, err := launcher.NewOperationPod(&built)
	if err != nil {
		t.Fatalf("NewOperationPod = %v", err)
	}

	same := validPod()
	// The order of the volumes and the mounts does not count.
	same.Volumes[0], same.Volumes[1] = same.Volumes[1], same.Volumes[0]

	for _, check := range []runner.PodCheck{runner.PodCheckDesigned, runner.PodCheckStrict} {
		if err = launcher.CheckAdmittedPod(&op, &same, check); err != nil {
			t.Fatalf("CheckAdmittedPod(same, %s) = %v", check, err)
		}
	}

	cases := []podCase{
		{
			"service account",
			func(p *launcher.PodTemplate) { p.ServiceAccount = "admin" },
			launcher.RefusedAdmittedMismatch,
		},
		{
			"no service account",
			func(p *launcher.PodTemplate) { p.ServiceAccount = "" },
			launcher.RefusedAdmittedMismatch,
		},
		{"image", func(p *launcher.PodTemplate) {
			workloadOf(p).Image = strings.Replace(workloadRef, "tools", "other", 1)
		}, launcher.RefusedAdmittedMismatch},
		{"user", func(p *launcher.PodTemplate) { workloadOf(p).RunAsUser = 20000 }, launcher.RefusedAdmittedMismatch},
		{
			"mount path", func(p *launcher.PodTemplate) { mountOf(workloadOf(p), launcher.VolumeHome).Path = "/tmp" },
			launcher.RefusedAdmittedMismatch,
		},
		{
			"size limit", func(p *launcher.PodTemplate) { volumeOf(p, launcher.VolumeSecrets).SizeLimit = 1 },
			launcher.RefusedAdmittedMismatch,
		},
		{
			"added capability", func(p *launcher.PodTemplate) { workloadOf(p).AddCapabilities = []string{"NET_ADMIN"} },
			launcher.RefusedCapability,
		},
		{"ephemeral container", func(p *launcher.PodTemplate) {
			p.EphemeralContainers = []launcher.PodContainer{container("debug", workloadRef, workloadUID)}
		}, launcher.RefusedVolume},
	}

	for _, tc := range cases {
		for _, check := range []runner.PodCheck{runner.PodCheckDesigned, runner.PodCheckStrict} {
			t.Run(tc.name+"/"+string(check), func(t *testing.T) {
				t.Parallel()

				admitted := validPod()
				tc.change(&admitted)

				got := launcher.CheckAdmittedPod(&op, &admitted, check)
				if code, ok := launcher.RefusalCodeOf(got); !ok || code != tc.want {
					t.Fatalf("CheckAdmittedPod = %v, want the code %q", got, tc.want)
				}
			})
		}
	}
}

// TestOperationAdmittedNoPod proves that a zero OperationPod and a missing
// admitted pod get no handoff.
func TestOperationAdmittedNoPod(t *testing.T) {
	t.Parallel()

	built := validPod()

	op, err := launcher.NewOperationPod(&built)
	if err != nil {
		t.Fatalf("NewOperationPod = %v", err)
	}

	same := validPod()

	var zero launcher.OperationPod
	if err = launcher.CheckAdmittedPod(&zero, &same, runner.PodCheckDesigned); !errors.Is(err, launcher.ErrPodRefused) {
		t.Fatalf("CheckAdmittedPod(zero) = %v, want ErrPodRefused", err)
	}

	if err = launcher.CheckAdmittedPod(&op, nil, runner.PodCheckDesigned); !errors.Is(err, launcher.ErrPodRefused) {
		t.Fatalf("CheckAdmittedPod(nil) = %v, want ErrPodRefused", err)
	}
}

// TestOperationPodCopy proves that a change of the template after the
// constructor, or of the copy that Template returns, does not change the
// checked pod.
func TestOperationPodCopy(t *testing.T) {
	t.Parallel()

	built := validPod()

	op, err := launcher.NewOperationPod(&built)
	if err != nil {
		t.Fatalf("NewOperationPod = %v", err)
	}

	workloadOf(&built).Privileged = true
	workloadOf(&built).Mounts[0].Path = "/"
	built.Volumes[0].Kind = launcher.VolumeHostPath

	got, err := op.Template()
	if err != nil {
		t.Fatalf("Template = %v", err)
	}

	workloadOf(&got).AddCapabilities = append(workloadOf(&got).AddCapabilities, "SYS_ADMIN")
	got.Containers[0].Mounts[0].ReadOnly = true

	want := validPod()
	if err = launcher.CheckAdmittedPod(&op, &want, runner.PodCheckStrict); err != nil {
		t.Fatalf("CheckAdmittedPod(the built pod) = %v, want nil: a change of a copy reached the checked pod", err)
	}
}

// TestOperationPodEnded proves that only the read of the API server is
// evidence of termination: NotFound, another UID, or each container
// terminated.
func TestOperationPodEnded(t *testing.T) {
	t.Parallel()

	const uid = "4f1c2a7e-0d4b-4a5e-9b7a-1c2d3e4f5a6b"

	copied := launcher.ContainerState{Name: launcher.ContainerCopy, Terminated: true}
	helperDone := launcher.ContainerState{Name: launcher.ContainerHelper, Terminated: true}
	done := launcher.ContainerState{Name: launcher.ContainerWorkload, Terminated: true}
	running := launcher.ContainerState{Name: launcher.ContainerHelper, Terminated: false}

	tests := []struct {
		name  string
		uid   string
		read  *launcher.PodRead
		ended bool
	}{
		{"not found", uid, &launcher.PodRead{NotFound: true, UID: "", Containers: nil}, true},
		{
			"another UID",
			uid,
			&launcher.PodRead{NotFound: false, UID: "other", Containers: []launcher.ContainerState{running}},
			true,
		},
		{
			"all terminated",
			uid,
			&launcher.PodRead{
				NotFound: false, UID: uid, Containers: []launcher.ContainerState{copied, helperDone, done},
			},
			true,
		},
		{
			"one running",
			uid,
			&launcher.PodRead{
				NotFound: false, UID: uid, Containers: []launcher.ContainerState{copied, done, running},
			},
			false,
		},
		{
			"the helper left out of the read",
			uid,
			&launcher.PodRead{NotFound: false, UID: uid, Containers: []launcher.ContainerState{copied, done}},
			false,
		},
		{
			"only the workload in the read",
			uid,
			&launcher.PodRead{NotFound: false, UID: uid, Containers: []launcher.ContainerState{done}},
			false,
		},
		{"no container state", uid, &launcher.PodRead{NotFound: false, UID: uid, Containers: nil}, false},
		{
			"no UID in the read",
			uid,
			&launcher.PodRead{NotFound: false, UID: "", Containers: []launcher.ContainerState{done}},
			false,
		},
		{"no recorded UID", "", &launcher.PodRead{NotFound: true, UID: "", Containers: nil}, false},
		{"no read", uid, nil, false},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			err := launcher.CheckPodEnded(tc.uid, tc.read)
			if tc.ended && err != nil {
				t.Fatalf("CheckPodEnded = %v, want nil", err)
			}

			if !tc.ended && !errors.Is(err, launcher.ErrNotEnded) {
				t.Fatalf("CheckPodEnded = %v, want ErrNotEnded", err)
			}
		})
	}
}

// errOther is an error that holds no refusal.
var errOther = errors.New("other")

// TestPodRefusalCodes proves that each code is valid and that other text is
// not.
func TestPodRefusalCodes(t *testing.T) {
	t.Parallel()

	for _, c := range launcher.PodRefusalCodes() {
		if !c.Valid() {
			t.Errorf("code %q is not valid", c)
		}
	}

	for _, c := range []launcher.PodRefusalCode{"", "VOLUME", "volume\n", "unknown"} {
		if c.Valid() {
			t.Errorf("code %q is valid, want not valid", c)
		}
	}

	if _, ok := launcher.RefusalCodeOf(errOther); ok {
		t.Fatal("RefusalCodeOf(other error) = ok, want none")
	}
}
