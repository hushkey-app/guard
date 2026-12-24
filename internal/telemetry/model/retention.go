package model

// Keeping a container registry under a size.
//
// A registry plan has a ceiling, and the day it is reached every push fails:
// the deploy that would have fixed something is the one that cannot happen. The
// policy here says how full a registry may get and what must never be removed to
// get there. What goes, in which order, is decided in internal/retention.

import (
	"errors"
	"fmt"
	"path"
	"regexp"
	"slices"
	"strings"
	"time"
)

// RegistryRetention is one registry's clean-up policy.
//
// There is no "older than thirty days" in it. Age is the order images go in and
// not the reason they go: an old image in a registry with room to spare costs
// nothing, and removing it is one fewer version to go back to.
type RegistryRetention struct {
	ID        int64 `json:"id"`
	AccountID int64 `json:"account_id"`
	// RegistryID is the provider's own, and RegistryName is copied beside it so
	// an alert can name the registry on the day the provider is not answering.
	RegistryID   string `json:"registry_id"`
	RegistryName string `json:"registry_name"`
	Enabled      bool   `json:"enabled"`
	// MaxPercent is how full it may get, as a share of what the plan allows, so
	// a bigger plan raises the limit without anybody remembering this row.
	MaxPercent int `json:"max_percent"`
	// KeepNewest is how many tagged images each repository always keeps.
	KeepNewest int `json:"keep_newest"`
	// KeepTags are tags never removed, each a name or a pattern such as v1.*.
	KeepTags  []string  `json:"keep_tags"`
	WebhookID int64     `json:"webhook_id,omitempty"`
	UpdatedAt time.Time `json:"updated_at,omitempty"`
	// AlertedAt is when the destination was last told that something is wrong.
	// Zero means nothing is.
	AlertedAt time.Time `json:"alerted_at,omitempty"`
	// Last is the latest look at the registry, for a page that draws the row.
	Last *RegistrySweep `json:"last,omitempty"`
}

// The bounds are what the job can honour. Under half, a plan is mostly paid for
// and not used; over 95 percent, one push between two looks can fill it.
const (
	RetentionMinPercent = 50
	RetentionMaxPercent = 95
	RetentionMaxKeep    = 100
)

// RetentionDefaults is where the form starts: room for a couple of pushes above
// the line, and enough versions of each image to go back a week or so.
func RetentionDefaults() RegistryRetention {
	return RegistryRetention{MaxPercent: 80, KeepNewest: 5, KeepTags: []string{"latest"}}
}

// tagGlob is a tag, or one with * and ? in it.
var tagGlob = regexp.MustCompile(`^[A-Za-z0-9_.*?-]{1,128}$`)

// Validate tidies the tag list and refuses what the job could not honour.
func (r *RegistryRetention) Validate() error {
	if r.AccountID <= 0 || strings.TrimSpace(r.RegistryID) == "" {
		return errors.New("a clean-up policy needs a registry")
	}
	if r.MaxPercent < RetentionMinPercent || r.MaxPercent > RetentionMaxPercent {
		return fmt.Errorf("keep the registry between %d%% and %d%% full", RetentionMinPercent, RetentionMaxPercent)
	}
	if r.KeepNewest < 1 || r.KeepNewest > RetentionMaxKeep {
		return fmt.Errorf("keep between 1 and %d of the newest images", RetentionMaxKeep)
	}
	tags := []string{}
	for _, tag := range r.KeepTags {
		tag = strings.TrimSpace(tag)
		if tag == "" || slices.Contains(tags, tag) {
			continue
		}
		if !tagGlob.MatchString(tag) {
			return fmt.Errorf("%q is not a tag or a pattern such as v1.*", tag)
		}
		tags = append(tags, tag)
	}
	if len(tags) > 50 {
		return errors.New("name at most 50 tags to keep")
	}
	r.KeepTags = tags
	return nil
}

