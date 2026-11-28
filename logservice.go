package main

import (
	"bufio"
	"context"
	"fmt"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/wailsapp/wails/v3/pkg/application"

	"github.com/packstring/packstring/internal/configstore"
	"github.com/packstring/packstring/internal/logstore"
	"github.com/packstring/packstring/internal/service"
	"github.com/packstring/packstring/internal/supervisor"
)

// oplog is the app's persistent log (nil until main sets it, e.g. in tests).
var oplog *logstore.Store

// logsDir is %LOCALAPPDATA%\Packstring\logs.
func logsDir() string {
	dir, err := os.UserCacheDir() // %LOCALAPPDATA% on Windows
	if err != nil {
		dir = os.TempDir()
	}
	return filepath.Join(dir, "Packstring", "logs")
}

// logEvent records something Packstring did ("Moved smol-amd to ...").
func logEvent(model, level, format string, args ...any) {
	if oplog == nil {
		return
	}
	oplog.Add(logstore.Entry{Source: logstore.Packstring, Model: model, Level: level, Text: fmt.Sprintf(format, args...)})
}

// llama-swap tags model lines like "[INFO] <decider-nv> Health check passed".
var proxyModelRE = regexp.MustCompile(`<([^<>\s]+)>`)

// logProxyLine records a line of llama-swap's own output.
func logProxyLine(line string) {
	if oplog == nil || strings.TrimSpace(line) == "" {
		return
	}
	model := ""
	if m := proxyModelRE.FindStringSubmatch(line); m != nil {
		model = m[1]
	}
	oplog.Add(logstore.Entry{Source: logstore.Proxy, Model: model, Text: line})
}

var (
	lastSupMu    sync.Mutex
	lastSupState supervisor.State
)

// logSupervisor records llama-swap starting, stopping and crashing.
func logSupervisor(st supervisor.Status) {
	lastSupMu.Lock()
	same := st.State == lastSupState
	lastSupState = st.State
	lastSupMu.Unlock()
	if same {
		return
	}
	switch st.State {
	case supervisor.Running:
		logEvent("", logstore.Info, "llama-swap is running (pid %d, %s)", st.PID, st.URL)
	case supervisor.Stopped:
		logEvent("", logstore.Info, "llama-swap stopped")
	case supervisor.Crashed:
		logEvent("", logstore.Error, "llama-swap crashed (exit code %d): %s", st.ExitCode, st.Error)
	case supervisor.Starting:
		logEvent("", logstore.Info, "Starting llama-swap")
	}
}

// LogService keeps the persistent log fed with each model's llama-server
// output and llama-swap's request log, and lets the UI search it.
type LogService struct {
	store    *logstore.Store
	sup      *SupervisorService
	settings *settingsStore
	gpus     *GPUService
	models   *ModelsService

	mu          sync.Mutex
	followWG    sync.WaitGroup
	cancel      context.CancelFunc
	streams     map[string]*logStream // by logger: model ID or "http"
	base        string
	onModelLine func(model, line string, at time.Time)
	remoteSeq   int64
}

func NewLogService(store *logstore.Store, sup *SupervisorService) *LogService {
	return &LogService{store: store, sup: sup, streams: map[string]*logStream{}}
}

// ServiceStartup starts following llama-swap's per-model log streams.
func (l *LogService) ServiceStartup(context.Context, application.ServiceOptions) error {
	ctx, cancel := context.WithCancel(context.Background())
	l.cancel = cancel
	l.loadRemoteSeq()
	logEvent("", logstore.Info, "Packstring started")
	l.followWG.Add(1)
	go func() {
		defer l.followWG.Done()
		l.follow(ctx)
	}()
	return nil
}

// ServiceShutdown stops the streams and flushes the log.
func (l *LogService) ServiceShutdown() error {
	if l.cancel != nil {
		l.cancel()
	}
	l.followWG.Wait()
	logEvent("", logstore.Info, "Packstring quit: %s", quitReasonText())
	l.store.Close()
	return nil
}

// follow keeps one stream per configured model (plus "http") while
// llama-swap runs. Streams for stopped models stay open and simply wait, so
// a model that fails while loading is caught too.
func (l *LogService) follow(ctx context.Context) {
	// Service crash detection waits 1.5s for logs, so import the service
	// journal at least once per second.
	tick := time.NewTicker(time.Second)
	defer tick.Stop()
	flush := 0
	for {
		l.importRemote(ctx)
		l.reconcile(ctx)
		if flush++; flush%5 == 0 {
			l.store.Flush() // keep the file current for anyone reading it
		}
		select {
		case <-ctx.Done():
			l.stopAll()
			return
		case <-tick.C:
		}
	}
}

// remoteSeqFile records the last service journal line imported, so a GUI
// restart resumes after it instead of importing the journal again.
const remoteSeqFile = "service-seq"

