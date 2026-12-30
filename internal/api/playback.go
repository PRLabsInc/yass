package api

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"os"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/PRLabsInc/yass/internal/protocol"
	"github.com/PRLabsInc/yass/internal/runtime"
	"github.com/PRLabsInc/yass/internal/store"
	"github.com/PRLabsInc/yass/internal/version"
)

const (
	PlaybackMarker          = "yass-playback-v1"
	PlaybackGitDir          = "/var/lib/yass/playback.git"
	playbackDefaultInterval = 15 * time.Second
	playbackCheckpointLimit = 200 * time.Second
	playbackCheckpointExec  = 180
	playbackReconcileAfter  = 2 * time.Minute
	playbackInstallRetry    = 10 * time.Minute
	playbackInstallLimit    = 2 * time.Minute
	PlaybackWatchBin        = "/var/lib/yass/bin/yass-watch"
	PlaybackWatchDir        = "/var/lib/yass/watch"
	playbackBookkeepLimit   = 10 * time.Second
	playbackMaxFiles        = 1000
	playbackMaxNetFiles     = 500
	playbackMaxBlameBytes   = 2 * 1024 * 1024
	playbackMaxPathBytes    = 4096
	playbackOutputMarker    = "\n[... %d bytes cut by yass playback ...]\n"
	playbackOffReason       = "recording is off (yassd was started with --playback=false)"
	playbackIdleReason      = "no command has run in this sandbox since recording started"
	playbackNoGitReason     = "git is not installed in the sandbox"
	playbackRestartReason   = "yassd stopped before the command finished"
)

var (
	playbackHashRe = regexp.MustCompile(`^[0-9a-f]{7,64}$`)
	playbackFullRe = regexp.MustCompile(`^[0-9a-f]{40}([0-9a-f]{24})?$`)
)

type playbackRecorder struct {
	mu       sync.Mutex
	off      bool
	shutdown context.Context
	interval time.Duration
	ticker   func() (<-chan time.Time, func())
	gitDir   string
	workDir  string
	watch    bool
	boxes    map[string]*playbackBox

	scanBudget time.Duration
}

func playbackWatchTag(v string) string {
	var b strings.Builder
	for _, r := range v {
		switch {
		case r >= 'a' && r <= 'z', r >= 'A' && r <= 'Z', r >= '0' && r <= '9', r == '.', r == '-':
			b.WriteRune(r)
		default:
			b.WriteByte('_')
		}
	}
	if b.Len() == 0 {
		return "dev"
	}
	return b.String()
}

type playbackBox struct {
	work      sync.Mutex
	mu        sync.Mutex
	active    map[int]bool
	loaded    bool
	state     store.PlaybackState
	scanned   bool
	watching  bool
	lastSeq   int
	installAt time.Time
	timer     *time.Timer
	netStale  bool
}

func (b *playbackBox) setNetStale(stale bool) {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.netStale = stale
}

func (b *playbackBox) isNetStale() bool {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.netStale
}

func (b *playbackBox) needScan() bool {
	b.mu.Lock()
	defer b.mu.Unlock()
	return !b.scanned
}

func (b *playbackBox) setScanned(ok, watching bool) {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.scanned = ok
	b.watching = ok && watching
}

func (b *playbackBox) claimInstall(now time.Time) bool {
	b.mu.Lock()
	defer b.mu.Unlock()
	if !b.installAt.IsZero() && now.Sub(b.installAt) < playbackInstallRetry {
		return false
	}
	b.installAt = now
	return true
}

func (b *playbackBox) arm(seq int, after time.Duration, run func()) {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.lastSeq = seq
	if b.timer != nil {
		b.timer.Stop()
		b.timer = nil
	}
	if b.watching && after > 0 {
		b.timer = time.AfterFunc(after, run)
	}
}

func (b *playbackBox) disarm() {
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.timer != nil {
		b.timer.Stop()
		b.timer = nil
	}
}

func (b *playbackBox) snapshot(seq int) (store.PlaybackState, []int) {
	b.mu.Lock()
	defer b.mu.Unlock()
	others := make([]int, 0, len(b.active))
	for other := range b.active {
		if other != seq {
			others = append(others, other)
		}
	}
	sort.Ints(others)
	return b.state, others
}

func (b *playbackBox) setState(state store.PlaybackState) {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.state = state
}

func (b *playbackBox) setActive(seq int, active bool) {
	b.mu.Lock()
	defer b.mu.Unlock()
	if active {
		b.active[seq] = true
		return
	}
	delete(b.active, seq)
}

type playbackSettings struct {
	off       bool
	shutdown  context.Context
	ticker    func() (<-chan time.Time, func())
	gitDir    string
	workDir   string
	watchBin  string
	watchDir  string
	reconcile time.Duration
}

func (s *Server) ConfigurePlayback(shutdown context.Context, enabled bool) {
	s.playback.mu.Lock()
	defer s.playback.mu.Unlock()
	s.playback.shutdown = shutdown
	s.playback.off = !enabled
	_, canPut := s.backend.(runtime.FilePutter)
	s.playback.watch = enabled && canPut
}

func (p *playbackRecorder) settings() playbackSettings {
	p.mu.Lock()
	defer p.mu.Unlock()
	out := playbackSettings{off: p.off, shutdown: p.shutdown, ticker: p.ticker, gitDir: p.gitDir, workDir: p.workDir}
	if out.gitDir == "" {
		out.gitDir = PlaybackGitDir
	}
	if p.watch {
		tag := playbackWatchTag(version.Version)
		out.watchBin = PlaybackWatchBin + "-" + tag
		out.watchDir = PlaybackWatchDir + "-" + tag
		out.reconcile = playbackReconcileAfter
	}
	if out.ticker == nil {
		interval := p.interval
		if interval <= 0 {
			interval = playbackDefaultInterval
		}
		out.ticker = func() (<-chan time.Time, func()) {
			t := time.NewTicker(interval)
			return t.C, t.Stop
		}
	}
	return out
}

