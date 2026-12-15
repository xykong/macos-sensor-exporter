package main

import (
	"runtime"

	"github.com/xykong/macos-sensor-exporter/cmd"
	"github.com/xykong/macos-sensor-exporter/internal/exporter"
)

// Injected via GoReleaser / Makefile -ldflags.
var (
	version = "dev"
	commit  = "none"
	date    = "unknown"
)

func main() {
	cmd.SetBuildInfo(exporter.BuildInfo{
		Version:   version,
		Commit:    commit,
		Date:      date,
		GoVersion: runtime.Version(),
	})
	cmd.Execute()
}
