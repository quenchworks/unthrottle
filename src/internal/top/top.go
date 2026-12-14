// Package top samples the kubelet's cAdvisor counters through the API server twice and lists the containers
// whose CPU limit throttled them most in between. It needs no unthrottle install, only get on nodes/proxy.
package top

import (
	"bytes"
	"context"
	"fmt"
	"io"
	"slices"
	"strconv"
	"sync"
	"text/tabwriter"
	"time"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/client-go/kubernetes"
)

type key struct{ ns, pod, container string }

type counters struct {
	periods, throttled float64
	quota, period      float64
}

type Row struct {
	Namespace, Pod, Container string
	Periods                   float64
	Ratio                     float64 // throttled periods / periods over the sample
	LimitCores                float64 // 0 when the container has no CPU limit
}

// Run samples every node, waits interval, samples again and writes the n most throttled containers to w.
func Run(ctx context.Context, kube kubernetes.Interface, namespace string, interval time.Duration, n int, w io.Writer) error {
	nodes, err := kube.CoreV1().Nodes().List(ctx, metav1.ListOptions{})
	if err != nil {
		return fmt.Errorf("list nodes: %w", err)
	}
	names := make([]string, len(nodes.Items))
	for i, nd := range nodes.Items {
		names[i] = nd.Name
	}
	before, err := sample(ctx, kube, names)
	if err != nil {
		return err
	}
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-time.After(interval):
	}
	after, err := sample(ctx, kube, names)
	if err != nil {
		return err
	}
	rows := Diff(before, after, namespace)
	if len(rows) > n {
		rows = rows[:n]
	}
	tw := tabwriter.NewWriter(w, 0, 4, 2, ' ', 0)
	fmt.Fprintln(tw, "NAMESPACE\tPOD\tCONTAINER\tTHROTTLED\tPERIODS\tLIMIT")
	for _, r := range rows {
		limit := "none"
		if r.LimitCores > 0 {
			limit = strconv.FormatFloat(r.LimitCores, 'f', -1, 64)
		}
		fmt.Fprintf(tw, "%s\t%s\t%s\t%.1f%%\t%.0f\t%s\n", r.Namespace, r.Pod, r.Container, r.Ratio*100, r.Periods, limit)
	}
	return tw.Flush()
}

// sample reads cAdvisor from every node, 16 at a time. A node that fails is skipped, so one NotReady node does
// not hide the rest; only all of them failing is an error.
func sample(ctx context.Context, kube kubernetes.Interface, nodes []string) (map[key]counters, error) {
	var (
		mu       sync.Mutex
		wg       sync.WaitGroup
		out      = map[key]counters{}
		failures int
		lastErr  error
		sem      = make(chan struct{}, 16)
	)
	for _, nd := range nodes {
		wg.Add(1)
		sem <- struct{}{}
		go func() {
			defer func() { <-sem; wg.Done() }()
			b, err := kube.CoreV1().RESTClient().Get().AbsPath("/api/v1/nodes", nd, "proxy/metrics/cadvisor").DoRaw(ctx)
			mu.Lock()
			defer mu.Unlock()
			if err != nil {
				failures++
				lastErr = fmt.Errorf("node %s: %w", nd, err)
				return
			}
			Parse(b, out)
		}()
	}
	wg.Wait()
	if len(nodes) > 0 && failures == len(nodes) {
		return nil, lastErr
	}
	return out, nil
}

var families = map[string]func(*counters, float64){
	"container_cpu_cfs_periods_total":           func(c *counters, v float64) { c.periods = v },
	"container_cpu_cfs_throttled_periods_total": func(c *counters, v float64) { c.throttled = v },
	"container_spec_cpu_quota":                  func(c *counters, v float64) { c.quota = v },
	"container_spec_cpu_period":                 func(c *counters, v float64) { c.period = v },
}

// Parse adds the CFS counters of every named container in a Prometheus text exposition to out.
func Parse(b []byte, out map[key]counters) {
	for len(b) > 0 {
		var line []byte
		if i := bytes.IndexByte(b, '\n'); i >= 0 {
			line, b = b[:i], b[i+1:]
		} else {
			line, b = b, nil
		}
		open := bytes.IndexByte(line, '{')
		closing := bytes.LastIndexByte(line, '}')
		if open < 0 || closing < open {
			continue
		}
		set, ok := families[string(line[:open])]
		if !ok {
			continue
		}
		k := key{label(line[open+1:closing], "namespace"), label(line[open+1:closing], "pod"), label(line[open+1:closing], "container")}
		if k.container == "" || k.container == "POD" || k.pod == "" {
			continue
		}
		fields := bytes.Fields(line[closing+1:])
		if len(fields) == 0 {
			continue
		}
		v, err := strconv.ParseFloat(string(fields[0]), 64)
		if err != nil {
			continue
		}
		c := out[k]
		set(&c, v)
		out[k] = c
	}
}

// label returns the value of name in a label set such as a="x",b="y". cAdvisor values carry no escaped quotes.
func label(set []byte, name string) string {
	for len(set) > 0 {
		eq := bytes.IndexByte(set, '=')
		if eq < 0 || eq+1 >= len(set) || set[eq+1] != '"' {
			return ""
		}
		end := bytes.IndexByte(set[eq+2:], '"')
		if end < 0 {
			return ""
		}
		if string(bytes.TrimSpace(set[:eq])) == name {
			return string(set[eq+2 : eq+2+end])
		}
		set = bytes.TrimLeft(set[eq+2+end+1:], ",")
	}
	return ""
}

// Diff turns two samples into rows, most throttled first, for containers that ran CFS periods in between.
func Diff(before, after map[key]counters, namespace string) []Row {
	var rows []Row
	for k, a := range after {
		if namespace != "" && k.ns != namespace {
			continue
		}
		b, ok := before[k]
		if !ok || a.periods < b.periods {
			continue // new or restarted container: no baseline
		}
		dp := a.periods - b.periods
		if dp == 0 {
			continue
		}
		r := Row{Namespace: k.ns, Pod: k.pod, Container: k.container, Periods: dp, Ratio: (a.throttled - b.throttled) / dp}
		if a.quota > 0 && a.period > 0 {
			r.LimitCores = a.quota / a.period
		}
		rows = append(rows, r)
	}
	slices.SortFunc(rows, func(x, y Row) int {
		if x.Ratio != y.Ratio {
			if x.Ratio > y.Ratio {
				return -1
			}
			return 1
		}
		if x.Namespace+x.Pod+x.Container < y.Namespace+y.Pod+y.Container {
			return -1
		}
		return 1
	})
	return rows
}
