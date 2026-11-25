package main

import (
	"context"
	"errors"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/wailsapp/wails/v3/pkg/application"

	"github.com/packstring/packstring/internal/estimator"
	"github.com/packstring/packstring/internal/gpu"
	"github.com/packstring/packstring/internal/hf"
	"github.com/packstring/packstring/internal/library"
)

// ExploreService is the Explore tab: find GGUF models on Hugging Face, see
// which quantisation fits which GPU before downloading, and download into
// one of the user's model folders.
type ExploreService struct {
	models *ModelsService
	st     *settingsStore
	hub    *hf.Client

	mu      sync.Mutex
	details map[string]hf.Detail
	readmes map[string]string
	fits    map[string]*QuantFit // repo|quant -> estimate
	jobs    map[string]*ModelDownload
	sem     chan struct{} // limits concurrent remote estimates

	tokenErr string // problem reading the saved Hugging Face token
}

func NewExploreService(m *ModelsService, st *settingsStore) *ExploreService {
	e := &ExploreService{
		models: m, st: st,
		hub:     &hf.Client{HTTP: &http.Client{Timeout: 30 * time.Second}},
		details: map[string]hf.Detail{}, readmes: map[string]string{}, fits: map[string]*QuantFit{}, jobs: map[string]*ModelDownload{},
		sem: make(chan struct{}, 4),
	}
	e.loadToken()
	return e
}

// ExploreFilters are the filters used by Explore's Hugging Face search.
type ExploreFilters struct {
	Task    string `json:"task"`
	MoeOnly bool   `json:"moeOnly"`
}

// SearchFilters returns the filters last used in Explore.
func (e *ExploreService) SearchFilters() ExploreFilters {
	if e.st == nil {
		return ExploreFilters{}
	}
	set := e.st.get()
	return ExploreFilters{Task: set.ExploreTask, MoeOnly: set.ExploreMoeOnly}
}

// Search lists GGUF repos on Hugging Face. sortBy: trendingScore (default),
// downloads, likes, lastModified.
func (e *ExploreService) Search(query, sortBy, task string, moeOnly bool) ([]hf.Repo, error) {
	// Only write settings.json when the filters changed, not on every search.
	if e.st != nil {
		if set := e.st.get(); set.ExploreTask != task || set.ExploreMoeOnly != moeOnly {
			_, _ = e.st.update(func(set *Settings) {
				set.ExploreTask = task
				set.ExploreMoeOnly = moeOnly
			})
		}
	}
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	return e.hub.Search(ctx, query, sortBy, 40, hf.SearchOptions{Task: task, MoeOnly: moeOnly})
}

// QuantFit is the estimate for one quant, filled in in the background.
type QuantFit struct {
	Done        bool     `json:"done"`
	NeedMiB     int      `json:"needMiB"`     // one GPU at the default context
	ExpertCount int      `json:"expertCount"` // number of experts in a sized GGUF
	Fits        []GPUFit `json:"fits"`
	Overall     string   `json:"overall"`
	Error       string   `json:"error"`
}

// ExploreDetail is the details panel.
type ExploreDetail struct {
	hf.Detail
	Fits        map[string]QuantFit `json:"fits"`        // by quant ID
	Recommended string              `json:"recommended"` // quant ID
	InLibrary   map[string]string   `json:"inLibrary"`   // quant ID -> local path
	Folders     []ModelDir          `json:"folders"`     // where downloads can go
	GPUs        []gpu.GPU           `json:"gpus"`
	DefaultCtx  int                 `json:"defaultCtx"`
}

// Detail returns a repo's quants. The first call starts sizing every quant
// from Hugging Face (a few seconds each, four at a time); call again to see
// the fits fill in.
func (e *ExploreService) Detail(id string) (ExploreDetail, error) {
	e.mu.Lock()
	d, ok := e.details[id]
	e.mu.Unlock()
	if !ok {
		ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
		defer cancel()
		var err error
		if d, err = e.hub.Detail(ctx, id); err != nil {
			return ExploreDetail{}, err
		}
		e.mu.Lock()
		e.details[id] = d
		e.mu.Unlock()
	}

	gpus := e.models.discrete()
	free := e.models.freeMiB()
	totalPool := 0
	for _, g := range gpus {
		totalPool += g.TotalMiB - headroomMiB
	}
	out := ExploreDetail{
		Detail: d, Fits: map[string]QuantFit{}, InLibrary: map[string]string{},
		Folders: e.folders(), GPUs: gpus, DefaultCtx: defaultCtx,
	}
	for _, q := range d.Quants {
		key := id + "|" + q.ID
		e.mu.Lock()
		f, started := e.fits[key]
		if !started {
			f = &QuantFit{}
			e.fits[key] = f
		}
		snap := *f
		e.mu.Unlock()
		if !started {
			go e.size(id, q, f)
		}
		if snap.Done {
			// Fits are judged against free VRAM now, not when sized. When
			// sizing failed, NeedMiB is the download size plus 1 GiB, and
			// Error says why (the page marks it as estimated).
			snap.Fits, snap.Overall = judge(snap.NeedMiB, gpus, free, totalPool)
		}
		out.Fits[q.ID] = snap
		if p := e.inLibrary(id, q, out.Folders); p != "" {
			out.InLibrary[q.ID] = p
		}
	}
	out.Recommended = recommend(d.Quants, out.Fits)
	return out, nil
}

