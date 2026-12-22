package provider

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"regexp"
	"slices"
	"strconv"
	"strings"

	"github.com/shtmthw/optine/internal/harnessSession"
)

// OpenAIBaseURL is OpenAI's API; a variable so tests can stand in for it.
var OpenAIBaseURL = "https://api.openai.com/v1"

// OpenAI's model list has names only, so context windows and effort levels
// come from this table, taken from its model pages in December 2026. The
// first matching prefix wins, so longer names come before the family they
// belong to. "none" is spelled off here.
var openAITable = []struct {
	prefix         string
	window, output int
	levels         string
	def            harnessSession.Effort
}{
	{"gpt-6.3-astra", 1_050_000, 128_000, "low medium high xhigh max", "medium"},
	{"gpt-6.2", 1_050_000, 128_000, "low medium high xhigh max", ""},
	{"gpt-6.1-sol", 1_050_000, 128_000, "low medium high xhigh max", "medium"},
	{"gpt-6.1-terra", 1_050_000, 128_000, "off low medium high xhigh max", "medium"},
	{"gpt-6-astra", 1_050_000, 128_000, "low medium high xhigh max", ""},
	{"gpt-6-sol", 1_050_000, 128_000, "off low medium high xhigh max", "medium"},
	{"gpt-6-luna", 1_050_000, 128_000, "off low medium high xhigh max", "medium"},
	{"gpt-5.6", 1_050_000, 128_000, "off low medium high xhigh max", "medium"},
	{"gpt-5.5-pro", 1_050_000, 128_000, "medium high xhigh", "high"},
	{"gpt-5.5", 1_050_000, 128_000, "off low medium high xhigh", "medium"},
	{"gpt-5.4-pro", 1_050_000, 128_000, "medium high xhigh", "medium"},
	{"gpt-5.4-mini", 400_000, 128_000, "off low medium high xhigh", "off"},
	{"gpt-5.4-nano", 400_000, 128_000, "off low medium high xhigh", "off"},
	{"gpt-5.4", 1_050_000, 128_000, "off low medium high xhigh", "off"},
	{"gpt-5.2-pro", 400_000, 128_000, "medium high xhigh", ""},
	{"gpt-5.2", 400_000, 128_000, "off low medium high xhigh", "off"},
	{"gpt-5.1", 400_000, 128_000, "off low medium high", "off"},
	{"gpt-4.1", 1_047_576, 32_768, "", ""},
	{"gpt-4o", 128_000, 16_384, "", ""},
	// Any other GPT-5 or later: the smallest window of those above, and the
	// three levels every model that is not a pro one takes.
	{"gpt-", 400_000, 128_000, "low medium high", ""},
}

var (
	openAIVersion  = regexp.MustCompile(`^gpt-(\d+)`)
	openAISnapshot = regexp.MustCompile(`-\d{4}-\d{2}-\d{2}$`)
	// openAIOther are parts of the names of GPT models that do not take text
	// and tools through the Responses API.
	openAIOther = []string{"audio", "realtime", "live", "image", "tts", "transcribe", "translate", "search", "chat", "instruct", "oss"}
)

// openAIModel returns what is known about a listed name, and false for one
// that is not a text model with tools, or is a dated copy of another.
func openAIModel(id string) (HostedModel, bool) {
	m := openAIVersion.FindStringSubmatch(id)
	if m == nil || openAISnapshot.MatchString(id) {
		return HostedModel{}, false
	}
	for _, part := range openAIOther {
		if strings.Contains(id, part) {
			return HostedModel{}, false
		}
	}

	for _, row := range openAITable {
		if !strings.HasPrefix(id, row.prefix) {
			continue
		}
		if major, _ := strconv.Atoi(m[1]); row.prefix == "gpt-" && major < 5 {
			return HostedModel{}, false
		}

		var levels []harnessSession.Effort
		for _, level := range strings.Fields(row.levels) {
			levels = append(levels, harnessSession.Effort(level))
		}

		return HostedModel{
			ID: id,
			// The window holds the reply too, and OpenAI keeps room for the
			// longest one.
			ContextLength: row.window - row.output,
			MaxOutput:     row.output,
			Effort:        harnessSession.NewEffortSupport(levels, row.def),
			Reasoning:     len(levels) > 0,
		}, true
	}

	return HostedModel{}, false
}

func openAIModels(ctx context.Context, apiKey string) ([]HostedModel, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, OpenAIBaseURL+"/models", nil)
	if err != nil {
		return nil, err
	}
	req.Header.Set("Authorization", "Bearer "+apiKey)

	resp, err := globalRemoteClient.Do(req)
	if err != nil {
		return nil, fmt.Errorf("OpenAI request failed: %w", err)
	}
	defer resp.Body.Close()

	switch resp.StatusCode {
	case http.StatusOK:
	case http.StatusUnauthorized:
		return nil, fmt.Errorf("invalid OpenAI API key")
	default:
		return nil, fmt.Errorf("OpenAI returned %s: %s", resp.Status, bodySnippet(resp.Body))
	}

	var list struct {
		Data []struct {
			ID      string `json:"id"`
			Created int64  `json:"created"`
		} `json:"data"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&list); err != nil {
		return nil, fmt.Errorf("decoding OpenAI's model list: %w", err)
	}
	slices.SortStableFunc(list.Data, func(a, b struct {
		ID      string `json:"id"`
		Created int64  `json:"created"`
	}) int {
		return int(b.Created - a.Created)
	})

	var models []HostedModel
	for _, entry := range list.Data {
		if m, ok := openAIModel(entry.ID); ok {
			models = append(models, m)
		}
	}

	return models, nil
}
