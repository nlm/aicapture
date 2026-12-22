package tui

import (
	"bytes"
	"encoding/json"
	"io"
	"slices"
	"strings"
)

// message is a part of a conversation, whichever API it comes from.
type message struct {
	role string // user, assistant, thinking, tool call, tool result, ...
	name string // of the tool
	text string
}

// part covers the content parts and items of all supported APIs.
type part struct {
	Type     string `json:"type"`
	Role     string `json:"role"`
	Text     string `json:"text"`
	Thinking string `json:"thinking"`
	Thought  bool   `json:"thought"`

	Name      string          `json:"name"`
	Input     json.RawMessage `json:"input"`
	Arguments string          `json:"arguments"`
	Output    json.RawMessage `json:"output"`
	Content   json.RawMessage `json:"content"`
	Summary   []part          `json:"summary"`
	ToolCalls []toolCall      `json:"tool_calls"`
	Reasoning string          `json:"reasoning_content"`

	Parts            []part    `json:"parts"`
	FunctionCall     *function `json:"functionCall"`
	FunctionResponse *function `json:"functionResponse"`
}

type toolCall struct {
	Index    int `json:"index"`
	Function struct {
		Name      string `json:"name"`
		Arguments string `json:"arguments"`
	} `json:"function"`
}

type function struct {
	Name     string          `json:"name"`
	Args     json.RawMessage `json:"args"`
	Response json.RawMessage `json:"response"`
}

// readRequest returns what is new in a request: everything after the last
// thing the model said. The rest is only counted.
func readRequest(data []byte) (messages []message, earlier int, ok bool) {
	var body struct {
		Messages []part          `json:"messages"`
		Input    json.RawMessage `json:"input"`
		Contents []part          `json:"contents"`
		Request  *struct {
			Contents []part `json:"contents"`
		} `json:"request"`
	}
	if json.Unmarshal(data, &body) != nil {
		return nil, 0, false
	}
	items := slices.Concat(body.Messages, body.Contents)
	if body.Request != nil {
		items = append(items, body.Request.Contents...)
	}
	if len(body.Input) > 0 {
		var text string
		if json.Unmarshal(body.Input, &text) == nil {
			items = append(items, part{Role: "user", Text: text})
		} else if json.Unmarshal(body.Input, &items) != nil {
			return nil, 0, false
		}
	}
	if len(items) == 0 {
		return nil, 0, false
	}
	for i, item := range items {
		read := item.messages("")
		if slices.ContainsFunc(read, message.fromModel) {
			messages, earlier = nil, i+1
			continue
		}
		if item.Role != "system" && item.Role != "developer" {
			messages = append(messages, read...)
		}
	}
	return messages, earlier, true
}

func (m message) fromModel() bool {
	return m.role == "assistant" || m.role == "thinking" || m.role == "tool call"
}

// messages reads a part. role is that of the message around it.
func (p part) messages(role string) (out []message) {
	switch p.Role {
	case "":
	case "model":
		role = "assistant"
	case "tool", "function":
		role = "tool result"
	default:
		role = p.Role
	}
	add := func(role, name, text string) {
		if strings.TrimSpace(text) != "" || name != "" {
			out = append(out, message{role, name, text})
		}
	}
	switch {
	case p.FunctionCall != nil:
		add("tool call", p.FunctionCall.Name, readable(p.FunctionCall.Args))
	case p.FunctionResponse != nil:
		add("tool result", p.FunctionResponse.Name, readable(p.FunctionResponse.Response))
	case p.Type == "tool_use" || p.Type == "server_tool_use" || p.Type == "custom_tool_call":
		add("tool call", p.Name, readable(p.Input))
	case p.Type == "function_call":
		add("tool call", p.Name, readable([]byte(p.Arguments)))
	case p.Type == "function_call_output" || p.Type == "custom_tool_call_output":
		add("tool result", "", readable(p.Output))
	case p.Type == "tool_result":
		add("tool result", "", contentText(p.Content))
	case p.Type == "thinking":
		add("thinking", "", p.Thinking)
	case p.Type == "reasoning":
		for _, s := range p.Summary {
			add("thinking", "", s.Text)
		}
	case p.Type == "image" || p.Type == "image_url" || p.Type == "input_image":
		add(role, "", "(image)")
	case p.Thought:
		add("thinking", "", p.Text)
	default:
		add("thinking", "", p.Reasoning)
		add(role, "", p.Text)
		var text string
		var parts []part
		if role == "tool result" {
			add(role, "", contentText(p.Content))
		} else if json.Unmarshal(p.Content, &text) == nil {
			add(role, "", text)
		} else if json.Unmarshal(p.Content, &parts) == nil {
			for _, inner := range parts {
				out = append(out, inner.messages(role)...)
			}
		}
		for _, inner := range p.Parts {
			out = append(out, inner.messages(role)...)
		}
		for _, c := range p.ToolCalls {
			add("tool call", c.Function.Name, readable([]byte(c.Function.Arguments)))
		}
	}
	return out
}

