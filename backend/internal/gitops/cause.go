package gitops

// The cause of an error as other replicas may be told it (Roadmap Phase 178, audit VNR-30). The text of an error from
// the API server, the repository or a manifest can quote a value, so none of it is shared or logged. What is shared is
// built here from closed lists: the words below, numbers, a manifest's file name and a line number.

import (
	"context"
	"crypto/tls"
	"crypto/x509"
	"errors"
	"fmt"
	"net"
	"strings"
	"unicode"

	"github.com/go-git/go-git/v5/plumbing"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
)

const (
	maxCauses       = 3
	maxPathSegments = 12
	maxCauseText    = 400
	maxSharedFile   = 200
)

func words(list string) map[string]bool {
	out := map[string]bool{}
	for _, w := range strings.Fields(list) {
		out[w] = true
	}
	return out
}

var (
	// safeFields are the only names a shared field path may hold: field names of Kubernetes' own objects. A key that a
	// person chose (in data, labels, a custom resource…) is either not here, or sits behind a map, where the path ends.
	safeFields = words(`accessModes affinity annotations apiVersion args automountServiceAccountToken backend backoffLimit
		binaryData claimName clusterIP command completions concurrencyPolicy configMap configMapKeyRef configMapRef
		containerPort containers data dnsPolicy emptyDir env envFrom finalizers host hostAliases hostIPC hostNetwork hostPID
		hostPath http httpGet image imagePullPolicy imagePullSecrets ingressClassName initContainers items jobTemplate key
		kind labels lifecycle limits livenessProbe loadBalancerIP matchExpressions matchLabels metadata minReadySeconds
		mountPath name namespace nodeName nodePort nodeSelector number operator ownerReferences parallelism path pathType
		paths persistentVolumeClaim podAffinity podAntiAffinity podManagementPolicy port ports preStop priorityClassName
		protocol readinessProbe replicas requests resources restartPolicy revisionHistoryLimit roleRef rules schedule
		secret secretKeyRef secretName secretRef securityContext selector service serviceAccountName serviceName spec
		startupProbe stringData strategy subPath subjects targetPort template terminationGracePeriodSeconds tls
		tolerations topologySpreadConstraints type updateStrategy value valueFrom verbs volumeClaimTemplates
		volumeMode volumeMounts volumeName volumes storage storageClassName resourceNames apiGroups`)
	// the keys under these are a person's own
	mapFields = words(`annotations binaryData data labels limits matchLabels nodeSelector requests stringData`)
	// lists whose items the API server names by a value (env[name="…"]): the item is left out, the path goes on
	listFields = words(`containers env initContainers ports volumeMounts volumes`)

	safeCauseTypes = words(`FieldManagerConflict FieldValueDuplicate FieldValueForbidden FieldValueInvalid
		FieldValueNotFound FieldValueNotSupported FieldValueRequired FieldValueTooLong FieldValueTooMany
		FieldValueTypeInvalid`)
)

func isIndex(s string) bool {
	if len(s) == 0 || len(s) > 3 {
		return false
	}
	return strings.Trim(s, "0123456789") == ""
}

// bracketEnd is where the "[…]" at the start of s closes (a "]" inside a quoted value doesn't count), or -1.
func bracketEnd(s string) int {
	quoted := false
	for i := 1; i < len(s); i++ {
		switch s[i] {
		case '\\':
			if quoted {
				i++
			}
		case '"':
			quoted = !quoted
		case ']':
			if !quoted {
				return i
			}
		}
	}
	return -1
}

