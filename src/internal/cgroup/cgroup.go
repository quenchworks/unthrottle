// Package cgroup reads CPU throttling counters for Kubernetes containers from a cgroup v2 hierarchy, or from the
// cpu,cpuacct controller of a cgroup v1 one (Amazon Linux 2, RHEL 8).
//
// The kubelet lays containers out under kubepods, either systemd-style
// (kubepods.slice/kubepods-burstable.slice/kubepods-burstable-pod<uid>.slice/cri-containerd-<id>.scope) or
// cgroupfs-style (kubepods/burstable/pod<uid>/<id>). Both carry the pod UID and the 64-hex container ID in
// the path, which is all this package needs.
package cgroup

import (
	"bytes"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"unsafe"

	"golang.org/x/sys/unix"
)

// Stat is one container's cumulative CPU counters.
type Stat struct {
	PodUID      string
	ContainerID string
	// Cumulative counters from cpu.stat.
	UsageUsec     uint64
	Periods       uint64
	Throttled     uint64
	ThrottledUsec uint64
	// Cumulative stall time from cpu.pressure (PSI): some = at least one task waited for CPU, full = all did.
	// Zero when the kernel runs with PSI off.
	PressureSomeUsec uint64
	PressureFullUsec uint64
}

// Scan returns a Stat for every container cgroup under root. Only kubepods trees are read: kubepods* at the top,
// or one level down when the kubelet runs in its own slice (kind: kubelet.slice/kubelet-kubepods.slice).
// A v1 root (no cgroup.controllers) is read through its cpu,cpuacct mount, which has the same kubepods layout.
func Scan(root string) ([]Stat, error) {
	root = v1CPU(root)
	var out []Stat
	top, err := dirs(root)
	if err != nil {
		return nil, err
	}
	var buf [1024]byte
	for _, n := range top {
		switch {
		case strings.HasPrefix(n, "kubepods"):
			if err := walk(filepath.Join(root, n), "", &out, &buf); err != nil {
				return nil, err
			}
		case strings.Contains(n, "kube"):
			sub, err := dirs(filepath.Join(root, n))
			if err != nil {
				return nil, err
			}
			for _, m := range sub {
				if strings.Contains(m, "kubepods") {
					if err := walk(filepath.Join(root, n, m), "", &out, &buf); err != nil {
						return nil, err
					}
				}
			}
		}
	}
	return out, nil
}

// walk descends QoS slices until a pod directory names the pod UID, then reads each container below it,
// relative to the open pod directory so the kernel does not resolve the full path per container.
func walk(dir, uid string, out *[]Stat, buf *[1024]byte) error {
	d, names, err := list(dir)
	if err != nil || d == nil {
		return err
	}
	defer d.Close()
	for _, n := range names {
		if uid == "" {
			u := podUID(n)
			if err := walk(dir+"/"+n, u, out, buf); err != nil {
				return err
			}
			continue
		}
		id := containerID(n)
		if id == "" {
			continue
		}
		s, err := read(int(d.Fd()), n, "cpu.stat", buf)
		if os.IsNotExist(err) {
			continue // the container left between listing and reading
		}
		if err != nil {
			return err
		}
		if s.UsageUsec == 0 { // v1 keeps usage in cpuacct.usage, in nanoseconds
			if b, err := readSmall(int(d.Fd()), n, "cpuacct.usage", buf); err == nil {
				s.UsageUsec = atou(b) / 1000
			}
		}
		readPressure(int(d.Fd()), n, buf, &s) // optional: absent when PSI is off
		s.PodUID, s.ContainerID = uid, id
		*out = append(*out, s)
	}
	return nil
}

func v1CPU(root string) string {
	if _, err := os.Stat(filepath.Join(root, "cgroup.controllers")); err == nil {
		return root
	}
	for _, d := range []string{"cpu,cpuacct", "cpu"} {
		if _, err := os.Stat(filepath.Join(root, d, "cpu.stat")); err == nil {
			return filepath.Join(root, d)
		}
	}
	return root
}

func dirs(dir string) ([]string, error) {
	d, names, err := list(dir)
	if d != nil {
		d.Close()
	}
	return names, err
}

// list opens dir and returns it with its child cgroups. Readdirnames skips the per-entry stat; cgroup interface
// files are told apart by their controller prefix (cpu.stat, memory.max, ...). A vanished directory returns nil,
// and so does a file the prefix list missed (a newer kernel's controller): one unknown name must not end the scan.
func list(dir string) (*os.File, []string, error) {
	d, err := os.Open(dir)
	if err != nil {
		if os.IsNotExist(err) {
			return nil, nil, nil
		}
		return nil, nil, err
	}
	names, err := d.Readdirnames(-1)
	if err != nil {
		d.Close()
		if errors.Is(err, syscall.ENOTDIR) {
			return nil, nil, nil
		}
		return nil, nil, err
	}
	out := names[:0]
	for _, n := range names {
		if !isInterfaceFile(n) {
			out = append(out, n)
		}
	}
	return d, out, nil
}

func isInterfaceFile(n string) bool {
	ctrl, _, ok := strings.Cut(n, ".")
	if !ok {
		return false
	}
	switch ctrl {
	case "cgroup", "cpu", "cpuacct", "cpuset", "io", "memory", "pids", "hugetlb", "rdma", "misc", "dmem":
		return true
	}
	return false
}

