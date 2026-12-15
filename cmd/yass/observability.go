package main

import (
	"context"
	"encoding/json"
	"flag"
	"fmt"
	"os"
	"os/signal"
	"sort"
	"strconv"
	"strings"
	"syscall"
	"text/tabwriter"
	"time"

	"github.com/PRLabsInc/yass/internal/protocol"
	"golang.org/x/term"
)

func cmdInspect(ctx context.Context, args []string) error {
	fs := flag.NewFlagSet("inspect", flag.ExitOnError)
	asJSON := fs.Bool("json", false, "output raw JSON")
	if err := fs.Parse(reorderFlags(args, map[string]bool{"json": true})); err != nil {
		return err
	}
	if fs.NArg() < 1 {
		return fmt.Errorf("usage: yass inspect <id|name> [--json]")
	}
	target := fs.Arg(0)

	tc, _, err := connectActive()
	if err != nil {
		return err
	}
	defer tc.Close()

	info, err := tc.InspectSandbox(ctx, target)
	if err != nil {
		return err
	}
	if *asJSON {
		enc := json.NewEncoder(os.Stdout)
		enc.SetIndent("", "  ")
		return enc.Encode(info)
	}

	sb := info.Sandbox
	fmt.Printf("Sandbox:  %s (%s)\n", sb.Name, sb.ID)
	fmt.Printf("Status:   %s (live=%v)\n", sb.Status, info.Running)
	fmt.Printf("Image:    %s\n", sb.Image)
	netPolicy := sb.NetworkPolicy
	if netPolicy == "" {
		netPolicy = "allow"
	}
	fmt.Printf("Specs:    %d vCPU · %d MB RAM · network=%s", sb.VCPUs, sb.MemoryMB, netPolicy)
	if sb.Browser {
		fmt.Printf(" · browser=true")
	}
	fmt.Println()
	fmt.Printf("Runtime:  %s\n", info.RuntimeDetail)
	if info.Network != "" || info.IP != "" {
		loState := "down"
		if info.HasLoopback {
			loState = "up (127.0.0.1)"
		}
		fmt.Printf("Network:  net=%s · ip=%s · lo=%s\n", nonEmpty(info.Network, "-"), nonEmpty(info.IP, "-"), loState)
	}
	if len(info.ListeningPorts) > 0 {
		ports := make([]string, len(info.ListeningPorts))
		for i, p := range info.ListeningPorts {
			ports[i] = strconv.Itoa(p)
		}
		fmt.Printf("Ports:    %s\n", strings.Join(ports, ", "))
	} else if info.Running {
		fmt.Printf("Ports:    none listening\n")
	}

	if len(info.BrowserServices) > 0 {
		keys := []string{"xvfb", "x11vnc", "novnc_6080", "cdp_9222"}
		parts := make([]string, 0, len(keys))
		for _, k := range keys {
			if up, ok := info.BrowserServices[k]; ok {
				mark := "down"
				if up {
					mark = "up"
				}
				parts = append(parts, fmt.Sprintf("%s=%s", k, mark))
			}
		}
		fmt.Printf("Browser:  %s\n", strings.Join(parts, " · "))
	}

	if info.Stats != nil {
		st := info.Stats
		fmt.Printf("Resources: CPU %.1f%% · Mem %.1f / %.0f MB (%.1f%%) · PIDs %d · Net %s rx / %s tx\n",
			st.CPUPercent, st.MemoryUsageMB, st.MemoryLimitMB, st.MemoryPercent, st.PIDs,
			formatBytes(st.NetRxBytes), formatBytes(st.NetTxBytes))
	}

	if len(info.Processes) > 0 {
		fmt.Println("\nProcesses:")
		tw := tabwriter.NewWriter(os.Stdout, 0, 4, 2, ' ', 0)
		fmt.Fprintln(tw, "  PID\tUSER\tCPU%\tMEM%\tCOMMAND")
		for _, p := range info.Processes {
			cmdStr := p.Command
			if len(cmdStr) > 90 {
				cmdStr = cmdStr[:87] + "..."
			}
			fmt.Fprintf(tw, "  %d\t%s\t%s\t%s\t%s\n", p.PID, p.User, p.CPU, p.Mem, cmdStr)
		}
		_ = tw.Flush()
	}

	if len(info.RecentEvents) > 0 {
		fmt.Println("\nRecent Events:")
		for _, ev := range info.RecentEvents {
			fmt.Printf("  [%s] %-18s %s\n", ev.Timestamp.Local().Format("15:04:05"), ev.Type, ev.Message)
		}
	}

	return nil
}

