package connreset

import (
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
)

type Conn struct {
	Local string
	Peer  string
	Inode string
}

type Result struct {
	Processes int
	Inodes    int
	Matched   []Conn
	Killed    []Conn
	Errors    []string
}

type Options struct {
	ProcRoot     string
	Port         uint16
	Run          func(name string, args ...string) ([]byte, error)
	EvalSymlinks func(string) (string, error)
}

func DefaultOptions() Options {
	return Options{
		ProcRoot:     "/proc",
		Port:         443,
		Run:          defaultRun,
		EvalSymlinks: filepath.EvalSymlinks,
	}
}

func defaultRun(name string, args ...string) ([]byte, error) {
	return exec.Command(name, args...).CombinedOutput()
}

func Reset(elfPaths []string, opts Options) (Result, error) {
	if opts.ProcRoot == "" {
		opts.ProcRoot = "/proc"
	}
	if opts.Port == 0 {
		opts.Port = 443
	}
	if opts.Run == nil {
		opts.Run = defaultRun
	}
	if opts.EvalSymlinks == nil {
		opts.EvalSymlinks = filepath.EvalSymlinks
	}

	var res Result
	targets := make(map[string]bool)
	for _, p := range elfPaths {
		for _, candidate := range resolvePathVariants(p, opts.EvalSymlinks) {
			targets[candidate] = true
		}
	}
	if len(targets) == 0 {
		return res, nil
	}

	inodes := make(map[string]bool)
	entries, err := os.ReadDir(opts.ProcRoot)
	if err != nil {
		return res, fmt.Errorf("read proc: %w", err)
	}
	for _, entry := range entries {
		if !entry.IsDir() || !isNumeric(entry.Name()) {
			continue
		}
		pidDir := filepath.Join(opts.ProcRoot, entry.Name())
		exe, err := os.Readlink(filepath.Join(pidDir, "exe"))
		if err != nil {
			continue
		}
		exe = strings.TrimSuffix(exe, " (deleted)")
		if !targets[resolveOne(exe, opts.EvalSymlinks)] {
			continue
		}
		res.Processes++
		fds, err := os.ReadDir(filepath.Join(pidDir, "fd"))
		if err != nil {
			continue
		}
		for _, fd := range fds {
			link, err := os.Readlink(filepath.Join(pidDir, "fd", fd.Name()))
			if err != nil {
				continue
			}
			inode, ok := socketInode(link)
			if ok {
				inodes[inode] = true
			}
		}
	}
	res.Inodes = len(inodes)
	if len(inodes) == 0 {
		return res, nil
	}

	out, err := opts.Run("ss", "-tneH", "state", "established")
	if err != nil {
		return res, fmt.Errorf("list tcp sockets: %w: %s", err, strings.TrimSpace(string(out)))
	}
	for _, line := range strings.Split(string(out), "\n") {
		conn, ok := parseSSLine(line)
		if !ok || !inodes[conn.Inode] {
			continue
		}
		_, port, ok := splitSSAddr(conn.Peer)
		if !ok || port != opts.Port {
			continue
		}
		res.Matched = append(res.Matched, conn)
	}

	for _, conn := range res.Matched {
		args, ok := killArgs(conn)
		if !ok {
			res.Errors = append(res.Errors, fmt.Sprintf("cannot parse tuple %s -> %s", conn.Local, conn.Peer))
			continue
		}
		out, err := opts.Run("ss", args...)
		if err != nil {
			res.Errors = append(res.Errors, fmt.Sprintf("%s -> %s: %v: %s", conn.Local, conn.Peer, err, strings.TrimSpace(string(out))))
			continue
		}
		res.Killed = append(res.Killed, conn)
	}
	return res, nil
}

func resolvePathVariants(p string, eval func(string) (string, error)) []string {
	if p == "" {
		return nil
	}
	out := make([]string, 0, 2)
	abs, err := filepath.Abs(p)
	if err == nil {
		p = abs
	}
	out = append(out, resolveOne(p, eval))
	if resolved := resolveOne(p, eval); resolved != p {
		out = append(out, p)
	}
	return out
}

func resolveOne(p string, eval func(string) (string, error)) string {
	if resolved, err := eval(p); err == nil {
		return resolved
	}
	return filepath.Clean(p)
}

func isNumeric(s string) bool {
	if s == "" {
		return false
	}
	for _, r := range s {
		if r < '0' || r > '9' {
			return false
		}
	}
	return true
}

func socketInode(link string) (string, bool) {
	if !strings.HasPrefix(link, "socket:[") || !strings.HasSuffix(link, "]") {
		return "", false
	}
	inode := strings.TrimSuffix(strings.TrimPrefix(link, "socket:["), "]")
	if inode == "" {
		return "", false
	}
	return inode, true
}

func parseSSLine(line string) (Conn, bool) {
	fields := strings.Fields(line)
	if len(fields) < 4 {
		return Conn{}, false
	}
	off := 0
	if fields[0] == "ESTAB" {
		off = 1
	}
	if len(fields) < off+4 {
		return Conn{}, false
	}
	local := fields[off+2]
	peer := fields[off+3]
	var inode string
	for _, f := range fields {
		if strings.HasPrefix(f, "ino:") {
			inode = strings.TrimPrefix(f, "ino:")
			break
		}
	}
	if inode == "" {
		return Conn{}, false
	}
	return Conn{Local: local, Peer: peer, Inode: inode}, true
}

func killArgs(conn Conn) ([]string, bool) {
	localHost, localPort, ok := splitSSAddr(conn.Local)
	if !ok {
		return nil, false
	}
	peerHost, peerPort, ok := splitSSAddr(conn.Peer)
	if !ok {
		return nil, false
	}
	return []string{
		"-K", "-t",
		"src", localHost, "sport", "=", ":" + strconv.Itoa(int(localPort)),
		"dst", peerHost, "dport", "=", ":" + strconv.Itoa(int(peerPort)),
	}, true
}

func splitSSAddr(addr string) (string, uint16, bool) {
	idx := strings.LastIndexByte(addr, ':')
	if idx < 0 {
		return "", 0, false
	}
	host := addr[:idx]
	portStr := addr[idx+1:]
	port, err := strconv.ParseUint(portStr, 10, 16)
	if err != nil {
		return "", 0, false
	}
	host = strings.TrimPrefix(host, "[")
	host = strings.TrimSuffix(host, "]")
	host = strings.TrimPrefix(host, "::ffff:")
	return host, uint16(port), true
}