// contentText is content that is either text or a list of parts.
func contentText(data json.RawMessage) string {
	var parts []part
	if json.Unmarshal(data, &parts) != nil {
		return readable(data)
	}
	var texts []string
	for _, m := range (part{Content: data}).messages("text") {
		texts = append(texts, m.text)
	}
	return strings.Join(texts, "\n")
}

// readable writes a JSON object as one "name: value" per line, in its order.
func readable(data []byte) string {
	data = bytes.TrimSpace(data)
	var text string
	if json.Unmarshal(data, &text) == nil {
		return text
	}
	d := json.NewDecoder(bytes.NewReader(data))
	if t, err := d.Token(); err != nil || t != json.Delim('{') {
		return string(data)
	}
	var lines []string
	for d.More() {
		name, err := d.Token()
		var v json.RawMessage
		if err != nil || d.Decode(&v) != nil {
			return string(data)
		}
		text := string(v)
		var s string
		if json.Unmarshal(v, &s) == nil {
			text = s
		}
		if strings.Contains(text, "\n") {
			text = "\n" + text
		}
		lines = append(lines, name.(string)+": "+text)
	}
	return strings.Join(lines, "\n")
}

// event covers the streamed events and the plain responses of all APIs.
type event struct {
	part
	Index        int             `json:"index"`
	ContentBlock *part           `json:"content_block"`
	Delta        json.RawMessage `json:"delta"`
	Choices      []struct {
		Delta   part `json:"delta"`
		Message part `json:"message"`
	} `json:"choices"`
	OutputIndex int    `json:"output_index"`
	Item        *part  `json:"item"`
	Items       []part `json:"-"`
	Candidates  []struct {
		Content part `json:"content"`
	} `json:"candidates"`
	Response *event `json:"response"`
}

// readResponse puts a response together, however it was sent.
func readResponse(data []byte) []message {
	var reply reply
	data = bytes.TrimSpace(data)
	if len(data) > 0 && (data[0] == '{' || data[0] == '[') {
		d := json.NewDecoder(bytes.NewReader(data))
		for {
			var raw json.RawMessage
			if err := d.Decode(&raw); err != nil {
				if err != io.EOF {
					break // cut off
				}
				return reply.messages()
			}
			var list []json.RawMessage
			if json.Unmarshal(raw, &list) != nil {
				list = []json.RawMessage{raw}
			}
			for _, one := range list {
				reply.add(one)
			}
		}
		return reply.messages()
	}
	for l := range bytes.SplitSeq(data, []byte("\n")) {
		if payload, ok := bytes.CutPrefix(bytes.TrimSpace(l), []byte("data:")); ok {
			reply.add(payload)
		}
	}
	return reply.messages()
}

// reply collects the blocks of a response in the order they started in.
type reply struct {
	blocks []block
}

type block struct {
	key  string
	done bool // text is complete
	message
	args string // JSON of a tool call
}

