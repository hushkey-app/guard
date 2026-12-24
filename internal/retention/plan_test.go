package retention

import (
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/hushkey-app/guard/internal/cloud"
	"github.com/hushkey-app/guard/internal/telemetry/model"
)

var today = time.Date(2026, 12, 24, 12, 0, 0, 0, time.UTC)

// img is an image pushed some days ago, made of the named pieces. A piece is
// "base:100", its name and its size.
func img(digest string, days int, tags string, pieces ...string) Image {
	image := Image{Repository: "acme/api", Artifact: cloud.Artifact{Digest: "sha256:" + digest, PushedAt: today.AddDate(0, 0, -days)}}
	if tags != "" {
		image.Tags = strings.Split(tags, ",")
	}
	for _, piece := range pieces {
		name, amount, _ := strings.Cut(piece, ":")
		var n int64
		for _, digit := range amount {
			n = n*10 + int64(digit-'0')
		}
		image.Blobs = append(image.Blobs, cloud.Blob{Digest: name, Size: n})
	}
	return image
}

func policy(keep int, tags ...string) model.RegistryRetention {
	return model.RegistryRetention{KeepNewest: keep, KeepTags: tags}
}

func gone(p plan) string {
	var out []string
	for _, pick := range p.remove {
		out = append(out, strings.TrimPrefix(pick.image.Digest, "sha256:"))
	}
	return strings.Join(out, " ")
}

func TestItStopsWhenTheRestFits(t *testing.T) {
	images := []Image{
		img("a", 40, "v1", "a:100"), img("b", 30, "v2", "b:100"), img("c", 20, "v3", "c:100"), img("d", 10, "v4", "d:100"),
	}
	got := decide(images, nil, policy(1), 250, today)
	if gone(got) != "a b" || got.held != 400 || got.after != 200 || got.later != 1 {
		t.Fatalf("removed %q, %d to %d, %d for later", gone(got), got.held, got.after, got.later)
	}
	if got := decide(images, nil, policy(1), 400, today); gone(got) != "" || got.later != 3 {
		t.Fatalf("an old image in a registry with room was removed: %q", gone(got))
	}
}

// The order is a promise the page makes: what no tag points at goes first,
// however recently it was pushed.
func TestImagesWithoutATagGoFirst(t *testing.T) {
	images := []Image{
		img("old", 90, "v1", "a:100"), img("loose-new", 5, "", "b:100"), img("loose-old", 60, "", "c:100"), img("new", 2, "v9", "d:100"),
	}
	if got := gone(decide(images, nil, policy(1), 0, today)); got != "loose-old loose-new old" {
		t.Fatalf("removed in the order %q", got)
	}
}

// Images built from one base share it. Removing one of them gives back only
// what the others do not use, and the base goes with the last.
func TestSharedPiecesAreCountedOnce(t *testing.T) {
	images := []Image{
		img("a", 40, "v1", "base:1000", "a:10"), img("b", 30, "v2", "base:1000", "b:20"), img("c", 3, "v3", "base:1000", "c:30"),
	}
	got := decide(images, nil, policy(1), 0, today)
	if got.held != 1060 || got.after != 1030 {
		t.Fatalf("held %d, after %d", got.held, got.after)
	}
	if got.remove[0].freed != 10 || got.remove[1].freed != 20 {
		t.Fatalf("freed %d and %d", got.remove[0].freed, got.remove[1].freed)
	}
}

func TestWhatStaysWhateverHappens(t *testing.T) {
	undated := img("undated", 0, "v0", "u:1")
	undated.PushedAt = time.Time{}
	images := []Image{
		img("running", 300, "v1", "a:1"), img("kept", 200, "stable", "b:1"), img("newest", 100, "v8", "c:1"),
		img("today", 0, "", "d:1"), undated, img("spare", 250, "v2", "e:1"),
	}
	uses := []model.ImageUse{{Reference: "registry.example.com/acme/api:v1", By: "on web-1"}}
	got := decide(images, uses, policy(1, "stab*"), 0, today)
	if gone(got) != "spare" {
		t.Fatalf("removed %q", gone(got))
	}
	var why []string
	for _, kept := range got.kept {
		why = append(why, kept.Reason)
		if kept.Count != 1 {
			t.Errorf("%s covers %d images", kept.Reason, kept.Count)
		}
	}
	if want := []string{keptInUse, keptTag, keptNewest, keptRecent, keptDate}; !slices.Equal(why, want) {
		t.Fatalf("kept because %q, want %q", why, want)
	}
}

func TestTheNewestAreCountedPerRepository(t *testing.T) {
	quiet := img("quiet", 400, "v1", "q:100")
	quiet.Repository = "acme/worker"
	images := []Image{quiet, img("a", 40, "v1", "a:100"), img("b", 30, "v2", "b:100")}
	if got := gone(decide(images, nil, policy(1), 0, today)); got != "a" {
		t.Fatalf("a repository nobody has pushed to lost its only image: %q", got)
	}
}

// One platform of a multi-platform image is listed like any other untagged
// image by some registries, and is the last thing that may be removed alone.
func TestAPlatformGoesWithItsIndex(t *testing.T) {
	index := img("index", 50, "v1", "amd:100", "arm:100")
	part := img("amd64", 50, "", "amd:100")
	part.Part = true
	got := decide([]Image{index, part, img("new", 2, "v2", "n:10")}, nil, policy(1), 0, today)
	if gone(got) != "index" || got.held != 210 || got.after != 10 {
		t.Fatalf("removed %q, %d to %d", gone(got), got.held, got.after)
	}
}

func TestAReferenceIsRecognisedHoweverItIsWritten(t *testing.T) {
	const id = "4f1c2a9b7e3d5f60718293a4b5c6d7e8f901234567890abcdef1234567890abc"
	image := img("feed", 10, "v1.2,latest")
	image.Digest = "sha256:" + strings.Repeat("ab", 32)
	image.IDs = []string{"sha256:" + id}
	for reference, want := range map[string]bool{
		"registry.example.com/acme/api:v1.2":                   true,
		"Registry.example.com/Acme/api:v1.2":                   true,
		"registry.example.com:5000/acme/api:v1.2":              true,
		"localhost/acme/api:v1.2":                              true,
		"acme/api:v1.2":                                        true,
		"registry.example.com/acme/api":                        true, // no tag means latest
		"registry.example.com/acme/api@" + image.Digest:        true,
		"registry.example.com/acme/api:v9@" + image.Digest:     true, // the digest is what was pulled
		"sha256:" + id:                                         true,
		id[:12]:                                                true, // docker ps, once the tag has moved
		"registry.example.com/acme/api:v1":                     false,
		"registry.example.com/acme/apiary:v1.2":                false,
		"registry.example.com/other/web:latest":                false,
		"registry.example.com/acme/api:v1.2@sha256:" + id[:20]: false,
		"deadbeefcafe":                                         false,
		"postgres:16":                                          false,
	} {
		if got := refersTo(reference, image); got != want {
			t.Errorf("%s: %v, want %v", reference, got, want)
		}
	}
	// Some providers leave the project out of a repository's name.
	image.Repository = "api"
	if !refersTo("registry.example.com/acme/api:v1.2", image) {
		t.Error("a repository listed by its short name was not recognised")
	}
}
