package playbackexport_test

import (
	"bytes"
	"encoding/json"
	"flag"
	"os"
	"path/filepath"
	"reflect"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/PRLabsInc/yass/internal/playbackexport"
	"github.com/PRLabsInc/yass/internal/protocol"
)

var update = flag.Bool("update", false, "rewrite the golden files in testdata")

func checkoutRun() *protocol.PlaybackExport {
	at := func(sec int) time.Time { return time.Date(2026, 12, 1, 9, 30, sec, 0, time.UTC) }
	first, last := at(0), at(41)
	cp1 := strings.Repeat("1a", 20)
	cp2 := strings.Repeat("2b", 20)
	cp3 := strings.Repeat("3c", 20)
	return &protocol.PlaybackExport{
		Format:      protocol.PlaybackExportFormat,
		Version:     protocol.PlaybackExportVersion,
		YassVersion: "0.1.13",
		ExportedAt:  at(55),
		Notice:      protocol.PlaybackExportNotice,
		Playback: protocol.PlaybackResponse{
			SandboxID:  "yx_0c4e21aa",
			Name:       "checkout",
			Recording:  true,
			FileStates: true,
			Baseline:   strings.Repeat("0f", 20),
			Summary: protocol.PlaybackSummary{
				Steps: 4, FailedSteps: 1, Checkpoints: 3, FilesChanged: 2,
				FirstAt: &first, LastAt: &last, NotRecorded: protocol.PlaybackNotRecorded,
			},
			Files: []protocol.PlaybackFile{
				{Path: "cart.py", Status: protocol.PlaybackFileAdded, Added: 6, LastStep: 3, LastCheckpoint: cp3},
				{Path: "test_cart.py", Status: protocol.PlaybackFileAdded, Added: 5, LastStep: 2, LastCheckpoint: cp2},
			},
			Steps: []protocol.PlaybackStep{
				{Seq: 1, StartedAt: at(0), DurationMS: 310, Command: "cat > cart.py <<'PY'\ndef total(items):\n    return sum(i['price'] * i['qty'] for i in items)\nPY", Status: protocol.PlaybackStatusOK,
					Checkpoints: []protocol.PlaybackCheckpoint{{ID: cp1, Step: 1, Kind: protocol.PlaybackKindStep, At: at(1), Files: []protocol.PlaybackFile{{Path: "cart.py", Status: protocol.PlaybackFileAdded, Added: 2}}}}},
				{Seq: 2, StartedAt: at(8), DurationMS: 420, Command: "cat > test_cart.py <<'PY'\nfrom cart import total\n\ndef test_discount():\n    assert total([{'price': 10, 'qty': 2}], code='SAVE10') == 18\nPY", Status: protocol.PlaybackStatusOK,
					Checkpoints: []protocol.PlaybackCheckpoint{{ID: cp2, Step: 2, Kind: protocol.PlaybackKindStep, At: at(9), Files: []protocol.PlaybackFile{{Path: "test_cart.py", Status: protocol.PlaybackFileAdded, Added: 5}}}}},
				{Seq: 3, StartedAt: at(20), DurationMS: 650, Command: "python edit_cart.py --add-discount", Status: protocol.PlaybackStatusOK, Stdout: "added discount() to cart.py\n",
					Checkpoints: []protocol.PlaybackCheckpoint{{ID: cp3, Step: 3, Kind: protocol.PlaybackKindStep, At: at(21), Files: []protocol.PlaybackFile{{Path: "cart.py", Status: protocol.PlaybackFileModified, Added: 4, Removed: 1}}}}},
				{Seq: 4, StartedAt: at(39), DurationMS: 2140, Command: "pytest -q", ExitCode: 1, Status: protocol.PlaybackStatusFailed,
					Stdout: "F                                                                        [100%]\n=================================== FAILURES ===================================\n    def test_discount():\n>       assert total([{'price': 10, 'qty': 2}], code='SAVE10') == 18\nE       assert 2.0 == 18\n\ntest_cart.py:4: AssertionError\n1 failed in 0.04s\n"},
			},
		},
		Diffs: []protocol.PlaybackDiffResponse{
			{Checkpoint: cp1, Parent: strings.Repeat("0f", 20), Step: 1, Kind: protocol.PlaybackKindStep, Diff: "diff --git a/cart.py b/cart.py\nnew file mode 100644\n--- /dev/null\n+++ b/cart.py\n@@ -0,0 +1,2 @@\n+def total(items):\n+    return sum(i['price'] * i['qty'] for i in items)\n"},
			{Checkpoint: cp2, Parent: cp1, Step: 2, Kind: protocol.PlaybackKindStep, Diff: "diff --git a/test_cart.py b/test_cart.py\nnew file mode 100644\n--- /dev/null\n+++ b/test_cart.py\n@@ -0,0 +1,5 @@\n+from cart import total\n+\n+def test_discount():\n+    assert total([{'price': 10, 'qty': 2}], code='SAVE10') == 18\n+\n"},
			{Checkpoint: cp3, Parent: cp2, Step: 3, Kind: protocol.PlaybackKindStep, Diff: "diff --git a/cart.py b/cart.py\n--- a/cart.py\n+++ b/cart.py\n@@ -1,2 +1,6 @@\n-def total(items):\n-    return sum(i['price'] * i['qty'] for i in items)\n+def discount(code):\n+    return 0.9 if code == 'SAVE10' else 1\n+\n+def total(items, code=None):\n+    subtotal = sum(i['price'] * i['qty'] for i in items)\n+    return subtotal * (1 - discount(code))\n"},
		},
		Blames: []protocol.PlaybackBlameResponse{
			{Path: "cart.py", Checkpoint: cp3, Lines: []protocol.PlaybackBlameLine{
				{Line: 1, Text: "def discount(code):", Checkpoint: cp3, Step: 3, Kind: protocol.PlaybackKindStep},
				{Line: 2, Text: "    return 0.9 if code == 'SAVE10' else 1", Checkpoint: cp3, Step: 3, Kind: protocol.PlaybackKindStep},
				{Line: 3, Text: "", Checkpoint: cp3, Step: 3, Kind: protocol.PlaybackKindStep},
				{Line: 4, Text: "def total(items, code=None):", Checkpoint: cp3, Step: 3, Kind: protocol.PlaybackKindStep},
				{Line: 5, Text: "    subtotal = sum(i['price'] * i['qty'] for i in items)", Checkpoint: cp3, Step: 3, Kind: protocol.PlaybackKindStep},
				{Line: 6, Text: "    return subtotal * (1 - discount(code))", Checkpoint: cp3, Step: 3, Kind: protocol.PlaybackKindStep},
			}},
			{Path: "test_cart.py", Checkpoint: cp3, Lines: []protocol.PlaybackBlameLine{
				{Line: 1, Text: "from cart import total", Checkpoint: cp2, Step: 2, Kind: protocol.PlaybackKindStep},
				{Line: 2, Text: "", Checkpoint: cp2, Step: 2, Kind: protocol.PlaybackKindStep},
				{Line: 3, Text: "def test_discount():", Checkpoint: cp2, Step: 2, Kind: protocol.PlaybackKindStep},
				{Line: 4, Text: "    assert total([{'price': 10, 'qty': 2}], code='SAVE10') == 18", Checkpoint: cp2, Step: 2, Kind: protocol.PlaybackKindStep},
			}},
		},
		LeftOut: []string{},
	}
}

