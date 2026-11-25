package main

import (
	"context"
	"errors"
	"strings"
	"sync"
	"time"

	"github.com/wailsapp/wails/v3/pkg/application"

	"github.com/packstring/packstring/internal/configstore"
	"github.com/packstring/packstring/internal/logstore"
)

// ConfigChangedEvent fires when config.yaml changes on disk (any source).
const ConfigChangedEvent = "config:changed"

func init() {
	application.RegisterEvent[configstore.Doc](ConfigChangedEvent)
}

// ConfigView is everything the Config page needs after a load or save.
type ConfigView struct {
	Doc      configstore.Doc            `json:"doc"`
	Problems []configstore.Problem      `json:"problems"`
	Models   []configstore.ModelSummary `json:"models"`
}

// SaveResult reports the outcome of a save attempt.
type SaveResult struct {
	Saved    bool                  `json:"saved"`
	Conflict bool                  `json:"conflict"` // file changed on disk since load; nothing written
	Problems []configstore.Problem `json:"problems"` // blocking problems (nothing written) or warnings
	BackupID string                `json:"backupId"` // automatic backup made by this save
	View     ConfigView            `json:"view"`
}

// ConfigService exposes config.yaml loading, validation and saving to the UI.
type ConfigService struct {
	sup   *SupervisorService
	lanes *LanesService // set by main; restores models after a reload

	mu     sync.Mutex
	cancel context.CancelFunc
	path   string

	// saveMu makes each save's "file unchanged since it was read?" check
	// and its write one step, so two saves at once (Add model, Move, the
	// editor, a queued "save when idle") can't both pass the check and have
	// the second silently overwrite the first. The loser gets a conflict.
	saveMu sync.Mutex

	rejectMu     sync.Mutex
	rejectCancel context.CancelFunc
	rejectCtx    context.Context
}

func NewConfigService(sup *SupervisorService) *ConfigService { return &ConfigService{sup: sup} }

func (c *ConfigService) store() (*configstore.Store, error) {
	p := c.sup.Info().Config
	if p == "" {
		return nil, errors.New("no config file: check Settings")
	}
	return configstore.New(p), nil
}

// ServiceStartup starts watching the config file for outside changes.
func (c *ConfigService) ServiceStartup(context.Context, application.ServiceOptions) error {
	c.rewatch()
	return nil
}

// ServiceShutdown stops the watcher.
func (c *ConfigService) ServiceShutdown() error {
	c.mu.Lock()
	if c.cancel != nil {
		c.cancel()
	}
	c.mu.Unlock()
	c.rejectMu.Lock()
	if c.rejectCancel != nil {
		c.rejectCancel()
		c.rejectCancel = nil
		c.rejectCtx = nil
	}
	c.rejectMu.Unlock()
	return nil
}

