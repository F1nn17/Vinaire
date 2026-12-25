// Package respond writes the REST API's answers: JSON, an error, and a client-go error as the HTTP status it means. It is
// a leaf that internal/api and the areas split off it share (docs/adr/split-api-by-area.md).
package respond

import (
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"net/http"

	apierrors "k8s.io/apimachinery/pkg/api/errors"
)

// JSON answers 200 with v.
func JSON(w http.ResponseWriter, v any) {
	w.Header().Set("Content-Type", "application/json")
	if err := json.NewEncoder(w).Encode(v); err != nil {
		slog.Error("encode response", "error", err)
	}
}

// Error answers status with {"error": message}.
func Error(w http.ResponseWriter, status int, message string) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	if err := json.NewEncoder(w).Encode(map[string]string{"error": message}); err != nil {
		slog.Error("encode error response", "error", err)
	}
}

// ClusterDidNotAnswer has its Russian text in the frontend's dictionary, keyed by these very words.
const ClusterDidNotAnswer = "the cluster did not answer in time"

// K8sError maps a client-go error to the HTTP status it actually
// means, instead of flattening everything to 502. Since Roadmap Phase 10,
// every Kubernetes API call runs as the caller's own logged-in identity
// (see internal/api's resolveCluster), so a permission error here is a *real* RBAC
// decision — an unauthorized attempt must come back as 403, not a
// generic gateway error, for the frontend's "not authorized" handling to
// work and for this to actually match what `kubectl` would show.
func K8sError(w http.ResponseWriter, err error) {
	status := http.StatusBadGateway
	message := err.Error()

	switch {
	// Vinaire's own limit ran out (internal/api/readtimeout.go): the cluster accepted the request and didn't answer
	case errors.Is(err, context.DeadlineExceeded):
		status = http.StatusGatewayTimeout
		message = ClusterDidNotAnswer
	case apierrors.IsForbidden(err):
		status = http.StatusForbidden
		message = ForbiddenMessage(err)
	case apierrors.IsUnauthorized(err):
		status = http.StatusUnauthorized
	case apierrors.IsNotFound(err):
		status = http.StatusNotFound
	case apierrors.IsConflict(err), apierrors.IsAlreadyExists(err):
		status = http.StatusConflict
	case apierrors.IsInvalid(err), apierrors.IsBadRequest(err):
		status = http.StatusUnprocessableEntity
		message = StatusMessage(err)
	}
	Error(w, status, message)
}

// ForbiddenMessage extracts the Kubernetes API server's own explanation for
// a Forbidden error (it already names the verb/resource/namespace, e.g.
// `deployments.apps "x" is forbidden: User "y" cannot patch resource
// "deployments" in API group "apps" in the namespace "z"`) — Roadmap
// Phase 17 wants a specific, request-derived message in the response body,
// not this backend's own wrapping prefix (e.g. "list pods: ") tacked in
// front of it. errors.As unwraps through that wrapping to find the
// underlying *apierrors.StatusError.
func ForbiddenMessage(err error) string {
	var statusErr *apierrors.StatusError
	if errors.As(err, &statusErr) {
		return statusErr.Status().Message
	}
	return err.Error()
}

// StatusMessage pulls the API server's own explanation out of a StatusError
// (for a dry-run rejection that's the specific field-level validation
// failure), not this backend's wrapping prefix.
func StatusMessage(err error) string {
	var statusErr *apierrors.StatusError
	if errors.As(err, &statusErr) {
		return statusErr.Status().Message
	}
	return err.Error()
}
