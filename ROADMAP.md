# Roadmap

What comes next, in rough order. Each line is one change someone can pick up. Shipped changes are in
[CHANGELOG.md](CHANGELOG.md).

## Next

- **Burst-aware judgement.** Read `nr_bursts` and `burst_usec`. Kubernetes has no field for `cpu.max.burst` yet,
  so this waits for a KEP that lets a pod ask for burst; until then the counters would always read zero.
