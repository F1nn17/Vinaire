// Package rows maps Kubernetes objects to the list rows the UI shows. The REST handlers (internal/api) and the live stream
// (internal/stream) share it, so that both always show the same thing and the stream does not depend on the HTTP handlers.
package rows

import (
	"fmt"
	"net/url"
	"sort"
	"strings"

	appsv1 "k8s.io/api/apps/v1"
	batchv1 "k8s.io/api/batch/v1"
	corev1 "k8s.io/api/core/v1"
)

// nodeRoleLabelPrefix mirrors kubectl's own convention for deriving a
// Node's "Roles" column: any label of the form
// node-role.kubernetes.io/<role> (value is conventionally ignored/empty).
const nodeRoleLabelPrefix = "node-role.kubernetes.io/"

// ResourceUsage matches the frontend's `{ used, limit, pct }` shape used for
// both cpu and memory on PodDetail.
type ResourceUsage struct {
	Used  string `json:"used"`
	Limit string `json:"limit"`
	Pct   int    `json:"pct"`
}

// WorkloadRow matches the frontend's WorkloadRow type exactly
// (frontend/src/lib/types.ts) — keep the JSON tags in sync with it.
type WorkloadRow struct {
	Name        string `json:"name"`
	Namespace   string `json:"namespace"`
	Ready       string `json:"ready"`
	Status      string `json:"status"`
	StatusColor string `json:"statusColor"`
	Restarts    string `json:"restarts"`
	Age         string `json:"age"`
	Href        string `json:"href"`
}

// NodeRow matches the frontend's NodeRow type — used both for
// GET /api/v1/nodes and as the live stream.Event.Row shape for "nodes"
// events (Roadmap Phase 19). CPU/Memory are nil on the live-streamed
// variant (informer callbacks don't carry a metrics-server snapshot); only
// the REST list handler below fills them in.
type NodeRow struct {
	Name        string         `json:"name"`
	Status      string         `json:"status"`
	StatusColor string         `json:"statusColor"`
	Roles       string         `json:"roles"`
	CPU         *ResourceUsage `json:"cpu,omitempty"`
	Memory      *ResourceUsage `json:"memory,omitempty"`
	Age         string         `json:"age"`
}

// DetailHref builds a link to a resource's static detail page as
// `<base>?namespace=&name=` rather than a `[namespace]/[name]` dynamic
// route segment — the frontend is a static export (see AGENTS.md's
// "Rendering model"), which can't pre-render a path for a resource name it
// doesn't know at build time.
func DetailHref(base, namespace, name string) string {
	return fmt.Sprintf("%s?namespace=%s&name=%s", base, url.QueryEscape(namespace), url.QueryEscape(name))
}

// PodRow maps a pod to the frontend's row shape. Exported so internal/stream
// can reuse the exact same mapping for live WebSocket diffs.
func PodRow(pod corev1.Pod) WorkloadRow {
	ready, total := PodReadyCount(pod)
	status, color := PodStatus(pod)

	return WorkloadRow{
		Name:        pod.Name,
		Namespace:   pod.Namespace,
		Ready:       fmt.Sprintf("%d/%d", ready, total),
		Status:      status,
		StatusColor: string(color),
		Restarts:    fmt.Sprintf("%d", PodRestarts(pod)),
		Age:         FormatAge(pod.CreationTimestamp.Time),
		Href:        DetailHref("/workloads/pods/detail", pod.Namespace, pod.Name),
	}
}

// DeploymentRow maps a deployment to the frontend's row shape. Exported so
// internal/stream can reuse the exact same mapping for live WebSocket diffs.
func DeploymentRow(d appsv1.Deployment) WorkloadRow {
	desired := int32(1)
	if d.Spec.Replicas != nil {
		desired = *d.Spec.Replicas
	}
	status, color := ReadyStatus(d.Status.ReadyReplicas, desired)

	return WorkloadRow{
		Name:        d.Name,
		Namespace:   d.Namespace,
		Ready:       fmt.Sprintf("%d/%d", d.Status.ReadyReplicas, desired),
		Status:      status,
		StatusColor: string(color),
		Restarts:    "—",
		Age:         FormatAge(d.CreationTimestamp.Time),
		Href:        DetailHref("/workloads/deployments/detail", d.Namespace, d.Name),
	}
}

