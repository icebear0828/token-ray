package agyscanner

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func logPortLine(pid, port int) string {
	return fmt.Sprintf("I0526 08:17:44.316464 %d server.go:494] Language server listening on random port at %d for HTTP\n", pid, port)
}

func TestPortDiscoveryCachesUnchangedLogFiles(t *testing.T) {
	logDir := t.TempDir()
	log1 := filepath.Join(logDir, "cli-20261128_010000.log")
	log2 := filepath.Join(logDir, "cli-20261128_020000.log")

	if err := os.WriteFile(log1, []byte(logPortLine(1001, 41001)), 0644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(log2, []byte(logPortLine(1002, 41002)), 0644); err != nil {
		t.Fatal(err)
	}
	fixed := time.Date(2026, 11, 28, 2, 0, 0, 0, time.UTC)
	_ = os.Chtimes(log1, fixed, fixed)
	_ = os.Chtimes(log2, fixed, fixed)

	parseCalls := make(map[string]int)
	var lastFromOffset int64
	d := &portDiscovery{
		parseFile: func(path string, fromOffset int64) ([]ActivePort, int64, error) {
			parseCalls[path]++
			lastFromOffset = fromOffset
			return parseLogPortsFromOffset(path, fromOffset)
		},
		isPIDAlive:  func(int) bool { return true },
		isPortAlive: func(int) bool { return true },
	}

	ports1 := d.discover(logDir)
	if len(ports1) != 2 {
		t.Fatalf("tick 1: expected 2 ports, got %d (%+v)", len(ports1), ports1)
	}
	if parseCalls[log1] != 1 || parseCalls[log2] != 1 {
		t.Fatalf("tick 1: expected 1 read per log, got %+v", parseCalls)
	}

	// Tick 2 with unchanged files: 0 file reads!
	ports2 := d.discover(logDir)
	if len(ports2) != 2 {
		t.Fatalf("tick 2: expected 2 ports, got %d", len(ports2))
	}
	if parseCalls[log1] != 1 || parseCalls[log2] != 1 {
		t.Fatalf("tick 2: unchanged logs must not be re-read, got %+v", parseCalls)
	}

	// Append a new port line to log1 only.
	f, err := os.OpenFile(log1, os.O_APPEND|os.O_WRONLY, 0644)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := f.WriteString(logPortLine(1003, 41003)); err != nil {
		f.Close()
		t.Fatal(err)
	}
	f.Close()

	ports3 := d.discover(logDir)
	if len(ports3) != 3 {
		t.Fatalf("tick 3: expected 3 ports after append, got %d (%+v)", len(ports3), ports3)
	}
	if parseCalls[log1] != 2 || parseCalls[log2] != 1 {
		t.Fatalf("tick 3: expected only log1 re-read, got %+v", parseCalls)
	}
	if lastFromOffset == 0 {
		t.Fatalf("tick 3: expected incremental read from non-zero offset, got 0")
	}
}

func TestPortDiscoverySkipsDeadPIDWithoutDialing(t *testing.T) {
	logDir := t.TempDir()
	logPath := filepath.Join(logDir, "cli-20261128_030000.log")
	if err := os.WriteFile(logPath, []byte(logPortLine(999999, 42001)), 0644); err != nil {
		t.Fatal(err)
	}
	fixed := time.Date(2026, 11, 28, 3, 0, 0, 0, time.UTC)
	_ = os.Chtimes(logPath, fixed, fixed)

	parseCalls := 0
	pidChecks := 0
	dialCalls := 0
	d := &portDiscovery{
		parseFile: func(path string, fromOffset int64) ([]ActivePort, int64, error) {
			parseCalls++
			return parseLogPortsFromOffset(path, fromOffset)
		},
		isPIDAlive: func(pid int) bool {
			pidChecks++
			return false
		},
		isPortAlive: func(port int) bool {
			dialCalls++
			return false
		},
	}

	ports1 := d.discover(logDir)
	if len(ports1) != 0 {
		t.Fatalf("tick 1: expected 0 alive ports, got %+v", ports1)
	}
	if parseCalls != 1 || pidChecks != 1 || dialCalls != 0 {
		t.Fatalf("tick 1: expected parse=1 pidCheck=1 dial=0, got parse=%d pidCheck=%d dial=%d", parseCalls, pidChecks, dialCalls)
	}

	// Tick 2: dead (PID, Port) is cached — neither re-read, nor pid-checked, nor dialed.
	ports2 := d.discover(logDir)
	if len(ports2) != 0 {
		t.Fatalf("tick 2: expected 0 alive ports, got %+v", ports2)
	}
	if parseCalls != 1 || pidChecks != 1 || dialCalls != 0 {
		t.Fatalf("tick 2: expected cached dead port skip (parse=1 pidCheck=1 dial=0), got parse=%d pidCheck=%d dial=%d", parseCalls, pidChecks, dialCalls)
	}
}

func TestPortDiscoveryCachesDeadPortAfterFailedDial(t *testing.T) {
	logDir := t.TempDir()
	logPath := filepath.Join(logDir, "cli-20261128_040000.log")
	if err := os.WriteFile(logPath, []byte(logPortLine(2001, 43001)), 0644); err != nil {
		t.Fatal(err)
	}
	fixed := time.Date(2026, 11, 28, 4, 0, 0, 0, time.UTC)
	_ = os.Chtimes(logPath, fixed, fixed)

	parseCalls := 0
	dialCalls := 0
	d := &portDiscovery{
		parseFile: func(path string, fromOffset int64) ([]ActivePort, int64, error) {
			parseCalls++
			return parseLogPortsFromOffset(path, fromOffset)
		},
		isPIDAlive: func(int) bool { return true },
		isPortAlive: func(int) bool {
			dialCalls++
			return false
		},
	}

	if ports := d.discover(logDir); len(ports) != 0 {
		t.Fatalf("tick 1: expected 0 ports, got %+v", ports)
	}
	if parseCalls != 1 || dialCalls != 1 {
		t.Fatalf("tick 1: expected parse=1 dial=1, got parse=%d dial=%d", parseCalls, dialCalls)
	}

	// Tick 2: dead port cached -> 0 new dials, 0 new file reads.
	if ports := d.discover(logDir); len(ports) != 0 {
		t.Fatalf("tick 2: expected 0 ports, got %+v", ports)
	}
	if parseCalls != 1 || dialCalls != 1 {
		t.Fatalf("tick 2: expected parse=1 dial=1, got parse=%d dial=%d", parseCalls, dialCalls)
	}
}

func TestPortDiscoveryPrunesRemovedLogFile(t *testing.T) {
	logDir := t.TempDir()
	logPath := filepath.Join(logDir, "cli-20261128_050000.log")
	if err := os.WriteFile(logPath, []byte(logPortLine(3001, 44001)), 0644); err != nil {
		t.Fatal(err)
	}

	d := &portDiscovery{
		isPIDAlive:  func(int) bool { return true },
		isPortAlive: func(int) bool { return true },
	}

	if ports := d.discover(logDir); len(ports) != 1 {
		t.Fatalf("tick 1: expected 1 port, got %+v", ports)
	}
	if err := os.Remove(logPath); err != nil {
		t.Fatal(err)
	}
	if ports := d.discover(logDir); len(ports) != 0 {
		t.Fatalf("tick 2: expected 0 ports after file removal, got %+v", ports)
	}
	if len(d.files) != 0 {
		t.Fatalf("expected removed log pruned from cache, got %d entries", len(d.files))
	}
}

func TestParseLogPortsHandlesLongLinesOver64KB(t *testing.T) {
	logPath := filepath.Join(t.TempDir(), "cli-long.log")
	hugeLine := "I0526 08:17:44.000000 1000 noise.go:1] " + strings.Repeat("x", 128*1024) + "\n"
	content := hugeLine + logPortLine(5555, 45001)
	if err := os.WriteFile(logPath, []byte(content), 0644); err != nil {
		t.Fatal(err)
	}

	ports, offset, err := parseLogPortsFromOffset(logPath, 0)
	if err != nil {
		t.Fatalf("parseLogPortsFromOffset: %v", err)
	}
	if len(ports) != 1 || ports[0] != (ActivePort{PID: 5555, Port: 45001}) {
		t.Fatalf("expected {PID:5555 Port:45001}, got %+v", ports)
	}
	if offset != int64(len(content)) {
		t.Fatalf("expected offset %d, got %d", len(content), offset)
	}
}

func TestPortDialTimeoutIsShort(t *testing.T) {
	if portDialTimeout > 200*time.Millisecond || portDialTimeout <= 0 {
		t.Fatalf("expected portDialTimeout in (0, 200ms], got %v", portDialTimeout)
	}
}
