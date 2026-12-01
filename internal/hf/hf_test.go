package hf

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
)

const detailJSON = `{
  "id": "unsloth/Qwen3.8-27B-GGUF", "author": "unsloth", "downloads": 7532043, "likes": 6271,
  "lastModified": "2026-11-12T02:15:52.000Z", "gated": false, "cardData": {"license": ["apache-2.0", "mit"]}, "tags": ["gguf", "imatrix"],
  "gguf": {"total": 27320697856, "architecture": "qwen35", "context_length": 262144,
           "chat_template": "{%- if tools %}<tool_call>{%- endif %}<think>"},
  "siblings": [
    {"rfilename": ".gitattributes", "size": 10},
    {"rfilename": "BF16/Qwen3.8-27B-BF16-00001-of-00002.gguf", "size": 300, "lfs": {"sha256": "a"}},
    {"rfilename": "BF16/Qwen3.8-27B-BF16-00002-of-00002.gguf", "size": 200, "lfs": {"sha256": "b"}},
    {"rfilename": "MTP/mtp-Qwen3.8-27B-Q4_0.gguf", "size": 5, "lfs": {"sha256": "c"}},
    {"rfilename": "Qwen3.8-27B-UD-Q4_K_XL.gguf", "size": 100, "lfs": {"sha256": "d"}},
    {"rfilename": "Qwen3.8-27B-Q8_0.gguf", "size": 150, "lfs": {"sha256": "e"}},
    {"rfilename": "imatrix_unsloth.gguf", "size": 3, "lfs": {"sha256": "f"}},
    {"rfilename": "mmproj-F32.gguf", "size": 9, "lfs": {"sha256": "g"}},
    {"rfilename": "mmproj-F16.gguf", "size": 5, "lfs": {"sha256": "h"}}
  ]
}`

func TestDetail(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/api/models/unsloth/Qwen3.8-27B-GGUF" || r.URL.Query().Get("blobs") != "true" {
			http.NotFound(w, r)
			return
		}
		fmt.Fprint(w, detailJSON)
	}))
	defer srv.Close()
	c := &Client{HTTP: srv.Client(), Base: srv.URL}
	d, err := c.Detail(context.Background(), "unsloth/Qwen3.8-27B-GGUF")
	if err != nil {
		t.Fatal(err)
	}
	var labels []string
	for _, q := range d.Quants {
		labels = append(labels, q.Label)
	}
	// Smallest first; MTP, imatrix and mmproj aren't quants; shards are one quant.
	if strings.Join(labels, ",") != "UD-Q4_K_XL,Q8_0,BF16" {
		t.Errorf("quants = %v", labels)
	}
	if bf := d.Quants[2]; len(bf.Files) != 2 || bf.ID != "BF16/Qwen3.8-27B-BF16" {
		t.Errorf("BF16 = %+v", bf)
	}
	if !d.Vision || len(d.MMProj) != 2 || d.MMProj[0].Path != "mmproj-F16.gguf" {
		t.Errorf("mmproj = %+v (F16 should come first)", d.MMProj)
	}
	if !d.Tools || !d.Reasoning || d.Arch != "qwen35" || d.MaxCtx != 262144 || d.License != "apache-2.0, mit" || d.Name != "Qwen3.8-27B-GGUF" {
		t.Errorf("detail = %+v", d)
	}
	if _, err := c.Detail(context.Background(), "../etc/passwd"); err == nil {
		t.Error("bad id accepted")
	}
}

func TestSearchFilters(t *testing.T) {
	tests := []struct {
		name string
		task string
	}{
		{name: "chat", task: "text-generation"},
		{name: "vision", task: "image-text-to-text"},
		{name: "rerankers", task: "text-ranking"},
		{name: "speech to text", task: "automatic-speech-recognition"},
		{name: "text to speech", task: "text-to-speech"},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if got := r.URL.Query().Get("pipeline_tag"); got != tc.task {
					t.Errorf("pipeline_tag = %q, want %q", got, tc.task)
				}
				if got := r.URL.Query()["filter"]; len(got) != 2 || got[0] != "gguf" || got[1] != "moe" {
					t.Errorf("filter = %v, want [gguf moe]", got)
				}
				fmt.Fprint(w, `[{"id":"org/model","pipeline_tag":"`+tc.task+`"}]`)
			}))
			defer srv.Close()
			c := &Client{HTTP: srv.Client(), Base: srv.URL}
			got, err := c.Search(context.Background(), "", "downloads", 40, SearchOptions{Task: tc.task, MoeOnly: true})
			if err != nil {
				t.Fatal(err)
			}
			if len(got) != 1 || got[0].ID != "org/model" {
				t.Errorf("results = %+v", got)
			}
		})
	}
}

