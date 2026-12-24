package assistant

// OpenAI's Responses API, and only the part of it guard uses: one POST with a list
// of tools, answered with text or with calls to them. Written against the fields
// of OpenAI's own Go client (github.com/openai/openai-go, v3.111.0) rather than
// importing it — it is several megabytes of types for one request.

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math/rand/v2"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/hushkey-app/guard/internal/telemetry/model"
)

// base is where OpenAI answers. A variable for the tests, which stand something
// else there; nothing in guard sets it.
var base = "https://api.openai.com/v1"

// retryPause is the first wait after an answer worth trying again.
var retryPause = time.Second

const attempts = 3

type openAI struct {
	key  string
	http *http.Client
}

func newOpenAI(key string) *openAI {
	// One call writes at most a page. The two minutes are for a slow day, and the
	// question has its own limit over all of them.
	return &openAI{key: key, http: &http.Client{Timeout: 2 * time.Minute}}
}

type reasoning struct {
	Effort string `json:"effort"`
}

type toolSpec struct {
	Type        string         `json:"type"`
	Name        string         `json:"name"`
	Description string         `json:"description"`
	Parameters  map[string]any `json:"parameters"`
	// Strict is said out loud because leaving it out means true, and strict wants
	// every optional field listed as required and nullable. Guard checks what it
	// is given either way, and answers a wrong call with what was wrong.
	Strict bool `json:"strict"`
}

type respondRequest struct {
	Model           string            `json:"model"`
	Instructions    string            `json:"instructions,omitempty"`
	Input           []json.RawMessage `json:"input"`
	Tools           []toolSpec        `json:"tools,omitempty"`
	ToolChoice      string            `json:"tool_choice,omitempty"`
	MaxOutputTokens int               `json:"max_output_tokens"`
	Reasoning       *reasoning        `json:"reasoning,omitempty"`
	// Store is always false and always sent: left out, OpenAI keeps the exchange
	// for thirty days, and this one has somebody's logs in it.
	Store bool `json:"store"`
}

type respondUsage struct {
	InputTokens  int64 `json:"input_tokens"`
	InputDetails struct {
		Cached     int64 `json:"cached_tokens"`
		CacheWrite int64 `json:"cache_write_tokens"`
	} `json:"input_tokens_details"`
	OutputTokens int64 `json:"output_tokens"`
}

type respondError struct {
	Code    string `json:"code"`
	Type    string `json:"type"`
	Message string `json:"message"`
}

type respondAnswer struct {
	Status     string            `json:"status"`
	Output     []json.RawMessage `json:"output"`
	Usage      *respondUsage     `json:"usage"`
	Error      *respondError     `json:"error"`
	Incomplete *struct {
		Reason string `json:"reason"`
	} `json:"incomplete_details"`
}

type functionCall struct {
	CallID    string `json:"call_id"`
	Name      string `json:"name"`
	Arguments string `json:"arguments"`
}

// read picks the calls and the text out of what came back.
func (a respondAnswer) read() (calls []functionCall, text string) {
	var said []string
	for _, raw := range a.Output {
		var item struct {
			functionCall
			Type    string `json:"type"`
			Phase   string `json:"phase"`
			Content []struct {
				Type    string `json:"type"`
				Text    string `json:"text"`
				Refusal string `json:"refusal"`
			} `json:"content"`
		}
		if json.Unmarshal(raw, &item) != nil {
			continue
		}
		switch item.Type {
		case "function_call":
			calls = append(calls, item.functionCall)
		case "message":
			for _, part := range item.Content {
				switch part.Type {
				case "output_text":
					said = append(said, part.Text)
				case "refusal":
					said = append(said, part.Refusal)
				}
			}
		}
	}
	return calls, strings.TrimSpace(strings.Join(said, "\n\n"))
}

// respond makes one call, trying again where trying again can help.
//
// The answer is returned beside an error when there was one: a call that ran out
// of room was still paid for.
func (o *openAI) respond(ctx context.Context, ask respondRequest) (respondAnswer, error) {
	body, err := json.Marshal(ask)
	if err != nil {
		return respondAnswer{}, err
	}
	pause := retryPause
	for attempt := 1; ; attempt++ {
		answer, wait, err := o.once(ctx, body)
		if err == nil {
			return answer, nil
		}
		var again *retryable
		if !errors.As(err, &again) || attempt == attempts {
			return answer, err
		}
		if wait == 0 {
			wait = pause + time.Duration(rand.Int64N(int64(pause)/2+1))
			pause *= 3
		}
		// Past this somebody is better told than kept waiting.
		if wait > 20*time.Second {
			return answer, err
		}
		select {
		case <-ctx.Done():
			return answer, errors.New("that took too long — ask about a shorter stretch of time")
		case <-time.After(wait):
		}
	}
}

// retryable is a failure that is OpenAI's and passing.
type retryable struct{ error }