// StatefulSetRow maps a statefulset to the frontend's row shape. Exported so
// internal/stream can reuse the exact same mapping for live WebSocket diffs.
func StatefulSetRow(s appsv1.StatefulSet) WorkloadRow {
	desired := int32(1)
	if s.Spec.Replicas != nil {
		desired = *s.Spec.Replicas
	}
	status, color := ReadyStatus(s.Status.ReadyReplicas, desired)

	return WorkloadRow{
		Name:        s.Name,
		Namespace:   s.Namespace,
		Ready:       fmt.Sprintf("%d/%d", s.Status.ReadyReplicas, desired),
		Status:      status,
		StatusColor: string(color),
		Restarts:    "—",
		Age:         FormatAge(s.CreationTimestamp.Time),
		Href:        DetailHref("/workloads/statefulsets/detail", s.Namespace, s.Name),
	}
}

// DaemonSetRow maps a daemonset to the frontend's row shape. Exported so
// internal/stream can reuse the exact same mapping for live WebSocket diffs.
func DaemonSetRow(ds appsv1.DaemonSet) WorkloadRow {
	status, color := ReadyStatus(ds.Status.NumberReady, ds.Status.DesiredNumberScheduled)

	return WorkloadRow{
		Name:        ds.Name,
		Namespace:   ds.Namespace,
		Ready:       fmt.Sprintf("%d/%d", ds.Status.NumberReady, ds.Status.DesiredNumberScheduled),
		Status:      status,
		StatusColor: string(color),
		Restarts:    "—",
		Age:         FormatAge(ds.CreationTimestamp.Time),
		Href:        DetailHref("/workloads/daemonsets/detail", ds.Namespace, ds.Name),
	}
}

// JobRow maps a job to the frontend's row shape. Exported so internal/stream
// can reuse the exact same mapping for live WebSocket diffs.
func JobRow(j batchv1.Job) WorkloadRow {
	completions := JobCompletions(j)
	status, color := JobStatus(j, completions)

	return WorkloadRow{
		Name:        j.Name,
		Namespace:   j.Namespace,
		Ready:       fmt.Sprintf("%d/%d", j.Status.Succeeded, completions),
		Status:      status,
		StatusColor: string(color),
		Restarts:    "—",
		Age:         FormatAge(j.CreationTimestamp.Time),
		Href:        DetailHref("/workloads/jobs/detail", j.Namespace, j.Name),
	}
}

// JobCompletions returns a Job's desired completion count, defaulting to 1
// the same way the Kubernetes API itself does when spec.completions is unset.
func JobCompletions(j batchv1.Job) int32 {
	if j.Spec.Completions != nil {
		return *j.Spec.Completions
	}
	return 1
}

// JobStatus mirrors `kubectl get jobs`' STATUS column: Failed takes priority
// over a partial success count, then Complete once every completion has
// succeeded, otherwise still Running.
func JobStatus(j batchv1.Job, completions int32) (status string, color StatusColor) {
	switch {
	case j.Status.Failed > 0:
		return "Failed", StatusErr
	case j.Status.Succeeded >= completions:
		return "Complete", StatusOK
	default:
		return "Running", StatusWarn
	}
}

// NodeRowOf maps a Node to its list-row shape, with no resource-usage
// data — the pure, cheap mapping stream.StartWorkloadInformers uses for
// every live add/modify/delete event. Exported for that package.
func NodeRowOf(n corev1.Node) NodeRow {
	status, color := NodeStatus(n)
	return NodeRow{
		Name:        n.Name,
		Status:      status,
		StatusColor: string(color),
		Roles:       NodeRoles(n),
		Age:         FormatAge(n.CreationTimestamp.Time),
	}
}

// NodeStatus mirrors `kubectl get nodes`' STATUS column: the Ready
// condition, plus a "SchedulingDisabled" suffix when the node is cordoned
// (spec.unschedulable) — this is exactly the field `kubectl cordon` flips,
// which is what Phase 19's definition of done exercises.
func NodeStatus(n corev1.Node) (status string, color StatusColor) {
	ready := false
	for _, c := range n.Status.Conditions {
		if c.Type == corev1.NodeReady {
			ready = c.Status == corev1.ConditionTrue
			break
		}
	}

	if ready {
		status, color = "Ready", StatusOK
	} else {
		status, color = "NotReady", StatusErr
	}

	if n.Spec.Unschedulable {
		status += ",SchedulingDisabled"
		if color == StatusOK {
			color = StatusWarn
		}
	}
	return status, color
}

// NodeRoles joins every node-role.kubernetes.io/<role> label's <role> part,
// the same convention `kubectl get nodes` reads — "<none>" when a node
// carries none (common for plain worker nodes).
func NodeRoles(n corev1.Node) string {
	roles := make([]string, 0, 2)
	for label := range n.Labels {
		if role, ok := strings.CutPrefix(label, nodeRoleLabelPrefix); ok {
			roles = append(roles, role)
		}
	}
	if len(roles) == 0 {
		return "<none>"
	}
	sort.Strings(roles)
	return strings.Join(roles, ",")
}
