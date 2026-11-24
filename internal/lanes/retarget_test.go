package lanes

import (
	"errors"
	"testing"
)

func TestRetarget(t *testing.T) {
	cases := []struct {
		name, raw, dev, bin, want string
		err                       error
	}{
		{
			name: "device only, keeps layout and comments",
			raw:  "${vk} --port ${PORT}\n  # on the XTX\n  -m D:\\m.gguf --device Vulkan0 -ngl 99\n",
			dev:  "Vulkan2",
			want: "${vk} --port ${PORT}\n  # on the XTX\n  -m D:\\m.gguf --device Vulkan2 -ngl 99\n",
		},
		{
			name: "new binary replaces a macro, = form",
			raw:  "${cuda} --port ${PORT} -m m.gguf --device=CUDA0",
			dev:  "Vulkan0", bin: `C:\b\b12627-vulkan\llama-server.exe`,
			want: `C:\b\b12627-vulkan\llama-server.exe --port ${PORT} -m m.gguf --device=Vulkan0`,
		},
		{
			name: "binary path with spaces is quoted",
			raw:  `"C:\old dir\llama-server.exe" -m m.gguf --device CUDA0`,
			dev:  "Vulkan0", bin: `C:\new dir\llama-server.exe`,
			want: `"C:\new dir\llama-server.exe" -m m.gguf --device Vulkan0`,
		},
		{
			name: "split flags removed when moving onto one GPU",
			raw:  "llama-server --port ${PORT} -m m.gguf --device Vulkan0,Vulkan2 -ngl 999 -sm layer -ts 60,40 -mg 0 -c 8192",
			dev:  "Vulkan2",
			want: "llama-server --port ${PORT} -m m.gguf --device Vulkan2 -ngl 999 -c 8192",
		},
		{
			name: "missing --device is added after the binary",
			raw:  "llama-server --port ${PORT} -m m.gguf",
			dev:  "CUDA0",
			want: "llama-server --device CUDA0 --port ${PORT} -m m.gguf",
		},
		{
			name: "split flag directly after binary keeps added device",
			raw:  "llama-server.exe -ts 60,40 -m x.gguf",
			dev:  "CUDA0",
			want: "llama-server.exe --device CUDA0 -m x.gguf",
		},
		{
			name: "device from a macro is refused",
			raw:  "x -m m.gguf --device ${gpu}",
			dev:  "CUDA0",
			err:  ErrMacroDevice,
		},
	}
	for _, c := range cases {
		got, err := Retarget(c.raw, c.dev, c.bin)
		if c.err != nil {
			if !errors.Is(err, c.err) {
				t.Errorf("%s: err = %v, want %v", c.name, err, c.err)
			}
			continue
		}
		if err != nil || got != c.want {
			t.Errorf("%s:\n got %q (%v)\nwant %q", c.name, got, err, c.want)
		}
		// Whatever we write must still parse to the device we meant.
		if p := Parse(Expand(got, "id", nil, map[string]string{"vk": "llama-server", "cuda": "llama-server"})); len(p.Devices) != 1 || p.Devices[0] != c.dev {
			t.Errorf("%s: reparsed devices = %v", c.name, p.Devices)
		}
	}
}
