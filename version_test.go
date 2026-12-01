package main

import "testing"

func TestComparePackstringVersions(t *testing.T) {
	for _, tt := range []struct {
		name, app, service string
		want               PackstringVersionComparison
	}{
		{"equal", "v0.1.32", "0.1.32", PackstringVersionEqual},
		{"app newer", "v0.1.33", "v0.1.32", PackstringVersionAppNewer},
		{"service newer", "v0.1.31", "v0.1.32", PackstringVersionServiceNewer},
		{"development app", "dev", "v0.1.32", PackstringVersionUnknown},
		{"development service", "v0.1.32", "dev", PackstringVersionUnknown},
		{"missing service", "v0.1.32", "", PackstringVersionUnknown},
	} {
		t.Run(tt.name, func(t *testing.T) {
			if got := ComparePackstringVersions(tt.app, tt.service); got != tt.want {
				t.Fatalf("ComparePackstringVersions(%q, %q) = %q, want %q", tt.app, tt.service, got, tt.want)
			}
		})
	}
}