// podUID finds pod<uid> in a cgroup name, with - (cgroupfs) or _ (systemd) separators, and returns it dashed.
func podUID(name string) string {
	for i := strings.Index(name, "pod"); i >= 0; {
		if u := name[i+3:]; len(u) >= 36 && isUID(u[:36]) {
			return strings.ReplaceAll(u[:36], "_", "-")
		}
		j := strings.Index(name[i+3:], "pod")
		if j < 0 {
			break
		}
		i += 3 + j
	}
	return ""
}

func isUID(u string) bool {
	for i := 0; i < 36; i++ {
		c := u[i]
		if i == 8 || i == 13 || i == 18 || i == 23 {
			if c != '-' && c != '_' {
				return false
			}
		} else if !isHex(c) {
			return false
		}
	}
	return true
}

// containerID takes the 64-hex ID from cri-containerd-<id>.scope, crio-<id>.scope or a bare <id>.
func containerID(name string) string {
	name = strings.TrimSuffix(name, ".scope")
	if len(name) < 64 {
		return ""
	}
	id := name[len(name)-64:]
	if len(name) > 64 && name[len(name)-65] != '-' {
		return ""
	}
	for i := 0; i < 64; i++ {
		if !isHex(id[i]) {
			return ""
		}
	}
	return id
}

func isHex(c byte) bool { return '0' <= c && c <= '9' || 'a' <= c && c <= 'f' }

func read(dirfd int, dir, file string, buf *[1024]byte) (Stat, error) {
	var s Stat
	b, err := readSmall(dirfd, dir, file, buf)
	if err != nil {
		return s, err
	}
	for len(b) > 0 {
		var line []byte
		if i := bytes.IndexByte(b, '\n'); i >= 0 {
			line, b = b[:i], b[i+1:]
		} else {
			line, b = b, nil
		}
		k, v, ok := bytes.Cut(line, []byte{' '})
		if !ok {
			continue
		}
		var dst *uint64
		switch string(k) { // the compiler does not allocate for a switch on string(bytes)
		case "usage_usec":
			dst = &s.UsageUsec
		case "nr_periods":
			dst = &s.Periods
		case "nr_throttled":
			dst = &s.Throttled
		case "throttled_usec":
			dst = &s.ThrottledUsec
		case "throttled_time": // v1, nanoseconds
			s.ThrottledUsec = atou(v) / 1000
			continue
		default:
			continue
		}
		*dst = atou(v)
	}
	return s, nil
}

var totalKey = []byte("total=") // package level: a literal here allocates per line

// readPressure takes the total= field of the some and full lines of a cpu.pressure file. Any error leaves the
// totals at zero: PSI is a kernel option (psi=0, CONFIG_PSI off) and its absence must not hide throttling.
func readPressure(dirfd int, dir string, buf *[1024]byte, s *Stat) {
	fd, err := openRel(dirfd, dir, "cpu.pressure", buf) // not readSmall: a missing file is normal, build no error
	if err != nil {
		return
	}
	n, err := unix.Read(fd, buf[:])
	unix.Close(fd)
	if err != nil {
		return
	}
	for b := buf[:n]; len(b) > 0; {
		var line []byte
		if i := bytes.IndexByte(b, '\n'); i >= 0 {
			line, b = b[:i], b[i+1:]
		} else {
			line, b = b, nil
		}
		kind, rest, _ := bytes.Cut(line, []byte{' '})
		_, total, ok := bytes.Cut(rest, totalKey)
		if !ok {
			continue
		}
		switch string(kind) {
		case "some":
			s.PressureSomeUsec = atou(total)
		case "full":
			s.PressureFullUsec = atou(total)
		}
	}
}

func atou(b []byte) uint64 {
	var n uint64
	for _, c := range b {
		if c < '0' || c > '9' {
			break
		}
		n = n*10 + uint64(c-'0')
	}
	return n
}

// readSmall reads a cgroup file (well under 1 KiB) into buf with raw syscalls: no *os.File per read.
func readSmall(dirfd int, dir, file string, buf *[1024]byte) ([]byte, error) {
	fd, err := openRel(dirfd, dir, file, buf)
	if err != nil {
		return nil, &os.PathError{Op: "open", Path: dir + "/" + file, Err: err}
	}
	n, err := unix.Read(fd, buf[:])
	unix.Close(fd)
	if err != nil {
		return nil, &os.PathError{Op: "read", Path: dir + "/" + file, Err: err}
	}
	return buf[:n], nil
}

// openRel opens dir/file below dirfd. The NUL-terminated path is built in buf, which the caller reuses for the
// file's contents once the kernel has the path: unix.Openat would allocate a copy of the path per call, and a
// scan opens two files per container.
func openRel(dirfd int, dir, file string, buf *[1024]byte) (int, error) {
	if len(dir)+len(file)+2 > len(buf) {
		return -1, unix.ENAMETOOLONG
	}
	n := copy(buf[:], dir)
	buf[n] = '/'
	n += 1 + copy(buf[n+1:], file)
	buf[n] = 0
	for {
		fd, _, e := unix.Syscall6(unix.SYS_OPENAT, uintptr(dirfd), uintptr(unsafe.Pointer(&buf[0])), uintptr(unix.O_RDONLY|unix.O_CLOEXEC), 0, 0, 0)
		if e == unix.EINTR {
			continue
		}
		if e != 0 {
			return -1, e
		}
		return int(fd), nil
	}
}