func TestSearchEmbeddingsMergesAndDedupesTags(t *testing.T) {
	var tags []string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		tag := r.URL.Query().Get("pipeline_tag")
		tags = append(tags, tag)
		if got := r.URL.Query()["filter"]; len(got) != 1 || got[0] != "gguf" {
			t.Errorf("filter = %v, want [gguf]", got)
		}
		switch tag {
		case "feature-extraction":
			fmt.Fprint(w, `[{"id":"org/shared"},{"id":"org/feature"}]`)
		case "sentence-similarity":
			fmt.Fprint(w, `[{"id":"org/shared"},{"id":"org/similarity"}]`)
		default:
			t.Errorf("unexpected pipeline_tag %q", tag)
		}
	}))
	defer srv.Close()
	c := &Client{HTTP: srv.Client(), Base: srv.URL}
	got, err := c.Search(context.Background(), "", "trendingScore", 40, SearchOptions{Task: "feature-extraction"})
	if err != nil {
		t.Fatal(err)
	}
	if strings.Join(tags, ",") != "feature-extraction,sentence-similarity" {
		t.Fatalf("pipeline tags = %v", tags)
	}
	var ids []string
	for _, r := range got {
		ids = append(ids, r.ID)
	}
	if strings.Join(ids, ",") != "org/shared,org/feature,org/similarity" {
		t.Errorf("deduped ids = %v", ids)
	}
}

// Real file list of unsloth/Inkling-2-Mini-GGUF (sizes in MiB).
func TestSplitHelpers(t *testing.T) {
	var qs []Quant
	for _, id := range []string{
		"dspark-Inkling-2-Mini-Q8_0", "dspark/dspark-Inkling-2-Mini-BF16",
		"Inkling-2-Mini-UD-IQ1_S", "Inkling-2-Mini-UD-IQ2_XXS", "Inkling-2-Mini-UD-Q4_K_M", "Inkling-2-Mini-UD-Q8_K_XL",
	} {
		qs = append(qs, Quant{ID: id})
	}
	main, helpers := splitHelpers(qs)
	if len(main) != 4 || len(helpers) != 2 || helpers[1].ID != "dspark/dspark-Inkling-2-Mini-BF16" {
		t.Errorf("main=%v helpers=%v", main, helpers)
	}
	// A repo with one model per quant name pattern keeps everything.
	if m, h := splitHelpers([]Quant{{ID: "a-Q4_0"}, {ID: "b-Q4_0"}}); len(m) != 2 || h != nil {
		t.Errorf("tie: %v %v", m, h)
	}
}

func TestStripFrontMatter(t *testing.T) {
	in := "---\r\nlicense: apache-2.0\r\ntags:\r\n- gguf\r\n---\r\n\r\n# Qwen\r\nHello"
	if got := stripFrontMatter(in); got != "# Qwen\nHello" {
		t.Errorf("got %q", got)
	}
	if got := stripFrontMatter("# No front matter\n---\nrule"); got != "# No front matter\n---\nrule" {
		t.Errorf("changed a README without front matter: %q", got)
	}
}

func TestReadme(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/a/b/raw/main/README.md":
			fmt.Fprint(w, "---\nlicense: mit\n---\n# Model B")
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()
	c := &Client{HTTP: srv.Client(), Base: srv.URL}
	if got, err := c.Readme(context.Background(), "a/b"); err != nil || got != "# Model B" {
		t.Errorf("got %q, %v", got, err)
	}
	if got, err := c.Readme(context.Background(), "a/none"); err != nil || got != "" {
		t.Errorf("missing README: %q, %v", got, err)
	}
}

func TestQuantLabel(t *testing.T) {
	for in, want := range map[string]string{
		"gpt-oss-20b-MXFP4":                     "MXFP4",
		"Qwen3.8-27B-UD-IQ2_XXS":                "UD-IQ2_XXS",
		"gemma-4-12b-it-qat-q4_0":               "Q4_0",
		"Ministral-3-14B-Reasoning-2512-Q5_K_M": "Q5_K_M",
		"model":                                 "model",
	} {
		if got := quantLabel(in); got != want {
			t.Errorf("quantLabel(%s) = %s, want %s", in, got, want)
		}
	}
}

// fileServer serves body with Range support, optionally cutting the first
// response short to simulate a dropped connection.
func fileServer(t *testing.T, body []byte, cutFirstAt int) *httptest.Server {
	t.Helper()
	calls := 0
	return httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls++
		start := 0
		if rg := r.Header.Get("Range"); rg != "" {
			start, _ = strconv.Atoi(strings.TrimSuffix(strings.TrimPrefix(rg, "bytes="), "-"))
			w.Header().Set("Content-Range", fmt.Sprintf("bytes %d-%d/%d", start, len(body)-1, len(body)))
			w.WriteHeader(http.StatusPartialContent)
		}
		if calls == 1 && cutFirstAt > 0 {
			w.Write(body[start:cutFirstAt])
			if hj, ok := w.(http.Hijacker); ok { // drop the connection mid-body
				conn, _, _ := hj.Hijack()
				conn.Close()
			}
			return
		}
		w.Write(body[start:])
	}))
}

