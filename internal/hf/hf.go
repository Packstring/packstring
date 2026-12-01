// Package hf finds and downloads GGUF models on Hugging Face: search,
// a repo's quantisations, and resumable, checksum-verified downloads.
// No account is needed for public models; gated ones are reported so the
// UI can send the user to the web page.
package hf

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"path"
	"regexp"
	"sort"
	"strings"
	"sync"
)

// DefaultBase is Hugging Face.
const DefaultBase = "https://huggingface.co"

// Client talks to the Hugging Face Hub API.
type Client struct {
	HTTP *http.Client
	Base string // DefaultBase, or a test server

	mu    sync.RWMutex
	token string // user access token for gated models; "" = anonymous
}

func (c *Client) base() string {
	if c.Base == "" {
		return DefaultBase
	}
	return strings.TrimRight(c.Base, "/")
}

// SetToken sets (or with "" clears) the access token used for requests.
func (c *Client) SetToken(t string) {
	c.mu.Lock()
	c.token = strings.TrimSpace(t)
	c.mu.Unlock()
}

// HasToken reports whether a token is set.
func (c *Client) HasToken() bool {
	c.mu.RLock()
	defer c.mu.RUnlock()
	return c.token != ""
}

// AuthHeader returns the Authorization value for rawURL: the token, but
// only when rawURL is on Hugging Face's own host. It is never sent anywhere
// else (Go's client also drops it on redirects to other domains, such as
// Hugging Face's CDN).
func (c *Client) AuthHeader(rawURL string) string {
	c.mu.RLock()
	t := c.token
	c.mu.RUnlock()
	if t == "" {
		return ""
	}
	u, err := url.Parse(rawURL)
	b, berr := url.Parse(c.base())
	if err != nil || berr != nil || !strings.EqualFold(u.Hostname(), b.Hostname()) || u.Scheme != b.Scheme {
		return ""
	}
	return "Bearer " + t
}

func (c *Client) newRequest(ctx context.Context, method, u string) (*http.Request, error) {
	req, err := http.NewRequestWithContext(ctx, method, u, nil)
	if err != nil {
		return nil, err
	}
	req.Header.Set("User-Agent", "Packstring")
	if a := c.AuthHeader(u); a != "" {
		req.Header.Set("Authorization", a)
	}
	return req, nil
}

// ErrBadToken means Hugging Face rejected the token.
var ErrBadToken = errors.New("Hugging Face didn't accept this token")

// WhoAmI checks a token and returns the account name it belongs to. It
// doesn't change the client's own token.
func (c *Client) WhoAmI(ctx context.Context, token string) (string, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, c.base()+"/api/whoami-v2", nil)
	if err != nil {
		return "", err
	}
	req.Header.Set("User-Agent", "Packstring")
	req.Header.Set("Authorization", "Bearer "+strings.TrimSpace(token))
	resp, err := c.HTTP.Do(req)
	if err != nil {
		return "", err
	}
	defer resp.Body.Close()
	if resp.StatusCode == http.StatusUnauthorized || resp.StatusCode == http.StatusForbidden {
		return "", ErrBadToken
	}
	if resp.StatusCode != http.StatusOK {
		return "", fmt.Errorf("Hugging Face: %s", resp.Status)
	}
	var who struct {
		Name string `json:"name"`
	}
	if err := json.NewDecoder(io.LimitReader(resp.Body, 1<<20)).Decode(&who); err != nil {
		return "", err
	}
	return who.Name, nil
}

