package main

import (
	"bytes"
	"strings"
	"testing"
	"time"

	"github.com/PRLabsInc/yass/internal/protocol"
)

func playbackSample() *protocol.PlaybackResponse {
	id := strings.Repeat("ab", 20)
	other := strings.Repeat("cd", 20)
	return &protocol.PlaybackResponse{
		SandboxID:  "yx_1",
		Name:       "alpha",
		Recording:  true,
		FileStates: true,
		Summary:    protocol.PlaybackSummary{Steps: 3, FailedSteps: 2, Checkpoints: 2, FilesChanged: 2, NotRecorded: protocol.PlaybackNotRecorded},
		Files: []protocol.PlaybackFile{
			{Path: "app.py", Status: "added", Added: 12, LastStep: 1, LastCheckpoint: id},
			{Path: "old.txt", Status: "deleted", Removed: 3, LastStep: 2, LastCheckpoint: other},
		},
		Steps: []protocol.PlaybackStep{
			{Seq: 1, Command: "python write.py\n  --fast", Status: "ok", DurationMS: 420, Checkpoints: []protocol.PlaybackCheckpoint{
				{ID: id, Step: 1, Kind: "step", Files: []protocol.PlaybackFile{{Path: "app.py", Status: "added", Added: 12}}},
			}},
			{Seq: 2, Command: "pytest", Status: "failed", ExitCode: 1, DurationMS: 2100, Stdout: "collected 3\n", Stderr: "E assert\n", Truncated: true, StartedAt: time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC), Checkpoints: []protocol.PlaybackCheckpoint{
				{ID: other, Step: 2, Kind: "outside", ConcurrentSteps: []int{1}, Files: []protocol.PlaybackFile{{Path: "old.txt", Status: "deleted", Removed: 3}}},
			}},
			{Seq: 3, Command: "sleep 330", Status: "cut", ExitCode: -1, DurationMS: 67000, Error: "yassd was shutting down", Checkpoints: []protocol.PlaybackCheckpoint{}},
		},
	}
}

func TestPlaybackTimelineOutput(t *testing.T) {
	var out bytes.Buffer
	writePlaybackTimeline(&out, playbackSample())
	text := out.String()
	for _, want := range []string{
		"Playback of alpha (yx_1): 3 steps, 2 failed, 2 file states, 2 files changed\n",
		"Not recorded: interactive shell sessions (yass ssh); browser and computer actions.\n",
		"   1  ✓ ok         420ms  python write.py --fast\n",
		"        ababababab  after this step\n          A app.py  +12 -0\n",
		"   2  ✗ exit 1      2.1s  pytest\n",
		"        cdcdcdcdcd  changed outside a recorded step, seen before this step (steps [1] were running too)\n          D old.txt  +0 -3\n",
		"   3  ✂ cut         1m7s  sleep 330\n",
		"Changed files, start to now:\n  A app.py  +12 -0  last changed at step 1\n  D old.txt  +0 -3  last changed at step 2\n",
		"More: yass playback alpha --step N | --diff <checkpoint> | --blame <path>\n",
	} {
		if !strings.Contains(text, want) {
			t.Fatalf("timeline misses %q:\n%s", want, text)
		}
	}
	if strings.Contains(text, "collected 3") || strings.Contains(text, "File states are off") {
		t.Fatalf("timeline must not print step output or a file-state warning:\n%s", text)
	}

	out.Reset()
	writePlaybackTimeline(&out, &protocol.PlaybackResponse{Name: "beta", SandboxID: "yx_2", FileStatesReason: "git is not installed in the sandbox", Summary: protocol.PlaybackSummary{NotRecorded: protocol.PlaybackNotRecorded}})
	text = out.String()
	if !strings.Contains(text, "Recording is off on this server.") || !strings.Contains(text, "File states are off: git is not installed in the sandbox. Steps are still recorded.") || !strings.Contains(text, "No steps recorded yet.") {
		t.Fatalf("empty timeline:\n%s", text)
	}
}

func TestPlaybackTimelineSaysOneStep(t *testing.T) {
	sample := playbackSample()
	sample.Steps = sample.Steps[:1]
	sample.Summary.Steps = 1
	var out bytes.Buffer
	writePlaybackTimeline(&out, sample)
	if !strings.Contains(out.String(), "Playback of alpha (yx_1): 1 step, 2 failed, 2 file states, 2 files changed\n") {
		t.Fatalf("timeline must say \"1 step\":\n%s", out.String())
	}
}

func TestPlaybackStepDiffAndBlameOutput(t *testing.T) {
	sample := playbackSample()
	var out bytes.Buffer
	writePlaybackStep(&out, sample.Steps[1])
	text := out.String()
	for _, want := range []string{"Step 2  ✗ exit 1  2.1s  started ", "$ pytest\n", "stdout:\ncollected 3\n", "stderr:\nE assert\n", "(output was cut at 32 KB per stream)", "File states:\n  cdcdcdcdcd  changed outside a recorded step"} {
		if !strings.Contains(text, want) {
			t.Fatalf("step view misses %q:\n%s", want, text)
		}
	}

	out.Reset()
	writePlaybackStep(&out, sample.Steps[2])
	if text = out.String(); !strings.Contains(text, "cut: yassd was shutting down") || !strings.Contains(text, "No file changes recorded for this step.") {
		t.Fatalf("cut step view:\n%s", text)
	}

	out.Reset()
	writePlaybackDiff(&out, &protocol.PlaybackDiffResponse{Checkpoint: strings.Repeat("ab", 20), Step: 1, Kind: "step", Diff: "+x = 1\n", Truncated: true})
	if text = out.String(); !strings.Contains(text, "File state ababababab (step 1, after this step)\n\n+x = 1\n") || !strings.Contains(text, "(diff was cut at 200 KB)") {
		t.Fatalf("diff view:\n%s", text)
	}

	out.Reset()
	writePlaybackBlame(&out, &protocol.PlaybackBlameResponse{Path: "app.py", Checkpoint: strings.Repeat("ef", 20), Lines: []protocol.PlaybackBlameLine{
		{Line: 1, Text: "import os", Checkpoint: strings.Repeat("01", 20), Kind: "baseline"},
		{Line: 2, Text: "x = 1", Checkpoint: strings.Repeat("ab", 20), Step: 4, Kind: "step"},
		{Line: 3, Text: "y = 2", Checkpoint: strings.Repeat("cd", 20), Step: 5, Kind: "during"},
		{Line: 4, Text: "z = 3", Checkpoint: strings.Repeat("ef", 20), Step: 6, Kind: "outside"},
	}})
	text = out.String()
	for _, want := range []string{
		"app.py as of file state efefefefef\n",
		"start       0101010101     1 | import os\n",
		"step 4      ababababab     2 | x = 1\n",
		"step 5    ~ cdcdcdcdcd     3 | y = 2\n",
		"outside <6  efefefefef     4 | z = 3\n",
	} {
		if !strings.Contains(text, want) {
			t.Fatalf("blame view misses %q:\n%s", want, text)
		}
	}
}
