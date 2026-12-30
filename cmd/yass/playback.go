package main

import (
	"context"
	"encoding/json"
	"flag"
	"fmt"
	"io"
	"os"
	"strings"
	"time"

	"github.com/PRLabsInc/yass/internal/playbackexport"
	"github.com/PRLabsInc/yass/internal/protocol"
)

const playbackUsage = "usage: yass playback <id|name> [--json] [--step N] [--diff <checkpoint>] [--blame <path>] [--checkpoint <id>] [--export <file.html|.md|.json>] [--no-content]"

func cmdPlayback(ctx context.Context, args []string) error {
	fs := flag.NewFlagSet("playback", flag.ExitOnError)
	asJSON := fs.Bool("json", false, "output raw JSON")
	step := fs.Int("step", 0, "show one step in full: its output and file states")
	diff := fs.String("diff", "", "show the diff of one file state (checkpoint id)")
	blame := fs.String("blame", "", "show which step wrote each line of a file")
	checkpoint := fs.String("checkpoint", "", "with --blame: read the file as of this checkpoint (default latest)")
	export := fs.String("export", "", "write the whole run to one file to share: .html, .md or .json")
	noContent := fs.Bool("no-content", false, "with --export: leave out command output, diffs and file contents")
	forkAt := fs.Int("fork-at", -1, "make a new sandbox with the work-folder files as saved at or before this step")
	forkName := fs.String("name", "", "with --fork-at: the new sandbox's name")
	if err := fs.Parse(reorderFlags(args, map[string]bool{"json": true, "no-content": true})); err != nil {
		return err
	}
	if fs.NArg() != 1 {
		return fmt.Errorf("%s", playbackUsage)
	}
	name := fs.Arg(0)
	if *export != "" {
		if *step > 0 || *diff != "" || *blame != "" || *asJSON {
			return fmt.Errorf("--export writes the whole run: use it without --step, --diff, --blame or --json")
		}
		if _, err := playbackexport.FormatForPath(*export); err != nil {
			return err
		}
	} else if *noContent {
		return fmt.Errorf("--no-content only applies to --export")
	}
	if *forkAt >= 0 && (*export != "" || *step > 0 || *diff != "" || *blame != "") {
		return fmt.Errorf("--fork-at makes a new sandbox: use it without --export, --step, --diff or --blame")
	}
	if *forkAt < 0 && *forkName != "" {
		return fmt.Errorf("--name only applies to --fork-at")
	}

	tc, _, err := connectActive()
	if err != nil {
		return err
	}
	defer tc.Close()

	if *forkAt >= 0 {
		res, err := tc.PlaybackFork(ctx, name, protocol.PlaybackForkRequest{Step: *forkAt, Name: *forkName})
		if err != nil {
			return err
		}
		if *asJSON {
			enc := json.NewEncoder(os.Stdout)
			enc.SetIndent("", "  ")
			return enc.Encode(res)
		}
		writePlaybackFork(os.Stdout, res)
		return nil
	}
	if *export != "" {
		bundle, err := tc.PlaybackExport(ctx, name, !*noContent)
		if err != nil {
			return err
		}
		size, err := playbackexport.WriteFile(*export, bundle, true)
		if err != nil {
			return err
		}
		fmt.Print("✓ " + playbackexport.Receipt(*export, size, bundle))
		return nil
	}

	var result any
	var render func(io.Writer)
	switch {
	case *diff != "":
		res, err := tc.PlaybackDiff(ctx, name, *diff)
		if err != nil {
			return err
		}
		result, render = res, func(w io.Writer) { writePlaybackDiff(w, res) }
	case *blame != "":
		res, err := tc.PlaybackBlame(ctx, name, *blame, *checkpoint)
		if err != nil {
			return err
		}
		result, render = res, func(w io.Writer) { writePlaybackBlame(w, res) }
	case *step > 0:
		res, err := tc.Playback(ctx, name, protocol.PlaybackOptions{From: *step, Limit: 1})
		if err != nil {
			return err
		}
		if len(res.Steps) == 0 || res.Steps[0].Seq != *step {
			return fmt.Errorf("%s has no step %d (it has %d)", res.Name, *step, res.Summary.Steps)
		}
		res.NextFrom = 0
		result, render = res, func(w io.Writer) { writePlaybackStep(w, res.Steps[0]) }
	default:
		res, err := tc.Playback(ctx, name, protocol.PlaybackOptions{NoOutput: !*asJSON})
		if err != nil {
			return err
		}
		for res.NextFrom > 0 {
			more, err := tc.Playback(ctx, name, protocol.PlaybackOptions{From: res.NextFrom, NoOutput: !*asJSON})
			if err != nil {
				return err
			}
			res.Steps = append(res.Steps, more.Steps...)
			res.NextFrom = more.NextFrom
		}
		result, render = res, func(w io.Writer) { writePlaybackTimeline(w, res) }
	}
	if *asJSON {
		enc := json.NewEncoder(os.Stdout)
		enc.SetIndent("", "  ")
		return enc.Encode(result)
	}
	render(os.Stdout)
	return nil
}

