package launcher_test

import (
	"testing"

	"opendustpan.org/opendustpan/pkg/launcher"
	"opendustpan.org/opendustpan/pkg/runner"
)

// The parts that a cloud workload identity webhook adds: a projected token
// volume, a read-only mount of it and two environment variables in each
// container.
const (
	identityVolume = "aws-iam-token"
	identityPath   = "/var/run/secrets/eks.amazonaws.com/serviceaccount"
)

func identityEnv() []launcher.PodEnv {
	return []launcher.PodEnv{
		{Name: "AWS_ROLE_ARN", Value: "arn:aws:iam::111122223333:role/runner"},
		{Name: "AWS_WEB_IDENTITY_TOKEN_FILE", Value: identityPath + "/token"},
	}
}

// addIdentity adds the parts of a workload identity webhook to each designed
// container of p.
func addIdentity(p *launcher.PodTemplate) {
	p.Volumes = append(p.Volumes, launcher.PodVolume{
		Name: identityVolume, Kind: launcher.VolumeProjected, Medium: "", SizeLimit: 0,
	})

	for _, c := range []*launcher.PodContainer{&p.InitContainers[0], helperOf(p), workloadOf(p)} {
		c.Mounts = append(c.Mounts, mount(identityVolume, identityPath, true))
		c.Env = append(c.Env, identityEnv()...)
	}
}

// addedMount adds the volume identityVolume and a mount of it at mountPath
// in the workload.
func addedMount(mountPath string, ro bool) func(p *launcher.PodTemplate) {
	return func(p *launcher.PodTemplate) {
		p.Volumes = append(p.Volumes, diskVolume(identityVolume))
		workloadOf(p).Mounts = append(workloadOf(p).Mounts, mount(identityVolume, mountPath, ro))
	}
}

