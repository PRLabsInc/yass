package api

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"net"
	"net/http"
	"os"
	"os/exec"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/PRLabsInc/yass/internal/hostinfo"
	"github.com/PRLabsInc/yass/internal/protocol"
	"github.com/PRLabsInc/yass/internal/runtime"
	"github.com/PRLabsInc/yass/internal/store"
	"github.com/PRLabsInc/yass/internal/version"
)

const inspectProbeScript = `
echo "---LO---"
if command -v ip >/dev/null 2>&1; then
  ip -o addr show lo 2>/dev/null | grep -q '127\.0\.0\.1' && echo up || echo down
elif grep -q '^ *lo:' /proc/net/dev 2>/dev/null; then
  echo up
else
  echo down
fi
echo "---PS---"
ps -eo pid=,user=,%cpu=,%mem=,args= --sort=-%cpu 2>/dev/null | head -n 20 || ps aux 2>/dev/null | tail -n +2 | head -n 20 || true
echo "---BROWSER---"
pgrep -x Xvfb >/dev/null 2>&1 && echo "xvfb=1" || echo "xvfb=0"
pgrep -x x11vnc >/dev/null 2>&1 && echo "x11vnc=1" || echo "x11vnc=0"
`

func (s *Server) handleInspectSandbox(w http.ResponseWriter, r *http.Request) {
	sb, err := s.store.GetSandbox(r.Context(), r.PathValue("id"))
	if errors.Is(err, store.ErrNotFound) {
		writeJSON(w, http.StatusNotFound, protocol.ErrorResponse{Error: "sandbox not found", Code: "not_found"})
		return
	}
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, protocol.ErrorResponse{Error: err.Error()})
		return
	}

	running := s.backend.IsRunning(r.Context(), sb.ID)
	resp := protocol.SandboxInspectResponse{
		Sandbox:      *sb,
		Running:      running,
		RecentEvents: s.recentEventsFor(sb.ID, 20),
	}

	if dp, ok := s.backend.(runtime.DiagnosticsProvider); ok {
		resp.RuntimeDetail, resp.Network = dp.RuntimeInfo(r.Context(), sb.ID)
	} else {
		resp.RuntimeDetail = s.backend.Name()
	}

	if running {
		if ip, err := s.backend.IP(r.Context(), sb.ID); err == nil {
			resp.IP = ip
		}
		if ports, err := s.backend.ListeningPorts(r.Context(), sb.ID); err == nil {
			resp.ListeningPorts = ports
		}
		if sp, ok := s.backend.(runtime.StatsProvider); ok {
			if st, err := sp.Stats(r.Context(), sb.ID); err == nil && st != nil {
				enrichStats(st, sb)
				resp.Stats = st
			}
		}

		if res, err := s.backend.Exec(r.Context(), sb.ID, protocol.ExecRequest{
			Command:        inspectProbeScript,
			TimeoutSeconds: 10,
		}); err == nil && res != nil {
			hasLo, procs, browserProcs := parseInspectProbe(res.Stdout)
			resp.HasLoopback = hasLo
			resp.Processes = procs

			has6080 := containsInt(resp.ListeningPorts, 6080)
			has9222 := containsInt(resp.ListeningPorts, 9222)
			if sb.Browser || has6080 || has9222 || browserProcs["xvfb"] || browserProcs["x11vnc"] {
				resp.BrowserServices = map[string]bool{
					"xvfb":       browserProcs["xvfb"],
					"x11vnc":     browserProcs["x11vnc"],
					"novnc_6080": has6080,
					"cdp_9222":   has9222,
				}
			}
		}
	}

	writeJSON(w, http.StatusOK, resp)
}

