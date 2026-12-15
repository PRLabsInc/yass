package bootstrap

import (
	"os"
	"strings"
)

func IsWSL() bool {
	return DetectWSL("/proc/version", "/proc/sys/fs/binfmt_misc/WSLInterop")
}

func DetectWSL(procVersionPath, interopPath string) bool {
	if _, err := os.Stat(interopPath); err == nil {
		return true
	}
	if b, err := os.ReadFile(procVersionPath); err == nil {
		lower := strings.ToLower(string(b))
		if strings.Contains(lower, "microsoft") || strings.Contains(lower, "wsl") {
			return true
		}
	}
	return false
}

func MergeWSLConf(existing string) string {
	lines := strings.Split(strings.ReplaceAll(existing, "\r\n", "\n"), "\n")
	var out []string
	inBoot := false
	hasBoot := false
	setSystemd := false

	for _, line := range lines {
		trimmed := strings.TrimSpace(line)
		if strings.HasPrefix(trimmed, "[") && strings.HasSuffix(trimmed, "]") {
			if inBoot && !setSystemd {
				out = append(out, "systemd=true")
				setSystemd = true
			}
			sec := strings.ToLower(strings.TrimSpace(trimmed[1 : len(trimmed)-1]))
			inBoot = sec == "boot"
			if inBoot {
				hasBoot = true
			}
			out = append(out, line)
			continue
		}
		if inBoot && strings.HasPrefix(strings.ToLower(trimmed), "systemd") {
			if k, _, ok := strings.Cut(trimmed, "="); ok && strings.TrimSpace(strings.ToLower(k)) == "systemd" {
				out = append(out, "systemd=true")
				setSystemd = true
				continue
			}
		}
		out = append(out, line)
	}

	if inBoot && !setSystemd {
		out = append(out, "systemd=true")
		setSystemd = true
	}
	if !hasBoot {
		if len(out) > 0 && strings.TrimSpace(out[len(out)-1]) != "" {
			out = append(out, "")
		}
		out = append(out, "[boot]", "systemd=true")
	}

	res := strings.TrimLeft(strings.Join(out, "\n"), "\n")
	if !strings.HasSuffix(res, "\n") {
		res += "\n"
	}
	return res
}

func RemoteSudoHint(user, host string) string {
	return "sudo requires a password for " + user + "@" + host + " — either run `yass init --local` directly on that machine, or grant passwordless sudo (`" + user + " ALL=(ALL) NOPASSWD:ALL`) and re-run"
}