func render(t *testing.T, format string, bundle *protocol.PlaybackExport) string {
	t.Helper()
	var out bytes.Buffer
	if err := playbackexport.Write(&out, format, bundle); err != nil {
		t.Fatalf("render %s: %v", format, err)
	}
	return out.String()
}

func TestExportMatchesTheCommittedSamples(t *testing.T) {
	for format, name := range map[string]string{
		playbackexport.FormatHTML:     "checkout.html",
		playbackexport.FormatMarkdown: "checkout.md",
		playbackexport.FormatJSON:     "checkout.json",
	} {
		got := render(t, format, checkoutRun())
		path := filepath.Join("testdata", name)
		if *update {
			if err := os.WriteFile(path, []byte(got), 0o644); err != nil {
				t.Fatalf("write %s: %v", path, err)
			}
			continue
		}
		want, err := os.ReadFile(path)
		if err != nil {
			t.Fatalf("read %s: %v (run go test ./internal/playbackexport -update)", path, err)
		}
		if got != string(want) {
			t.Fatalf("%s differs from the committed sample: run go test ./internal/playbackexport -update and read the diff", name)
		}
	}
}

func TestPageLeadsWithTheFailureAndCarriesTheRecord(t *testing.T) {
	bundle := checkoutRun()
	html := render(t, playbackexport.FormatHTML, bundle)
	for _, want := range []string{
		"<title>Playback of checkout</title>",
		"<b>4 steps</b>, <b class=\"bad\">1 failed</b>, 3 file states, 2 files changed",
		`<a class="jump" href="#step-4">Jump to the first failure: step 4</a>`,
		`<section class="step" id="step-4">`,
		`<span class="mark fail">exit 1</span>`,
		"<details open><summary>stdout, 8 lines</summary>",
		"E       assert 2.0 == 18",
		`<span class="a">&#43;def discount(code):`,
		`<a href="#step-3">step 3</a><i>6</i>    return subtotal * (1 - discount(code))`,
		"Not recorded: interactive shell sessions (yass ssh); browser and computer actions.",
		`default-src 'none'`,
	} {
		if !strings.Contains(html, want) {
			t.Fatalf("page misses %q", want)
		}
	}
	for _, banned := range []string{"<link", "<img", "<iframe", "@import", "url(", "googletagmanager", "fonts.googleapis", " src="} {
		if strings.Contains(html, banned) {
			t.Fatalf("page must load nothing, but holds %q", banned)
		}
	}
	block := regexp.MustCompile(`(?s)<script type="application/json" id="yass-playback">(.*)</script>`).FindStringSubmatch(html)
	if block == nil {
		t.Fatalf("page has no embedded record")
	}
	var back protocol.PlaybackExport
	if err := json.Unmarshal([]byte(block[1]), &back); err != nil {
		t.Fatalf("embedded record is not JSON: %v", err)
	}
	if !reflect.DeepEqual(&back, bundle) {
		t.Fatalf("embedded record differs from the export")
	}
}

