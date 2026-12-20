package launcher_test

import (
	"testing"

	"opendustpan.org/opendustpan/pkg/launcher"
	"opendustpan.org/opendustpan/pkg/runner"
)

// accepted marks a case that CheckAdmittedPod accepts.
const accepted launcher.PodRefusalCode = ""

// addedPartCase is one admitted pod with parts that a mutating admission
// added, and the result of CheckAdmittedPod for each pod check.
type addedPartCase struct {
	name     string
	change   func(p *launcher.PodTemplate)
	designed launcher.PodRefusalCode
	strict   launcher.PodRefusalCode
}

// sidecar returns a container that a service mesh adds, with its own volume.
func sidecar() launcher.PodContainer {
	c := container("istio-proxy", launcherRef, 1337, mount("istio-envoy", "/etc/istio/proxy", false))
	c.AddCapabilities = []string{"NET_ADMIN"}

	return c
}

func addedPartCases() []addedPartCase {
	return []addedPartCase{
		{"sidecar and its volume", func(p *launcher.PodTemplate) {
			p.Containers = append(p.Containers, sidecar())
			p.Volumes = append(p.Volumes, diskVolume("istio-envoy"))
		}, accepted, launcher.RefusedVolume},
		{"sidecar first", func(p *launcher.PodTemplate) {
			p.Containers = append([]launcher.PodContainer{sidecar()}, p.Containers...)
			p.Volumes = append(p.Volumes, diskVolume("istio-envoy"))
		}, accepted, launcher.RefusedVolume},
		{"added init container as root", func(p *launcher.PodTemplate) {
			c := container("istio-init", launcherRef, 0)
			c.RunAsNonRoot = false
			p.InitContainers = append([]launcher.PodContainer{c}, p.InitContainers...)
		}, accepted, launcher.RefusedVolume},
		{"added token volume that no container mounts", func(p *launcher.PodTemplate) {
			p.Volumes = append(p.Volumes, launcher.PodVolume{
				Name: "aws-iam-token", Kind: launcher.VolumeProjected, Medium: "", SizeLimit: 0,
			})
		}, accepted, launcher.RefusedVolume},
		{"added hostPath volume that no designed container mounts", func(p *launcher.PodTemplate) {
			p.Volumes = append(p.Volumes, launcher.PodVolume{
				Name: "agent-socket", Kind: launcher.VolumeHostPath, Medium: "", SizeLimit: 0,
			})
		}, accepted, launcher.RefusedVolume},
		{"added volume mounted read-only in the workload", func(p *launcher.PodTemplate) {
			p.Volumes = append(p.Volumes, diskVolume("aws-iam-token"))
			workloadOf(p).Mounts = append(workloadOf(p).Mounts, mount("aws-iam-token", "/var/run/secrets/aws", true))
		}, accepted, launcher.RefusedVolume},
		{"added volume mounted read-only in the helper", func(p *launcher.PodTemplate) {
			p.Volumes = append(p.Volumes, diskVolume("aws-iam-token"))
			helperOf(p).Mounts = append(helperOf(p).Mounts, mount("aws-iam-token", "/var/run/secrets/aws", true))
		}, accepted, launcher.RefusedVolume},
		{"added container mounts the secrets volume", func(p *launcher.PodTemplate) {
			p.Containers = append(p.Containers,
				container("mesh", launcherRef, 10003, mount(launcher.VolumeSecrets, "/steal", true)))
		}, launcher.RefusedVolume, launcher.RefusedVolume},
		{"added container mounts the checkout", func(p *launcher.PodTemplate) {
			p.Containers = append(p.Containers,
				container("mesh", launcherRef, 10003, mount(launcher.VolumeCheckout, "/work", false)))
		}, launcher.RefusedVolume, launcher.RefusedVolume},
		{"added init container mounts the launcher volume", func(p *launcher.PodTemplate) {
			p.InitContainers = append(p.InitContainers,
				container("swap", launcherRef, 10003, mount(launcher.VolumeLauncher, "/dustpan/bin", false)))
		}, launcher.RefusedVolume, launcher.RefusedVolume},
		{"added container with the name of the helper", func(p *launcher.PodTemplate) {
			p.Containers = append(p.Containers, container(launcher.ContainerHelper, launcherRef, helperUID))
		}, launcher.RefusedVolume, launcher.RefusedVolume},
		{"added init container with the name of the workload", func(p *launcher.PodTemplate) {
			p.InitContainers = append(p.InitContainers, container(launcher.ContainerWorkload, workloadRef, workloadUID))
		}, launcher.RefusedVolume, launcher.RefusedAdmittedMismatch},
		{"added container with the name of the copy container", func(p *launcher.PodTemplate) {
			p.Containers = append(p.Containers, container(launcher.ContainerCopy, launcherRef, helperUID))
		}, launcher.RefusedVolume, launcher.RefusedAdmittedMismatch},
		{"helper replaced by an image with the same name", func(p *launcher.PodTemplate) {
			helperOf(p).Image = workloadRef
		}, launcher.RefusedAdmittedMismatch, launcher.RefusedAdmittedMismatch},
		{"designed volume replaced on disk", func(p *launcher.PodTemplate) {
			*volumeOf(p, launcher.VolumeSecrets) = diskVolume(launcher.VolumeSecrets)
		}, launcher.RefusedSecretsVolume, launcher.RefusedSecretsVolume},
		{"designed volume two times", func(p *launcher.PodTemplate) {
			p.Volumes = append(p.Volumes, memVolume(launcher.VolumeHandoff))
		}, launcher.RefusedVolume, launcher.RefusedVolume},
		{"second home volume as a hostPath volume", func(p *launcher.PodTemplate) {
			p.Volumes = append(p.Volumes, launcher.PodVolume{
				Name: launcher.VolumeHome, Kind: launcher.VolumeHostPath, Medium: "", SizeLimit: 0,
			})
		}, launcher.RefusedVolume, launcher.RefusedHostPath},
		{"second handoff volume and host network", func(p *launcher.PodTemplate) {
			p.Volumes = append(p.Volumes, memVolume(launcher.VolumeHandoff))
			p.HostNetwork = true
		}, launcher.RefusedVolume, launcher.RefusedSharedNamespace},
		{"second handoff volume and another field", func(p *launcher.PodTemplate) {
			p.Volumes = append(p.Volumes, memVolume(launcher.VolumeHandoff))
			p.OtherFields = []string{"spec.priorityClassName"}
		}, launcher.RefusedVolume, launcher.RefusedField},
		{"designed volume missing", func(p *launcher.PodTemplate) {
			p.Volumes = p.Volumes[1:]
		}, launcher.RefusedVolume, launcher.RefusedVolume},
		{"workload replaced by a sidecar", func(p *launcher.PodTemplate) {
			p.Containers[1] = sidecar()
			p.Volumes = append(p.Volumes, diskVolume("istio-envoy"))
		}, launcher.RefusedVolume, launcher.RefusedVolume},
		{"ephemeral container", func(p *launcher.PodTemplate) {
			p.EphemeralContainers = []launcher.PodContainer{container("debug", workloadRef, workloadUID)}
		}, launcher.RefusedVolume, launcher.RefusedVolume},
	}
}