// ResolveURL asks Hugging Face where a file really is (a signed CDN link),
// sending the token only to Hugging Face and not following the redirect.
// The signed link works without the token, so tools that would send their
// auth header everywhere (like gguf-parser) can read gated files safely.
func (c *Client) ResolveURL(ctx context.Context, id string, f File) (string, error) {
	u := c.FileURL(id, f)
	req, err := c.newRequest(ctx, http.MethodHead, u)
	if err != nil {
		return "", err
	}
	noFollow := *c.HTTP
	noFollow.CheckRedirect = func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }
	resp, err := noFollow.Do(req)
	if err != nil {
		return "", err
	}
	resp.Body.Close()
	switch {
	case resp.StatusCode >= 300 && resp.StatusCode < 400:
		loc, err := resp.Location()
		if err != nil {
			return "", err
		}
		return loc.String(), nil
	case resp.StatusCode == http.StatusOK:
		return u, nil
	case resp.StatusCode == http.StatusUnauthorized || resp.StatusCode == http.StatusForbidden:
		return "", errors.New("no access: add a Hugging Face token and accept the model's terms on its page")
	}
	return "", fmt.Errorf("Hugging Face: %s", resp.Status)
}

func (c *Client) getJSON(ctx context.Context, u string, v any) error {
	req, err := c.newRequest(ctx, http.MethodGet, u)
	if err != nil {
		return err
	}
	resp, err := c.HTTP.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return fmt.Errorf("Hugging Face: %s", resp.Status)
	}
	return json.NewDecoder(io.LimitReader(resp.Body, 32<<20)).Decode(v)
}

// Repo is one search result.
type Repo struct {
	ID        string   `json:"id"`     // "unsloth/Qwen3.8-27B-GGUF"
	Author    string   `json:"author"` // "unsloth"
	Name      string   `json:"name"`   // "Qwen3.8-27B-GGUF"
	Downloads int      `json:"downloads"`
	Likes     int      `json:"likes"`
	Updated   string   `json:"updated"`
	Gated     bool     `json:"gated"` // needs an account and accepted terms
	Pipeline  string   `json:"pipeline"`
	Tags      []string `json:"tags"`
	Vision    bool     `json:"vision"`
}

type apiModel struct {
	ID           string          `json:"id"`
	Author       string          `json:"author"`
	Downloads    int             `json:"downloads"`
	Likes        int             `json:"likes"`
	LastModified string          `json:"lastModified"`
	Gated        json.RawMessage `json:"gated"`   // false, or "auto"/"manual"
	License      any             `json:"license"` // a string or a list of strings
	CardData     *struct {
		License any `json:"license"`
	} `json:"cardData"`
	Pipeline string   `json:"pipeline_tag"`
	Tags     []string `json:"tags"`
	GGUF     *struct {
		Total        int64  `json:"total"`
		Architecture string `json:"architecture"`
		ContextLen   int    `json:"context_length"`
		ChatTemplate string `json:"chat_template"`
	} `json:"gguf"`
	Siblings []struct {
		Path string `json:"rfilename"`
		Size int64  `json:"size"`
		LFS  *struct {
			SHA256 string `json:"sha256"`
		} `json:"lfs"`
	} `json:"siblings"`
}

func (m apiModel) repo() Repo {
	r := Repo{
		ID: m.ID, Author: m.Author, Downloads: m.Downloads, Likes: m.Likes,
		Updated: m.LastModified, Pipeline: m.Pipeline, Tags: m.Tags,
	}
	if i := strings.Index(m.ID, "/"); i >= 0 {
		if r.Author == "" {
			r.Author = m.ID[:i]
		}
		r.Name = m.ID[i+1:]
	} else {
		r.Name = m.ID
	}
	g := strings.TrimSpace(string(m.Gated))
	r.Gated = g != "" && g != "false" && g != "null"
	r.Vision = m.Pipeline == "image-text-to-text" || hasTag(m.Tags, "vision") || hasTag(m.Tags, "multimodal")
	return r
}

func hasTag(tags []string, t string) bool {
	for _, x := range tags {
		if strings.EqualFold(x, t) {
			return true
		}
	}
	return false
}

// Sorts the search supports.
var sorts = map[string]bool{"trendingScore": true, "downloads": true, "likes": true, "lastModified": true}

