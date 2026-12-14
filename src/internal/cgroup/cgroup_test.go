package cgroup

import (
	"os"
	"path/filepath"
	"testing"
)

func TestScan(t *testing.T) {
	root := t.TempDir()
	id := "0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef"
	write := func(dir, stat, max string) {
		t.Helper()
		if err := os.MkdirAll(dir, 0o755); err != nil {
			t.Fatal(err)
		}
		os.WriteFile(filepath.Join(dir, "cpu.stat"), []byte(stat), 0o644)
		os.WriteFile(filepath.Join(dir, "cpu.max"), []byte(max), 0o644)
	}
	stat := "usage_usec 900\nuser_usec 800\nsystem_usec 100\nnr_periods 200\nnr_throttled 50\nthrottled_usec 7000\n"
	// systemd driver, containerd
	write(filepath.Join(root, "kubepods.slice/kubepods-burstable.slice/kubepods-burstable-pod1b2c3d4e_0000_1111_2222_333344445555.slice/cri-containerd-"+id+".scope"), stat, "50000 100000\n")
	// cgroupfs driver, guaranteed pod, no limit
	write(filepath.Join(root, "kubepods/pod9b2c3d4e-0000-1111-2222-333344445555/"+id), stat, "max 100000\n")
	// kubelet in its own slice (kind)
	write(filepath.Join(root, "kubelet.slice/kubelet-kubepods.slice/kubelet-kubepods-besteffort.slice/kubelet-kubepods-besteffort-pod5b2c3d4e_0000_1111_2222_333344445555.slice/cri-containerd-"+id+".scope"), stat, "20000 100000\n")
	// the pod-level cgroup and anything outside kubepods are skipped
	write(filepath.Join(root, "kubepods/pod9b2c3d4e-0000-1111-2222-333344445555"), stat, "max 100000\n")
	write(filepath.Join(root, "system.slice/docker-"+id+".scope"), stat, "max 100000\n")

	got, err := Scan(root)
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 3 {
		t.Fatalf("want 3 container cgroups, got %d: %+v", len(got), got)
	}
	byPod := map[string]Stat{}
	for _, s := range got {
		byPod[s.PodUID] = s
	}
	s := byPod["1b2c3d4e-0000-1111-2222-333344445555"]
	if s.ContainerID != id || s.Periods != 200 || s.Throttled != 50 || s.ThrottledUsec != 7000 || s.UsageUsec != 900 {
		t.Fatalf("systemd cgroup parsed wrong: %+v", s)
	}
	if u := byPod["9b2c3d4e-0000-1111-2222-333344445555"]; u.ContainerID != id {
		t.Fatalf("cgroupfs cgroup parsed wrong: %+v", u)
	}
	if k := byPod["5b2c3d4e-0000-1111-2222-333344445555"]; k.ContainerID != id || k.Periods != 200 {
		t.Fatalf("kubelet.slice cgroup parsed wrong: %+v", k)
	}
}
