package main

import (
	"context"
	"errors"
	"fmt"
	"path/filepath"
	"strings"
	"time"

	"github.com/packstring/packstring/internal/hf"
	"github.com/packstring/packstring/internal/secret"
)

// HFAccount is what the UI shows about the Hugging Face token. The token
// itself never leaves the Go side.
type HFAccount struct {
	SignedIn bool   `json:"signedIn"`
	User     string `json:"user"`
	Error    string `json:"error"` // e.g. the stored token couldn't be read
}

func tokenFile() secret.File {
	dir, err := appDataDir()
	if err != nil {
		dir = "."
	}
	return secret.File{Path: filepath.Join(dir, "hf-token.bin")}
}

// loadToken reads the saved token at startup.
func (e *ExploreService) loadToken() {
	t, err := tokenFile().Load()
	switch {
	case errors.Is(err, secret.ErrNotSet):
	case err != nil:
		e.mu.Lock()
		e.tokenErr = "the saved Hugging Face token couldn't be read; add it again"
		e.mu.Unlock()
	default:
		e.hub.SetToken(t)
	}
}

// Account reports whether a Hugging Face token is set, and for whom.
func (e *ExploreService) Account() HFAccount {
	e.mu.Lock()
	defer e.mu.Unlock()
	return HFAccount{SignedIn: e.hub.HasToken(), User: e.st.get().HFUser, Error: e.tokenErr}
}

// SetToken checks a token with Hugging Face, then saves it encrypted
// (Windows DPAPI, this user only) and uses it from now on. Read access is
// enough: Packstring only reads models.
func (e *ExploreService) SetToken(token string) (HFAccount, error) {
	token = strings.TrimSpace(token)
	if token == "" {
		return e.Account(), errors.New("paste a token first")
	}
	if !strings.HasPrefix(token, "hf_") {
		return e.Account(), errors.New(`Hugging Face tokens start with "hf_"`)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	user, err := e.hub.WhoAmI(ctx, token)
	if err != nil {
		if errors.Is(err, hf.ErrBadToken) {
			return e.Account(), errors.New("Hugging Face didn't accept this token: check it was copied in full and hasn't been revoked")
		}
		return e.Account(), err
	}
	if err := tokenFile().Save(token); err != nil {
		return e.Account(), err
	}
	e.hub.SetToken(token)
	if _, err := e.st.update(func(set *Settings) { set.HFUser = user }); err != nil {
		return e.Account(), fmt.Errorf("token saved, but the settings file couldn't be written: %w", err)
	}
	e.mu.Lock()
	e.tokenErr = ""
	e.resetGatedFits()
	e.mu.Unlock()
	return e.Account(), nil
}

// ClearToken forgets the token (and deletes the saved copy).
func (e *ExploreService) ClearToken() (HFAccount, error) {
	e.hub.SetToken("")
	err := tokenFile().Delete()
	if _, uerr := e.st.update(func(set *Settings) { set.HFUser = "" }); uerr != nil && err == nil {
		err = uerr
	}
	e.mu.Lock()
	e.tokenErr = ""
	e.resetGatedFits()
	e.mu.Unlock()
	return e.Account(), err
}

// resetGatedFits makes gated repos' quants get sized again with the new
// access. Callers hold e.mu.
func (e *ExploreService) resetGatedFits() {
	for key := range e.fits {
		id, _, _ := strings.Cut(key, "|")
		if e.details[id].Gated {
			delete(e.fits, key)
		}
	}
}
