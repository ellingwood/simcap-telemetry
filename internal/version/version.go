// Package version exposes build metadata injected at link time.
package version

// Version is set via -ldflags "-X .../internal/version.Version=<v>".
var Version = "dev"
