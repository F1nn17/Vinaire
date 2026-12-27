package gitops

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"regexp"
	"sort"
	"strconv"
	"strings"

	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	utilyaml "k8s.io/apimachinery/pkg/util/yaml"
)

const maxObjects = 500

// ParseManifests reads every YAML/JSON document of the snapshot's files into
// objects, in a stable order: file name order, then document order. A document
// that isn't a Kubernetes object, or one that appears twice, is an error — a
// repository that says two things about one object has no single desired state.
// `kind: List` is expanded. Empty documents (a trailing "---") are ignored.
func ParseManifests(files map[string][]byte) ([]*unstructured.Unstructured, error) {
	names := make([]string, 0, len(files))
	for n := range files {
		names = append(names, n)
	}
	sort.Strings(names)

	var out []*unstructured.Unstructured
	seen := map[string]string{}
	add := func(file string, line int, u *unstructured.Unstructured) error {
		fail := func(what string, format string, args ...any) error {
			return &manifestError{file: file, line: line, what: what, err: fmt.Errorf(format, args...)}
		}
		if u.GetAPIVersion() == "" || u.GetKind() == "" {
			return fail(manifestNoKind, "%s: a document has no apiVersion/kind — is it a Kubernetes manifest?", file)
		}
		if u.GetName() == "" {
			if u.GetGenerateName() != "" {
				return fail(manifestGenerateName, "%s: %s uses generateName, which can't be synced (it has no stable name)", file, u.GetKind())
			}
			return fail(manifestNoName, "%s: a %s has no metadata.name", file, u.GetKind())
		}
		key := objectKey(u)
		if prev, dup := seen[key]; dup {
			return fail(manifestTwice, "%s defines %s that %s already defines", file, key, prev)
		}
		seen[key] = file
		if len(out) >= maxObjects {
			return fail(manifestTooMany, "more than %d objects", maxObjects)
		}
		out = append(out, u)
		return nil
	}

	for _, file := range names {
		for _, doc := range splitDocuments(files[file]) {
			dec := utilyaml.NewYAMLOrJSONDecoder(bytes.NewReader(doc.data), 4096)
			for {
				var raw map[string]any
				if err := dec.Decode(&raw); err != nil {
					if errors.Is(err, io.EOF) {
						break
					}
					return nil, &manifestError{file: file, line: doc.errorLine(err), what: manifestSyntax, err: fmt.Errorf("%s: %w", file, err)}
				}
				if len(raw) == 0 {
					continue
				}
				u := &unstructured.Unstructured{Object: raw}
				if strings.HasSuffix(u.GetKind(), "List") && raw["items"] != nil {
					badList := func(format string) error {
						return &manifestError{file: file, line: doc.start(), what: manifestBadList, err: fmt.Errorf(format, file)}
					}
					items, ok := raw["items"].([]any)
					if !ok {
						return nil, badList("%s: a List has malformed items")
					}
					for _, it := range items {
						m, ok := it.(map[string]any)
						if !ok {
							return nil, badList("%s: a List item isn't an object")
						}
						if err := add(file, doc.start(), &unstructured.Unstructured{Object: m}); err != nil {
							return nil, err
						}
					}
					continue
				}
				if err := add(file, doc.start(), u); err != nil {
					return nil, err
				}
			}
		}
	}
	sortForApply(out)
	return out, nil
}

// document is one "---"-separated part of a file, so that an error can say which line it is at.
type document struct {
	line int // of its first line in the file
	data []byte
}

// only a bare separator splits: anything else that starts with "---" is left to the decoder, which refuses it
var separator = regexp.MustCompile(`^---[ \t]*(#.*)?\r?\n?$`)

func splitDocuments(data []byte) []document {
	docs := []document{{line: 1}}
	for i, l := range bytes.SplitAfter(data, []byte("\n")) {
		if separator.Match(l) {
			docs = append(docs, document{line: i + 2})
			continue
		}
		docs[len(docs)-1].data = append(docs[len(docs)-1].data, l...)
	}
	return docs
}

// start is the line of the document's first content.
func (d document) start() int {
	for i, l := range bytes.Split(d.data, []byte("\n")) {
		if t := bytes.TrimSpace(l); len(t) > 0 && t[0] != '#' {
			return d.line + i
		}
	}
	return d.line
}

var yamlLine = regexp.MustCompile(`\bline (\d+):`)

// errorLine is the line of the file a decoding error points at; the document's first one if it names none.
func (d document) errorLine(err error) int {
	var offset int64 = -1
	var syntax *json.SyntaxError
	var wrapped utilyaml.JSONSyntaxError
	switch {
	case errors.As(err, &wrapped):
		offset = wrapped.Offset
	case errors.As(err, &syntax):
		offset = syntax.Offset
	}
	if offset >= 0 && offset <= int64(len(d.data)) {
		return d.line + bytes.Count(d.data[:offset], []byte("\n"))
	}
	if m := yamlLine.FindStringSubmatch(err.Error()); m != nil {
		if n, e := strconv.Atoi(m[1]); e == nil && n > 0 {
			// at the end of the input the decoder can name the line after the last one
			return d.line + min(n-1, bytes.Count(bytes.TrimSuffix(d.data, []byte("\n")), []byte("\n")))
		}
	}
	return d.start()
}

func objectKey(u *unstructured.Unstructured) string {
	return fmt.Sprintf("%s %s %s/%s", u.GetAPIVersion(), u.GetKind(), u.GetNamespace(), u.GetName())
}

// applyOrder puts what other objects live in or depend on first: namespaces,
// then CRDs (so custom resources can follow), then everything else, in file
// order. It is the whole of "sync waves" this feature has.
func applyOrder(u *unstructured.Unstructured) int {
	switch u.GetKind() {
	case "Namespace":
		return 0
	case "CustomResourceDefinition":
		return 1
	}
	return 2
}

func sortForApply(objs []*unstructured.Unstructured) {
	sort.SliceStable(objs, func(i, j int) bool { return applyOrder(objs[i]) < applyOrder(objs[j]) })
}

func refOf(u *unstructured.Unstructured) ObjectRef {
	return ObjectRef{APIVersion: u.GetAPIVersion(), Kind: u.GetKind(), Namespace: u.GetNamespace(), Name: u.GetName()}
}