func (l *LogService) remoteSeqPath() string {
	if l.store == nil || l.store.Dir == "" {
		return ""
	}
	return filepath.Join(l.store.Dir, remoteSeqFile)
}

func (l *LogService) loadRemoteSeq() {
	path := l.remoteSeqPath()
	if path == "" {
		return
	}
	b, err := os.ReadFile(path)
	if err != nil {
		return
	}
	seq, err := strconv.ParseInt(strings.TrimSpace(string(b)), 10, 64)
	if err != nil || seq < 0 {
		return
	}
	l.mu.Lock()
	l.remoteSeq = seq
	l.mu.Unlock()
}

func (l *LogService) saveRemoteSeq(seq int64) {
	path := l.remoteSeqPath()
	if path == "" {
		return
	}
	tmp := path + ".tmp"
	if err := os.WriteFile(tmp, []byte(strconv.FormatInt(seq, 10)), 0o600); err != nil {
		return
	}
	if err := os.Rename(tmp, path); err != nil {
		_ = os.Remove(tmp)
	}
}

// importRemote recovers service output while the GUI was closed, then tails
// new lines. The service numbers its lines, so importing everything after the
// last saved sequence imports each line exactly once.
func (l *LogService) importRemote(ctx context.Context) {
	if l.sup == nil {
		return
	}
	l.mu.Lock()
	seq := l.remoteSeq
	l.mu.Unlock()
	callCtx, cancel := context.WithTimeout(ctx, 3*time.Second)
	defer cancel()
	lines, next, err := l.sup.remoteLinesSince(callCtx, seq)
	if err != nil {
		return
	}
	if len(lines) == 0 && next < seq {
		// The service's journal is behind what was imported: it was
		// reinstalled or its logs were cleared. Start again from its first line.
		next = 0
	}
	for _, line := range lines {
		if line.Seq > seq {
			l.addRemoteLine(line)
		}
	}
	if next == seq {
		return
	}
	if len(lines) > 0 {
		l.store.Flush() // the lines must be on disk before the sequence says so
	}
	l.mu.Lock()
	l.remoteSeq = next
	l.mu.Unlock()
	l.saveRemoteSeq(next)
}

func (l *LogService) addRemoteLine(line service.LogLine) {
	if line.Source != logstore.Proxy && line.Source != logstore.Packstring {
		return
	}
	e := logstore.Entry{Source: line.Source, Level: line.Level, Time: line.Time, Text: line.Text}
	if e.Source == logstore.Proxy {
		if m := proxyModelRE.FindStringSubmatch(line.Text); m != nil {
			e.Model = m[1]
		}
	}
	l.store.Add(e)
}

func (l *LogService) reconcile(ctx context.Context) {
	info := l.sup.Info()
	want := map[string]bool{}
	if info.State == supervisor.Running {
		want[logstore.HTTP] = true
		if b, err := os.ReadFile(info.Config); err == nil {
			if ms, err := configstore.Models(string(b)); err == nil {
				for _, m := range ms {
					want[m.ID] = true
				}
			}
		}
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	if info.URL != l.base { // llama-swap moved: start over
		for id, st := range l.streams {
			st.cancel()
			delete(l.streams, id)
		}
		l.base = info.URL
	}
	for id, st := range l.streams {
		if !want[id] {
			st.cancel()
			delete(l.streams, id)
		}
	}
	for id := range want {
		if _, ok := l.streams[id]; !ok {
			sctx, cancel := context.WithCancel(ctx)
			st := &logStream{id: id, cancel: cancel, store: l.store}
			if id != logstore.HTTP {
				st.onLine = func(line string, at time.Time) {
					if l.onModelLine != nil {
						l.onModelLine(id, line, at)
					}
				}
			}
			l.streams[id] = st
			go st.run(sctx, l.base)
		}
	}
}

func (l *LogService) stopAll() {
	l.mu.Lock()
	defer l.mu.Unlock()
	for id, st := range l.streams {
		st.cancel()
		delete(l.streams, id)
	}
}

// logStream follows /logs/stream/{id}. Each connect replays recent history,
// so after a reconnect it skips what it already saved.
type logStream struct {
	id     string
	cancel context.CancelFunc
	store  *logstore.Store
	onLine func(line string, at time.Time)
	tail   []string // last lines saved, to recognise replayed history
}

const (
	replayWindow = 400 * time.Millisecond // history arrives at once on connect
	tailKeep     = 64
)

func (st *logStream) run(ctx context.Context, base string) {
	for ctx.Err() == nil {
		st.connect(ctx, base)
		select {
		case <-ctx.Done():
			return
		case <-time.After(2 * time.Second):
		}
	}
}

func (st *logStream) connect(ctx context.Context, base string) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, base+"/logs/stream/"+url.PathEscape(st.id), nil)
	if err != nil {
		return
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		return
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return
	}
	lines := make(chan string, 256)
	go func() {
		defer close(lines)
		sc := bufio.NewScanner(resp.Body)
		sc.Buffer(make([]byte, 64<<10), 1<<20)
		for sc.Scan() {
			select {
			case lines <- sc.Text():
			case <-ctx.Done(): // don't block on a full channel nobody reads
				return
			}
		}
	}()
	var burst []string
	timer := time.NewTimer(replayWindow)
	defer timer.Stop()
	replaying := true
	for {
		select {
		case <-ctx.Done():
			return
		case <-timer.C:
			if replaying {
				replaying = false
				st.save(newLines(st.tail, burst))
				burst = nil
			}
		case line, ok := <-lines:
			if !ok {
				if replaying {
					st.save(newLines(st.tail, burst))
				}
				return
			}
			if replaying {
				burst = append(burst, line)
			} else {
				st.save([]string{line})
			}
		}
	}
}

