package main

import "testing"

func TestParseProcStatusVmHWMKB(t *testing.T) {
	withHWM := `Name:	llama-server
VmPeak:	  512000 kB
VmSize:	  400000 kB
VmHWM:	  245760 kB
VmRSS:	  190000 kB
`
	if got := parseProcStatusVmHWMKB(withHWM); got != 245760 {
		t.Errorf("parseProcStatusVmHWMKB(withHWM) = %d, want 245760", got)
	}

	rssOnly := `Name:	worker
VmRSS:	  123456 kB
`
	if got := parseProcStatusVmHWMKB(rssOnly); got != 123456 {
		t.Errorf("parseProcStatusVmHWMKB(rssOnly) = %d, want 123456", got)
	}
}

func TestParseDRMFDInfoVRAMKB(t *testing.T) {
	amdgpu := `pos:	0
flags:	02100002
drm-driver:	amdgpu
drm-client-id:	42
drm-total-vram:	322356 KiB
drm-resident-vram:	322356 KiB
drm-memory-vram:	320000 KiB
`
	client, kb, ok := parseDRMFDInfoVRAMKB(amdgpu)
	if !ok || client != "42" || kb != 322356 {
		t.Errorf("got (%q, %d, %v), want (\"42\", 322356, true)", client, kb, ok)
	}

	mibFallback := `drm-client-id:	7
drm-memory-vram:	512 MiB
`
	client, kb, ok = parseDRMFDInfoVRAMKB(mibFallback)
	if !ok || client != "7" || kb != 512*1024 {
		t.Errorf("got (%q, %d, %v), want (\"7\", %d, true)", client, kb, ok, 512*1024)
	}

	nonDRM := `pos:	0
flags:	02000002
`
	if _, _, ok := parseDRMFDInfoVRAMKB(nonDRM); ok {
		t.Error("expected non-DRM fdinfo to return ok=false")
	}
}
