package playbackexport

import (
	_ "embed"
	"encoding/json"
	"errors"
	"fmt"
	"html/template"
	"io"
	"os"
	"path/filepath"
	"strings"
	"time"
	"unicode"

	"github.com/acarl005/stripansi"

	"github.com/PRLabsInc/yass/internal/protocol"
)

const (
	FormatHTML     = "html"
	FormatMarkdown = "markdown"
	FormatJSON     = "json"

	openOutputLines  = 40
	openDiffLines    = 80
	stateFilesShown  = 50
	timeLayout       = "2006-01-02 15:04:05 UTC"
	markdownOutLines = 60
	markdownDiffLine = 200
	markdownHeadKeep = 20
)

//go:embed page.html.tmpl
var pageSource string

var page = template.Must(template.New("page").Parse(pageSource))

func FormatForPath(path string) (string, error) {
	switch strings.ToLower(filepath.Ext(path)) {
	case ".html", ".htm":
		return FormatHTML, nil
	case ".md", ".markdown":
		return FormatMarkdown, nil
	case ".json":
		return FormatJSON, nil
	}
	return "", fmt.Errorf("export file must end in .html, .md or .json")
}

func Write(w io.Writer, format string, bundle *protocol.PlaybackExport) error {
	switch format {
	case FormatHTML:
		return HTML(w, bundle)
	case FormatMarkdown:
		return Markdown(w, bundle)
	case FormatJSON:
		enc := json.NewEncoder(w)
		enc.SetIndent("", "  ")
		return enc.Encode(bundle)
	}
	return fmt.Errorf("unknown export format %q", format)
}

func Clean(text string) string {
	text = stripansi.Strip(text)
	text = strings.ReplaceAll(text, "\r\n", "\n")
	text = strings.ReplaceAll(text, "\r", "\n")
	return strings.Map(func(r rune) rune {
		if r == '\n' || r == '\t' {
			return r
		}
		if unicode.IsControl(r) || r == '\u2028' || r == '\u2029' || r == '\u202e' || r == '\u202d' || r == '\u2066' || r == '\u2067' || r == '\u2068' || r == '\u2069' {
			return -1
		}
		return r
	}, text)
}

func oneLine(text string, limit int) string {
	text = strings.Join(strings.Fields(Clean(text)), " ")
	runes := []rune(text)
	if len(runes) > limit {
		return string(runes[:limit-1]) + "…"
	}
	return text
}

func plural(n int, one, many string) string {
	if n == 1 {
		return "1 " + one
	}
	return fmt.Sprintf("%d %s", n, many)
}

func lineCount(text string) int {
	return strings.Count(strings.TrimRight(text, "\n"), "\n") + 1
}

func duration(ms int64) string {
	d := time.Duration(ms) * time.Millisecond
	switch {
	case d < time.Second:
		return fmt.Sprintf("%dms", ms)
	case d < time.Minute:
		return fmt.Sprintf("%.1fs", d.Seconds())
	}
	return d.Round(time.Second).String()
}

func stepMark(step protocol.PlaybackStep) (mark, glyph, class string) {
	switch step.Status {
	case protocol.PlaybackStatusOK:
		return "ok", "✓", "ok"
	case protocol.PlaybackStatusFailed:
		return fmt.Sprintf("exit %d", step.ExitCode), "✗", "fail"
	case protocol.PlaybackStatusError:
		return "error", "✗", "fail"
	case protocol.PlaybackStatusCut:
		return "cut", "✂", "fail"
	case protocol.PlaybackStatusRunning:
		return "running", "…", "run"
	}
	return step.Status, "·", "run"
}

func kindLabel(kind string) string {
	switch kind {
	case protocol.PlaybackKindOutside:
		return "changed outside a recorded step, seen before this step"
	case protocol.PlaybackKindDuring:
		return "while this step was running"
	case protocol.PlaybackKindStep:
		return "after this step"
	}
	return kind
}

func fileMark(status string) string {
	switch status {
	case protocol.PlaybackFileAdded:
		return "A"
	case protocol.PlaybackFileDeleted:
		return "D"
	}
	return "M"
}

func shortID(id string) string {
	if len(id) > 10 {
		return id[:10]
	}
	return id
}

func blameOrigin(line protocol.PlaybackBlameLine) (string, int) {
	switch line.Kind {
	case protocol.PlaybackKindStep:
		return fmt.Sprintf("step %d", line.Step), line.Step
	case protocol.PlaybackKindDuring:
		return fmt.Sprintf("step %d~", line.Step), line.Step
	case protocol.PlaybackKindOutside:
		return fmt.Sprintf("outside <%d", line.Step), line.Step
	}
	return "start", 0
}

