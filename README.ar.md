# unthrottle

[English](README.md) · **العربية** · [Español](README.es.md)

<p align="center">
  <a href="https://github.com/quenchworks/unthrottle/actions/workflows/ci.yml"><img src="https://github.com/quenchworks/unthrottle/actions/workflows/ci.yml/badge.svg" alt="ci"></a>
  <a href="https://quench-works.com/images/unthrottle"><img src="https://img.shields.io/badge/image-ghcr.io%2Fquenchworks-black" alt="الصورة"></a>
  <a href="https://quench-works.com/charts/unthrottle"><img src="https://img.shields.io/badge/helm-chart-black" alt="مخطط Helm"></a>
  <a href="LICENSE"><img src="https://img.shields.io/badge/license-MIT-black" alt="MIT"></a>
</p>

يجد unthrottle حاويات Kubernetes التي يبطئها حد المعالج الخاص بها، ويخبرك بأحمال العمل التي تنتمي إليها، ويزيل الحد حيث توافق أنت على ذلك.

الحاوية التي لها `limits.cpu` تحصل على حصة CFS: عندما تستهلك نصيبها من فترة مدتها 100 ميلي ثانية تتوقف حتى الفترة التالية، حتى لو كانت العقدة خاملة. قد يبقى متوسط استخدام المعالج عند 30% بينما تتعطل الطلبات عشرات الميلي ثواني. تعدّ النواة كل توقف من هذه التوقفات؛ يقرأ unthrottle هذه العدادات، ويربطها بالـ pods التي تملكها، ويحوّلها إلى إجابة لكل حمل عمل.

## كيف يعمل

<p align="center"><img src=".github/assets/architecture.svg" alt="البنية: agent على كل عقدة يقرأ cpu.stat من cgroup v2 (أو v1)، والـ operator يجمع التقارير ويكتب ThrottleReport والأحداث والتنبيهات ومقاييس OTLP." width="860"></p>

<p align="center"><img src=".github/assets/flow.svg" alt="المسار: قياس، حكم، تقرير، موافقة، إصلاح." width="860"></p>

- **agent**، واحد لكل عقدة: يقرأ `nr_periods` و`nr_throttled` و`throttled_usec` و`usage_usec` من cgroup كل حاوية، مع مجاميع PSI من `cpu.pressure` إذا كان PSI مفعّلًا في النواة، للقراءة فقط وبلا صلاحيات خاصة. يقدّم `/metrics` لـ Prometheus و`/report` بصيغة JSON.
- **operator**، نسخة واحدة افتراضيًا (مع `operator.replicas: 2` أو أكثر تنتخب النسخ قائدًا عبر Lease، فتتولى نسخة احتياطية العمل خلال 15 ثانية تقريبًا): يجمع تقرير كل agent، ويضم الحاويات إلى الـ Deployment أو StatefulSet أو DaemonSet أو Job الخاص بها، ويحكم على كل حاوية عبر نافذة منزلقة (10 دقائق افتراضيًا). وعند بدء التشغيل يملأ كل نافذة من ThrottleReport الخاص بالحمل إذا كان التقرير أحدث من النافذة، فلا تنتظر إعادة التشغيل أو القائد الجديد نافذة كاملة قبل الحكم من جديد.

تُعدّ الحاوية **مخنوقة** عندما يوقفها حد المعالج في 5% على الأقل من الفترات التي أرادت أن تعمل فيها، على مدى 300 فترة على الأقل (30 ثانية من وقت التشغيل). القيمتان قابلتان للتعديل. ويذكر كل تقرير أيضًا مدة التوقف في كل فترة مخنوقة (`throttled_usec / nr_throttled`): كم ينتظر الطلب كلما بلغ الحد.

## التثبيت

```bash
helm install unthrottle oci://ghcr.io/quenchworks/charts/unthrottle -n unthrottle-system --create-namespace
kubectl get throttlereports -A
```

```
NAMESPACE   NAME             KIND         WORKLOAD   THROTTLED   RECOMMENDATION
shop        deployment-api   Deployment   api        38%         remove limits.cpu, keep requests.cpu: api
```

لمعرفة ما يتعرض للخنق قبل تثبيت أي شيء، يأخذ الـ CLI عينات من عدادات cAdvisor في كل kubelet عبر الـ API server (يحتاج صلاحية list على nodes وget على nodes/proxy):

```bash
unthrottle top --interval 10s
```

