package main

import (
	"bufio"
	"encoding/json"
	"io"
	"strings"
)

// Tokens is the usage summary of one run.
type Tokens struct {
	Input         int `json:"input"`
	Output        int `json:"output"`
	CacheRead     int `json:"cache_read"`
	CacheCreation int `json:"cache_creation"`
}

// Metrics is what one agent run is measured by.
type Metrics struct {
	ToolCalls   int            `json:"tool_calls"`
	ToolsByName map[string]int `json:"tool_calls_by_tool"`
	ResultBytes int            `json:"result_bytes"`
	Turns       int            `json:"turns"`
	Answer      string         `json:"answer"`
	CostUSD     float64        `json:"cost_usd"`
	DurationMS  int64          `json:"agent_duration_ms"`
	Tokens      Tokens         `json:"tokens"`
	IsError     bool           `json:"is_error"`
	Subtype     string         `json:"subtype,omitempty"`
	SawResult   bool           `json:"-"`
	// BashCommands holds every command string passed to the Bash tool, in order.
	BashCommands []string `json:"-"`
}

type streamEvent struct {
	Type    string `json:"type"`
	Message struct {
		ID      string          `json:"id"`
		Content json.RawMessage `json:"content"`
	} `json:"message"`
	// result event
	Subtype    string  `json:"subtype"`
	IsError    bool    `json:"is_error"`
	Result     string  `json:"result"`
	CostUSD    float64 `json:"total_cost_usd"`
	DurationMS int64   `json:"duration_ms"`
	NumTurns   int     `json:"num_turns"`
	Usage      struct {
		Input         int `json:"input_tokens"`
		Output        int `json:"output_tokens"`
		CacheRead     int `json:"cache_read_input_tokens"`
		CacheCreation int `json:"cache_creation_input_tokens"`
	} `json:"usage"`
}

type contentBlock struct {
	Type  string `json:"type"`
	Name  string `json:"name"`
	Text  string `json:"text"`
	Input struct {
		Command string `json:"command"`
	} `json:"input"`
	Content json.RawMessage `json:"content"` // tool_result: string or []{type,text}
}

// ParseStream reads Claude Code stream-json (one JSON object per line) and
// aggregates metrics. Unknown or malformed lines are skipped.
func ParseStream(r io.Reader) (*Metrics, error) {
	m := &Metrics{ToolsByName: map[string]int{}}
	turnIDs := map[string]bool{}
	var lastText string
	br := bufio.NewReaderSize(r, 1<<20)
	for {
		line, err := br.ReadBytes('\n')
		if len(strings.TrimSpace(string(line))) > 0 {
			var ev streamEvent
			if json.Unmarshal(line, &ev) == nil {
				switch ev.Type {
				case "assistant":
					if ev.Message.ID != "" {
						turnIDs[ev.Message.ID] = true
					}
					for _, b := range blocks(ev.Message.Content) {
						switch b.Type {
						case "tool_use":
							m.ToolCalls++
							m.ToolsByName[b.Name]++
							if b.Name == "Bash" {
								m.BashCommands = append(m.BashCommands, b.Input.Command)
							}
						case "text":
							lastText = b.Text
						}
					}
				case "user":
					for _, b := range blocks(ev.Message.Content) {
						if b.Type == "tool_result" {
							m.ResultBytes += resultLen(b.Content)
						}
					}
				case "result":
					m.SawResult = true
					m.Answer = ev.Result
					m.IsError = ev.IsError
					m.Subtype = ev.Subtype
					m.CostUSD = ev.CostUSD
					m.DurationMS = ev.DurationMS
					m.Tokens = Tokens(ev.Usage)
					m.Turns = ev.NumTurns
				}
			}
		}
		if err != nil {
			if err == io.EOF {
				break
			}
			return m, err
		}
	}
	if m.Turns == 0 {
		m.Turns = len(turnIDs)
	}
	if m.Answer == "" && !m.SawResult {
		m.Answer = lastText
	}
	return m, nil
}

func blocks(raw json.RawMessage) []contentBlock {
	var bs []contentBlock
	if json.Unmarshal(raw, &bs) != nil {
		return nil // plain string content
	}
	return bs
}

func resultLen(raw json.RawMessage) int {
	var s string
	if json.Unmarshal(raw, &s) == nil {
		return len(s)
	}
	var parts []contentBlock
	if json.Unmarshal(raw, &parts) == nil {
		n := 0
		for _, p := range parts {
			n += len(p.Text)
		}
		return n
	}
	return 0
}
