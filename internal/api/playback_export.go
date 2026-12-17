package api

import (
	"bytes"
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
	"github.com/PRLabsInc/yass/internal/version"
)

const (
	playbackMinSecretBytes   = 6
	playbackMinTokenBytes    = 16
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
	pairs []string
	count int
}

func (p *playbackRedactor) apply(text string) string {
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
	red := &playbackRedactor{}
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

	red, err := s.playbackRedactor(r)
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, protocol.ErrorResponse{Error: "could not read stored secrets to redact them, so nothing was exported: " + err.Error()})
		return
	}
	for i := range out.Playback.Steps {
		step := &out.Playback.Steps[i]
		step.Command = red.apply(step.Command)
		step.Stdout = red.apply(step.Stdout)
		step.Stderr = red.apply(step.Stderr)
		step.Error = red.apply(step.Error)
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
				out.LeftOut = append(out.LeftOut, fmt.Sprintf("diff of file state %s (step %d) could not be read: %s", playbackShortID(cp.ID), cp.Step, red.apply(bad.Error)))
				continue
			}
			diff.Diff = red.apply(diff.Diff)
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
		size := 0
		for i := range blame.Lines {
			blame.Lines[i].Text = red.apply(blame.Lines[i].Text)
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
