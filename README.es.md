# unthrottle

[English](README.md) · [العربية](README.ar.md) · **Español**

<p align="center">
  <a href="https://github.com/quenchworks/unthrottle/actions/workflows/ci.yml"><img src="https://github.com/quenchworks/unthrottle/actions/workflows/ci.yml/badge.svg" alt="ci"></a>
  <a href="https://quench-works.com/images/unthrottle"><img src="https://img.shields.io/badge/image-ghcr.io%2Fquenchworks-black" alt="imagen"></a>
  <a href="https://quench-works.com/charts/unthrottle"><img src="https://img.shields.io/badge/helm-chart-black" alt="chart de Helm"></a>
  <a href="LICENSE"><img src="https://img.shields.io/badge/license-MIT-black" alt="MIT"></a>
</p>

unthrottle encuentra los contenedores de Kubernetes a los que su límite de CPU está frenando, te dice a qué cargas de trabajo pertenecen y, donde tú lo autorizas, quita el límite.

Un contenedor con `limits.cpu` recibe una cuota CFS: en cuanto gasta su parte de un periodo de 100 ms queda en pausa hasta el siguiente, aunque el nodo esté libre. La CPU media puede estar en un 30% mientras las peticiones se atascan decenas de milisegundos. El kernel cuenta cada una de esas pausas; unthrottle lee los contadores, los une con los pods a los que pertenecen y los convierte en una respuesta por carga de trabajo.

## Cómo funciona

<p align="center"><img src=".github/assets/architecture.svg" alt="Arquitectura: un agente DaemonSet lee cpu.stat de cgroup v2 (o v1) en cada nodo; el operator recoge los informes y escribe ThrottleReports, eventos, alertas y métricas OTLP." width="860"></p>

<p align="center"><img src=".github/assets/flow.svg" alt="Flujo: medir, juzgar, informar, autorizar, arreglar." width="860"></p>

- **agent**, uno por nodo: lee `nr_periods`, `nr_throttled`, `throttled_usec` y `usage_usec` de cada cgroup de contenedor, más los totales de PSI de `cpu.pressure` cuando el kernel tiene PSI activo, en solo lectura y sin privilegios. Sirve `/metrics` para Prometheus y un `/report` en JSON.
- **operator**, una réplica por defecto (`operator.replicas: 2` o más elige un líder mediante un Lease, y una réplica en espera toma el relevo en unos 15 s): recoge el informe de cada agente, agrupa los contenedores en su Deployment, StatefulSet, DaemonSet o Job, y juzga cada contenedor sobre una ventana deslizante (10 minutos por defecto). Al arrancar siembra cada ventana con el ThrottleReport de la carga cuando ese informe es más reciente que la ventana, así un reinicio o un nuevo líder no espera una ventana entera para volver a juzgar.

Un contenedor cuenta como **estrangulado** cuando su límite de CPU lo pausó en al menos el 5% de los periodos en que quería ejecutarse, sobre al menos 300 periodos (30 s de tiempo ejecutable). Ambos valores son flags. Cada informe da también la pausa por periodo estrangulado (`throttled_usec / nr_throttled`): cuánto espera una petición cada vez que toca el límite.

## Instalación

```bash
helm install unthrottle oci://ghcr.io/quenchworks/charts/unthrottle -n unthrottle-system --create-namespace
kubectl get throttlereports -A
```

```
NAMESPACE   NAME             KIND         WORKLOAD   THROTTLED   RECOMMENDATION
shop        deployment-api   Deployment   api        38%         remove limits.cpu, keep requests.cpu: api
```

Para ver qué está limitado antes de instalar nada, el CLI muestrea los contadores de cAdvisor de cada kubelet a través del API server (necesita list sobre nodes y get sobre nodes/proxy):

```bash
unthrottle top --interval 10s
```

```
NAMESPACE  POD                    CONTAINER  THROTTLED  PERIODS  LIMIT
default    burn-6d8f5d579f-mlk2d  burn       100.0%     137      0.2
```

Otras formas de obtenerlo:

```bash
go install github.com/quenchworks/unthrottle/src/cmd/unthrottle@latest       # el CLI
docker pull ghcr.io/quenchworks/images/unthrottle:<version>                  # imagen del catálogo, con control de CVE
docker pull ghcr.io/quenchworks/unthrottle:<version>                         # imagen de la release
```