func (p *playbackRecorder) forget(sandboxID string) {
	p.mu.Lock()
	box := p.boxes[sandboxID]
	delete(p.boxes, sandboxID)
	p.mu.Unlock()
	if box != nil {
		box.disarm()
	}
}

func (p *playbackRecorder) current(sandboxID string, box *playbackBox) bool {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.boxes[sandboxID] == box
}

func (s *Server) playbackBox(ctx context.Context, sandboxID string) *playbackBox {
	s.playback.mu.Lock()
	if s.playback.boxes == nil {
		s.playback.boxes = make(map[string]*playbackBox)
	}
	box, ok := s.playback.boxes[sandboxID]
	if !ok {
		box = &playbackBox{active: make(map[int]bool)}
		s.playback.boxes[sandboxID] = box
	}
	s.playback.mu.Unlock()

	box.mu.Lock()
	defer box.mu.Unlock()
	if !box.loaded && len(box.active) == 0 {
		cutErr := s.store.CutUnfinishedPlaybackSteps(ctx, sandboxID, playbackRestartReason)
		st, err := s.store.GetPlaybackState(ctx, sandboxID)
		if bad := errors.Join(cutErr, err); bad != nil {
			s.logger.Warn("playback: could not load state", "sandbox", sandboxID, "err", bad)
			return box
		}
		box.state = st
		box.loaded = true
		box.netStale = st.FilesOmitted > 0
	}
	return box
}

func playbackCutReason(ctx context.Context, shutdown context.Context) string {
	if shutdown != nil && shutdown.Err() != nil {
		return "yassd was shutting down"
	}
	if ctx.Err() != nil {
		return "the request was cancelled"
	}
	return ""
}

func playbackCutError(reason string) error {
	return fmt.Errorf("exec was cut off before the command finished: %s", reason)
}

func (s *Server) playbackExec(ctx context.Context, sb *protocol.Sandbox, req protocol.ExecRequest) (*protocol.ExecResponse, error) {
	return s.playbackRun(ctx, sb, req.Command, func(ctx context.Context) (*protocol.ExecResponse, error) {
		return s.backend.Exec(ctx, sb.ID, req)
	})
}

func (s *Server) playbackRun(ctx context.Context, sb *protocol.Sandbox, command string, run func(context.Context) (*protocol.ExecResponse, error)) (*protocol.ExecResponse, error) {
	cfg := s.playback.settings()
	if cfg.off {
		res, err := run(ctx)
		if reason := playbackCutReason(ctx, cfg.shutdown); reason != "" {
			return nil, playbackCutError(reason)
		}
		return res, err
	}

	bg := context.WithoutCancel(ctx)
	box := s.playbackBox(bg, sb.ID)
	started := time.Now().UTC()

	box.work.Lock()
	seq, recordErr := s.playbackBegin(bg, sb.ID, command, started)
	if recordErr != nil {
		s.logger.Warn("playback: could not record step", "sandbox", sb.ID, "err", recordErr)
	} else {
		box.setActive(seq, true)
		s.playbackCheckpoint(bg, cfg, box, sb, seq, protocol.PlaybackKindOutside)
	}
	box.work.Unlock()

	if recordErr != nil {
		res, err := run(ctx)
		if reason := playbackCutReason(ctx, cfg.shutdown); reason != "" {
			return nil, playbackCutError(reason)
		}
		return res, err
	}

	ticks, stopTicks := cfg.ticker()
	stop := make(chan struct{})
	done := make(chan struct{})
	go func() {
		defer close(done)
		for {
			select {
			case <-stop:
				return
			case _, ok := <-ticks:
				if !ok {
					return
				}
				box.work.Lock()
				s.playbackCheckpoint(bg, cfg, box, sb, seq, protocol.PlaybackKindDuring)
				box.work.Unlock()
			}
		}
	}()

	res, err := run(ctx)
	duration := time.Since(started).Milliseconds()
	close(stop)
	<-done
	stopTicks()

	reason := playbackCutReason(ctx, cfg.shutdown)
	step := protocol.PlaybackStep{Seq: seq, StartedAt: started, DurationMS: duration, Command: command}
	if res != nil {
		var cutOut, cutErr bool
		step.Stdout, cutOut = playbackCapOutput(res.Stdout)
		step.Stderr, cutErr = playbackCapOutput(res.Stderr)
		step.Truncated = cutOut || cutErr
	}
	switch {
	case reason != "":
		step.Status = protocol.PlaybackStatusCut
		step.ExitCode = -1
		step.Error = reason
	case err != nil:
		step.Status = protocol.PlaybackStatusError
		step.ExitCode = -1
		step.Error = err.Error()
	case res == nil:
		step.Status = protocol.PlaybackStatusError
		step.ExitCode = -1
		step.Error = "the runtime returned no result"
	case res.ExitCode != 0:
		step.Status = protocol.PlaybackStatusFailed
		step.ExitCode = res.ExitCode
	default:
		step.Status = protocol.PlaybackStatusOK
	}

	box.work.Lock()
	s.playbackFinish(bg, sb.ID, step)
	box.setActive(seq, false)
	s.playbackCheckpoint(bg, cfg, box, sb, seq, protocol.PlaybackKindStep)
	box.work.Unlock()
	box.arm(seq, cfg.reconcile, func() { s.playbackReconcile(cfg, box, sb) })

	if reason != "" {
		return nil, playbackCutError(reason)
	}
	return res, err
}

func (s *Server) playbackBegin(ctx context.Context, sandboxID, command string, started time.Time) (int, error) {
	ctx, cancel := context.WithTimeout(ctx, playbackBookkeepLimit)
	defer cancel()
	seq, err := s.store.BeginPlaybackStep(ctx, sandboxID, command, started)
	if err == nil {
		if merr := s.store.MatchPlaybackProposal(ctx, sandboxID, command); merr != nil {
			s.logger.Warn("playback: could not match a proposed action to its step", "sandbox", sandboxID, "step", seq, "err", merr)
		}
	}
	return seq, err
}

