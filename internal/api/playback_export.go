package api

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/url"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/PRLabsInc/yass/internal/protocol"
	"github.com/PRLabsInc/yass/internal/secretscan"
	"github.com/PRLabsInc/yass/internal/version"
)

const (
	playbackMinSecretBytes   = 6
	playbackMinTokenBytes    = 16
	playbackMinSweepBytes    = 8
	playbackScanTime         = 20 * time.Second
	playbackNotScanned       = "[left out: could not be checked for secrets in time]"
	playbackRedactedToken    = "[redacted: sandbox token]"
	playbackLeftOutOnRequest = "command output, diffs and file contents were left out on request"
	playbackLeftOutStopped   = "diffs and file contents are missing: they are read from the sandbox, and it was not running"
	playbackLeftOutNoStates  = "diffs and file contents are missing: this run has no file states"
)

var playbackTokenRe = regexp.MustCompile(`yass_sbx_[0-9a-f]{32}`)

type playbackCapture struct {
	header http.Header
	status int
	body   bytes.Buffer
}

func (c *playbackCapture) Header() http.Header { return c.header }

func (c *playbackCapture) WriteHeader(status int) {
	if c.status == 0 {
		c.status = status
	}
}

func (c *playbackCapture) Write(p []byte) (int, error) {
	if c.status == 0 {
		c.status = http.StatusOK
	}
	return c.body.Write(p)
}

func (s *Server) playbackSub(r *http.Request, h http.HandlerFunc, query url.Values, out any) (int, protocol.ErrorResponse) {
	req := r.Clone(r.Context())
	req.URL = &url.URL{Path: r.URL.Path, RawQuery: query.Encode()}
	req.SetPathValue("id", r.PathValue("id"))
	rec := &playbackCapture{header: http.Header{}}
	h(rec, req)
	if rec.status != http.StatusOK {
		var bad protocol.ErrorResponse
		_ = json.Unmarshal(rec.body.Bytes(), &bad)
		if bad.Error == "" {
			bad.Error = fmt.Sprintf("playback request failed with status %d", rec.status)
		}
		return rec.status, bad
	}
	if err := json.Unmarshal(rec.body.Bytes(), out); err != nil {
		return http.StatusInternalServerError, protocol.ErrorResponse{Error: err.Error()}
	}
	return http.StatusOK, protocol.ErrorResponse{}
}

type playbackRedactor struct {
	ctx     context.Context
	left    time.Duration
	pairs   []string
	found   map[string]string
	count   int
	skipped int
}

func (p *playbackRedactor) stored(text string) string {
	if text == "" {
		return text
	}
	for i := 0; i+1 < len(p.pairs); i += 2 {
		if n := strings.Count(text, p.pairs[i]); n > 0 {
			p.count += n
			text = strings.ReplaceAll(text, p.pairs[i], p.pairs[i+1])
		}
	}
	if found := playbackTokenRe.FindAllStringIndex(text, -1); len(found) > 0 {
		p.count += len(found)
		text = playbackTokenRe.ReplaceAllLiteralString(text, playbackRedactedToken)
	}
	return text
}

func (p *playbackRedactor) scan(text, path string) ([]secretscan.Finding, bool) {
	if strings.TrimSpace(text) == "" {
		return nil, true
	}
	if p.left <= 0 {
		p.skipped++
		return nil, false
	}
	ctx, cancel := context.WithTimeout(p.ctx, p.left)
	defer cancel()
	start := time.Now()
	findings, ok := secretscan.Scan(ctx, text, path)
	p.left -= time.Since(start)
	if !ok {
		p.skipped++
		return nil, false
	}
	for _, f := range findings {
		for _, value := range f.Values {
			if _, seen := p.found[value]; !seen {
				p.found[value] = "[redacted: " + f.Rule + "]"
			}
		}
	}
	return findings, true
}

func (p *playbackRedactor) apply(text, path string) (string, bool) {
	text = p.stored(text)
	findings, ok := p.scan(text, path)
	if !ok {
		return "", false
	}
	for _, f := range findings {
		mark := "[redacted: " + f.Rule + "]"
		for _, value := range f.Values {
			if n := strings.Count(text, value); n > 0 {
				p.count += n
				text = strings.ReplaceAll(text, value, mark)
			}
		}
	}
	return text, true
}

