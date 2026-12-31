package main

import (
	"os"
	"runtime/debug"
	"sync"
)

const (
	defaultPluginGCPercent   = 50
	defaultPluginMemoryLimit = 128 << 20 // 128 MiB soft limit for desktop c-shared plugin runtime
)

var tuneRuntimeOnce sync.Once

// resolvePluginRuntimeTuning decides whether default GC percentage and soft memory
// limit should be applied given the current GOGC and GOMEMLIMIT environment values.
func resolvePluginRuntimeTuning(gogcEnv, memLimitEnv string) (gcPercent int, setGC bool, memLimit int64, setMem bool) {
	if gogcEnv == "" {
		gcPercent = defaultPluginGCPercent
		setGC = true
	}
	if memLimitEnv == "" {
		memLimit = defaultPluginMemoryLimit
		setMem = true
	}
	return gcPercent, setGC, memLimit, setMem
}

// tunePluginRuntime configures conservative Go GC defaults for the isolated c-shared
// plugin runtime while honoring explicit user overrides via GOGC or GOMEMLIMIT.
func tunePluginRuntime() {
	tuneRuntimeOnce.Do(func() {
		gcPct, setGC, memLim, setMem := resolvePluginRuntimeTuning(os.Getenv("GOGC"), os.Getenv("GOMEMLIMIT"))
		if setGC {
			debug.SetGCPercent(gcPct)
		}
		if setMem {
			debug.SetMemoryLimit(memLim)
		}
	})
}
