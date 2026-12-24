package retention

import (
	"slices"
	"strings"
	"time"

	"github.com/hushkey-app/guard/internal/cloud"
	"github.com/hushkey-app/guard/internal/telemetry/model"
)

// settle is how long a pushed image is left alone, whatever else is true of it.
// A build pushes first and deploys afterwards, and an image nobody has deployed
// yet looks exactly like one nobody wants.
const settle = 24 * time.Hour

// Image is one image in a registry, with what it is made of.
type Image struct {
	cloud.Artifact
	Repository string
	// Blobs is everything the image needs, its platforms' pieces included.
	Blobs []cloud.Blob
	// IDs are the other names docker knows it by: its configuration's digest,
	// and those of each platform of an index.
	IDs []string
	// Part marks an image an index points at. It goes when its index does.
	Part bool
}

// plan is what one look at a registry decided.
type plan struct {
	// held is what every image adds up to, each shared piece once, and after is
	// the same once remove has gone.
	held, after int64
	remove      []pick
	kept        []model.KeptImages
	// later is how many more could go and do not have to yet.
	later int
}

// pick is one image to remove and what it gives back when it goes in order.
type pick struct {
	image Image
	freed int64
}

// decide chooses what to remove so that what is left fits the limit.
//
// First the images no tag points at: each was replaced by a later push of the
// same tag, and nothing can ask for one by name. Then the oldest push first,
// and it stops as soon as the rest fits.
//
// The bytes counted are the registry's own pieces rather than the provider's
// figure for the account. That figure catches up with a delete whenever the
// provider next collects, so a job that deleted until it moved would delete
// everything it was allowed to while waiting.
func decide(images []Image, uses []model.ImageUse, policy model.RegistryRetention, limit int64, now time.Time) plan {
	why := reasons(images, uses, policy, now)
	// One platform of an index, with no tag of its own, is counted inside the
	// index and goes with it.
	inside := func(image Image) bool { return image.Part && len(image.Tags) == 0 }

	count := map[string]int{}
	size := map[string]int64{}
	var out plan
	for _, image := range images {
		if inside(image) {
			continue
		}
		for _, blob := range image.Blobs {
			if count[blob.Digest]++; count[blob.Digest] == 1 {
				size[blob.Digest] = blob.Size
				out.held += blob.Size
			}
		}
	}
	out.after = out.held

	var free []Image
	for i, image := range images {
		if why[i] == "" {
			free = append(free, image)
		}
	}
	slices.SortStableFunc(free, func(a, b Image) int {
		if loose := len(a.Tags) == 0; loose != (len(b.Tags) == 0) {
			if loose {
				return -1
			}
			return 1
		}
		return a.PushedAt.Compare(b.PushedAt)
	})
	for _, image := range free {
		if out.after <= limit {
			out.later++
			continue
		}
		var freed int64
		for _, blob := range image.Blobs {
			if count[blob.Digest]--; count[blob.Digest] == 0 {
				freed += size[blob.Digest]
			}
		}
		out.after -= freed
		out.remove = append(out.remove, pick{image: image, freed: freed})
	}

	out.kept = summarise(images, why)
	return out
}

// Why an image stays, in the words the page shows. An image with more than one
// reason is counted under the first, which is why use comes before age.
//
// One platform of an index comes before both. It is not an image anybody chose
// to keep, and removing it alone would leave a tag that pulls on some machines.
const (
	keptInUse  = "Running, or the way back"
	keptTag    = "A tag you keep"
	keptNewest = "Among the newest of its repository"
	keptRecent = "Pushed in the last day"
	keptDate   = "No date the provider would give"
	keptPart   = "Part of an image for several platforms"
)

var keptOrder = []string{keptInUse, keptTag, keptNewest, keptRecent, keptDate, keptPart}