func (p *playbackRedactor) sweep(fields ...*string) {
	values := make([]string, 0, len(p.found))
	for value := range p.found {
		if len(value) >= playbackMinSweepBytes {
			values = append(values, value)
		}
	}
	sort.Slice(values, func(i, j int) bool {
		if len(values[i]) != len(values[j]) {
			return len(values[i]) > len(values[j])
		}
		return values[i] < values[j]
	})
	for _, field := range fields {
		for _, value := range values {
			if n := strings.Count(*field, value); n > 0 {
				p.count += n
				*field = strings.ReplaceAll(*field, value, p.found[value])
			}
		}
	}
}

func playbackDiffFiles(diff string) []string {
	const head = "\ndiff --git "
	var parts []string
	for {
		i := strings.Index(diff, head)
		if i < 0 {
			return append(parts, diff)
		}
		parts = append(parts, diff[:i+1])
		diff = diff[i+1:]
	}
}

func playbackDiffPath(part string) string {
	for _, line := range strings.SplitN(part, "\n", 8) {
		if after, ok := strings.CutPrefix(line, "+++ b/"); ok {
			return strings.TrimSpace(after)
		}
	}
	for _, line := range strings.SplitN(part, "\n", 8) {
		if after, ok := strings.CutPrefix(line, "--- a/"); ok {
			return strings.TrimSpace(after)
		}
	}
	return ""
}

func (p *playbackRedactor) diff(diff string) (string, bool) {
	var b strings.Builder
	for _, part := range playbackDiffFiles(diff) {
		clean, ok := p.apply(part, playbackDiffPath(part))
		if !ok {
			return "", false
		}
		b.WriteString(clean)
	}
	return b.String(), true
}

func (p *playbackRedactor) lines(path string, lines []protocol.PlaybackBlameLine) bool {
	texts := make([]string, len(lines))
	starts := make([]int, len(lines))
	offset := 0
	for i := range lines {
		lines[i].Text = p.stored(lines[i].Text)
		texts[i] = lines[i].Text
		starts[i] = offset
		offset += len(texts[i]) + 1
	}
	joined := strings.Join(texts, "\n")
	findings, ok := p.scan(joined, path)
	if !ok {
		return false
	}
	type span struct {
		from, to int
		mark     string
	}
	var spans []span
	for _, f := range findings {
		mark := "[redacted: " + f.Rule + "]"
		value := f.Values[0]
		if !strings.Contains(value, "\n") {
			continue
		}
		for at := 0; ; {
			i := strings.Index(joined[at:], value)
			if i < 0 {
				break
			}
			spans = append(spans, span{at + i, at + i + len(value), mark})
			at += i + len(value)
		}
	}
	sort.Slice(spans, func(i, j int) bool { return spans[i].from > spans[j].from })
	for _, sp := range spans {
		for i := len(lines) - 1; i >= 0; i-- {
			end := starts[i] + len(texts[i])
			if sp.to <= starts[i] || sp.from >= end {
				continue
			}
			from := max(sp.from, starts[i]) - starts[i]
			to := min(sp.to, end) - starts[i]
			if to > len(lines[i].Text) || from > to {
				lines[i].Text = sp.mark
			} else {
				lines[i].Text = lines[i].Text[:from] + sp.mark + lines[i].Text[to:]
			}
			p.count++
		}
	}
	for _, f := range findings {
		mark := "[redacted: " + f.Rule + "]"
		for _, value := range f.Values {
			if strings.Contains(value, "\n") {
				continue
			}
			for i := range lines {
				if n := strings.Count(lines[i].Text, value); n > 0 {
					p.count += n
					lines[i].Text = strings.ReplaceAll(lines[i].Text, value, mark)
				}
			}
		}
	}
	return true
}

func (s *Server) playbackRedactor(r *http.Request) (*playbackRedactor, error) {
	secrets, err := s.store.ListDecryptedSecrets(r.Context(), s.masterKey)
	if err != nil {
		return nil, err
	}
	accounts, err := s.store.ListDecryptedAccounts(r.Context(), s.masterKey)
	if err != nil {
		return nil, err
	}
	type known struct{ value, mark string }
	var all []known
	for _, sec := range secrets {
		all = append(all, known{sec.Value, "[redacted: " + sec.Name + "]"})
	}
	for _, acc := range accounts {
		mark := "[redacted: " + acc.Provider + " key]"
		var fields map[string]any
		if json.Unmarshal([]byte(acc.Secret), &fields) == nil {
			playbackSecretStrings(fields, func(v string) { all = append(all, known{v, mark}) })
			continue
		}
		all = append(all, known{acc.Secret, mark})
	}
	sort.SliceStable(all, func(i, j int) bool { return len(all[i].value) > len(all[j].value) })
	red := &playbackRedactor{found: map[string]string{}}
	for _, k := range all {
		if len(k.value) >= playbackMinSecretBytes {
			red.pairs = append(red.pairs, k.value, k.mark)
		}
	}
	return red, nil
}