// sizeAttempts and sizeRetryWait: sizing reads each file's header from
// Hugging Face, and with a whole repo queued some reads time out or get
// throttled; a later try usually works. Errors that can't change (a gated
// repo without a token, a tensor type the parser doesn't know) aren't retried.
const sizeAttempts = 3

var sizeRetryWait = 5 * time.Second

func permanentSizeError(err error) bool {
	if err == nil {
		return false
	}
	s := strings.ToLower(err.Error())
	return strings.Contains(s, "gated") || strings.Contains(s, "unsupported")
}

func (e *ExploreService) size(id string, q hf.Quant, f *QuantFit) {
	var est estimator.Result
	var err error
	for attempt := 1; attempt <= sizeAttempts; attempt++ {
		est, err = e.sizeOnce(id, q)
		if err == nil || permanentSizeError(err) || attempt == sizeAttempts {
			break
		}
		time.Sleep(time.Duration(attempt) * sizeRetryWait)
	}
	e.mu.Lock()
	defer e.mu.Unlock()
	f.Done = true
	if err == nil {
		f.ExpertCount = est.ExpertCount
	}
	switch {
	case err != nil:
		f.Error = err.Error()
		// Fall back to the download size; better than nothing.
		f.NeedMiB = q.SizeMiB + 1024
	case len(est.PerGPUMiB) == 0:
		f.Error = "couldn't size it"
		f.NeedMiB = q.SizeMiB + 1024
	default:
		f.NeedMiB = est.PerGPUMiB[0]
	}
}

// sizeOnce makes one sizing attempt, holding one of the four sizing slots.
func (e *ExploreService) sizeOnce(id string, q hf.Quant) (estimator.Result, error) {
	if len(q.Files) == 0 {
		return estimator.Result{}, errors.New("unsupported: no files in this quant") // permanent: don't retry
	}
	e.sem <- struct{}{}
	defer func() { <-e.sem }()
	ctx, cancel := context.WithTimeout(context.Background(), 90*time.Second)
	defer cancel()
	e.mu.Lock()
	gated := e.details[id].Gated
	e.mu.Unlock()
	switch {
	case !gated:
		return estimator.EstimateHF(ctx, id, q.Files[0].Path, defaultCtx)
	case !e.hub.HasToken():
		return estimator.Result{}, errors.New("gated: add a Hugging Face token to size it exactly")
	case len(q.Files) > 1:
		return estimator.Result{}, errors.New("gated split model: sized from its download size")
	}
	// Resolve the signed link with the token (sent only to Hugging Face),
	// then let the parser read it without any credentials.
	u, err := e.hub.ResolveURL(ctx, id, q.Files[0])
	if err != nil {
		return estimator.Result{}, err
	}
	return estimator.EstimateURL(ctx, u, defaultCtx)
}

func judge(need int, gpus []gpu.GPU, free map[int]int, totalPool int) ([]GPUFit, string) {
	rank := map[string]int{FitNow: 0, FitWhenFree: 1, FitOthers: 2, FitSplit: 3, FitTooBig: 4}
	best := FitTooBig
	var fits []GPUFit
	for _, g := range gpus {
		s := fitOn(need, g, free, nil) // Explore has no per-app breakdown yet
		fits = append(fits, GPUFit{GPU: g.Index, Status: s})
		if rank[s] < rank[best] {
			best = s
		}
	}
	if best == FitTooBig && len(gpus) > 1 && need <= totalPool {
		best = FitSplit
	}
	return fits, best
}

// recommend picks, like LM Studio, the biggest (best quality) quant that
// fits a GPU now; else the biggest that fits once the card is free; else
// the biggest that fits split; else the smallest.
func recommend(qs []hf.Quant, fits map[string]QuantFit) string {
	for _, want := range []string{FitNow, FitWhenFree, FitSplit} {
		for i := len(qs) - 1; i >= 0; i-- {
			if f := fits[qs[i].ID]; f.Done && f.Overall == want {
				return qs[i].ID
			}
		}
	}
	if len(qs) > 0 {
		return qs[0].ID
	}
	return ""
}

