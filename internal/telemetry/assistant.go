package telemetry

// The assistant's storage: one sealed OpenAI key and its monthly limit, what each
// month has cost, and the keys other people's agents present.
//
// Nothing asked and nothing answered is stored. A conversation is telemetry read
// out loud, and a second copy of it that outlived the retention setting would be a
// way around the retention setting.

import (
	"crypto/rand"
	"crypto/sha256"
	"database/sql"
	"encoding/base64"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/hushkey-app/guard/internal/telemetry/model"
)

func migrateAssistant(db *sql.DB) error {
	const schema = `
CREATE TABLE IF NOT EXISTS assistant (
  id INTEGER PRIMARY KEY CHECK (id = 1),
  api_key BLOB,
  limit_cents INTEGER NOT NULL DEFAULT 500,
  updated_ns INTEGER NOT NULL DEFAULT 0
);
CREATE TABLE IF NOT EXISTS assistant_usage (
  month TEXT PRIMARY KEY,
  questions INTEGER NOT NULL DEFAULT 0,
  input_tokens INTEGER NOT NULL DEFAULT 0,
  cached_tokens INTEGER NOT NULL DEFAULT 0,
  output_tokens INTEGER NOT NULL DEFAULT 0,
  nanos INTEGER NOT NULL DEFAULT 0
);
CREATE TABLE IF NOT EXISTS agent_keys (
  id INTEGER PRIMARY KEY AUTOINCREMENT,
  name TEXT NOT NULL,
  hash BLOB NOT NULL UNIQUE,
  prefix TEXT NOT NULL,
  can_write INTEGER NOT NULL DEFAULT 0,
  created_ns INTEGER NOT NULL,
  last_used_ns INTEGER NOT NULL DEFAULT 0,
  revoked_ns INTEGER NOT NULL DEFAULT 0
);`
	if _, err := db.Exec(schema); err != nil {
		return fmt.Errorf("migrate assistant: %w", err)
	}
	return nil
}

// assistantMonth is which month a cost belongs to. UTC, like OpenAI's own bill.
func assistantMonth(at time.Time) string { return at.UTC().Format("2006-01") }

// Assistant is how it is set up and what this month has cost.
func (s *Store) Assistant() (model.Assistant, error) {
	setup := model.Assistant{LimitCents: model.DefaultAssistantLimitCents, Month: assistantMonth(time.Now())}
	err := s.rdb.QueryRow(`SELECT length(COALESCE(api_key, x'')) > 0, limit_cents FROM assistant WHERE id = 1`).
		Scan(&setup.Connected, &setup.LimitCents)
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		return model.Assistant{}, err
	}
	var nanos int64
	err = s.rdb.QueryRow(`SELECT questions, nanos FROM assistant_usage WHERE month = ?`, setup.Month).
		Scan(&setup.Questions, &nanos)
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		return model.Assistant{}, err
	}
	setup.Spent = float64(nanos) / 1e9
	err = s.rdb.QueryRow(`SELECT count(*) FROM agent_keys WHERE revoked_ns = 0`).Scan(&setup.Keys)
	return setup, err
}

// SaveAssistant stores the limit, and the key when one is given. Whoever calls it
// with a key has proved the key works.
func (s *Store) SaveAssistant(save model.AssistantSave) error {
	if err := save.Validate(); err != nil {
		return err
	}
	now := time.Now().UTC().UnixNano()
	if save.APIKey == nil {
		_, err := s.db.Exec(`INSERT INTO assistant(id, limit_cents, updated_ns) VALUES(1, ?, ?)
ON CONFLICT(id) DO UPDATE SET limit_cents = excluded.limit_cents, updated_ns = excluded.updated_ns`, save.LimitCents, now)
		return err
	}
	trimmed := strings.TrimSpace(*save.APIKey)
	sealed, err := s.seal(&trimmed)
	if err != nil {
		return err
	}
	_, err = s.db.Exec(`INSERT INTO assistant(id, api_key, limit_cents, updated_ns) VALUES(1, ?, ?, ?)
ON CONFLICT(id) DO UPDATE SET api_key = excluded.api_key, limit_cents = excluded.limit_cents, updated_ns = excluded.updated_ns`,
		sealed, save.LimitCents, now)
	return err
}

// ForgetAssistantKey removes the key and leaves the limit and the history.
func (s *Store) ForgetAssistantKey() error {
	_, err := s.db.Exec(`UPDATE assistant SET api_key = NULL, updated_ns = ? WHERE id = 1`, time.Now().UTC().UnixNano())
	return err
}

// AssistantKey opens the key, for the one caller that is about to use it. Empty
// when there is none.
func (s *Store) AssistantKey() (string, error) {
	var sealed []byte
	err := s.rdb.QueryRow(`SELECT COALESCE(api_key, x'') FROM assistant WHERE id = 1`).Scan(&sealed)
	if errors.Is(err, sql.ErrNoRows) || (err == nil && len(sealed) == 0) {
		return "", nil
	}
	if err != nil {
		return "", err
	}
	key, err := s.secrets.Open(sealed)
	if err != nil {
		return "", errors.New("the stored OpenAI key cannot be opened with this guard's secret key — connect it again")
	}
	return key, nil
}