// SearchOptions narrows a GGUF search. An empty Task leaves the pipeline tag
// unfiltered; MoeOnly adds the Hub's MoE filter.
type SearchOptions struct {
	Task    string
	MoeOnly bool
}

// Search finds GGUF repos. An empty query lists them by sortBy (default
// trending), which stands in for LM Studio's staff picks. The optional
// options argument keeps callers that only need the old search working.
func (c *Client) Search(ctx context.Context, query, sortBy string, limit int, options ...SearchOptions) ([]Repo, error) {
	if !sorts[sortBy] {
		sortBy = "trendingScore"
	}
	if limit <= 0 || limit > 100 {
		limit = 40
	}
	var opt SearchOptions
	if len(options) > 0 {
		opt = options[0]
	}
	if !SearchTasks[opt.Task] {
		opt.Task = "" // unknown task: search everything rather than send it on
	}
	tasks := []string{opt.Task}
	if opt.Task == "feature-extraction" {
		// Embedding repos use both tags on the Hub; merge them below.
		tasks = []string{"feature-extraction", "sentence-similarity"}
	}

	lists := make([][]Repo, 0, len(tasks))
	for _, task := range tasks {
		ms, err := c.search(ctx, query, sortBy, limit, task, opt.MoeOnly)
		if err != nil {
			return nil, err
		}
		lists = append(lists, ms)
	}
	return interleave(lists, limit), nil
}

// SearchTasks are the Hub pipeline tags Explore can filter by: the tasks
// llama.cpp can serve.
var SearchTasks = map[string]bool{
	"": true, "text-generation": true, "image-text-to-text": true, "feature-extraction": true,
	"text-ranking": true, "automatic-speech-recognition": true, "text-to-speech": true,
}

// interleave merges ranked lists turn by turn, dropping repeats, so both
// halves of a merged search (feature-extraction + sentence-similarity) keep
// their best results near the top, and stops at limit.
func interleave(lists [][]Repo, limit int) []Repo {
	seen := map[string]bool{}
	var out []Repo
	for i := 0; len(out) < limit; i++ {
		more := false
		for _, l := range lists {
			if i >= len(l) {
				continue
			}
			more = true
			if m := l[i]; !seen[m.ID] && len(out) < limit {
				seen[m.ID] = true
				out = append(out, m)
			}
		}
		if !more {
			break
		}
	}
	return out
}

func (c *Client) search(ctx context.Context, query, sortBy string, limit int, task string, moeOnly bool) ([]Repo, error) {
	q := url.Values{}
	q.Set("filter", "gguf")
	if moeOnly {
		q.Add("filter", "moe")
	}
	if task != "" {
		q.Set("pipeline_tag", task)
	}
	q.Set("sort", sortBy)
	q.Set("direction", "-1")
	q.Set("limit", fmt.Sprint(limit))
	q.Set("full", "true")
	if s := strings.TrimSpace(query); s != "" {
		q.Set("search", s)
	}
	var ms []apiModel
	if err := c.getJSON(ctx, c.base()+"/api/models?"+q.Encode(), &ms); err != nil {
		return nil, err
	}
	out := make([]Repo, 0, len(ms))
	for _, m := range ms {
		out = append(out, m.repo())
	}
	return out, nil
}

// File is one file in a repo.
type File struct {
	Path   string `json:"path"` // path in the repo, e.g. "BF16/x-00001-of-00002.gguf"
	Size   int64  `json:"size"`
	SHA256 string `json:"sha256"`
}

// Quant is one downloadable model variant: a single .gguf, or the shards
// of a split one.
type Quant struct {
	ID      string `json:"id"`    // file path without shard suffix/.gguf; unique in the repo
	Label   string `json:"label"` // e.g. "Q4_K_M", "UD-Q4_K_XL"; the file name if no quant is found
	Files   []File `json:"files"`
	SizeMiB int    `json:"sizeMiB"`
	Bytes   int64  `json:"bytes"`
}