func cmdLogs(ctx context.Context, args []string) error {
	fs := flag.NewFlagSet("logs", flag.ExitOnError)
	daemon := fs.Bool("daemon", false, "show yassd daemon logs instead of a sandbox")
	daemonShort := fs.Bool("d", false, "shorthand for --daemon")
	source := fs.String("source", "all", "sandbox log source: all, container, browser, or agent")
	tail := fs.Int("tail", 100, "number of lines to show")
	follow := fs.Bool("f", false, "follow log output")
	followLong := fs.Bool("follow", false, "follow log output")
	asJSON := fs.Bool("json", false, "output raw JSON (non-follow mode)")

	boolFlags := map[string]bool{
		"daemon": true, "d": true,
		"f": true, "follow": true,
		"json": true,
	}
	if err := fs.Parse(reorderFlags(args, boolFlags)); err != nil {
		return err
	}
	isDaemon := *daemon || *daemonShort
	isFollow := *follow || *followLong

	tc, srv, err := connectActive()
	if err != nil {
		return err
	}
	defer tc.Close()

	sigCtx, stop := signal.NotifyContext(ctx, syscall.SIGINT, syscall.SIGTERM)
	defer stop()

	if isDaemon {
		if isFollow {
			fmt.Fprintf(os.Stderr, "→ Streaming yassd daemon logs from %s (Ctrl+C to stop)...\n", srv.Name)
			return quietOnSignal(sigCtx, tc.StreamDaemonLogs(sigCtx, *tail, func(line string) {
				fmt.Println(line)
			}))
		}
		src, lines, err := tc.DaemonLogs(ctx, *tail)
		if err != nil {
			return err
		}
		if *asJSON {
			enc := json.NewEncoder(os.Stdout)
			enc.SetIndent("", "  ")
			return enc.Encode(map[string]string{"source": src, "lines": lines})
		}
		if strings.TrimSpace(lines) == "" {
			fmt.Printf("(no daemon log lines from %s)\n", src)
			return nil
		}
		fmt.Print(lines)
		if !strings.HasSuffix(lines, "\n") {
			fmt.Println()
		}
		return nil
	}

	if fs.NArg() < 1 {
		return fmt.Errorf("usage: yass logs <id|name> [--source all|container|browser|agent] [--tail N] [-f]\n       yass logs --daemon [--tail N] [-f]")
	}
	target := fs.Arg(0)

	resp, err := tc.SandboxLogs(ctx, target, *source, *tail)
	if err != nil {
		return err
	}
	if *asJSON && !isFollow {
		enc := json.NewEncoder(os.Stdout)
		enc.SetIndent("", "  ")
		return enc.Encode(resp)
	}

	seen := make(map[string]string)
	printSandboxLogs(resp, seen)

	if !isFollow {
		if len(resp.Logs) == 0 {
			fmt.Printf("(no logs found for %s)\n", resp.Name)
		}
		return nil
	}

	ticker := time.NewTicker(1500 * time.Millisecond)
	defer ticker.Stop()
	for {
		select {
		case <-sigCtx.Done():
			return nil
		case <-ticker.C:
			next, err := tc.SandboxLogs(sigCtx, target, *source, *tail)
			if err != nil {
				if sigCtx.Err() != nil {
					return nil
				}
				return err
			}
			printSandboxLogs(next, seen)
		}
	}
}