func (s *Server) playbackFinish(ctx context.Context, sandboxID string, step protocol.PlaybackStep) {
	ctx, cancel := context.WithTimeout(ctx, playbackBookkeepLimit)
	defer cancel()
	if err := s.store.FinishPlaybackStep(ctx, sandboxID, step); err != nil {
		s.logger.Warn("playback: could not store step result", "sandbox", sandboxID, "step", step.Seq, "err", err)
	}
}

func playbackCapOutput(text string) (string, bool) {
	if len(text) <= protocol.PlaybackMaxOutputBytes {
		return text, false
	}
	head := protocol.PlaybackMaxOutputBytes / 2
	tail := protocol.PlaybackMaxOutputBytes - head - len(fmt.Sprintf(playbackOutputMarker, len(text)))
	marker := fmt.Sprintf(playbackOutputMarker, len(text)-head-tail)
	return strings.ToValidUTF8(text[:head], "") + marker + strings.ToValidUTF8(text[len(text)-tail:], ""), true
}

func playbackShellQuote(v string) string {
	return "'" + strings.ReplaceAll(v, "'", `'\''`) + "'"
}

func playbackPrelude(gitDir, workDir string) string {
	return "M=" + PlaybackMarker + `
command -v git >/dev/null 2>&1 || { echo "$M nogit"; exit 0; }
export GIT_DIR=` + playbackShellQuote(gitDir) + ` GIT_WORK_TREE=` + playbackShellQuote(workDir) + `
export GIT_CONFIG_GLOBAL=/dev/null GIT_CONFIG_SYSTEM=/dev/null GIT_CONFIG_NOSYSTEM=1 GIT_TERMINAL_PROMPT=0
unset GIT_INDEX_FILE GIT_OBJECT_DIRECTORY GIT_ALTERNATE_OBJECT_DIRECTORIES GIT_NAMESPACE GIT_COMMON_DIR GIT_PREFIX
unset GIT_AUTHOR_NAME GIT_AUTHOR_EMAIL GIT_AUTHOR_DATE GIT_COMMITTER_NAME GIT_COMMITTER_EMAIL GIT_COMMITTER_DATE
g() { git -c user.name=yass -c user.email=playback@yass.invalid -c 'safe.directory=*' -c core.hooksPath=/dev/null -c commit.gpgsign=false -c gc.auto=0 -c core.autocrlf=false -c core.quotePath=false -c advice.addEmbeddedRepo=false "$@"; }
cd "$GIT_WORK_TREE" 2>/dev/null || { echo "$M error the work dir is missing"; exit 0; }
`
}

type playbackScript struct {
	gitDir   string
	workDir  string
	baseline string
	known    string
	force    bool
	watchBin string
	watchDir string
	lazyNet  bool
	netOnly  bool
}

func PlaybackCheckpointScript(gitDir, workDir, baseline string) string {
	return playbackScript{gitDir: gitDir, workDir: workDir, baseline: baseline}.text()
}

