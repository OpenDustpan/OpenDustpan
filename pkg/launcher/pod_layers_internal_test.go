package launcher

import (
	"slices"
	"testing"

	"opendustpan.org/opendustpan/pkg/runner"
)

const (
	layerImage = "registry.example/opendustpan/launcher@sha256:" +
		"0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef"
	layerAdded = "aws-iam-token"
)

func layerContainer(name string, uid int64, env []PodEnv, mounts ...PodMount) PodContainer {
	return PodContainer{
		Name: name, Image: layerImage, RunAsUser: uid, RunAsGroup: uid, RunAsNonRoot: true, Privileged: false,
		AllowPrivilegeEscalation: false, AddCapabilities: nil, DropCapabilities: []string{"ALL"}, Mounts: mounts,
		Env: env,
	}
}

func layerMount(vol, p string, ro bool) PodMount { return PodMount{Volume: vol, Path: p, ReadOnly: ro} }

func layerVolume(name string, kind VolumeKind, medium string, limit int64) PodVolume {
	return PodVolume{Name: name, Kind: kind, Medium: medium, SizeLimit: limit}
}

// layerPod returns a designed pod of an operation, with one added volume
// that no container mounts.
func layerPod() PodTemplate {
	const limit = 16 << 20

	return PodTemplate{
		ShareProcessNamespace: false, HostNetwork: false, HostPID: false, HostIPC: false,
		ServiceAccount: "unit-build", AutomountServiceAccountToken: false, SeccompRuntimeDefault: true,
		FSGroup: 0, SupplementalGroups: nil, OtherFields: nil, EphemeralContainers: nil,
		InitContainers: []PodContainer{
			layerContainer(ContainerCopy, 10001, nil, layerMount(VolumeLauncher, "/dustpan/bin", false)),
		},
		Containers: []PodContainer{
			layerContainer(ContainerHelper, 10001, []PodEnv{{Name: "HANDOFF_SOCKET", Value: "/dustpan/handoff/s"}},
				layerMount(VolumeCheckout, "/work", false),
				layerMount(VolumeHandoff, "/dustpan/handoff", false),
				layerMount(VolumePrivate, "/dustpan/private", false),
				layerMount(VolumeToken, "/var/run/secrets/opendustpan", true)),
			layerContainer(ContainerWorkload, 10002, []PodEnv{{Name: "HOME", Value: "/home/workload"}},
				layerMount(VolumeCheckout, "/work", false),
				layerMount(VolumeSecrets, "/dustpan/secrets", false),
				layerMount(VolumeHandoff, "/dustpan/handoff", true),
				layerMount(VolumeHome, "/home/workload", false),
				layerMount(VolumeLauncher, "/dustpan/bin", true)),
		},
		Volumes: []PodVolume{
			layerVolume(VolumeCheckout, VolumeEmptyDir, "", 0),
			layerVolume(VolumeSecrets, VolumeEmptyDir, MediumMemory, limit),
			layerVolume(VolumeHandoff, VolumeEmptyDir, MediumMemory, limit),
			layerVolume(VolumePrivate, VolumeEmptyDir, MediumMemory, limit),
			layerVolume(VolumeToken, VolumeProjected, "", 0),
			layerVolume(VolumeHome, VolumeEmptyDir, "", 0),
			layerVolume(VolumeLauncher, VolumeEmptyDir, "", 0),
		},
	}
}

// layerAdmitted returns layerPod with the volume layerAdded, changed by
// change.
func layerAdmitted(change func(p *PodTemplate)) PodTemplate {
	p := layerPod()
	p.Volumes = append(p.Volumes, layerVolume(layerAdded, VolumeProjected, "", 0))
	change(&p)

	return p
}

func addMount(c int, m PodMount) func(p *PodTemplate) {
	return func(p *PodTemplate) { p.Containers[c].Mounts = append(p.Containers[c].Mounts, m) }
}

