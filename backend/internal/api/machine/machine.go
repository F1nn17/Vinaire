// Package machine is what a request says about a machine reached over SSH, and who may grow a cluster with it: shared by
// internal/api/nodes (adding a node) and internal/api/clusteradmin (a cluster made or read over SSH).
package machine

import (
	"context"
	"fmt"
	"net/http"
	"regexp"

	authorizationv1 "k8s.io/api/authorization/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/client-go/kubernetes"

	"github.com/f1nn17/vinaire/backend/internal/api/respond"
	"github.com/f1nn17/vinaire/backend/internal/provision"
)

// MaxProvisionBody bounds the body of a request that carries SSH credentials.
const MaxProvisionBody = 64 << 10

// RequireNodeCreate checks, with the caller's own identity, that they could
// create Nodes — the real-RBAC stand-in for "may this person grow the cluster".
func RequireNodeCreate(ctx context.Context, w http.ResponseWriter, clientset *kubernetes.Clientset) bool {
	review, err := clientset.AuthorizationV1().SelfSubjectAccessReviews().Create(ctx, &authorizationv1.SelfSubjectAccessReview{
		Spec: authorizationv1.SelfSubjectAccessReviewSpec{
			ResourceAttributes: &authorizationv1.ResourceAttributes{Verb: "create", Resource: "nodes"},
		},
	}, metav1.CreateOptions{})
	if err != nil {
		respond.K8sError(w, err)
		return false
	}
	if !review.Status.Allowed {
		respond.Error(w, http.StatusForbidden, "Not allowed — adding nodes requires permission to create nodes in this cluster")
		return false
	}
	return true
}

// ProvisioningEnabled writes the refusal and returns false when this backend has no job registry.
func ProvisioningEnabled(w http.ResponseWriter, provisions *provision.Registry) bool {
	if provisions == nil {
		respond.Error(w, http.StatusServiceUnavailable, "node provisioning is not enabled on this backend")
		return false
	}
	return true
}

var fingerprintRe = regexp.MustCompile(`^SHA256:[A-Za-z0-9+/]{43}$`)

// SSHAuth is how a request logs in to a machine.
type SSHAuth struct {
	Type       string           `json:"type"` // "key" | "password"
	Password   provision.Secret `json:"password"`
	PrivateKey provision.Secret `json:"privateKey"`
	Passphrase provision.Secret `json:"passphrase"`
}

// SSHTarget is a machine as a request names it.
type SSHTarget struct {
	Host               string  `json:"host"`
	Port               int     `json:"port"`
	Username           string  `json:"username"`
	Auth               SSHAuth `json:"auth"`
	HostKeyFingerprint string  `json:"hostKeyFingerprint"`
}

// ToTarget checks what the request said about one machine; label names it in the refusal.
func (t SSHTarget) ToTarget(label string) (provision.Target, error) {
	if t.Port == 0 {
		t.Port = 22
	}
	if t.Username == "" {
		return provision.Target{}, fmt.Errorf("%s: username is required", label)
	}
	if !fingerprintRe.MatchString(t.HostKeyFingerprint) {
		return provision.Target{}, fmt.Errorf("%s: confirm the host key fingerprint first", label)
	}
	creds := provision.Credentials{Username: t.Username}
	switch t.Auth.Type {
	case "key":
		if t.Auth.PrivateKey == "" {
			return provision.Target{}, fmt.Errorf("%s: a private key is required", label)
		}
		creds.PrivateKey, creds.Passphrase = t.Auth.PrivateKey, t.Auth.Passphrase
	case "password":
		if t.Auth.Password == "" {
			return provision.Target{}, fmt.Errorf("%s: a password is required", label)
		}
		creds.Password = t.Auth.Password
	default:
		return provision.Target{}, fmt.Errorf(`%s: auth.type must be "key" or "password"`, label)
	}
	if _, err := provision.ValidateTarget(context.Background(), t.Host, t.Port, t.Username); err != nil {
		return provision.Target{}, fmt.Errorf("%s: %w", label, err)
	}
	return provision.Target{Host: t.Host, Port: t.Port, Creds: creds, HostKeyFingerprint: t.HostKeyFingerprint}, nil
}

// Started answers a request that started a run.
type Started struct {
	JobID string `json:"jobId"`
}

// KubeadmRequest is the kubeadm part of a create-cluster request.
type KubeadmRequest struct {
	Minor                 string   `json:"minor"`
	CNI                   string   `json:"cni"`
	SingleNode            bool     `json:"singleNode"`
	ControlPlaneEndpoint  string   `json:"controlPlaneEndpoint"`
	IgnorePreflightErrors []string `json:"ignorePreflightErrors"`
}

// Options checks the request against the kubeadm configuration.
func (k KubeadmRequest) Options() (provision.KubeadmOptions, error) {
	return provision.NormalizeKubeadmOptions(provision.CurrentKubeadmConfig(), provision.KubeadmOptions{
		Minor: k.Minor, CNI: k.CNI, SingleNode: k.SingleNode,
		ControlPlaneEndpoint: k.ControlPlaneEndpoint, IgnorePreflightErrors: k.IgnorePreflightErrors,
	})
}
