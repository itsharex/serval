package engine

import (
	"testing"
	"time"
)

func TestParseMonitorOutputAndFormat(t *testing.T) {
	raw1 := `cpu  100 0 50 800 50 0 0 0 0 0
MemTotal:       1000000 kB
MemFree:         200000 kB
Buffers:          50000 kB
Cached:          150000 kB
0.25 0.30 0.28 1/200 1234
eth0: 1000 10 0 0 0 0 0 0 2000 20 0 0 0 0 0 0
/dev/sda1       10000000 4000000 6000000 40% /
`
	t0 := time.Now()
	s1, sample1 := ParseMonitorOutput(raw1, MonitorSample{}, t0)
	if s1.HasCPU || s1.HasNet {
		t.Fatal("first sample should not compute differential CPU or Net")
	}
	if s1.MemTotalBytes != 1000000*1024 || s1.MemUsedBytes != (1000000-400000)*1024 {
		t.Fatalf("unexpected memory stats: %+v", s1)
	}
	if s1.DiskTotalBytes != 10000000*1024 || s1.DiskUsedBytes != 4000000*1024 {
		t.Fatalf("unexpected disk stats: %+v", s1)
	}

	raw2 := `cpu  200 0 100 950 50 0 0 0 0 0
eth0: 3000 10 0 0 0 0 0 0 6000 20 0 0 0 0 0 0
`
	s2, _ := ParseMonitorOutput(raw2, sample1, t0.Add(2*time.Second))
	if !s2.HasCPU || !s2.HasNet {
		t.Fatalf("second sample should compute CPU & Net: %+v", s2)
	}
	if s2.CPUPercent <= 49 || s2.CPUPercent >= 51 {
		t.Fatalf("expected ~50%% CPU, got %v", s2.CPUPercent)
	}
	if s2.NetRxBytesPerSec != 1000 || s2.NetTxBytesPerSec != 2000 {
		t.Fatalf("unexpected net rates: rx=%d tx=%d", s2.NetRxBytesPerSec, s2.NetTxBytesPerSec)
	}
	if FormatBytes(1024) != "1 KB" || FormatRate(2048) != "2 KB/s" {
		t.Fatalf("unexpected formatters: %q %q", FormatBytes(1024), FormatRate(2048))
	}
}