func (s *Server) handleSandboxLogs(w http.ResponseWriter, r *http.Request) {
	sb, err := s.store.GetSandbox(r.Context(), r.PathValue("id"))
	if errors.Is(err, store.ErrNotFound) {
		writeJSON(w, http.StatusNotFound, protocol.ErrorResponse{Error: "sandbox not found", Code: "not_found"})
		return
	}
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, protocol.ErrorResponse{Error: err.Error()})
		return
	}

	source := strings.ToLower(strings.TrimSpace(r.URL.Query().Get("source")))
	if source == "" {
		source = "all"
	}
	switch source {
	case "all", "container", "browser", "agent":
	default:
		writeJSON(w, http.StatusBadRequest, protocol.ErrorResponse{Error: "invalid source: must be all, container, browser, or agent"})
		return
	}
	tail := parseIntQuery(r, "tail", 100, 1, 2000)

	logs := make(map[string]string)

	if source == "all" || source == "container" {
		if lp, ok := s.backend.(runtime.LogsProvider); ok {
			if out, err := lp.Logs(r.Context(), sb.ID, tail); err == nil {
				if strings.TrimSpace(out) != "" || source == "container" {
					logs["container"] = out
				}
			}
		}
	}

	running := s.backend.IsRunning(r.Context(), sb.ID)
	wantBrowser := source == "browser" || (source == "all" && sb.Browser)
	wantAgent := source == "agent" || source == "all"

	if running && (wantBrowser || wantAgent) {
		var files []struct{ key, path string }
		if wantBrowser {
			files = append(files,
				struct{ key, path string }{"x11vnc", "/tmp/yass-x11vnc.log"},
				struct{ key, path string }{"novnc", "/tmp/yass-novnc.log"},
				struct{ key, path string }{"chrome", "/tmp/yass-chrome.log"},
			)
		}
		if wantAgent {
			files = append(files, struct{ key, path string }{"agent", "/tmp/yass-agent.log"})
		}

		var script strings.Builder
		for _, f := range files {
			fmt.Fprintf(&script, "if [ -f %s ]; then echo '---YASSLOG:%s---'; tail -n %d %s 2>/dev/null; fi\n", f.path, f.key, tail, f.path)
		}
		if res, err := s.backend.Exec(r.Context(), sb.ID, protocol.ExecRequest{
			Command:        script.String(),
			TimeoutSeconds: 10,
		}); err == nil && res != nil {
			for k, v := range parseLogSections(res.Stdout) {
				logs[k] = v
			}
		}
	}

	writeJSON(w, http.StatusOK, protocol.SandboxLogsResponse{
		SandboxID: sb.ID,
		Name:      sb.Name,
		Source:    source,
		Logs:      logs,
	})
}

func (s *Server) handleStats(w http.ResponseWriter, r *http.Request) {
	sandboxes, err := s.store.ListSandboxes(r.Context())
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, protocol.ErrorResponse{Error: err.Error()})
		return
	}

	statsList := make([]protocol.SandboxStats, len(sandboxes))
	sp, hasStats := s.backend.(runtime.StatsProvider)

	var wg sync.WaitGroup
	sem := make(chan struct{}, 8)

	for i, sb := range sandboxes {
		sb := sb
		i := i
		base := protocol.SandboxStats{
			SandboxID:     sb.ID,
			Name:          sb.Name,
			Status:        sb.Status,
			Runtime:       sb.Runtime,
			MemoryLimitMB: float64(sb.MemoryMB),
		}
		if sb.Status == "running" {
			base.UptimeSeconds = int64(time.Since(sb.UpdatedAt).Seconds())
			if base.UptimeSeconds < 0 {
				base.UptimeSeconds = 0
			}
		}
		statsList[i] = base

		if !hasStats || sb.Status != "running" {
			continue
		}

		wg.Add(1)
		sem <- struct{}{}
		go func() {
			defer wg.Done()
			defer func() { <-sem }()
			if st, err := sp.Stats(r.Context(), sb.ID); err == nil && st != nil {
				enrichStats(st, &sb)
				statsList[i] = *st
			}
		}()
	}
	wg.Wait()

	writeJSON(w, http.StatusOK, protocol.StatsResponse{
		Timestamp: time.Now().UTC(),
		Host:      hostinfo.Detect(s.dataDir),
		Sandboxes: statsList,
	})
}