func playbackMark(step protocol.PlaybackStep) string {
	switch step.Status {
	case protocol.PlaybackStatusOK:
		return "✓ ok"
	case protocol.PlaybackStatusFailed:
		return fmt.Sprintf("✗ exit %d", step.ExitCode)
	case protocol.PlaybackStatusError:
		return "✗ error"
	case protocol.PlaybackStatusCut:
		return "✂ cut"
	case protocol.PlaybackStatusRunning:
		return "… running"
	}
	return step.Status
}

func playbackDuration(ms int64) string {
	d := time.Duration(ms) * time.Millisecond
	switch {
	case d < time.Second:
		return fmt.Sprintf("%dms", ms)
	case d < time.Minute:
		return fmt.Sprintf("%.1fs", d.Seconds())
	}
	return d.Round(time.Second).String()
}

func playbackOneLine(text string, limit int) string {
	text = strings.Join(strings.Fields(text), " ")
	runes := []rune(text)
	if len(runes) > limit {
		return string(runes[:limit-1]) + "…"
	}
	return text
}

func playbackShort(id string) string {
	if len(id) > 10 {
		return id[:10]
	}
	return id
}

func playbackFileMark(status string) string {
	switch status {
	case protocol.PlaybackFileAdded:
		return "A"
	case protocol.PlaybackFileDeleted:
		return "D"
	}
	return "M"
}