// reasons answers, for each image, why it may not be removed, or "".
func reasons(images []Image, uses []model.ImageUse, policy model.RegistryRetention, now time.Time) []string {
	newest := newestOf(images, policy.KeepNewest)
	why := make([]string, len(images))
	for i, image := range images {
		switch {
		case image.Part:
			why[i] = keptPart
		case usedBy(image, uses) != "":
			why[i] = keptInUse
		case policy.KeepsTag(image.Tags) != "":
			why[i] = keptTag
		case newest[i]:
			why[i] = keptNewest
		case image.PushedAt.IsZero():
			why[i] = keptDate
		case now.Sub(image.PushedAt) < settle:
			why[i] = keptRecent
		}
	}
	return why
}

// newestOf marks the last few tagged images of each repository.
func newestOf(images []Image, keep int) map[int]bool {
	byRepository := map[string][]int{}
	for i, image := range images {
		if len(image.Tags) > 0 && !image.PushedAt.IsZero() {
			byRepository[image.Repository] = append(byRepository[image.Repository], i)
		}
	}
	out := map[int]bool{}
	for _, indexes := range byRepository {
		slices.SortStableFunc(indexes, func(a, b int) int { return images[b].PushedAt.Compare(images[a].PushedAt) })
		for _, i := range indexes[:min(keep, len(indexes))] {
			out[i] = true
		}
	}
	return out
}

func summarise(images []Image, why []string) []model.KeptImages {
	out := []model.KeptImages{}
	for _, reason := range keptOrder {
		kept := model.KeptImages{Reason: reason, Examples: []string{}}
		for i, image := range images {
			if why[i] != reason {
				continue
			}
			if kept.Count++; len(kept.Examples) < 3 {
				kept.Examples = append(kept.Examples, label(image))
			}
		}
		if kept.Count > 0 {
			out = append(out, kept)
		}
	}
	return out
}

func label(image Image) string {
	if len(image.Tags) == 0 {
		return image.Repository
	}
	return image.Repository + ":" + image.Tags[0]
}

// usedBy names what needs an image, or answers "".
//
// A reference is matched by the end of its path, with the host left off. The same
// registry can be reached by more than one name, and of the two mistakes the one
// that keeps an image nobody needs is cheap.
func usedBy(image Image, uses []model.ImageUse) string {
	for _, use := range uses {
		if refersTo(use.Reference, image) {
			return use.By
		}
	}
	return ""
}

func refersTo(reference string, image Image) bool {
	reference = strings.TrimSpace(reference)
	// docker falls back to an id once the tag it started from means another
	// image, which is what pushing the same tag twice does.
	if id := strings.TrimPrefix(reference, "sha256:"); isID(id) {
		return named(image, func(digest string) bool { return strings.HasPrefix(digest, "sha256:"+id) })
	}
	name, digest, pinned := strings.Cut(reference, "@")
	repository, tag := splitTag(name)
	path := "/" + strings.ToLower(withoutHost(repository))
	if !strings.HasSuffix(path, "/"+strings.ToLower(image.Repository)) {
		return false
	}
	if pinned {
		return named(image, func(other string) bool { return other == digest })
	}
	if tag == "" {
		tag = "latest"
	}
	return slices.Contains(image.Tags, tag)
}

func named(image Image, match func(string) bool) bool {
	return match(image.Digest) || slices.ContainsFunc(image.IDs, match)
}

// isID reports a bare image id: twelve characters of one from docker ps, or all
// sixty-four.
func isID(text string) bool {
	if len(text) < 12 || len(text) > 64 {
		return false
	}
	return strings.Trim(text, "0123456789abcdef") == ""
}

// splitTag cuts name:tag, leaving a registry's port alone.
func splitTag(name string) (repository, tag string) {
	if at := strings.LastIndex(name, ":"); at > strings.LastIndex(name, "/") {
		return name[:at], name[at+1:]
	}
	return name, ""
}

// withoutHost drops the registry from a path. The first part is one when it
// could not be a repository's: it has a dot or a port in it.
func withoutHost(repository string) string {
	first, rest, found := strings.Cut(repository, "/")
	if found && (strings.ContainsAny(first, ".:") || first == "localhost") {
		return rest
	}
	return repository
}
