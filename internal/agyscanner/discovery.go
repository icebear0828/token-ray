package agyscanner

import (
	"bufio"
	"bytes"
	"io"
	"net"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"sync"
	"time"
)

const portDialTimeout = 150 * time.Millisecond

var (
	portMarker  = []byte("Language server listening on random port at ")
	portPattern = regexp.MustCompile(`\s(\d+)\s+server\.go:\d+\]\s+Language server listening on random port at (\d+) for HTTP$`)
)

type ActivePort struct {
	PID  int
	Port int
}

type logFileCache struct {
	sig    fileSignature
	offset int64
	ports  []ActivePort
}

// portDiscovery caches parsed (PID, Port) entries per cli-*.log file keyed by
// (modTime, size) and remembers confirmed dead (PID, Port) pairs so unchanged
// historical logs are neither re-read nor re-dialed every scan tick.
type portDiscovery struct {
	mu        sync.Mutex
	files     map[string]*logFileCache
	deadPorts map[ActivePort]struct{}

	// Optional hooks for tests; nil uses the production implementations.
	parseFile   func(path string, fromOffset int64) ([]ActivePort, int64, error)
	isPIDAlive  func(pid int) bool
	isPortAlive func(port int) bool
}

func discoverPorts(logDir string) []ActivePort {
	var d portDiscovery
	return d.discover(logDir)
}

func (d *portDiscovery) discover(logDir string) []ActivePort {
	entries, err := os.ReadDir(logDir)
	if err != nil {
		return nil
	}

	type logFile struct {
		path  string
		mtime time.Time
		size  int64
	}
	var logs []logFile
	present := make(map[string]struct{}, len(entries))
	for _, e := range entries {
		if e.IsDir() {
			continue
		}
		name := e.Name()
		if !isCliLog(name) {
			continue
		}
		info, err := e.Info()
		if err != nil {
			continue
		}
		path := filepath.Join(logDir, name)
		present[path] = struct{}{}
		logs = append(logs, logFile{path: path, mtime: info.ModTime(), size: info.Size()})
	}
	sort.Slice(logs, func(i, j int) bool { return logs[i].mtime.After(logs[j].mtime) })

	d.mu.Lock()
	defer d.mu.Unlock()

	if d.files == nil {
		d.files = make(map[string]*logFileCache)
	}
	if d.deadPorts == nil {
		d.deadPorts = make(map[ActivePort]struct{})
	}

	parseFn := d.parseFile
	if parseFn == nil {
		parseFn = parseLogPortsFromOffset
	}
	pidAliveFn := d.isPIDAlive
	if pidAliveFn == nil {
		pidAliveFn = isProcessAlive
	}
	portAliveFn := d.isPortAlive
	if portAliveFn == nil {
		portAliveFn = isPortAlive
	}

	pruned := false
	for path := range d.files {
		if _, ok := present[path]; !ok {
			delete(d.files, path)
			pruned = true
		}
	}
	if pruned && len(d.deadPorts) > 0 {
		referenced := make(map[ActivePort]struct{})
		for _, fc := range d.files {
			for _, ap := range fc.ports {
				referenced[ap] = struct{}{}
			}
		}
		for ap := range d.deadPorts {
			if _, ok := referenced[ap]; !ok {
				delete(d.deadPorts, ap)
			}
		}
	}

	for _, lf := range logs {
		sig := fileSignature{modTime: lf.mtime, size: lf.size}
		cached, ok := d.files[lf.path]
		if ok && cached.sig == sig {
			continue
		}

		if ok && lf.size > cached.sig.size {
			newPorts, newOffset, err := parseFn(lf.path, cached.offset)
			if err != nil {
				continue
			}
			for _, ap := range newPorts {
				delete(d.deadPorts, ap)
			}
			cached.ports = appendUniquePorts(cached.ports, newPorts)
			cached.sig = sig
			cached.offset = newOffset
			continue
		}

		parsed, newOffset, err := parseFn(lf.path, 0)
		if err != nil {
			continue
		}
		for _, ap := range parsed {
			delete(d.deadPorts, ap)
		}
		d.files[lf.path] = &logFileCache{
			sig:    sig,
			offset: newOffset,
			ports:  appendUniquePorts(nil, parsed),
		}
	}

	seenEntry := make(map[ActivePort]bool)
	alivePort := make(map[int]bool)
	var ports []ActivePort
	for _, lf := range logs {
		cached, ok := d.files[lf.path]
		if !ok {
			continue
		}
		for _, ap := range cached.ports {
			if seenEntry[ap] || alivePort[ap.Port] {
				continue
			}
			seenEntry[ap] = true

			if _, dead := d.deadPorts[ap]; dead {
				continue
			}
			if ap.PID > 0 && !pidAliveFn(ap.PID) {
				d.deadPorts[ap] = struct{}{}
				continue
			}
			if portAliveFn(ap.Port) {
				alivePort[ap.Port] = true
				ports = append(ports, ap)
			} else {
				d.deadPorts[ap] = struct{}{}
			}
		}
	}
	return ports
}

func appendUniquePorts(dst, extra []ActivePort) []ActivePort {
	for _, ap := range extra {
		exists := false
		for _, cur := range dst {
			if cur == ap {
				exists = true
				break
			}
		}
		if !exists {
			dst = append(dst, ap)
		}
	}
	return dst
}

func parseLogPorts(path string) []ActivePort {
	ports, _, err := parseLogPortsFromOffset(path, 0)
	if err != nil {
		return nil
	}
	return ports
}

func parseLogPortsFromOffset(path string, fromOffset int64) ([]ActivePort, int64, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, fromOffset, err
	}
	defer f.Close()

	if fromOffset > 0 {
		if _, err := f.Seek(fromOffset, io.SeekStart); err != nil {
			return nil, fromOffset, err
		}
	}

	var ports []ActivePort
	reader := bufio.NewReaderSize(f, 64*1024)
	offset := fromOffset
	for {
		line, readErr := reader.ReadBytes('\n')
		if len(line) > 0 {
			completeLine := line[len(line)-1] == '\n'
			if bytes.Contains(line, portMarker) {
				trimmed := bytes.TrimRight(line, "\r\n")
				if m := portPattern.FindSubmatch(trimmed); m != nil {
					pid, _ := strconv.Atoi(string(m[1]))
					port, _ := strconv.Atoi(string(m[2]))
					if port > 0 {
						ports = append(ports, ActivePort{PID: pid, Port: port})
					}
				}
			}
			if completeLine {
				offset += int64(len(line))
			}
		}
		if readErr != nil {
			if readErr == io.EOF {
				break
			}
			return ports, offset, readErr
		}
	}
	return ports, offset, nil
}

func isPortAlive(port int) bool {
	conn, err := net.DialTimeout("tcp", "localhost:"+strconv.Itoa(port), portDialTimeout)
	if err != nil {
		return false
	}
	conn.Close()
	return true
}

func isCliLog(name string) bool {
	return len(name) > 4 && name[:4] == "cli-" && name[len(name)-4:] == ".log"
}