func addEnv(e PodEnv) func(p *PodTemplate) {
	return func(p *PodTemplate) { p.Containers[workloadIdx].Env = append(p.Containers[workloadIdx].Env, e) }
}

const (
	helperIdx   = 0
	workloadIdx = 1
)

// layerCase is one hostile admitted pod, and whether each layer refuses it
// alone.
type layerCase struct {
	name   string
	change func(p *PodTemplate)
	// parts and reach are true when design.parts or checkAddedReach must
	// refuse the pod alone, with RefusedVolume.
	parts, reach bool
}

// layerCases returns one hostile case for each limit of a part that the
// cluster adds.
func layerCases() []layerCase {
	return []layerCase{
		// It mounts a designed volume, in any container.
		{"designed volume in the helper", addMount(helperIdx, layerMount(VolumeSecrets, "/steal", true)), true, true},
		{"designed volume two times", addMount(workloadIdx, layerMount(VolumeCheckout, "/other", true)), true, true},
		{"designed volume in an added container", func(p *PodTemplate) {
			p.Containers = append(
				p.Containers,
				layerContainer("mesh", 1337, nil, layerMount(VolumeHandoff, "/h", true)),
			)
		}, true, true},
		{"designed volume in an added init container", func(p *PodTemplate) {
			p.InitContainers = append(p.InitContainers,
				layerContainer("init", 1337, nil, layerMount(VolumeLauncher, "/bin", false)))
		}, true, true},
		// It is a mount that is not read-only, or that mounts a volume that is
		// neither designed nor added.
		{"added mount with write access", addMount(workloadIdx, layerMount(layerAdded, "/aws", false)), true, true},
		{"added mount of no volume", addMount(workloadIdx, layerMount("ghost", "/ghost", true)), true, true},
		// Its path is, is inside, or holds a designed mount path.
		{"added mount on a designed path", addMount(workloadIdx, layerMount(layerAdded, "/work", true)), true, true},
		{
			"added mount inside a designed path",
			addMount(workloadIdx, layerMount(layerAdded, "/dustpan/secrets/x", true)), true, true,
		},
		{
			"added mount that holds a designed path", addMount(helperIdx, layerMount(layerAdded, "/dustpan", true)),
			true, true,
		},
		{
			"added mount at a path that is not clean",
			addMount(workloadIdx, layerMount(layerAdded, "/aws/../work", true)), true, true,
		},
		{
			"added mount at a path with a trailing slash", addMount(workloadIdx, layerMount(layerAdded, "/aws/", true)),
			true, true,
		},
		{
			"added mount at a path with two slashes", addMount(workloadIdx, layerMount(layerAdded, "//aws", true)),
			true, true,
		},
		{"added mount at a dot path", addMount(workloadIdx, layerMount(layerAdded, "/aws/.", true)), true, true},
		{"added mount at a relative path", addMount(workloadIdx, layerMount(layerAdded, "aws", true)), true, true},
		{"added mount at an empty path", addMount(workloadIdx, layerMount(layerAdded, "", true)), true, true},
		// It takes the name of a designed environment variable.
		{"designed env var two times", addEnv(PodEnv{Name: "HOME", Value: "/tmp"}), true, true},
		{
			"env var of the helper in the workload", addEnv(PodEnv{Name: "HANDOFF_SOCKET", Value: "/s"}),
			true, true,
		},
		{"env var name that is not valid", addEnv(PodEnv{Name: "A=B", Value: ""}), true, true},
		// It takes the name of a designed container or volume.
		{"added container with a designed name in another list", func(p *PodTemplate) {
			p.InitContainers = append(p.InitContainers, layerContainer(ContainerWorkload, 10002, nil))
		}, true, true},
		{"added ephemeral container with a designed name", func(p *PodTemplate) {
			p.EphemeralContainers = append(p.EphemeralContainers, layerContainer(ContainerHelper, 10001, nil))
		}, false, true},
		{"designed container moved to the init containers", func(p *PodTemplate) {
			p.InitContainers = append(p.InitContainers, p.Containers[workloadIdx])
			p.Containers = p.Containers[:workloadIdx]
		}, true, true},
		{"added container with a designed name two times", func(p *PodTemplate) {
			p.Containers = append(p.Containers, layerContainer(ContainerWorkload, 10002, nil))
		}, false, true},
		{"added volume with a designed name", func(p *PodTemplate) {
			p.Volumes = append(p.Volumes, layerVolume(VolumeSecrets, VolumeEmptyDir, "", 0))
		}, true, false},
	}
}