// safeFieldPath is the part of an API error's field path that holds no word a person chose. "…" says it was cut.
func safeFieldPath(field string) string {
	rest := strings.TrimPrefix(field, ".")
	out, last := "", ""
	for n := 0; rest != ""; n++ {
		end := strings.IndexAny(rest, ".[")
		if end < 0 {
			end = len(rest)
		}
		name := rest[:end]
		if !safeFields[name] || n >= maxPathSegments {
			if out == "" {
				return ""
			}
			return out + "…"
		}
		if out != "" {
			out += "."
		}
		out, last, rest = out+name, name, rest[end:]
		// a selector is either a structure (matchLabels) or, in a Service, a map
		isMap := mapFields[name] || name == "selector" && rest != "" &&
			!strings.HasPrefix(rest, ".matchLabels") && !strings.HasPrefix(rest, ".matchExpressions")
		if isMap && rest != "" {
			return out + "[…]"
		}
		for strings.HasPrefix(rest, "[") {
			close := bracketEnd(rest)
			if close > 0 && isIndex(rest[1:close]) {
				out, rest = out+rest[:close+1], rest[close+1:]
				continue
			}
			out += "[…]"
			if close < 0 || !listFields[last] {
				return out
			}
			rest = rest[close+1:]
		}
		rest = strings.TrimPrefix(rest, ".")
	}
	return out
}

// causeSummary names up to maxCauses of an API error's causes by their type and the safe part of their field, never by
// their message. A refusal by the schema has neither a reason nor causes, only a text: schemaCause.
func causeSummary(err error) string {
	var st apierrors.APIStatus
	if !errors.As(err, &st) {
		return ""
	}
	status := st.Status()
	if status.Details == nil {
		return schemaCause(status.Message)
	}
	var found []string
	for _, c := range status.Details.Causes {
		if !safeCauseTypes[string(c.Type)] {
			continue
		}
		p := string(c.Type)
		if f := safeFieldPath(c.Field); f != "" {
			p += " at " + f
		}
		found = append(found, p)
	}
	return joinCauses(found)
}

// joinCauses is the first maxCauses different causes, and how many more there are.
func joinCauses(found []string) string {
	var parts []string
	seen := map[string]bool{}
	more := 0
	for _, p := range found {
		switch {
		case seen[p]:
		case len(parts) < maxCauses:
			parts = append(parts, p)
		default:
			more++
		}
		seen[p] = true
	}
	if more > 0 {
		parts = append(parts, fmt.Sprintf("and %d more", more))
	}
	return clip(strings.Join(parts, "; "), maxCauseText)
}

// The sentences other replicas are told about a manifest the cluster couldn't take at all (Roadmap Phase 180, audit
// VNR-32). Kubernetes says it in text only, so the text is matched — and never passed on: only these, and a field path
// through safeFieldPath. A wording this doesn't know ends in causeSchema (backend/integration/gitops_cause_test.go
// notices that against a real API server).
const (
	causeUnknownField = "a field the schema doesn't know"
	causeWrongType    = "a value of the wrong type"
	causeSchema       = "the manifest doesn't match the schema"
	causeUnknownKind  = "the cluster doesn't serve this kind — is its CustomResourceDefinition installed?"
	causeDiscovery    = "the cluster's API discovery failed"

	// how the API server's answer to a server-side apply of an object that doesn't fit its schema starts
	schemaErrorStart = "failed to create typed patch object"
)

// schemaCause reads "<start> (<ns/name>; <kind>): .path: complaint", or "…): errors:" with a line for each. A path can
// quote values ([name="…"]) and an unknown field's name is the manifest's own word.
func schemaCause(message string) string {
	if !strings.HasPrefix(message, schemaErrorStart) {
		return ""
	}
	_, body, ok := strings.Cut(message, "): ")
	if !ok {
		return causeSchema
	}
	lines := []string{body}
	if list, ok := strings.CutPrefix(body, "errors:"); ok {
		lines = strings.Split(list, "\n")
	}
	var found []string
	for _, line := range lines {
		// anything else is the rest of a value that held a line break
		if line = strings.TrimSpace(line); strings.HasPrefix(line, ".") {
			found = append(found, schemaLine(line))
		}
	}
	if len(found) == 0 {
		return causeSchema
	}
	return joinCauses(found)
}

// schemaLine is one ".path: complaint" in fixed words.
func schemaLine(line string) string {
	path, complaint, ok := cutPath(line)
	switch {
	case !ok:
	case strings.HasPrefix(complaint, "expected "):
		if f := safeFieldPath(path); f != "" {
			return causeWrongType + " at " + f
		}
		return causeWrongType
	case complaint == "field not declared in schema":
		// the last name is the unknown one: the path goes up to its parent
		if f := safeFieldPath(path[:max(strings.LastIndexByte(path, '.'), 0)]); f != "" {
			if !strings.HasSuffix(f, "…") && !strings.HasSuffix(f, "[…]") {
				f += "…"
			}
			return causeUnknownField + " at " + f
		}
		return causeUnknownField
	}
	return causeSchema
}

