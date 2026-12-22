package tui

import (
	"slices"
	"testing"
)

func TestReadRequestKeepsWhatIsNew(t *testing.T) {
	for name, tc := range map[string]struct {
		data    string
		want    []message
		earlier int
	}{
		"anthropic tool result": {`{"messages":[{"role":"user","content":"go"},{"role":"assistant","content":[{"type":"tool_use","name":"Bash","input":{"command":"ls"}}]},
			{"role":"user","content":[{"type":"tool_result","content":[{"type":"text","text":"a.go"},{"type":"text","text":"b.go"}]},{"type":"text","text":"and?"}]}]}`,
			[]message{{"tool result", "", "a.go\nb.go"}, {"user", "", "and?"}}, 2},
		"openai chat": {`{"messages":[{"role":"system","content":"be nice"},{"role":"user","content":[{"type":"text","text":"hi"},{"type":"image_url","image_url":{"url":"x"}}]}]}`,
			[]message{{"user", "", "hi"}, {"user", "", "(image)"}}, 0},
		"openai chat tool": {`{"messages":[{"role":"user","content":"hi"},{"role":"assistant","content":null,"tool_calls":[{"function":{"name":"ls","arguments":"{}"}}]},{"role":"tool","content":"done"}]}`,
			[]message{{"tool result", "", "done"}}, 2},
		"responses": {`{"input":[{"type":"message","role":"developer","content":[{"type":"input_text","text":"rules"}]},{"type":"message","role":"user","content":[{"type":"input_text","text":"hi"}]}]}`,
			[]message{{"user", "", "hi"}}, 0},
		"responses output": {`{"input":[{"type":"function_call","name":"sh","arguments":"{}"},{"type":"function_call_output","output":"ok"}]}`, []message{{"tool result", "", "ok"}}, 1},
		"responses text":   {`{"input":"hi"}`, []message{{"user", "", "hi"}}, 0},
		"gemini": {`{"request":{"contents":[{"role":"user","parts":[{"text":"hi"}]},{"role":"model","parts":[{"functionCall":{"name":"ls","args":{}}}]},{"role":"user","parts":[{"functionResponse":{"name":"ls","response":{"output":"a"}}}]}]}}`,
			[]message{{"tool result", "ls", "output: a"}}, 2},
	} {
		got, earlier, ok := readRequest([]byte(tc.data))
		if !ok || earlier != tc.earlier || !slices.Equal(got, tc.want) {
			t.Errorf("%s: %q, %d earlier, %v", name, got, earlier, ok)
		}
	}
	for _, bad := range []string{"", "{", "[]", `{"model":"m"}`, `{"messages":[{"role":"us`, `{"input":5}`} {
		if _, _, ok := readRequest([]byte(bad)); ok {
			t.Errorf("%q was read", bad)
		}
	}
}

func TestReadResponse(t *testing.T) {
	call := message{"tool call", "Read", "file_path: a.go\nlimit: 5"}
	hello := message{"assistant", "", "hello"}
	for name, tc := range map[string]struct {
		data string
		want []message
	}{
		"anthropic": {`{"type":"message","role":"assistant","content":[{"type":"thinking","thinking":"hm"},{"type":"text","text":"hello"},{"type":"tool_use","name":"Read","input":{"file_path":"a.go","limit":5}}]}`,
			[]message{{"thinking", "", "hm"}, hello, call}},
		"chat": {`{"choices":[{"message":{"role":"assistant","content":"hello","tool_calls":[{"function":{"name":"Read","arguments":"{\"file_path\":\"a.go\",\"limit\":5}"}}]}}]}`, []message{hello, call}},
		"chat stream": {"data: {\"choices\":[{\"delta\":{\"reasoning_content\":\"hm\"}}]}\n\ndata: {\"choices\":[{\"delta\":{\"content\":\"hel\"}}]}\n\ndata: {\"choices\":[{\"delta\":{\"content\":\"lo\"}}]}\n\n" +
			"data: {\"choices\":[{\"delta\":{\"tool_calls\":[{\"index\":0,\"function\":{\"name\":\"Read\",\"arguments\":\"{\\\"file_path\\\":\\\"a.go\\\",\"}}]}}]}\r\n\r\n" +
			"data: {\"choices\":[{\"delta\":{\"tool_calls\":[{\"index\":0,\"function\":{\"arguments\":\"\\\"limit\\\":5}\"}}]}}]}\n\ndata: {\"choices\":[],\"usage\":{}}\n\ndata: [DONE]\n\n",
			[]message{{"thinking", "", "hm"}, hello, call}},
		"responses": {`{"id":"r","output":[{"type":"reasoning","summary":[]},{"type":"message","role":"assistant","content":[{"type":"output_text","text":"hello"}]}]}`, []message{hello}},
		"websocket": {`{"type":"response.created","response":{"output":[]}}{"type":"response.output_text.delta","output_index":0,"delta":"hel"}{"type":"response.output_item.done","output_index":0,"item":{"type":"message","role":"assistant","content":[{"type":"output_text","text":"hello"}]}}` +
			`{"type":"response.output_item.done","output_index":1,"item":{"type":"function_call","name":"Read","arguments":"{\"file_path\":\"a.go\",\"limit\":5}"}}{"type":"response.completed","response":{"output":[]}}`, []message{hello, call}},
		"cut off":       {`{"type":"response.output_text.delta","output_index":0,"delta":"hello"}{"type":"resp`, []message{hello}},
		"gemini":        {"data: {\"candidates\":[{\"content\":{\"role\":\"model\",\"parts\":[{\"text\":\"hel\"}]}}]}\n\ndata: {\"response\":{\"candidates\":[{\"content\":{\"parts\":[{\"text\":\"lo\"}]}}]}}\n\n", []message{hello}},
		"gemini array":  {`[{"candidates":[{"content":{"parts":[{"text":"hello"},{"functionCall":{"name":"Read","args":{"file_path":"a.go","limit":5}}}]}}]}]`, []message{hello, call}},
		"not a message": {"<html>", nil},
	} {
		if got := readResponse([]byte(tc.data)); !slices.Equal(got, tc.want) {
			t.Errorf("%s: %q", name, got)
		}
	}
}

func TestReadableKeepsOrderAndText(t *testing.T) {
	for in, want := range map[string]string{`{"b":"x\ny","a":{"c":1}}`: "b: \nx\ny\na: {\"c\":1}", `"text"`: "text", `{"a":`: `{"a":`, "": "", `[1]`: "[1]", "{}": ""} {
		if got := readable([]byte(in)); got != want {
			t.Errorf("%s: %q", in, got)
		}
	}
}
