package cgroup

import (
	"fmt"
	"os"
	"path/filepath"
	"testing"
)

// BenchmarkScan walks a node-sized tree: 110 pods x 3 containers (plus the pause container) under kubelet.slice,
// and 200 unrelated system services.
func BenchmarkScan(b *testing.B) {
	root := b.TempDir()
	stat := []byte("usage_usec 900\nuser_usec 800\nsystem_usec 100\nnr_periods 200\nnr_throttled 50\nthrottled_usec 7000\nnr_bursts 0\nburst_usec 0\n")
	mk := func(dir string) {
		os.MkdirAll(dir, 0o755)
		os.WriteFile(filepath.Join(dir, "cpu.stat"), stat, 0o644)
		os.WriteFile(filepath.Join(dir, "cpu.max"), []byte("50000 100000\n"), 0o644)
		for _, f := range []string{"cgroup.procs", "memory.current", "memory.max", "io.stat", "pids.current", "cpu.weight", "cpu.pressure", "memory.stat"} {
			os.WriteFile(filepath.Join(dir, f), []byte("0\n"), 0o644)
		}
	}
	for p := 0; p < 110; p++ {
		pod := fmt.Sprintf("kubelet.slice/kubelet-kubepods.slice/kubelet-kubepods-burstable.slice/kubelet-kubepods-burstable-pod%08x_0000_1111_2222_333344445555.slice", p)
		mk(filepath.Join(root, pod))
		for c := 0; c < 4; c++ {
			mk(filepath.Join(root, pod, fmt.Sprintf("cri-containerd-%064x.scope", p*10+c)))
		}
	}
	for s := 0; s < 200; s++ {
		mk(filepath.Join(root, fmt.Sprintf("system.slice/svc-%d.service", s)))
	}
	b.ResetTimer()
	for b.Loop() {
		got, err := Scan(root)
		if err != nil || len(got) != 440 {
			b.Fatalf("%d %v", len(got), err)
		}
	}
}
