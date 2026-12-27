// Roadmap Phase 180 (audit VNR-32): a manifest the schema refuses comes back from the API server as a text only, which
// internal/gitops matches to tell replicas the cause in fixed words. This is what notices that Kubernetes changed the
// wording (after an upgrade of k3s): the page would then say only that the manifest doesn't match the schema.
//
//go:build integration

package integration

import (
	"context"
	"fmt"
	"strings"
	"testing"
	"time"

	appsv1 "k8s.io/api/apps/v1"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/client-go/kubernetes"
	"k8s.io/client-go/tools/clientcmd"

	"github.com/f1nn17/vinaire/backend/internal/gitops"
)

func TestGitOpsNamesTheCauseOfASchemaError(t *testing.T) {
	const marker = "hunter2"
	ctx := context.Background()
	cfg, err := clientcmd.NewNonInteractiveDeferredLoadingClientConfig(clientcmd.NewDefaultClientConfigLoadingRules(), nil).ClientConfig()
	if err != nil {
		t.Fatal(err)
	}
	cs, err := kubernetes.NewForConfig(cfg)
	if err != nil {
		t.Fatal(err)
	}
	ns := fmt.Sprintf("gitops-cause-ci-%d", time.Now().Unix()%1000000)
	if _, err := cs.CoreV1().Namespaces().Create(ctx, &corev1.Namespace{ObjectMeta: metav1.ObjectMeta{Name: ns}}, metav1.CreateOptions{}); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = cs.CoreV1().Namespaces().Delete(ctx, ns, metav1.DeleteOptions{}) })
	if _, err := cs.CoreV1().ConfigMaps(ns).Create(ctx, &corev1.ConfigMap{ObjectMeta: metav1.ObjectMeta{Name: "c"}}, metav1.CreateOptions{}); err != nil {
		t.Fatal(err)
	}
	none := int32(0)
	labels := map[string]string{"app": "d"}
	if _, err := cs.AppsV1().Deployments(ns).Create(ctx, &appsv1.Deployment{ObjectMeta: metav1.ObjectMeta{Name: "d"}, Spec: appsv1.DeploymentSpec{
		Replicas: &none, Selector: &metav1.LabelSelector{MatchLabels: labels},
		Template: corev1.PodTemplateSpec{ObjectMeta: metav1.ObjectMeta{Labels: labels}, Spec: corev1.PodSpec{Containers: []corev1.Container{{Name: "a", Image: "busybox"}}}},
	}}, metav1.CreateOptions{}); err != nil {
		t.Fatal(err)
	}
	applier, err := gitops.NewApplier(cfg, gitops.Source{ID: "live", Namespace: ns})
	if err != nil {
		t.Fatal(err)
	}

	object := func(apiVersion, kind, name string, fields map[string]any) *unstructured.Unstructured {
		o := map[string]any{"apiVersion": apiVersion, "kind": kind, "metadata": map[string]any{"name": name}}
		for k, v := range fields {
			o[k] = v
		}
		return &unstructured.Unstructured{Object: o}
	}
	check := func(what string, o *unstructured.Unstructured, want string) {
		t.Helper()
		st := applier.Check(ctx, o)
		if got := gitops.CheckCause(st); got != want || strings.Contains(got, marker) {
			t.Errorf("%s: cause %q, want %q; the API server said: %s", what, got, want, st.Message)
		}
	}

	check("unknown field", object("v1", "ConfigMap", "c", map[string]any{marker: marker}), "a field the schema doesn't know")
	check("wrong type", object("apps/v1", "Deployment", "d", map[string]any{"spec": map[string]any{"replicas": marker}}),
		"a value of the wrong type at spec.replicas")
	check("several errors", object("v1", "ConfigMap", "c", map[string]any{"data": map[string]any{marker: int64(5), "k": int64(6)}}),
		"a value of the wrong type at data[…]")
	item := map[string]any{"name": marker, marker: marker}
	template := map[string]any{"spec": map[string]any{"containers": []any{item}}}
	check("in a list item", object("apps/v1", "Deployment", "d", map[string]any{"spec": map[string]any{"template": template}}),
		"a field the schema doesn't know at spec.template.spec.containers[…]")
	check("unknown kind", object("example.invalid/v1", "Widget", "w", nil),
		"the cluster doesn't serve this kind — is its CustomResourceDefinition installed?")

	// a missing object is only refused when it is applied, and then nothing is written
	err = applier.Apply(ctx, object("v1", "ConfigMap", "new", map[string]any{marker: marker}), false)
	if got := gitops.ApplyCause(err); got != "a field the schema doesn't know" {
		t.Errorf("apply: cause %q; the API server said: %v", got, err)
	}
}