// cutPath cuts at the first ": " that is not inside a list item's "[…]".
func cutPath(line string) (path, complaint string, ok bool) {
	for i := 0; i < len(line); i++ {
		switch {
		case line[i] == '[':
			end := bracketEnd(line[i:])
			if end < 0 {
				return "", "", false
			}
			i += end
		case strings.HasPrefix(line[i:], ": "):
			return line[:i], line[i+2:], true
		}
	}
	return "", "", false
}

// CheckCause and ApplyCause are the cause in fixed words that other replicas would be told about what Check found or
// Apply returned. Exported for the test against a real API server.
func CheckCause(st ObjectStatus) string { return st.cause }

func ApplyCause(err error) string {
	var refused *applyError
	if errors.As(err, &refused) {
		return refused.cause
	}
	return ""
}

// inParentheses is the kind of an API error and its safe causes, as the end of a sentence.
func inParentheses(reason metav1.StatusReason, causes string) string {
	switch {
	case reason != "" && causes != "":
		return " (" + string(reason) + ": " + causes + ")"
	case reason != "" || causes != "":
		return " (" + string(reason) + causes + ")"
	}
	return ""
}

// gitErrorText is what other replicas are told about a failed fetch: our own fixed sentences, never a server's text.
func gitErrorText(err error) string {
	if errors.Is(err, errNeedsToken) {
		return "access denied: " + errNeedsToken.Error()
	}
	for _, known := range []error{ErrCloneTooLarge, errRepoNotFound, errNoSuchRef} {
		if errors.Is(err, known) {
			return known.Error()
		}
	}
	// go-git's wrapper around a request's error doesn't unwrap
	var wrapped *plumbing.UnexpectedError
	if errors.As(err, &wrapped) {
		err = wrapped.Err
	}
	var (
		dns    *net.DNSError
		cert   *tls.CertificateVerificationError
		record tls.RecordHeaderError
		ca     x509.UnknownAuthorityError
		op     *net.OpError
		timed  net.Error
	)
	switch {
	case errors.As(err, &dns):
		return "the repository's host name couldn't be resolved (DNS)"
	case errors.As(err, &cert), errors.As(err, &record), errors.As(err, &ca),
		errors.As(err, &op) && op.Op == "remote error": // a TLS alert from the server
		return "TLS with the repository's server failed (certificate or handshake)"
	case errors.Is(err, context.DeadlineExceeded), errors.As(err, &timed) && timed.Timeout():
		return "the repository's server didn't answer in time (timeout)"
	case errors.As(err, &op):
		return "couldn't connect to the repository's server"
	}
	return "the repository couldn't be read"
}

// manifestError is why a repository's files couldn't be read as manifests: the full error, which may quote them, and
// what of it may be shared — the file, the line a document or the mistake is at, and one of the sentences below.
type manifestError struct {
	file string
	line int
	what string
	err  error
}

const (
	manifestSyntax       = "not valid YAML or JSON"
	manifestNoKind       = "a document without apiVersion/kind"
	manifestNoName       = "an object without metadata.name"
	manifestGenerateName = "generateName can't be synced"
	manifestTwice        = "an object is defined twice"
	manifestTooMany      = "too many objects"
	manifestBadList      = "a List with malformed items"
)

func (e *manifestError) Error() string { return e.err.Error() }
func (e *manifestError) Unwrap() error { return e.err }

func sharedManifestText(err error) string {
	var m *manifestError
	if !errors.As(err, &m) {
		return "the files couldn't be read as Kubernetes manifests"
	}
	file := strings.Map(func(r rune) rune {
		if unicode.IsPrint(r) {
			return r
		}
		return '?'
	}, m.file)
	return fmt.Sprintf("%s, line %d: %s", clip(file, maxSharedFile), m.line, m.what)
}
