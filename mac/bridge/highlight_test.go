//go:build darwin

package main

import (
	"strings"
	"testing"
)

func joinSpans(spans []highlightSpan) string {
	var b strings.Builder
	for _, s := range spans {
		b.WriteString(s.Text)
	}
	return b.String()
}

func kindOf(spans []highlightSpan, text string) (string, bool) {
	for _, s := range spans {
		if strings.Contains(s.Text, text) {
			return s.Kind, true
		}
	}
	return "", false
}

func TestHighlightKeepsEveryLineAndColorsTokens(t *testing.T) {
	lines := []string{
		"// total of the cart",
		"function total(items) {",
		"  let sum = 0;",
		"  /* a comment",
		"     over two lines */",
		"  return \"done\" + sum;",
		"}",
		"",
	}
	out := highlightLines("src/cart.js", lines)
	if out.Language != "JavaScript" {
		t.Fatalf("language = %q", out.Language)
	}
	if len(out.Lines) != len(lines) {
		t.Fatalf("lines = %d, want %d", len(out.Lines), len(lines))
	}
	for i, l := range lines {
		if got := joinSpans(out.Lines[i]); got != l {
			t.Fatalf("line %d = %q, want %q", i+1, got, l)
		}
	}
	checks := []struct {
		row        int
		text, kind string
	}{
		{0, "total of the cart", "c"},
		{1, "function", "k"},
		{2, "0", "n"},
		{3, "a comment", "c"},
		{4, "over two lines", "c"},
		{5, "return", "k"},
		{5, "\"done\"", "s"},
	}
	for _, c := range checks {
		kind, ok := kindOf(out.Lines[c.row], c.text)
		if !ok || kind != c.kind {
			t.Fatalf("line %d %q: kind = %q found = %v, want %q", c.row+1, c.text, kind, ok, c.kind)
		}
	}
}

func TestHighlightUnknownFileIsPlain(t *testing.T) {
	lines := []string{"alpha beta", "", "gamma"}
	out := highlightLines("notes.unknownext", lines)
	if out.Language != "" || len(out.Lines) != 3 {
		t.Fatalf("out = %+v", out)
	}
	for i, l := range lines {
		if len(out.Lines[i]) != 1 || out.Lines[i][0].Kind != "" || out.Lines[i][0].Text != l {
			t.Fatalf("line %d = %+v", i+1, out.Lines[i])
		}
	}
}

func TestHighlightOtherLanguages(t *testing.T) {
	for path, want := range map[string]string{"a.go": "Go", "a.py": "Python", "a.ts": "TypeScript", "a.rs": "Rust", "Dockerfile": "Docker", "a.yaml": "YAML"} {
		out := highlightLines(path, []string{"x"})
		if out.Language != want {
			t.Fatalf("%s: language = %q, want %q", path, out.Language, want)
		}
	}
}
