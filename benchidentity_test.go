package main

import "testing"

func TestBuildIdentity(t *testing.T) {
	for _, tc := range []struct{ path, version, tag, flavor string }{
		// Real build paths on this machine.
		{`C:\Users\alice\AppData\Local\Packstring\builds\b12631-rocm-10.0\llama-server.exe`, "", "b12631", "rocm-10.0"},
		{`C:\Users\alice\AppData\Local\Packstring\builds\b12627-cuda-12.4\llama-server.exe`, "b12627", "b12627", "cuda-12.4"},
		{`C:\Users\alice\AppData\Local\Packstring\builds\b12627-vulkan\llama-server.exe`, "", "b12627", "vulkan"},
		{`C:\tools\llama\llama-server.exe`, "", "", "llama"},
	} {
		tag, flavor := buildIdentity(tc.path, tc.version)
		if tag != tc.tag || flavor != tc.flavor {
			t.Errorf("buildIdentity(%s) = %q, %q; want %q, %q", tc.path, tag, flavor, tc.tag, tc.flavor)
		}
	}
}