func shaOf(b []byte) string { s := sha256.Sum256(b); return hex.EncodeToString(s[:]) }

func TestFetchResumes(t *testing.T) {
	body := []byte(strings.Repeat("gguf-bytes-", 50000))
	srv := fileServer(t, body, 100000)
	defer srv.Close()
	dest := filepath.Join(t.TempDir(), "a", "m.gguf")

	err := Fetch(context.Background(), srv.Client(), srv.URL, dest, int64(len(body)), shaOf(body), "", func(int64) {})
	if err == nil {
		t.Fatal("first attempt should fail when the connection drops")
	}
	if st, err := os.Stat(dest + ".part"); err != nil || st.Size() == 0 {
		t.Fatalf("no .part left to resume from: %v", err)
	}
	var last int64
	if err := Fetch(context.Background(), srv.Client(), srv.URL, dest, int64(len(body)), shaOf(body), "", func(n int64) { last = n }); err != nil {
		t.Fatal(err)
	}
	got, _ := os.ReadFile(dest)
	if string(got) != string(body) || last != int64(len(body)) {
		t.Error("resumed file differs")
	}
	if _, err := os.Stat(dest + ".part"); err == nil {
		t.Error(".part left behind")
	}
	// A second call finds it already there.
	if err := Fetch(context.Background(), srv.Client(), "http://unused.invalid", dest, int64(len(body)), shaOf(body), "", func(int64) {}); err != nil {
		t.Errorf("existing file not recognised: %v", err)
	}
}

func TestFetchChecksum(t *testing.T) {
	body := []byte("not what was promised")
	srv := fileServer(t, body, 0)
	defer srv.Close()
	dest := filepath.Join(t.TempDir(), "m.gguf")
	err := Fetch(context.Background(), srv.Client(), srv.URL, dest, int64(len(body)), strings.Repeat("0", 64), "", func(int64) {})
	if !errors.Is(err, ErrChecksum) {
		t.Fatalf("err = %v, want ErrChecksum", err)
	}
	if _, err := os.Stat(dest); err == nil {
		t.Error("bad file kept")
	}
}

func TestFetchRejectsExcessiveAdvertisedSize(t *testing.T) {
	dest := filepath.Join(t.TempDir(), "m.gguf")
	if err := Fetch(context.Background(), nil, "", dest, MaxDownloadBytes+1, strings.Repeat("0", 64), "", nil); err == nil {
		t.Fatal("accepted an excessive advertised model size")
	}
}

func TestLocalPath(t *testing.T) {
	root := t.TempDir()
	got, err := LocalPath(root, "unsloth/Qwen3.8-27B-GGUF", File{Path: "BF16/x-00001-of-00002.gguf"})
	if err != nil {
		t.Fatal(err)
	}
	want := filepath.Join(root, "unsloth", "Qwen3.8-27B-GGUF", "x-00001-of-00002.gguf")
	if got != want {
		t.Errorf("got %q, want %q", got, want)
	}
	if rel, err := filepath.Rel(root, got); err != nil || rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
		t.Errorf("path escaped root: %q", got)
	}

	for _, id := range []string{"../x", "a/..", "a/b/c", ".", "a\\b", "C:/x"} {
		if _, err := LocalPath(root, id, File{Path: "x.gguf"}); err == nil {
			t.Errorf("LocalPath accepted bad id %q", id)
		}
	}
	for _, name := range []string{"", ".", "..", "../x.gguf", `..\x.gguf`, "a/../x.gguf", "/absolute.gguf", "C:/absolute.gguf"} {
		if _, err := LocalPath(root, "a/b", File{Path: name}); err == nil {
			t.Errorf("LocalPath accepted bad file name %q", name)
		}
	}
}

