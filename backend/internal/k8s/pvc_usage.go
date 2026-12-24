package k8s

import (
	"bytes"
	"context"
	"errors"
	"math"
	"net/http"
	"path"
	"strconv"
	"strings"

	corev1 "k8s.io/api/core/v1"
	"k8s.io/client-go/kubernetes"
	"k8s.io/client-go/kubernetes/scheme"
	"k8s.io/client-go/rest"
	"k8s.io/client-go/tools/remotecommand"
)

// Measuring how full a volume claim is when the kubelet doesn't say (local-path and the like): `du` in a pod
// that already mounts it, run only when a person asks for it (owner's decision of 2026-12-23). `df` would
// report the whole disk of the node for such a volume, so it is not used.

// ClaimMount is a running container that has the claim mounted.
type ClaimMount struct {
	Pod, Container, Path string
	// SubPathOnly: only a part of the volume is mounted here, so the figure covers that part.
	SubPathOnly bool
}

// FindClaimMount picks the container to measure from: a running one, preferring a mount of the whole volume.
func FindClaimMount(pods []corev1.Pod, claim string) (ClaimMount, bool) {
	var part *ClaimMount
	for _, pod := range pods {
		if pod.Status.Phase != corev1.PodRunning || pod.DeletionTimestamp != nil {
			continue
		}
		volumes := map[string]bool{}
		for _, v := range pod.Spec.Volumes {
			if v.PersistentVolumeClaim != nil && v.PersistentVolumeClaim.ClaimName == claim {
				volumes[v.Name] = true
			}
		}
		if len(volumes) == 0 {
			continue
		}
		running := map[string]bool{}
		for _, s := range pod.Status.ContainerStatuses {
			running[s.Name] = s.State.Running != nil
		}
		for _, c := range pod.Spec.Containers {
			for _, m := range c.VolumeMounts {
				if !volumes[m.Name] || !running[c.Name] || !path.IsAbs(m.MountPath) {
					continue
				}
				found := ClaimMount{Pod: pod.Name, Container: c.Name, Path: m.MountPath, SubPathOnly: m.SubPath != "" || m.SubPathExpr != ""}
				if !found.SubPathOnly {
					return found, true
				}
				if part == nil {
					part = &found
				}
			}
		}
	}
	if part != nil {
		return *part, true
	}
	return ClaimMount{}, false
}

// limitedBuffer keeps the first max bytes and silently drops the rest: the output is the container's text.
type limitedBuffer struct {
	bytes.Buffer
	max int
}

func (b *limitedBuffer) Write(p []byte) (int, error) {
	if room := b.max - b.Len(); room > 0 {
		b.Buffer.Write(p[:min(room, len(p))])
	}
	return len(p), nil
}

// ParseDU reads the size from the output of `du -sk`: kibibytes, then the path.
func ParseDU(out string) (int64, error) {
	fields := strings.Fields(out)
	if len(fields) < 2 {
		return 0, errors.New("du printed nothing usable")
	}
	kib, err := strconv.ParseInt(fields[0], 10, 64)
	if err != nil || kib < 0 || kib > math.MaxInt64/1024 {
		return 0, errors.New("du printed nothing usable")
	}
	return kib * 1024, nil
}

// MeasureMount runs du in the container. No shell: the mount path is one argument. partial means du printed a
// total but also failed (usually files it may not read), so the real figure is higher.
func MeasureMount(ctx context.Context, clientset kubernetes.Interface, cfg *rest.Config, namespace string, m ClaimMount) (used int64, partial bool, err error) {
	req := clientset.CoreV1().RESTClient().Post().Resource("pods").Namespace(namespace).Name(m.Pod).SubResource("exec").
		VersionedParams(&corev1.PodExecOptions{
			Container: m.Container,
			Command:   []string{"du", "-s", "-k", "-x", "--", m.Path},
			Stdout:    true,
			Stderr:    true,
		}, scheme.ParameterCodec)
	executor, err := remotecommand.NewSPDYExecutor(cfg, http.MethodPost, req.URL())
	if err != nil {
		return 0, false, err
	}
	out, errOut := &limitedBuffer{max: 4 << 10}, &limitedBuffer{max: 1 << 10}
	runErr := executor.StreamWithContext(ctx, remotecommand.StreamOptions{Stdout: out, Stderr: errOut})
	used, parseErr := ParseDU(out.String())
	switch {
	case ctx.Err() != nil:
		return 0, false, ctx.Err()
	case parseErr == nil:
		return used, runErr != nil, nil
	case runErr != nil:
		return 0, false, runErr
	default:
		return 0, false, parseErr
	}
}