func (o playbackScript) text() string {
	if !playbackFullRe.MatchString(o.baseline) {
		o.baseline = ""
	}
	if !playbackFullRe.MatchString(o.known) || o.force {
		o.known = ""
	}
	force := "0"
	if o.force {
		force = "1"
	}
	lazy := "0"
	if o.lazyNet {
		lazy = "1"
	}
	netOnly := "0"
	if o.netOnly {
		netOnly = "1"
	}
	return playbackPrelude(o.gitDir, o.workDir) + `base=` + playbackShellQuote(o.baseline) + `
known=` + playbackShellQuote(o.known) + `
force=` + force + `
lazy=` + lazy + `
netonly=` + netOnly + `
W=` + playbackShellQuote(o.watchBin) + `
WD=` + playbackShellQuote(o.watchDir) + `
bad() {
  if [ -n "$W" ] && [ -x "$W" ]; then "$W" invalidate --dir "$WD" >/dev/null 2>&1; fi
  echo "$M error $1"
  exit 0
}
capz=0
if [ "$(printf 'a\000b\000c\000d\000' | head -z -n 2 2>/dev/null | sed -z -n 'n;p' 2>/dev/null | xargs -0 echo 2>/dev/null)" = b ]; then capz=1; fi
changes() {
  raw=$(mktemp 2>/dev/null) || raw=
  if [ -z "$raw" ]; then
    printf 'total 0\000'
    g diff --raw --numstat -z --no-renames --no-abbrev "$1" "$2" 2>/dev/null
    return
  fi
  g diff --raw -z --no-renames --no-abbrev "$1" "$2" >"$raw" 2>/dev/null
  total=$(tr -cd '\000' <"$raw" | wc -c)
  total=$((total / 2))
  printf 'total %s\000' "$total"
  if [ "$capz" = 1 ] && [ "$total" -gt "$3" ]; then
    head -z -n "$(($3 * 2))" <"$raw"
    head -z -n "$(($3 * 2))" <"$raw" | sed -z -n 'n;p' | GIT_LITERAL_PATHSPECS=1 xargs -0 git -c 'safe.directory=*' -c core.quotePath=false -c core.autocrlf=false diff --numstat -z --no-renames --no-abbrev "$1" "$2" -- 2>/dev/null
  else
    cat "$raw"
    g diff --numstat -z --no-renames --no-abbrev "$1" "$2" 2>/dev/null
  fi
  rm -f "$raw"
}
if [ "$netonly" = 1 ]; then
  new=$(g rev-parse -q --verify HEAD 2>/dev/null) || { echo "$M error no file state yet"; exit 0; }
  echo "$M net $new"
  if [ -n "$base" ]; then changes "$base" "$new" ` + strconv.Itoa(playbackMaxNetFiles) + `; fi
  exit 0
fi
if [ ! -f "$GIT_DIR/HEAD" ]; then
  mkdir -p "$(dirname "$GIT_DIR")" 2>/dev/null
  g init -q >/dev/null 2>&1 || { echo "$M error could not create the playback repository"; exit 0; }
fi
find "$GIT_DIR" -maxdepth 1 -name index.lock -mmin +2 -exec rm -f {} + 2>/dev/null
ws=off
tok=0
if [ -n "$W" ]; then
  if [ -x "$W" ]; then
    if [ "$force" = 1 ]; then "$W" invalidate --dir "$WD" >/dev/null 2>&1; fi
    wr=$("$W" stage --root "$GIT_WORK_TREE" --dir "$WD" --git "$GIT_DIR" 2>/dev/null)
    case "$wr" in
      clean) ws=clean ;;
      staged) ws=staged ;;
      "rescan "*) ws=scan; tok=${wr#rescan } ;;
      *) ws=down
         for od in "$(dirname "$WD")"/watch-*; do
           [ -d "$od" ] && [ "$od" != "$WD" ] && "$W" stop --dir "$od" >/dev/null 2>&1
         done
         for ob in "$(dirname "$W")"/yass-watch-*; do
           [ -f "$ob" ] && [ "$ob" != "$W" ] && rm -f "$ob"
         done
         (nohup "$W" run --root "$GIT_WORK_TREE" --dir "$WD" >/dev/null 2>&1 &) ;;
    esac
  else
    ws=nobin
  fi
fi
if [ "$ws" = clean ] && [ -n "$known" ]; then echo "$M same $known watch:clean"; exit 0; fi
if [ "$ws" != clean ] && [ "$ws" != staged ]; then
find . -mindepth 2 -maxdepth 6 -not -path './.git/*' \( -name node_modules -o -name .git \) -prune -name .git -print 2>/dev/null | while IFS= read -r p; do
  d=${p%/.git}; d=${d#./}
  g check-ignore -q -- "$d" 2>/dev/null && continue
  if g ls-files -s -- "$d" 2>/dev/null | grep -qv '^160000'; then continue; fi
  g update-index --force-remove -- "$d" >/dev/null 2>&1
  esc=$(printf '%s' "$d" | sed 's/[\\&|]/\\&/g')
  (cd "$d" && env -u GIT_DIR -u GIT_WORK_TREE git -c 'safe.directory=*' ls-files -co --exclude-standard -z 2>/dev/null) | tr '\0' '\n' | sed "s|^|$esc/|" | tr '\n' '\0' | g update-index --add -z --stdin >/dev/null 2>&1
done
g add -A --ignore-errors . >/dev/null 2>&1
if [ $? -ge 128 ]; then bad "could not read the work dir into the playback repository"; fi
if [ "$ws" = scan ] && [ "$tok" != 0 ]; then "$W" scanned --dir "$WD" "$tok" >/dev/null 2>&1; fi
fi
if old=$(g rev-parse -q --verify HEAD 2>/dev/null); then
  if g diff --cached --quiet HEAD 2>/dev/null; then echo "$M same $old watch:$ws"; exit 0; fi
else
  old=
fi
tree=$(g write-tree 2>/dev/null) || bad "could not save the file state"
if [ -n "$old" ]; then
  new=$(g commit-tree -p "$old" -m playback "$tree" 2>/dev/null) || bad "could not save the file state"
else
  new=$(g commit-tree -m playback "$tree" 2>/dev/null) || bad "could not save the file state"
fi
g update-ref HEAD "$new" >/dev/null 2>&1 || bad "could not save the file state"
if [ -z "$old" ]; then echo "$M base $new watch:$ws"; exit 0; fi
echo "$M new $new $old watch:$ws"
changes "$old" "$new" ` + strconv.Itoa(playbackMaxFiles) + `
printf '==net\000'
if [ "$lazy" = 1 ]; then printf 'lazy\000'; exit 0; fi
if [ -n "$base" ]; then changes "$base" "$new" ` + strconv.Itoa(playbackMaxNetFiles) + `; fi
exit 0
`
}

func playbackReadPrelude(gitDir, workDir, checkpoint string) string {
	return playbackPrelude(gitDir, workDir) + `[ -f "$GIT_DIR/HEAD" ] || { echo "$M error the sandbox has no playback repository"; exit 0; }
ckpt=` + playbackShellQuote(checkpoint) + `
g cat-file -e "$ckpt^{commit}" 2>/dev/null || { echo "$M error the checkpoint is not in the sandbox's playback repository"; exit 0; }
`
}

func PlaybackDiffScript(gitDir, workDir, checkpoint, parent string) string {
	return playbackReadPrelude(gitDir, workDir, checkpoint) + `parent=` + playbackShellQuote(parent) + `
if [ -z "$parent" ]; then parent=$(g hash-object -t tree /dev/null); fi
echo "$M diff"
g diff --no-color --no-ext-diff --no-textconv --no-renames "$parent" "$ckpt" 2>/dev/null | head -c ` + strconv.Itoa(protocol.PlaybackMaxDiffBytes+1) + `
exit 0
`
}

func PlaybackBlameScript(gitDir, workDir, checkpoint, path string) string {
	return playbackReadPrelude(gitDir, workDir, checkpoint) + `path=` + playbackShellQuote(path) + `
size=$(g cat-file -s "$ckpt:$path" 2>/dev/null) || { echo "$M missing"; exit 0; }
[ "$size" -le ` + strconv.Itoa(playbackMaxBlameBytes) + ` ] || { echo "$M large"; exit 0; }
echo "$M blame"
g blame --porcelain "$ckpt" -- "$path" 2>/dev/null
exit 0
`
}

func playbackSplit(stdout string) (verb string, fields []string, body string, ok bool) {
	rest, found := strings.CutPrefix(stdout, PlaybackMarker+" ")
	if !found {
		_, rest, found = strings.Cut(stdout, "\n"+PlaybackMarker+" ")
	}
	if !found {
		return "", nil, "", false
	}
	line, body, _ := strings.Cut(rest, "\n")
	parts := strings.Fields(line)
	if len(parts) == 0 {
		return "", nil, "", false
	}
	return parts[0], parts[1:], body, true
}