// Real file lists (2026-11-25) that Explore got wrong: prism-ml's ternary
// quants carry a "P" prefix, and DavidAU's repo holds the same quants for
// several variants.
func TestQuantNamesFromRealRepos(t *testing.T) {
	for in, want := range map[string]string{
		"Ternary-Bonsai-2.5-27B-PTQ1_0":    "PTQ1_0",
		"Ternary-Bonsai-2.5-27B-PQ2_0-mtp": "PQ2_0",
		"Ternary-Bonsai-2.5-27B-Q2_0":      "Q2_0",
		"Inkling-2-Mini-UD-Q4_K_XL":        "UD-Q4_K_XL",
	} {
		if got := quantLabel(in); got != want {
			t.Errorf("quantLabel(%s) = %s, want %s", in, got, want)
		}
	}

	// All six ternary files are one model: none may be hidden as a helper.
	var bonsai []Quant
	for _, id := range []string{
		"Ternary-Bonsai-2.5-27B-PQ2_0-mtp", "Ternary-Bonsai-2.5-27B-PQ2_0",
		"Ternary-Bonsai-2.5-27B-PTQ1_0-mtp", "Ternary-Bonsai-2.5-27B-PTQ1_0",
		"Ternary-Bonsai-2.5-27B-Q2_0-mtp", "Ternary-Bonsai-2.5-27B-Q2_0",
	} {
		bonsai = append(bonsai, Quant{ID: id, Label: quantLabel(id)})
	}
	main, helpers := splitHelpers(bonsai)
	if len(main) != 6 || len(helpers) != 0 {
		t.Fatalf("main=%d helpers=%v", len(main), helpers)
	}
	labelVariants(main)
	got := map[string]bool{}
	for _, q := range main {
		got[q.Label] = true
	}
	for _, want := range []string{"PQ2_0", "PQ2_0 · mtp", "PTQ1_0", "PTQ1_0 · mtp", "Q2_0", "Q2_0 · mtp"} {
		if !got[want] {
			t.Errorf("missing label %q in %v", want, got)
		}
	}

	qwen := []Quant{}
	for _, id := range []string{
		"Qwen3.8-27B-TBrill-TurboFCFusion-735-882-Here-Uncen-NEO-CODER-MAX-MTP-IQ4_XS",
		"Qwen3.8-27B-TurboFCFusion-735-882-Here-Uncen-NEO-CODER-MAX-IQ4_XS",
		"Qwen3.8-27B-TurboFCFusion-735-882-Here-Uncen-NEO-CODER-MAX-LOW-MTP-IQ4_XS",
		"Qwen3.8-27B-TurboFCFusion-735-882-Here-Uncen-NEO-CODER-MAX-MTP-IQ4_XS",
		"Qwen3.8-27B-TurboFCFusion-735-882-Here-Uncen-NEO-CODER-MAX-Q8_0",
	} {
		qwen = append(qwen, Quant{ID: id, Label: quantLabel(id)})
	}
	labelVariants(qwen)
	var labels []string
	for _, q := range qwen {
		labels = append(labels, q.Label)
	}
	wantQwen := []string{"IQ4_XS · TBrill MTP", "IQ4_XS", "IQ4_XS · LOW MTP", "IQ4_XS · MTP", "Q8_0"}
	for i := range wantQwen {
		if labels[i] != wantQwen[i] {
			t.Errorf("labels = %q, want %q", labels, wantQwen)
			break
		}
	}
}

// Real file names from prism-ml/Ternary-Bonsai-2.5-27B-GGUF: the projectors
// have "mmproj" in the middle of the name.
func TestIsMMProjInsideName(t *testing.T) {
	for name, want := range map[string]bool{
		"mmproj-F16.gguf":                         true,
		"Ternary-Bonsai-2.5-27B-mmproj-BF16.gguf": true,
		"Ternary-Bonsai-2.5-27B-mmproj-Q8_0.gguf": true,
		"sub/dir/model_mmproj_f16.gguf":           true,
		"Ternary-Bonsai-2.5-27B-Q2_0.gguf":        false,
		"supermmproject-Q4_K_M.gguf":              false,
	} {
		if got := isMMProj(name); got != want {
			t.Errorf("isMMProj(%s) = %v, want %v", name, got, want)
		}
		if want && !skip(name) {
			t.Errorf("skip(%s) = false for a projector", name)
		}
	}
}

func TestInterleave(t *testing.T) {
	a := []Repo{{ID: "a1"}, {ID: "shared"}, {ID: "a3"}}
	b := []Repo{{ID: "b1"}, {ID: "shared"}}
	got := interleave([][]Repo{a, b}, 10)
	var ids []string
	for _, r := range got {
		ids = append(ids, r.ID)
	}
	if strings.Join(ids, ",") != "a1,b1,shared,a3" {
		t.Errorf("interleave = %v", ids)
	}
	if got := interleave([][]Repo{a, b}, 2); len(got) != 2 {
		t.Errorf("limit not applied: %v", got)
	}
}

func TestLicenseText(t *testing.T) {
	cases := []struct {
		in   any
		want string
	}{
		{nil, ""},
		{" mit ", "mit"},
		{[]any{"apache-2.0", " ", 3, "mit"}, "apache-2.0, mit"},
		{map[string]any{"x": 1}, ""},
	}
	for _, c := range cases {
		if got := licenseText(c.in); got != c.want {
			t.Errorf("licenseText(%v) = %q, want %q", c.in, got, c.want)
		}
	}
}