func playbackSecretStrings(v any, add func(string)) {
	switch t := v.(type) {
	case string:
		if len(t) >= playbackMinTokenBytes {
			add(t)
		}
	case map[string]any:
		for _, child := range t {
			playbackSecretStrings(child, add)
		}
	case []any:
		for _, child := range t {
			playbackSecretStrings(child, add)
		}
	}
}

func (s *Server) handlePlaybackExport(w http.ResponseWriter, r *http.Request) {
	withContent, err := playbackBoolParam(r, "content")
	if err != nil {
		writeJSON(w, http.StatusBadRequest, protocol.ErrorResponse{Error: err.Error(), Code: "invalid_argument"})
		return
	}
	out := protocol.PlaybackExport{
		Format:      protocol.PlaybackExportFormat,
		Version:     protocol.PlaybackExportVersion,
		YassVersion: version.Version,
		ExportedAt:  time.Now().UTC().Truncate(time.Second),
		Notice:      protocol.PlaybackExportNotice,
		Diffs:       []protocol.PlaybackDiffResponse{},
		Blames:      []protocol.PlaybackBlameResponse{},
		LeftOut:     []string{},
	}

	query := url.Values{}
	if !withContent {
		query.Set("output", "false")
	}
	if status, bad := s.playbackSub(r, s.handlePlayback, query, &out.Playback); status != http.StatusOK {
		writeJSON(w, status, bad)
		return
	}
	for out.Playback.NextFrom > 0 {
		var more protocol.PlaybackResponse
		next := url.Values{"from": {strconv.Itoa(out.Playback.NextFrom)}}
		if !withContent {
			next.Set("output", "false")
		}
		if status, bad := s.playbackSub(r, s.handlePlayback, next, &more); status != http.StatusOK {
			writeJSON(w, status, bad)
			return
		}
		out.Playback.Steps = append(out.Playback.Steps, more.Steps...)
		out.Playback.NextFrom = more.NextFrom
	}
	if out.Playback.Steps == nil {
		out.Playback.Steps = []protocol.PlaybackStep{}
	}

	if err := secretscan.Ready(); err != nil {
		writeJSON(w, http.StatusInternalServerError, protocol.ErrorResponse{Error: "the secret scanner could not start, so nothing was exported: " + err.Error()})
		return
	}
	red, err := s.playbackRedactor(r)
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, protocol.ErrorResponse{Error: "could not read stored secrets to redact them, so nothing was exported: " + err.Error()})
		return
	}
	red.ctx = r.Context()
	red.left = s.playback.scanTime()
	for i := range out.Playback.NotRun {
		p := &out.Playback.NotRun[i]
		var ok bool
		if p.Command, ok = red.apply(p.Command, ""); !ok {
			p.Command = playbackNotScanned
		}
		p.Reason = red.stored(p.Reason)
	}
	for i := range out.Playback.Steps {
		step := &out.Playback.Steps[i]
		var ok bool
		if step.Command, ok = red.apply(step.Command, ""); !ok {
			step.Command = playbackNotScanned
		}
		step.Error = red.stored(step.Error)
		if step.Stdout, ok = red.apply(step.Stdout, ""); !ok {
			step.Truncated = true
		}
		if step.Stderr, ok = red.apply(step.Stderr, ""); !ok {
			step.Truncated = true
		}
	}

	if withContent {
		budget := protocol.PlaybackExportMaxBytes
		cutFrom := 0
		for i := range out.Playback.Steps {
			step := &out.Playback.Steps[i]
			size := len(step.Stdout) + len(step.Stderr)
			if cutFrom == 0 && size > budget {
				cutFrom = step.Seq
			}
			if cutFrom > 0 {
				if size > 0 {
					step.Stdout, step.Stderr, step.Truncated = "", "", true
				}
				continue
			}
			budget -= size
		}
		if cutFrom > 0 {
			out.LeftOut = append(out.LeftOut, fmt.Sprintf("output of step %d and later was left out: an export holds at most %d MB", cutFrom, protocol.PlaybackExportMaxBytes/(1024*1024)))
			budget = 0
		}
		s.playbackExportContent(r, &out, red, budget)
	} else {
		out.LeftOut = append(out.LeftOut, playbackLeftOutOnRequest)
	}

	var fields []*string
	for i := range out.Playback.Steps {
		step := &out.Playback.Steps[i]
		fields = append(fields, &step.Command, &step.Stdout, &step.Stderr, &step.Error)
	}
	for i := range out.Playback.NotRun {
		fields = append(fields, &out.Playback.NotRun[i].Command, &out.Playback.NotRun[i].Reason)
	}
	for i := range out.Diffs {
		fields = append(fields, &out.Diffs[i].Diff)
	}
	for i := range out.Blames {
		for j := range out.Blames[i].Lines {
			fields = append(fields, &out.Blames[i].Lines[j].Text)
		}
	}
	for i := range out.LeftOut {
		fields = append(fields, &out.LeftOut[i])
	}
	red.sweep(fields...)
	if red.skipped > 0 {
		out.LeftOut = append(out.LeftOut, fmt.Sprintf("%d pieces of the record were left out because they could not be checked for secrets in time", red.skipped))
	}
	out.Redacted = red.count
	writeJSON(w, http.StatusOK, out)
}

