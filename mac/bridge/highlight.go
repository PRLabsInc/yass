//go:build darwin

package main

import (
	"encoding/json"
	"net/http"
	"strings"

	"github.com/alecthomas/chroma/v2"
	"github.com/alecthomas/chroma/v2/lexers"
)

const (
	highlightMaxLines = 20000
	highlightMaxBytes = 2 * 1024 * 1024
)

type highlightRequest struct {
	Path  string   `json:"path"`
	Lines []string `json:"lines"`
}

type highlightSpan struct {
	Kind string `json:"k,omitempty"`
	Text string `json:"t"`
}

type highlightResponse struct {
	Language string            `json:"language"`
	Lines    [][]highlightSpan `json:"lines"`
}

func highlightKind(t chroma.TokenType) string {
	switch {
	case t.InCategory(chroma.Comment):
		return "c"
	case t.InSubCategory(chroma.LiteralString):
		return "s"
	case t.InSubCategory(chroma.LiteralNumber):
		return "n"
	case t.InCategory(chroma.Keyword):
		return "k"
	case t == chroma.NameFunction, t == chroma.NameFunctionMagic, t == chroma.NameClass, t == chroma.NameBuiltin, t == chroma.NameTag, t == chroma.NameDecorator, t == chroma.NameAttribute:
		return "f"
	}
	return ""
}

func highlightLines(path string, lines []string) highlightResponse {
	out := highlightResponse{Lines: make([][]highlightSpan, len(lines))}
	plain := func() highlightResponse {
		for i, l := range lines {
			out.Lines[i] = []highlightSpan{{Text: l}}
		}
		return out
	}
	lexer := lexers.Match(path)
	if lexer == nil {
		return plain()
	}
	lexer = chroma.Coalesce(lexer)
	out.Language = lexer.Config().Name
	it, err := lexer.Tokenise(nil, strings.Join(lines, "\n"))
	if err != nil {
		return plain()
	}
	row := 0
	add := func(kind, text string) {
		if text == "" || row >= len(lines) {
			return
		}
		spans := out.Lines[row]
		if n := len(spans); n > 0 && spans[n-1].Kind == kind {
			spans[n-1].Text += text
		} else {
			spans = append(spans, highlightSpan{Kind: kind, Text: text})
		}
		out.Lines[row] = spans
	}
	for tok := it(); tok != chroma.EOF; tok = it() {
		kind := highlightKind(tok.Type)
		parts := strings.Split(tok.Value, "\n")
		for i, part := range parts {
			if i > 0 {
				row++
			}
			add(kind, part)
		}
	}
	for i := range out.Lines {
		if out.Lines[i] == nil {
			out.Lines[i] = []highlightSpan{{Text: lines[i]}}
		}
	}
	return out
}

func (b *bridge) handleHighlight(w http.ResponseWriter, r *http.Request) {
	var req highlightRequest
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 2*highlightMaxBytes)).Decode(&req); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "the request is not valid"})
		return
	}
	size := 0
	for _, l := range req.Lines {
		size += len(l) + 1
	}
	if len(req.Lines) > highlightMaxLines || size > highlightMaxBytes {
		req.Path = ""
	}
	writeJSON(w, http.StatusOK, highlightLines(req.Path, req.Lines))
}