Los tarballs para Linux y macOS (amd64, arm64), el chart empaquetado y los checksums firmados están en la
[página de releases](https://github.com/quenchworks/unthrottle/releases).

Para que unthrottle arregle una carga de trabajo, anótala. Quita `limits.cpu` solo de los contenedores estrangulados y pone `requests.cpu` al límite anterior cuando el contenedor no tenía request:

```bash
kubectl annotate deploy/api unthrottle.quench-works.com/remove-cpu-limit=true
```

El límite quitado se guarda en la anotación `unthrottle.quench-works.com/removed-cpu-limits`. Para deshacerlo, `kubectl annotate deploy/api unthrottle.quench-works.com/restore=true`: el límite vuelve, la anotación de opt-in desaparece y un evento `CPULimitRestored` lo registra.

Las mismas anotaciones en un Namespace incluyen a todas sus cargas que no las fijan por su cuenta (`kubectl annotate namespace batch unthrottle.quench-works.com/remove-cpu-limit=true`); `remove-cpu-limit=false` en una carga la deja fuera. Al restaurar una carga en ese namespace, su propia anotación pasa a `false`, así el límite se queda.

Un equipo que debe mantener un límite puede anotar `unthrottle.quench-works.com/raise-cpu-limit=true` en su lugar: cada evaluación que aún encuentra un contenedor estrangulado multiplica su límite por `operator.raiseFactor` (1.5, así 500m pasa a 750m y luego a 1130m) y reinicia la ventana de esa carga, de modo que el siguiente paso solo ve pods con el límite nuevo. El primer límite queda en `removed-cpu-limits`, y `restore=true` lo devuelve. Si están las dos anotaciones, gana la eliminación. Un Pod suelto o un Job no admite cambios en su plantilla, así que `raise-cpu-limit` en uno de ellos redimensiona sus pods en ejecución mediante el subrecurso `resize` (Kubernetes 1.35+, solo pods Burstable, porque un resize nunca cambia la clase QoS); la eliminación no tiene camino en caliente y queda como informe.

`unthrottle.quench-works.com/max-cpu-limit` (una cantidad como `2` o `1500m`, en la carga o en su Namespace) pone techo a las subidas: un paso se detiene en él, y un contenedor que ya lo alcanzó conserva su límite y sigue en el informe. Así una limitación que un límite mayor no cura, como un bucle caliente de un solo hilo, se queda en el techo que elegiste.

`unthrottle.quench-works.com/throttle-threshold` (una proporción en (0, 1], como `0.02` para servicios sensibles a la latencia o `0.25` para trabajos por lotes) reemplaza `operator.threshold`. Ponlo en la plantilla de pods de una carga para juzgar esa carga, o en un Namespace para todas las cargas de ahí que no lo definan; el agente de nodo lo lee de los pods, así que no cuesta ninguna llamada a la API. En ambos casos los informes, los eventos `CPUThrottled`, la alerta `CPULimitThrottling` y la corrección juzgan con él. Un valor fuera de ese rango se ignora con un aviso. `kubectl get throttlereports -o wide` muestra el umbral con que se juzgó cada informe y de dónde salió: `pod`, `namespace` o `flag`.

Los contenedores de `unthrottle.quench-works.com/exclude-containers` (separados por comas, por ejemplo `istio-proxy,linkerd-proxy`) aparecen en el informe pero nunca se cambian, así que un sidecar inyectado conserva el límite que le puso su malla mientras se corrige el contenedor de la aplicación. En un Namespace, la lista cubre todas las cargas que no tengan la suya.

Para que un límite eliminado no vuelva con el siguiente despliegue, `unthrottle policy` imprime una ValidatingAdmissionPolicy y su binding para los contenedores corregidos (Kubernetes 1.30+, sin instalar nada más). `--action` es `Warn` por defecto, o `Deny` o `Audit`:

```bash
unthrottle policy --action Deny | kubectl apply -f -
kubectl -n shop set resources deploy/api --limits=cpu=200m
# ... denied request: unthrottle removed limits.cpu from app in Deployment/shop/api because the limit throttled it
```

Para cargas que nadie incluyó, `--set operator.admissionWarning=true` instala una política que lee los ThrottleReports directamente: aplicar un Deployment, StatefulSet o DaemonSet cuyo `limits.cpu` es igual o menor que el límite con el que su informe midió throttling por encima de `operator.threshold` devuelve un aviso con los contenedores. Nunca deniega.

Sin la anotación no se cambia nada, y el informe muestra el JSON patch exacto que aplicaría: `kubectl -n shop get throttlereport deployment-api -o jsonpath='{.status.proposedPatch}'`. `operator.remediate=false` retira por completo el permiso de patch. Una carga cuyos pods actualiza un VerticalPodAutoscaler (en cualquier modo salvo `Off` o `Initial`) no se toca aunque esté anotada, y su ThrottleReport nombra el VPA. Lo mismo con un pod Guaranteed con límites de CPU en núcleos enteros, que el CPU Manager estático puede anclar: sin el límite pasa a Burstable y pierde el anclaje, y el informe lo dice.

## Telemetría

| Dónde | Qué |
|---|---|
| Prometheus | Contadores `unthrottle_cpu_*` por contenedor desde cada agente, gauges `unthrottle_workload_*` desde el operator, y `unthrottle_build_info` (1, con componente y versión) desde ambos, para que un scrape vea que el servidor está arriba antes de tener nada que contar. `serviceMonitor.enabled=true` recoge ambos. |
| Grafana | `grafanaDashboard.enabled=true` instala un ConfigMap de dashboard para el sidecar de Grafana: los contenedores que el operator juzga estrangulados, cada uno junto a su umbral, los más estrangulados, la pausa por periodo estrangulado, el uso frente al límite y PSI. |
| PrometheusRule | `prometheusRule.enabled=true` añade `CPULimitThrottling`, que salta con el propio juicio del operator (`unthrottle_workload_throttling`, junto a `unthrottle_workload_threshold_ratio`), y `UnthrottleAgentMissing`. |
| Alertmanager | Con `operator.alertmanagerURL` el operator publica él mismo `CPULimitThrottling`, una alerta por contenedor estrangulado, resuelta cuando para. |
| OpenTelemetry | `otlpEndpoint` envía las mismas métricas por OTLP/HTTP a un collector. |
| Eventos de Kubernetes | `CPUThrottled` cuando una carga empieza a estar estrangulada, `CPULimitRemoved` o `CPULimitRaised` cuando el operator quita o sube un límite, `CPULimitRestored` cuando lo devuelve. |

## Configuración

| Valor | Por defecto | Significado |
|---|---|---|
| `operator.window` | `10m` | Historial que usa un juicio |
| `operator.threshold` | `0.05` | Proporción de periodos ejecutables estrangulados que cuenta como perjudicial |
| `operator.minPeriods` | `300` | Periodos ejecutables necesarios antes de juzgar o actuar |
| `operator.remediate` | `true` | Concede permiso de patch para quitar límites con autorización |
| `operator.namespaces` / `excludeNamespaces` | `[]` | Filtro de namespaces |
| `operator.namespaceSelector` | `""` | Solo los namespaces cuyas etiquetas coinciden, p. ej. `team=payments` |
| `agent.cgroupRoot` | `/sys/fs/cgroup` | Montaje de cgroup en el nodo (v2, o la raíz de la jerarquía v1) |

La lista completa está en [charts/unthrottle/values.yaml](charts/unthrottle/values.yaml).

## Rendimiento

Medido sobre un nodo de 110 pods (440 contenedores, 200 servicios de sistema ajenos), `go test -bench Scan`:

| | Primera versión | Ahora | Cambio |
|---|---|---|---|
| Tiempo de escaneo por muestra | 13,9 ms | 2,47 ms | **82% más rápido** |
| Memoria por muestra | 3,59 MB | 0,35 MB | 90% menos |
| Asignaciones por muestra | 13.766 | 3.785 | 72% menos |
| Llamadas al API server por muestra y nodo | 1 LIST de pods | 0 (caché de watch) | eliminadas |

El operator recoge los informes de los agentes en paralelo, así que un ciclo dura más o menos un viaje de ida y
vuelta tenga el cluster los nodos que tenga. Las imágenes ocupan unos 48 MB, estáticas, sobre la base `static` de QuenchWorks.

## Requisitos

Kubernetes 1.25 o posterior. Nodos con cgroup v2 o v1, amd64 o arm64, con containerd o CRI-O y cualquier driver de cgroup. El binario es estático, así que la distribución da igual. En v1 el agente lee el controlador `cpu,cpuacct` y los campos PSI quedan vacíos porque v1 no tiene `cpu.pressure`:

| SO del nodo | cgroup |
|---|---|
| Ubuntu 21.10+, Debian 11+, Fedora 31+, Arch | v2 |
| RHEL, Rocky, Alma 9+ | v2 |
| RHEL 8 | v1 (v2 con `systemd.unified_cgroup_hierarchy=1`) |
| Amazon Linux 2023, Bottlerocket, Flatcar, Talos, GKE COS, AKS Azure Linux | v2 |
| Amazon Linux 2 | v1 |

Los nodos Windows no tienen cuota CFS; el chart mantiene ambos componentes en `kubernetes.io/os: linux`. El CLI también se compila para macOS, para ejecutar el operator desde un portátil con un kubeconfig.

## Desarrollo

```bash
make help        # todos los targets
make check       # gofmt, vet, tests, escaneo de CVE, lint del chart
make dist        # tarballs de release, chart y checksums en dist/
make next-version
make e2e         # cluster kind, instalación, estrangula un pod de ejemplo, espera el informe y el arreglo
make kind-down
```

```
go.mod                   module github.com/quenchworks/unthrottle
src/cmd/unthrottle       punto de entrada
src/api/v1alpha1         tipos de ThrottleReport
src/internal/agent       muestreador por nodo y servidor HTTP
src/internal/cgroup      recorrido de cgroup v2 y v1, parser de cpu.stat
src/internal/operator    ventana, juicio, informes, remediación
src/internal/policy      unthrottle policy: exportación como ValidatingAdmissionPolicy
src/internal/telemetry   texto Prometheus, OTLP/HTTP, Alertmanager
src/internal/top         unthrottle top: muestreo de cAdvisor por el proxy de nodo
charts/unthrottle        chart de Helm, CRD en crds/
examples/                un Deployment estrangulado a propósito
hack/                    aserciones e2e, contador de versiones de release
```

## Roadmap

Ver [ROADMAP.md](ROADMAP.md) para lo que viene y [CHANGELOG.md](CHANGELOG.md) para lo que cambió en cada versión.

## Licencia

[MIT](LICENSE)