func printSandboxLogs(resp *protocol.SandboxLogsResponse, seen map[string]string) {
	order := []string{"container", "x11vnc", "novnc", "chrome", "agent"}
	keys := make([]string, 0, len(resp.Logs))
	inOrder := make(map[string]bool)
	for _, k := range order {
		if _, ok := resp.Logs[k]; ok {
			keys = append(keys, k)
			inOrder[k] = true
		}
	}
	var extra []string
	for k := range resp.Logs {
		if !inOrder[k] {
			extra = append(extra, k)
		}
	}
	sort.Strings(extra)
	keys = append(keys, extra...)

	multi := len(keys) > 1
	for _, k := range keys {
		cur := resp.Logs[k]
		prev := seen[k]
		if cur == prev {
			continue
		}
		delta := cur
		if prev != "" && strings.HasPrefix(cur, prev) {
			delta = cur[len(prev):]
		}
		seen[k] = cur
		if strings.TrimSpace(delta) == "" {
			continue
		}
		if multi {
			fmt.Printf("==> %s <==\n", k)
		}
		fmt.Print(delta)
		if !strings.HasSuffix(delta, "\n") {
			fmt.Println()
		}
	}
}

func cmdDoctor(ctx context.Context, args []string) error {
	fs := flag.NewFlagSet("doctor", flag.ExitOnError)
	asJSON := fs.Bool("json", false, "output raw JSON")
	if err := fs.Parse(reorderFlags(args, map[string]bool{"json": true})); err != nil {
		return err
	}

	tc, srv, err := connectActive()
	if err != nil {
		return fmt.Errorf("cannot reach active yassd server: %w", err)
	}
	defer tc.Close()

	report, err := tc.Doctor(ctx)
	if err != nil {
		return err
	}
	if *asJSON {
		enc := json.NewEncoder(os.Stdout)
		enc.SetIndent("", "  ")
		return enc.Encode(report)
	}

	fmt.Printf("yass doctor — server %s (%s) · yassd %s · runtime %s\n\n",
		srv.Name, srv.Host, report.ServerVersion, report.Runtime)
	fmt.Printf("  ✓ %-18s connected to %s\n", "tunnel", srv.Name)

	for _, c := range report.Checks {
		icon := "✓"
		switch c.Status {
		case "warn":
			icon = "!"
		case "fail":
			icon = "✗"
		}
		fmt.Printf("  %s %-18s %s\n", icon, c.Name, c.Detail)
		if c.Hint != "" {
			fmt.Printf("    %-18s → %s\n", "", c.Hint)
		}
	}

	if !report.OK {
		return fmt.Errorf("one or more health checks failed")
	}
	return nil
}

func cmdTop(ctx context.Context, args []string) error {
	fs := flag.NewFlagSet("top", flag.ExitOnError)
	once := fs.Bool("once", false, "print a single snapshot and exit")
	interval := fs.Duration("interval", 2*time.Second, "refresh interval")
	asJSON := fs.Bool("json", false, "output raw JSON snapshot and exit")
	if err := fs.Parse(reorderFlags(args, map[string]bool{"once": true, "json": true})); err != nil {
		return err
	}
	if *interval < 500*time.Millisecond {
		*interval = 500 * time.Millisecond
	}

	tc, srv, err := connectActive()
	if err != nil {
		return err
	}
	defer tc.Close()

	isTTY := term.IsTerminal(int(os.Stdout.Fd()))
	if *once || *asJSON || !isTTY {
		st, err := tc.Stats(ctx)
		if err != nil {
			return err
		}
		if *asJSON {
			enc := json.NewEncoder(os.Stdout)
			enc.SetIndent("", "  ")
			return enc.Encode(st)
		}
		renderTopTable(srv.Name, st)
		return nil
	}

	sigCtx, stop := signal.NotifyContext(ctx, syscall.SIGINT, syscall.SIGTERM)
	defer stop()

	ticker := time.NewTicker(*interval)
	defer ticker.Stop()

	for {
		st, err := tc.Stats(sigCtx)
		if err != nil {
			if sigCtx.Err() != nil {
				return nil
			}
			return err
		}
		fmt.Print("\033[H\033[2J")
		renderTopTable(srv.Name, st)
		fmt.Printf("\nRefreshing every %s (Ctrl+C to quit)\n", *interval)

		select {
		case <-sigCtx.Done():
			return nil
		case <-ticker.C:
		}
	}
}