// Detail is a repo with its quants.
type Detail struct {
	Repo
	Params    int64   `json:"params"`
	Arch      string  `json:"arch"`
	MaxCtx    int     `json:"maxCtx"`
	License   string  `json:"license"`
	Tools     bool    `json:"tools"`
	Reasoning bool    `json:"reasoning"`
	Quants    []Quant `json:"quants"`  // smallest first
	Helpers   []Quant `json:"helpers"` // other GGUFs (draft/MTP heads): not offered as downloads
	MMProj    []File  `json:"mmproj"`  // vision projectors
	WebURL    string  `json:"webURL"`
}

var (
	shardRE = regexp.MustCompile(`(?i)-(\d{5})-of-(\d{5})\.gguf$`)
	quantRE = regexp.MustCompile(`(?i)(?:UD-)?(?:I?Q[1-8](?:_[A-Z0-9]+)*|TQ[12]_0|MXFP4(?:_MOE)?|BF16|F16|F32)`)
)

// isMMProj reports a vision projector file: "mmproj" as a whole part of the
// name, so "mmproj-F16.gguf" and "Ternary-Bonsai-2.5-27B-mmproj-BF16.gguf"
// both count, but not a model that merely contains the letters.
func isMMProj(p string) bool {
	name := strings.ToLower(path.Base(p))
	if !strings.Contains(name, "mmproj") {
		return false // most files: skip splitting the name
	}
	for _, part := range strings.FieldsFunc(name, func(r rune) bool { return r == '-' || r == '_' || r == '.' }) {
		if part == "mmproj" {
			return true
		}
	}
	return false
}

// skip reports files that are GGUF but not a standalone model: vision
// projectors (handled separately), draft/MTP heads and imatrix data.
func skip(p string) bool {
	low := strings.ToLower(path.Base(p))
	dir := strings.ToLower(path.Dir(p))
	return isMMProj(p) || strings.HasPrefix(low, "mtp-") || dir == "mtp" ||
		strings.Contains(low, "imatrix")
}

// Detail lists a repo's quants with sizes and SHA-256s.
func (c *Client) Detail(ctx context.Context, id string) (Detail, error) {
	if !validID(id) {
		return Detail{}, fmt.Errorf("not a Hugging Face model id: %q", id)
	}
	var m apiModel
	if err := c.getJSON(ctx, c.base()+"/api/models/"+id+"?blobs=true", &m); err != nil {
		return Detail{}, err
	}
	license := licenseText(m.License)
	if license == "" && m.CardData != nil {
		license = licenseText(m.CardData.License)
	}
	d := Detail{Repo: m.repo(), License: license, WebURL: DefaultBase + "/" + id}
	if m.GGUF != nil {
		d.Params, d.Arch, d.MaxCtx = m.GGUF.Total, m.GGUF.Architecture, m.GGUF.ContextLen
		t := m.GGUF.ChatTemplate
		d.Tools = strings.Contains(t, "tools") || strings.Contains(t, "tool_call")
		d.Reasoning = strings.Contains(t, "<think>") || strings.Contains(t, "enable_thinking") || strings.Contains(t, "reasoning")
	}
	byID := map[string]*Quant{}
	for _, s := range m.Siblings {
		if !strings.EqualFold(path.Ext(s.Path), ".gguf") {
			continue
		}
		f := File{Path: s.Path, Size: s.Size}
		if s.LFS != nil {
			f.SHA256 = s.LFS.SHA256
		}
		if isMMProj(s.Path) {
			d.MMProj = append(d.MMProj, f)
			continue
		}
		if skip(s.Path) {
			continue
		}
		// Strip the shard suffix (which includes .gguf) or just .gguf.
		qid := shardRE.ReplaceAllString(s.Path, "")
		if qid == s.Path {
			qid = s.Path[:len(s.Path)-len(".gguf")]
		}
		q := byID[qid]
		if q == nil {
			q = &Quant{ID: qid, Label: quantLabel(path.Base(qid))}
			byID[qid] = q
		}
		q.Files = append(q.Files, f)
	}
	if len(d.MMProj) > 0 {
		d.Vision = true
	}
	for _, q := range byID {
		sort.Slice(q.Files, func(i, j int) bool { return q.Files[i].Path < q.Files[j].Path })
		var total int64
		for _, f := range q.Files {
			total += f.Size
		}
		q.SizeMiB, q.Bytes = int(total>>20), total
		d.Quants = append(d.Quants, *q)
	}
	d.Quants, d.Helpers = splitHelpers(d.Quants)
	labelVariants(d.Quants)
	sort.Slice(d.Quants, func(i, j int) bool { return d.Quants[i].Bytes < d.Quants[j].Bytes })
	// Prefer F16 for the projector (good quality, half the size of F32).
	sort.SliceStable(d.MMProj, func(i, j int) bool { return mmprojRank(d.MMProj[i].Path) < mmprojRank(d.MMProj[j].Path) })
	return d, nil
}