// folders are the model folders downloads can go to. With none set up,
// it offers %USERPROFILE%\models (created on first download).
func (e *ExploreService) folders() []ModelDir {
	ds := e.models.dirs()
	if len(ds) == 0 {
		if home, err := os.UserHomeDir(); err == nil {
			p := filepath.Join(home, "models")
			ds = append(ds, ModelDir{Path: p, Source: "new", Exists: isDir(p)})
		}
	}
	return ds
}

func (e *ExploreService) inLibrary(id string, q hf.Quant, folders []ModelDir) string {
	if len(q.Files) == 0 {
		return ""
	}
	for _, d := range folders {
		first := ""
		for i, f := range q.Files {
			p, err := hf.LocalPath(d.Path, id, f)
			if err != nil {
				first = ""
				break
			}
			if st, err := os.Stat(p); err != nil || st.Size() != f.Size {
				first = ""
				break
			}
			if i == 0 {
				first = p
			}
		}
		if first != "" {
			return first
		}
	}
	return ""
}

// ModelDownload is one model download, for the progress display.
type ModelDownload struct {
	Key    string `json:"key"`
	Repo   string `json:"repo"`
	Quant  string `json:"quant"`
	Label  string `json:"label"`
	Folder string `json:"folder"`
	Done   int64  `json:"done"`
	Total  int64  `json:"total"`
	File   string `json:"file"`  // file being fetched
	State  string `json:"state"` // running | done | failed | paused
	Error  string `json:"error"`
	Path   string `json:"path"` // the model's .gguf when done
	cancel context.CancelFunc
	ctx    context.Context
	files  []hf.File
	dests  []string
}

var modelClient = &http.Client{} // no overall timeout: files can be tens of GB

// Download fetches a quant (all shards), plus the vision projector if
// withVision, into folder. folder must be one of the offered folders.
func (e *ExploreService) Download(id, quantID string, withVision bool, folder string) error {
	e.mu.Lock()
	d, ok := e.details[id]
	e.mu.Unlock()
	if !ok {
		return errors.New("open the model first")
	}
	qi := slices.IndexFunc(d.Quants, func(q hf.Quant) bool { return q.ID == quantID })
	if qi < 0 {
		return errors.New("no such quant: " + quantID)
	}
	q := d.Quants[qi]
	if len(q.Files) == 0 { // before any side effect; dests[0] below is the model file
		return errors.New("this quant has no files to download")
	}
	if d.Gated && !e.hub.HasToken() {
		return errors.New("this model is gated: add your Hugging Face token (and accept the model's terms on its page) to download it")
	}
	fi := slices.IndexFunc(e.folders(), func(m ModelDir) bool { return strings.EqualFold(filepath.Clean(m.Path), filepath.Clean(folder)) })
	if fi < 0 {
		return errors.New("choose one of your model folders")
	}
	if !isDir(folder) {
		if err := os.MkdirAll(folder, 0o755); err != nil {
			return err
		}
	}
	e.rememberFolder(folder)

	files := append([]hf.File(nil), q.Files...)
	if withVision && len(d.MMProj) > 0 {
		files = append(files, d.MMProj[0])
	}
	dests := make([]string, len(files))
	for i, f := range files {
		var err error
		if dests[i], err = hf.LocalPath(folder, id, f); err != nil {
			return err
		}
	}
	key := id + "|" + q.ID
	ctx, cancel := context.WithCancel(context.Background())
	job := &ModelDownload{Key: key, Repo: id, Quant: q.ID, Label: q.Label, Folder: folder, State: "running", cancel: cancel, ctx: ctx, files: files, dests: dests}
	for _, f := range files {
		job.Total += f.Size
	}
	e.mu.Lock()
	if j, ok := e.jobs[key]; ok && j.State == "running" {
		e.mu.Unlock()
		cancel()
		return nil
	}
	e.jobs[key] = job
	e.mu.Unlock()

	e.runDownload(job, ctx, cancel)
	return nil
}

func (e *ExploreService) runDownload(job *ModelDownload, ctx context.Context, cancel context.CancelFunc) {
	go func() {
		defer cancel()
		var before int64
		for i, f := range job.files {
			dest := job.dests[i]
			e.mu.Lock()
			job.File = filepath.Base(dest)
			e.mu.Unlock()
			u := e.hub.FileURL(job.Repo, f)
			err := hf.Fetch(ctx, modelClient, u, dest, f.Size, f.SHA256, e.hub.AuthHeader(u), func(n int64) {
				e.mu.Lock()
				if job.ctx == ctx {
					job.Done = before + n
				}
				e.mu.Unlock()
			})
			if err != nil {
				e.mu.Lock()
				if job.ctx != ctx {
					e.mu.Unlock()
					return
				}
				if ctx.Err() != nil {
					// PauseDownload changes the state before cancelling. Keep
					// that state so the UI can offer Resume instead of Retry.
					if job.State != "paused" {
						job.State, job.Error = "paused", "paused; resume continues where it stopped"
					}
				} else {
					job.State, job.Error = "failed", err.Error()
				}
				e.mu.Unlock()
				return
			}
			before += f.Size
		}
		e.mu.Lock()
		if job.ctx != ctx {
			e.mu.Unlock()
			return
		}
		job.State, job.Done, job.File = "done", job.Total, ""
		job.Path = job.dests[0]
		e.mu.Unlock()
	}()
}