func renderTopTable(serverName string, st *protocol.StatsResponse) {
	running := 0
	for _, s := range st.Sandboxes {
		if s.Status == "running" {
			running++
		}
	}
	fmt.Printf("yass top — %s (%s) · %d vCPU · %d/%d MB RAM free · %d GB disk free · %d/%d running · %s\n\n",
		serverName, st.Host.Hostname, st.Host.CPUs, st.Host.MemoryAvailableMB, st.Host.MemoryTotalMB,
		st.Host.DiskFreeGB, running, len(st.Sandboxes), st.Timestamp.Local().Format("15:04:05"))

	if len(st.Sandboxes) == 0 {
		fmt.Println("No sandboxes yet. Run `yass new` to create one.")
		return
	}

	tw := tabwriter.NewWriter(os.Stdout, 0, 4, 2, ' ', 0)
	fmt.Fprintln(tw, "ID\tNAME\tSTATUS\tCPU%\tMEMORY\tMEM%\tPIDS\tNET I/O\tUPTIME")
	for _, s := range st.Sandboxes {
		if s.Status != "running" {
			fmt.Fprintf(tw, "%s\t%s\t%s\t-\t- / %.0fMB\t-\t-\t-\t-\n",
				s.SandboxID, s.Name, s.Status, s.MemoryLimitMB)
			continue
		}
		fmt.Fprintf(tw, "%s\t%s\t%s\t%.1f%%\t%.1f / %.0fMB\t%.1f%%\t%d\t%s / %s\t%s\n",
			s.SandboxID, s.Name, s.Status, s.CPUPercent,
			s.MemoryUsageMB, s.MemoryLimitMB, s.MemoryPercent,
			s.PIDs, formatBytes(s.NetRxBytes), formatBytes(s.NetTxBytes),
			formatDurationShort(time.Duration(s.UptimeSeconds)*time.Second))
	}
	_ = tw.Flush()
}

func formatBytes(b uint64) string {
	const (
		kib = 1024
		mib = 1024 * kib
		gib = 1024 * mib
	)
	switch {
	case b >= gib:
		return fmt.Sprintf("%.1fGiB", float64(b)/float64(gib))
	case b >= mib:
		return fmt.Sprintf("%.1fMiB", float64(b)/float64(mib))
	case b >= kib:
		return fmt.Sprintf("%.1fKiB", float64(b)/float64(kib))
	default:
		return fmt.Sprintf("%dB", b)
	}
}

func formatDurationShort(d time.Duration) string {
	if d < time.Minute {
		return fmt.Sprintf("%ds", int(d.Seconds()))
	}
	if d < time.Hour {
		return fmt.Sprintf("%dm%ds", int(d.Minutes()), int(d.Seconds())%60)
	}
	hours := int(d.Hours())
	if hours < 24 {
		return fmt.Sprintf("%dh%dm", hours, int(d.Minutes())%60)
	}
	return fmt.Sprintf("%dd%dh", hours/24, hours%24)
}

func nonEmpty(s, fallback string) string {
	if strings.TrimSpace(s) == "" {
		return fallback
	}
	return s
}

func quietOnSignal(ctx context.Context, err error) error {
	if err != nil && ctx.Err() != nil {
		return nil
	}
	return err
}
