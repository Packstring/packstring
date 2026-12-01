// Package diagnose explains why a model failed to load, in plain words,
// from the evidence llama-swap and llama-server leave behind: their log
// lines, llama-swap's error and, for builds that can't see their GPU, the
// DLLs the build is missing.
//
// Rules run in order and the first that matches wins, so specific causes
// (out of memory, a bad flag) come before general ones (it exited early).
package diagnose

import (
	"regexp"
	"strings"
)

// Causes a diagnosis can name.
const (
	OutOfMemory   = "out-of-memory"
	UnknownFlag   = "unknown-flag"
	MissingFile   = "missing-file"
	MissingDLL    = "missing-dll"
	InvalidDevice = "invalid-device"
	BadModelFile  = "bad-model-file"
	PortInUse     = "port-in-use"
	Timeout       = "timeout"
	Unknown       = "unknown"
)

// Input is the evidence about one failed load.
type Input struct {
	Model       string
	Lines       []string // the model's log since the load started (llama-server and llama-swap lines), oldest first
	LoadError   string   // what llama-swap answered, if anything
	MissingDLLs string   // library.Explain(library.MissingDLLs(...)) for the model's build; "" if none
	Framework   string   // the build's backend: CUDA, ROCm, Vulkan, SYCL, CPU or ""
	Crashed     bool     // it had loaded and was running, then stopped on its own
}

// Diagnosis is what the UI shows on the model's card.
type Diagnosis struct {
	Cause    string   `json:"cause"`
	Title    string   `json:"title"`    // one plain sentence
	Advice   []string `json:"advice"`   // what to try, best first
	Evidence []string `json:"evidence"` // the lines that gave it away (at most 4)
}

type rule struct {
	cause string
	re    *regexp.Regexp
	// explain builds the diagnosis from the first matching line's submatches.
	explain func(in Input, m []string) (title string, advice []string)
}

var rules = []rule{
	{
		OutOfMemory,
		regexp.MustCompile(`(?i)(out of memory|cudaMalloc failed|hipMalloc failed|ErrorOutOfDeviceMemory|failed to allocate (\S+ )?buffer|unable to allocate (\S+ )?buffer|exceeds device memory|not enough (device )?memory|alloc(ating|ation)? .*failed)`),
		func(in Input, _ []string) (string, []string) {
			return "The GPU ran out of memory while loading " + in.Model + ".", []string{
				"Lower the context size (it sets the size of the KV cache), or use a q8_0 / q4_0 KV cache.",
				"Use a smaller quant of the model, or split it across both GPUs.",
				"Unload other models on that GPU, or close apps using its VRAM (the lane shows them).",
			}
		},
	},
	{
		UnknownFlag,
		regexp.MustCompile(`(?i)(?:invalid|unknown|unrecognized) (?:argument|option)s?:?\s*['"]?(-{1,2}[\w-]+)`),
		func(in Input, m []string) (string, []string) {
			flag := m[1]
			return "This llama-server build doesn't accept " + flag + ".", []string{
				"Remove " + flag + " from the model's extra arguments, or check its spelling.",
				"If it's a newer llama.cpp option, update the build (Models › llama-server builds).",
			}
		},
	},
	{
		MissingFile,
		regexp.MustCompile(`(?i)(?:failed to open GGUF file|no such file or directory|cannot find the (?:file|path) specified)[^']*'?([^'"]+?\.gguf)?`),
		func(in Input, m []string) (string, []string) {
			what := "The model file"
			if len(m) > 1 && m[1] != "" {
				what = m[1]
			}
			return what + " can't be found.", []string{
				"Check the file is still there: it may have been moved, renamed or deleted, or its drive isn't connected.",
				"Re-add the model from the Library page to point it at the right file.",
			}
		},
	},
	{
		InvalidDevice,
		regexp.MustCompile(`(?i)invalid device:?\s*['"]?([\w.-]+)`),
		func(in Input, m []string) (string, []string) {
			dev := m[1]
			if in.MissingDLLs != "" {
				return "", nil // handled as MissingDLL below
			}
			return "This build can't see " + dev + ".", []string{
				"Device names differ between builds (Vulkan numbers cards differently from CUDA and ROCm). Move the model to its GPU again so Packstring picks the right name.",
				"Or choose a build that supports this GPU: CUDA for NVIDIA, ROCm or Vulkan for AMD.",
			}
		},
	},
	{
		BadModelFile,
		regexp.MustCompile(`(?i)(unknown model architecture:?\s*'?([\w.-]+)|invalid magic|not a gguf|gguf.*(?:invalid|corrupt)|tensor .* has (?:wrong|invalid)|unsupported model)`),
		func(in Input, m []string) (string, []string) {
			if len(m) > 2 && m[2] != "" {
				return "This llama.cpp build doesn't know the model's architecture (" + m[2] + ").", []string{
					"Update the build: new architectures need a newer llama.cpp (Models › llama-server builds).",
				}
			}
			return "The model file looks damaged or isn't a GGUF this build can read.", []string{
				"If it was downloaded, download it again (Explore checks the SHA-256).",
				"Update the build in case the file uses a newer GGUF feature.",
			}
		},
	},
	{
		PortInUse,
		regexp.MustCompile(`(?i)(address already in use|couldn't bind|could not bind|bind.*failed|only one usage of each socket address)`),
		func(in Input, _ []string) (string, []string) {
			return "llama-server couldn't open its network port.", []string{
				"Another program (or a leftover llama-server) is using the port. Restart llama-swap from its tab; if it keeps happening, change llama-swap's startPort.",
			}
		},
	},
	{
		Timeout,
		regexp.MustCompile(`(?i)(timed out|timeout|did not become (healthy|ready)|deadline exceeded)`),
		func(in Input, _ []string) (string, []string) {
			return in.Model + " took too long to start.", []string{
				"Big models on a full GPU can load slowly: Windows moves memory to shared system RAM instead of failing. Free some VRAM or lower the context.",
				"Raise healthCheckTimeout in the config if the model just needs longer to load.",
			}
		},
	},
}

