package playbackexport

import (
	"fmt"
	"io"
	"strings"

	"github.com/PRLabsInc/yass/internal/protocol"
)

func fence(text string) string {
	longest, run := 0, 0
	for _, r := range text {
		if r == '`' {
			run++
			if run > longest {
				longest = run
			}
			continue
		}
		run = 0
	}
	if longest < 3 {
		return "```"
	}
	return strings.Repeat("`", longest+1)
}

func inlineCode(text string) string {
	text = strings.ReplaceAll(text, "|", "\\|")
	ticks := fence(text)
	if !strings.Contains(text, "`") {
		ticks = "`"
	}
	if strings.HasPrefix(text, "`") || strings.HasSuffix(text, "`") {
		return ticks + " " + text + " " + ticks
	}
	return ticks + text + ticks
}

func plainText(text string) string {
	text = strings.Join(strings.Fields(Clean(text)), " ")
	return strings.NewReplacer("\\", "\\\\", "`", "\\`", "*", "\\*", "_", "\\_", "[", "\\[", "]", "\\]", "<", "&lt;", ">", "&gt;", "|", "\\|", "#", "\\#", "!", "\\!").Replace(text)
}

func trimLines(text string, limit, head int) (string, int) {
	lines := strings.Split(text, "\n")
	if len(lines) <= limit {
		return text, 0
	}
	cut := len(lines) - limit
	kept := append([]string{}, lines[:head]...)
	kept = append(kept, fmt.Sprintf("[... %d lines left out ...]", cut))
	kept = append(kept, lines[len(lines)-(limit-head):]...)
	return strings.Join(kept, "\n"), cut
}

func writeBlock(b *strings.Builder, lang, text string) {
	f := fence(text)
	b.WriteString(f + lang + "\n" + text + "\n" + f + "\n\n")
}

func Markdown(w io.Writer, bundle *protocol.PlaybackExport) error {
	view := buildView(bundle)
	var b strings.Builder
	fmt.Fprintf(&b, "# Playback of %s\n\n", plainText(view.Name))
	fmt.Fprintf(&b, "**%s**", view.StepsText)
	if view.Failed > 0 {
		fmt.Fprintf(&b, ", **%d failed**", view.Failed)
	}
	fmt.Fprintf(&b, ", %s, %s. Recorded with [yass](https://yass.prlabs.si/#playback) %s.\n\n", view.StatesText, view.FilesText, plainText(view.Version))
	if len(view.Steps) == 0 {
		b.WriteString("No steps recorded.\n\n")
	} else {
		b.WriteString("| Step | Result | Time | Command |\n| ---: | --- | ---: | --- |\n")
		for _, step := range view.Steps {
			fmt.Fprintf(&b, "| %d | %s %s | %s | %s |\n", step.Seq, step.Glyph, step.Mark, step.Duration, inlineCode(oneLine(step.Command, 90)))
		}
		b.WriteString("\n")
	}
	for _, step := range view.Steps {
		fmt.Fprintf(&b, "## Step %d: %s %s\n\n", step.Seq, step.Glyph, step.Mark)
		writeBlock(&b, "sh", step.Command)
		if step.Error != "" {
			fmt.Fprintf(&b, "%s\n\n", plainText(step.Error))
		}
		for _, stream := range []struct{ name, text string }{{"stdout", step.Stdout}, {"stderr", step.Stderr}} {
			if stream.text == "" {
				continue
			}
			text, _ := trimLines(stream.text, markdownOutLines, markdownHeadKeep)
			fmt.Fprintf(&b, "%s:\n\n", stream.name)
			writeBlock(&b, "", text)
		}
		if step.Truncated {
			b.WriteString("Output was cut or left out.\n\n")
		}
		for _, state := range step.States {
			var names []string
			for _, f := range state.Files {
				names = append(names, fmt.Sprintf("%s %s +%d -%d", f.Mark, inlineCode(f.Path), f.Added, f.Removed))
			}
			if state.More > 0 {
				names = append(names, fmt.Sprintf("%d more files", state.More))
			}
			fmt.Fprintf(&b, "Files %s: %s\n\n", state.Label, strings.Join(names, ", "))
			if len(state.Diff) == 0 {
				continue
			}
			lines := make([]string, 0, len(state.Diff))
			for _, line := range state.Diff {
				lines = append(lines, line.Text)
			}
			text, _ := trimLines(strings.Join(lines, "\n"), markdownDiffLine, markdownHeadKeep)
			writeBlock(&b, "diff", text)
			if state.Truncated {
				b.WriteString("This diff was cut.\n\n")
			}
		}
	}
	fmt.Fprintf(&b, "Not recorded: %s.", plainText(view.NotRecorded))
	for _, note := range view.LeftOut {
		if note == "" {
			continue
		}
		fmt.Fprintf(&b, " %s.", plainText(strings.ToUpper(note[:1])+note[1:]))
	}
	if bundle.Redacted > 0 {
		fmt.Fprintf(&b, " %d secret values the server knew were replaced with a redaction mark.", bundle.Redacted)
	}
	b.WriteString("\n")
	_, err := io.WriteString(w, b.String())
	return err
}
