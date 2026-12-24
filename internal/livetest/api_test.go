package livetest

import (
	"bufio"
	"bytes"
	"crypto/sha1"
	"encoding/base64"
	"encoding/binary"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"strings"
	"sync"
	"sync/atomic"
	"time"
)

const (
	mainPrompt     = "MAIN-PROMPT say ok"
	subagentPrompt = "SUBAGENT-PROMPT say ok"
	spawnCall      = "call_spawn1"
)

// fakeAPI imitates the APIs of OpenAI and Anthropic. It tells every agent to
// start a subagent once, if the agent has a tool for that.
type fakeAPI struct {
	mu       sync.Mutex
	hold     chan struct{} // if set, the first answer waits until it is closed
	held     chan struct{} // closed when an answer waits
	answered atomic.Int64

	subagentOnce sync.Once
	subagent     chan struct{} // closed when a Codex subagent has asked
}

func newFakeAPI() *fakeAPI {
	return &fakeAPI{held: make(chan struct{}), subagent: make(chan struct{})}
}

// wait holds back the first answer to the prompt if a test wants that. Crush
// also asks for a title, but doesn't need the answer.
func (a *fakeAPI) wait(body []byte) {
	if spawn(body) == nil {
		return
	}
	a.mu.Lock()
	hold := a.hold
	a.hold = nil
	a.mu.Unlock()
	if hold != nil {
		close(a.held)
		<-hold
	}
}

// respond answers Codex. Its subagents run in the background, so the session
// has to wait, or it ends before they have asked anything.
func (a *fakeAPI) respond(body []byte) []object {
	switch {
	case bytes.Contains(body, []byte(subagentPrompt)) && !bytes.Contains(body, []byte(spawnCall)):
		a.subagentOnce.Do(func() { close(a.subagent) })
	case bytes.Contains(body, []byte(spawnCall)):
		select {
		case <-a.subagent:
			time.Sleep(300 * time.Millisecond) // until it has its answer
		case <-time.After(10 * time.Second):
		}
	}
	return responsesEvents(spawn(body))
}

func (a *fakeAPI) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	if r.Header.Get("Upgrade") != "" {
		a.serveWebSocket(w, r)
		return
	}
	body, err := io.ReadAll(r.Body)
	if err != nil {
		return
	}
	if r.Method != http.MethodPost {
		w.Header().Set("Content-Type", "application/json")
		io.WriteString(w, `{"data":[],"models":[]}`)
		return
	}
	a.wait(body)
	a.answered.Add(1)
	w.Header().Set("Content-Type", "text/event-stream")
	send := func(event string, data any) {
		if event != "" {
			fmt.Fprintf(w, "event: %s\n", event)
		}
		if s, ok := data.(string); ok {
			fmt.Fprintf(w, "data: %s\n\n", s)
		} else {
			fmt.Fprintf(w, "data: %s\n\n", toJSON(data))
		}
		w.(http.Flusher).Flush()
	}
	call := spawn(body)
	switch {
	case strings.HasSuffix(r.URL.Path, "/responses"):
		for _, ev := range a.respond(body) {
			send(ev["type"].(string), ev)
		}
	case strings.HasSuffix(r.URL.Path, "/messages"):
		for _, ev := range messagesEvents(call) {
			send(ev["type"].(string), ev)
		}
	case strings.HasSuffix(r.URL.Path, "/chat/completions"):
		for _, ev := range chatEvents(call) {
			send("", ev)
		}
		send("", "[DONE]")
	default:
		w.WriteHeader(http.StatusNotFound)
	}
}

func toJSON(v any) string {
	b, err := json.Marshal(v)
	if err != nil {
		panic(err)
	}
	return string(b)
}

type object = map[string]any

type toolCall struct{ name, namespace, arguments string }

// spawn returns the call that starts a subagent, or nil if it isn't time for
// that.
func spawn(body []byte) *toolCall {
	text := string(body)
	if !strings.Contains(text, mainPrompt) || strings.Contains(text, subagentPrompt) || strings.Contains(text, spawnCall) {
		return nil
	}
	var request struct{ Tools []object }
	if json.Unmarshal(body, &request) != nil {
		return nil
	}
	return findTool(request.Tools, "")
}

func findTool(tools []object, namespace string) *toolCall {
	for _, tool := range tools {
		if nested, ok := tool["tools"].([]any); ok {
			var list []object
			for _, t := range nested {
				if t, ok := t.(object); ok {
					list = append(list, t)
				}
			}
			name, _ := tool["name"].(string)
			if found := findTool(list, name); found != nil {
				return found
			}
		}
		if f, ok := tool["function"].(object); ok {
			tool = f
		}
		name, _ := tool["name"].(string)
		switch name {
		case "Agent", "Task", "agent", "task", "subagent", "spawn_agent":
		default:
			continue
		}
		schema, _ := tool["parameters"].(object)
		if schema == nil {
			schema, _ = tool["input_schema"].(object)
		}
		properties, _ := schema["properties"].(object)
		arguments := object{}
		for key, value := range (object{"description": "look around", "prompt": subagentPrompt, "message": subagentPrompt, "task_name": "look",
			"subagent_type": "general-purpose", "agent": "general", "run_in_background": false, "background": false}) {
			if _, ok := properties[key]; ok {
				arguments[key] = value
			}
		}
		return &toolCall{name, namespace, toJSON(arguments)}
	}
	return nil
}

