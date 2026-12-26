package stream

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"sync/atomic"
	"time"

	authzv1 "k8s.io/api/authorization/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/client-go/kubernetes"

	"github.com/f1nn17/vinaire/backend/internal/authn"
	"github.com/f1nn17/vinaire/backend/internal/clusters"
	"github.com/f1nn17/vinaire/backend/internal/safego"
)

// The API server authorizes a terminal, a log follow or a port-forward once, when it is opened: RBAC taken away
// afterwards does not end it (Roadmap Phase 171). So the guard of such a stream asks the cluster again, every check
// interval, the question the API server answered at open — a SelfSubjectAccessReview with the caller's own current
// credential, never Vinaire's (authn.ModeDisabled has no other identity: there the operation itself runs as Vinaire).
//
// An explicit "no" ends the stream at once. A question that can't be answered (the cluster unreachable, slow or
// refusing the credential) is tolerated: the stream ends after rightsFailureLimit failures in a row, and an answer
// starts the count again. Nothing is cached: an open stream costs one review per right per interval.

const rightsFailureLimit = 3

// rightsCheckTimeoutNs bounds one review, so a cluster that hangs counts as a failure (a variable so tests can
// shorten it).
var rightsCheckTimeoutNs atomic.Int64

func init() { rightsCheckTimeoutNs.Store(int64(5 * time.Second)) }

func rightsCheckTimeout() time.Duration { return time.Duration(rightsCheckTimeoutNs.Load()) }

var errSessionGone = errors.New("the session has ended")

// rightsAsker answers whether the caller still has the rights a stream was opened with. (false, nil) is the
// cluster's "no"; an error means it could not be told.
type rightsAsker func(ctx context.Context) (bool, error)

// askRights builds the asker of one stream. The credential is read each time, so a renewed sign-in is asked with
// its new token; a clientset is built only when the token changes.
func askRights(auth *authn.Manager, sess *authn.Session, opened *clusters.Entry, needs []authzv1.ResourceAttributes) rightsAsker {
	var token string
	var own *kubernetes.Clientset
	return func(ctx context.Context) (bool, error) {
		client := opened.Clientset
		if auth.Mode != authn.ModeDisabled {
			cur, ok := auth.Current(ctx, sess)
			if !ok {
				return false, errSessionGone
			}
			t, err := auth.TokenForCluster(cur, opened.Name)
			if err != nil {
				return false, err
			}
			if own == nil || t != token {
				c, err := opened.ClientsetForToken(t)
				if err != nil {
					return false, err
				}
				own, token = c, t
			}
			client = own
		}
		if client == nil {
			return false, errors.New("no kubernetes client")
		}
		var unanswered error
		for i := range needs {
			allowed, err := review(ctx, client, needs[i])
			switch {
			case err != nil:
				unanswered = err
			case !allowed:
				return false, nil
			}
		}
		return unanswered == nil, unanswered
	}
}

// review is one SelfSubjectAccessReview. "Not allowed" together with an evaluation error and no denial is an
// authorizer that could not decide, not a "no".
func review(ctx context.Context, client *kubernetes.Clientset, need authzv1.ResourceAttributes) (bool, error) {
	ctx, cancel := context.WithTimeout(ctx, rightsCheckTimeout())
	defer cancel()
	res, err := client.AuthorizationV1().SelfSubjectAccessReviews().Create(ctx, &authzv1.SelfSubjectAccessReview{
		Spec: authzv1.SelfSubjectAccessReviewSpec{ResourceAttributes: &need},
	}, metav1.CreateOptions{})
	if err != nil {
		return false, err
	}
	s := res.Status
	if !s.Allowed && !s.Denied && s.EvaluationError != "" {
		return false, fmt.Errorf("the cluster could not evaluate the right: %s", s.EvaluationError)
	}
	return s.Allowed, nil
}

// watchRights asks every check interval, in a goroutine of its own (a slow cluster must not delay the session,
// idle and lifetime checks), until ctx ends.
func (g *guard) watchRights(ctx context.Context, ask rightsAsker) {
	go func() {
		// a stream whose rights are no longer checked must not stay open
		defer func() {
			if v := recover(); v != nil {
				_ = safego.Report(safego.SessionGuard, v)
				g.stop(ReasonRightsUnverifiable)
			}
		}()
		t := time.NewTicker(sessionCheckInterval())
		defer t.Stop()
		failures := 0
		for {
			select {
			case <-ctx.Done():
				return
			case <-t.C:
			}
			allowed, err := ask(ctx)
			if ctx.Err() != nil {
				return // the stream is over: what a cancelled question says is nothing
			}
			switch {
			case errors.Is(err, errSessionGone):
				g.stop(ReasonSessionEnded)
				return
			case err != nil:
				if failures++; failures >= rightsFailureLimit {
					slog.Warn("stream: closing, the caller's rights could not be checked", "failures", failures, "error", err)
					g.stop(ReasonRightsUnverifiable)
					return
				}
				slog.Debug("stream: couldn't check the caller's rights", "failures", failures, "error", err)
			case !allowed:
				g.stop(ReasonRightsRevoked)
				return
			default:
				failures = 0
			}
		}
	}()
}

// newStreamGuard is the guard of a stream into a cluster: it ends with the session and the registry entry
// (streamCheck), at its idle and lifetime limits, and when the caller loses one of needs — the rights the API
// server asked for when the stream was opened.
func newStreamGuard(parent context.Context, auth *authn.Manager, sess *authn.Session, registry *clusters.Registry, cluster string,
	opened *clusters.Entry, idle, max time.Duration, needs ...authzv1.ResourceAttributes) (context.Context, *guard) {
	ctx, g := newGuardReason(parent, streamCheck(auth, sess, registry, cluster, opened), idle, max)
	if opened != nil && len(needs) > 0 {
		g.watchRights(ctx, askRights(auth, sess, opened, needs))
	}
	return ctx, g
}

// podRight is the right to a pod's subresource, by name (a Role may list resourceNames).
func podRight(verb, subresource, namespace, name string) authzv1.ResourceAttributes {
	return authzv1.ResourceAttributes{Verb: verb, Resource: "pods", Subresource: subresource, Namespace: namespace, Name: name}
}
