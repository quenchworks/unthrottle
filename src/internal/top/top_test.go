package top

import "testing"

func TestParseDiff(t *testing.T) {
	sample := func(periods, throttled string) map[key]counters {
		out := map[key]counters{}
		Parse([]byte(`# HELP container_cpu_cfs_periods_total Number of elapsed enforcement period intervals.
# TYPE container_cpu_cfs_periods_total counter
container_cpu_cfs_periods_total{container="burn",id="/kubepods/x",image="busybox",name="abc",namespace="shop",pod="burn-1"} `+periods+` 1797275000000
container_cpu_cfs_throttled_periods_total{container="burn",id="/kubepods/x",image="busybox",name="abc",namespace="shop",pod="burn-1"} `+throttled+` 1797275000000
container_spec_cpu_quota{container="burn",id="/kubepods/x",image="busybox",name="abc",namespace="shop",pod="burn-1"} 20000
container_spec_cpu_period{container="burn",id="/kubepods/x",image="busybox",name="abc",namespace="shop",pod="burn-1"} 100000
container_cpu_cfs_periods_total{container="web",id="/kubepods/y",namespace="shop",pod="web-1"} `+periods+`
container_cpu_cfs_throttled_periods_total{container="web",id="/kubepods/y",namespace="shop",pod="web-1"} 5
container_cpu_cfs_periods_total{container="",id="/kubepods/x",namespace="shop",pod="burn-1"} 999
container_cpu_cfs_periods_total{container="POD",id="/kubepods/p",namespace="shop",pod="burn-1"} 999
container_cpu_cfs_periods_total{container="app",id="/kubepods/z",namespace="other",pod="app-1"} `+periods+`
container_memory_usage_bytes{container="burn",namespace="shop",pod="burn-1"} 1e+06
`), out)
		return out
	}
	before, after := sample("100", "10"), sample("300", "160")
	if len(before) != 3 {
		t.Fatalf("want 3 named containers, got %d: %+v", len(before), before)
	}
	rows := Diff(before, after, "shop")
	if len(rows) != 2 {
		t.Fatalf("want 2 rows in shop, got %+v", rows)
	}
	if r := rows[0]; r.Pod != "burn-1" || r.Container != "burn" || r.Periods != 200 || r.Ratio != 0.75 || r.LimitCores != 0.2 {
		t.Fatalf("burn row wrong: %+v", r)
	}
	if r := rows[1]; r.Container != "web" || r.Ratio != 0 || r.LimitCores != 0 {
		t.Fatalf("web row wrong: %+v", r)
	}
	if rows := Diff(after, before, ""); len(rows) != 0 {
		t.Fatalf("a counter that went backwards (restart) must be skipped: %+v", rows)
	}
}
