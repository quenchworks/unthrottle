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
	// interface files of a controller the scanner does not know (dmem on kernel 6.13+, or a future one) sit
	// next to cgroups at every level; a GitHub runner's dmem.max once aborted the whole scan
	for _, d := range []string{"kubepods.slice", "kubelet.slice/kubelet-kubepods.slice", "kubepods/pod9b2c3d4e-0000-1111-2222-333344445555"} {
		os.WriteFile(filepath.Join(root, d, "dmem.max"), []byte("max\n"), 0o644)
		os.WriteFile(filepath.Join(root, d, "futurectl.stat"), []byte("x 1\n"), 0o644)
	}

	// PSI on the systemd container only; the others have no cpu.pressure (PSI off) and must still be read
	sysd := filepath.Join(root, "kubepods.slice/kubepods-burstable.slice/kubepods-burstable-pod1b2c3d4e_0000_1111_2222_333344445555.slice/cri-containerd-"+id+".scope")
	os.WriteFile(filepath.Join(sysd, "cpu.pressure"), []byte("some avg10=1.50 avg60=0.80 avg300=0.20 total=4200\nfull avg10=0.40 avg60=0.10 avg300=0.00 total=900\n"), 0o644)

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
	if s.PressureSomeUsec != 4200 || s.PressureFullUsec != 900 {
		t.Fatalf("cpu.pressure totals parsed wrong: %+v", s)
	}
	if u := byPod["9b2c3d4e-0000-1111-2222-333344445555"]; u.ContainerID != id {
		t.Fatalf("cgroupfs cgroup parsed wrong: %+v", u)
	}
	if k := byPod["5b2c3d4e-0000-1111-2222-333344445555"]; k.ContainerID != id || k.Periods != 200 {
		t.Fatalf("kubelet.slice cgroup parsed wrong: %+v", k)
	}
}

func TestScanV1(t *testing.T) {
	root := t.TempDir()
	id := "0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef"
	cpu := filepath.Join(root, "cpu,cpuacct")
	dir := filepath.Join(cpu, "kubepods/burstable/pod1b2c3d4e-0000-1111-2222-333344445555", id)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	os.WriteFile(filepath.Join(cpu, "cpu.stat"), []byte("nr_periods 0\nnr_throttled 0\nthrottled_time 0\n"), 0o644)
	os.WriteFile(filepath.Join(dir, "cpu.stat"), []byte("nr_periods 200\nnr_throttled 50\nthrottled_time 7000000\n"), 0o644)
	os.WriteFile(filepath.Join(dir, "cpuacct.usage"), []byte("900000\n"), 0o644)
	os.WriteFile(filepath.Join(dir, "tasks"), []byte("1\n"), 0o644)
	os.MkdirAll(filepath.Join(root, "memory/kubepods"), 0o755)

	got, err := Scan(root)
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 1 {
		t.Fatalf("want 1 container cgroup, got %d: %+v", len(got), got)
	}
	s := got[0]
	if s.PodUID != "1b2c3d4e-0000-1111-2222-333344445555" || s.ContainerID != id || s.Periods != 200 || s.Throttled != 50 || s.ThrottledUsec != 7000 || s.UsageUsec != 900 {
		t.Fatalf("v1 cgroup parsed wrong: %+v", s)
	}
}