func playbackParseFiles(section string, limit int) ([]protocol.PlaybackFile, int) {
	tokens := strings.Split(section, "\x00")
	index := map[string]int{}
	files := make([]protocol.PlaybackFile, 0)
	get := func(path string) *protocol.PlaybackFile {
		if i, ok := index[path]; ok {
			return &files[i]
		}
		index[path] = len(files)
		files = append(files, protocol.PlaybackFile{Path: path, Status: protocol.PlaybackFileModified})
		return &files[len(files)-1]
	}
	for i := 0; i < len(tokens); i++ {
		tok := tokens[i]
		if tok == "" || (i == 0 && strings.HasPrefix(tok, "total ")) {
			continue
		}
		if tok[0] == ':' {
			if i+1 >= len(tokens) {
				break
			}
			meta := strings.Fields(tok)
			f := get(tokens[i+1])
			i++
			switch meta[len(meta)-1][0] {
			case 'A':
				f.Status = protocol.PlaybackFileAdded
			case 'D':
				f.Status = protocol.PlaybackFileDeleted
			}
			continue
		}
		parts := strings.SplitN(tok, "\t", 3)
		if len(parts) != 3 {
			continue
		}
		f := get(parts[2])
		f.Added, _ = strconv.Atoi(parts[0])
		f.Removed, _ = strconv.Atoi(parts[1])
	}
	total := len(files)
	if n, ok := strings.CutPrefix(tokens[0], "total "); ok {
		if v, err := strconv.Atoi(n); err == nil && v > total {
			total = v
		}
	}
	if len(files) > limit {
		files = files[:limit]
	}
	return files, total - len(files)
}

func (s *Server) playbackWorkDir(cfg playbackSettings, sb *protocol.Sandbox) string {
	if cfg.workDir != "" {
		return cfg.workDir
	}
	if sb.WorkDir != "" {
		return sb.WorkDir
	}
	return "/workspace"
}

func (s *Server) playbackCheckpoint(ctx context.Context, cfg playbackSettings, box *playbackBox, sb *protocol.Sandbox, seq int, kind string) {
	ctx, cancel := context.WithTimeout(ctx, playbackCheckpointLimit)
	defer cancel()

	before, others := box.snapshot(seq)
	state := before
	state.Known = true
	script := playbackScript{
		gitDir:   cfg.gitDir,
		workDir:  s.playbackWorkDir(cfg, sb),
		baseline: state.Baseline,
		known:    state.Head,
		force:    box.needScan() || !before.Known || !before.FileStates || before.Head == "",
		watchBin: cfg.watchBin,
		watchDir: cfg.watchDir,
		lazyNet:  state.FilesOmitted > 0,
	}
	res, err := s.backend.Exec(ctx, sb.ID, protocol.ExecRequest{Command: script.text(), TimeoutSeconds: playbackCheckpointExec})
	verb, fields, body := "", []string(nil), ""
	watch := ""
	switch {
	case err != nil:
		state.FileStates = false
		state.Reason = "the file-state check failed: " + err.Error()
	case res == nil:
		state.FileStates = false
		state.Reason = "the file-state check returned no result"
	default:
		var ok bool
		verb, fields, body, ok = playbackSplit(res.Stdout)
		if n := len(fields); ok && n > 0 && strings.HasPrefix(fields[n-1], "watch:") {
			watch = strings.TrimPrefix(fields[n-1], "watch:")
			fields = fields[:n-1]
		}
		if !ok {
			state.FileStates = false
			state.Reason = "the sandbox did not answer the file-state check"
			if text := strings.TrimSpace(res.Stderr); text != "" {
				state.Reason += ": " + playbackClip(text, 300)
			}
		}
	}

	now := time.Now().UTC()
	var add []store.PlaybackCheckpoint
	head := ""
	if len(fields) > 0 && playbackFullRe.MatchString(fields[0]) {
		head = fields[0]
	}
	switch {
	case verb == "nogit":
		state.FileStates = false
		state.Reason = playbackNoGitReason
	case verb == "error":
		state.FileStates = false
		state.Reason = strings.Join(fields, " ")
	case verb == "same" && head != "":
		state.FileStates = true
		state.Reason = ""
		if state.Baseline == "" {
			state.Baseline = head
			add = append(add, playbackBaseline(head, seq, now))
		}
		state.Head = head
	case verb == "base" && head != "":
		state.FileStates = true
		state.Reason = ""
		state.Baseline = head
		state.Head = head
		state.Files = nil
		state.FilesOmitted = 0
		add = append(add, playbackBaseline(head, seq, now))
	case verb == "new" && head != "" && len(fields) > 1 && playbackFullRe.MatchString(fields[1]):
		state.FileStates = true
		state.Reason = ""
		state.Head = head
		if state.Baseline == "" {
			state.Baseline = head
			add = append(add, playbackBaseline(head, seq, now))
			break
		}
		own, net, _ := strings.Cut(body, "==net\x00")
		cp := store.PlaybackCheckpoint{Parent: fields[1]}
		cp.ID = head
		cp.Step = seq
		cp.Kind = kind
		cp.At = now
		cp.Files, cp.FilesOmitted = playbackParseFiles(own, playbackMaxFiles)
		if kind == protocol.PlaybackKindOutside && len(others) > 0 {
			cp.Kind = protocol.PlaybackKindDuring
			cp.Step = others[0]
			others = others[1:]
		}
		cp.ConcurrentSteps = others
		add = append(add, cp)
		if net == "lazy\x00" {
			box.setNetStale(true)
		} else {
			state.Files, state.FilesOmitted = playbackParseFiles(net, playbackMaxNetFiles)
			box.setNetStale(false)
		}
	case verb != "":
		state.FileStates = false
		state.Reason = "the sandbox gave an unreadable answer to the file-state check"
	}

	changed := len(add) > 0 || !before.Known || state.FileStates != before.FileStates || state.Reason != before.Reason || state.Head != before.Head
	for _, cp := range add {
		if err := s.store.AddPlaybackCheckpoint(ctx, sb.ID, cp); err != nil {
			s.logger.Warn("playback: could not store checkpoint", "sandbox", sb.ID, "err", err)
		}
	}
	if changed {
		if err := s.store.SetPlaybackState(ctx, sb.ID, state); err != nil {
			s.logger.Warn("playback: could not store state", "sandbox", sb.ID, "err", err)
		}
	}
	box.setState(state)
	box.setScanned(state.FileStates && (verb == "same" || verb == "base" || verb == "new"), watch == "clean" || watch == "staged" || watch == "scan")
	if watch == "nobin" && box.claimInstall(now) {
		go s.playbackInstallWatcher(cfg, sb.ID)
	}
}