// TestLayerPartsAccepts proves that design.parts keeps only the designed
// mounts and environment variables of a container with added ones.
func TestLayerPartsAccepts(t *testing.T) {
	t.Parallel()

	want := layerPod()
	d := newDesign(&want, runner.PodCheckDesigned)

	admitted := layerAdmitted(func(p *PodTemplate) {
		addMount(workloadIdx, layerMount(layerAdded, "/var/run/secrets/aws", true))(p)
		addEnv(PodEnv{Name: "AWS_ROLE_ARN", Value: "arn"})(p)
	})

	got, err := d.parts(&admitted)
	if err != nil {
		t.Fatalf("parts = %v", err)
	}

	if !samePod(&want, &got) {
		t.Fatalf("parts kept an added part: %+v", got.Containers[workloadIdx])
	}

	if err = checkAddedReach(&want, &admitted); err != nil {
		t.Fatalf("checkAddedReach = %v", err)
	}
}

// TestLayerParts sends each hostile case straight to design.parts, as if
// each other layer failed.
func TestLayerParts(t *testing.T) {
	t.Parallel()

	want := layerPod()

	for _, tc := range layerCases() {
		if !tc.parts {
			continue
		}

		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			d := newDesign(&want, runner.PodCheckDesigned)
			admitted := layerAdmitted(tc.change)

			_, err := d.parts(&admitted)
			if code, ok := RefusalCodeOf(err); !ok || code != RefusedVolume {
				t.Fatalf("parts = %v, want the code %q", err, RefusedVolume)
			}
		})
	}
}

// TestLayerReach sends each hostile case straight to checkAddedReach, as if
// each other layer failed.
func TestLayerReach(t *testing.T) {
	t.Parallel()

	want := layerPod()

	for _, tc := range layerCases() {
		if !tc.reach {
			continue
		}

		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			admitted := layerAdmitted(tc.change)

			err := checkAddedReach(&want, &admitted)
			if code, ok := RefusalCodeOf(err); !ok || code != RefusedVolume {
				t.Fatalf("checkAddedReach = %v, want the code %q", err, RefusedVolume)
			}
		})
	}
}

// TestLayerPartsStrict proves that design.trim refuses each added mount and
// each added environment variable with the strict pod check and with an
// unknown pod check, as if keep called it for the strict check.
func TestLayerPartsStrict(t *testing.T) {
	t.Parallel()

	want := layerPod()

	for _, check := range []runner.PodCheck{runner.PodCheckStrict, "", "Designed"} {
		for name, change := range map[string]func(p *PodTemplate){
			"added mount": addMount(workloadIdx, layerMount(layerAdded, "/var/run/secrets/aws", true)),
			"added env":   addEnv(PodEnv{Name: "AWS_ROLE_ARN", Value: "arn"}),
		} {
			t.Run(name+"/"+string(check), func(t *testing.T) {
				t.Parallel()

				d := newDesign(&want, check)
				admitted := layerAdmitted(change)

				_, err := d.trim(&want.Containers[workloadIdx], &admitted.Containers[workloadIdx],
					map[string]bool{layerAdded: true})
				if code, ok := RefusalCodeOf(err); !ok || code != RefusedVolume {
					t.Fatalf("trim = %v, want the code %q", err, RefusedVolume)
				}
			})
		}
	}
}

