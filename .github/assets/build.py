"""Writes architecture.drawio and flow.drawio. Export: make assets (drawio CLI). Labels are plain text (html=0)
so the SVG export keeps real <text> instead of rasterising HTML labels."""
from xml.sax.saxutils import quoteattr

INK, PAPER, MUTED, FILL = "#111111", "#ffffff", "#6b6b6b", "#f4f4f4"
SANS, MONO = "Helvetica", "Courier New"
cells, n = [], [0]


def nid():
    n[0] += 1
    return f"c{n[0]}"


def text(x, y, w, h, value, size=13, color=INK, bold=False, font=SANS):
    st = (f"text;html=0;fontFamily={font};fontSize={size};fontColor={color};align=left;"
          f"verticalAlign=top;spacing=0;fontStyle={1 if bold else 0};")
    cells.append(f'<mxCell id="{nid()}" value={quoteattr(value)} style="{st}" vertex="1" parent="1">'
                 f'<mxGeometry x="{x}" y="{y}" width="{w}" height="{h}" as="geometry"/></mxCell>')


def box(x, y, w, h, title="", body=(), fill=PAPER, fc=INK, dashed=False, mono=False):
    i = nid()
    st = (f"rounded=1;arcSize=6;html=0;fillColor={fill};strokeColor={INK};strokeWidth=1.5;"
          + ("dashed=1;" if dashed else ""))
    cells.append(f'<mxCell id="{i}" value="" style="{st}" vertex="1" parent="1">'
                 f'<mxGeometry x="{x}" y="{y}" width="{w}" height="{h}" as="geometry"/></mxCell>')
    if title:
        text(x + 14, y + 12, w - 28, 18, title, 13, fc, bold=True)
    if body:
        text(x + 14, y + 34, w - 28, h - 40, "\n".join(body), 11 if mono else 13, fc, font=MONO if mono else SANS)
    return i


def edge(s, t, label="", dashed=False, ex=None, ey=None, nx=None, ny=None):
    st = (f"edgeStyle=orthogonalEdgeStyle;rounded=1;html=0;strokeColor={INK};strokeWidth=1.5;endArrow=block;"
          f"endFill=1;fontFamily={MONO};fontSize=11;fontColor={MUTED};labelBackgroundColor={PAPER};"
          + ("dashed=1;" if dashed else ""))
    for k, v in (("exitX", ex), ("exitY", ey), ("entryX", nx), ("entryY", ny)):
        if v is not None:
            st += f"{k}={v};"
    cells.append(f'<mxCell id="{nid()}" value={quoteattr(label)} style="{st}" edge="1" parent="1" source="{s}" '
                 f'target="{t}"><mxGeometry relative="1" as="geometry"/></mxCell>')


def save(path, w, h):
    with open(path, "w") as f:
        f.write(f'<mxfile><diagram name="d"><mxGraphModel grid="0" page="1" pageWidth="{w}" pageHeight="{h}" '
                f'background="{PAPER}"><root><mxCell id="0"/><mxCell id="1" parent="0"/>{"".join(cells)}'
                f'</root></mxGraphModel></diagram></mxfile>')
    cells.clear()


# architecture
text(20, 10, 600, 30, "unthrottle", 22, bold=True)
box(20, 56, 330, 350, fill=FILL, dashed=True)
text(36, 64, 300, 18, "Every Linux node", 12, MUTED)
cg = box(40, 96, 290, 90, "cgroup v2", ["/sys/fs/cgroup/kubepods/…/cpu.stat", "nr_periods  nr_throttled",
                                         "throttled_usec  usage_usec"], mono=True)
agent = box(40, 232, 290, 150, "agent", ["DaemonSet, one per node", "reads cpu.stat, read-only",
                                          "pod watch cache, no API polling", "/metrics  /report  /healthz"])
edge(cg, agent, "read")
op = box(440, 150, 290, 190, "operator", ["Deployment, one replica", "sliding window per workload",
                                           "throttled: ≥ 5% of periods", "writes ThrottleReport and Events",
                                           "removes limits.cpu when opted in", "/metrics  /healthz"])
edge(agent, op, "GET /report", ex=1, ey=0.5, nx=0, ny=0.6)
api = box(830, 56, 260, 76, "Kubernetes API", ["ThrottleReport CRD, Events", "workload patch"], fill=FILL)
prom = box(830, 156, 260, 76, "Prometheus", ["scrapes agent + operator", "ServiceMonitor, PrometheusRule"], fill=FILL)
am = box(830, 256, 260, 60, "Alertmanager", ["CPULimitThrottling"], fill=FILL)
otel = box(830, 342, 260, 60, "OpenTelemetry collector", ["OTLP/HTTP push"], fill=FILL)
edge(op, api, "write", ex=1, ey=0.1, nx=0, ny=0.5)
edge(prom, op, "scrape", dashed=True, ex=0, ey=0.5, nx=1, ny=0.37)
edge(op, am, "alert", ex=1, ey=0.7, nx=0, ny=0.5)
edge(op, otel, "push", ex=1, ey=0.9, nx=0, ny=0.5)
save("architecture.drawio", 1110, 420)

# flow
text(20, 10, 900, 30, "From a throttled container to a fixed workload", 20, bold=True)
steps = [("Measure", ["agent samples every 10 s"]), ("Judge", ["10 min window", "≥ 300 runnable periods"]),
         ("Report", ["ThrottleReport, Event", "alert, metrics"]), ("Opt in", ["annotate the workload",
                                                                         "remove-cpu-limit=true"]),
         ("Fix", ["drop limits.cpu", "keep requests.cpu"])]
prev, x = None, 20
for i, (t, d) in enumerate(steps):
    last = i == len(steps) - 1
    b = box(x, 60, 190, 100, f"{i + 1}  {t}", d, fill=INK if last else PAPER, fc=PAPER if last else INK)
    if prev:
        edge(prev, b)
    prev, x = b, x + 228
text(20, 176, 1100, 20, "Nothing changes without the annotation. operator.remediate=false removes the patch "
                        "permission entirely.", 12, MUTED)
save("flow.drawio", 1160, 210)