func (s *Server) playbackRefreshNet(ctx context.Context, cfg playbackSettings, box *playbackBox, sb *protocol.Sandbox) {
	box.work.Lock()
	defer box.work.Unlock()
	if !box.isNetStale() {
		return
	}
	state, _ := box.snapshot(0)
	if !state.FileStates || state.Baseline == "" || state.Head == "" {
		return
	}
	ctx, cancel := context.WithTimeout(ctx, playbackCheckpointLimit)
	defer cancel()
	script := playbackScript{gitDir: cfg.gitDir, workDir: s.playbackWorkDir(cfg, sb), baseline: state.Baseline, netOnly: true}
	res, err := s.backend.Exec(ctx, sb.ID, protocol.ExecRequest{Command: script.text(), TimeoutSeconds: playbackCheckpointExec})
	if err != nil || res == nil {
		return
	}
	verb, fields, body, ok := playbackSplit(res.Stdout)
	if !ok || verb != "net" || len(fields) == 0 || fields[0] != state.Head {
		return
	}
	state.Files, state.FilesOmitted = playbackParseFiles(body, playbackMaxNetFiles)
	if err := s.store.SetPlaybackState(ctx, sb.ID, state); err != nil {
		s.logger.Warn("playback: could not store state", "sandbox", sb.ID, "err", err)
	}
	box.setState(state)
	box.setNetStale(false)
}

func (s *Server) playbackInstallWatcher(cfg playbackSettings, sandboxID string) {
	putter, ok := s.backend.(runtime.FilePutter)
	if !ok || cfg.watchBin == "" {
		return
	}
	parent := cfg.shutdown
	if parent == nil {
		parent = context.Background()
	}
	ctx, cancel := context.WithTimeout(parent, playbackInstallLimit)
	defer cancel()
	self, err := os.Executable()
	if err == nil {
		var f *os.File
		if f, err = os.Open(self); err == nil {
			defer f.Close()
			err = putter.PutFile(ctx, sandboxID, cfg.watchBin, 0o755, f)
		}
	}
	if err != nil {
		s.logger.Warn("playback: could not install the change watcher", "sandbox", sandboxID, "err", err)
	}
}

func (s *Server) playbackReconcile(cfg playbackSettings, box *playbackBox, sb *protocol.Sandbox) {
	if !s.playback.current(sb.ID, box) || (cfg.shutdown != nil && cfg.shutdown.Err() != nil) {
		return
	}
	box.work.Lock()
	defer box.work.Unlock()
	state, others := box.snapshot(0)
	if len(others) > 0 || !s.playback.current(sb.ID, box) {
		return
	}
	if cur, err := s.store.GetSandbox(context.Background(), sb.ID); err != nil || cur.Status != "running" {
		return
	}
	box.mu.Lock()
	seq := box.lastSeq + 1
	box.mu.Unlock()
	ctx := context.Background()
	s.playbackCheckpoint(ctx, cfg, box, sb, seq, protocol.PlaybackKindOutside)
	state, _ = box.snapshot(0)
	seen := state.Head
	box.setScanned(false, false)
	s.playbackCheckpoint(ctx, cfg, box, sb, seq, protocol.PlaybackKindOutside)
	state, _ = box.snapshot(0)
	if seen != "" && state.Head != seen {
		s.logger.Warn("playback: a full scan found changes the change watcher did not report", "sandbox", sb.ID, "before", seen, "after", state.Head)
	}
}

func playbackBaseline(id string, seq int, at time.Time) store.PlaybackCheckpoint {
	cp := store.PlaybackCheckpoint{}
	cp.ID = id
	cp.Step = seq
	cp.Kind = protocol.PlaybackKindBaseline
	cp.At = at
	return cp
}

func playbackClip(text string, limit int) string {
	if len(text) <= limit {
		return text
	}
	return strings.ToValidUTF8(text[:limit], "")
}

func (s *Server) playbackSandbox(w http.ResponseWriter, r *http.Request) (*protocol.Sandbox, bool) {
	sb, err := s.store.GetSandbox(r.Context(), r.PathValue("id"))
	if errors.Is(err, store.ErrNotFound) {
		writeJSON(w, http.StatusNotFound, protocol.ErrorResponse{Error: "sandbox not found", Code: "not_found"})
		return nil, false
	}
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, protocol.ErrorResponse{Error: err.Error()})
		return nil, false
	}
	return sb, true
}

func playbackIntParam(r *http.Request, name string, fallback int) (int, error) {
	raw := r.URL.Query().Get(name)
	if raw == "" {
		return fallback, nil
	}
	n, err := strconv.Atoi(raw)
	if err != nil || n < 0 {
		return 0, fmt.Errorf("%s must be a whole number", name)
	}
	return n, nil
}

func playbackBoolParam(r *http.Request, name string) (bool, error) {
	raw := r.URL.Query().Get(name)
	if raw == "" {
		return true, nil
	}
	v, err := strconv.ParseBool(raw)
	if err != nil {
		return false, fmt.Errorf("%s must be true or false", name)
	}
	return v, nil
}