func (st *logStream) save(lines []string) {
	source, model := logstore.Upstream, st.id
	if st.id == logstore.HTTP {
		source, model = logstore.HTTP, ""
	}
	for _, line := range lines {
		st.tail = append(st.tail, line)
		if strings.TrimSpace(line) == "" {
			continue
		}
		if source == logstore.HTTP && ownPoll(line) {
			continue
		}
		e := logstore.Entry{Source: source, Model: model, Text: line}
		if source == logstore.HTTP {
			if m := proxyModelRE.FindStringSubmatch(line); m != nil {
				e.Model = m[1]
			}
			e.Level = httpLevel(line)
		}
		e = st.store.Add(e)
		if st.onLine != nil {
			st.onLine(e.Text, e.Time)
		}
	}
	if over := len(st.tail) - tailKeep; over > 0 {
		st.tail = slices.Delete(st.tail, 0, over)
	}
}

// newLines returns the part of a replayed burst that comes after what was
// already saved (tail). It anchors on the last few saved lines; if they
// aren't in the burst (first connect, or history rolled over) all of it is new.
func newLines(tail, burst []string) []string {
	// Anchor on up to three lines; fewer when the replay itself is short,
	// so a one- or two-line replay is still recognised.
	k := min(3, len(tail), len(burst))
	if k == 0 {
		return burst
	}
	anchor := tail[len(tail)-k:]
	for i := len(burst) - k; i >= 0; i-- {
		if slices.Equal(burst[i:i+k], anchor) {
			return burst[i+k:]
		}
	}
	return burst
}

// ownPollRE matches the background requests Packstring itself makes (Go's
// default user agent, to status and log endpoints), which would otherwise
// flood the request log every 2 seconds. Loads (/upstream/{id}/health) and
// everything from other clients are kept.
var ownPollRE = regexp.MustCompile(`"(GET|POST) (/running|/logs/|/v1/models|/api/events|/health|/upstream/[^/ ]+/slots)[^"]*" .*"Go-http-client/`)

func ownPoll(line string) bool { return ownPollRE.MatchString(line) }

// httpStatusRE finds the status code in a request log line.
var httpStatusRE = regexp.MustCompile(`\s([1-5]\d\d)\s`)

func httpLevel(line string) string {
	if m := httpStatusRE.FindStringSubmatch(" " + line + " "); m != nil {
		switch m[1][0] {
		case '5':
			return logstore.Error
		case '4':
			return logstore.Warn
		}
		return logstore.Info
	}
	return logstore.DetectLevel(line)
}

// LogPage is a set of entries plus the newest sequence number, for polling.
type LogPage struct {
	Entries []logstore.Entry `json:"entries"`
	LastSeq int64            `json:"lastSeq"`
}

// Query searches the log on disk (this run and earlier ones).
func (l *LogService) Query(f logstore.Filter) (LogPage, error) {
	seq := l.store.LastSeq()
	es, err := l.store.Query(f)
	return LogPage{Entries: es, LastSeq: seq}, err
}

// Since returns entries newer than seq that match f (the live tail).
func (l *LogService) Since(seq int64, f logstore.Filter) LogPage {
	es := l.store.Since(seq, f)
	last := seq
	if len(es) > 0 {
		last = es[len(es)-1].Seq
	}
	if cur := l.store.LastSeq(); cur > last {
		last = cur
	}
	return LogPage{Entries: es, LastSeq: last}
}

// Models lists model IDs that appear in recent logs.
func (l *LogService) Models() []string { return l.store.Models() }

// Folder is where the log files live.
func (l *LogService) Folder() string { return l.store.Dir }

// OpenFolder shows the log folder in Explorer.
func (l *LogService) OpenFolder() error {
	l.store.Flush()
	if err := os.MkdirAll(l.store.Dir, 0o755); err != nil {
		return err
	}
	return exec.Command("explorer.exe", l.store.Dir).Start()
}