// KeepsTag reports the pattern that keeps one of these tags, or "".
func (r RegistryRetention) KeepsTag(tags []string) string {
	for _, pattern := range r.KeepTags {
		for _, tag := range tags {
			if ok, _ := path.Match(pattern, tag); ok {
				return pattern
			}
		}
	}
	return ""
}

// How a look at a registry ended.
const (
	// SweepUnder is a registry with room: nothing to do.
	SweepUnder = "under"
	// SweepCleaned removed images and brought it under the limit.
	SweepCleaned = "cleaned"
	// SweepWaiting is a registry whose images already fit, which the provider
	// still counts as over: deleted space comes back when the provider collects
	// it. Deleting more would not make that sooner.
	SweepWaiting = "waiting"
	// SweepShort is over the limit with nothing left that may be removed.
	SweepShort = "short"
	// SweepFailed could not look, or could not remove what it chose.
	SweepFailed = "failed"
)

// RegistrySweep is one look at a registry, and what it did.
type RegistrySweep struct {
	ID int64 `json:"id"`
	// Since is when it was first found like this. A registry with room is looked
	// at every hour, and a row for each would push the ones that removed
	// something out of the history.
	Since        time.Time `json:"since"`
	At           time.Time `json:"at"`
	Status       string    `json:"status"`
	UsedBytes    int64     `json:"used_bytes"`
	AllowedBytes int64     `json:"allowed_bytes"`
	LimitBytes   int64     `json:"limit_bytes"`
	// HeldBytes is what the images left behind add up to, each shared piece
	// counted once. Zero when nothing was counted, because there was room.
	HeldBytes int64          `json:"held_bytes,omitempty"`
	Removed   []RemovedImage `json:"removed"`
	Error     string         `json:"error,omitempty"`
}

// FreedBytes is what removing them gives back.
func (s RegistrySweep) FreedBytes() int64 {
	var total int64
	for _, image := range s.Removed {
		total += image.FreedBytes
	}
	return total
}

// RemovedImage is one image that went, or is about to.
type RemovedImage struct {
	Repository string `json:"repository"`
	// Image is what a compose file would call it, without the tag.
	Image    string    `json:"image,omitempty"`
	Digest   string    `json:"digest"`
	Tags     []string  `json:"tags"`
	PushedAt time.Time `json:"pushed_at"`
	// FreedBytes is what nothing else uses once it is gone. An image that shares
	// everything with a newer one frees nothing, and says so.
	FreedBytes int64 `json:"freed_bytes"`
}

// ImageUse is one image something depends on, written the way whatever depends
// on it writes it: a reference, a digest, or the id docker falls back to.
type ImageUse struct {
	Reference string `json:"reference"`
	By        string `json:"by"`
}

// ImagesInUse is what guard knows to be needed, and where it could not look.
type ImagesInUse struct {
	Uses []ImageUse
	// Blind are the machines whose containers guard cannot see: no login, no
	// answer in a day, or docker refusing. Something running only there is
	// protected by the other rules or not at all, so the page names them.
	Blind []string
}

// RetentionPreview is what a policy would do now, asked before it is switched
// on and drawn from the same plan the job follows.
type RetentionPreview struct {
	UsedBytes    int64 `json:"used_bytes"`
	AllowedBytes int64 `json:"allowed_bytes"`
	LimitBytes   int64 `json:"limit_bytes"`
	HeldBytes    int64 `json:"held_bytes"`
	AfterBytes   int64 `json:"after_bytes"`
	// Status is the word the job would record.
	Status string         `json:"status"`
	Remove []RemovedImage `json:"remove"`
	// Kept is what stays whatever happens, by the reason it stays.
	Kept []KeptImages `json:"kept"`
	// Later is how many more may go when room is needed.
	Later int      `json:"later"`
	Blind []string `json:"blind"`
}

// KeptImages is one reason and what it covers.
type KeptImages struct {
	Reason   string   `json:"reason"`
	Count    int      `json:"count"`
	Examples []string `json:"examples"`
}