// rewatch (re)starts the watcher if the config path changed (e.g. new settings).
func (c *ConfigService) rewatch() {
	st, err := c.store()
	if err != nil {
		return
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	if st.Path == c.path {
		return
	}
	if c.cancel != nil {
		c.cancel()
	}
	ctx, cancel := context.WithCancel(context.Background())
	c.cancel, c.path = cancel, st.Path
	go st.Watch(ctx, 2*time.Second, func(d configstore.Doc) {
		// llama-swap reloads it too, stopping every model: not a crash.
		if c.lanes != nil {
			c.lanes.expectStop(c.lanes.RunningIDs()...)
		}
		logEvent("", logstore.Info, "config.yaml changed on disk")
		if app := application.Get(); app != nil {
			app.Event.Emit(ConfigChangedEvent, d)
		}
	})
}

func view(d configstore.Doc) ConfigView {
	ms, _ := configstore.Models(d.Text)
	return ConfigView{Doc: d, Problems: configstore.Validate([]byte(d.Text)), Models: ms}
}

// Load reads config.yaml with its schema problems and model list.
func (c *ConfigService) Load() (ConfigView, error) {
	c.rewatch()
	st, err := c.store()
	if err != nil {
		return ConfigView{}, err
	}
	d, err := st.Load()
	if err != nil {
		return ConfigView{}, err
	}
	return view(d), nil
}

// History lists saved config versions, newest first.
func (c *ConfigService) History() ([]configstore.Version, error) {
	c.saveMu.Lock()
	defer c.saveMu.Unlock()
	st, err := c.store()
	if err != nil {
		return nil, err
	}
	return st.History()
}

// ReadVersion returns the text of one saved config version.
func (c *ConfigService) ReadVersion(id string) (string, error) {
	c.saveMu.Lock()
	defer c.saveMu.Unlock()
	st, err := c.store()
	if err != nil {
		return "", err
	}
	b, err := st.Read(id)
	if err != nil {
		return "", err
	}
	return string(b), nil
}

// Snapshot saves the current config as a named version without changing it.
func (c *ConfigService) Snapshot(name string) (configstore.Version, error) {
	c.saveMu.Lock()
	defer c.saveMu.Unlock()
	st, err := c.store()
	if err != nil {
		return configstore.Version{}, err
	}
	v, err := st.Snapshot(name)
	if err != nil {
		logEvent("", logstore.Error, "Saving config.yaml snapshot failed: %v", err)
		return configstore.Version{}, err
	}
	logEvent("", logstore.Info, "Saved config.yaml snapshot %q", v.Name)
	return v, nil
}

// RenameSnapshot changes a named snapshot's display name.
func (c *ConfigService) RenameSnapshot(id, name string) error {
	c.saveMu.Lock()
	defer c.saveMu.Unlock()
	st, err := c.store()
	if err != nil {
		return err
	}
	return st.Rename(id, name)
}

// DeleteSnapshot removes a named snapshot.
func (c *ConfigService) DeleteSnapshot(id string) error {
	c.saveMu.Lock()
	defer c.saveMu.Unlock()
	st, err := c.store()
	if err != nil {
		return err
	}
	return st.Delete(id)
}

// Validate checks text against the schema only (fast; for live feedback).
func (c *ConfigService) Validate(text string) []configstore.Problem {
	return configstore.Validate([]byte(text))
}

// CheckWithLlamaSwap runs the schema check plus `llama-swap -validate`.
func (c *ConfigService) CheckWithLlamaSwap(text string) ([]configstore.Problem, error) {
	probs := configstore.Validate([]byte(text))
	if bin := c.sup.Info().Binary; bin != "" {
		more, err := configstore.ValidateWithBinary(context.Background(), bin, []byte(text))
		if err != nil {
			return probs, err
		}
		probs = append(probs, more...)
	}
	return probs, nil
}

// Models lists the models in text (unsaved edits included).
func (c *ConfigService) Models(text string) ([]configstore.ModelSummary, error) {
	return configstore.Models(text)
}

// Save writes text if it passes validation. baseHash is the hash the edit
// started from; pass force=true to write even when validation finds problems
// (YAML syntax errors are never written) or to overwrite outside changes.
func (c *ConfigService) Save(text, baseHash string, force bool) (SaveResult, error) {
	var prev []string
	if c.lanes != nil {
		prev = c.lanes.RunningIDs()
	}
	res, err := c.save(text, baseHash, force)
	switch {
	case err != nil:
		logEvent("", logstore.Error, "Saving config.yaml failed: %v", err)
	case res.Saved:
		logEvent("", logstore.Info, "Saved config.yaml from the Config editor (%d warnings)", len(res.Problems))
	case res.Conflict:
		logEvent("", logstore.Warn, "Didn't save config.yaml: it changed on disk since it was opened")
	}
	if err == nil && res.Saved && c.lanes != nil {
		// llama-swap stops every model when it reloads the file; reload them.
		c.lanes.RestoreAfterReload(prev, "")
	}
	return res, err
}

// Restore validates and saves a saved config version like any other edit.
func (c *ConfigService) Restore(id, baseHash string) (SaveResult, error) {
	text, err := c.ReadVersion(id)
	if err != nil {
		return SaveResult{}, err
	}
	var prev []string
	if c.lanes != nil {
		prev = c.lanes.RunningIDs()
	}
	res, err := c.save(text, baseHash, false)
	switch {
	case err != nil:
		logEvent("", logstore.Error, "Restoring config.yaml failed: %v", err)
	case res.Saved:
		logEvent("", logstore.Info, "Restored config.yaml from version %s (%d warnings)", id, len(res.Problems))
	case res.Conflict:
		logEvent("", logstore.Warn, "Didn't restore config.yaml: it changed on disk since it was opened")
	}
	if err == nil && res.Saved && c.lanes != nil {
		c.lanes.RestoreAfterReload(prev, "")
	}
	return res, err
}

// save writes text without restoring models afterwards (callers that do
// their own restore, like the model save methods, use this).
func (c *ConfigService) save(text, baseHash string, force bool) (SaveResult, error) {
	c.saveMu.Lock()
	defer c.saveMu.Unlock()
	st, err := c.store()
	if err != nil {
		return SaveResult{}, err
	}
	// End the file with a newline, so text that other tools append (or
	// "echo >> config.yaml") starts on its own line.
	if text != "" && !strings.HasSuffix(text, "\n") {
		if strings.Contains(text, "\r\n") {
			text += "\r\n"
		} else {
			text += "\n"
		}
	}
	probs, err := c.CheckWithLlamaSwap(text)
	if err != nil {
		return SaveResult{}, err
	}
	for _, p := range probs {
		if p.Source == "yaml" {
			return SaveResult{Problems: probs}, nil // never write unparseable YAML
		}
	}
	if len(probs) > 0 && !force {
		return SaveResult{Problems: probs}, nil
	}
	if force {
		baseHash = ""
	}
	logSeq := int64(0)
	savedAt := time.Now()
	if oplog != nil {
		logSeq = oplog.LastSeq()
	}
	d, backupID, err := st.SaveWithBackup(text, baseHash)
	if errors.Is(err, configstore.ErrConflict) {
		return SaveResult{Conflict: true, Problems: probs}, nil
	}
	if err != nil {
		return SaveResult{}, err
	}
	// llama-swap runs with -watch-config, so it reloads on its own.
	res := SaveResult{Saved: true, Problems: probs, BackupID: backupID, View: view(d)}
	if backupID != "" {
		c.watchForConfigRejection(backupID, d.Hash, logSeq, savedAt)
	}
	return res, nil
}

// watchForConfigRejection watches the proxy stream briefly after a save.
// llama-swap reports a rejected hot reload there, while supervisor status and
// model diagnostics cannot distinguish it from an ordinary stop or crash.
func (c *ConfigService) watchForConfigRejection(backupID, currentHash string, seq int64, savedAt time.Time) {
	if oplog == nil {
		return
	}
	ctx, cancel := context.WithCancel(context.Background())
	c.rejectMu.Lock()
	if c.rejectCancel != nil {
		c.rejectCancel()
	}
	c.rejectCancel = cancel
	c.rejectCtx = ctx
	c.rejectMu.Unlock()
	go func() {
		ticker := time.NewTicker(configRejectionPoll)
		defer ticker.Stop()
		defer func() {
			c.rejectMu.Lock()
			if c.rejectCtx == ctx {
				c.rejectCancel = nil
				c.rejectCtx = nil
			}
			c.rejectMu.Unlock()
		}()
		for {
			now := time.Now()
			entries := oplog.Since(seq, logstore.Filter{Sources: []string{logstore.Proxy}})
			if message, ok := detectConfigRejection(entries, savedAt, now); ok {
				emitConfigRejected(ConfigRejection{BackupID: backupID, CurrentHash: currentHash, Error: message})
				return
			}
			if configAccepted(entries, savedAt) {
				return // llama-swap took the new config
			}
			if now.Sub(savedAt) >= configRejectionWindow {
				return
			}
			select {
			case <-ctx.Done():
				return
			case <-ticker.C:
			}
		}
	}()
}

// SchemaJSON returns the vendored llama-swap schema for the editor.
func (c *ConfigService) SchemaJSON() string { return configstore.SchemaJSONText() }

// SchemaVersion is the llama-swap release the schema came from.
func (c *ConfigService) SchemaVersion() string { return configstore.SchemaVersion }