// quantSpan finds the last quantisation in a file name, widened to whole
// "-"/"."-separated parts, so a maker's prefix stays with it: "PTQ1_0" in
// "Ternary-Bonsai-2.5-27B-PTQ1_0-mtp", not just "TQ1_0".
func quantSpan(name string) (start, end int, ok bool) {
	loc := quantRE.FindAllStringIndex(name, -1)
	if len(loc) == 0 {
		return 0, 0, false
	}
	start, end = loc[len(loc)-1][0], loc[len(loc)-1][1]
	for start > 0 && name[start-1] != '-' && name[start-1] != '.' {
		start--
	}
	for end < len(name) && name[end] != '-' && name[end] != '.' {
		end++
	}
	return start, end, true
}

// modelBase is a quant's file name without its quantisation:
// "Inkling-2-Mini-UD-Q4_K_M" -> "inkling-2-mini".
func modelBase(id string) string {
	name := path.Base(id)
	if start, _, ok := quantSpan(name); ok {
		name = name[:start]
	}
	return strings.ToLower(strings.TrimRight(name, "-_."))
}

// labelVariants tells apart quants that share a label: a repo may hold the
// same quantisation of several variants ("…-MAX-IQ4_XS", "…-MAX-MTP-IQ4_XS",
// "…-MAX-LOW-MTP-IQ4_XS"). Name parts common to the group are dropped and
// the rest is added: "IQ4_XS", "IQ4_XS · MTP", "IQ4_XS · LOW MTP".
func labelVariants(qs []Quant) {
	groups := map[string][]int{}
	for i, q := range qs {
		groups[q.Label] = append(groups[q.Label], i)
	}
	for _, idx := range groups {
		if len(idx) < 2 {
			continue
		}
		parts := make([][]string, len(idx))
		count := map[string]int{}
		for k, i := range idx {
			name := path.Base(qs[i].ID)
			if start, end, ok := quantSpan(name); ok {
				name = name[:start] + name[end:]
			}
			seen := map[string]bool{}
			for _, p := range strings.FieldsFunc(name, func(r rune) bool { return r == '-' || r == '.' || r == '_' }) {
				lp := strings.ToLower(p)
				parts[k] = append(parts[k], p)
				if !seen[lp] {
					seen[lp] = true
					count[lp]++
				}
			}
		}
		for k, i := range idx {
			var extra []string
			seenExtra := map[string]bool{}
			for _, p := range parts[k] {
				lp := strings.ToLower(p)
				if count[lp] < len(idx) && !seenExtra[lp] {
					seenExtra[lp] = true
					extra = append(extra, p)
				}
			}
			if len(extra) > 0 {
				qs[i].Label += " · " + strings.Join(extra, " ")
			}
		}
	}
}

