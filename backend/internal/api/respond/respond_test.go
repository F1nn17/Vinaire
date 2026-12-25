package respond

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/runtime/schema"
)

// A cluster's refusal must reach the person as that refusal, not as a gateway error.
func TestAClientGoErrorBecomesTheStatusItMeans(t *testing.T) {
	gr := schema.GroupResource{Resource: "nodes"}
	for name, c := range map[string]struct {
		err    error
		status int
		says   string
	}{
		"forbidden":      {fmt.Errorf("list: %w", apierrors.NewForbidden(gr, "n", errors.New("no"))), http.StatusForbidden, "forbidden"},
		"unauthorized":   {apierrors.NewUnauthorized("who"), http.StatusUnauthorized, "who"},
		"not found":      {apierrors.NewNotFound(gr, "n"), http.StatusNotFound, "not found"},
		"conflict":       {apierrors.NewConflict(gr, "n", errors.New("changed")), http.StatusConflict, "changed"},
		"already exists": {apierrors.NewAlreadyExists(gr, "n"), http.StatusConflict, "already exists"},
		"bad request":    {fmt.Errorf("create: %w", apierrors.NewBadRequest("bad field")), http.StatusUnprocessableEntity, `{"error":"bad field"}`},
		"too slow":       {context.DeadlineExceeded, http.StatusGatewayTimeout, ClusterDidNotAnswer},
		"anything else":  {errors.New("boom"), http.StatusBadGateway, "boom"},
	} {
		w := httptest.NewRecorder()
		K8sError(w, c.err)
		if w.Code != c.status || !strings.Contains(w.Body.String(), c.says) || w.Header().Get("Content-Type") != "application/json" {
			t.Errorf("%s: %d %s", name, w.Code, w.Body)
		}
	}
	plain := errors.New("plain")
	if ForbiddenMessage(plain) != "plain" || StatusMessage(plain) != "plain" {
		t.Error("an error that is no StatusError keeps its words")
	}
}

func TestJSON(t *testing.T) {
	w := httptest.NewRecorder()
	JSON(w, map[string]int{"a": 1})
	if w.Code != http.StatusOK || strings.TrimSpace(w.Body.String()) != `{"a":1}` {
		t.Errorf("%d %s", w.Code, w.Body)
	}
}