func TestRecordedContentNeverBecomesMarkup(t *testing.T) {
	attack := "</script><script>alert(1)</script><img src=x onerror=alert(2)>\x1b[31mred\x1b[0m\x07‮gnp.exe"
	bundle := checkoutRun()
	bundle.Playback.Name = attack
	bundle.YassVersion = attack
	bundle.LeftOut = []string{attack}
	bundle.Playback.Summary.NotRecorded = []string{attack}
	step := &bundle.Playback.Steps[3]
	step.Command, step.Stdout, step.Stderr, step.Error = attack, attack, attack, attack
	bundle.Playback.Steps[0].Checkpoints[0].Files[0].Path = attack
	bundle.Diffs[0].Diff = "+" + attack + "\n"
	bundle.Blames[0].Path = attack
	bundle.Blames[0].Lines[0].Text = attack

	html := render(t, playbackexport.FormatHTML, bundle)
	if strings.Count(html, "<script") != 1 || strings.Count(html, "</script>") != 1 || strings.Contains(html, "<img") || strings.Contains(html, "onerror=alert(2)>") {
		t.Fatalf("recorded content reached the page as markup")
	}
	visible := html[:strings.Index(html, `<script type="application/json"`)]
	if strings.ContainsAny(visible, "\x1b\x07‮") || strings.Contains(visible, "[31m") {
		t.Fatalf("terminal control codes reached the page")
	}
	if !strings.Contains(visible, "&lt;/script&gt;&lt;script&gt;alert(1)&lt;/script&gt;&lt;img src=x onerror=alert(2)&gt;redgnp.exe") {
		t.Fatalf("the recorded text itself must still be shown, escaped")
	}

	md := render(t, playbackexport.FormatMarkdown, bundle)
	if strings.ContainsAny(md, "\x1b\x07‮") {
		t.Fatalf("terminal control codes reached the Markdown")
	}
	if !strings.Contains(md, "# Playback of &lt;/script&gt;&lt;script&gt;alert(1)&lt;/script&gt;&lt;img src=x onerror=alert(2)&gt;redgnp.exe\n") {
		t.Fatalf("Markdown heading must escape recorded text:\n%s", md[:300])
	}
}

func TestMarkdownFencesOutlastTheContent(t *testing.T) {
	bundle := checkoutRun()
	bundle.Playback.Steps[3].Command = "cat notes.md | head"
	bundle.Playback.Steps[3].Stdout = "intro\n````\nnested\n````\n## Step 9: fake\n"
	md := render(t, playbackexport.FormatMarkdown, bundle)
	if !strings.Contains(md, "`````\nintro\n````\nnested\n````\n## Step 9: fake\n`````\n") {
		t.Fatalf("output holding a four-tick fence must sit in a five-tick fence:\n%s", md)
	}
	if !strings.Contains(md, "| 4 | ✗ exit 1 | 2.1s | `cat notes.md \\| head` |") {
		t.Fatalf("a pipe in a command must not split the table row:\n%s", md)
	}
	if strings.Count(md, "\n## Step ") != 5 {
		t.Fatalf("want four real step headings plus the one quoted inside a fence")
	}

	long := checkoutRun()
	long.Playback.Steps[3].Stdout = strings.Repeat("line\n", 500)
	md = render(t, playbackexport.FormatMarkdown, long)
	if !strings.Contains(md, "[... 440 lines left out ...]") {
		t.Fatalf("long output must be shortened in Markdown with a visible mark")
	}
}

