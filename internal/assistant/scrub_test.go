package assistant

import (
	"strings"
	"testing"
)

func TestScrubTakesCredentialsOut(t *testing.T) {
	for name, text := range map[string]string{
		"a password in JSON":           `{"user":"x","password":"SENTINEL-1"}`,
		"JSON logged inside a message": `{"message":"body {\"api_key\":\"SENTINEL-1\",\"a\":1}"}`,
		"a header":                     `Authorization: Bearer SENTINEL-1234567`,
		"a header attribute":           `{"http.request.header.authorization":["Bearer SENTINEL-1234567"]}`,
		"a header attribute, bare":     `{"http.request.header.x-api-key":["SENTINEL-1234567"]}`,
		"every part of a cookie":       `Cookie: a=1; sid=SENTINEL-1; theme=dark`,
		"a flag":                       `starting with --token=SENTINEL-1 --port=80`,
		"an environment line":          `STRIPE_SECRET_KEY=SENTINEL-1`,
		"a database address":           `dial postgres://app:SENTINEL-1@db:5432/app failed`,
		"a JWT":                        `got eyJhbGciOiJIUzI1NiJ9.eyJTRU5USU5FTC0xIjoxfQ.c2lnbmF0dXJl back`,
		"an OpenAI key":                `using sk-proj-SENTINEL1234567890 now`,
		"guard's own keys":             `using gsk_pack_dev_SENTINEL-1 and gak_laptop_SENTINEL-1`,
		"a GitHub key":                 `ghp_SENTINEL1234567890abcdef`,
		"a private key":                "-----BEGIN RSA PRIVATE KEY-----\nSENTINEL-1\n-----END RSA PRIVATE KEY-----",
		"half a private key":           "-----BEGIN PRIVATE KEY-----\nSENTINEL-1",
		"a logged password with one":   `{"message":"body {\"password\":\"a\\\"SENTINEL-1\"}"}`,
		"a password with an escape":    `{"password":"a\"SENTINEL-1"}`,
	} {
		if got := scrub(text); strings.Contains(got, "SENTINEL") || strings.Contains(got, "RU5USU5F") {
			t.Errorf("%s: %s", name, got)
		}
	}
}

func TestScrubTakesPeopleOut(t *testing.T) {
	for text, want := range map[string]string{
		`login by ada.l+x@mail.example.com failed`:  `login by [email] failed`,
		`from 203.0.113.77:4431`:                    `from 203.0.113.x:4431`,
		`from 2001:db8:85a3:8d3:1319:8a2e:370:7348`: `from 2001:db8:85a3:x`,
		`card 4111 1111 1111 1111 refused`:          `card [card number] refused`,
		`"4111111111111111"`:                        `"[card number]"`,
	} {
		if got := scrub(text); got != want {
			t.Errorf("%s\n got %s\nwant %s", text, got, want)
		}
	}
}

// What it must leave, because an answer is made of these.
func TestScrubLeavesTelemetryAlone(t *testing.T) {
	for _, text := range []string{
		`{"trace_id":"4bf92f3577b34da6a3ce929d0e0e4736","duration_ms":12.4539148803436467}`,
		`dial tcp 10.0.3.4:5432: connection refused`,
		`listening on 127.0.0.1:8080`,
		`{"service.version":"1.4.2.1","previous_version":"1.4.2.0"}`,
		`left-pad@1.2.3 is deprecated`,
		`GET /api/users/81/orders 200 in 12ms at 10:20:31`,
		`{"gen_ai.usage.input_tokens":512,"time":"2026-12-24T10:20:31.123Z"}`,
		`the token has expired`,
		`{"code":1766570431123456789}`,
	} {
		if got := scrub(text); got != text {
			t.Errorf("changed\n%s\n%s", text, got)
		}
	}
}