```
NAMESPACE  POD                    CONTAINER  THROTTLED  PERIODS  LIMIT
default    burn-6d8f5d579f-mlk2d  burn       100.0%     137      0.2
```

طرق أخرى للحصول عليه:

```bash
go install github.com/quenchworks/unthrottle/src/cmd/unthrottle@latest       # أداة سطر الأوامر
docker pull ghcr.io/quenchworks/images/unthrottle:<version>                  # صورة الكتالوج، مفحوصة من الثغرات
docker pull ghcr.io/quenchworks/unthrottle:<version>                         # صورة الإصدار
```

ملفات الإصدار لـ Linux وmacOS (amd64 وarm64) والمخطط المحزّم وملف checksums الموقّع موجودة في
[صفحة الإصدارات](https://github.com/quenchworks/unthrottle/releases).

ليصلح unthrottle حمل عمل، ضع عليه annotation. يزيل `limits.cpu` من الحاويات المخنوقة فقط، ويضبط `requests.cpu` على الحد القديم إذا لم يكن للحاوية request:

```bash
kubectl annotate deploy/api unthrottle.quench-works.com/remove-cpu-limit=true
```

يُحفظ الحد المُزال في الـ annotation المسماة `unthrottle.quench-works.com/removed-cpu-limits`. وللتراجع: `kubectl annotate deploy/api unthrottle.quench-works.com/restore=true`، فيعود الحد وتُزال الموافقة ويسجّل حدث `CPULimitRestored` ذلك.

وتسري الـ annotations نفسها على Namespace فتشمل كل حمل فيه لا يحددها بنفسه (`kubectl annotate namespace batch unthrottle.quench-works.com/remove-cpu-limit=true`)، ويستثني `remove-cpu-limit=false` على الحمل نفسه من ذلك. وعند استعادة حمل في هذا الـ namespace تصبح موافقته `false` فيبقى الحد.

والفريق الذي يجب أن يبقي حدًّا يمكنه وضع `unthrottle.quench-works.com/raise-cpu-limit=true` بدلًا من ذلك: كل حكم يجد الحاوية لا تزال مخنوقة يضرب حدها في `operator.raiseFactor` (القيمة 1.5، فيصبح 500m هو 750m ثم 1130m) ويبدأ نافذة ذلك الحمل من جديد، فلا ترى الخطوة التالية إلا الـ pods بالحد الجديد. يبقى الحد الأول في `removed-cpu-limits`، ويعيده `restore=true`. وإذا وُضعت الـ annotation الاثنتان فالإزالة هي التي تُطبَّق. ولا يقبل الـ Pod المنفرد أو الـ Job تغيير قالبه، لذا فإن `raise-cpu-limit` عليه يغيّر حجم الـ pods العاملة في مكانها عبر المورد الفرعي `resize` (Kubernetes 1.35 أو أحدث، وللـ pods من فئة Burstable فقط، لأن تغيير الحجم لا يغيّر فئة QoS أبدًا)؛ أما الإزالة فلا طريق لها في مكانها وتبقى تقريرًا.

ويضع `unthrottle.quench-works.com/max-cpu-limit` (كمية مثل `2` أو `1500m`، على الحمل أو على Namespace الخاص به) سقفًا للرفع: تتوقف الخطوة عنده، والحاوية التي بلغته تحتفظ بحدها وتبقى في التقرير. فالتقييد الذي لا يعالجه حد أكبر، مثل حلقة ساخنة في خيط واحد، يقف عند السقف الذي اخترته.

ويضع `unthrottle.quench-works.com/throttle-threshold` (نسبة ضمن (0, 1]، مثل `0.02` للخدمات الحساسة للتأخير أو `0.25` لمهام الدُفعات) عتبةً بدل `operator.threshold`. ضعه على قالب Pod الخاص بحمل ليُحكم على ذلك الحمل، أو على Namespace لكل الأحمال فيه التي لا تحدده؛ ووكيل العقدة يقرؤه من الـ Pods فلا يكلف أي استدعاء للـ API. وفي الحالتين يسري على التقارير وأحداث `CPUThrottled` وتنبيه `CPULimitThrottling` والمعالجة كلها تحكم بها. والقيمة خارج هذا المدى تُتجاهل مع تحذير. ويعرض `kubectl get throttlereports -o wide` العتبة التي حُكم بها على كل تقرير ومصدرها: `pod` أو `namespace` أو `flag`.

والحاويات المذكورة في `unthrottle.quench-works.com/exclude-containers` (مفصولة بفواصل، مثل `istio-proxy,linkerd-proxy`) تظهر في التقرير ولا تُغيَّر أبدًا، فيبقى للـ sidecar المحقون الحد الذي وضعته شبكته بينما تُصلَح حاوية التطبيق. وإذا وُضعت على Namespace شملت القائمة كل حمل فيه لا يضع قائمته الخاصة.

لمنع عودة الحد المحذوف مع النشر التالي، يطبع `unthrottle policy` سياسة ValidatingAdmissionPolicy مع ربطها للحاويات التي أصلحها (Kubernetes 1.30 أو أحدث، دون تثبيت أي شيء آخر). قيمة `--action` الافتراضية `Warn`، أو `Deny` أو `Audit`:

```bash
unthrottle policy --action Deny | kubectl apply -f -
kubectl -n shop set resources deploy/api --limits=cpu=200m
# ... denied request: unthrottle removed limits.cpu from app in Deployment/shop/api because the limit throttled it
```

وللأحمال التي لم يوافق عليها أحد، يثبّت `--set operator.admissionWarning=true` سياسة تقرأ تقارير ThrottleReport مباشرة: تطبيق Deployment أو StatefulSet أو DaemonSet قيمة `limits.cpu` فيه تساوي أو تقل عن الحد الذي قاس عنده تقريره خنقًا فوق `operator.threshold` يعيد تحذيرًا يسمّي الحاويات، ولا يرفض الطلب أبدًا.

بدون الـ annotation لا يتغير شيء، ويعرض التقرير الـ JSON patch الذي كان سيطبّقه بالضبط: `kubectl -n shop get throttlereport deployment-api -o jsonpath='{.status.proposedPatch}'`. القيمة `operator.remediate=false` تسحب صلاحية التعديل بالكامل. وحمل العمل الذي يحدّث VerticalPodAutoscaler حاوياته (بأي وضع عدا `Off` أو `Initial`) يبقى كما هو حتى مع الـ annotation، ويذكر ThrottleReport اسم الـ VPA. وكذلك الـ pod من فئة Guaranteed بحدود CPU من أنوية كاملة، التي يستطيع CPU Manager الثابت تثبيتها: فبدون الحد يصبح Burstable ويفقد التثبيت، ويذكر التقرير ذلك.

## القياس عن بعد

| أين | ماذا |
|---|---|
| Prometheus | عدادات `unthrottle_cpu_*` لكل حاوية من كل agent، ومقاييس `unthrottle_workload_*` من الـ operator، و`unthrottle_build_info` (القيمة 1 مع المكوّن والإصدار) من الاثنين، ليعرف الجمع أن الخادم يعمل قبل أن يكون لديه ما يبلّغ عنه. `serviceMonitor.enabled=true` يجمع الاثنين. |
| Grafana | القيمة `grafanaDashboard.enabled=true` تضيف ConfigMap للوحة يلتقطها sidecar الخاص بـ Grafana: الحاويات التي يحكم الـ operator باختناقها، كلٌّ بجانب عتبته، وأكثر الحاويات اختناقًا، ومدة التوقف لكل فترة مخنوقة، والاستهلاك مقابل الحد، وPSI. |
| PrometheusRule | `prometheusRule.enabled=true` يضيف `CPULimitThrottling`، الذي يُطلق بحكم الـ operator نفسه (`unthrottle_workload_throttling`، بجانب `unthrottle_workload_threshold_ratio`)، و`UnthrottleAgentMissing`. |
| Alertmanager | مع `operator.alertmanagerURL` يرسل الـ operator تنبيه `CPULimitThrottling` بنفسه، تنبيه لكل حاوية مخنوقة، ويُغلق عندما يتوقف الخنق. |
| OpenTelemetry | `otlpEndpoint` يدفع المقاييس نفسها عبر OTLP/HTTP إلى collector. |
| أحداث Kubernetes | `CPUThrottled` عندما يبدأ خنق حمل عمل، و`CPULimitRemoved` أو `CPULimitRaised` عندما يزيل الـ operator حدًا أو يرفعه، و`CPULimitRestored` عندما يعيده. |

## الإعدادات

| القيمة | الافتراضي | المعنى |
|---|---|---|
| `operator.window` | `10m` | مدة السجل الذي يعتمد عليه الحكم |
| `operator.threshold` | `0.05` | نسبة الفترات المخنوقة التي تُعدّ ضارة |
| `operator.minPeriods` | `300` | عدد الفترات المطلوب قبل الحكم أو التصرف |
| `operator.remediate` | `true` | منح صلاحية التعديل لإزالة الحد عند الموافقة |
| `operator.namespaces` / `excludeNamespaces` | `[]` | تصفية الـ namespaces |
| `operator.namespaceSelector` | `""` | فقط الـ namespaces التي تطابق تسمياتها المحدِّد، مثل `team=payments` |
| `agent.cgroupRoot` | `/sys/fs/cgroup` | مسار cgroup على العقدة (v2، أو جذر تسلسل v1) |

القائمة الكاملة في [charts/unthrottle/values.yaml](charts/unthrottle/values.yaml).

## الأداء

مقاس على عقدة فيها 110 pod (440 حاوية و200 خدمة نظام لا علاقة لها)، باستخدام `go test -bench Scan`:

| | النسخة الأولى | الآن | التغيير |
|---|---|---|---|
| زمن المسح لكل عينة | 13.9 ms | 2.47 ms | **أسرع بنسبة 82%** |
| الذاكرة لكل عينة | 3.59 MB | 0.35 MB | أقل بنسبة 90% |
| عمليات الحجز لكل عينة | 13,766 | 3,785 | أقل بنسبة 72% |
| طلبات API server لكل عينة ولكل عقدة | طلب LIST للـ pods | صفر (ذاكرة watch) | أُلغيت |

يجمع الـ operator تقارير الـ agents بالتوازي، فتستغرق الدورة ذهابًا وإيابًا واحدًا تقريبًا مهما كان عدد العقد.
حجم الصور قرابة 48 MB، ثابتة الربط، على صورة `static` من QuenchWorks.

## المتطلبات

Kubernetes 1.25 أو أحدث. عقد تعمل بـ cgroup v2 أو v1، بمعمارية amd64 أو arm64، مع containerd أو CRI-O وأي مشغّل cgroup. الملف التنفيذي ثابت الربط، فالتوزيعة لا تهم. على v1 يقرأ الـ agent متحكم `cpu,cpuacct`، وتبقى حقول PSI فارغة لأن v1 لا يملك `cpu.pressure`:

| نظام العقدة | cgroup |
|---|---|
| Ubuntu 21.10+، Debian 11+، Fedora 31+، Arch | v2 |
| RHEL وRocky وAlma 9+ | v2 |
| RHEL 8 | v1 (و v2 مع `systemd.unified_cgroup_hierarchy=1`) |
| Amazon Linux 2023، Bottlerocket، Flatcar، Talos، GKE COS، AKS Azure Linux | v2 |
| Amazon Linux 2 | v1 |

عقد Windows ليس فيها حصة CFS؛ يبقي المخطط المكوّنين على `kubernetes.io/os: linux`. تُبنى أداة سطر الأوامر لـ macOS أيضًا، لتشغيل الـ operator من حاسوب محمول عبر kubeconfig.

## التطوير

```bash
make help        # كل الأهداف
make check       # gofmt وvet والاختبارات وفحص الثغرات وفحص المخطط
make dist        # ملفات الإصدار والمخطط وchecksums في dist/
make next-version
make e2e         # عنقود kind، تثبيت، خنق pod تجريبي، انتظار التقرير والإصلاح
make kind-down
```

```
go.mod                   module github.com/quenchworks/unthrottle
src/cmd/unthrottle       نقطة الدخول
src/api/v1alpha1         أنواع ThrottleReport
src/internal/agent       جامع العينات لكل عقدة وخادم HTTP
src/internal/cgroup      المرور على cgroup v2 وv1 وقراءة cpu.stat
src/internal/operator    النافذة والحكم والتقارير والإصلاح
src/internal/policy      أمر unthrottle policy: تصدير ValidatingAdmissionPolicy
src/internal/telemetry   نص Prometheus وOTLP/HTTP وAlertmanager
src/internal/top         أمر unthrottle top: عينات cAdvisor عبر وكيل العقدة
charts/unthrottle        مخطط Helm، والـ CRD في crds/
examples/                Deployment مخنوق عمدًا
hack/                    فحوص e2e وعدّاد إصدارات
```

## خارطة الطريق

انظر [ROADMAP.md](ROADMAP.md) لما هو قادم و[CHANGELOG.md](CHANGELOG.md) لما تغيّر في كل إصدار.

## الرخصة

[MIT](LICENSE)