type diffLine struct {
	Class string
	Text  string
}

type fileRow struct {
	Mark    string
	Path    string
	Added   int
	Removed int
}

type stateView struct {
	Short     string
	Label     string
	Files     []fileRow
	More      int
	Diff      []diffLine
	DiffLines string
	Truncated bool
	Open      bool
}

type stepView struct {
	Seq         int
	Class       string
	Mark        string
	Glyph       string
	OneLine     string
	Duration    string
	Started     string
	Command     string
	Error       string
	Stdout      string
	Stderr      string
	StdoutLines string
	StderrLines string
	Truncated   bool
	Open        bool
	States      []stateView
}

type blameRow struct {
	N      int
	Origin string
	Step   int
	Text   string
}

type fileView struct {
	Anchor    string
	Path      string
	Lines     []blameRow
	Truncated bool
}

type pageView struct {
	Bundle       *protocol.PlaybackExport
	Title        string
	Name         string
	StepsText    string
	StatesText   string
	FilesText    string
	Failed       int
	FirstFailed  int
	When         string
	Exported     string
	NotRecorded  string
	RedactedText string
	Version      string
	Notice       string
	LeftOut      []string
	Steps        []stepView
	Files        []fileView
}

func diffLines(diff string) []diffLine {
	var out []diffLine
	for _, line := range strings.Split(strings.TrimRight(Clean(diff), "\n"), "\n") {
		class := "c"
		switch {
		case strings.HasPrefix(line, "+++"), strings.HasPrefix(line, "---"), strings.HasPrefix(line, "diff "), strings.HasPrefix(line, "index "), strings.HasPrefix(line, "new file"), strings.HasPrefix(line, "deleted file"), strings.HasPrefix(line, "similarity "), strings.HasPrefix(line, "rename "):
			class = "h"
		case strings.HasPrefix(line, "@@"):
			class = "k"
		case strings.HasPrefix(line, "+"):
			class = "a"
		case strings.HasPrefix(line, "-"):
			class = "d"
		}
		out = append(out, diffLine{Class: class, Text: line})
	}
	return out
}

func buildView(bundle *protocol.PlaybackExport) pageView {
	pb := bundle.Playback
	diffs := map[string]protocol.PlaybackDiffResponse{}
	for _, d := range bundle.Diffs {
		diffs[d.Checkpoint] = d
	}
	name := Clean(pb.Name)
	view := pageView{
		Bundle:      bundle,
		Title:       "Playback of " + name,
		Name:        name,
		StepsText:   plural(pb.Summary.Steps, "step", "steps"),
		StatesText:  plural(pb.Summary.Checkpoints, "file state", "file states"),
		FilesText:   plural(pb.Summary.FilesChanged, "file changed", "files changed"),
		Failed:      pb.Summary.FailedSteps,
		Exported:    bundle.ExportedAt.UTC().Format(timeLayout),
		NotRecorded: Clean(strings.Join(pb.Summary.NotRecorded, "; ")),
		Version:     oneLine(bundle.YassVersion, 40),
		Notice:      Clean(bundle.Notice),
	}
	if bundle.Redacted == 1 {
		view.RedactedText = "1 value that is or looks like a secret was replaced with a redaction mark."
	} else if bundle.Redacted > 1 {
		view.RedactedText = fmt.Sprintf("%d values that are or look like secrets were replaced with a redaction mark.", bundle.Redacted)
	}
	for _, note := range bundle.LeftOut {
		view.LeftOut = append(view.LeftOut, Clean(note))
	}
	if pb.Summary.FirstAt != nil && pb.Summary.LastAt != nil {
		view.When = "ran " + pb.Summary.FirstAt.UTC().Format(timeLayout) + " to " + pb.Summary.LastAt.UTC().Format(timeLayout)
	}
	for _, step := range pb.Steps {
		mark, glyph, class := stepMark(step)
		if class == "fail" && view.FirstFailed == 0 {
			view.FirstFailed = step.Seq
		}
		sv := stepView{
			Seq:       step.Seq,
			Class:     class,
			Mark:      mark,
			Glyph:     glyph,
			OneLine:   oneLine(step.Command, 120),
			Duration:  duration(step.DurationMS),
			Started:   step.StartedAt.UTC().Format(timeLayout),
			Command:   Clean(step.Command),
			Error:     Clean(step.Error),
			Stdout:    strings.TrimRight(Clean(step.Stdout), "\n"),
			Stderr:    strings.TrimRight(Clean(step.Stderr), "\n"),
			Truncated: step.Truncated,
		}
		if sv.Stdout != "" {
			sv.StdoutLines = plural(lineCount(sv.Stdout), "line", "lines")
		}
		if sv.Stderr != "" {
			sv.StderrLines = plural(lineCount(sv.Stderr), "line", "lines")
		}
		sv.Open = class == "fail" || lineCount(sv.Stdout)+lineCount(sv.Stderr) <= openOutputLines
		for _, cp := range step.Checkpoints {
			st := stateView{Short: shortID(cp.ID), Label: kindLabel(cp.Kind), More: cp.FilesOmitted}
			if len(cp.ConcurrentSteps) > 0 {
				st.Label += fmt.Sprintf(" (steps %v were running too)", cp.ConcurrentSteps)
			}
			for i, f := range cp.Files {
				if i == stateFilesShown {
					st.More += len(cp.Files) - stateFilesShown
					break
				}
				st.Files = append(st.Files, fileRow{Mark: fileMark(f.Status), Path: Clean(f.Path), Added: f.Added, Removed: f.Removed})
			}
			if d, ok := diffs[cp.ID]; ok && strings.TrimSpace(d.Diff) != "" {
				st.Diff = diffLines(d.Diff)
				st.DiffLines = plural(len(st.Diff), "line", "lines")
				st.Truncated = d.Truncated
				st.Open = len(st.Diff) <= openDiffLines
			}
			sv.States = append(sv.States, st)
		}
		view.Steps = append(view.Steps, sv)
	}
	for i, blame := range bundle.Blames {
		fv := fileView{Anchor: fmt.Sprintf("file-%d", i+1), Path: Clean(blame.Path), Truncated: blame.Truncated}
		for _, line := range blame.Lines {
			origin, step := blameOrigin(line)
			fv.Lines = append(fv.Lines, blameRow{N: line.Line, Origin: origin, Step: step, Text: Clean(line.Text)})
		}
		view.Files = append(view.Files, fv)
	}
	return view
}

