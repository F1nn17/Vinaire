package gitops

import (
	"context"
	"strings"
	"testing"

	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/client-go/rest"
)

// A panic on what a repository holds fails that source's sync, not the process (audit 13, W-2).

type panickingApplier struct{ fakeApplier }

func (panickingApplier) Apply(context.Context, *unstructured.Unstructured, bool) error {
	panic("manifest-SECRET")
}

func TestAPanicInASyncFailsItAndStaysOnRecord(t *testing.T) {
	h := newHarness(t, map[string]string{"k8s/cm.yaml": cmYAML})
	v := h.add(t, nil)
	h.m.newApplier = func(*rest.Config, Source) (Applier, error) { return panickingApplier{fakeApplier{h.cl}}, nil }
	h.audit = nil

	rt := h.rt(t, v.ID)
	h.m.reconcile(context.Background(), rt, Caller{Name: "bob", Detail: map[string]any{"subject": "s-1"}})
	got := rt.view()
	if got.Status.Phase != PhaseError || got.Status.Message != "internal error" || strings.Contains(got.Status.Message, "SECRET") {
		t.Fatalf("%+v", got.Status)
	}
	if len(h.audit) != 1 || h.audit[0]["identity"] != "bob" || h.audit[0]["action"] != "gitops-apply" || h.audit[0]["subject"] != "s-1" {
		t.Fatalf("%v", h.audit)
	}
	if len(h.m.sem) != 0 {
		t.Error("the sync's slot is still taken")
	}
}