// rememberFolder adds a folder (the default %USERPROFILE%\models) to the
// library's folders, so the download shows up in Models.
func (e *ExploreService) rememberFolder(p string) {
	if strings.EqualFold(filepath.Clean(p), filepath.Clean(libraryLMStudioDir())) {
		return
	}
	_, _ = e.st.update(func(set *Settings) {
		if !slices.ContainsFunc(set.ModelDirs, func(d string) bool { return strings.EqualFold(filepath.Clean(d), filepath.Clean(p)) }) {
			set.ModelDirs = append(set.ModelDirs, p)
		}
	})
}

// Downloads lists this session's model downloads.
func (e *ExploreService) Downloads() []ModelDownload {
	e.mu.Lock()
	defer e.mu.Unlock()
	out := make([]ModelDownload, 0, len(e.jobs))
	for _, j := range e.jobs {
		c := *j
		c.cancel = nil
		out = append(out, c)
	}
	slices.SortFunc(out, func(a, b ModelDownload) int { return strings.Compare(a.Key, b.Key) })
	return out
}

// PauseDownload stops a download; its partial file stays so ResumeDownload
// can continue it with Hugging Face's Range support.
func (e *ExploreService) PauseDownload(key string) {
	e.mu.Lock()
	defer e.mu.Unlock()
	if j, ok := e.jobs[key]; ok && j.cancel != nil && j.State == "running" {
		pauseModelDownload(j)
	}
}

// CancelDownload is kept for older generated clients; pausing is the safe
// cancellation behavior because it keeps the partial file.
func (e *ExploreService) CancelDownload(key string) { e.PauseDownload(key) }

// ResumeDownload restarts a paused or failed download from its .part files.
func (e *ExploreService) ResumeDownload(key string) error {
	e.mu.Lock()
	j, ok := e.jobs[key]
	if !ok {
		e.mu.Unlock()
		return errors.New("unknown download")
	}
	if j.State == "running" {
		e.mu.Unlock()
		return nil
	}
	if len(j.files) == 0 || len(j.files) != len(j.dests) {
		e.mu.Unlock()
		return errors.New("download cannot be resumed")
	}
	ctx, cancel := context.WithCancel(context.Background())
	resumeModelDownload(j, ctx, cancel)
	e.mu.Unlock()
	e.runDownload(j, ctx, cancel)
	return nil
}

func pauseModelDownload(j *ModelDownload) {
	j.State, j.Error = "paused", "paused; resume continues where it stopped"
	j.cancel()
}

func resumeModelDownload(j *ModelDownload, ctx context.Context, cancel context.CancelFunc) {
	j.State, j.Error, j.cancel, j.ctx = "running", "", cancel, ctx
}

// Readme returns the model's README (Markdown, front matter removed), or
// "" if it has none. Cached for the session.
func (e *ExploreService) Readme(id string) (string, error) {
	e.mu.Lock()
	r, ok := e.readmes[id]
	e.mu.Unlock()
	if ok {
		return r, nil
	}
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	r, err := e.hub.Readme(ctx, id)
	if err != nil {
		return "", err
	}
	e.mu.Lock()
	e.readmes[id] = r
	e.mu.Unlock()
	return r, nil
}

// OpenLink opens a link from a README in the user's browser. Only http(s)
// links are opened.
func (e *ExploreService) OpenLink(raw string) error {
	u, err := url.Parse(raw)
	if err != nil || (u.Scheme != "https" && u.Scheme != "http") || u.Host == "" {
		return errors.New("not a web link")
	}
	return application.Get().Browser.OpenURL(u.String())
}

// OpenWeb opens a model's Hugging Face page in the browser (only for a
// model the user opened in Explore).
func (e *ExploreService) OpenWeb(id string) error {
	e.mu.Lock()
	d, ok := e.details[id]
	e.mu.Unlock()
	if !ok {
		return errors.New("unknown model")
	}
	return application.Get().Browser.OpenURL(d.WebURL)
}

func libraryLMStudioDir() string { return library.LMStudioModelsDir() }