func responsesEvents(call *toolCall) []object {
	item := object{"type": "message", "id": "m1", "role": "assistant", "status": "completed", "content": []object{{"type": "output_text", "text": "ok", "annotations": []any{}}}}
	events := []object{{"type": "response.created", "response": object{"id": "r1", "status": "in_progress", "output": []any{}}}}
	if call != nil {
		item = object{"type": "function_call", "id": "f1", "call_id": spawnCall, "name": call.name, "arguments": call.arguments, "status": "completed"}
		if call.namespace != "" {
			item["namespace"] = call.namespace
		}
	} else {
		events = append(events,
			object{"type": "response.output_item.added", "output_index": 0, "item": object{"type": "message", "id": "m1", "role": "assistant", "status": "in_progress", "content": []any{}}},
			object{"type": "response.output_text.delta", "item_id": "m1", "output_index": 0, "content_index": 0, "delta": "ok"})
	}
	return append(events,
		object{"type": "response.output_item.done", "output_index": 0, "item": item},
		object{"type": "response.completed", "response": object{"id": "r1", "status": "completed", "output": []object{item},
			"usage": object{"input_tokens": 50, "input_tokens_details": object{"cached_tokens": 40}, "output_tokens": 3, "output_tokens_details": object{"reasoning_tokens": 0}, "total_tokens": 53}}})
}

func messagesEvents(call *toolCall) []object {
	block, delta, stop := object{"type": "text", "text": ""}, object{"type": "text_delta", "text": "ok"}, "end_turn"
	if call != nil {
		block = object{"type": "tool_use", "id": spawnCall, "name": call.name, "input": object{}}
		delta, stop = object{"type": "input_json_delta", "partial_json": call.arguments}, "tool_use"
	}
	return []object{
		{"type": "message_start", "message": object{"id": "msg1", "type": "message", "role": "assistant", "model": "m", "content": []any{}, "stop_reason": nil,
			"usage": object{"input_tokens": 10, "cache_read_input_tokens": 40, "cache_creation_input_tokens": 0, "output_tokens": 1}}},
		{"type": "content_block_start", "index": 0, "content_block": block},
		{"type": "content_block_delta", "index": 0, "delta": delta},
		{"type": "content_block_stop", "index": 0},
		{"type": "message_delta", "delta": object{"stop_reason": stop}, "usage": object{"output_tokens": 3}},
		{"type": "message_stop"},
	}
}

func chatEvents(call *toolCall) []object {
	chunk := func(delta object, finish any) object {
		return object{"id": "c1", "object": "chat.completion.chunk", "created": 1, "model": "m", "choices": []object{{"index": 0, "delta": delta, "finish_reason": finish}}}
	}
	first, stop := object{"role": "assistant", "content": "ok"}, "stop"
	if call != nil {
		first = object{"role": "assistant", "tool_calls": []object{{"index": 0, "id": spawnCall, "type": "function", "function": object{"name": call.name, "arguments": call.arguments}}}}
		stop = "tool_calls"
	}
	last := chunk(object{}, stop)
	last["usage"] = object{"prompt_tokens": 50, "prompt_tokens_details": object{"cached_tokens": 40}, "completion_tokens": 3, "total_tokens": 53}
	return []object{chunk(first, nil), last}
}

// serveWebSocket answers like the Responses API does over a WebSocket.
func (a *fakeAPI) serveWebSocket(w http.ResponseWriter, r *http.Request) {
	conn, rw, err := w.(http.Hijacker).Hijack()
	if err != nil {
		return
	}
	defer conn.Close()
	accept := sha1.Sum([]byte(r.Header.Get("Sec-WebSocket-Key") + "258EAFA5-E914-47DA-95CA-C5AB0DC85B11"))
	fmt.Fprintf(rw, "HTTP/1.1 101 Switching Protocols\r\nUpgrade: websocket\r\nConnection: Upgrade\r\nSec-WebSocket-Accept: %s\r\n\r\n", base64.StdEncoding.EncodeToString(accept[:]))
	rw.Flush()
	send := func(opcode byte, data []byte) {
		head := []byte{0x80 | opcode}
		if len(data) < 126 {
			head = append(head, byte(len(data)))
		} else {
			head = binary.BigEndian.AppendUint16(append(head, 126), uint16(len(data)))
		}
		rw.Write(append(head, data...))
		rw.Flush()
	}
	for {
		opcode, message, err := readFrames(rw.Reader)
		switch {
		case err != nil || opcode == 8:
			return
		case opcode == 9:
			send(10, message)
		case opcode == 1:
			if bytes.Contains(message, []byte(`"generate":false`)) { // it only prepares the connection
				send(1, []byte(`{"type":"response.created","response":{"id":"r0","status":"in_progress","output":[]}}`))
				send(1, []byte(`{"type":"response.completed","response":{"id":"r0","status":"completed","output":[]}}`))
				continue
			}
			a.wait(message)
			a.answered.Add(1)
			for _, ev := range a.respond(message) {
				send(1, []byte(toJSON(ev)))
			}
		}
	}
}

func readFrames(r *bufio.Reader) (opcode byte, message []byte, err error) {
	for {
		var head [2]byte
		if _, err := io.ReadFull(r, head[:]); err != nil {
			return 0, nil, err
		}
		if op := head[0] & 15; op != 0 {
			opcode = op
		}
		size := uint64(head[1] & 127)
		if size >= 126 {
			long := make([]byte, map[uint64]int{126: 2, 127: 8}[size])
			if _, err := io.ReadFull(r, long); err != nil {
				return 0, nil, err
			}
			size = 0
			for _, b := range long {
				size = size<<8 | uint64(b)
			}
		}
		var mask [4]byte
		if _, err := io.ReadFull(r, mask[:]); err != nil {
			return 0, nil, err
		}
		data := make([]byte, min(size, 64<<20))
		if _, err := io.ReadFull(r, data); err != nil {
			return 0, nil, err
		}
		for i := range data {
			data[i] ^= mask[i%4]
		}
		message = append(message, data...)
		if head[0]&0x80 != 0 {
			return opcode, message, nil
		}
	}
}
