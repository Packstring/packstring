package library

import (
	"encoding/json"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"
)

// Entry is one model file found on disk.
type Entry struct {
	Path    string `json:"path"`    // the .gguf to pass to -m (first shard if split)
	Name    string `json:"name"`    // file name without .gguf / shard suffix
	Folder  string `json:"folder"`  // folder relative to its root, e.g. "lmstudio-community/gpt-oss-20b-GGUF"
	Root    string `json:"root"`    // the model folder it was found under
	FileMiB int    `json:"fileMiB"` // all shards
	MMProj  string `json:"mmproj"`  // vision projector next to it, "" if none
}

// LMStudioModelsDir returns LM Studio's download folder, from its settings.
func LMStudioModelsDir() string {
	root := LMStudioDir()
	if root == "" {
		return ""
	}
	if b, err := os.ReadFile(filepath.Join(root, "settings.json")); err == nil {
		var s struct {
			DownloadsFolder string `json:"downloadsFolder"`
		}
		if json.Unmarshal(b, &s) == nil && s.DownloadsFolder != "" {
			return s.DownloadsFolder
		}
	}
	if d := filepath.Join(root, "models"); isDir(d) {
		return d
	}
	return ""
}

var shardRE = regexp.MustCompile(`(?i)-(\d{5})-of-(\d{5})\.gguf$`)

// Scan walks the model folders (up to 5 levels deep) for .gguf models.
// Vision projectors (mmproj*.gguf) are attached to the models next to them
// instead of being listed; split models are listed once, by their first shard.
func Scan(roots []string) []Entry {
	var out []Entry
	seen := map[string]bool{}
	for _, root := range roots {
		root = filepath.Clean(root)
		if root == "." || !isDir(root) {
			continue
		}
		depth0 := strings.Count(root, string(filepath.Separator))
		byDir := map[string][]string{}
		_ = filepath.WalkDir(root, func(p string, d fs.DirEntry, err error) error {
			if err != nil {
				return nil
			}
			if d.IsDir() {
				if strings.Count(p, string(filepath.Separator))-depth0 > 5 || strings.HasPrefix(d.Name(), ".") && p != root {
					return filepath.SkipDir
				}
				return nil
			}
			if strings.EqualFold(filepath.Ext(p), ".gguf") {
				byDir[filepath.Dir(p)] = append(byDir[filepath.Dir(p)], p)
			}
			return nil
		})
		for dir, files := range byDir {
			sort.Strings(files)
			var mmproj string
			var models []string
			for _, f := range files {
				if IsMMProj(f) {
					if mmproj == "" {
						mmproj = f
					}
					continue
				}
				models = append(models, f)
			}
			for _, f := range models {
				name := strings.TrimSuffix(filepath.Base(f), filepath.Ext(f))
				size := fileSize(f)
				if m := shardRE.FindStringSubmatch(f); m != nil {
					if m[1] != "00001" {
						continue
					}
					name = shardRE.ReplaceAllString(filepath.Base(f), "")
					size = 0
					prefix := shardRE.ReplaceAllString(filepath.Base(f), "")
					total, _ := strconv.Atoi(m[2])
					// Filter the files already found above: Glob treats brackets in
					// Windows paths as metacharacters.
					for _, s := range files {
						sm := shardRE.FindStringSubmatch(filepath.Base(s))
						if sm == nil || sm[2] != m[2] || !strings.EqualFold(shardRE.ReplaceAllString(filepath.Base(s), ""), prefix) {
							continue
						}
						part, _ := strconv.Atoi(sm[1])
						if part >= 1 && part <= total {
							size += fileSize(s)
						}
					}
				}
				k := strings.ToLower(f)
				if seen[k] {
					continue
				}
				seen[k] = true
				rel, _ := filepath.Rel(root, dir)
				if rel == "." {
					rel = ""
				}
				out = append(out, Entry{
					Path: f, Name: name, Folder: filepath.ToSlash(rel), Root: root,
					FileMiB: int(size >> 20), MMProj: mmproj,
				})
			}
		}
	}
	sort.Slice(out, func(i, j int) bool { return strings.ToLower(out[i].Name) < strings.ToLower(out[j].Name) })
	return out
}

func fileSize(p string) int64 {
	st, err := os.Stat(p)
	if err != nil {
		return 0
	}
	return st.Size()
}

// IsMMProj reports a vision projector file: "mmproj" as a whole part of the
// file name, so "mmproj-F16.gguf" and "Ternary-Bonsai-2.5-27B-mmproj-BF16.gguf"
// both count.
func IsMMProj(p string) bool {
	name := strings.ToLower(filepath.Base(p))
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