func (o *openAI) once(ctx context.Context, body []byte) (respondAnswer, time.Duration, error) {
	request, err := http.NewRequestWithContext(ctx, http.MethodPost, base+"/responses", bytes.NewReader(body))
	if err != nil {
		return respondAnswer{}, 0, err
	}
	request.Header.Set("Authorization", "Bearer "+o.key)
	request.Header.Set("Content-Type", "application/json")
	response, err := o.http.Do(request)
	if err != nil {
		if ctx.Err() != nil {
			return respondAnswer{}, 0, errors.New("that took too long — ask about a shorter stretch of time")
		}
		// Not wrapped: an error from net/http names the address and nothing useful,
		// and this one is read by a person.
		return respondAnswer{}, 0, &retryable{errors.New("guard could not reach api.openai.com — check that this server may make outgoing requests")}
	}
	defer response.Body.Close()
	raw, err := io.ReadAll(io.LimitReader(response.Body, 16<<20))
	if err != nil {
		return respondAnswer{}, 0, &retryable{errors.New("OpenAI's answer was cut off")}
	}
	if response.StatusCode != http.StatusOK {
		return respondAnswer{}, retryAfter(response.Header), refusal(response, raw)
	}
	var answer respondAnswer
	if err := json.Unmarshal(raw, &answer); err != nil {
		return respondAnswer{}, 0, errors.New("OpenAI answered with something guard cannot read")
	}
	switch answer.Status {
	case "failed":
		message := "OpenAI could not answer"
		if answer.Error != nil && answer.Error.Message != "" {
			message += ": " + short(answer.Error.Message)
		}
		if answer.Error != nil && (answer.Error.Code == "server_error" || answer.Error.Code == "rate_limit_exceeded") {
			return answer, 0, &retryable{errors.New(message)}
		}
		return answer, 0, errors.New(message)
	case "incomplete":
		// Out of room, or stopped by a filter. What it did say is worth having; a
		// call cut off half way through its arguments is not.
		calls, text := answer.read()
		if text == "" && len(calls) == 0 {
			return answer, 0, nil
		}
		answer.Output = keepMessages(answer.Output)
	}
	return answer, 0, nil
}

func keepMessages(output []json.RawMessage) []json.RawMessage {
	kept := make([]json.RawMessage, 0, len(output))
	for _, raw := range output {
		var item struct {
			Type string `json:"type"`
		}
		if json.Unmarshal(raw, &item) == nil && item.Type == "function_call" {
			continue
		}
		kept = append(kept, raw)
	}
	return kept
}

func retryAfter(header http.Header) time.Duration {
	if ms, err := strconv.ParseFloat(header.Get("Retry-After-Ms"), 64); err == nil && ms > 0 {
		return time.Duration(ms * float64(time.Millisecond))
	}
	if seconds, err := strconv.ParseFloat(header.Get("Retry-After"), 64); err == nil && seconds > 0 {
		return time.Duration(seconds * float64(time.Second))
	}
	return 0
}

// refusal is an error status as a sentence somebody can act on. OpenAI answers 429
// both for "slow down" and for "no money left", and only one of them passes.
func refusal(response *http.Response, raw []byte) error {
	var wrapped struct {
		Error respondError `json:"error"`
	}
	_ = json.Unmarshal(raw, &wrapped)
	failure := wrapped.Error
	billing := failure.Type == "insufficient_quota" || failure.Code == "insufficient_quota" ||
		failure.Code == "credit_balance_exhausted" || strings.HasSuffix(failure.Code, "_limit_exceeded") && failure.Code != "rate_limit_exceeded"
	switch {
	case response.StatusCode == http.StatusUnauthorized:
		return errors.New("OpenAI does not accept this key — check that it was copied whole and has not been revoked")
	case billing:
		return errors.New("the OpenAI account has no credit left, or has reached its own spending limit — add credit at platform.openai.com")
	case response.StatusCode == http.StatusForbidden:
		return errors.New("this OpenAI key may not do that: " + short(failure.Message))
	case response.StatusCode == http.StatusNotFound:
		return fmt.Errorf("this OpenAI key cannot use %s — allow the model in the key's project", Model)
	case response.StatusCode == http.StatusTooManyRequests:
		return &retryable{errors.New("OpenAI is limiting how fast this account may ask — try again in a minute")}
	case response.StatusCode >= 500:
		err := errors.New("OpenAI is having trouble right now — try again in a minute")
		if response.Header.Get("x-should-retry") == "false" {
			return err
		}
		return &retryable{err}
	}
	if failure.Message == "" {
		failure.Message = response.Status
	}
	return errors.New("OpenAI refused the question: " + short(failure.Message))
}

func short(message string) string {
	message = strings.TrimSpace(message)
	if runes := []rune(message); len(runes) > 300 {
		return string(runes[:300]) + "…"
	}
	return message
}

// What Luna costs, in billionths of a dollar per token, from
// developers.openai.com/api/docs/pricing as read on 2026-12-24: $0.10 a million in,
// $0.01 from the cache, $0.125 to write it, $0.50 out. Past 272,000 tokens of input
// the whole request is at double, and half as much again for what it writes.
const (
	nanosInput      = 100
	nanosCached     = 10
	nanosCacheWrite = 125
	nanosOutput     = 500
	longContext     = 272_000
)

func price(usage respondUsage) model.AssistantUsage {
	cached, written := usage.InputDetails.Cached, usage.InputDetails.CacheWrite
	plain := max(0, usage.InputTokens-cached-written)
	in := plain*nanosInput + cached*nanosCached + written*nanosCacheWrite
	out := usage.OutputTokens * nanosOutput
	if usage.InputTokens > longContext {
		in, out = in*2, out*3/2
	}
	return model.AssistantUsage{InputTokens: usage.InputTokens, CachedTokens: cached,
		CacheWriteTokens: written, OutputTokens: usage.OutputTokens, Nanos: in + out}
}
