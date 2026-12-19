package main

import (
	"testing"
)

func TestFindJSRegexMatchLookahead(t *testing.T) {
	pattern := `/sentinel/[^/]+/sdk\.js(?=[?#]|$)`
	cases := []struct {
		src  string
		want string
		ok   bool
	}{
		{"https://chatgpt.com/sentinel/20260810913b/sdk.js", "/sentinel/20260810913b/sdk.js", true},
		{"https://chatgpt.com/sentinel/20260810913b/sdk.js?x=1", "/sentinel/20260810913b/sdk.js", true},
		{"https://chatgpt.com/sentinel/20260810913b/sdk.jsx", "", false},
		{"https://chatgpt.com/cdn/assets/manifest.js", "", false},
	}
	for _, tc := range cases {
		got, ok, err := findJSRegexMatch(pattern, tc.src)
		if err != nil {
			t.Fatalf("findJSRegexMatch(%q): %v", tc.src, err)
		}
		if got != tc.want || ok != tc.ok {
			t.Fatalf("match(%q) = (%q,%v), want (%q,%v)", tc.src, got, ok, tc.want, tc.ok)
		}
	}
}

func TestPyJSONStringifyNullish(t *testing.T) {
	if got, err := pyJSONStringify(jsNone()); err != nil || got != "null" {
		t.Fatalf("None stringify = %q err=%v", got, err)
	}
	if got, err := pyJSONStringify(jsUndefined()); err != nil || got != `"undefined"` {
		t.Fatalf("undefined stringify = %q err=%v", got, err)
	}
	if got, err := pyJSONStringify(jsNull()); err != nil || got != `"null"` {
		t.Fatalf("null sentinel stringify = %q err=%v", got, err)
	}
	obj := newJSObject()
	obj.set(float64(1), jsNone())
	obj.set(float64(2), jsUndefined())
	obj.set(float64(3), jsNull())
	got, err := pyJSONStringify(jsObjectValue(obj))
	if err != nil {
		t.Fatal(err)
	}
	want := `{"1": null, "2": "undefined", "3": "null"}`
	if got != want {
		t.Fatalf("object stringify = %q, want %q", got, want)
	}
}

func TestParseJSJSONNull(t *testing.T) {
	v, err := parseJSJSON([]byte("null"))
	if err != nil {
		t.Fatal(err)
	}
	if v.kind != kindNullValue {
		t.Fatalf("JSON null kind = %v, want kindNullValue", v.kind)
	}
}