func TestEmptyRunAndNotes(t *testing.T) {
	bundle := &protocol.PlaybackExport{
		Format: protocol.PlaybackExportFormat, Version: 1, YassVersion: "0.1.13", ExportedAt: time.Date(2026, 12, 1, 9, 0, 0, 0, time.UTC),
		Notice:   protocol.PlaybackExportNotice,
		Playback: protocol.PlaybackResponse{Name: "empty", Summary: protocol.PlaybackSummary{NotRecorded: protocol.PlaybackNotRecorded}, Steps: []protocol.PlaybackStep{}},
		Diffs:    []protocol.PlaybackDiffResponse{}, Blames: []protocol.PlaybackBlameResponse{},
		LeftOut:  []string{"diffs and file contents are missing: this run has no file states"},
		Redacted: 2,
	}
	html := render(t, playbackexport.FormatHTML, bundle)
	for _, want := range []string{"<b>0 steps</b>, 0 file states, 0 files changed", "No steps recorded.", "<li>diffs and file contents are missing: this run has no file states.</li>", "<li>2 values that are or look like secrets were replaced with a redaction mark.</li>"} {
		if !strings.Contains(html, want) {
			t.Fatalf("empty page misses %q", want)
		}
	}
	if strings.Contains(html, "Jump to the first failure") || strings.Contains(html, `class="files"`) {
		t.Fatalf("empty page must not offer a failure jump or a files section")
	}
	md := render(t, playbackexport.FormatMarkdown, bundle)
	if !strings.Contains(md, "No steps recorded.\n") || !strings.Contains(md, "Diffs and file contents are missing: this run has no file states. 2 values that are or look like secrets") {
		t.Fatalf("empty Markdown:\n%s", md)
	}
}

func TestWriteFilePicksTheFormatFromTheName(t *testing.T) {
	dir := t.TempDir()
	bundle := checkoutRun()
	bundle.Redacted = 1
	bundle.LeftOut = []string{"output of step 9 and later was left out: an export holds at most 4 MB"}
	for name, lead := range map[string]string{"run.html": "<!doctype html>", "run.HTM": "<!doctype html>", "run.md": "# Playback of checkout", "run.json": "{\n  \"format\": \"yass-playback\""} {
		path := filepath.Join(dir, name)
		size, err := playbackexport.WriteFile(path, bundle, true)
		if err != nil {
			t.Fatalf("write %s: %v", name, err)
		}
		data, err := os.ReadFile(path)
		if err != nil || int64(len(data)) != size || !strings.HasPrefix(string(data), lead) {
			t.Fatalf("%s: %d bytes on disk, reported %d, starts %q", name, len(data), size, string(data[:20]))
		}
	}
	entries, _ := os.ReadDir(dir)
	if len(entries) != 4 {
		t.Fatalf("temporary files left behind: %v", entries)
	}
	if _, err := playbackexport.WriteFile(filepath.Join(dir, "run.txt"), bundle, true); err == nil || !strings.Contains(err.Error(), ".html, .md or .json") {
		t.Fatalf("unknown extension: %v", err)
	}
	if _, err := playbackexport.WriteFile(filepath.Join(dir, "missing", "run.html"), bundle, true); err == nil {
		t.Fatalf("a missing folder must be an error")
	}
	kept := filepath.Join(dir, "run.md")
	before, _ := os.ReadFile(kept)
	if _, err := playbackexport.WriteFile(kept, checkoutRun(), false); err == nil || !strings.Contains(err.Error(), "already exists") {
		t.Fatalf("writing over a file without overwrite: %v", err)
	}
	if after, _ := os.ReadFile(kept); string(after) != string(before) {
		t.Fatalf("a refused write changed the file")
	}
	fresh := filepath.Join(dir, "fresh.md")
	if _, err := playbackexport.WriteFile(fresh, checkoutRun(), false); err != nil {
		t.Fatalf("writing a new file without overwrite: %v", err)
	}
	if entries, _ = os.ReadDir(dir); len(entries) != 5 {
		t.Fatalf("temporary files left behind: %v", entries)
	}
	receipt := playbackexport.Receipt("run.html", 2048, bundle)
	want := "Wrote run.html (2 KB): 4 steps, 1 failed, 3 diffs.\nLeft out: output of step 9 and later was left out: an export holds at most 4 MB.\nRedacted 1 value: ones the server stores, and ones a scanner took for keys, tokens or passwords.\nRead it before you share it: it holds every recorded command, its output and the file changes, and a scanner misses things, such as a password inside a database URL.\n"
	if receipt != want {
		t.Fatalf("receipt =\n%s", receipt)
	}
}
