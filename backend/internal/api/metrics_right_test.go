package api

import (
	"context"
	"net/http"
	"net/http/httptest"
	"net/url"
	"testing"

	authzv1 "k8s.io/api/authorization/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/client-go/kubernetes/fake"
	k8stesting "k8s.io/client-go/testing"
)

func fakeWithMetricsRight(allowed bool, asked *authzv1.ResourceAttributes) *fake.Clientset {
	cs := fake.NewSimpleClientset()
	cs.PrependReactor("create", "selfsubjectaccessreviews", func(a k8stesting.Action) (bool, runtime.Object, error) {
		r := a.(k8stesting.CreateAction).GetObject().(*authzv1.SelfSubjectAccessReview)
		*asked = *r.Spec.ResourceAttributes
		r.Status.Allowed = allowed
		return true, r, nil
	})
	return cs
}

func TestFixedPrometheusAndAlertmanagerNeedTheCallersRight(t *testing.T) {
	hits := 0
	up := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { hits++; _, _ = w.Write([]byte(`{}`)) }))
	defer up.Close()
	h := &Handler{PrometheusURL: up.URL, AlertmanagerURL: up.URL}

	var asked authzv1.ResourceAttributes
	cs := fakeWithMetricsRight(false, &asked)
	if fetch, reason := h.prometheusFetcher(context.Background(), "c", cs); fetch != nil || reason == "" {
		t.Fatal("Prometheus at a fixed URL was offered to a caller without the right")
	}
	if fetch, reason := h.alertmanagerFetcher(context.Background(), cs); fetch != nil || reason == "" {
		t.Fatal("Alertmanager at a fixed URL was offered to a caller without the right")
	}
	if asked.Group != "vinaire.io" || asked.Resource != MetricsRight || asked.Verb != "get" {
		t.Errorf("asked %+v", asked)
	}
	if hits != 0 {
		t.Error("the upstream was contacted for a refused caller")
	}

	cs = fakeWithMetricsRight(true, &asked)
	fetch, _ := h.prometheusFetcher(context.Background(), "c", cs)
	if fetch == nil {
		t.Fatal("a caller with the right was refused")
	}
	if _, err := fetch(context.Background(), "/api/v1/query", url.Values{}); err != nil || hits != 1 {
		t.Errorf("err=%v hits=%d", err, hits)
	}
}
