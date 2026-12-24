package model

import (
	"errors"
	"strings"
	"time"
)

// Assistant is how asking guard a question in words is set up: whether there is
// an OpenAI key, what it may cost in a month, and what it has cost so far.
//
// The key is write-only, like every credential guard keeps. Connected is the
// read side of it.
type Assistant struct {
	Connected bool   `json:"connected"`
	Model     string `json:"model"`
	// LimitCents is what a month may cost. Guard stops asking when it is
	// reached, and says so, rather than leaving it to a bill.
	LimitCents int `json:"limit_cents"`
	// Spent is this month so far, in dollars, worked out from the tokens OpenAI
	// says each answer took and its published prices.
	Spent     float64 `json:"spent"`
	Questions int     `json:"questions"`
	// Month is which one, as 2026-12: a limit that starts over is a limit
	// somebody will ask about on the first.
	Month string `json:"month"`
	// Keys is how many agents can reach guard over MCP right now.
	Keys int `json:"keys"`
}

// AssistantSave is what the settings page sends. A nil key leaves the stored
// one alone, so changing the limit does not mean typing the key again.
type AssistantSave struct {
	APIKey     *string `json:"api_key,omitempty"`
	LimitCents int     `json:"limit_cents"`
}

// The limit's bounds. A dollar is a few hundred questions, and the ceiling is
// there because a number typed in cents by mistake should be refused.
const (
	DefaultAssistantLimitCents = 500
	MaxAssistantLimitCents     = 100_000
)

func (a AssistantSave) Validate() error {
	if a.LimitCents < 100 || a.LimitCents > MaxAssistantLimitCents {
		return errors.New("the monthly limit is between $1 and $1,000")
	}
	if a.APIKey != nil && strings.TrimSpace(*a.APIKey) == "" {
		return errors.New("paste the key, or leave it as it is")
	}
	return nil
}

// AssistantUsage is what one answer from OpenAI took. Nanos is billionths of a
// dollar, because a token costs a fraction of a millionth and a sum of rounded
// fractions is a wrong sum.
type AssistantUsage struct {
	InputTokens      int64 `json:"input_tokens"`
	CachedTokens     int64 `json:"cached_tokens"`
	CacheWriteTokens int64 `json:"cache_write_tokens"`
	OutputTokens     int64 `json:"output_tokens"`
	Nanos            int64 `json:"nanos"`
}

// An AgentKey lets somebody's own agent — Claude Code, Codex, Cursor — read this
// guard's telemetry over MCP.
//
// Not GUARD_TOKEN, which opens every write endpoint there is, commands on the
// machines included. This opens the tools in internal/assistant and nothing else.
type AgentKey struct {
	ID   int64  `json:"id"`
	Name string `json:"name"`
	// Prefix is enough of the token to recognise one by.
	Prefix string `json:"prefix"`
	// CanWrite is whether it may save panels and alert rules. Decided when the
	// key is made and never changed.
	CanWrite bool `json:"can_write"`
	// Token is the key itself, present once: in the answer to the request that
	// made it. Guard keeps a hash.
	Token      string    `json:"token,omitempty"`
	CreatedAt  time.Time `json:"created_at"`
	LastUsedAt time.Time `json:"last_used_at,omitempty"`
	RevokedAt  time.Time `json:"revoked_at,omitempty"`
}

func (k AgentKey) Validate() error {
	if strings.TrimSpace(k.Name) == "" {
		return errors.New("say what will hold the key")
	}
	if len(k.Name) > 80 {
		return errors.New("a name must be 80 characters or fewer")
	}
	return nil
}

// A Finding is one thing worth a look, worked out by guard from its own numbers.
// No model is asked: a comparison between this hour and the one before it is
// arithmetic, and it should not cost anything or need a key.
type Finding struct {
	// Kind is which comparison found it: errors, new, slow, quiet, metric,
	// machine, check.
	Kind    string `json:"kind"`
	Title   string `json:"title"`
	Line    string `json:"line"`
	Service string `json:"service,omitempty"`
	// Bad is whether something is failing, as opposed to merely different.
	Bad bool `json:"bad,omitempty"`
	// Link is the page that shows it, already narrowed to it.
	Link string `json:"link"`
	// Ask is the question somebody would ask about it, for the button beside it.
	Ask string `json:"ask"`

	weight float64
}

// Weigh and Weight order findings: the worst first. Not on the wire, because a
// number nobody can check is not a severity.
func (f *Finding) Weigh(weight float64) { f.weight = weight }
func (f Finding) Weight() float64       { return f.weight }

// ServiceReading is one service over a window, beside the window before it.
type ServiceReading struct {
	Service string `json:"service"`
	// Requests is server spans where the telemetry has them, and spans where it
	// does not.
	Requests     int     `json:"requests"`
	WasRequests  int     `json:"was_requests"`
	Failed       int     `json:"failed"`
	WasFailed    int     `json:"was_failed"`
	P95MS        float64 `json:"p95_ms"`
	WasP95MS     float64 `json:"was_p95_ms"`
	Logs         int     `json:"logs"`
	ErrorLogs    int     `json:"error_logs"`
	WasErrorLogs int     `json:"was_error_logs"`
	Metrics      int     `json:"metrics"`
	Events       int     `json:"events"`
	WasEvents    int     `json:"was_events"`
}

// Findings is the answer to "what should I look at".
type Findings struct {
	Range string    `json:"range"`
	From  time.Time `json:"from"`
	To    time.Time `json:"to"`
	// Compared is whether there was a window before this one to compare with. A
	// guard that started an hour ago has nothing to call unusual.
	Compared bool             `json:"compared"`
	Items    []Finding        `json:"items"`
	Services []ServiceReading `json:"services"`
}

// FindingsQuery is the window. Anything but these three is a comparison between
// two stretches nobody can picture.
type FindingsQuery struct {
	Range string `query:"range"`
}

func (q FindingsQuery) Validate() error {
	switch q.Range {
	case "", "15m", "1h", "6h", "24h":
		return nil
	}
	return errors.New("range is 15m, 1h, 6h or 24h")
}

// A Recipe is a panel somebody would want, already filled in from what this
// guard has received. The builder opens on it, so it is a start and not a
// preset: every part can be changed.
type Recipe struct {
	// Group is what it is about, in the words the page uses.
	Group string `json:"group"`
	Icon  string `json:"icon"`
	Line  string `json:"line"`
	// Starter marks the few that make a first dashboard.
	Starter bool `json:"starter,omitempty"`
	View    View `json:"view"`
}

// FieldValue is one value a field has had lately, and how often.
type FieldValue struct {
	Value string `json:"value"`
	Count int    `json:"count"`
}
