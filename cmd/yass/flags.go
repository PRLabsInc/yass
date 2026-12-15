package main

import (
	"flag"
	"fmt"
	"strings"
)

type flagKind func(name string) (known bool, takesValue bool)

func flagName(arg string) (string, bool) {
	if len(arg) < 2 || !strings.HasPrefix(arg, "-") || arg == "--" {
		return "", false
	}
	name := strings.TrimLeft(arg, "-")
	if eq := strings.IndexByte(name, '='); eq >= 0 {
		name = name[:eq]
	}
	if name == "" || strings.ContainsAny(name, " \t\n") {
		return "", false
	}
	return name, true
}

func hoistFlags(args []string, kind flagKind, verbatimAfter int) (out []string, missingValue string) {
	return hoistFlagsWith(args, kind, verbatimAfter, false)
}

func hoistFlagsWith(args []string, kind flagKind, verbatimAfter int, textAfterFirst bool) (out []string, missingValue string) {
	var flags, pos []string
	for i := 0; i < len(args); i++ {
		a := args[i]
		if a == "--" {
			pos = append(pos, args[i+1:]...)
			break
		}
		name, isFlag := flagName(a)
		known, takesValue := false, false
		if isFlag {
			known, takesValue = kind(name)
		}
		if verbatimAfter > 0 && len(pos) >= verbatimAfter && !known {
			pos = append(pos, args[i:]...)
			break
		}
		if textAfterFirst && isFlag && !known && len(pos) > 0 {
			pos = append(pos, a)
			continue
		}
		if !isFlag {
			pos = append(pos, a)
			continue
		}
		flags = append(flags, a)
		if takesValue && !strings.Contains(a, "=") {
			if i+1 >= len(args) {
				missingValue = a
				break
			}
			i++
			flags = append(flags, args[i])
		}
	}
	if len(pos) > 0 && strings.HasPrefix(pos[0], "-") {
		flags = append(flags, "--")
	}
	return append(flags, pos...), missingValue
}

func reorderFlags(args []string, boolFlags map[string]bool) []string {
	out, _ := hoistFlags(args, func(name string) (bool, bool) {
		return true, !boolFlags[name]
	}, 0)
	return out
}

func flagSetKind(fs *flag.FlagSet) flagKind {
	return func(name string) (bool, bool) {
		f := fs.Lookup(name)
		if f == nil {
			return false, false
		}
		if b, ok := f.Value.(interface{ IsBoolFlag() bool }); ok && b.IsBoolFlag() {
			return true, false
		}
		return true, true
	}
}

func parseFlags(fs *flag.FlagSet, args []string) error {
	return parseFlagsBeforeCommand(fs, args, 0)
}

func parseFlagsWithText(fs *flag.FlagSet, args []string) error {
	hoisted, missingValue := hoistFlagsWith(args, flagSetKind(fs), 0, true)
	if missingValue != "" {
		return fmt.Errorf("flag needs an argument: %s", missingValue)
	}
	return fs.Parse(hoisted)
}

func parseFlagsBeforeCommand(fs *flag.FlagSet, args []string, positionals int) error {
	hoisted, missingValue := hoistFlags(args, flagSetKind(fs), positionals)
	if missingValue != "" {
		return fmt.Errorf("flag needs an argument: %s", missingValue)
	}
	return fs.Parse(hoisted)
}
