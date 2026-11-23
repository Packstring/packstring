package diagnose

import (
	"strings"
	"testing"
)

const swapExited = `unspecific error: upstream command exited prematurely`

// Lines below were captured from llama.cpp b12627/b12631 on the dev machine
// (7900 XTX + 4070 Ti SUPER), except the out-of-memory ones, which are
// llama.cpp's own messages (Windows pages to shared memory there instead).
func TestDiagnose(t *testing.T) {
	cases := []struct {
		name     string
		in       Input
		cause    string
		inTitle  string
		evidence string
	}{
		{
			name: "bad flag",
			in: Input{Model: "badflag", LoadError: swapExited, Lines: []string{
				`error: invalid argument: --made-up-flag`,
				`[WARN] capacity: starting badflag failed: upstream command exited prematurely`,
			}},
			cause: UnknownFlag, inTitle: "--made-up-flag", evidence: "invalid argument",
		},
		{
			name: "missing model file",
			in: Input{Model: "nofile", LoadError: swapExited, Lines: []string{
				`0.00.112.197 I srv    load_model: loading model 'C:\models\does-not-exist.gguf'`,
				`0.00.112.298 E gguf_init_from_file: failed to open GGUF file 'C:\models\does-not-exist.gguf' (No such file or directory)`,
				`0.00.112.365 E llama_model_load: error loading model: llama_model_loader: failed to load model from C:\models\does-not-exist.gguf`,
				`0.00.112.396 E common_fit_params: encountered an error while trying to fit params to free device memory: failed to load model`,
			}},
			cause: MissingFile, inTitle: `C:\models\does-not-exist.gguf`, evidence: "failed to open GGUF file",
		},
		{
			name:  "missing model file, Unix path",
			in:    Input{Model: "nofile", Lines: []string{`E gguf_init_from_file: failed to open GGUF file '/models/gone.gguf' (No such file or directory)`}},
			cause: MissingFile, inTitle: "/models/gone.gguf",
		},
		{
			name: "ROCm build without the HIP SDK",
			in: Input{Model: "nodll-rocm", LoadError: swapExited, Framework: "ROCm",
				MissingDLLs: "ggml-hip.dll needs hipblas.dll (from AMD's HIP SDK), which isn't installed",
				Lines: []string{
					`error while handling argument "--device": invalid device: ROCm0`,
					`usage:`,
				}},
			cause: MissingDLL, inTitle: "hipblas.dll", evidence: "invalid device: ROCm0",
		},
		{
			name: "wrong device name, build is fine",
			in: Input{Model: "m", Framework: "Vulkan", Lines: []string{
				`error while handling argument "--device": invalid device: Vulkan1`,
			}},
			cause: InvalidDevice, inTitle: "Vulkan1",
		},
		{
			name:  "DLL not found exit code",
			in:    Input{Model: "m", LoadError: "exit status 0xc0000135"},
			cause: MissingDLL, inTitle: "DLL",
		},
		{
			name: "CUDA out of memory",
			in: Input{Model: "big", Lines: []string{
				`0.04.1 E ggml_backend_cuda_buffer_type_alloc_buffer: allocating 9216.00 MiB on device 0: cudaMalloc failed: out of memory`,
				`0.04.1 E llama_model_load: error loading model: unable to allocate CUDA0 buffer`,
			}},
			cause: OutOfMemory, inTitle: "ran out of memory", evidence: "cudaMalloc failed",
		},
		{
			name:  "ROCm out of memory",
			in:    Input{Model: "big", Lines: []string{`E ggml_backend_cuda_buffer_type_alloc_buffer: allocating 12000.00 MiB on device 0: hipMalloc failed: out of memory`}},
			cause: OutOfMemory,
		},
		{
			name:  "Vulkan out of memory",
			in:    Input{Model: "big", Lines: []string{`E ggml_vulkan: Device memory allocation of size 9663676416 failed.`, `E ggml_vulkan: vk::Device::allocateMemory: ErrorOutOfDeviceMemory`}},
			cause: OutOfMemory,
		},
		{
			name:  "KV cache allocation",
			in:    Input{Model: "big", Lines: []string{`E llama_init_from_model: failed to initialize the context: failed to allocate buffer for kv cache`}},
			cause: OutOfMemory,
		},
		{
			name:  "unknown architecture",
			in:    Input{Model: "new", Lines: []string{`E llama_model_load: error loading model: error loading model architecture: unknown model architecture: 'qwen9'`}},
			cause: BadModelFile, inTitle: "qwen9",
		},
		{
			name:  "port in use",
			in:    Input{Model: "m", Lines: []string{`E srv    start: couldn't bind HTTP server socket, hostname: 127.0.0.1, port: 5800`}},
			cause: PortInUse,
		},
		{
			name:  "health check timeout",
			in:    Input{Model: "slow", LoadError: "health check timed out after 120s"},
			cause: Timeout, inTitle: "too long",
		},
		{
			name: "killed while running",
			in: Input{Model: "good-nv", Crashed: true, Lines: []string{
				`0.02.805.249 I srv  server_run_i: model loaded`,
				`[INFO] <good-nv> Health check passed on http://localhost:5801/health`,
				`[WARN] <good-nv> upstream process exited unexpectedly`,
			}},
			cause: Unknown, inTitle: "while it was running", evidence: "exited unexpectedly",
		},
		{
			name: "nothing recognisable",
			in: Input{Model: "odd", LoadError: swapExited, Lines: []string{
				`0.00.1 I srv  llama_server: initializing ...`,
				`0.00.2 E srv  something unusual went wrong`,
			}},
			cause: Unknown, evidence: "something unusual",
		},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			d := Diagnose(c.in)
			if d.Cause != c.cause {
				t.Fatalf("cause = %s, want %s (%+v)", d.Cause, c.cause, d)
			}
			if c.inTitle != "" && !strings.Contains(d.Title, c.inTitle) {
				t.Errorf("title %q doesn't mention %q", d.Title, c.inTitle)
			}
			if len(d.Advice) == 0 {
				t.Errorf("no advice")
			}
			if c.evidence != "" && (len(d.Evidence) == 0 || !strings.Contains(strings.Join(d.Evidence, "\n"), c.evidence)) {
				t.Errorf("evidence %q doesn't include %q", d.Evidence, c.evidence)
			}
		})
	}
}

// Lines from a model that loaded fine must not look like a failure cause.
func TestNoFalseOutOfMemory(t *testing.T) {
	healthy := []string{
		`0.00.108.400 W srv  server_setup: security: no API key is set and CORS allows all origins`,
		`0.06.764.676 W resolve_fused_ops: layer 0 is assigned to device ROCm0 but Flash Attention over K/V rows is assigned to device CPU (usually due to missing support)`,
		`0.06.597.251 I slot print_timing: id  0 | task 0 |   graph reallocs =          0    /     0        (same size)`,
		`0.01.725.049 I srv    load_model: initializing, n_slots = 4, n_ctx_slot = 8192, kv_unified = 'true'`,
	}
	for _, l := range healthy {
		if d := Diagnose(Input{Model: "m", Lines: []string{l}}); d.Cause == OutOfMemory {
			t.Errorf("%q diagnosed as out of memory", l)
		}
	}
}