func (s *Server) handlePlayback(w http.ResponseWriter, r *http.Request) {
	sb, ok := s.playbackSandbox(w, r)
	if !ok {
		return
	}
	from, err := playbackIntParam(r, "from", 1)
	if err == nil && from < 1 {
		from = 1
	}
	limit, lerr := playbackIntParam(r, "limit", protocol.PlaybackMaxSteps)
	withSteps, serr := playbackBoolParam(r, "steps")
	withOutput, oerr := playbackBoolParam(r, "output")
	if bad := errors.Join(err, lerr, serr, oerr); bad != nil {
		writeJSON(w, http.StatusBadRequest, protocol.ErrorResponse{Error: bad.Error(), Code: "invalid_argument"})
		return
	}
	if limit <= 0 || limit > protocol.PlaybackMaxSteps {
		limit = protocol.PlaybackMaxSteps
	}

	ctx := r.Context()
	cfg := s.playback.settings()
	box := s.playbackBox(ctx, sb.ID)
	if box.isNetStale() && !cfg.off && sb.Status == "running" {
		s.playbackRefreshNet(ctx, cfg, box, sb)
	}
	state, _ := box.snapshot(0)

	stats, err := s.store.PlaybackStats(ctx, sb.ID)
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, protocol.ErrorResponse{Error: err.Error()})
		return
	}
	checkpoints, err := s.store.ListPlaybackCheckpoints(ctx, sb.ID)
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, protocol.ErrorResponse{Error: err.Error()})
		return
	}

	out := protocol.PlaybackResponse{
		SandboxID:  sb.ID,
		Name:       sb.Name,
		Recording:  !cfg.off,
		FileStates: state.FileStates && !cfg.off,
		Baseline:   state.Baseline,
		Summary: protocol.PlaybackSummary{
			Steps:       stats.Steps,
			FailedSteps: stats.FailedSteps,
			NotRecorded: protocol.PlaybackNotRecorded,
		},
		Files:        []protocol.PlaybackFile{},
		FilesOmitted: state.FilesOmitted,
	}
	switch {
	case cfg.off:
		out.FileStatesReason = playbackOffReason
	case !state.Known:
		out.FileStatesReason = playbackIdleReason
	case !state.FileStates:
		out.FileStatesReason = state.Reason
	}

	last := stats.LastAt
	lastTouch := map[string]store.PlaybackCheckpoint{}
	byStep := map[int][]protocol.PlaybackCheckpoint{}
	for _, cp := range checkpoints {
		if cp.At.After(last) {
			last = cp.At
		}
		if cp.Kind == protocol.PlaybackKindBaseline {
			continue
		}
		out.Summary.Checkpoints++
		for _, f := range cp.Files {
			lastTouch[f.Path] = cp
		}
		attach := cp.Step
		byStep[attach] = append(byStep[attach], cp.PlaybackCheckpoint)
	}
	for _, f := range state.Files {
		if cp, ok := lastTouch[f.Path]; ok {
			f.LastStep = cp.Step
			f.LastCheckpoint = cp.ID
		}
		out.Files = append(out.Files, f)
	}
	out.Summary.FilesChanged = len(out.Files) + state.FilesOmitted
	if !stats.FirstAt.IsZero() {
		first := stats.FirstAt
		out.Summary.FirstAt = &first
	}
	if !last.IsZero() {
		out.Summary.LastAt = &last
	}

	if withSteps {
		steps, err := s.store.ListPlaybackSteps(ctx, sb.ID, from, limit+1, withOutput)
		if err != nil {
			writeJSON(w, http.StatusInternalServerError, protocol.ErrorResponse{Error: err.Error()})
			return
		}
		if len(steps) > limit {
			out.NextFrom = steps[limit].Seq
			steps = steps[:limit]
		}
		for i := range steps {
			if list := byStep[steps[i].Seq]; list != nil {
				steps[i].Checkpoints = list
			}
		}
		out.Steps = steps
	}
	notRun, err := s.store.ListPlaybackProposals(ctx, sb.ID, protocol.PlaybackMaxProposals)
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, protocol.ErrorResponse{Error: err.Error()})
		return
	}
	out.NotRun = notRun
	if forks, err := s.store.ListPlaybackForks(r.Context(), sb.ID); err == nil && len(forks) > 0 {
		out.Forks = forks
	}
	if from, err := s.store.GetPlaybackForkSource(r.Context(), sb.ID); err == nil {
		out.ForkedFrom = from
	}
	writeJSON(w, http.StatusOK, out)
}

func (s *Server) playbackTarget(w http.ResponseWriter, r *http.Request) (*protocol.Sandbox, *store.PlaybackCheckpoint, playbackSettings, bool) {
	cfg := s.playback.settings()
	sb, ok := s.playbackSandbox(w, r)
	if !ok {
		return nil, nil, cfg, false
	}
	raw := r.URL.Query().Get("checkpoint")
	if raw != "" && !playbackHashRe.MatchString(raw) {
		writeJSON(w, http.StatusBadRequest, protocol.ErrorResponse{Error: "checkpoint must be a hex id of 7 to 64 characters", Code: "invalid_argument"})
		return nil, nil, cfg, false
	}
	if raw == "" {
		state, _ := s.playbackBox(r.Context(), sb.ID).snapshot(0)
		raw = state.Head
		if raw == "" {
			writeJSON(w, http.StatusConflict, protocol.ErrorResponse{Error: fmt.Sprintf("sandbox %s has no file states yet", sb.Name), Code: "no_file_states"})
			return nil, nil, cfg, false
		}
	}
	cp, err := s.store.FindPlaybackCheckpoint(r.Context(), sb.ID, raw)
	if errors.Is(err, store.ErrNotFound) {
		writeJSON(w, http.StatusNotFound, protocol.ErrorResponse{Error: "checkpoint not found in this sandbox", Code: "not_found"})
		return nil, nil, cfg, false
	}
	if errors.Is(err, store.ErrAmbiguous) {
		writeJSON(w, http.StatusBadRequest, protocol.ErrorResponse{Error: "checkpoint id matches more than one checkpoint: use more characters", Code: "invalid_argument"})
		return nil, nil, cfg, false
	}
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, protocol.ErrorResponse{Error: err.Error()})
		return nil, nil, cfg, false
	}
	if sb.Status != "running" {
		writeJSON(w, http.StatusConflict, protocol.ErrorResponse{
			Error: fmt.Sprintf("sandbox %s is %s: file contents are read from the sandbox, so it must be running (recorded steps are still available)", sb.Name, sb.Status),
			Code:  "not_running",
		})
		return nil, nil, cfg, false
	}
	return sb, cp, cfg, true
}

