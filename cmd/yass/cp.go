package main

import (
	"context"
	"errors"
	"fmt"
	"os"
	"strings"

	"github.com/PRLabsInc/yass/internal/filecopy"
)

const cpUsage = "usage: yass cp [--exclude <pattern>]... <src> <dst>   (one side is <sandbox>:/path; - reads or writes a tar stream)"

func parseCpArgs(args []string) (src, dst string, excludes []string, err error) {
	var rest []string
	for i := 0; i < len(args); i++ {
		a := args[i]
		switch {
		case a == "--exclude" || a == "-x":
			if i+1 >= len(args) {
				return "", "", nil, errors.New(cpUsage)
			}
			i++
			excludes = append(excludes, args[i])
		case strings.HasPrefix(a, "--exclude="):
			excludes = append(excludes, strings.TrimPrefix(a, "--exclude="))
		default:
			rest = append(rest, a)
		}
	}
	if len(rest) != 2 {
		return "", "", nil, errors.New(cpUsage)
	}
	return rest[0], rest[1], excludes, nil
}

func cpSummary(sum filecopy.Summary) string {
	if sum.Files == 0 {
		return "✓ Copied the archive to " + sum.Target
	}
	noun := "files"
	if sum.Files == 1 {
		noun = "file"
	}
	line := fmt.Sprintf("✓ Copied %d %s to %s", sum.Files, noun, sum.Target)
	if sum.Skipped > 0 {
		line += fmt.Sprintf(" (%d skipped: special files and links that point outside)", sum.Skipped)
	}
	return line
}

func cmdCp(ctx context.Context, args []string) error {
	src, dst, excludes, err := parseCpArgs(args)
	if err != nil {
		return err
	}
	tc, _, err := connectActive()
	if err != nil {
		return err
	}
	defer tc.Close()
	sum, err := filecopy.Copy(ctx, tc, src, dst, filecopy.Options{Excludes: excludes, Stdin: os.Stdin, Stdout: os.Stdout})
	if err != nil {
		return err
	}
	if dst == "-" {
		return nil
	}
	fmt.Println(cpSummary(sum))
	return nil
}