// TestLayerStrictKeepsCodes proves that design.parts keeps each designed
// container whole with the strict pod check, so that the shared checks
// refuse an added mount or environment variable with the codes that the
// strict check always had, and that an added container with a designed name
// in another list keeps the code admitted-mismatch.
func TestLayerStrictKeepsCodes(t *testing.T) {
	t.Parallel()

	want := layerPod()
	d := newDesign(&want, runner.PodCheckStrict)

	admitted := layerPod()
	addEnv(PodEnv{Name: "AWS_ROLE_ARN", Value: "arn"})(&admitted)

	got, err := d.parts(&admitted)
	if err != nil {
		t.Fatalf("parts = %v, want the container kept whole", err)
	}

	if len(got.Containers[workloadIdx].Env) != 2 {
		t.Fatalf("parts trimmed the workload with the strict check: %+v", got.Containers[workloadIdx].Env)
	}

	admitted = layerPod()
	admitted.InitContainers = append(admitted.InitContainers, layerContainer(ContainerWorkload, 10002, nil))

	_, err = d.parts(&admitted)
	if code, ok := RefusalCodeOf(err); !ok || code != RefusedAdmittedMismatch {
		t.Fatalf("parts = %v, want the code %q", err, RefusedAdmittedMismatch)
	}
}

// TestLayerSamePodEnv proves that the comparison refuses a changed, a
// deleted, an added or a moved environment variable of a designed container.
func TestLayerSamePodEnv(t *testing.T) {
	t.Parallel()

	want := layerPod()

	for name, change := range map[string]func(p *PodTemplate){
		"changed": func(p *PodTemplate) { p.Containers[workloadIdx].Env[0].Value = "/tmp" },
		"deleted": func(p *PodTemplate) { p.Containers[workloadIdx].Env = nil },
		"added":   addEnv(PodEnv{Name: "AWS_ROLE_ARN", Value: "arn"}),
		"renamed": func(p *PodTemplate) { p.Containers[workloadIdx].Env[0].Name = "HOMEX" },
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			got := layerPod()
			change(&got)

			if samePod(&want, &got) {
				t.Fatal("samePod = true, want false")
			}
		})
	}
}

// TestLayerAddedMountStrict sends an added read-only mount of an added volume
// straight to design.checkAddedMount with the strict pod check, as if
// splitVolumes had kept the added volume.
func TestLayerAddedMountStrict(t *testing.T) {
	t.Parallel()

	want := layerPod()
	d := newDesign(&want, runner.PodCheckStrict)
	m := layerMount(layerAdded, "/var/run/secrets/aws", true)

	err := d.checkAddedMount(ContainerWorkload, &m, map[string]bool{layerAdded: true})
	if code, ok := RefusalCodeOf(err); !ok || code != RefusedVolume {
		t.Fatalf("checkAddedMount = %v, want the code %q", err, RefusedVolume)
	}
}

// TestLayerEnvReference sends an added environment variable that a designed
// value names with $(NAME) straight to design.parts and to checkAddedReach,
// as if checkEnv had accepted the designed value.
func TestLayerEnvReference(t *testing.T) {
	t.Parallel()

	want := layerPod()
	want.Containers[workloadIdx].Env[0].Value = "$(PREFIX)/home"

	for name, at := range map[string]int{"before": 0, "after": 1} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			admitted := layerAdmitted(func(p *PodTemplate) {
				p.Containers[workloadIdx].Env = slices.Clone(want.Containers[workloadIdx].Env)
				p.Containers[workloadIdx].Env = slices.Insert(p.Containers[workloadIdx].Env, at,
					PodEnv{Name: "PREFIX", Value: "/dustpan/secrets"})
			})

			d := newDesign(&want, runner.PodCheckDesigned)
			if _, err := d.parts(&admitted); !isVolume(err) {
				t.Fatalf("parts = %v, want the code %q", err, RefusedVolume)
			}

			if err := checkAddedReach(&want, &admitted); !isVolume(err) {
				t.Fatalf("checkAddedReach = %v, want the code %q", err, RefusedVolume)
			}
		})
	}
}

func isVolume(err error) bool {
	code, ok := RefusalCodeOf(err)

	return ok && code == RefusedVolume
}