func (s *Server) playbackRead(w http.ResponseWriter, r *http.Request, sb *protocol.Sandbox, script, want string) (string, bool) {
	res, err := s.backend.Exec(r.Context(), sb.ID, protocol.ExecRequest{Command: script, TimeoutSeconds: 60})
	if err != nil {
		writeJSON(w, http.StatusBadGateway, protocol.ErrorResponse{Error: err.Error(), Code: "playback_failed"})
		return "", false
	}
	verb, fields, body, ok := playbackSplit(res.Stdout)
	switch {
	case !ok:
		writeJSON(w, http.StatusBadGateway, protocol.ErrorResponse{Error: "the sandbox did not answer the playback request", Code: "playback_failed"})
	case verb == want:
		return body, true
	case verb == "nogit":
		writeJSON(w, http.StatusConflict, protocol.ErrorResponse{Error: playbackNoGitReason, Code: "no_file_states"})
	case verb == "missing":
		writeJSON(w, http.StatusNotFound, protocol.ErrorResponse{Error: "path is not a file in that checkpoint", Code: "not_found"})
	case verb == "large":
		writeJSON(w, http.StatusRequestEntityTooLarge, protocol.ErrorResponse{Error: "file is larger than 2 MB", Code: "file_too_large"})
	case verb == "error":
		writeJSON(w, http.StatusConflict, protocol.ErrorResponse{Error: strings.Join(fields, " "), Code: "no_file_states"})
	default:
		writeJSON(w, http.StatusBadGateway, protocol.ErrorResponse{Error: "the sandbox gave an unreadable answer to the playback request", Code: "playback_failed"})
	}
	return "", false
}

func (s *Server) handlePlaybackDiff(w http.ResponseWriter, r *http.Request) {
	if r.URL.Query().Get("checkpoint") == "" {
		writeJSON(w, http.StatusBadRequest, protocol.ErrorResponse{Error: "checkpoint is required", Code: "invalid_argument"})
		return
	}
	sb, cp, cfg, ok := s.playbackTarget(w, r)
	if !ok {
		return
	}
	body, ok := s.playbackRead(w, r, sb, PlaybackDiffScript(cfg.gitDir, s.playbackWorkDir(cfg, sb), cp.ID, cp.Parent), "diff")
	if !ok {
		return
	}
	out := protocol.PlaybackDiffResponse{Checkpoint: cp.ID, Parent: cp.Parent, Step: cp.Step, Kind: cp.Kind}
	if len(body) > protocol.PlaybackMaxDiffBytes {
		body = body[:protocol.PlaybackMaxDiffBytes]
		out.Truncated = true
	}
	out.Diff = strings.ToValidUTF8(body, "")
	writeJSON(w, http.StatusOK, out)
}

func PlaybackPathError(path string) string {
	switch {
	case path == "":
		return "path is required"
	case len(path) > playbackMaxPathBytes:
		return "path is too long"
	case strings.ContainsAny(path, "\x00\n\r"):
		return "path must not contain line breaks or NUL"
	case strings.HasPrefix(path, "-"):
		return "path must not start with -"
	case strings.HasPrefix(path, "/"):
		return "path must be relative to the sandbox work dir"
	case strings.HasPrefix(path, ":"):
		return "path must not start with :"
	}
	for _, part := range strings.Split(path, "/") {
		if part == ".." || part == "." || part == "" {
			return "path must not contain empty, . or .. parts"
		}
	}
	return ""
}

func (s *Server) handlePlaybackBlame(w http.ResponseWriter, r *http.Request) {
	path := r.URL.Query().Get("path")
	if msg := PlaybackPathError(path); msg != "" {
		writeJSON(w, http.StatusBadRequest, protocol.ErrorResponse{Error: msg, Code: "invalid_argument"})
		return
	}
	sb, cp, cfg, ok := s.playbackTarget(w, r)
	if !ok {
		return
	}
	body, ok := s.playbackRead(w, r, sb, PlaybackBlameScript(cfg.gitDir, s.playbackWorkDir(cfg, sb), cp.ID, path), "blame")
	if !ok {
		return
	}
	known, err := s.store.ListPlaybackCheckpoints(r.Context(), sb.ID)
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, protocol.ErrorResponse{Error: err.Error()})
		return
	}
	byID := map[string]store.PlaybackCheckpoint{}
	for _, k := range known {
		if _, seen := byID[k.ID]; !seen {
			byID[k.ID] = k
		}
	}
	out := protocol.PlaybackBlameResponse{Path: path, Checkpoint: cp.ID, Lines: []protocol.PlaybackBlameLine{}}
	commit, number := "", 0
	for _, line := range strings.Split(body, "\n") {
		if !strings.HasPrefix(line, "\t") {
			head := strings.Fields(line)
			if len(head) >= 3 && playbackFullRe.MatchString(head[0]) {
				commit = head[0]
				number, _ = strconv.Atoi(head[2])
			}
			continue
		}
		if commit == "" {
			continue
		}
		if len(out.Lines) >= protocol.PlaybackMaxBlameLines {
			out.Truncated = true
			break
		}
		entry := protocol.PlaybackBlameLine{Line: number, Text: strings.ToValidUTF8(line[1:], ""), Checkpoint: commit, Kind: protocol.PlaybackKindBaseline}
		if k, ok := byID[commit]; ok && k.Kind != protocol.PlaybackKindBaseline {
			entry.Step = k.Step
			entry.Kind = k.Kind
		}
		out.Lines = append(out.Lines, entry)
	}
	writeJSON(w, http.StatusOK, out)
}
