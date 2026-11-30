package swapclient

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"time"

	"github.com/packstring/packstring/internal/hostapi"
)

// LoadTimeout bounds how long a load may take before it counts as failed.
const LoadTimeout = 30 * time.Minute

// Controller loads and unloads models on one llama-swap through its HTTP
// API, the same calls the desktop's Lanes page makes. It never edits
// config.yaml or restarts llama-swap. It satisfies adminapi.Controller.
type Controller struct {
	// Base is llama-swap's base URL, such as http://127.0.0.1:8080.
	Base string
	// Models lists the configured model IDs.
	Models func() ([]string, error)
	// Client makes the requests; nil uses http.DefaultClient. Timeouts come
	// from each call's context.
	Client *http.Client

	mu      sync.Mutex
	loading map[string]bool
	loadErr map[string]string
}

func (c *Controller) base() string { return strings.TrimRight(c.Base, "/") }

func (c *Controller) client() *http.Client {
	if c.Client != nil {
		return c.Client
	}
	return http.DefaultClient
}

// ModelIDs lists the configured models.
func (c *Controller) ModelIDs() ([]string, error) {
	if c.Models == nil {
		return nil, errors.New("model list is unavailable")
	}
	return c.Models()
}

// Unload stops one model.
func (c *Controller) Unload(ctx context.Context, id string) error {
	c.mu.Lock()
	delete(c.loadErr, id)
	c.mu.Unlock()
	return c.request(ctx, http.MethodPost, c.base()+"/api/models/unload/"+url.PathEscape(id))
}

// StartLoad checks llama-swap is up, then requests the model's own /health
// through /upstream/{model}/, which makes llama-swap start it. llama-swap
// has no separate load endpoint. done gets the outcome when the model is
// ready or the load failed.
func (c *Controller) StartLoad(id string, done func(error)) error {
	if err := c.checkUp(); err != nil {
		return fmt.Errorf("llama-swap isn't answering: %w", err)
	}
	c.mu.Lock()
	if c.loading[id] {
		c.mu.Unlock()
		return hostapi.ErrAlreadyLoading
	}
	if c.loading == nil {
		c.loading, c.loadErr = map[string]bool{}, map[string]string{}
	}
	c.loading[id] = true
	delete(c.loadErr, id)
	c.mu.Unlock()
	go func() {
		ctx, cancel := context.WithTimeout(context.Background(), LoadTimeout)
		defer cancel()
		err := c.request(ctx, http.MethodGet, c.base()+"/upstream/"+url.PathEscape(id)+"/health")
		c.mu.Lock()
		delete(c.loading, id)
		if err != nil {
			c.loadErr[id] = err.Error()
		}
		c.mu.Unlock()
		if done != nil {
			done(err)
		}
	}()
	return nil
}

func (c *Controller) checkUp() error {
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	return c.request(ctx, http.MethodGet, c.base()+"/health")
}

// LoadErrors returns the last load failure per model, cleared by a later
// load or unload of that model.
func (c *Controller) LoadErrors() map[string]string {
	c.mu.Lock()
	defer c.mu.Unlock()
	out := make(map[string]string, len(c.loadErr))
	for id, e := range c.loadErr {
		out[id] = e
	}
	return out
}

func (c *Controller) request(ctx context.Context, method, u string) error {
	req, err := http.NewRequestWithContext(ctx, method, u, nil)
	if err != nil {
		return err
	}
	resp, err := c.client().Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode >= 300 {
		b, _ := io.ReadAll(io.LimitReader(resp.Body, 2048))
		return fmt.Errorf("llama-swap: %s: %s", resp.Status, strings.TrimSpace(string(b)))
	}
	_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 1<<20))
	return nil
}
