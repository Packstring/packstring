package main

import "github.com/packstring/packstring/internal/installer"

// packstringVersion is the app version. Release builds set it with
// -ldflags "-X main.packstringVersion=<VERSION>" (see Taskfile.yml).
var packstringVersion = "dev"

// PackstringVersionComparison describes app versus the installed service.
// Development and missing versions intentionally do not produce a decision.
type PackstringVersionComparison string

const (
	PackstringVersionUnknown      PackstringVersionComparison = "unknown"
	PackstringVersionEqual        PackstringVersionComparison = "equal"
	PackstringVersionAppNewer     PackstringVersionComparison = "app-newer"
	PackstringVersionServiceNewer PackstringVersionComparison = "service-newer"
)

// ComparePackstringVersions compares the running app with the service copy.
// It is pure so version policy does not depend on Windows or the service pipe.
func ComparePackstringVersions(app, service string) PackstringVersionComparison {
	comparison, ok := installer.CompareVersions(app, service)
	if !ok {
		return PackstringVersionUnknown
	}
	switch {
	case comparison < 0:
		return PackstringVersionServiceNewer
	case comparison > 0:
		return PackstringVersionAppNewer
	default:
		return PackstringVersionEqual
	}
}
