package main

import (
	"context"
	"errors"

	authnv1 "k8s.io/api/authentication/v1"
	authzv1 "k8s.io/api/authorization/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	"github.com/f1nn17/vinaire/backend/internal/authn"
	"github.com/f1nn17/vinaire/backend/internal/clusters"
)

// tokenValidator asks the default cluster whether a pasted token is accepted, by
// making the cheapest call any authenticated identity may make: a
// SelfSubjectAccessReview for `get /version`. A 401 means the token is not valid
// (authn.ErrInvalidToken); any other failure means the cluster couldn't be asked.
// The token is never put in an error message.
func tokenValidator(registry *clusters.Registry) authn.TokenValidator {
	return func(ctx context.Context, token string) error {
		entry := registry.Default()
		if entry == nil || entry.RESTConfig == nil {
			return errors.New("no cluster to validate the token against")
		}
		cs, err := entry.ClientsetForToken(token)
		if err != nil {
			return errors.New("couldn't build a client for the cluster")
		}
		_, err = cs.AuthorizationV1().SelfSubjectAccessReviews().Create(ctx, &authzv1.SelfSubjectAccessReview{
			Spec: authzv1.SelfSubjectAccessReviewSpec{
				NonResourceAttributes: &authzv1.NonResourceAttributes{Path: "/version", Verb: "get"},
			},
		}, metav1.CreateOptions{})
		switch {
		case err == nil:
			return nil
		case apierrors.IsUnauthorized(err):
			return authn.ErrInvalidToken
		default:
			return errors.New("the cluster couldn't be reached")
		}
	}
}

// tokenUsername asks the default cluster who a token is (a SelfSubjectReview, which every authenticated identity may
// make), so the audit trail can name the person. Best effort: "" when the cluster is older than that API or refuses.
func tokenUsername(registry *clusters.Registry) func(ctx context.Context, token string) string {
	return func(ctx context.Context, token string) string {
		entry := registry.Default()
		if entry == nil || entry.RESTConfig == nil {
			return ""
		}
		cs, err := entry.ClientsetForToken(token)
		if err != nil {
			return ""
		}
		res, err := cs.AuthenticationV1().SelfSubjectReviews().Create(ctx, &authnv1.SelfSubjectReview{}, metav1.CreateOptions{})
		if err != nil {
			return ""
		}
		return sanitizeIdentity(res.Status.UserInfo.Username)
	}
}

// sanitizeIdentity bounds a name the cluster reported before it is stored and logged (it is untrusted text).
func sanitizeIdentity(s string) string {
	if len(s) > 253 {
		s = s[:253]
	}
	out := make([]rune, 0, len(s))
	for _, r := range s {
		if r < 0x20 || r == 0x7f {
			continue
		}
		out = append(out, r)
	}
	return string(out)
}
