package service

import (
	"crypto/sha1"
	"encoding/binary"
	"fmt"
	"path/filepath"
	"sort"
	"strings"
	"unicode/utf16"

	"github.com/packstring/packstring/internal/configstore"
	"github.com/packstring/packstring/internal/lanes"
)

// AccountName is the service's virtual account. Windows creates it with the
// service and removes it with the service: the user never creates or manages
// an account, and it has no password.
const AccountName = `NT SERVICE\` + ServiceName

// ServiceSID is the SID Windows gives a service's virtual account:
// S-1-5-80- followed by the SHA-1 of the upper-cased service name (UTF-16LE)
// as five little-endian uint32s. It is known before the service exists, so
// folders can be prepared first. (`sc showsid <name>` prints the same.)
func ServiceSID(name string) string {
	u := utf16.Encode([]rune(strings.ToUpper(name)))
	b := make([]byte, 2*len(u))
	for i, c := range u {
		binary.LittleEndian.PutUint16(b[2*i:], c)
	}
	h := sha1.Sum(b)
	parts := make([]string, 5)
	for i := range parts {
		parts[i] = fmt.Sprint(binary.LittleEndian.Uint32(h[4*i:]))
	}
	return "S-1-5-80-" + strings.Join(parts, "-")
}

// GrantKind is how much of a path the service account may read.
type GrantKind int

const (
	// GrantTree: read and execute the folder and everything in it (a build
	// folder with its DLLs, a model folder with split GGUF parts).
	GrantTree GrantKind = iota
	// GrantFile: read this one file (config.yaml).
	GrantFile
	// GrantList: see the folder's file names only, no contents: llama-swap
	// watches config.yaml's folder for changes, and that folder also holds
	// Packstring's settings and LAN keys, which the service must not read.
	GrantList
)

// Grant is one path the service account needs.
type Grant struct {
	Path string
	Kind GrantKind
}

// AccessPaths lists what the service account must be able to read to run
// llama-swap with this config: llama-swap.exe's folder, config.yaml (and its
// folder's listing), and the folder of every absolute file path in a model's
// cmd (llama-server builds, -m models, --mmproj...). stat reports whether a
// path exists and is a directory; it is passed in so this stays testable.
// Folders inside another granted folder are dropped: the outer grant is
// inherited.
func AccessPaths(binary, configPath, configSrc string, stat func(string) (isDir, ok bool)) []Grant {
	trees := map[string]bool{}
	addTree := func(dir string) {
		if dir != "" {
			trees[filepath.Clean(dir)] = true
		}
	}
	addTree(filepath.Dir(binary))

	models, _ := configstore.Models(configSrc)
	global := configstore.GlobalMacros(configSrc)
	for _, m := range models {
		for _, a := range lanes.Split(lanes.Expand(m.Cmd, m.ID, m.Macros, global)) {
			// --flag=C:\path
			if i := strings.Index(a, "="); strings.HasPrefix(a, "-") && i > 0 {
				a = a[i+1:]
			}
			a = strings.Trim(a, `"'`)
			if !isAbsWindows(a) {
				continue
			}
			isDir, ok := stat(a)
			if !ok {
				continue
			}
			if isDir {
				addTree(a)
			} else {
				addTree(filepath.Dir(a))
			}
		}
	}

	var dirs []string
	for d := range trees {
		dirs = append(dirs, d)
	}
	sort.Strings(dirs)
	var out []Grant
	for _, d := range dirs {
		if !coveredBy(d, dirs) {
			out = append(out, Grant{Path: d, Kind: GrantTree})
		}
	}
	cfg := filepath.Clean(configPath)
	if !coveredBy(cfg, dirs) {
		out = append(out, Grant{Path: cfg, Kind: GrantFile})
		if dir := filepath.Dir(cfg); !coveredBy(dir, dirs) && !trees[dir] {
			out = append(out, Grant{Path: dir, Kind: GrantList})
		}
	}
	return out
}

// isAbsWindows: C:\x or C:/x (also on other OSes, for tests). UNC shares are
// left out: the virtual account reaches the network as the computer account,
// which a share's permissions rarely allow.
func isAbsWindows(p string) bool {
	return len(p) >= 3 && p[1] == ':' && (p[2] == '\\' || p[2] == '/') &&
		((p[0] >= 'A' && p[0] <= 'Z') || (p[0] >= 'a' && p[0] <= 'z'))
}

// coveredBy: p is strictly inside one of dirs (case-insensitive, as Windows).
func coveredBy(p string, dirs []string) bool {
	lp := strings.ToLower(filepath.Clean(p))
	for _, d := range dirs {
		ld := strings.ToLower(filepath.Clean(d))
		if lp != ld && strings.HasPrefix(lp, strings.TrimRight(ld, `\/`)+string(filepath.Separator)) {
			return true
		}
	}
	return false
}