func HTML(w io.Writer, bundle *protocol.PlaybackExport) error {
	return page.Execute(w, buildView(bundle))
}

func WriteFile(path string, bundle *protocol.PlaybackExport, overwrite bool) (int64, error) {
	format, err := FormatForPath(path)
	if err != nil {
		return 0, err
	}
	tmp, err := os.CreateTemp(filepath.Dir(path), ".yass-playback-*")
	if err != nil {
		return 0, err
	}
	defer os.Remove(tmp.Name())
	if err := Write(tmp, format, bundle); err != nil {
		tmp.Close()
		return 0, err
	}
	info, err := tmp.Stat()
	if err != nil {
		tmp.Close()
		return 0, err
	}
	if err := tmp.Close(); err != nil {
		return 0, err
	}
	if overwrite {
		err = os.Rename(tmp.Name(), path)
	} else if err = os.Link(tmp.Name(), path); errors.Is(err, os.ErrExist) {
		err = fmt.Errorf("%s already exists: pick a path that is not in use", path)
	}
	if err != nil {
		return 0, err
	}
	return info.Size(), nil
}

func Receipt(path string, size int64, bundle *protocol.PlaybackExport) string {
	pb := bundle.Playback
	var b strings.Builder
	fmt.Fprintf(&b, "Wrote %s (%s): %s, %d failed, %s.\n", path, byteSize(size), plural(pb.Summary.Steps, "step", "steps"), pb.Summary.FailedSteps, plural(len(bundle.Diffs), "diff", "diffs"))
	for _, note := range bundle.LeftOut {
		fmt.Fprintf(&b, "Left out: %s.\n", note)
	}
	if bundle.Redacted > 0 {
		fmt.Fprintf(&b, "Redacted %s: ones the server stores, and ones a scanner took for keys, tokens or passwords.\n", plural(bundle.Redacted, "value", "values"))
	}
	b.WriteString("Read it before you share it: it holds every recorded command, its output and the file changes, and a scanner misses things, such as a password inside a database URL.\n")
	return b.String()
}

func byteSize(n int64) string {
	switch {
	case n >= 1024*1024:
		return fmt.Sprintf("%.1f MB", float64(n)/(1024*1024))
	case n >= 1024:
		return fmt.Sprintf("%d KB", n/1024)
	}
	return fmt.Sprintf("%d bytes", n)
}
