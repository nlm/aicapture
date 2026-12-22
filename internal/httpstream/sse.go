package httpstream

import "bytes"

type SSEParser struct {
	line      []byte
	afterCR   bool
	firstLine bool
	data      []byte
	event     string
	id        string
	cut       bool // the next line may be the tail of a line with a lost start
}

func NewSSEParser() *SSEParser {
	return &SSEParser{firstLine: true}
}

func (p *SSEParser) Feed(data []byte) []SSEEvent {
	var events []SSEEvent
	for _, b := range data {
		if p.afterCR {
			p.afterCR = false
			if b == '\n' {
				continue
			}
		}
		if b == '\r' || b == '\n' {
			if b == '\r' {
				p.afterCR = true
			}
			line := p.line
			p.line = p.line[:0]
			if ev, ok := p.processLine(line); ok {
				events = append(events, ev)
			}
			continue
		}
		p.line = append(p.line, b)
	}
	return events
}

// skip drops the event being read after some of the stream was lost.
func (p *SSEParser) skip() {
	p.line, p.data, p.event = p.line[:0], p.data[:0], ""
	p.afterCR = false
	p.cut = true
}

func startsSSEField(line []byte) bool {
	for _, field := range []string{"data:", "event:", "id:", "retry:", ":"} {
		if bytes.HasPrefix(line, []byte(field)) {
			return true
		}
	}
	return false
}

func (p *SSEParser) processLine(line []byte) (SSEEvent, bool) {
	if p.cut {
		p.cut = false
		if !startsSSEField(line) {
			return SSEEvent{}, false
		}
	}
	if p.firstLine {
		p.firstLine = false
		if len(line) >= 3 && line[0] == 0xEF && line[1] == 0xBB && line[2] == 0xBF {
			line = line[3:]
		}
	}
	if len(line) == 0 {
		if len(p.data) == 0 {
			p.event = ""
			return SSEEvent{}, false
		}
		evData := make([]byte, len(p.data)-1)
		copy(evData, p.data[:len(p.data)-1])
		name := p.event
		if name == "" {
			name = "message"
		}
		ev := SSEEvent{Event: name, ID: p.id, Data: evData}
		p.data = p.data[:0]
		p.event = ""
		return ev, true
	}
	if line[0] == ':' {
		return SSEEvent{}, false
	}
	var field, value []byte
	for i, b := range line {
		if b == ':' {
			field = line[:i]
			value = line[i+1:]
			if len(value) > 0 && value[0] == ' ' {
				value = value[1:]
			}
			break
		}
	}
	if field == nil {
		field = line
	}
	switch string(field) {
	case "data":
		p.data = append(p.data, value...)
		p.data = append(p.data, '\n')
	case "event":
		p.event = string(value)
	case "id":
		for _, b := range value {
			if b == 0 {
				return SSEEvent{}, false
			}
		}
		p.id = string(value)
	}
	return SSEEvent{}, false
}