// exitMissingDLL is STATUS_DLL_NOT_FOUND, as Windows reports a process that
// couldn't start because a DLL is missing.
var exitMissingDLL = regexp.MustCompile(`(?i)(0xc0000135|-1073741515|3221225781)`)

// Diagnose picks the most specific explanation the evidence supports.
func Diagnose(in Input) Diagnosis {
	text := append(append([]string(nil), in.Lines...), in.LoadError)

	// A build missing its GPU runtime DLLs loads no GPU backend, so it can
	// fail as "invalid device: ROCm0" or with STATUS_DLL_NOT_FOUND; either
	// way the missing DLL is the real cause.
	if in.MissingDLLs != "" {
		if ev := find(text, regexp.MustCompile(`(?i)invalid device`)); len(ev) > 0 || len(find(text, exitMissingDLL)) > 0 {
			if len(ev) == 0 {
				ev = find(text, exitMissingDLL)
			}
			return Diagnosis{
				Cause:    MissingDLL,
				Title:    "The " + nonEmpty(in.Framework, "llama-server") + " build can't use the GPU: " + in.MissingDLLs + ".",
				Advice:   dllAdvice(in),
				Evidence: limit(ev, 4),
			}
		}
	}
	if ev := find(text, exitMissingDLL); len(ev) > 0 {
		return Diagnosis{
			Cause:    MissingDLL,
			Title:    "llama-server couldn't start because a DLL it needs is missing.",
			Advice:   []string{"Download the build again from Models › llama-server builds, or install the runtime it needs (CUDA builds come with theirs; ROCm needs AMD's HIP SDK)."},
			Evidence: limit(ev, 4),
		}
	}

	for _, r := range rules {
		for _, line := range text {
			m := r.re.FindStringSubmatch(line)
			if m == nil {
				continue
			}
			title, advice := r.explain(in, m)
			if title == "" {
				break // rule declined; try the next one
			}
			return Diagnosis{Cause: r.cause, Title: title, Advice: advice, Evidence: limit(find(text, r.re), 4)}
		}
	}

	// Nothing specific: show the last error lines so the user has something.
	if in.Crashed {
		return Diagnosis{
			Cause: Unknown,
			Title: in.Model + " stopped unexpectedly while it was running.",
			Advice: []string{
				"It exited without saying why: it may have been ended by another program, or the GPU driver reset.",
				"Load it again. If it keeps happening, check the Logs tab for what came just before.",
			},
			Evidence: lastErrors(text, 4),
		}
	}
	return Diagnosis{
		Cause:    Unknown,
		Title:    in.Model + " stopped while loading, without a known cause.",
		Advice:   []string{"The lines below are the last errors it printed. The Logs tab has its full output."},
		Evidence: lastErrors(text, 4),
	}
}

func dllAdvice(in Input) []string {
	switch strings.ToUpper(in.Framework) {
	case "ROCM":
		return []string{
			"Install AMD's HIP SDK (Packstring finds it and adds it to the model's PATH), then load the model again.",
			"Or move the model to a Vulkan build, which needs no extra runtime.",
		}
	case "CUDA":
		return []string{"Download the CUDA build again from Models › llama-server builds: it comes with its CUDA runtime."}
	case "SYCL":
		return []string{
			"Download the SYCL build again from Models › llama-server builds: it comes with Intel's oneAPI runtime.",
			"Update the Intel graphics driver, which provides the Level Zero loader SYCL uses, or move the model to a Vulkan build.",
		}
	}
	return []string{"Install the runtime the build needs, or use a Vulkan build, which needs none."}
}

func find(lines []string, re *regexp.Regexp) []string {
	var out []string
	for _, l := range lines {
		if l != "" && re.MatchString(l) {
			out = append(out, strings.TrimSpace(l))
		}
	}
	return out
}

var errorLine = regexp.MustCompile(`(?i)(^\S+ E |\berror\b|\bfailed\b|\bfatal\b|exited)`)

func lastErrors(lines []string, n int) []string {
	ev := find(lines, errorLine)
	if len(ev) > n {
		ev = ev[len(ev)-n:]
	}
	return ev
}

func limit(s []string, n int) []string {
	if len(s) > n {
		return s[:n]
	}
	return s
}

func nonEmpty(s, def string) string {
	if s == "" {
		return def
	}
	return s
}