// TestOperationAddedParts proves that the default pod check ignores a part
// that the cluster added and still refuses each change of a designed part,
// and that the strict pod check refuses each added part. Each case goes
// straight to CheckAdmittedPod.
func TestOperationAddedParts(t *testing.T) {
	t.Parallel()

	built := validPod()

	op, err := launcher.NewOperationPod(&built)
	if err != nil {
		t.Fatalf("NewOperationPod = %v", err)
	}

	for _, tc := range addedPartCases() {
		for check, want := range map[runner.PodCheck]launcher.PodRefusalCode{
			runner.PodCheckDesigned: tc.designed, runner.PodCheckStrict: tc.strict,
		} {
			t.Run(tc.name+"/"+string(check), func(t *testing.T) {
				t.Parallel()
				checkAddedPart(t, &op, tc.change, check, want)
			})
		}
	}
}

// checkAddedPart sends the valid pod with change straight to
// CheckAdmittedPod with check, and checks the result against want.
func checkAddedPart(
	t *testing.T, op *launcher.OperationPod, change func(p *launcher.PodTemplate), check runner.PodCheck,
	want launcher.PodRefusalCode,
) {
	t.Helper()

	admitted := validPod()
	change(&admitted)

	got := launcher.CheckAdmittedPod(op, &admitted, check)
	if want == accepted {
		if got != nil {
			t.Fatalf("CheckAdmittedPod = %v, want nil", got)
		}

		return
	}

	if code, ok := launcher.RefusalCodeOf(got); !ok || code != want {
		t.Fatalf("CheckAdmittedPod = %v, want the code %q", got, want)
	}
}

// TestOperationAddedPartsUnknownCheck proves that an empty or unknown pod
// check fails closed: it refuses an added part as the strict check does.
func TestOperationAddedPartsUnknownCheck(t *testing.T) {
	t.Parallel()

	built := validPod()

	op, err := launcher.NewOperationPod(&built)
	if err != nil {
		t.Fatalf("NewOperationPod = %v", err)
	}

	for _, check := range []runner.PodCheck{"", "lenient", "Designed", "designed "} {
		t.Run(string(check), func(t *testing.T) {
			t.Parallel()

			admitted := validPod()
			admitted.Containers = append(admitted.Containers, sidecar())
			admitted.Volumes = append(admitted.Volumes, diskVolume("istio-envoy"))

			got := launcher.CheckAdmittedPod(&op, &admitted, check)
			if code, ok := launcher.RefusalCodeOf(got); !ok || code != launcher.RefusedVolume {
				t.Fatalf("CheckAdmittedPod(%q) = %v, want the code %q", check, got, launcher.RefusedVolume)
			}
		})
	}
}

// TestOperationAddedPartsKeepsAdmitted proves that the check does not change
// the admitted pod that the caller passes.
func TestOperationAddedPartsKeepsAdmitted(t *testing.T) {
	t.Parallel()

	built := validPod()

	op, err := launcher.NewOperationPod(&built)
	if err != nil {
		t.Fatalf("NewOperationPod = %v", err)
	}

	admitted := validPod()
	admitted.Containers = append(admitted.Containers, sidecar())
	admitted.Volumes = append(admitted.Volumes, diskVolume("istio-envoy"))

	if err = launcher.CheckAdmittedPod(&op, &admitted, runner.PodCheckDesigned); err != nil {
		t.Fatalf("CheckAdmittedPod = %v", err)
	}

	if len(admitted.Containers) != 3 || len(admitted.Volumes) != 8 {
		t.Fatalf("the check changed the admitted pod: %d containers, %d volumes", len(admitted.Containers),
			len(admitted.Volumes))
	}
}
