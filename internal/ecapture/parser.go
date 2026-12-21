package ecapture

import (
	"bufio"
	"encoding/hex"
	"encoding/json"
	"io"
	"net"
	"strconv"
	"strings"
	"time"
)

type Record struct {
	Time         time.Time
	Probe        string
	Proto        string
	Direction    string
	SrcIP        string
	SrcPort      uint32
	DstIP        string
	DstPort      uint32
	PID          int64
	PName        string
	ConnectionID string
	Kind         string
	Offset       uint64
	End          bool
	Length       uint32
	StreamID     string
	Metadata     map[string]any
	Data         []byte
}

type Parser struct {
	r           *bufio.Reader
	skipped     int
	pushback    string
	hasPushback bool
}

func NewParser(r io.Reader) *Parser {
	return &Parser{r: bufio.NewReader(r)}
}

func (p *Parser) Skipped() int { return p.skipped }

func (p *Parser) nextLine() (string, error) {
	if p.hasPushback {
		p.hasPushback = false
		line := p.pushback
		p.pushback = ""
		return line, nil
	}
	return p.readLine()
}

func (p *Parser) unreadLine(line string) {
	p.pushback = line
	p.hasPushback = true
}

func (p *Parser) readLine() (string, error) {
	line, err := p.r.ReadString('\n')
	if err != nil {
		return "", err
	}
	line = strings.TrimSuffix(line, "\n")
	line = strings.TrimSuffix(line, "\r")
	return line, nil
}

func (p *Parser) Next() (*Record, error) {
	for {
		line, err := p.nextLine()
		if err != nil {
			return nil, io.EOF
		}
		rec, ok := parseHeader(line)
		if !ok {
			if strings.TrimSpace(line) != "" {
				p.skipped++
			}
			continue
		}
		if rec.Length == 0 {
			return rec, nil
		}
		var payload string
		for {
			payload, err = p.nextLine()
			if err != nil {
				return nil, io.EOF
			}
			if payload != "" {
				break
			}
		}
		if len(payload) != int(rec.Length)*2 {
			p.unreadLine(payload)
			p.skipped++
			continue
		}
		data, err := hex.DecodeString(payload)
		if err != nil {
			p.unreadLine(payload)
			p.skipped++
			continue
		}
		rec.Data = data
		return rec, nil
	}
}

func stripConsolePrefix(line string) string {
	if !strings.HasPrefix(line, "[log_type=") {
		return line
	}
	idx := strings.Index(line, "] ")
	if idx < 0 {
		return line
	}
	return line[idx+2:]
}

func parseHeader(line string) (*Record, bool) {
	line = stripConsolePrefix(line)
	if !strings.HasPrefix(line, "[") {
		return nil, false
	}
	tsEnd := strings.Index(line, "] ")
	if tsEnd < 0 {
		return nil, false
	}
	ts, err := time.Parse(time.RFC3339Nano, line[1:tsEnd])
	if err != nil {
		return nil, false
	}
	rest := line[tsEnd+2:]
	kindPos := strings.Index(rest, " kind=")
	if kindPos < 0 {
		return nil, false
	}
	prefix := rest[:kindPos]
	metadata, tail, ok := splitMetadata(rest[kindPos+1:])
	if !ok {
		return nil, false
	}
	fields := tokenize(prefix + " " + tail)
	if len(fields) < 8 {
		return nil, false
	}
	rec := &Record{Time: ts, Metadata: metadata}
	if fields[0] == "" || fields[1] == "" {
		return nil, false
	}
	rec.Proto = fields[0]
	rec.Direction = normalizeDirection(fields[1])
	srcIP, srcPort, err := splitHostPort(fields[2])
	if err != nil {
		return nil, false
	}
	dstIP, dstPort, err := splitHostPort(fields[4])
	if err != nil || fields[3] != "->" {
		return nil, false
	}
	rec.SrcIP, rec.SrcPort, rec.DstIP, rec.DstPort = srcIP, srcPort, dstIP, dstPort
	var haveKind, haveOffset, haveLength, haveEncoding bool
	for _, tok := range fields[5:] {
		key, val, found := strings.Cut(tok, "=")
		if !found {
			return nil, false
		}
		switch key {
		case "pid":
			n, err := strconv.ParseInt(val, 10, 64)
			if err != nil {
				return nil, false
			}
			rec.PID = n
		case "pname":
			s, err := strconv.Unquote(val)
			if err != nil {
				return nil, false
			}
			rec.PName = s
		case "connection":
			s, err := strconv.Unquote(val)
			if err != nil {
				return nil, false
			}
			rec.ConnectionID = s
		case "kind":
			rec.Kind = val
			haveKind = true
		case "offset":
			n, err := strconv.ParseUint(val, 10, 64)
			if err != nil {
				return nil, false
			}
			rec.Offset = n
			haveOffset = true
		case "end":
			b, err := strconv.ParseBool(val)
			if err != nil {
				return nil, false
			}
			rec.End = b
		case "length":
			n, err := strconv.ParseUint(val, 10, 32)
			if err != nil {
				return nil, false
			}
			rec.Length = uint32(n)
			haveLength = true
		case "encoding":
			if val != "hex" {
				return nil, false
			}
			haveEncoding = true
		case "stream":
			rec.StreamID = val
		}
	}
	if !haveKind || !haveOffset || !haveLength || !haveEncoding || rec.ConnectionID == "" {
		return nil, false
	}
	return rec, true
}

func splitMetadata(text string) (map[string]any, string, bool) {
	search := 0
	for {
		idx := strings.Index(text[search:], " metadata={")
		if idx < 0 {
			return nil, "", false
		}
		idx += search
		candidate := text[idx+1:]
		var meta map[string]any
		if err := json.Unmarshal([]byte(candidate[len("metadata="):]), &meta); err == nil {
			return meta, text[:idx], true
		}
		search = idx + 1
	}
}

func tokenize(s string) []string {
	var out []string
	var cur strings.Builder
	inQuote := false
	escaped := false
	flush := func() {
		if cur.Len() > 0 {
			out = append(out, cur.String())
			cur.Reset()
		}
	}
	for _, r := range s {
		if inQuote {
			cur.WriteRune(r)
			if escaped {
				escaped = false
			} else if r == '\\' {
				escaped = true
			} else if r == '"' {
				inQuote = false
			}
			continue
		}
		switch r {
		case ' ':
			flush()
		case '"':
			inQuote = true
			cur.WriteRune(r)
		default:
			cur.WriteRune(r)
		}
	}
	flush()
	return out
}

func normalizeDirection(dir string) string {
	switch dir {
	case "client_to_server", "request":
		return "request"
	case "server_to_client", "response":
		return "response"
	default:
		return dir
	}
}

func splitHostPort(s string) (string, uint32, error) {
	host, portStr, err := net.SplitHostPort(s)
	if err != nil {
		return "", 0, err
	}
	port, err := strconv.ParseUint(portStr, 10, 32)
	if err != nil {
		return "", 0, err
	}
	return host, uint32(port), nil
}