// clusterPartCases returns one case for each limit of a part that the cluster
// adds to a designed container, and the parts that the default check accepts.
func clusterPartCases() []addedPartCase {
	return []addedPartCase{
		{"workload identity in each designed container", addIdentity, accepted, launcher.RefusedVolume},
		{"workload identity with designed parts in another order", func(p *launcher.PodTemplate) {
			addIdentity(p)
			w := workloadOf(p)
			w.Mounts[0], w.Mounts[len(w.Mounts)-1] = w.Mounts[len(w.Mounts)-1], w.Mounts[0]
			w.Env = append([]launcher.PodEnv{identityEnv()[0]}, w.Env[0])
		}, accepted, launcher.RefusedVolume},
		{"added env var only", func(p *launcher.PodTemplate) {
			workloadOf(p).Env = append(workloadOf(p).Env, identityEnv()[0])
		}, accepted, launcher.RefusedAdmittedMismatch},

		// It mounts a designed volume, in any container.
		{"added mount of the secrets volume in the helper", func(p *launcher.PodTemplate) {
			helperOf(p).Mounts = append(helperOf(p).Mounts, mount(launcher.VolumeSecrets, "/steal", true))
		}, launcher.RefusedVolume, launcher.RefusedVolume},
		{"added mount of the private volume in the workload", func(p *launcher.PodTemplate) {
			workloadOf(p).Mounts = append(workloadOf(p).Mounts, mount(launcher.VolumePrivate, "/steal", true))
		}, launcher.RefusedVolume, launcher.RefusedPrivateVolume},
		{"second mount of the checkout in the workload", func(p *launcher.PodTemplate) {
			workloadOf(p).Mounts = append(workloadOf(p).Mounts, mount(launcher.VolumeCheckout, "/other", true))
		}, launcher.RefusedVolume, launcher.RefusedVolume},
		{"added mount of the token in the copy container", func(p *launcher.PodTemplate) {
			c := &p.InitContainers[0]
			c.Mounts = append(c.Mounts, mount(launcher.VolumeToken, "/steal", true))
		}, launcher.RefusedVolume, launcher.RefusedVolume},

		// It is a mount that is not read-only, or that mounts a volume that is
		// neither designed nor added.
		{
			"added mount with write access", addedMount("/var/run/secrets/aws", false),
			launcher.RefusedVolume, launcher.RefusedVolume,
		},
		{"added mount of a volume that the pod does not have", func(p *launcher.PodTemplate) {
			workloadOf(p).Mounts = append(workloadOf(p).Mounts, mount("ghost", "/var/run/ghost", true))
		}, launcher.RefusedVolume, launcher.RefusedVolume},

		// Its path is a designed mount path, is inside one, or holds one.
		{
			"added mount on the checkout path", addedMount("/work", true),
			launcher.RefusedVolume, launcher.RefusedVolume,
		},
		{
			"added mount inside the secrets path", addedMount("/dustpan/secrets/aws", true),
			launcher.RefusedVolume, launcher.RefusedVolume,
		},
		{
			"added mount that holds the designed paths", addedMount("/dustpan", true),
			launcher.RefusedVolume, launcher.RefusedVolume,
		},
		{"added mount on the root", addedMount("/", true), launcher.RefusedVolume, launcher.RefusedVolume},
		{
			"added mount on a path of the helper", addedMount("/dustpan/private", true),
			launcher.RefusedVolume, launcher.RefusedVolume,
		},
		{
			"added mount at a path that is not clean", addedMount("/var/../work", true),
			launcher.RefusedVolume, launcher.RefusedVolume,
		},
		{"added mount at a relative path", addedMount("work", true), launcher.RefusedVolume, launcher.RefusedVolume},

		// It takes the name of a designed environment variable.
		{"added env var with the name of a designed env var", func(p *launcher.PodTemplate) {
			workloadOf(p).Env = append(workloadOf(p).Env, launcher.PodEnv{Name: "HOME", Value: "/tmp"})
		}, launcher.RefusedVolume, launcher.RefusedField},
		{"added env var first with the name of a designed env var", func(p *launcher.PodTemplate) {
			workloadOf(p).Env = append([]launcher.PodEnv{{Name: "HOME", Value: "/tmp"}}, workloadOf(p).Env...)
		}, launcher.RefusedVolume, launcher.RefusedField},
		{"added env var with the name of a designed env var of the helper", func(p *launcher.PodTemplate) {
			workloadOf(p).Env = append(workloadOf(p).Env, launcher.PodEnv{Name: "HANDOFF_SOCKET", Value: "/tmp/s"})
		}, launcher.RefusedVolume, launcher.RefusedAdmittedMismatch},
		{"added env var with a name that is not valid", func(p *launcher.PodTemplate) {
			workloadOf(p).Env = append(workloadOf(p).Env, launcher.PodEnv{Name: "1=BAD", Value: ""})
		}, launcher.RefusedVolume, launcher.RefusedField},

		// It takes the name of a designed container or volume.
		{"added volume with the name of the secrets volume", func(p *launcher.PodTemplate) {
			p.Volumes = append(p.Volumes, diskVolume(launcher.VolumeSecrets))
		}, launcher.RefusedVolume, launcher.RefusedVolume},
		{"added init container with the name of the workload and an added volume", func(p *launcher.PodTemplate) {
			p.InitContainers = append(p.InitContainers, container(launcher.ContainerWorkload, workloadRef, workloadUID))
			p.Volumes = append(p.Volumes, diskVolume(identityVolume))
		}, launcher.RefusedVolume, launcher.RefusedAdmittedMismatch},
		{
			"added init container with the name of the workload and a second secrets volume",
			func(p *launcher.PodTemplate) {
				p.InitContainers = append(
					p.InitContainers,
					container(launcher.ContainerWorkload, workloadRef, workloadUID),
				)
				p.Volumes = append(p.Volumes, diskVolume(launcher.VolumeSecrets))
			},
			launcher.RefusedVolume,
			launcher.RefusedAdmittedMismatch,
		},
		{"added container with the name of the workload", func(p *launcher.PodTemplate) {
			p.Containers = append(p.Containers, container(launcher.ContainerWorkload, workloadRef, workloadUID))
		}, launcher.RefusedVolume, launcher.RefusedVolume},

		// It changes or deletes a designed part.
		{"designed env var changed", func(p *launcher.PodTemplate) {
			workloadOf(p).Env[0].Value = "/tmp"
		}, launcher.RefusedAdmittedMismatch, launcher.RefusedAdmittedMismatch},
		{"designed env var deleted", func(p *launcher.PodTemplate) {
			workloadOf(p).Env = nil
		}, launcher.RefusedAdmittedMismatch, launcher.RefusedAdmittedMismatch},
		{"designed env var replaced by an added one", func(p *launcher.PodTemplate) {
			workloadOf(p).Env = identityEnv()
		}, launcher.RefusedAdmittedMismatch, launcher.RefusedAdmittedMismatch},
		{"designed mount deleted", func(p *launcher.PodTemplate) {
			workloadOf(p).Mounts = workloadOf(p).Mounts[1:]
		}, launcher.RefusedVolume, launcher.RefusedVolume},
		{"designed mount made writable", func(p *launcher.PodTemplate) {
			mountOf(workloadOf(p), launcher.VolumeHandoff).ReadOnly = false
		}, launcher.RefusedVolume, launcher.RefusedVolume},
		{"designed mount moved", func(p *launcher.PodTemplate) {
			mountOf(workloadOf(p), launcher.VolumeSecrets).Path = "/var/run/secrets/aws"
		}, launcher.RefusedAdmittedMismatch, launcher.RefusedAdmittedMismatch},
		{"command of the helper with the workload identity", func(p *launcher.PodTemplate) {
			addIdentity(p)
			p.OtherFields = []string{"spec.containers[helper].command"}
		}, launcher.RefusedField, launcher.RefusedVolume},
	}
}

