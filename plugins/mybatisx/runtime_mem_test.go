package main

import (
	"testing"
)

func TestResolvePluginRuntimeTuningDefaultsAndOverrides(t *testing.T) {
	gcPct, setGC, memLim, setMem := resolvePluginRuntimeTuning("", "")
	if !setGC || gcPct != defaultPluginGCPercent {
		t.Fatalf("default GC tuning = (%d, %v), want (%d, true)", gcPct, setGC, defaultPluginGCPercent)
	}
	if !setMem || memLim != defaultPluginMemoryLimit {
		t.Fatalf("default mem limit = (%d, %v), want (%d, true)", memLim, setMem, defaultPluginMemoryLimit)
	}

	_, setGC, _, setMem = resolvePluginRuntimeTuning("100", "256MiB")
	if setGC || setMem {
		t.Fatalf("explicit env overrides must be respected: setGC=%v setMem=%v", setGC, setMem)
	}

	_, setGC, _, setMem = resolvePluginRuntimeTuning("off", "")
	if setGC || !setMem {
		t.Fatalf("partial env override failed: setGC=%v setMem=%v", setGC, setMem)
	}
}