// AssistantSpent adds one answer to the month. question is whether it began a new
// one: a question usually takes several answers.
func (s *Store) AssistantSpent(usage model.AssistantUsage, question bool) error {
	asked := 0
	if question {
		asked = 1
	}
	_, err := s.db.Exec(`INSERT INTO assistant_usage(month, questions, input_tokens, cached_tokens, output_tokens, nanos)
VALUES(?,?,?,?,?,?) ON CONFLICT(month) DO UPDATE SET
questions = questions + excluded.questions, input_tokens = input_tokens + excluded.input_tokens,
cached_tokens = cached_tokens + excluded.cached_tokens, output_tokens = output_tokens + excluded.output_tokens,
nanos = nanos + excluded.nanos`,
		assistantMonth(time.Now()), asked, usage.InputTokens, usage.CachedTokens, usage.OutputTokens, usage.Nanos)
	return err
}

// ---------------------------------------------------------------------------
// The keys other people's agents hold
// ---------------------------------------------------------------------------

// agentKeyPrefix is what a secret scanner looks for, and what tells one of these
// from a secrets key at a glance.
const agentKeyPrefix = "gak_"

// AgentKeys lists them, revoked ones included, newest first.
func (s *Store) AgentKeys() ([]model.AgentKey, error) {
	rows, err := s.rdb.Query(`SELECT id, name, prefix, can_write, created_ns, last_used_ns, revoked_ns
FROM agent_keys ORDER BY revoked_ns > 0, id DESC`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	keys := []model.AgentKey{}
	for rows.Next() {
		var key model.AgentKey
		var created, used, revoked int64
		if err := rows.Scan(&key.ID, &key.Name, &key.Prefix, &key.CanWrite, &created, &used, &revoked); err != nil {
			return nil, err
		}
		key.CreatedAt, key.LastUsedAt, key.RevokedAt = stamp(created), stamp(used), stamp(revoked)
		keys = append(keys, key)
	}
	return keys, rows.Err()
}

// CreateAgentKey mints one and answers with it, once.
func (s *Store) CreateAgentKey(key model.AgentKey) (model.AgentKey, error) {
	key.Name = strings.TrimSpace(key.Name)
	if err := key.Validate(); err != nil {
		return model.AgentKey{}, err
	}
	raw := make([]byte, 32)
	if _, err := rand.Read(raw); err != nil {
		return model.AgentKey{}, err
	}
	token := agentKeyPrefix + slugify(key.Name) + "_" + base64.RawURLEncoding.EncodeToString(raw)
	sum := sha256.Sum256([]byte(token))
	now := time.Now().UTC()
	// Not tokenHead: the random half is base64url and may hold the underscore it
	// cuts at.
	prefix := token[:len(agentKeyPrefix)+len(slugify(key.Name))+5]
	result, err := s.db.Exec(`INSERT INTO agent_keys(name, hash, prefix, can_write, created_ns) VALUES(?,?,?,?,?)`,
		key.Name, sum[:], prefix, key.CanWrite, now.UnixNano())
	if err != nil {
		return model.AgentKey{}, err
	}
	id, err := result.LastInsertId()
	if err != nil {
		return model.AgentKey{}, err
	}
	return model.AgentKey{ID: id, Name: key.Name, Prefix: prefix, CanWrite: key.CanWrite, Token: token, CreatedAt: now}, nil
}

// RevokeAgentKey stops one. The row stays, as the only record the key existed.
func (s *Store) RevokeAgentKey(id int64) error {
	result, err := s.db.Exec(`UPDATE agent_keys SET revoked_ns = ? WHERE id = ? AND revoked_ns = 0`,
		time.Now().UTC().UnixNano(), id)
	if err != nil {
		return err
	}
	if changed, err := result.RowsAffected(); err == nil && changed == 0 {
		return sql.ErrNoRows
	}
	return nil
}

// AgentKeyFor finds the key a presented token is. Unknown and revoked are one
// error: which of the two it was is not the caller's to know.
func (s *Store) AgentKeyFor(token string) (model.AgentKey, error) {
	sum := sha256.Sum256([]byte(token))
	var key model.AgentKey
	var used int64
	err := s.rdb.QueryRow(`SELECT id, name, can_write, last_used_ns FROM agent_keys WHERE hash = ? AND revoked_ns = 0`, sum[:]).
		Scan(&key.ID, &key.Name, &key.CanWrite, &used)
	key.LastUsedAt = stamp(used)
	return key, err
}

// AgentKeyUsed records when, to the minute. An agent calls a tool every few
// seconds and each write takes the one writer.
func (s *Store) AgentKeyUsed(key model.AgentKey) error {
	if time.Since(key.LastUsedAt) < time.Minute {
		return nil
	}
	_, err := s.db.Exec(`UPDATE agent_keys SET last_used_ns = ? WHERE id = ?`, time.Now().UTC().UnixNano(), key.ID)
	return err
}