func (r *reply) block(key string, m message) *block {
	i := slices.IndexFunc(r.blocks, func(b block) bool { return b.key == key })
	if i < 0 {
		i = len(r.blocks)
		r.blocks = append(r.blocks, block{key: key, message: m})
	}
	return &r.blocks[i]
}

func (r *reply) whole(key string, p part) {
	r.blocks = slices.DeleteFunc(r.blocks, func(b block) bool { return b.key == key })
	for _, m := range p.messages("assistant") {
		r.blocks = append(r.blocks, block{key: key, done: true, message: m})
	}
}

func (r *reply) add(data []byte) {
	var ev event
	if json.Unmarshal(data, &ev) != nil {
		return
	}
	if ev.Response != nil && len(ev.Response.Candidates) > 0 { // Gemini Code Assist
		ev = *ev.Response
	}
	key := func(kind string, n int) string { return kind + string(rune('0'+n)) }
	switch {
	case ev.ContentBlock != nil:
		b := *ev.ContentBlock
		switch b.Type {
		case "tool_use", "server_tool_use":
			r.block(key("block", ev.Index), message{role: "tool call", name: b.Name})
		case "thinking":
			r.block(key("block", ev.Index), message{role: "thinking", text: b.Thinking})
		case "text":
			r.block(key("block", ev.Index), message{role: "assistant", text: b.Text})
		}
	case ev.Type == "content_block_delta":
		var d struct {
			Text     string `json:"text"`
			Thinking string `json:"thinking"`
			JSON     string `json:"partial_json"`
		}
		if json.Unmarshal(ev.Delta, &d) == nil {
			b := r.block(key("block", ev.Index), message{role: "assistant"})
			b.text += d.Text + d.Thinking
			b.args += d.JSON
		}
	case ev.Type == "response.output_text.delta" || ev.Type == "response.reasoning_summary_text.delta":
		var text string
		if json.Unmarshal(ev.Delta, &text) == nil {
			role := map[bool]string{true: "assistant", false: "thinking"}[ev.Type == "response.output_text.delta"]
			r.block(key("item", ev.OutputIndex), message{role: role}).text += text
		}
	case ev.Type == "response.output_item.done" && ev.Item != nil:
		r.whole(key("item", ev.OutputIndex), *ev.Item)
	case len(ev.Choices) > 0:
		c := ev.Choices[0]
		if len(c.Message.Content) > 0 || len(c.Message.ToolCalls) > 0 {
			r.whole("message", c.Message)
			return
		}
		if c.Delta.Reasoning != "" {
			r.block("thinking", message{role: "thinking"}).text += c.Delta.Reasoning
		}
		var text string
		if json.Unmarshal(c.Delta.Content, &text) == nil && text != "" {
			r.block("text", message{role: "assistant"}).text += text
		}
		for _, t := range c.Delta.ToolCalls {
			b := r.block(key("tool", t.Index), message{role: "tool call"})
			b.name += t.Function.Name
			b.args += t.Function.Arguments
		}
	case len(ev.Candidates) > 0:
		for _, m := range ev.Candidates[0].Content.messages("assistant") {
			if n := len(r.blocks); m.name == "" && n > 0 && r.blocks[n-1].role == m.role && r.blocks[n-1].name == "" {
				r.blocks[n-1].text += m.text
			} else {
				r.blocks = append(r.blocks, block{message: m})
			}
		}
	case ev.Type == "message" && len(ev.Content) > 0: // Anthropic, not streamed
		r.whole("message", ev.part)
	case ev.Type == "" && len(ev.Output) > 0: // Responses API, not streamed
		var items []part
		if json.Unmarshal(ev.Output, &items) == nil {
			for i, item := range items {
				r.whole(key("item", i), item)
			}
		}
	}
}

func (r *reply) messages() (out []message) {
	for _, b := range r.blocks {
		if b.args != "" {
			b.text = readable([]byte(b.args))
		}
		if strings.TrimSpace(b.text) != "" || b.name != "" {
			out = append(out, b.message)
		}
	}
	return out
}
