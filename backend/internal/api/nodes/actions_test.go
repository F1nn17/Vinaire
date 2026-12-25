package nodes

import (
	"strings"
	"testing"
)

type taintRow = struct {
	Key    string `json:"key"`
	Value  string `json:"value"`
	Effect string `json:"effect"`
}

func TestLabelChangeValidation(t *testing.T) {
	ok := []labelsBody{
		{Set: map[string]string{"node-role.kubernetes.io/worker": ""}},
		{Set: map[string]string{"disk": "ssd"}, Remove: []string{"old"}},
	}
	for _, b := range ok {
		if err := validateLabelChange(b); err != nil {
			t.Errorf("%+v refused: %v", b, err)
		}
	}
	bad := []labelsBody{
		{},
		{Set: map[string]string{"kubernetes.io/hostname": "x"}},
		{Remove: []string{"kubernetes.io/hostname"}},
		{Set: map[string]string{"bad key": "v"}},
		{Set: map[string]string{"k": "not valid!"}},
		{Set: map[string]string{"a": "1"}, Remove: []string{"a"}},
	}
	for _, b := range bad {
		if err := validateLabelChange(b); err == nil {
			t.Errorf("%+v was accepted", b)
		}
	}
}

func TestTaintValidation(t *testing.T) {
	good := taintBody{Taints: []taintRow{{"dedicated", "gpu", "NoSchedule"}, {"dedicated", "gpu", "NoExecute"}}}
	if ts, err := validateTaints(good); err != nil || len(ts) != 2 {
		t.Errorf("good taints: %v %v", ts, err)
	}
	for _, c := range []taintRow{{"", "", "NoSchedule"}, {"k", "", "Sometimes"}, {"k", "bad value!", "NoSchedule"}} {
		if _, err := validateTaints(taintBody{Taints: []taintRow{c}}); err == nil {
			t.Errorf("%+v accepted", c)
		}
	}
	dup := taintBody{Taints: []taintRow{{"k", "v", "NoSchedule"}, {"k", "w", "NoSchedule"}}}
	if _, err := validateTaints(dup); err == nil {
		t.Error("a duplicate key+effect was accepted")
	}
}

func FuzzNodeLabelAndTaintValidation(f *testing.F) {
	f.Add("disktype", "ssd", "NoSchedule")
	f.Add("kubernetes.io/hostname", "x", "NoExecute")
	f.Add("a b", "c\nd", "Evict")
	f.Add("", "", "")
	f.Add(strings.Repeat("k", 300), strings.Repeat("v", 100), "PreferNoSchedule")
	f.Fuzz(func(t *testing.T, key, value, effect string) {
		if err := validateLabelChange(labelsBody{Set: map[string]string{key: value}}); err == nil {
			if protectedNodeLabels[key] {
				t.Fatalf("a protected label %q may be set", key)
			}
			if strings.ContainsAny(key+value, " \n\r\t\"'\\") {
				t.Fatalf("accepted label %q=%q", key, value)
			}
		}
		var tb taintBody
		tb.Taints = append(tb.Taints, struct {
			Key    string `json:"key"`
			Value  string `json:"value"`
			Effect string `json:"effect"`
		}{key, value, effect})
		if ts, err := validateTaints(tb); err == nil {
			e := string(ts[0].Effect)
			if e != "NoSchedule" && e != "PreferNoSchedule" && e != "NoExecute" {
				t.Fatalf("accepted taint effect %q", e)
			}
			if strings.ContainsAny(ts[0].Key+ts[0].Value, " \n\r\t\"'\\") {
				t.Fatalf("accepted taint %q=%q", ts[0].Key, ts[0].Value)
			}
		}
	})
}