func (s *Server) handleDoctor(w http.ResponseWriter, r *http.Request) {
	caps := hostinfo.Detect(s.dataDir)
	var checks []protocol.DoctorCheck

	// 1. Host resources
	if caps.DiskFreeGB > 0 && caps.DiskFreeGB < 2 {
		checks = append(checks, protocol.DoctorCheck{
			Name:   "host_disk",
			Status: "warn",
			Detail: fmt.Sprintf("low disk space: %d GB free", caps.DiskFreeGB),
			Hint:   "Remove unused sandboxes (`yass rm`) or snapshots (`yass snapshot rm`) to free disk space.",
		})
	} else {
		checks = append(checks, protocol.DoctorCheck{
			Name:   "host_disk",
			Status: "ok",
			Detail: fmt.Sprintf("%d GB disk free, %d/%d MB RAM available (%d vCPU)", caps.DiskFreeGB, caps.MemoryAvailableMB, caps.MemoryTotalMB, caps.CPUs),
		})
	}

	if caps.MemoryAvailableMB > 0 && caps.MemoryAvailableMB < 512 {
		checks = append(checks, protocol.DoctorCheck{
			Name:   "host_memory",
			Status: "warn",
			Detail: fmt.Sprintf("low available RAM: %d MB free", caps.MemoryAvailableMB),
			Hint:   "Stop idle sandboxes (`yass stop`) to free memory.",
		})
	}

	// 2. Backend / runtime diagnostics (gVisor wrapper, CNI loopback, CLI health)
	if dp, ok := s.backend.(runtime.DiagnosticsProvider); ok {
		checks = append(checks, dp.Diagnose(r.Context(), s.dataDir)...)
	} else {
		checks = append(checks, protocol.DoctorCheck{
			Name:   "runtime",
			Status: "ok",
			Detail: fmt.Sprintf("active backend: %s", s.backend.Name()),
		})
	}

	// 3. AI / Secret proxy reachability on :7743
	conn, err := net.DialTimeout("tcp", "127.0.0.1:7743", 500*time.Millisecond)
	if err != nil {
		checks = append(checks, protocol.DoctorCheck{
			Name:   "ai_proxy",
			Status: "warn",
			Detail: "AI/secret proxy not reachable on 127.0.0.1:7743",
			Hint:   "Check `yass logs --daemon` if AI calls or secret injection fail inside sandboxes.",
		})
	} else {
		_ = conn.Close()
		checks = append(checks, protocol.DoctorCheck{
			Name:   "ai_proxy",
			Status: "ok",
			Detail: "AI/secret proxy listening on 127.0.0.1:7743",
		})
	}

	// 4. Snapshots inventory
	if snaps, err := s.store.ListSnapshots(r.Context()); err == nil {
		if len(snaps) == 0 {
			checks = append(checks, protocol.DoctorCheck{
				Name:   "snapshots",
				Status: "ok",
				Detail: "no warm snapshots yet (run `yass setup` or `yass setup --browser` for fast warm starts)",
			})
		} else {
			names := make([]string, 0, len(snaps))
			for _, sn := range snaps {
				names = append(names, sn.Name)
			}
			sort.Strings(names)
			checks = append(checks, protocol.DoctorCheck{
				Name:   "snapshots",
				Status: "ok",
				Detail: fmt.Sprintf("%d saved snapshot(s): %s", len(snaps), strings.Join(names, ", ")),
			})
		}
	}

	ok := true
	for _, c := range checks {
		if c.Status == "fail" {
			ok = false
			break
		}
	}

	writeJSON(w, http.StatusOK, protocol.DoctorResponse{
		OK:            ok,
		ServerVersion: version.Version,
		Runtime:       s.backend.Name(),
		Checks:        checks,
	})
}

func (s *Server) handleDaemonLogs(w http.ResponseWriter, r *http.Request) {
	tail := parseIntQuery(r, "tail", 100, 1, 2000)
	follow := r.URL.Query().Get("follow") == "1" || strings.EqualFold(r.URL.Query().Get("follow"), "true")

	source, cmd := daemonLogCommand(r.Context(), tail, follow)
	if cmd == nil {
		if follow {
			http.Error(w, "daemon logs unavailable (neither journalctl nor /var/log/yassd.log found)", http.StatusNotFound)
			return
		}
		writeJSON(w, http.StatusNotFound, protocol.ErrorResponse{
			Error: "daemon logs unavailable (neither journalctl nor /var/log/yassd.log found)",
			Code:  "not_found",
		})
		return
	}

	if !follow {
		out, err := cmd.CombinedOutput()
		if err != nil && len(out) == 0 {
			writeJSON(w, http.StatusInternalServerError, protocol.ErrorResponse{Error: fmt.Sprintf("read daemon logs (%s): %v", source, err)})
			return
		}
		writeJSON(w, http.StatusOK, map[string]string{
			"source": source,
			"lines":  string(out),
		})
		return
	}

	flusher, ok := w.(http.Flusher)
	if !ok {
		http.Error(w, "streaming unsupported", http.StatusInternalServerError)
		return
	}
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}
	cmd.Stderr = cmd.Stdout
	if err := cmd.Start(); err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}
	defer func() {
		if cmd.Process != nil {
			_ = cmd.Process.Kill()
		}
		_ = cmd.Wait()
	}()

	w.Header().Set("Content-Type", "text/plain; charset=utf-8")
	w.Header().Set("Cache-Control", "no-cache")
	w.Header().Set("X-Log-Source", source)
	w.WriteHeader(http.StatusOK)
	flusher.Flush()

	sc := bufio.NewScanner(stdout)
	sc.Buffer(make([]byte, 0, 64*1024), 1024*1024)
	for sc.Scan() {
		if _, err := fmt.Fprintln(w, sc.Text()); err != nil {
			return
		}
		flusher.Flush()
	}
}

