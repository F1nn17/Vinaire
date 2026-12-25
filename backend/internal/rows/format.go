package rows

import (
	"fmt"
	"log/slog"

	"k8s.io/apimachinery/pkg/api/resource"
	"sigs.k8s.io/yaml"
)

// How the detail pages write a quantity and an object, shared by internal/api and the areas split off it.

// FormatMilli writes a CPU quantity in millicores.
func FormatMilli(q resource.Quantity) string { return fmt.Sprintf("%dm", q.MilliValue()) }

// FormatMebibytes writes a memory quantity in Mi.
func FormatMebibytes(q resource.Quantity) string { return fmt.Sprintf("%dMi", q.Value()/(1024*1024)) }

// FormatQuantity is format(q), or "no limit" for an unset one.
func FormatQuantity(q resource.Quantity, format func(resource.Quantity) string) string {
	if q.IsZero() {
		return "no limit"
	}
	return format(q)
}

// MarshalYAML renders v (any Kubernetes API object) as YAML, the same shape
// `kubectl get <resource> -o yaml` would print. Marshaling failures are
// logged rather than propagated — a broken YAML tab shouldn't take down the
// rest of a detail page that already has good data.
func MarshalYAML(v any) string {
	out, err := yaml.Marshal(v)
	if err != nil {
		slog.Error("marshal yaml", "error", err)
		return ""
	}
	return string(out)
}