// splitHelpers keeps the repo's main model: the base name most files
// share. Files with another base (draft heads such as
// "dspark-Inkling-2-Mini-Q8_0", MTP heads) become helpers. With a tie, all
// stay.
func splitHelpers(qs []Quant) (main, helpers []Quant) {
	count := map[string]int{}
	for _, q := range qs {
		count[modelBase(q.ID)]++
	}
	best, bestN, tie := "", 0, false
	for b, n := range count {
		switch {
		case n > bestN:
			best, bestN, tie = b, n, false
		case n == bestN:
			tie = true
		}
	}
	if tie || bestN < 2 {
		return qs, nil
	}
	for _, q := range qs {
		if modelBase(q.ID) == best {
			main = append(main, q)
		} else {
			helpers = append(helpers, q)
		}
	}
	return main, helpers
}

func mmprojRank(p string) int {
	low := strings.ToLower(p)
	switch {
	case strings.Contains(low, "f16") && !strings.Contains(low, "bf16"):
		return 0
	case strings.Contains(low, "bf16"):
		return 1
	case strings.Contains(low, "q8"):
		return 2
	case strings.Contains(low, "f32"):
		return 3
	}
	return 4
}

// quantLabel picks the quantisation name out of a file name
// ("Qwen3.8-27B-UD-Q4_K_XL" -> "UD-Q4_K_XL").
func quantLabel(name string) string {
	start, end, ok := quantSpan(name)
	if !ok {
		return name
	}
	return strings.ToUpper(name[start:end])
}

var idRE = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._-]*/[A-Za-z0-9][A-Za-z0-9._-]*$`)

func validID(id string) bool { return idRE.MatchString(id) && !strings.Contains(id, "..") }

// Readme returns a repo's README.md without its YAML front matter (the
// metadata block between --- lines), or "" if the repo has none.
func (c *Client) Readme(ctx context.Context, id string) (string, error) {
	if !validID(id) {
		return "", fmt.Errorf("not a Hugging Face model id: %q", id)
	}
	req, err := c.newRequest(ctx, http.MethodGet, c.base()+"/"+id+"/raw/main/README.md")
	if err != nil {
		return "", err
	}
	resp, err := c.HTTP.Do(req)
	if err != nil {
		return "", err
	}
	defer resp.Body.Close()
	if resp.StatusCode == http.StatusNotFound {
		return "", nil
	}
	if resp.StatusCode != http.StatusOK {
		return "", fmt.Errorf("README: %s", resp.Status)
	}
	b, err := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	if err != nil {
		return "", err
	}
	return stripFrontMatter(string(b)), nil
}

func stripFrontMatter(s string) string {
	s = strings.TrimPrefix(s, string(rune(0xFEFF))) // UTF-8 BOM
	norm := strings.ReplaceAll(s, "\r\n", "\n")
	if !strings.HasPrefix(norm, "---\n") {
		return s
	}
	if end := strings.Index(norm[4:], "\n---"); end >= 0 {
		rest := norm[4+end+4:]
		if i := strings.IndexByte(rest, '\n'); i >= 0 {
			return strings.TrimLeft(rest[i+1:], "\n")
		}
		return ""
	}
	return s
}

// FileURL is where a repo file downloads from (Hugging Face redirects to
// its CDN).
func (c *Client) FileURL(id string, f File) string {
	parts := strings.Split(f.Path, "/")
	for i, p := range parts {
		parts[i] = url.PathEscape(p)
	}
	return c.base() + "/" + id + "/resolve/main/" + strings.Join(parts, "/")
}

// licenseText turns Hugging Face's licence metadata, which is either a string
// or a list of strings, into display text such as "apache-2.0, mit".
func licenseText(v any) string {
	switch t := v.(type) {
	case string:
		return strings.TrimSpace(t)
	case []any:
		var parts []string
		for _, item := range t {
			if s, ok := item.(string); ok && strings.TrimSpace(s) != "" {
				parts = append(parts, strings.TrimSpace(s))
			}
		}
		return strings.Join(parts, ", ")
	}
	return ""
}
