package main

import "testing"

func TestBuildIdentityUsesBuildFolder(t *testing.T) {
	path := `C:\Users\alice\AppData\Local\Packstring\builds\b12631-rocm-10.0\llama-server.exe`
	gotTag, gotFlavor := buildIdentity(path, "b12631")
	if gotTag != "b12631" || gotFlavor != "rocm-10.0" {
		t.Fatalf("buildIdentity() = %q, %q; want b12631, rocm-10.0", gotTag, gotFlavor)
	}

	gotTag, gotFlavor = buildIdentity(path, "")
	if gotTag != "b12631" || gotFlavor != "rocm-10.0" {
		t.Fatalf("buildIdentity without version = %q, %q; want b12631, rocm-10.0", gotTag, gotFlavor)
	}
}