func playbackKindLabel(kind string) string {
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

func writePlaybackCheckpoint(w io.Writer, indent string, cp protocol.PlaybackCheckpoint, maxFiles int) {
	fmt.Fprintf(w, "%s%s  %s", indent, playbackShort(cp.ID), playbackKindLabel(cp.Kind))
	if len(cp.ConcurrentSteps) > 0 {
		fmt.Fprintf(w, " (steps %v were running too)", cp.ConcurrentSteps)
	}
	fmt.Fprintln(w)
	for i, f := range cp.Files {
		if i == maxFiles {
			fmt.Fprintf(w, "%s  … %d more files\n", indent, len(cp.Files)-maxFiles+cp.FilesOmitted)
			return
		}
		fmt.Fprintf(w, "%s  %s %s  +%d -%d\n", indent, playbackFileMark(f.Status), f.Path, f.Added, f.Removed)
	}
	if cp.FilesOmitted > 0 {
		fmt.Fprintf(w, "%s  … %d more files\n", indent, cp.FilesOmitted)
	}
}

func stepsText(n int) string {
	if n == 1 {
		return "1 step"
	}
	return fmt.Sprintf("%d steps", n)
}

func fileStatesText(n int) string {
	if n == 1 {
		return "1 file state"
	}
	return fmt.Sprintf("%d file states", n)
}

func filesChangedText(n int) string {
	if n == 1 {
		return "1 file changed"
	}
	return fmt.Sprintf("%d files changed", n)
}

func writePlaybackTimeline(w io.Writer, res *protocol.PlaybackResponse) {
	fmt.Fprintf(w, "Playback of %s (%s): %s, %d failed, %s, %s\n",
		res.Name, res.SandboxID, stepsText(res.Summary.Steps), res.Summary.FailedSteps, fileStatesText(res.Summary.Checkpoints), filesChangedText(res.Summary.FilesChanged))
	if !res.Recording {
		fmt.Fprintln(w, "Recording is off on this server.")
	}
	if !res.FileStates {
		fmt.Fprintf(w, "File states are off: %s. Steps are still recorded.\n", res.FileStatesReason)
	}
	fmt.Fprintf(w, "Not recorded: %s.\n", strings.Join(res.Summary.NotRecorded, "; "))
	if len(res.Steps) == 0 {
		fmt.Fprintln(w, "\nNo steps recorded yet.")
		return
	}
	fmt.Fprintln(w)
	for _, step := range res.Steps {
		fmt.Fprintf(w, "%4d  %-9s %8s  %s\n", step.Seq, playbackMark(step), playbackDuration(step.DurationMS), playbackOneLine(step.Command, 90))
		for _, cp := range step.Checkpoints {
			writePlaybackCheckpoint(w, "        ", cp, 6)
		}
	}
	if len(res.Files) > 0 {
		fmt.Fprintln(w, "\nChanged files, start to now:")
		for _, f := range res.Files {
			last := ""
			if f.LastStep > 0 {
				last = fmt.Sprintf("  last changed at step %d", f.LastStep)
			}
			fmt.Fprintf(w, "  %s %s  +%d -%d%s\n", playbackFileMark(f.Status), f.Path, f.Added, f.Removed, last)
		}
		if res.FilesOmitted > 0 {
			fmt.Fprintf(w, "  … %d more files\n", res.FilesOmitted)
		}
	}
	if len(res.NotRun) > 0 {
		fmt.Fprintln(w, "\nProposed by the agent, did not run:")
		for _, p := range res.NotRun {
			fmt.Fprintf(w, "  after step %d  %-9s %s\n", p.AfterStep, playbackProposalMark(p), playbackOneLine(p.Command, 90))
		}
	}
	fmt.Fprintf(w, "\nMore: yass playback %s --step N | --diff <checkpoint> | --blame <path>\n", res.Name)
}

func writePlaybackStep(w io.Writer, step protocol.PlaybackStep) {
	fmt.Fprintf(w, "Step %d  %s  %s  started %s\n", step.Seq, playbackMark(step), playbackDuration(step.DurationMS), step.StartedAt.Local().Format("2006-01-02 15:04:05"))
	fmt.Fprintf(w, "$ %s\n", step.Command)
	if step.Error != "" {
		fmt.Fprintf(w, "\n%s: %s\n", step.Status, step.Error)
	}
	if step.Stdout != "" {
		fmt.Fprintf(w, "\nstdout:\n%s\n", strings.TrimRight(step.Stdout, "\n"))
	}
	if step.Stderr != "" {
		fmt.Fprintf(w, "\nstderr:\n%s\n", strings.TrimRight(step.Stderr, "\n"))
	}
	if step.Truncated {
		fmt.Fprintln(w, "\n(output was cut at 32 KB per stream)")
	}
	if len(step.Checkpoints) == 0 {
		fmt.Fprintln(w, "\nNo file changes recorded for this step.")
		return
	}
	fmt.Fprintln(w, "\nFile states:")
	for _, cp := range step.Checkpoints {
		writePlaybackCheckpoint(w, "  ", cp, 50)
	}
}

func writePlaybackDiff(w io.Writer, res *protocol.PlaybackDiffResponse) {
	fmt.Fprintf(w, "File state %s (step %d, %s)\n\n", playbackShort(res.Checkpoint), res.Step, playbackKindLabel(res.Kind))
	fmt.Fprintln(w, strings.TrimRight(res.Diff, "\n"))
	if res.Truncated {
		fmt.Fprintln(w, "\n(diff was cut at 200 KB)")
	}
}

func writePlaybackBlame(w io.Writer, res *protocol.PlaybackBlameResponse) {
	fmt.Fprintf(w, "%s as of file state %s\n\n", res.Path, playbackShort(res.Checkpoint))
	for _, line := range res.Lines {
		origin := "start      "
		switch line.Kind {
		case protocol.PlaybackKindStep:
			origin = fmt.Sprintf("step %-6d", line.Step)
		case protocol.PlaybackKindDuring:
			origin = fmt.Sprintf("step %-5d~", line.Step)
		case protocol.PlaybackKindOutside:
			origin = fmt.Sprintf("outside <%-2d", line.Step)
		}
		fmt.Fprintf(w, "%s %s %5d | %s\n", origin, playbackShort(line.Checkpoint), line.Line, line.Text)
	}
	if res.Truncated {
		fmt.Fprintf(w, "\n(cut at %d lines)\n", protocol.PlaybackMaxBlameLines)
	}
	fmt.Fprintln(w, "\nstart = present before recording began; step N~ = written while step N was running; outside <N = changed outside a recorded step, seen before step N")
}

func playbackProposalMark(p protocol.PlaybackProposal) string {
	if p.Status == protocol.PlaybackProposalBlocked {
		return "blocked"
	}
	return "not run"
}

func writePlaybackFork(w io.Writer, res *protocol.PlaybackForkResponse) {
	fmt.Fprintf(w, "✓ %s (%s) has the files of %s as saved at step %d (file state %s)\n", res.Sandbox.Name, res.Sandbox.ID, res.Source, res.Step, playbackShortID(res.Checkpoint))
	fmt.Fprintf(w, "  Put back: %s.\n", res.Restored)
	fmt.Fprintf(w, "  Not put back: %s.\n", res.NotChanged)
}

func playbackShortID(id string) string {
	if len(id) > 10 {
		return id[:10]
	}
	return id
}