// TestOperationClusterParts proves that the default pod check ignores a
// mount and an environment variable that the cluster adds to a designed
// container, and refuses each one that breaks a limit, with the code volume.
// The strict check refuses each added part with the codes that it always
// had. Each case goes straight to CheckAdmittedPod.
func TestOperationClusterParts(t *testing.T) {
	t.Parallel()

	built := validPod()

	op, err := launcher.NewOperationPod(&built)
	if err != nil {
		t.Fatalf("NewOperationPod = %v", err)
	}

	for _, tc := range clusterPartCases() {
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

// TestOperationClusterPartsKeepsAdmitted proves that the check does not
// change the mounts and the environment variables of the admitted pod.
func TestOperationClusterPartsKeepsAdmitted(t *testing.T) {
	t.Parallel()

	built := validPod()

	op, err := launcher.NewOperationPod(&built)
	if err != nil {
		t.Fatalf("NewOperationPod = %v", err)
	}

	admitted := validPod()
	addIdentity(&admitted)

	if err = launcher.CheckAdmittedPod(&op, &admitted, runner.PodCheckDesigned); err != nil {
		t.Fatalf("CheckAdmittedPod = %v", err)
	}

	if w := workloadOf(&admitted); len(w.Mounts) != 6 || len(w.Env) != 3 {
		t.Fatalf("the check changed the admitted workload: %d mounts, %d env vars", len(w.Mounts), len(w.Env))
	}
}

// TestOperationEnvNames proves that a new pod with an environment variable
// whose name is not valid, or that is there two times, is refused.
func TestOperationEnvNames(t *testing.T) {
	t.Parallel()

	checkRefused(t, []podCase{
		{"env var name with an equals sign", func(p *launcher.PodTemplate) {
			workloadOf(p).Env = append(workloadOf(p).Env, launcher.PodEnv{Name: "A=B", Value: ""})
		}, launcher.RefusedField},
		{"empty env var name", func(p *launcher.PodTemplate) {
			helperOf(p).Env = append(helperOf(p).Env, launcher.PodEnv{Name: "", Value: "x"})
		}, launcher.RefusedField},
		{"env var value that names another variable", func(p *launcher.PodTemplate) {
			workloadOf(p).Env[0].Value = "$(PREFIX)/home"
		}, launcher.RefusedField},
		{"env var value with an escaped reference", func(p *launcher.PodTemplate) {
			helperOf(p).Env[0].Value = "$$(PREFIX)"
		}, launcher.RefusedField},
		{"env var two times", func(p *launcher.PodTemplate) {
			workloadOf(p).Env = append(workloadOf(p).Env, launcher.PodEnv{Name: "HOME", Value: "/tmp"})
		}, launcher.RefusedField},
	})
}
