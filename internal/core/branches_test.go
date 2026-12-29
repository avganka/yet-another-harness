package core

import (
	"encoding/json"
	"testing"
)

func TestBranchGraph(t *testing.T) {
	for _, tc := range []struct {
		raw   string
		valid bool
	}{
		{`{"master":{},"release":{"branch":"release/v*","from":"master","merge_to":["master"]},"feature":{"branch":"f/{ticket}-{slug}","into":"release"}}`, true},
		{`{"a":{"from":"b"},"b":{"from":"a"}}`, false},
		{`{"a":{"merge_to":["b"]},"b":{"merge_to":["a"]}}`, false},
		{`{"a":{"push":"none"}}`, false},
		{`{"a":{"branch":"{slug}","into":"missing"}}`, false},
		{`{"a":{},"b":{"into":"a"}}`, false},
		{`{"a":{},"b":{"into":"a","branch":"{slug}","branch_pattern":"["}}`, false},
		{`{"a":{},"b":{"into":"a","branch":"{slug}","backport":["missing"]}}`, false},
		{`{"a":{},"b":{"into":"a","branch":"{slug}","default":true},"c":{"into":"a","branch":"c/{slug}","default":true}}`, false},
	} {
		var g GitConfig
		if err := json.Unmarshal([]byte(tc.raw), &g.Branches); err != nil {
			t.Fatal(err)
		}
		if (g.Validate() == nil) != tc.valid {
			t.Fatal(tc.raw, g.Validate())
		}
		if tc.valid {
			if !g.Protected("release/v3") || g.Protected("f/x") || g.ForTask(g.DefaultType()).RenderBranchName("x", "") != "f/x" {
				t.Fatal(g)
			}
			g.BranchTemplate = "x/{slug}"
			if g.Validate() == nil {
				t.Fatal("duplicate template")
			}
		}
	}
}
