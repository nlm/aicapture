package metrics

// tokenUsage holds the token counts a provider reported. Input is always the
// full prompt size, including cached tokens.
type tokenUsage struct {
	Input      *int64
	CacheRead  *int64
	CacheWrite *int64
	Output     *int64
}

func tokenCount(m map[string]any, key string) *int64 {
	if n, ok := int64Val(m[key]); ok {
		return &n
	}
	return nil
}

func valueOf(n *int64) int64 {
	if n == nil {
		return 0
	}
	return *n
}

func firstCount(counts ...*int64) *int64 {
	for _, n := range counts {
		if n != nil {
			return n
		}
	}
	return nil
}

// parseUsage reads an OpenAI (chat or Responses) or Anthropic usage object.
// OpenAI counts cached tokens in its input total. Anthropic reports them
// separately, so they are added here.
func parseUsage(v any) tokenUsage {
	m, ok := v.(map[string]any)
	if !ok {
		return tokenUsage{}
	}
	u := tokenUsage{
		Input:  firstCount(tokenCount(m, "prompt_tokens"), tokenCount(m, "input_tokens")),
		Output: firstCount(tokenCount(m, "completion_tokens"), tokenCount(m, "output_tokens")),
	}
	for _, key := range []string{"prompt_tokens_details", "input_tokens_details"} {
		if details, ok := m[key].(map[string]any); ok {
			u.CacheRead = firstCount(u.CacheRead, tokenCount(details, "cached_tokens"))
			u.CacheWrite = firstCount(u.CacheWrite, tokenCount(details, "cache_write_tokens"))
		}
	}
	if m["prompt_tokens"] != nil {
		return u
	}
	read, write := tokenCount(m, "cache_read_input_tokens"), tokenCount(m, "cache_creation_input_tokens")
	if read == nil && write == nil {
		return u
	}
	u.CacheRead, u.CacheWrite = read, write
	if u.Input != nil {
		u.Input = new(*u.Input + valueOf(read) + valueOf(write))
	}
	return u
}

// merge takes in later counts from the same response. Providers send running
// totals, so the latest wins. A smaller input is ignored: it is a placeholder,
// or leaves out the cached tokens that an earlier event reported.
func (u *tokenUsage) merge(next tokenUsage) {
	if next.Input != nil && *next.Input >= valueOf(u.Input) {
		u.Input = next.Input
		u.CacheRead = firstCount(next.CacheRead, u.CacheRead)
		u.CacheWrite = firstCount(next.CacheWrite, u.CacheWrite)
	}
	u.Output = firstCount(next.Output, u.Output)
}