func daemonLogCommand(ctx context.Context, tail int, follow bool) (string, *exec.Cmd) {
	if p, err := exec.LookPath("journalctl"); err == nil {
		args := []string{"-u", "yassd", "-n", strconv.Itoa(tail), "--no-pager"}
		if follow {
			args = append(args, "-f")
		}
		return "journalctl", exec.CommandContext(ctx, p, args...)
	}
	for _, path := range []string{"/var/log/yassd.log", "/tmp/yassd.log"} {
		if _, err := os.Stat(path); err == nil {
			args := []string{"-n", strconv.Itoa(tail)}
			if follow {
				args = append(args, "-f")
			}
			args = append(args, path)
			return path, exec.CommandContext(ctx, "tail", args...)
		}
	}
	return "", nil
}

func enrichStats(st *protocol.SandboxStats, sb *protocol.Sandbox) {
	st.SandboxID = sb.ID
	st.Name = sb.Name
	st.Status = sb.Status
	st.Runtime = sb.Runtime
	if st.MemoryLimitMB <= 0 && sb.MemoryMB > 0 {
		st.MemoryLimitMB = float64(sb.MemoryMB)
	}
	if st.MemoryPercent <= 0 && st.MemoryLimitMB > 0 && st.MemoryUsageMB > 0 {
		st.MemoryPercent = (st.MemoryUsageMB / st.MemoryLimitMB) * 100
	}
	if sb.Status == "running" {
		st.UptimeSeconds = int64(time.Since(sb.UpdatedAt).Seconds())
		if st.UptimeSeconds < 0 {
			st.UptimeSeconds = 0
		}
	}
}

func parseInspectProbe(out string) (hasLoopback bool, procs []protocol.SandboxProcess, browserProcs map[string]bool) {
	browserProcs = make(map[string]bool)
	section := ""
	for _, rawLine := range strings.Split(out, "\n") {
		line := strings.TrimSpace(rawLine)
		switch line {
		case "---LO---":
			section = "lo"
			continue
		case "---PS---":
			section = "ps"
			continue
		case "---BROWSER---":
			section = "browser"
			continue
		}
		if line == "" {
			continue
		}
		switch section {
		case "lo":
			if line == "up" {
				hasLoopback = true
			}
		case "ps":
			fields := strings.Fields(line)
			if len(fields) < 5 {
				continue
			}
			pid, err := strconv.Atoi(fields[0])
			if err != nil {
				// `ps aux` format has USER PID %CPU %MEM ...
				if len(fields) >= 11 {
					if pid2, err2 := strconv.Atoi(fields[1]); err2 == nil {
						procs = append(procs, protocol.SandboxProcess{
							PID:     pid2,
							User:    fields[0],
							CPU:     fields[2],
							Mem:     fields[3],
							Command: strings.Join(fields[10:], " "),
						})
					}
				}
				continue
			}
			procs = append(procs, protocol.SandboxProcess{
				PID:     pid,
				User:    fields[1],
				CPU:     fields[2],
				Mem:     fields[3],
				Command: strings.Join(fields[4:], " "),
			})
		case "browser":
			k, v, ok := strings.Cut(line, "=")
			if ok {
				browserProcs[strings.TrimSpace(k)] = strings.TrimSpace(v) == "1"
			}
		}
	}
	return hasLoopback, procs, browserProcs
}

func parseLogSections(out string) map[string]string {
	sections := make(map[string]string)
	var curKey string
	var curBuf strings.Builder
	flush := func() {
		if curKey != "" {
			sections[curKey] = curBuf.String()
			curBuf.Reset()
		}
	}
	for _, line := range strings.Split(out, "\n") {
		trimmed := strings.TrimSpace(line)
		if strings.HasPrefix(trimmed, "---YASSLOG:") && strings.HasSuffix(trimmed, "---") {
			flush()
			curKey = strings.TrimSuffix(strings.TrimPrefix(trimmed, "---YASSLOG:"), "---")
			continue
		}
		if curKey != "" {
			curBuf.WriteString(line)
			curBuf.WriteByte('\n')
		}
	}
	flush()
	return sections
}

func parseIntQuery(r *http.Request, key string, def, minVal, maxVal int) int {
	raw := strings.TrimSpace(r.URL.Query().Get(key))
	if raw == "" {
		return def
	}
	n, err := strconv.Atoi(raw)
	if err != nil {
		return def
	}
	if n < minVal {
		return minVal
	}
	if n > maxVal {
		return maxVal
	}
	return n
}

func containsInt(slice []int, target int) bool {
	for _, v := range slice {
		if v == target {
			return true
		}
	}
	return false
}