func (s *Server) playbackExportContent(r *http.Request, out *protocol.PlaybackExport, red *playbackRedactor, budget int) {
	if !out.Playback.FileStates {
		out.LeftOut = append(out.LeftOut, playbackLeftOutNoStates)
		return
	}
	cut := false
	for _, step := range out.Playback.Steps {
		for _, cp := range step.Checkpoints {
			if budget <= 0 {
				cut = true
				continue
			}
			var diff protocol.PlaybackDiffResponse
			status, bad := s.playbackSub(r, s.handlePlaybackDiff, url.Values{"checkpoint": {cp.ID}}, &diff)
			if status == http.StatusConflict && bad.Code == "not_running" {
				out.LeftOut = append(out.LeftOut, playbackLeftOutStopped)
				return
			}
			if status != http.StatusOK {
				out.LeftOut = append(out.LeftOut, fmt.Sprintf("diff of file state %s (step %d) could not be read: %s", playbackShortID(cp.ID), cp.Step, red.stored(bad.Error)))
				continue
			}
			var ok bool
			if diff.Diff, ok = red.diff(diff.Diff); !ok {
				diff.Truncated = true
			}
			if len(diff.Diff) > budget {
				diff.Diff = strings.ToValidUTF8(diff.Diff[:budget], "")
				diff.Truncated = true
				cut = true
			}
			budget -= len(diff.Diff)
			out.Diffs = append(out.Diffs, diff)
		}
	}
	files, binary := 0, 0
	for _, f := range out.Playback.Files {
		if f.Status == protocol.PlaybackFileDeleted {
			continue
		}
		if budget <= 0 || files >= protocol.PlaybackExportMaxFiles {
			cut = true
			break
		}
		var blame protocol.PlaybackBlameResponse
		status, _ := s.playbackSub(r, s.handlePlaybackBlame, url.Values{"path": {f.Path}}, &blame)
		if status != http.StatusOK {
			continue
		}
		if playbackLooksBinary(blame.Lines) {
			binary++
			continue
		}
		if !red.lines(f.Path, blame.Lines) {
			continue
		}
		size := 0
		for i := range blame.Lines {
			size += len(blame.Lines[i].Text) + 1
			if size > budget {
				blame.Lines = blame.Lines[:i]
				blame.Truncated = true
				cut = true
				break
			}
		}
		budget -= size
		files++
		out.Blames = append(out.Blames, blame)
	}
	if binary == 1 {
		out.LeftOut = append(out.LeftOut, "contents of 1 file that is not text were left out")
	} else if binary > 1 {
		out.LeftOut = append(out.LeftOut, fmt.Sprintf("contents of %d files that are not text were left out", binary))
	}
	if cut {
		out.LeftOut = append(out.LeftOut, fmt.Sprintf("some diffs or file contents were left out: an export holds at most %d MB and %d files", protocol.PlaybackExportMaxBytes/(1024*1024), protocol.PlaybackExportMaxFiles))
	}
}

func playbackLooksBinary(lines []protocol.PlaybackBlameLine) bool {
	for _, line := range lines {
		if strings.ContainsRune(line.Text, 0) || !utf8.ValidString(line.Text) {
			return true
		}
	}
	return false
}

func playbackShortID(id string) string {
	if len(id) > 10 {
		return id[:10]
	}
	return id
}

func (p *playbackRecorder) scanTime() time.Duration {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.scanBudget != 0 {
		return p.scanBudget
	}
	return playbackScanTime
}
